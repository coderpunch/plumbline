package ui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

func strp(s string) *string { return &s }

// get runs GET path on h and returns the recorder.
func get(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

func checkBody(t *testing.T, name, body string, want, absent []string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Errorf("%s: the page has no %q", name, s)
		}
	}
	for _, s := range absent {
		if strings.Contains(body, s) {
			t.Errorf("%s: the page has %q", name, s)
		}
	}
}

// Spec 8.6 Sign-in row and Spec 8.5: one button for each mode, each a GET
// link (no form, Spec 8.7), with the return path; the footer has the
// Plumbline version and the CLI version of the default pool ("pending"
// before the image check, left out when the pools do not answer); mode
// gateway has no sign-in page (404).
func TestSignInPage(t *testing.T) {
	links := []SignInLink{
		{Mode: "oidc", Label: "Sign in with OpenID Connect", URL: "/oauth/oidc/start?return=%2Fui%2Forgs%2Facme"},
		{Mode: "github", Label: "Sign in with GitHub", URL: "/oauth/github/start?return=%2Fui%2Forgs%2Facme"},
	}
	for _, tc := range []struct {
		name   string
		modes  []string
		pools  []restapi.PoolImage
		err    error
		code   int
		want   []string
		absent []string
	}{
		{"two modes, default pool", []string{"oidc", "github"},
			[]restapi.PoolImage{{Name: "canary", RenovateVersion: strp("46.0.0")}, {Name: "default", RenovateVersion: strp("45.3.2")}},
			nil, http.StatusOK,
			[]string{`data-testid="sign-in-oidc"`, `href="/oauth/oidc/start?return=%2Fui%2Forgs%2Facme"`, `data-testid="sign-in-github"`,
				"Plumbline v-test", `<span data-testid="cli-version">45.3.2</span>`},
			[]string{"<form", "46.0.0"}},
		{"pending", []string{"oidc"}, []restapi.PoolImage{{Name: "default"}}, nil, http.StatusOK,
			[]string{`<span data-testid="cli-version">pending</span>`}, nil},
		{"no pool named default: the first pool", []string{"github"}, []restapi.PoolImage{{Name: "a", RenovateVersion: strp("44.0.1")}}, nil, http.StatusOK,
			[]string{`<span data-testid="cli-version">44.0.1</span>`}, nil},
		{"pools do not answer", []string{"github"}, nil, errors.New("database down"), http.StatusOK,
			[]string{"Plumbline v-test"}, []string{"cli-version", "database down"}},
		{"gateway", []string{"gateway"}, nil, nil, http.StatusNotFound, nil, []string{"sign-in-oidc"}},
	} {
		cfg := config.Defaults()
		cfg.UI.SignInModes = tc.modes
		f := &fakeAuth{links: links}
		h, _, _ := newUI(t, Options{Config: cfg, Auth: f, Services: &fakeServices{pools: tc.pools, poolsErr: tc.err}})
		w := get(h, "/ui/sign-in?return=/ui/orgs/acme")
		if w.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.code)
		}
		checkBody(t, tc.name, w.Body.String(), tc.want, tc.absent)
		if tc.code == http.StatusOK && f.calls[len(f.calls)-1] != "links /ui/orgs/acme" {
			t.Errorf("%s: calls %v", tc.name, f.calls)
		}
	}
}

