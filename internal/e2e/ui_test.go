package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/retention"
	oidcfake "github.com/coderpunch/plumbline/internal/testfake/oidc"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

// checkSessionCookie checks the attributes of __Host-plb_session (Spec 8.7
// "Cookies"): Path=/, Secure, HttpOnly, SameSite=Lax, no Domain, and a
// lifetime until expires_at.
func checkSessionCookie(t *testing.T, c *http.Cookie) {
	t.Helper()
	if c == nil {
		t.Fatal("no Set-Cookie __Host-plb_session")
	}
	if c.Path != "/" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || c.MaxAge <= 0 {
		t.Errorf("session cookie attributes: %+v", c)
	}
	if len(c.Value) != 43 {
		t.Errorf("session cookie value has %d characters, want 43 (32 bytes base64url)", len(c.Value))
	}
}

// IT-23 (Spec 13.2; Spec 8.5, Spec 8.7, Spec 3.2.9): the mode oidc end to
// end through apirole.BuildAPI with the fake OIDC provider: PKCE S256,
// state and nonce, the cookie flags, a new cookie value and id_hash at each
// sign-in with the old row gone, the id_hash as HMAC of the session key,
// no cookie value in the database, the session.sign-in audit row, the CSRF
// token as the derivation of Spec 8.7, and the sign-out to the
// end_session_endpoint.
func TestIT23OIDCSignIn(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"oidc", "github"}})
	e.idp.SetUser(oidcfake.Claims{"sub": "user-1", "preferred_username": "alice", "groups": []any{"plumbline-admins"}})
	b := e.browser()

	// A page without a session: 303 to the sign-in page with the return
	// path (Spec 8.7 step 5).
	a := b.get("/ui/orgs/coderpunch?x=1")
	expect(t, "page without a session", a, http.StatusSeeOther)
	if got := a.Header.Get("Location"); got != "/ui/sign-in?return="+url.QueryEscape("/ui/orgs/coderpunch?x=1") {
		t.Errorf("Location %q", got)
	}

	start, cb := b.signInOIDC("/ui/orgs/coderpunch")
	authURL, err := url.Parse(start.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := authURL.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("state") == "" ||
		q.Get("nonce") == "" || q.Get("client_id") != e.idp.ClientID() ||
		q.Get("redirect_uri") != e.srv.URL+"/oauth/oidc/callback" {
		t.Errorf("authorization request %v", q)
	}
	if ac := start.Header.Values("Set-Cookie"); len(ac) != 1 || !strings.HasPrefix(ac[0], uiauth.CookieAuth+"=") ||
		!strings.Contains(ac[0], "Max-Age=600") || !strings.Contains(ac[0], "Secure") || !strings.Contains(ac[0], "HttpOnly") {
		t.Errorf("auth cookie %q", ac)
	}
	expect(t, "callback", cb, http.StatusSeeOther)
	if cb.Header.Get("Location") != "/ui/orgs/coderpunch" {
		t.Errorf("callback Location %q", cb.Header.Get("Location"))
	}
	checkSessionCookie(t, b.setCookie(uiauth.CookieSession))
	if c := b.setCookie(uiauth.CookieAuth); c == nil || c.MaxAge >= 0 {
		t.Errorf("the callback does not delete the auth cookie: %+v", c)
	}
	first := b.cookies[uiauth.CookieSession]
	subject := "oidc:" + e.idp.Issuer() + "#user-1"

	// id_hash is HMAC-SHA-256(session key, cookie); the cookie value is
	// nowhere in the row (Spec 8.5, Spec 3.2.9).
	key, _ := hex.DecodeString(uiSessionKey)
	m := hmac.New(sha256.New, key)
	m.Write([]byte(first))
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session WHERE id_hash = $1 AND mode = 'oidc' AND subject = $2`,
		m.Sum(nil), subject); n != 1 {
		t.Fatalf("ui_session rows with the HMAC id_hash: %d", n)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(first)
	if row := e.str(`SELECT row_to_json(s)::text FROM plumbline.ui_session s`); strings.Contains(row, first) ||
		bytes.Contains([]byte(row), raw) || strings.Contains(row, hex.EncodeToString(raw)) {
		t.Errorf("the cookie value is in the ui_session row")
	}
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'session.sign-in' AND result = 'ok'
AND actor = $1 AND actor_kind = 'oidc'`, subject); n != 1 {
		t.Errorf("session.sign-in rows: %d", n)
	}

	// The page works with the session; its meta tag holds the CSRF token of
	// the derivation (Spec 8.7).
	page := b.get("/ui/account")
	expect(t, "account page", page, http.StatusOK)
	if got := metaCSRF(page.body); got == "" || got != e.keys().CSRFToken(first) {
		t.Errorf("csrf meta %q", got)
	}
	if !strings.Contains(page.body, `data-testid="account-role"`) || !strings.Contains(page.body, "admin") {
		t.Errorf("account page does not show the role admin")
	}

	// A second sign-in with the cookie: a new value and id_hash; the old
	// row is gone (Spec 8.5).
	_, cb = b.signInOIDC("/ui/")
	expect(t, "second callback", cb, http.StatusSeeOther)
	second := b.cookies[uiauth.CookieSession]
	if second == first || second == "" {
		t.Fatal("the second sign-in kept the cookie value")
	}
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session`); n != 1 {
		t.Errorf("ui_session rows after the second sign-in: %d, want 1", n)
	}

	// Sign-out (Spec 8.5): 303 to the end_session_endpoint with client_id
	// and post_logout_redirect_uri; the row and the cookie go.
	out := b.post("/ui/sign-out", nil)
	expect(t, "sign-out", out, http.StatusSeeOther)
	lu, _ := url.Parse(out.Header.Get("Location"))
	if !strings.HasPrefix(out.Header.Get("Location"), e.idp.Issuer()) || lu.Query().Get("client_id") != e.idp.ClientID() ||
		lu.Query().Get("post_logout_redirect_uri") == "" {
		t.Errorf("sign-out Location %q", out.Header.Get("Location"))
	}
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session`); n != 0 {
		t.Errorf("ui_session rows after the sign-out: %d", n)
	}
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'session.sign-out' AND actor = $1`, subject); n != 1 {
		t.Errorf("session.sign-out rows: %d", n)
	}
	if c := b.setCookie(uiauth.CookieSession); c == nil || c.MaxAge >= 0 {
		t.Errorf("the sign-out does not delete the cookie: %+v", c)
	}
}

// IT-23 (Spec 8.4 "UI roles", Spec 8.5 group map): the roles of the groups
// admin, operator and viewer, and a user without a role who sees only the
// Account page; a viewer gets 403 and a denied audit row for an admin
// action (Spec 8.3); roles follow a change of rbac.oidcGroups at the next
// request.
func TestIT23GroupMap(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"oidc"}})
	users := map[string]string{"admin": "plumbline-admins", "operator": "plumbline-operators", "viewer": "plumbline-viewers", "none": "others"}
	bs := map[string]*browser{}
	for role, group := range users {
		e.idp.SetUser(oidcfake.Claims{"sub": "u-" + role, "preferred_username": role, "groups": []any{group}})
		b := e.browser()
		_, cb := b.signInOIDC("/ui/")
		expect(t, role+" callback", cb, http.StatusSeeOther)
		bs[role] = b
	}
	for _, c := range []struct {
		role, path string
		want       int
	}{
		{"admin", "/ui/admin/queues", http.StatusOK},
		{"admin", "/ui/", http.StatusOK},
		{"operator", "/ui/admin/queues", http.StatusForbidden},
		{"operator", "/ui/", http.StatusOK},
		{"viewer", "/ui/admin/sessions", http.StatusForbidden},
		{"viewer", "/ui/", http.StatusOK},
		{"none", "/ui/", http.StatusSeeOther},
		{"none", "/ui/account", http.StatusOK},
		{"none", "/ui/orgs/coderpunch", http.StatusForbidden},
	} {
		a := bs[c.role].get(c.path)
		if a.StatusCode != c.want {
			t.Errorf("%s GET %s: %d, want %d", c.role, c.path, a.StatusCode, c.want)
		}
		if c.role == "none" && c.path == "/ui/" && a.Header.Get("Location") != "/ui/account" {
			t.Errorf("no role: Location %q, want /ui/account", a.Header.Get("Location"))
		}
	}
	// A viewer deletes a session: 403 and a denied session.delete row
	// (Spec 8.3).
	handle := base64.RawURLEncoding.EncodeToString(e.keys().IDHash(bs["admin"].cookies[uiauth.CookieSession]))
	a := bs["viewer"].post("/ui/admin/sessions/"+handle+"/delete", nil)
	expect(t, "viewer delete", a, http.StatusForbidden)
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'session.delete' AND result = 'denied'
AND actor_kind = 'oidc' AND actor = $1`, "oidc:"+e.idp.Issuer()+"#u-viewer"); n != 1 {
		t.Errorf("denied session.delete rows: %d", n)
	}
	// An admin deletes it: an ok row; the session ends.
	victim := e.browser()
	e.idp.SetUser(oidcfake.Claims{"sub": "u-victim", "groups": []any{"plumbline-viewers"}})
	victim.signInOIDC("/ui/")
	vh := base64.RawURLEncoding.EncodeToString(e.keys().IDHash(victim.cookies[uiauth.CookieSession]))
	a = bs["admin"].post("/ui/admin/sessions/"+vh+"/delete", nil)
	expect(t, "admin delete", a, http.StatusSeeOther)
	if a := victim.get("/ui/"); a.StatusCode != http.StatusSeeOther || !strings.HasPrefix(a.Header.Get("Location"), "/ui/sign-in") {
		t.Errorf("deleted session: %d %q", a.StatusCode, a.Header.Get("Location"))
	}
	// An unknown handle: the 404 page and a failed row (Spec 8.3, ADR-038).
	a = bs["admin"].post("/ui/admin/sessions/"+base64.RawURLEncoding.EncodeToString(make([]byte, 32))+"/delete", nil)
	expect(t, "unknown handle", a, http.StatusNotFound)
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'session.delete' AND result = 'failed' AND target IS NULL`); n != 1 {
		t.Errorf("failed session.delete rows: %d", n)
	}

	// Spec 8.4: the role is mapped again at each request from the stored
	// groups; a new rbac.oidcGroups takes effect at the next request.
	e.yaml = strings.Replace(e.yaml, "plumbline-viewers: viewer", "plumbline-viewers: admin", 1)
	e.setFile("PLUMBLINE_CONFIG_FILE", e.yaml)
	e.build()
	if a := bs["viewer"].get("/ui/admin/queues"); a.StatusCode != http.StatusOK {
		t.Errorf("viewer group mapped to admin: %d", a.StatusCode)
	}
}

// IT-23 (Spec 8.7 "CSRF"; supports ST-06): an unsafe request without the
// token, with the token of another session, or from another origin gets
// 403 and changes nothing; the derivation passes.
func TestIT23CSRF(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"oidc"}})
	e.idp.SetUser(oidcfake.Claims{"sub": "csrf-a", "groups": []any{"plumbline-admins"}})
	a := e.browser()
	a.signInOIDC("/ui/")
	e.idp.SetUser(oidcfake.Claims{"sub": "csrf-b", "groups": []any{"plumbline-admins"}})
	b := e.browser()
	b.signInOIDC("/ui/")
	form := func(tok string) url.Values { return url.Values{"name": {"k1"}, "scopes": {"system"}, "_csrf": {tok}} }
	for _, c := range []struct {
		name string
		do   func() answer
	}{
		{"no token", func() answer { return a.do(http.MethodPost, "/ui/admin/api-keys", url.Values{"name": {"k1"}}, nil) }},
		{"token of session B", func() answer { return a.do(http.MethodPost, "/ui/admin/api-keys", form(b.csrf()), nil) }},
		{"foreign origin", func() answer {
			return a.do(http.MethodPost, "/ui/admin/api-keys", form(a.csrf()), map[string]string{"Origin": "https://evil.example"})
		}},
		{"origin null", func() answer {
			return a.do(http.MethodPost, "/ui/admin/api-keys", form(a.csrf()), map[string]string{"Origin": "null"})
		}},
		{"cross-site", func() answer {
			return a.do(http.MethodPost, "/ui/admin/api-keys", form(a.csrf()), map[string]string{"Sec-Fetch-Site": "cross-site"})
		}},
	} {
		if got := c.do(); got.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", c.name, got.StatusCode)
		}
	}
	if n := e.int(`SELECT count(*) FROM plumbline.api_key`); n != 0 {
		t.Fatalf("a refused request made %d keys", n)
	}
	ok := a.do(http.MethodPost, "/ui/admin/api-keys", form(a.csrf()), nil)
	expect(t, "create key with the token", ok, http.StatusOK)
	// Spec 8.3: the audit row of the System action names the UI subject
	// and the mode.
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'api-key.create' AND result = 'ok'
AND actor = $1 AND actor_kind = 'oidc'`, "oidc:"+e.idp.Issuer()+"#csrf-a"); n != 1 {
		t.Errorf("api-key.create rows: %d", n)
	}
	// The key secret is on the page once and never in an audit row.
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE details::text LIKE '%plb_%'`); n != 0 {
		t.Errorf("a key secret is in the audit log")
	}
}

// IT-23 (Spec 8.1, Spec 8.2): the REST paths ignore the session cookie and
// the UI ignores the Authorization header.
func TestIT23CredentialSeparation(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"oidc"}})
	b := e.browser()
	b.signInOIDC("/ui/")
	rest := b.do(http.MethodGet, "/plumbline/v1/pools", nil, map[string]string{"Accept": "application/json"})
	expect(t, "REST with only the session cookie", rest, http.StatusUnauthorized)
	anon := e.browser()
	a := anon.do(http.MethodGet, "/ui/", nil, map[string]string{"Authorization": "Bearer " + serverSecret})
	expect(t, "UI with only Authorization", a, http.StatusSeeOther)
	r := anon.do(http.MethodGet, "/plumbline/v1/pools", nil, map[string]string{"Authorization": "Bearer " + serverSecret, "Accept": "application/json"})
	expect(t, "REST with the server secret", r, http.StatusOK)
}

// IT-23 (Spec 8.5 mode github, Spec 8.4 UI user rules, U-35): the session
// ends at the expiry of the GitHub user token before created_at +
// ui.sessionAge; the token is encrypted at rest; with rbac.enabled false
// the session gets the scopes of the GitHub map.
func TestIT23GitHubSession(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"github"}, ExpiresIn: time.Hour})
	e.db.Repo(t, repoApp)
	e.db.Repo(t, repoLib)
	b := e.browser()
	start, cb := b.signInGitHub("/ui/")
	su, _ := url.Parse(start.Header.Get("Location"))
	if su.Query().Get("code_challenge_method") != "S256" || su.Query().Get("scope") != "" {
		t.Errorf("GitHub authorization request %v", su.Query())
	}
	expect(t, "github callback", cb, http.StatusSeeOther)
	checkSessionCookie(t, b.setCookie(uiauth.CookieSession))
	var expires, created time.Time
	if err := e.db.Admin.QueryRow(t.Context(), `SELECT expires_at, created_at FROM plumbline.ui_session WHERE mode = 'github'`).
		Scan(&expires, &created); err != nil {
		t.Fatal(err)
	}
	if d := expires.Sub(created); d > time.Hour+time.Minute || d < time.Hour-time.Minute {
		t.Errorf("expires_at - created_at = %s, want the token lifetime 1h", d)
	}
	tokens := e.oauth.Minted()
	if len(tokens) != 1 {
		t.Fatalf("minted tokens %v", tokens)
	}
	var enc []byte
	var login string
	if err := e.db.Admin.QueryRow(t.Context(), `SELECT platform_token_enc, platform_login FROM plumbline.ui_session`).Scan(&enc, &login); err != nil {
		t.Fatal(err)
	}
	if len(enc) == 0 || bytes.Contains(enc, []byte(tokens[0])) || login != uiGitHubUser {
		t.Errorf("platform token at rest: %d bytes, login %q", len(enc), login)
	}
	// U-35: rbac.enabled false, the GitHub map gives read on
	// coderpunch/app and nothing on coderpunch/lib.
	expect(t, "jobs of app", b.get("/ui/repos/coderpunch/app/-/jobs"), http.StatusOK)
	if a := b.get("/ui/repos/coderpunch/lib/-/jobs"); a.StatusCode != http.StatusForbidden && a.StatusCode != http.StatusNotFound {
		t.Errorf("jobs of lib: %d, want 403 or 404", a.StatusCode)
	}
	// The session ends at the token expiry.
	e.advance(time.Hour + time.Minute)
	a := b.get("/ui/repos/coderpunch/app/-/jobs")
	if a.StatusCode != http.StatusSeeOther || !strings.HasPrefix(a.Header.Get("Location"), "/ui/sign-in") {
		t.Errorf("after the token expiry: %d %q", a.StatusCode, a.Header.Get("Location"))
	}
	// Spec 3.6.3: session-expire deletes the expired rows.
	e.db.Exec(t, `UPDATE plumbline.ui_session SET expires_at = now() - interval '1 minute'`)
	res, err := retention.SessionExpire(t.Context(), e.db.API)
	if err != nil {
		t.Fatal(err)
	}
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session`); n != 0 {
		t.Errorf("session-expire left %d rows (%v)", n, res.Deleted)
	}
}

