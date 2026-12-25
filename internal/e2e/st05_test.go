package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	oidcfake "github.com/coderpunch/plumbline/internal/testfake/oidc"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

// ST-05 (Spec 13.2; Spec 8.5 mode gateway, the table of checks): a plain
// user header without a valid ID token, and ID tokens with a wrong
// signature, issuer or audience, an algorithm outside
// ui.gateway.signingAlgorithms, alg none, or an expiry more than
// ui.gateway.clockSkew ago each get 401, no ui_session row, no audit row
// and no Set-Cookie. A token that expired within the skew passes.
func TestST05GatewayTokenChecks(t *testing.T) {
	e := newUIEnv(t, uiEnvOptions{Modes: []string{"gateway"}, Gateway: "clockSkew: 30s\nsigningAlgorithms: [RS256]\n"})
	claims := func() oidcfake.Claims {
		return oidcfake.Claims{"sub": "st05", "preferred_username": "st05", "groups": []any{"plumbline-admins"}}
	}
	mint := func(o oidcfake.MintOptions) string {
		t.Helper()
		if o.Aud == nil {
			o.Aud = uiAudience
		}
		tok, err := e.idp.Mint(claims(), o)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	skew := 30 * time.Second
	iss := e.idp.Issuer()
	for _, c := range []struct {
		name string
		hdr  map[string]string
	}{
		{"no header", nil},
		{"only X-Forwarded-User", map[string]string{"X-Forwarded-User": "st05"}},
		{"other user headers", map[string]string{"X-Auth-Request-User": "st05", "X-Remote-User": "st05", "X-Forwarded-Email": "st05@example.com"}},
		{"not a JWT", map[string]string{uiGatewayHdr: "st05"}},
		{"wrong key", map[string]string{uiGatewayHdr: mint(oidcfake.MintOptions{WrongKey: true})}},
		{"issuer off by one character", map[string]string{uiGatewayHdr: mint(oidcfake.MintOptions{Iss: iss[:len(iss)-1] + "X"})}},
		{"audience without ui.gateway.audience", map[string]string{uiGatewayHdr: mint(oidcfake.MintOptions{Aud: "other-client"})}},
		{"RS384 with [RS256]", map[string]string{uiGatewayHdr: mint(oidcfake.MintOptions{Alg: "RS384"})}},
		{"alg none", map[string]string{uiGatewayHdr: mint(oidcfake.MintOptions{Alg: "none"})}},
		{"HS256 key confusion", map[string]string{uiGatewayHdr: mint(oidcfake.MintOptions{Alg: "HS256"})}},
		{"expired more than the skew ago", map[string]string{uiGatewayHdr: mint(oidcfake.MintOptions{Exp: time.Now().Add(-skew - time.Second)})}},
		{"no exp", map[string]string{uiGatewayHdr: mint(oidcfake.MintOptions{NoExp: true})}},
		{"not yet valid", map[string]string{uiGatewayHdr: mint(oidcfake.MintOptions{Nbf: time.Now().Add(skew + time.Minute)})}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := e.browser()
			a := b.do(http.MethodGet, "/ui/", nil, c.hdr)
			if a.StatusCode != http.StatusUnauthorized {
				t.Errorf("status %d, want 401", a.StatusCode)
			}
			if len(a.Header.Values("Set-Cookie")) != 0 {
				t.Errorf("Set-Cookie %q", a.Header.Values("Set-Cookie"))
			}
			// Spec 8.5: the 401 page of the mode gateway has a reload link.
			if !strings.Contains(a.body, `href="/ui/"`) {
				t.Errorf("the 401 page has no reload link")
			}
		})
	}
	if n := e.int(`SELECT count(*) FROM plumbline.ui_session`); n != 0 {
		t.Errorf("refused tokens made %d ui_session rows", n)
	}
	if n := e.int(`SELECT count(*) FROM plumbline.audit_log`); n != 0 {
		t.Errorf("refused tokens wrote %d audit rows", n)
	}
	// The positive boundary: an expiry 25 s ago is within the skew of 30 s.
	b := e.browser()
	b.gateway = mint(oidcfake.MintOptions{Exp: time.Now().Add(-skew + 5*time.Second)})
	a := b.get("/ui/")
	expect(t, "token within the skew", a, http.StatusOK)
	checkSessionCookie(t, b.setCookie(uiauth.CookieSession))
	// The UI never reads Authorization (Spec 8.1): a Bearer value with a
	// valid token is no Gateway header.
	b2 := e.browser()
	a = b2.do(http.MethodGet, "/ui/", nil, map[string]string{"Authorization": "Bearer " + mint(oidcfake.MintOptions{})})
	expect(t, "token in Authorization", a, http.StatusUnauthorized)
}