// Spec 8.6 Account row and Spec 8.5: subject, role, groups and the GitHub
// account link; Link is a GET link (only with ui.github.clientId, modes
// oidc and gateway), Unlink and Sign out are POST forms with the CSRF
// token; a user without a role sees the explanation; the result text comes
// from a fixed list.
func TestAccountPage(t *testing.T) {
	exp := time.Date(2026, 12, 8, 22, 0, 0, 0, time.FixedZone("x", 3600))
	for _, tc := range []struct {
		name    string
		s       auth.Session
		p       *auth.Principal
		linkURL string
		query   string
		want    []string
		absent  []string
	}{
		{"oidc admin, link offered",
			auth.Session{Mode: "oidc", Subject: "oidc:https://idp#u1", DisplayName: "alice", Groups: []string{"k8s-admins", "dev"}, Roles: []string{"admin"}, ExpiresAt: exp},
			uiPrincipal(auth.RoleAdmin), "/oauth/github/link", "?result=unlinked",
			[]string{"oidc:https://idp#u1", `data-testid="account-role">admin<`, "k8s-admins, dev", `datetime="2026-12-08T21:00:00Z"`,
				`href="/oauth/github/link?return=/ui/account?result=linked"`, `data-testid="flash">The GitHub account link is removed.<`,
				`action="/ui/sign-out"`, `name="_csrf" value="tok-1"`, `<meta name="csrf-token" content="tok-1">`, `data-testid="nav-queues"`},
			[]string{"unlink-form", "no-role"}},
		{"gateway, linked",
			auth.Session{Mode: "gateway", Subject: "oidc:https://idp#u2", Roles: []string{"viewer"}, HasPlatformToken: true, PlatformLogin: "octocat"},
			uiPrincipal(auth.RoleViewer), "/oauth/github/link", "?result=<script>",
			[]string{"Linked to the GitHub account octocat", `action="/ui/account/unlink"`, `data-testid="nav-orgs"`},
			[]string{"link-github", "flash", "nav-queues", "&lt;script&gt;"}},
		{"oidc without the link setting, no role",
			auth.Session{Mode: "oidc", Subject: "oidc:https://idp#u3"}, uiPrincipal(""), "", "",
			[]string{`data-testid="no-role"`, `data-testid="account-role">none<`, "No GitHub account is linked."},
			[]string{"link-github", "nav-orgs"}},
		{"github session",
			auth.Session{Mode: "github", Subject: "github:42", PlatformLogin: "octocat", HasPlatformToken: true},
			uiPrincipal(""), "/oauth/github/link", "",
			[]string{"Signed in with GitHub as octocat"},
			[]string{"link-github", "unlink-form"}},
	} {
		f := &fakeAuth{p: tc.p, s: &tc.s, csrf: "tok-1", linkURL: tc.linkURL}
		h, _, _ := newUI(t, Options{Auth: f})
		w := get(h, "/ui/account"+tc.query)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %q", tc.name, w.Code, w.Header().Get("Cache-Control"))
		}
		checkBody(t, tc.name, w.Body.String(), tc.want, tc.absent)
	}
}

// Spec 8.6 rules and Spec 8.5 "Group map" ("The UI then shows only the
// Account page"): a signed-in user without a role and without a GitHub
// scope gets the 403 page on /ui/about and no pool data; a user with a
// role gets the page.
func TestAboutNeedsScope(t *testing.T) {
	pools := []restapi.PoolImage{{Name: "default", Image: "ghcr.io/x/job:45.3.2@sha256:aaa", Digest: "sha256:aaa"}}
	for _, tc := range []struct {
		name string
		p    *auth.Principal
		code int
	}{
		{"no role", uiPrincipal(""), http.StatusForbidden},
		{"viewer", uiPrincipal(auth.RoleViewer), http.StatusOK},
	} {
		svc := &fakeServices{pools: pools}
		h, _, _ := newUI(t, Options{Auth: &fakeAuth{p: tc.p, s: &auth.Session{Mode: "oidc"}}, Services: svc})
		w := get(h, "/ui/about")
		if w.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.code)
		}
		if tc.code == http.StatusForbidden && (strings.Contains(w.Body.String(), "sha256:aaa") || !strings.Contains(w.Body.String(), `data-testid="error"`)) {
			t.Errorf("%s: the 403 page shows pool data or is not the error page", tc.name)
		}
	}
}

// Spec 8.6 rules (EE-192; M4 Q-64 (b): user and org avatars): the header
// and the Account page show the avatar of the signed-in user. With
// ui.enableAlternativeAvatars false and a platform login (mode github or a
// linked account), it is the image of the platform through the
// LinkBuilder; with true, or without a platform login, it is the generated
// initials of the display name, the login or the subject.
func TestUserAvatar(t *testing.T) {
	for _, tc := range []struct {
		name   string
		s      auth.Session
		alt    bool
		want   []string
		absent []string
	}{
		{"github, images", auth.Session{Mode: "github", Subject: "github:42", PlatformLogin: "octocat", HasPlatformToken: true}, false,
			[]string{`<img class="avatar" src="https://github.com/octocat.png" alt="" data-testid="user-avatar">`},
			[]string{`data-testid="user-initials"`}},
		{"github, alternative avatars", auth.Session{Mode: "github", Subject: "github:42", PlatformLogin: "octocat", HasPlatformToken: true}, true,
			[]string{`<span class="initials" data-testid="user-initials">OC</span>`}, []string{".png", `data-testid="user-avatar"`}},
		{"oidc, linked", auth.Session{Mode: "oidc", Subject: "oidc:https://idp#u2", DisplayName: "Bob", PlatformLogin: "bob-gh", HasPlatformToken: true}, false,
			[]string{`src="https://github.com/bob-gh.png"`}, []string{`data-testid="user-initials"`}},
		{"oidc, not linked", auth.Session{Mode: "oidc", Subject: "oidc:https://idp#u1", DisplayName: "alice smith"}, false,
			[]string{`data-testid="user-initials">AL<`}, []string{".png"}},
	} {
		f := &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &tc.s, csrf: "tok-1"}
		cfg := config.Defaults()
		cfg.UI.EnableAlternativeAvatars = tc.alt
		h, _, _ := newUI(t, Options{Config: cfg, Auth: f, Links: testLinks{}, Services: &fakeServices{}})
		checkBody(t, tc.name+" account", get(h, "/ui/account").Body.String(), append([]string{`data-testid="account-avatar"`}, tc.want...), tc.absent)
		// The layout header of another page.
		checkBody(t, tc.name+" about", get(h, "/ui/about").Body.String(), tc.want, append([]string{`data-testid="account-avatar"`}, tc.absent...))
	}
}