// IT-23 (Spec 8.5 "Keys"): two encryption key lines decrypt a token of the
// old line; a key that matches no line deletes the token and ends the
// github session (session.sign-out, cause token-decrypt); a new session
// key ends all sessions.
func TestIT23KeyRotation(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"github", "oidc"}})
	e.db.Repo(t, repoApp)
	gb := e.browser()
	_, cb := gb.signInGitHub("/ui/")
	expect(t, "github callback", cb, http.StatusSeeOther)
	ob := e.browser()
	ob.signInOIDC("/ui/")

	// New line first, old line second: the token still decrypts.
	e.setFile("PLUMBLINE_ENCRYPTION_KEY_FILE", uiEncKey2+"\n"+uiEncKey+"\n")
	e.build()
	expect(t, "github session after the rotation", gb.get("/ui/repos/coderpunch/app/-/jobs"), http.StatusOK)

	// A key that matches no line: the token goes, the github session ends.
	e.setFile("PLUMBLINE_ENCRYPTION_KEY_FILE", uiEncKey2+"\n")
	e.build()
	expect(t, "github session with a foreign key", gb.get("/ui/account"), http.StatusSeeOther)
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'session.sign-out' AND details->>'cause' = 'token-decrypt'`); n != 1 {
		t.Errorf("session.sign-out token-decrypt rows: %d", n)
	}
	expect(t, "oidc session after the encryption key change", ob.get("/ui/account"), http.StatusOK)

	// A new session key ends all sessions (Spec 8.5).
	e.setFile("PLUMBLINE_SESSION_KEY_FILE", uiSessionKey2+"\n")
	e.build()
	expect(t, "oidc session after a new session key", ob.get("/ui/account"), http.StatusSeeOther)
}

// IT-23 (Spec 8.5 mode gateway): the first valid request creates a
// session row of mode gateway; another subject replaces it; a group change
// switches the role; no token value reaches the row.
func TestIT23Gateway(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"gateway"}})
	mint := func(sub string, groups ...any) string {
		tok, err := e.idp.Mint(oidcfake.Claims{"sub": sub, "preferred_username": sub, "groups": groups, "aud": uiAudience},
			oidcfake.MintOptions{Aud: uiAudience})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	b := e.browser()
	b.gateway = mint("gw-1", "plumbline-viewers")
	expect(t, "first gateway request", b.get("/ui/"), http.StatusOK)
	checkSessionCookie(t, b.setCookie(uiauth.CookieSession))
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session WHERE mode = 'gateway' AND subject = $1`, "oidc:"+e.idp.Issuer()+"#gw-1"); n != 1 {
		t.Fatalf("gateway rows: %d", n)
	}
	expect(t, "viewer on admin", b.get("/ui/admin/queues"), http.StatusForbidden)
	b.gateway = mint("gw-1", "plumbline-admins")
	expect(t, "admin after the group change", b.get("/ui/admin/queues"), http.StatusOK)
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session WHERE groups = ARRAY['plumbline-admins']`); n != 1 {
		t.Errorf("groups not updated")
	}
	first := b.cookies[uiauth.CookieSession]
	b.gateway = mint("gw-2", "plumbline-viewers")
	expect(t, "another subject", b.get("/ui/"), http.StatusOK)
	if b.cookies[uiauth.CookieSession] == first {
		t.Error("another subject kept the session cookie")
	}
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session`); n != 1 {
		t.Errorf("rows after the subject change: %d, want 1", n)
	}
	if row := e.str(`SELECT row_to_json(s)::text FROM plumbline.ui_session s`); strings.Contains(row, b.gateway[:40]) {
		t.Error("the Gateway token is in the row")
	}
	// Sign-out: 303 to ui.gateway.signOutPath.
	out := b.post("/ui/sign-out", nil)
	expect(t, "gateway sign-out", out, http.StatusSeeOther)
	if out.Header.Get("Location") != "/oauth2/sign_out" {
		t.Errorf("gateway sign-out Location %q", out.Header.Get("Location"))
	}
}

