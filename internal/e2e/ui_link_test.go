package e2e

import (
	"bytes"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"

	oidcfake "github.com/coderpunch/plumbline/internal/testfake/oidc"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

var linkHrefRE = regexp.MustCompile(`<a class="button" href="([^"]*)" data-testid="link-github">`)

// IT-23 (Spec 13.2; Spec 8.5 "GitHub account link", Spec 8.7, Spec 8.4
// "UI user rules", Spec 8.3; FR-UI-003 "let an OIDC user link a GitHub
// login"; M4 critic C-20): the account link of the mode oidc end to end
// through apirole.BuildAPI with the fake OIDC provider and the fake GitHub
// OAuth (Section 13.1.3). An oidc user without a mapped group follows the
// Link of the Account page: GET /oauth/github/link, the authorization of
// the fake GitHub, the callback. The callback answers 303 to
// /ui/account?result=linked with a new session ID; the row holds
// platform_login and the token only sealed; account.link is written; the
// GitHub map gives read on coderpunch/app and nothing on coderpunch/lib. A
// link callback with the cookie of another session is refused and changes
// nothing. Unlink writes account.unlink, clears the token and removes the
// scopes.
func TestIT23GitHubLink(t *testing.T) {
	// github is no sign-in mode: /oauth/github/callback serves only the
	// link (Spec 8.5).
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"oidc"}})
	e.db.Repo(t, repoApp)
	e.db.Repo(t, repoLib)
	e.idp.SetUser(oidcfake.Claims{"sub": "link-1", "preferred_username": "linker", "groups": []any{"others"}})
	b := e.browser()
	_, cb := b.signInOIDC("/ui/account")
	expect(t, "oidc callback", cb, http.StatusSeeOther)
	subject := "oidc:" + e.idp.Issuer() + "#link-1"
	appJobs := "/ui/repos/" + repoApp + "/-/jobs"
	libJobs := "/ui/repos/" + repoLib + "/-/jobs"

	// Spec 8.5 "Group map": without a mapped group and without a link the
	// user has no access to a repository.
	expect(t, "jobs of app before the link", b.get(appJobs), http.StatusForbidden)

	// The Account page offers the link (Spec 8.6 Account row).
	page := b.get("/ui/account")
	expect(t, "account page", page, http.StatusOK)
	m := linkHrefRE.FindStringSubmatch(page.body)
	if m == nil {
		t.Fatalf("the Account page has no Link GitHub account: %.500s", page.body)
	}
	linkPath := html.UnescapeString(m[1])
	if !strings.HasPrefix(linkPath, "/oauth/github/link?return=") {
		t.Fatalf("link URL %q", linkPath)
	}

	// A link callback with the cookie of another session is refused before
	// the code exchange and changes nothing (Spec 8.7: "A callback of the
	// purpose link needs a session whose id_hash equals the one in the
	// cookie").
	e.idp.SetUser(oidcfake.Claims{"sub": "link-other", "groups": []any{"others"}})
	other := e.browser()
	_, ocb := other.signInOIDC("/ui/account")
	expect(t, "other oidc callback", ocb, http.StatusSeeOther)
	start := b.get(linkPath)
	expect(t, "link start", start, http.StatusSeeOther)
	if b.cookies[uiauth.CookieAuth] == "" {
		t.Fatal("the link start sets no auth cookie")
	}
	back := b.local(external(t, start.Header.Get("Location")))
	other.cookies[uiauth.CookieAuth] = b.cookies[uiauth.CookieAuth]
	expect(t, "link callback with another session", other.get(back), http.StatusForbidden)
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session WHERE platform_login IS NOT NULL OR platform_token_enc IS NOT NULL`); n != 0 {
		t.Errorf("a refused link stored a token in %d rows", n)
	}
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'account.link'`); n != 0 {
		t.Errorf("a refused link wrote %d account.link rows", n)
	}
	if n := len(e.oauth.Minted()); n != 0 {
		t.Errorf("a refused link spent the code: %d tokens minted", n)
	}

	// The link of the own session.
	before := b.cookies[uiauth.CookieSession]
	start = b.get(linkPath)
	expect(t, "link start", start, http.StatusSeeOther)
	back = b.local(external(t, start.Header.Get("Location")))
	cb = b.get(back)
	expect(t, "link callback", cb, http.StatusSeeOther)
	if got := cb.Header.Get("Location"); got != "/ui/account?result=linked" {
		t.Errorf("link callback Location %q, want /ui/account?result=linked", got)
	}
	// Spec 8.5, Spec 8.7: a new session ID at the link; the old cookie is
	// no longer valid.
	checkSessionCookie(t, b.setCookie(uiauth.CookieSession))
	after := b.cookies[uiauth.CookieSession]
	if after == "" || after == before {
		t.Fatal("the link kept the session cookie value")
	}
	stale := e.browser()
	stale.cookies[uiauth.CookieSession] = before
	if a := stale.get("/ui/account"); a.StatusCode != http.StatusSeeOther || !strings.HasPrefix(a.Header.Get("Location"), "/ui/sign-in") {
		t.Errorf("the cookie before the link: %d %q", a.StatusCode, a.Header.Get("Location"))
	}
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session WHERE id_hash = $1 AND subject = $2`,
		e.keys().IDHash(after), subject); n != 1 {
		t.Errorf("rows with the id_hash of the new cookie: %d", n)
	}

	// The token is sealed at rest (Spec 8.5, Spec 3.2.9).
	tokens := e.oauth.Minted()
	if len(tokens) != 1 {
		t.Fatalf("minted tokens: %d, want 1", len(tokens))
	}
	var enc []byte
	var login string
	if err := e.db.Admin.QueryRow(t.Context(), `SELECT platform_token_enc, platform_login FROM plumbline.ui_session
