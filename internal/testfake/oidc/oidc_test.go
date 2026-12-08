package oidc

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

// The self tests of the fake (M4 plan SI-8, M4-W7): the fake must behave
// as the OIDC provider that the tests of Spec 8.5 assume.

func noRedirect(c *http.Client) *http.Client {
	cp := *c
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

// authorize runs the authorization request and returns the redirect URL.
func authorize(t *testing.T, p *Provider, q url.Values) *url.URL {
	t.Helper()
	resp, err := noRedirect(p.Client()).Get(p.Issuer() + EndpointAuthorize + "?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize: status %d", resp.StatusCode)
	}
	u, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestFlowWithGoOIDC(t *testing.T) {
	for _, tc := range []struct {
		name  string
		style oauth2.AuthStyle
		auth  string
		tls   bool
	}{
		{"basic", oauth2.AuthStyleInHeader, "basic", false},
		{"post", oauth2.AuthStyleInParams, "post", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := Start(t, Config{TLS: tc.tls, IssuerPath: "/realms/test", RedirectURIs: []string{"https://ui.example/oauth/oidc/callback"}})
			ctx := gooidc.ClientContext(context.Background(), p.Client())
			prov, err := gooidc.NewProvider(ctx, p.Issuer())
			if err != nil {
				t.Fatal(err)
			}
			var extra struct {
				EndSession string   `json:"end_session_endpoint"`
				Algs       []string `json:"id_token_signing_alg_values_supported"`
			}
			if err := prov.Claims(&extra); err != nil || extra.EndSession != p.Issuer()+EndpointLogout || len(extra.Algs) != 3 {
				t.Fatalf("discovery: %+v %v", extra, err)
			}
			cfg := oauth2.Config{ClientID: p.ClientID(), ClientSecret: p.ClientSecret(), Endpoint: prov.Endpoint(),
				RedirectURL: "https://ui.example/oauth/oidc/callback", Scopes: []string{"openid", "profile"}}
			cfg.Endpoint.AuthStyle = tc.style
			verifier := oauth2.GenerateVerifier()
			loc := authorize(t, p, mustQuery(cfg.AuthCodeURL("st", gooidc.Nonce("nn"), oauth2.S256ChallengeOption(verifier))))
			if loc.Query().Get("state") != "st" || loc.Query().Get("code") == "" {
				t.Fatalf("redirect %s", loc)
			}
			tok, err := cfg.Exchange(ctx, loc.Query().Get("code"), oauth2.VerifierOption(verifier))
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := tok.Extra("id_token").(string)
			idt, err := prov.Verifier(&gooidc.Config{ClientID: p.ClientID()}).Verify(ctx, raw)
			if err != nil {
				t.Fatal(err)
			}
			var c struct {
				Groups []string `json:"groups"`
				Name   string   `json:"preferred_username"`
			}
			if err := idt.Claims(&c); err != nil || idt.Nonce != "nn" || idt.Subject != "user-1" || c.Name != "alice" || c.Groups[0] != "k8s-admins" {
				t.Fatalf("claims %+v nonce %q %v", c, idt.Nonce, err)
			}
			// A code is single-use.
			if _, err := cfg.Exchange(ctx, loc.Query().Get("code"), oauth2.VerifierOption(verifier)); err == nil {
				t.Fatal("a second exchange of the code worked")
			}
			var got string
			for _, r := range p.Requests() {
				if r.Path == EndpointToken {
					got = r.ClientAuth
				}
			}
			if got != tc.auth {
				t.Fatalf("client auth %q, want %q", got, tc.auth)
			}
		})
	}
}

func mustQuery(raw string) url.Values {
	u, _ := url.Parse(raw)
	return u.Query()
}

