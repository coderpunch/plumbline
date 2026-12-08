package github

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"
)

// The OAuth web flow of a GitHub App (Spec 8.5 mode github and the account
// link): GET /login/oauth/authorize and POST /login/oauth/access_token at
// the web root (platform.webUrl). The fake signs in a user of Config.Users
// without a page and mints a user token "ghu_..." that the user-token
// routes of users.go accept for that user.

// OAuthConfig sets up the OAuth web flow of the fake.
type OAuthConfig struct {
	// ClientID and ClientSecret of the App. Defaults "Iv1.fakeclient" and
	// "oauth-secret".
	ClientID, ClientSecret string
	// RedirectURI is the registered callback URL; empty: any.
	RedirectURI string
	// ExpiresIn is the lifetime of a minted user token (the App setting
	// "expire user authorization tokens"); 0: no expiry, and the answer has
	// no expires_in (GitHub documentation "Refreshing user access tokens").
	ExpiresIn time.Duration
	// RequirePKCE refuses an authorization request without an S256
	// challenge.
	RequirePKCE bool
}

// OAuthRequest is one recorded request of the OAuth routes. It holds no
// client secret, code or token.
type OAuthRequest struct {
	Method, Path        string
	ClientID            string
	RedirectURI         string
	State               string
	CodeChallenge       string
	CodeChallengeMethod string
	Scope               string
	HasVerifier         bool
	Accept              string
}

type oauthCode struct {
	login       string
	redirectURI string
	challenge   string
	exp         time.Time
	used        bool
}

// OAuth is the OAuth web flow of a fake. It is an http.Handler for the web
// root; Start serves it on its own httptest server.
type OAuth struct {
	s   *Server
	cfg OAuthConfig

	// Server is the httptest server of Start; nil before.
	Server *httptest.Server

	mu       sync.Mutex
	signedIn string // login of the user who approves the next request
	authErrs []string
	tokErrs  []string
	codes    map[string]*oauthCode
	requests []OAuthRequest
	minted   map[string]time.Time // token → expiry (zero: none)
}

// NewOAuth returns the OAuth web flow of s. The first user of
// Config.Users approves the requests until SignInAs.
func (s *Server) NewOAuth(cfg OAuthConfig) *OAuth {
	if cfg.ClientID == "" {
		cfg.ClientID = "Iv1.fakeclient"
	}
	if cfg.ClientSecret == "" {
		cfg.ClientSecret = "oauth-secret"
	}
	o := &OAuth{s: s, cfg: cfg, codes: map[string]*oauthCode{}, minted: map[string]time.Time{}}
	s.mu.Lock()
	if len(s.cfg.Users) > 0 {
		o.signedIn = s.cfg.Users[0].Login
	}
	s.mu.Unlock()
	return o
}

// Start serves o on an httptest server for the test and returns the web
// URL (platform.webUrl). It closes at the end of the test.
func (o *OAuth) Start(t testing.TB) string {
	t.Helper()
	o.Server = httptest.NewServer(o)
	t.Cleanup(o.Server.Close)
	return o.Server.URL
}

// ClientID returns the client ID.
func (o *OAuth) ClientID() string { return o.cfg.ClientID }

// ClientSecret returns the client secret.
func (o *OAuth) ClientSecret() string { return o.cfg.ClientSecret }

// SignInAs makes the user with login approve the next requests.
func (o *OAuth) SignInAs(login string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.signedIn = login
}

// FailNextAuthorize makes the next authorization requests redirect back
// with the error parameter code, for example access_denied.
func (o *OAuth) FailNextAuthorize(codes ...string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.authErrs = append(o.authErrs, codes...)
}

// FailNextExchange makes the next code exchanges answer 200 with the error
// code, as GitHub does (for example bad_verification_code).
func (o *OAuth) FailNextExchange(codes ...string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tokErrs = append(o.tokErrs, codes...)
}

// OAuthRequests returns the recorded requests of the OAuth routes.
func (o *OAuth) OAuthRequests() []OAuthRequest {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.requests)
}

