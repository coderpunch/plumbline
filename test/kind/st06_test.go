//go:build kind

package kind

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// st06Steps are the steps of browser/st06.mjs, in order.
var st06Steps = []string{"cookie-attributes", "csrf-form-without-token", "cross-site-form", "csp-oidc", "csp-gateway", "no-foreign-script"}

// TestST06 is the test of record of ST-06 "UI session" (Spec 13.2, Spec 8.7;
// FR-UI-004, FR-UI-015; M4 Q-94): the cookies have HttpOnly, Secure and
// SameSite=Lax; a POST, PUT, PATCH or DELETE under /ui or /oauth without the
// CSRF token gets 403, also on an unknown path; Sec-Fetch-Site cross-site
// and a foreign or null Origin get 403 even with the token; each answer has
// the Content-Security-Policy and the other headers of Spec 8.7, in the
// modes oidc and gateway; the fake gateway never passes on an
// X-Oidc-Id-Token of the client; and in the browser the pages load no
// script from another origin (browser/st06.mjs).
func TestST06(t *testing.T) {
	t.Run("cookies", testST06Cookies)
	t.Run("csrf", testST06CSRF)
	t.Run("headers", testST06Headers)
	t.Run("gateway-header", testST06GatewayHeader)
	t.Run("browser", func(t *testing.T) {
		r := startRelay(t)
		runBrowser(t, "st06", browserConfig(t, r, "st06"), st06Steps)
	})
}

// checkCookie checks the attributes of Spec 8.7 "Cookies": the prefix
// __Host- (Secure, Path=/, no Domain), HttpOnly and SameSite=Lax.
func checkCookie(t *testing.T, c *http.Cookie) {
	t.Helper()
	if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("cookie %s: Secure %v, HttpOnly %v, SameSite %v, Path %q, Domain %q; want true, true, Lax, /, none",
			c.Name, c.Secure, c.HttpOnly, c.SameSite, c.Path, c.Domain)
	}
}

// testST06Cookies follows an OIDC sign-in hop by hop: the start sets
// __Host-plb_auth with Max-Age=600, the callback sets __Host-plb_session.
func testST06Cookies(t *testing.T) {
	c := uiClient(t)
	hops := signInOIDC(t, c, "kt-admin")
	seen := map[string]bool{}
	for _, h := range hops {
		if !strings.HasPrefix(h.url, uiURL+"/") {
			continue
		}
		for _, ck := range h.cookies {
			if ck.MaxAge < 0 { // a deletion (Max-Age=0)
				continue
			}
			checkCookie(t, ck)
			seen[ck.Name] = true
			if ck.Name == "__Host-plb_auth" && ck.MaxAge != 600 {
				t.Errorf("__Host-plb_auth Max-Age %d, want 600", ck.MaxAge)
			}
		}
	}
	for _, name := range []string{"__Host-plb_auth", "__Host-plb_session"} {
		if !seen[name] {
			t.Errorf("the OIDC sign-in set no cookie %s", name)
		}
	}
}

// unsafeMethods are the methods of Spec 8.7 "CSRF".
var unsafeMethods = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

// csrfPaths are paths under /ui and /oauth, known and unknown. /ui itself is
// in the list: only GET and HEAD get its 308 (Spec 8.6 "Technology").
var csrfPaths = []string{
	"/ui", "/ui/sign-out", "/ui/account/unlink", "/ui/repos/" + repoLive + "/-/jobs/run", "/ui/admin/queues",
	"/ui/no-such-page", "/oauth/oidc/callback", "/oauth/github/link", "/oauth/no-such-path",
}