func exchange(p *Provider, form url.Values) (int, string) {
	form.Set("grant_type", "authorization_code")
	req, _ := http.NewRequest(http.MethodPost, p.Issuer()+EndpointToken, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(p.ClientID(), p.ClientSecret())
	resp, err := p.Client().Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	n, _ := resp.Body.Read(buf)
	b.Write(buf[:n])
	return resp.StatusCode, b.String()
}

func TestTokenRefusals(t *testing.T) {
	p := Start(t, Config{})
	redirect := "https://ui.example/cb"
	newCode := func(challenge string) string {
		q := url.Values{"client_id": {p.ClientID()}, "redirect_uri": {redirect}, "response_type": {"code"}, "scope": {"openid"}, "state": {"s"}}
		if challenge != "" {
			q.Set("code_challenge", challenge)
			q.Set("code_challenge_method", "S256")
		}
		return authorize(t, p, q).Query().Get("code")
	}
	for _, tc := range []struct {
		name string
		form func() url.Values
		want int
	}{
		{"wrong verifier", func() url.Values {
			return url.Values{"code": {newCode(S256("right"))}, "redirect_uri": {redirect}, "code_verifier": {"wrong"}}
		}, 400},
		{"missing verifier", func() url.Values {
			return url.Values{"code": {newCode(S256("right"))}, "redirect_uri": {redirect}}
		}, 400},
		{"other redirect_uri", func() url.Values {
			return url.Values{"code": {newCode("")}, "redirect_uri": {"https://evil.example/cb"}}
		}, 400},
		{"unknown code", func() url.Values { return url.Values{"code": {"nope"}, "redirect_uri": {redirect}} }, 400},
		{"right verifier", func() url.Values {
			return url.Values{"code": {newCode(S256("right"))}, "redirect_uri": {redirect}, "code_verifier": {"right"}}
		}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, body := exchange(p, tc.form()); got != tc.want {
				t.Fatalf("status %d (%s), want %d", got, body, tc.want)
			}
		})
	}
	// A wrong client secret is invalid_client.
	req, _ := http.NewRequest(http.MethodPost, p.Issuer()+EndpointToken, strings.NewReader("grant_type=authorization_code&code=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(p.ClientID(), "wrong")
	resp, err := p.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", resp.StatusCode)
	}
}

func TestAuthorizeErrors(t *testing.T) {
	p := Start(t, Config{RequirePKCE: true})
	base := url.Values{"client_id": {p.ClientID()}, "redirect_uri": {"https://ui.example/cb"}, "response_type": {"code"}, "scope": {"openid"}, "state": {"s"},
		"code_challenge": {S256("v")}, "code_challenge_method": {"S256"}}
	p.FailNextAuthorize("access_denied")
	if u := authorize(t, p, base); u.Query().Get("error") != "access_denied" || u.Query().Get("state") != "s" || u.Query().Get("code") != "" {
		t.Fatalf("injected error: %s", u)
	}
	noPKCE := url.Values{"client_id": {p.ClientID()}, "redirect_uri": {"https://ui.example/cb"}, "response_type": {"code"}, "scope": {"openid"}}
	if u := authorize(t, p, noPKCE); u.Query().Get("error") != "invalid_request" {
		t.Fatalf("without PKCE: %s", u)
	}
	if u := authorize(t, p, base); u.Query().Get("code") == "" {
		t.Fatalf("after the error: %s", u)
	}
}

func TestLogoutAndFailures(t *testing.T) {
	p := Start(t, Config{})
	resp, err := noRedirect(p.Client()).Get(p.Issuer() + EndpointLogout + "?client_id=plumbline&post_logout_redirect_uri=" + url.QueryEscape("https://ui.example/ui/sign-in"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "https://ui.example/ui/sign-in" {
		t.Fatalf("logout: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if l := p.Logouts(); len(l) != 1 || l[0].ClientID != "plumbline" || l[0].IDTokenHint != "" {
		t.Fatalf("logouts %+v", l)
	}
	p.FailNext(EndpointDiscovery, http.StatusServiceUnavailable)
	if _, err := gooidc.NewProvider(gooidc.ClientContext(context.Background(), p.Client()), p.Issuer()); err == nil {
		t.Fatal("discovery worked with an injected 503")
	}
	if _, err := gooidc.NewProvider(gooidc.ClientContext(context.Background(), p.Client()), p.Issuer()); err != nil {
		t.Fatal(err)
	}
	q := Start(t, Config{NoEndSession: true, OmitAlgs: true})
	prov, err := gooidc.NewProvider(gooidc.ClientContext(context.Background(), q.Client()), q.Issuer())
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]any
	_ = prov.Claims(&extra)
	if _, ok := extra["end_session_endpoint"]; ok {
		t.Fatal("end_session_endpoint with NoEndSession")
	}
	if _, ok := extra["id_token_signing_alg_values_supported"]; ok {
		t.Fatal("algorithms with OmitAlgs")
	}
}

func TestMintAndRotate(t *testing.T) {
	p := Start(t, Config{})
	ctx := gooidc.ClientContext(context.Background(), p.Client())
	keys := gooidc.NewRemoteKeySet(ctx, p.Issuer()+EndpointJWKS)
	verify := func(raw string, algs ...string) error {
		_, err := gooidc.NewVerifier(p.Issuer(), keys, &gooidc.Config{ClientID: p.ClientID(), SupportedSigningAlgs: algs}).Verify(ctx, raw)
		return err
	}
	c := Claims{"sub": "s"}
	for _, tc := range []struct {
		name string
		o    MintOptions
		ok   bool
	}{
		{"RS256", MintOptions{}, true},
		{"RS384", MintOptions{Alg: "RS384"}, true},
		{"ES256", MintOptions{Alg: "ES256"}, true},
		{"no kid", MintOptions{Kid: "-"}, true},
		{"wrong key", MintOptions{WrongKey: true}, false},
		{"none", MintOptions{Alg: "none"}, false},
		{"HS256", MintOptions{Alg: "HS256"}, false},
		{"expired", MintOptions{Exp: time.Now().Add(-time.Hour)}, false},
		{"other iss", MintOptions{Iss: "https://evil.example"}, false},
		{"other aud", MintOptions{Aud: []string{"other"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := p.Mint(c, tc.o)
			if err != nil {
				t.Fatal(err)
			}
			if err := verify(raw, "RS256", "RS384", "ES256", "HS256"); (err == nil) != tc.ok {
				t.Fatalf("verify: %v, want ok %v", err, tc.ok)
			}
		})
	}
	old := p.Kid("RS256")
	kid, err := p.RotateKey("RS256")
	if err != nil || kid == old || p.Kid("RS256") != kid {
		t.Fatalf("rotate: %s %s %v", old, kid, err)
	}
	raw, _ := p.Mint(c, MintOptions{})
	jws, err := jose.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || jws.Signatures[0].Header.KeyID != kid {
		t.Fatalf("kid after the rotation: %v", err)
	}
	if err := verify(raw, "RS256"); err != nil {
		t.Fatalf("a token of the new key: %v", err)
	}
	if p.JWKSFetches() < 2 {
		t.Fatalf("JWKS fetches %d", p.JWKSFetches())
	}
}