WHERE subject = $1`, subject).Scan(&enc, &login); err != nil {
		t.Fatal(err)
	}
	if len(enc) == 0 || bytes.Contains(enc, []byte(tokens[0])) || login != uiGitHubUser {
		t.Errorf("platform token at rest: %d bytes, login %q", len(enc), login)
	}
	if row := e.str(`SELECT row_to_json(s)::text FROM plumbline.ui_session s WHERE subject = $1`, subject); strings.Contains(row, tokens[0]) {
		t.Error("the token text is in the ui_session row")
	}
	// Spec 8.3: account.link with platformLogin, the session subject and
	// the mode; never the token.
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'account.link' AND result = 'ok'
AND actor = $1 AND actor_kind = 'oidc' AND target = $2 AND details->>'platformLogin' = $3`,
		subject, "session:"+subject, uiGitHubUser); n != 1 {
		t.Errorf("account.link rows: %d", n)
	}
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE details::text LIKE '%' || $1 || '%'`, tokens[0]); n != 0 {
		t.Error("the token is in the audit log")
	}

	page = b.get("/ui/account?result=linked")
	expect(t, "account page after the link", page, http.StatusOK)
	if !strings.Contains(page.body, `data-testid="github-linked"`) || !strings.Contains(page.body, uiGitHubUser) {
		t.Errorf("the Account page does not show the link")
	}

	// Spec 8.4, Spec 8.5: the link adds the scopes of the GitHub map: read
	// on coderpunch/app, nothing on coderpunch/lib, no admin screen.
	expect(t, "jobs of app after the link", b.get(appJobs), http.StatusOK)
	if a := b.get(libJobs); a.StatusCode != http.StatusForbidden && a.StatusCode != http.StatusNotFound {
		t.Errorf("jobs of lib after the link: %d, want 403 or 404", a.StatusCode)
	}
	expect(t, "admin screen after the link", b.get("/ui/admin/queues"), http.StatusForbidden)

	// Unlink (Spec 8.5, Spec 8.3): account.unlink with platformLogin and no
	// cause; the token goes; the scopes go.
	out := b.post("/ui/account/unlink", nil)
	expect(t, "unlink", out, http.StatusSeeOther)
	if got := out.Header.Get("Location"); got != "/ui/account?result=unlinked" {
		t.Errorf("unlink Location %q", got)
	}
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session WHERE subject = $1
AND platform_login IS NULL AND platform_token_enc IS NULL`, subject); n != 1 {
		t.Errorf("the unlink left the token in the row")
	}
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'account.unlink' AND result = 'ok'
AND actor = $1 AND actor_kind = 'oidc' AND details->>'platformLogin' = $2 AND NOT details ? 'cause'`,
		subject, uiGitHubUser); n != 1 {
		t.Errorf("account.unlink rows: %d", n)
	}
	expect(t, "jobs of app after the unlink", b.get(appJobs), http.StatusForbidden)
}