// send sends one request with a form body and returns the status.
func send(t *testing.T, c *http.Client, method, path string, form url.Values, hdr map[string]string) int {
	t.Helper()
	req, err := http.NewRequest(method, uiURL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func testST06CSRF(t *testing.T) {
	signedIn := uiClient(t)
	signInOIDC(t, signedIn, "kt-admin")
	anon := uiClient(t)
	sameOrigin := map[string]string{"Origin": uiURL, "Sec-Fetch-Site": "same-origin"}

	// 4 methods x /ui and /oauth without the token: 403, with and without a
	// session.
	for _, c := range []struct {
		name string
		cl   *http.Client
	}{{"session", signedIn}, {"no-session", anon}} {
		for _, m := range unsafeMethods {
			for _, p := range csrfPaths {
				if got := send(t, c.cl, m, p, url.Values{"action": {"run"}}, sameOrigin); got != http.StatusForbidden {
					t.Errorf("%s %s %s without the CSRF token: %d, want 403", c.name, m, p, got)
				}
			}
		}
	}

	token := csrfToken(t, signedIn, uiURL)
	// A token in the wrong place, or a foreign request with the token: 403.
	refused := []struct {
		name string
		hdr  map[string]string
	}{
		{"Sec-Fetch-Site cross-site", map[string]string{"Origin": uiURL, "Sec-Fetch-Site": "cross-site"}},
		{"foreign Origin", map[string]string{"Origin": "https://evil.kt.test"}},
		{"Origin null", map[string]string{"Origin": "null"}},
		{"Origin of the gateway release", map[string]string{"Origin": gwURL}},
	}
	for _, r := range refused {
		for _, m := range unsafeMethods {
			if got := send(t, signedIn, m, "/ui/sign-out", url.Values{"_csrf": {token}}, r.hdr); got != http.StatusForbidden {
				t.Errorf("%s %s /ui/sign-out with the token: %d, want 403", r.name, m, got)
			}
		}
	}
	if got := send(t, signedIn, http.MethodPost, "/ui/sign-out", url.Values{"_csrf": {"x" + token}}, sameOrigin); got != http.StatusForbidden {
		t.Errorf("POST /ui/sign-out with a wrong token: %d, want 403", got)
	}

	// The session survived each refusal; the token in X-CSRF-Token and the
	// form field are both accepted (control).
	_, body := get(t, signedIn, uiURL+"/ui/account", nil)
	if !strings.Contains(string(body), `data-testid="account-role"`) {
		t.Fatal("the session ended after a refused request")
	}
	if got := send(t, signedIn, http.MethodPost, "/ui/sign-out", nil, map[string]string{
		"Origin": uiURL, "Sec-Fetch-Site": "same-origin", "X-CSRF-Token": token}); got != http.StatusSeeOther {
		t.Errorf("POST /ui/sign-out with X-CSRF-Token: %d, want 303", got)
	}
}

// checkHeaders checks the headers of Spec 8.7 on one answer.
func checkHeaders(t *testing.T, what string, h http.Header) {
	t.Helper()
	want := map[string]string{
		"Content-Security-Policy":    expectedCSP,
		"Strict-Transport-Security":  "max-age=31536000",
		"X-Content-Type-Options":     "nosniff",
		"Referrer-Policy":            "same-origin",
		"Cross-Origin-Opener-Policy": "same-origin",
	}
	for k, v := range want {
		if got := h.Values(k); len(got) != 1 || got[0] != v {
			t.Errorf("%s: %s %q, want %q", what, k, got, v)
		}
	}
}

func testST06Headers(t *testing.T) {
	html := http.Header{"Accept": {"text/html"}}
	anon := uiClient(t)
	// 303 to the sign-in page, then the sign-in page (200).
	hops, _ := get(t, anon, uiURL+"/ui/", html)
	if len(hops) < 2 || hops[0].status != http.StatusSeeOther {
		t.Fatalf("GET /ui/ without a session: %d hops, first %d", len(hops), hops[0].status)
	}
	checkHeaders(t, "303 to the sign-in page", hops[0].header)
	checkHeaders(t, "sign-in page", hops[len(hops)-1].header)
	hops, _ = get(t, anon, uiURL+"/ui/", http.Header{"Accept": {"application/json"}})
	if hops[0].status != http.StatusUnauthorized {
		t.Errorf("GET /ui/ without a session, not HTML: %d, want 401", hops[0].status)
	}
	checkHeaders(t, "401", hops[0].header)

	c := uiClient(t)
	signInOIDC(t, c, "kt-admin")
	for _, p := range []struct {
		path   string
		status int
	}{{"/ui/", 200}, {"/ui/about", 200}, {"/ui/no-such-page", 404}, {"/oauth/no-such-path", 404}} {
		hops, _ := get(t, c, uiURL+p.path, html)
		last := hops[len(hops)-1]
		if last.status != p.status {
			t.Errorf("GET %s: %d, want %d", p.path, last.status, p.status)
		}
		checkHeaders(t, "GET "+p.path, last.header)
	}
	req, _ := http.NewRequest(http.MethodPost, uiURL+"/ui/sign-out", nil)
	req.Header.Set("Origin", uiURL)
	hops, _ = follow(t, c, req)
	if hops[0].status != http.StatusForbidden {
		t.Errorf("POST /ui/sign-out without the token: %d, want 403", hops[0].status)
	}
	checkHeaders(t, "403", hops[0].header)

	// Mode gateway: the same headers, with the end_session origin from the
	// discovery of the gateway issuer.
	setOIDCUser(t, "kt-admin")
	g := uiClient(t)
	for _, p := range []struct {
		path   string
		status int
	}{{"/ui/", 200}, {"/ui/no-such-page", 404}} {
		hops, _ := get(t, g, gwURL+p.path, html)
		last := hops[len(hops)-1]
		if last.status != p.status || !strings.HasPrefix(last.url, gwURL+"/") {
			t.Errorf("gateway GET %s: %d at %s, want %d", p.path, last.status, redactURL(last.url), p.status)
		}
		checkHeaders(t, "gateway GET "+p.path, last.header)
	}
}

// testST06GatewayHeader: the fake gateway drops an X-Oidc-Id-Token of the
// client (Spec 8.5 mode gateway; M4 Q-93): without a gateway session the
// request goes to the identity provider, even with a token header.
func testST06GatewayHeader(t *testing.T) {
	c := uiClient(t)
	req, _ := http.NewRequest(http.MethodGet, gwURL+"/ui/", nil)
	req.Header.Set(gwHeaderOID, "forged.token.value")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || loc == nil || !strings.HasPrefix(loc.String(), issuerURL+"/") {
		t.Errorf("gateway with a forged %s: %d to %s, want 302 to the issuer", gwHeaderOID, resp.StatusCode, redactURL(resp.Header.Get("Location")))
	}
}
