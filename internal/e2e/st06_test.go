package e2e

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/uiauth"
)

// The CSP of Spec 8.7 with the defaults of ui.csp (Spec 9.2) and the
// form-action origins that the server adds.
func defaultCSP(formAction string) string {
	return "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data: https:; connect-src 'self'; " +
		"font-src 'self'; form-action " + formAction + "; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"
}

// Supports ST-06 (Spec 13.2; the test of record runs on kind with the
// browser): in process through apirole.BuildAPI,
//   - the cookies __Host-plb_auth and __Host-plb_session have HttpOnly,
//     Secure, SameSite=Lax and Path=/ without Domain (Spec 8.7 "Cookies");
//   - POST, PUT, PATCH and DELETE under /ui and /oauth without the CSRF
//     token get 403, with and without a session, also on unknown paths
//     (Spec 8.7 "CSRF": the check runs before the route lookup). The
//     path /ui itself is checked too: only GET and HEAD get the 308
//     (Spec 8.6 "Technology");
//   - the Content-Security-Policy is the literal of Spec 8.7 with the
//     defaults, and form-action adds the origin of the end_session_endpoint
//     once the discovery worked, on 200, 303, 401, 403 and 404 answers.
func TestST06UISession(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"oidc"}})
	b := e.browser()
	start, cb := b.signInOIDC("/ui/")
	expect(t, "callback", cb, http.StatusSeeOther)
	for _, c := range []*http.Cookie{b.setCookie(uiauth.CookieSession)} {
		checkSessionCookie(t, c)
	}
	authCookie := start.Header.Get("Set-Cookie")
	for _, attr := range []string{"Path=/", "Max-Age=600", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(authCookie, attr) {
			t.Errorf("auth cookie %q has no %s", authCookie, attr)
		}
	}
	if strings.Contains(strings.ToLower(authCookie), "domain=") {
		t.Errorf("auth cookie %q has a Domain", authCookie)
	}

	anon := e.browser()
	paths := []string{"/ui", "/ui?x=1", "/ui/sign-out", "/ui/admin/api-keys", "/ui/account/unlink", "/ui/does-not-exist",
		"/oauth/oidc/callback", "/oauth/github/start", "/oauth/does-not-exist", "/ui/repos/coderpunch/app/-/jobs/run"}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, p := range paths {
			for name, br := range map[string]*browser{"session": b, "no session": anon} {
				a := br.do(m, p, url.Values{"x": {"1"}}, nil)
				if a.StatusCode != http.StatusForbidden {
					t.Errorf("%s %s (%s) without the token: %d, want 403", m, p, name, a.StatusCode)
				}
			}
		}
	}
	// The session survived the refused requests.
	expect(t, "session after the matrix", b.get("/ui/account"), http.StatusOK)

	// CSP: the issuer has an end_session_endpoint; the sign-in ran the
	// discovery, so form-action has its origin (Spec 8.7).
	issuer, _ := url.Parse(e.idp.Issuer())
	want := defaultCSP("'self' " + issuer.Scheme + "://" + issuer.Host)
	for _, c := range []struct {
		name string
		br   *browser
		path string
		code int
	}{
		{"page", b, "/ui/account", http.StatusOK},
		{"no-role redirect", b, "/ui/", http.StatusSeeOther},
		{"404 page", b, "/ui/nope", http.StatusNotFound},
		{"sign-in redirect", anon, "/ui/", http.StatusSeeOther},
		{"sign-in page", anon, "/ui/sign-in", http.StatusOK},
		{"oauth redirect", anon, "/oauth/oidc/start", http.StatusSeeOther},
	} {
		a := c.br.get(c.path)
		if a.StatusCode != c.code {
			t.Errorf("%s: %d, want %d", c.name, a.StatusCode, c.code)
		}
		if got := a.Header.Get("Content-Security-Policy"); got != want {
			t.Errorf("%s: CSP\n%q\nwant\n%q", c.name, got, want)
		}
		for h, v := range map[string]string{"X-Content-Type-Options": "nosniff", "Referrer-Policy": "same-origin",
			"Cross-Origin-Opener-Policy": "same-origin"} {
			if a.Header.Get(h) != v {
				t.Errorf("%s: %s %q, want %q", c.name, h, a.Header.Get(h), v)
			}
		}
		if a.Header.Get("Plumbline-Request-Id") == "" {
			t.Errorf("%s: no Plumbline-Request-Id", c.name)
		}
	}
	a := anon.do(http.MethodPost, "/ui/sign-out", nil, nil)
	expect(t, "403 page", a, http.StatusForbidden)
	if got := a.Header.Get("Content-Security-Policy"); got != want {
		t.Errorf("403 page: CSP %q", got)
	}
	a = anon.do(http.MethodGet, "/ui/", nil, map[string]string{"Accept": "text/event-stream"})
	expect(t, "401 page", a, http.StatusUnauthorized)
	if got := a.Header.Get("Content-Security-Policy"); got != want {
		t.Errorf("401 page: CSP %q", got)
	}
	// No page links a script of another origin (Spec 8.7; the browser part
	// is KT-05/ST-06 on kind).
	page := b.get("/ui/account").body
	for _, frag := range strings.Split(page, "<script")[1:] {
		tag, _, _ := strings.Cut(frag, ">")
		if !strings.Contains(tag, ` src="/ui/static/`) {
			t.Errorf("a script that is not a static file of the UI: <script%.80s", frag)
		}
	}
}

// Supports ST-06 (Spec 8.7 "Content Security Policy"): an issuer without
// an end_session_endpoint adds no origin, and custom ui.csp values replace
// the defaults.
func TestST06CustomCSP(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"gateway"},
		UI:      "csp:\n  formAction: \"'self' https://forms.example\"\n  imgSrc: \"'self'\"\n  connectSrc: \"'self' https://events.example\"\n",
		Gateway: "signOutPath: https://auth.example/oauth2/sign_out\n"})
	b := e.browser()
	a := b.get("/ui/")
	issuer, _ := url.Parse(e.idp.Issuer())
	// The discovery runs in the background; the first answer has the
	// origins it knows.
	want := "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self' https://events.example; " +
		"font-src 'self'; form-action 'self' https://forms.example " + issuer.Scheme + "://" + issuer.Host +
		" https://auth.example; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"
	wantNoDisc := strings.Replace(want, " "+issuer.Scheme+"://"+issuer.Host, "", 1)
	if got := a.Header.Get("Content-Security-Policy"); got != want && got != wantNoDisc {
		t.Errorf("CSP\n%q\nwant\n%q", got, want)
	}
}