// Spec 8.7 "Other headers and rules" (Output: html/template escapes by
// context) and SEC-10: hostile data of a session renders as text.
func TestHostileData(t *testing.T) {
	evil := `<script>alert(1)</script>" onmouseover="x`
	f := &fakeAuth{p: uiPrincipal(auth.RoleViewer), csrf: `"><script>`,
		s: &auth.Session{Mode: "oidc", Subject: evil, DisplayName: evil, Groups: []string{evil}}}
	h, _, _ := newUI(t, Options{Auth: f})
	body := get(h, "/ui/account").Body.String()
	if strings.Contains(body, "<script>alert") || strings.Contains(body, `" onmouseover="x`) || strings.Contains(body, `"><script>`) {
		t.Errorf("hostile data is not escaped:\n%s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Error("the escaped text is not on the page")
	}
}

// Spec 8.6 About row and rules, "CLI documentation" (EE-190, FR-UI-011),
// Spec 11.10.3 item 8: the version, for each pool the CLI version
// ("pending" and no link while NULL), the digest and the documentation link
// of ui.cliDocsUrlTemplate with the version escaped as one path segment;
// the MIT license, the third-party notices and the AGPL-3.0 notice with
// the upstream source link.
func TestAboutPage(t *testing.T) {
	pools := []restapi.PoolImage{
		{Name: "default", Image: "ghcr.io/x/job:45.3.2@sha256:aaa", Digest: "sha256:aaa", RenovateVersion: strp("45.3.2")},
		{Name: "canary", Image: "ghcr.io/x/job:46@sha256:bbb", Digest: "sha256:bbb"},
		{Name: "odd", Digest: "sha256:ccc", RenovateVersion: strp("1.0/../x y")},
		{Name: "dots", Digest: "sha256:ddd", RenovateVersion: strp("..")},
	}
	for _, tc := range []struct {
		name     string
		template string
		want     []string
		absent   []string
	}{
		{"default template", "https://github.com/renovatebot/renovate/tree/{version}/docs/usage",
			[]string{
				`href="https://github.com/renovatebot/renovate/tree/45.3.2/docs/usage"`,
				`<td data-testid="about-cli-version">pending</td>`,
				`<code data-testid="about-digest">sha256:bbb</code>`,
				`href="https://github.com/renovatebot/renovate/tree/1.0%2F..%2Fx%20y/docs/usage"`,
				`<td data-testid="about-cli-version">..</td>`,
				`href="https://github.com/renovatebot/renovate/tree/45.3.2"`,
				`data-testid="agpl-notice"`, "AGPL-3.0-only",
				`data-testid="about-version">v-test<`, `data-testid="about-revision">abc123<`,
			},
			[]string{"tree/../docs", "tree/..\"", "/tree//docs"}},
		{"custom template", "https://docs.example.com/renovate/{version}/",
			[]string{`href="https://docs.example.com/renovate/45.3.2/"`}, []string{"tree/45.3.2/docs/usage"}},
	} {
		cfg := config.Defaults()
		cfg.UI.CLIDocsURLTemplate = tc.template
		f := &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &auth.Session{Mode: "oidc"}}
		h, _, _ := newUI(t, Options{Config: cfg, Auth: f, Services: &fakeServices{pools: pools}, Revision: "abc123"})
		w := get(h, "/ui/about")
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", tc.name, w.Code)
		}
		checkBody(t, tc.name, body, tc.want, tc.absent)
		if strings.Count(body, `data-testid="cli-docs-link"`) != 2 {
			t.Errorf("%s: %d documentation links, want 2", tc.name, strings.Count(body, `data-testid="cli-docs-link"`))
		}
		for _, file := range []string{plumbline.License, plumbline.ThirdPartyNotices} {
			first := strings.SplitN(file, "\n", 2)[0]
			if !strings.Contains(body, first) {
				t.Errorf("%s: the page has no %q", tc.name, first)
			}
		}
	}
	f := &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &auth.Session{Mode: "oidc"}}
	h, _, _ := newUI(t, Options{Auth: f, Services: &fakeServices{poolsErr: errors.New("down")}})
	if w := get(h, "/ui/about"); w.Code != http.StatusInternalServerError {
		t.Errorf("pools do not answer: %d", w.Code)
	}
}

