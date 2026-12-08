package main

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	oidcfake "github.com/coderpunch/plumbline/internal/testfake/oidc"
)

// TestFakeGateway checks the fake gateway of KT-05 and ST-06 (Spec 13.1.3
// "Fake gateway", M4 Q-93) without a cluster: a request without a session
// goes to the authorization endpoint with PKCE S256; the callback makes a
// session; the upstream gets the ID token in the header and never the
// header of the client; /oauth2/sign_out ends the session and redirects to
// the end_session_endpoint with client_id and post_logout_redirect_uri.
func TestFakeGateway(t *testing.T) {
	const header = "X-Oidc-Id-Token"
	var got []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Values(header)
		_, _ = w.Write([]byte("upstream " + r.URL.Path))
	}))
	defer upstream.Close()

	var gw *gateway
	front := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gw.ServeHTTP(w, r) }))
	defer front.Close()
	idp, err := oidcfake.New(oidcfake.Config{Issuer: "https://idp.test/realms/kt", ClientSecret: "s3cret", RequirePKCE: true})
	if err != nil {
		t.Fatal(err)
	}
	idp.SetUser(oidcfake.Claims{"sub": "u-1", "preferred_username": "ann", "groups": []any{"kt-admins"}})
	if gw, err = newGateway(idp, front.URL, upstream.URL, header); err != nil {
		t.Fatal(err)
	}

	jar, _ := cookiejar.New(nil)
	c := front.Client()
	c.Jar = jar
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	// 1. No session: 302 to the authorization endpoint with PKCE.
	resp, err := c.Get(front.URL + "/ui/orgs/kt?x=1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc.String(), "https://idp.test/realms/kt/authorize?") {
		t.Fatalf("no session: %d %s", resp.StatusCode, loc)
	}
	q := loc.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("redirect_uri") != front.URL+"/oauth2/callback" {
		t.Errorf("authorization request %v", q)
	}

	// 2. The provider answers with a code (the browser follows its 302).
	rec := httptest.NewRecorder()
	idp.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, loc.RequestURI(), nil))
	back, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || back.Path != "/oauth2/callback" {
		t.Fatalf("authorize: %d %s", rec.Code, back)
	}
	resp, err = c.Get(front.URL + back.RequestURI())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/ui/orgs/kt?x=1" {
		t.Fatalf("callback: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// 3. With the session: the upstream gets only the token of the session.
	req, _ := http.NewRequest(http.MethodGet, front.URL+"/ui/", nil)
	req.Header.Set(header, "forged")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(got) != 1 || got[0] == "forged" {
		t.Fatalf("proxied: %d, header %v", resp.StatusCode, got)
	}
	claims, err := tokenClaims(got[0])
	if err != nil || claims.user["sub"] != "u-1" || time.Until(claims.exp) <= refreshBefore {
		t.Errorf("token claims %+v %v", claims, err)
	}

	// 4. Sign-out: 302 to the end_session_endpoint; the session is gone.
	resp, err = c.Get(front.URL + "/oauth2/sign_out")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	out, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || out.Path != "/realms/kt/logout" ||
		out.Query().Get("client_id") != "plumbline" || out.Query().Get("post_logout_redirect_uri") != front.URL+"/oauth2/signed-out" {
		t.Errorf("sign-out: %d %s", resp.StatusCode, out)
	}
	if s := gw.stats(); s["sessions"] != 0 || s["signIns"] != 1 || s["signOuts"] != 1 {
		t.Errorf("stats %v", s)
	}
	resp, err = c.Get(front.URL + "/ui/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("after sign-out: %d, want 302 to the provider", resp.StatusCode)
	}

	// 5. A wrong state is refused.
	resp, err = c.Get(front.URL + "/oauth2/callback?code=x&state=wrong")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("wrong state: %d", resp.StatusCode)
	}
}

// TestFakeGatewayRefresh: a token that expires within refreshBefore is
// replaced by a new token for the same user (refreshToken: true of
// Spec 12.5.2).
func TestFakeGatewayRefresh(t *testing.T) {
	idp, err := oidcfake.New(oidcfake.Config{Issuer: "https://idp.test", TokenLife: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	gw, err := newGateway(idp, "https://gw.test", "http://up.test", "X-Oidc-Id-Token")
	if err != nil {
		t.Fatal(err)
	}
	old, err := idp.Mint(oidcfake.Claims{"sub": "u-2"}, oidcfake.MintOptions{Exp: time.Now().Add(5 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	s := &gwSession{claims: oidcfake.Claims{"sub": "u-2"}, idToken: old, exp: time.Now().Add(5 * time.Second)}
	tok, err := gw.fresh(s)
	if err != nil || tok == old {
		t.Fatalf("fresh: %v, same token %v", err, tok == old)
	}
	c, err := tokenClaims(tok)
	if err != nil || c.user["sub"] != "u-2" {
		t.Errorf("new token claims %+v %v", c, err)
	}
}