// IT-23 (Spec 8.6 "Dependency Dashboard action", EE-186; Spec 5.2 reason
// web-ui): Run job of an admin session puts a job with the reason web-ui,
// the priority 130 and requested_by the subject of the session on the
// queue, counts it in plumbline_jobs_enqueued_total and redirects to the
// Jobs screen; a viewer gets 403 and no job.
func TestIT23RunJob(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"oidc"}})
	e.db.Repo(t, repoApp)
	viewer := e.browser()
	e.idp.SetUser(oidcfake.Claims{"sub": "u-viewer", "groups": []any{"plumbline-viewers"}})
	_, cb := viewer.signInOIDC("/ui/")
	expect(t, "viewer callback", cb, http.StatusSeeOther)
	a := viewer.post("/ui/repos/"+repoApp+"/-/jobs/run", url.Values{"action": {"run"}})
	expect(t, "viewer run job", a, http.StatusForbidden)
	if n := e.int(`SELECT count(*) FROM plumbline.job`); n != 0 {
		t.Fatalf("a viewer enqueued %d jobs", n)
	}

	admin := e.browser()
	e.idp.SetUser(oidcfake.Claims{"sub": "u-admin", "groups": []any{"plumbline-admins"}})
	_, cb = admin.signInOIDC("/ui/")
	expect(t, "admin callback", cb, http.StatusSeeOther)
	a = admin.post("/ui/repos/"+repoApp+"/-/jobs/run", url.Values{"action": {"run"}})
	expect(t, "admin run job", a, http.StatusSeeOther)
	if loc := a.Header.Get("Location"); !strings.HasPrefix(loc, "/ui/repos/"+repoApp+"/-/jobs") {
		t.Errorf("Location %q, want the Jobs screen", loc)
	}
	subject := "oidc:" + e.idp.Issuer() + "#u-admin"
	if n := e.int(`SELECT count(*) FROM plumbline.job j JOIN plumbline.repo r ON r.id = j.repo_id
WHERE r.full_name = $1 AND j.reason = 'web-ui' AND j.priority = 130 AND j.requested_by = $2`, repoApp, subject); n != 1 {
		t.Errorf("web-ui jobs of %s: %d; rows: %s", subject, n,
			e.str(`SELECT coalesce(string_agg(reason || ' ' || priority || ' ' || coalesce(requested_by, '-'), '; '), '') FROM plumbline.job`))
	}
	if v := e.counter("plumbline_jobs_enqueued_total", map[string]string{"reason": "web-ui", "result": "inserted"}); v != 1 {
		t.Errorf("plumbline_jobs_enqueued_total{reason=web-ui,result=inserted} %v, want 1", v)
	}
	// A second Run job while the job waits changes nothing (EE-045).
	a = admin.post("/ui/repos/"+repoApp+"/-/jobs/run", url.Values{"action": {"run"}})
	expect(t, "second run job", a, http.StatusSeeOther)
	if n := e.int(`SELECT count(*) FROM plumbline.job`); n != 1 {
		t.Errorf("jobs after the second Run job: %d", n)
	}
}

// counter is the value of the counter series of the role registry with the
// given labels, or 0.
func (e *uiEnv) counter(name string, labels map[string]string) float64 {
	e.t.Helper()
	e.mu.Lock()
	reg := e.reg
	e.mu.Unlock()
	mfs, err := reg.Gather()
	if err != nil {
		e.t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
	series:
		for _, m := range mf.GetMetric() {
			got := map[string]string{}
			for _, l := range m.GetLabel() {
				got[l.GetName()] = l.GetValue()
			}
			for k, v := range labels {
				if got[k] != v {
					continue series
				}
			}
			return m.GetCounter().GetValue()
		}
	}
	return 0
}