// Spec 8.6 "Dark and light mode" (EE-189, FR-UI-010): each page loads the
// classic script theme-init.js in the head (before the first paint) and
// has the theme toggle with the values light, dark and system, hidden until
// the module theme.js shows it.
func TestThemeHooks(t *testing.T) {
	f := &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &auth.Session{Mode: "oidc"}}
	h, _, _ := newUI(t, Options{Auth: f, Services: &fakeServices{}})
	initJS, _ := assetURL("theme-init.js")
	themeJS, _ := assetURL("theme.js")
	for _, path := range []string{"/ui/account", "/ui/about", "/ui/sign-in", "/ui/nope"} {
		body := get(h, path).Body.String()
		head, _, ok := strings.Cut(body, "</head>")
		if !ok || !strings.Contains(head, `<script src="`+initJS+`"></script>`) {
			t.Errorf("%s: theme-init.js is not a classic script in the head", path)
		}
		checkBody(t, path, body, []string{
			`<span id="theme" data-testid="theme" hidden>`, `<option value="system">`, `<option value="light">`, `<option value="dark">`,
			`<script type="module" src="` + themeJS + `"></script>`,
		}, nil)
	}
}

// Spec 8.6 "Screens": the navigation shows the admin screens only with
// the system grant and the Organizations screen only with a scope; the
// Packages screen (M5) is not there.
func TestNav(t *testing.T) {
	ids := func(items []NavItem) (out []string) {
		for _, it := range items {
			if it.Active {
				out = append(out, "*"+it.ID)
				continue
			}
			out = append(out, it.ID)
		}
		return out
	}
	for _, tc := range []struct {
		p      *auth.Principal
		scoped bool
		path   string
		want   string
	}{
		{uiPrincipal(auth.RoleAdmin), true, "/ui/admin/queues", "orgs packages *queues limits api-keys sessions audit account about"},
		// Spec 8.6 (M5 Q-37): the Packages entry for the system grant; the
		// organization path keeps Organizations active; org:write alone
		// has no entry (the link is on the Repositories screen).
		{uiPrincipal(auth.RoleAdmin), true, "/ui/packages", "orgs *packages queues limits api-keys sessions audit account about"},
		{uiPrincipal(auth.RoleAdmin), true, "/ui/orgs/acme/-/packages", "*orgs packages queues limits api-keys sessions audit account about"},
		{scoped(false, auth.Grant{Scope: auth.ScopeOrgWrite, Org: "acme"}), true, "/ui/orgs/acme/-/packages", "*orgs account about"},
		{uiPrincipal(auth.RoleViewer), true, "/ui/repos/acme/web/-/jobs", "*orgs account about"},
		{uiPrincipal(auth.RoleOperator), true, "/ui/", "*orgs account about"},
		// Spec 8.6 rules: a user without a role and without a GitHub scope
		// sees only the Account page (About gives this user the 403 page).
		{uiPrincipal(""), false, "/ui/account", "*account"},
		{nil, false, "/ui/account", "*account"},
	} {
		if got := strings.Join(ids(navFor(tc.p, tc.scoped, tc.path)), " "); got != tc.want {
			t.Errorf("%v %s: nav %q, want %q", tc.p, tc.path, got, tc.want)
		}
	}
}

// Spec 8.6 rules (M4 Q-62): a table with pages has a "Next" link with the
// cursor of Spec 7.2 and a "First" link, keeps the filters and drops the
// result value; ui.pageSize gives the rows.
func TestPager(t *testing.T) {
	for _, tc := range []struct {
		target, next string
		want         Pager
	}{
		{"/ui/orgs/acme", "c2", Pager{Next: "/ui/orgs/acme?cursor=c2"}},
		{"/ui/orgs/acme?status=failed&cursor=c2&result=queued", "c3",
			Pager{First: "/ui/orgs/acme?status=failed", Next: "/ui/orgs/acme?cursor=c3&status=failed"}},
		{"/ui/orgs/acme?cursor=c3", "", Pager{First: "/ui/orgs/acme"}},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.target, nil)
		if got := pagerFor(r, tc.next); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.target, got, tc.want)
		}
	}
	cfg := config.Defaults()
	_, u, _ := newUI(t, Options{Config: cfg})
	if u.pageSize() != 20 {
		t.Errorf("pageSize = %d, want the default 20", u.pageSize())
	}
	cfg.UI.PageSize = 7
	if u.pageSize() != 7 {
		t.Errorf("pageSize = %d, want 7", u.pageSize())
	}
	if cursorOf(httptest.NewRequest(http.MethodGet, "/ui/?cursor=abc", nil)) != "abc" {
		t.Error("cursorOf")
	}
}
