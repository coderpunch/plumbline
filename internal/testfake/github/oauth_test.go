package github

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// The self tests of the OAuth web flow of the fake (M4 plan SI-9): the
// flow of Spec 8.5 mode github with x/oauth2, PKCE S256, single-use codes,
// the expiry of the user token and the user-token routes for the minted
// token.

func oauthAuthorize(t *testing.T, o *OAuth, authURL string) *url.URL {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize: %d", resp.StatusCode)
	}
	u, _ := url.Parse(resp.Header.Get("Location"))
	return u
}

func TestOAuthFlow(t *testing.T) {
	for _, tc := range []struct {
		name      string
		expiresIn time.Duration
	}{{"expiring token", 8 * time.Hour}, {"no expiry", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(t, Config{Users: fakeUsers})
			o := s.NewOAuth(OAuthConfig{RedirectURI: "https://ui.example/oauth/github/callback", ExpiresIn: tc.expiresIn, RequirePKCE: true})
			web := o.Start(t)
			o.SignInAs("reader")
			cfg := oauth2.Config{ClientID: o.ClientID(), ClientSecret: o.ClientSecret(), RedirectURL: "https://ui.example/oauth/github/callback",
				Endpoint: oauth2.Endpoint{AuthURL: web + "/login/oauth/authorize", TokenURL: web + "/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams}}
			v := oauth2.GenerateVerifier()
			loc := oauthAuthorize(t, o, cfg.AuthCodeURL("st", oauth2.S256ChallengeOption(v)))
			if loc.Query().Get("state") != "st" || loc.Query().Get("code") == "" {
				t.Fatalf("redirect %s", loc)
			}
			ctx := context.Background()
			tok, err := cfg.Exchange(ctx, loc.Query().Get("code"), oauth2.VerifierOption(v))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(tok.AccessToken, "ghu_") {
				t.Fatalf("token %q", tok.AccessToken[:4])
			}
			if got := tok.Expiry.IsZero(); got != (tc.expiresIn == 0) {
				t.Fatalf("expiry %v", tok.Expiry)
			}
			if tc.expiresIn > 0 && time.Until(tok.Expiry) < tc.expiresIn-time.Minute {
				t.Fatalf("expiry %v", tok.Expiry)
			}
			resp, body := userGet(t, s, tok.AccessToken, "/user")
			if resp.StatusCode != 200 || body.(map[string]any)["login"] != "reader" {
				t.Fatalf("GET /user with the minted token: %d %v", resp.StatusCode, body)
			}
			// The old token of the user still works; ExpireToken ends only
			// the minted one.
			o.ExpireToken(tok.AccessToken)
			if resp, _ := userGet(t, s, tok.AccessToken, "/user"); resp.StatusCode != 401 {
				t.Fatalf("expired token: %d", resp.StatusCode)
			}
			if resp, _ := userGet(t, s, "ghp_reader", "/user"); resp.StatusCode != 200 {
				t.Fatalf("PAT after ExpireToken: %d", resp.StatusCode)
			}
			// A code is single-use.
			if _, err := cfg.Exchange(ctx, loc.Query().Get("code"), oauth2.VerifierOption(v)); err == nil {
				t.Fatal("a second exchange worked")
			}
			reqs := o.OAuthRequests()
			if len(reqs) != 3 || reqs[0].CodeChallengeMethod != "S256" || reqs[0].Scope != "" || !reqs[1].HasVerifier {
				t.Fatalf("requests %+v", reqs)
			}
		})
	}
}

func TestOAuthRefusals(t *testing.T) {
	s := New(t, Config{Users: fakeUsers})
	o := s.NewOAuth(OAuthConfig{})
	web := o.Start(t)
	cfg := oauth2.Config{ClientID: o.ClientID(), ClientSecret: o.ClientSecret(), RedirectURL: "https://ui.example/cb",
		Endpoint: oauth2.Endpoint{AuthURL: web + "/login/oauth/authorize", TokenURL: web + "/login/oauth/access_token", AuthStyle: oauth2.AuthStyleInParams}}
	ctx := context.Background()

	o.FailNextAuthorize("access_denied")
	if loc := oauthAuthorize(t, o, cfg.AuthCodeURL("s")); loc.Query().Get("error") != "access_denied" || loc.Query().Get("state") != "s" {
		t.Fatalf("injected: %s", loc)
	}
	v := oauth2.GenerateVerifier()
	code := oauthAuthorize(t, o, cfg.AuthCodeURL("s", oauth2.S256ChallengeOption(v))).Query().Get("code")
	if _, err := cfg.Exchange(ctx, code, oauth2.VerifierOption("wrong")); err == nil {
		t.Fatal("a wrong verifier worked")
	}
	code = oauthAuthorize(t, o, cfg.AuthCodeURL("s")).Query().Get("code")
	bad := cfg
	bad.ClientSecret = "wrong"
	if _, err := bad.Exchange(ctx, code); err == nil {
		t.Fatal("a wrong client secret worked")
	}
	code = oauthAuthorize(t, o, cfg.AuthCodeURL("s")).Query().Get("code")
	o.FailNextExchange("bad_verification_code")
	if _, err := cfg.Exchange(ctx, code); err == nil {
		t.Fatal("an injected exchange error worked")
	}
	// The form answer without Accept: application/json.
	code = oauthAuthorize(t, o, cfg.AuthCodeURL("s")).Query().Get("code")
	resp, err := http.PostForm(web+"/login/oauth/access_token", url.Values{"client_id": {o.ClientID()}, "client_secret": {o.ClientSecret()}, "code": {code}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	f, _ := url.ParseQuery(string(b))
	if !strings.HasPrefix(f.Get("access_token"), "ghu_") || f.Get("expires_in") != "" {
		t.Fatalf("form answer %q", f.Encode()[:20])
	}
	if len(o.Minted()) != 1 {
		t.Fatalf("minted %d", len(o.Minted()))
	}
}