// Minted returns the user tokens that the flow minted, sorted.
func (o *OAuth) Minted() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]string, 0, len(o.minted))
	for t := range o.minted {
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

// ExpireToken makes the user-token routes refuse token with 401, as for an
// expired or revoked user token.
func (o *OAuth) ExpireToken(token string) {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	for i := range o.s.cfg.Users {
		if o.s.cfg.Users[i].Token == token {
			o.s.cfg.Users[i].Revoked = true
		}
	}
}

// ServeHTTP serves the two OAuth routes.
func (o *OAuth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/login/oauth/authorize":
		o.authorize(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/login/oauth/access_token":
		o.accessToken(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (o *OAuth) record(r *http.Request, v url.Values) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.requests = append(o.requests, OAuthRequest{
		Method: r.Method, Path: r.URL.Path, ClientID: v.Get("client_id"), RedirectURI: v.Get("redirect_uri"),
		State: v.Get("state"), CodeChallenge: v.Get("code_challenge"), CodeChallengeMethod: v.Get("code_challenge_method"),
		Scope: v.Get("scope"), HasVerifier: v.Get("code_verifier") != "", Accept: r.Header.Get("Accept"),
	})
}

func oauthRandom(prefix string) string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func (o *OAuth) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	o.record(r, q)
	if q.Get("client_id") != o.cfg.ClientID {
		http.Error(w, "unknown client_id", http.StatusNotFound)
		return
	}
	redirectURI := q.Get("redirect_uri")
	if redirectURI == "" {
		redirectURI = o.cfg.RedirectURI
	}
	u, err := url.Parse(redirectURI)
	if err != nil || !u.IsAbs() || (o.cfg.RedirectURI != "" && redirectURI != o.cfg.RedirectURI) {
		http.Error(w, "The redirect_uri is not associated with this application.", http.StatusBadRequest)
		return
	}
	back := func(v url.Values) {
		if s := q.Get("state"); s != "" {
			v.Set("state", s)
		}
		uq := u.Query()
		for k, vv := range v {
			uq[k] = vv
		}
		u.RawQuery = uq.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	o.mu.Lock()
	var injected string
	if len(o.authErrs) > 0 {
		injected, o.authErrs = o.authErrs[0], o.authErrs[1:]
	}
	login := o.signedIn
	o.mu.Unlock()
	switch {
	case injected != "":
		back(url.Values{"error": {injected}})
		return
	case q.Get("code_challenge") != "" && q.Get("code_challenge_method") != "S256",
		o.cfg.RequirePKCE && q.Get("code_challenge") == "":
		back(url.Values{"error": {"invalid_request"}})
		return
	}
	code := oauthRandom("")
	o.mu.Lock()
	o.codes[code] = &oauthCode{login: login, redirectURI: redirectURI, challenge: q.Get("code_challenge"), exp: time.Now().Add(10 * time.Minute)}
	o.mu.Unlock()
	back(url.Values{"code": {code}})
}

// tokenAnswer writes the answer of the token endpoint: JSON for Accept
// application/json, else form-encoded, as GitHub does. An error is 200
// with an error field (GitHub documentation "Troubleshooting OAuth app
// access token request errors").
func tokenAnswer(w http.ResponseWriter, r *http.Request, v map[string]any) {
	if r.Header.Get("Accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(v)
		return
	}
	f := url.Values{}
	for k, x := range v {
		b, _ := json.Marshal(x)
		var s string
		if json.Unmarshal(b, &s) != nil {
			s = string(b)
		}
		f.Set(k, s)
	}
	w.Header().Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	_, _ = w.Write([]byte(f.Encode()))
}

func (o *OAuth) accessToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	f := r.PostForm
	id, secret := f.Get("client_id"), f.Get("client_secret")
	if bid, bsecret, ok := r.BasicAuth(); ok {
		id, _ = url.QueryUnescape(bid)
		secret, _ = url.QueryUnescape(bsecret)
	}
	rec := url.Values{"client_id": {id}, "redirect_uri": {f.Get("redirect_uri")}}
	if f.Get("code_verifier") != "" {
		rec.Set("code_verifier", "x")
	}
	o.record(r, rec)
	fail := func(code string) { tokenAnswer(w, r, map[string]any{"error": code, "error_description": code}) }
	if id != o.cfg.ClientID || secret != o.cfg.ClientSecret {
		fail("incorrect_client_credentials")
		return
	}
	o.mu.Lock()
	var injected string
	if len(o.tokErrs) > 0 {
		injected, o.tokErrs = o.tokErrs[0], o.tokErrs[1:]
	}
	c, ok := o.codes[f.Get("code")]
	valid := ok && !c.used && time.Now().Before(c.exp)
	if ok {
		c.used = true
	}
	o.mu.Unlock()
	switch {
	case injected != "":
		fail(injected)
		return
	case !valid:
		fail("bad_verification_code")
		return
	case f.Get("redirect_uri") != "" && f.Get("redirect_uri") != c.redirectURI:
		fail("redirect_uri_mismatch")
		return
	case c.challenge != "" && pkceS256(f.Get("code_verifier")) != c.challenge:
		fail("bad_verification_code")
		return
	}
	token := oauthRandom("ghu_")
	o.s.mu.Lock()
	var user *User
	for i := range o.s.cfg.Users {
		if o.s.cfg.Users[i].Login == c.login {
			u := o.s.cfg.Users[i]
			user = &u
			break
		}
	}
	if user != nil {
		// The new token belongs to the same user: a copy of the user with
		// the token, so the user-token routes answer for it.
		user.Token, user.Revoked = token, false
		o.s.cfg.Users = append(o.s.cfg.Users, *user)
	}
	o.s.mu.Unlock()
	if user == nil {
		fail("bad_verification_code")
		return
	}
	ans := map[string]any{"access_token": token, "token_type": "bearer", "scope": ""}
	var exp time.Time
	if o.cfg.ExpiresIn > 0 {
		ans["expires_in"] = int(o.cfg.ExpiresIn.Seconds())
		ans["refresh_token"] = oauthRandom("ghr_")
		ans["refresh_token_expires_in"] = 15897600
		exp = time.Now().Add(o.cfg.ExpiresIn)
	}
	o.mu.Lock()
	o.minted[token] = exp
	o.mu.Unlock()
	tokenAnswer(w, r, ans)
}

// pkceS256 is the S256 challenge of verifier (RFC 7636 Section 4.2).
func pkceS256(verifier string) string {
	s := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(s[:])
}
