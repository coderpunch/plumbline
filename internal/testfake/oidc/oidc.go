// Package oidc is a fake OpenID Connect provider for the tests of the UI
// sign-in (Spec 8.5 modes oidc and gateway, Spec 13.2 IT-23, ST-05, KT-05):
// discovery with end_session_endpoint, a JWKS with RS256, RS384 and ES256
// keys and key rotation, the authorization endpoint with code, state, nonce
// and PKCE S256, error injection, the token endpoint with
// client_secret_basic and client_secret_post, single-use codes and the
// verifier check, a logout endpoint that records client_id and
// post_logout_redirect_uri, and Mint for the ID tokens of a Gateway.
//
// Test only. Start serves it on an httptest server for one Go test; New
// returns the handler for a command (test/kind/fakes) that serves it itself.
package oidc

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// Claims are the claims of an ID token.
type Claims map[string]any

// Config sets up a fake provider.
type Config struct {
	// Issuer is the issuer URL. Start sets it to the URL of the httptest
	// server plus IssuerPath when it is empty; New needs it.
	Issuer string
	// IssuerPath is the path of the issuer under the server root for Start,
	// for example "/realms/h3x" (Keycloak form). Default "".
	IssuerPath string
	// ClientID and ClientSecret of the client. Defaults "plumbline" and
	// "client-secret".
	ClientID, ClientSecret string
	// RedirectURIs are the registered redirect URIs; empty: any.
	RedirectURIs []string
	// Algs are the keys of the JWKS and the values of
	// id_token_signing_alg_values_supported. Default RS256, RS384, ES256.
	Algs []string
	// OmitAlgs leaves id_token_signing_alg_values_supported out of the
	// discovery document.
	OmitAlgs bool
	// SigningAlg signs the ID tokens of the token endpoint. Default RS256.
	SigningAlg string
	// NoEndSession leaves end_session_endpoint out of discovery.
	NoEndSession bool
	// RequirePKCE refuses an authorization request without a challenge.
	RequirePKCE bool
	// TokenLife is the lifetime of an ID token. Default 5 minutes.
	TokenLife time.Duration
	// TLS makes Start serve HTTPS with the httptest certificate.
	TLS bool
}

// MintOptions change a token of Mint (the cases of ST-05).
type MintOptions struct {
	// Alg is the alg of the header: a key alg of the JWKS (default
	// RS256), "none" (no signature) or "HS256" (signed with the DER of the
	// RS256 public key: the key confusion attack).
	Alg string
	// Kid replaces the kid of the header; "-" leaves the kid out.
	Kid string
	// WrongKey signs with a new key that the JWKS does not have, with the
	// kid of the JWKS key of Alg.
	WrongKey bool
	// Exp is the expiry; zero: now + TokenLife. NoExp leaves it out.
	Exp   time.Time
	NoExp bool
	// Nbf is the not-before time; zero: none.
	Nbf time.Time
	// Iss replaces the issuer.
	Iss string
	// Aud replaces the audience (a string or a []string); nil: ClientID.
	Aud any
}

// Request is one recorded request.
type Request struct {
	Method, Path string
	Query        url.Values
	// ClientAuth is "basic", "post" or "" at the token endpoint.
	ClientAuth string
}

// Logout is one recorded call of the end-session endpoint.
type Logout struct {
	ClientID, PostLogoutRedirectURI, IDTokenHint string
}

type key struct {
	alg  string
	kid  string
	priv crypto.Signer
}

type code struct {
	redirectURI string
	nonce       string
	challenge   string
	claims      Claims
	exp         time.Time
	used        bool
}

// Provider is a fake OpenID Connect provider. It is safe for concurrent
// use.
type Provider struct {
	// Server is the httptest server of Start; nil for New.
	Server *httptest.Server

	cfg    Config
	prefix string // the path of the issuer

	mu          sync.Mutex
	keys        map[string]*key // by alg
	nextKid     int
	user        Claims
	codes       map[string]*code
	authErrs    []string
	failures    map[string][]int // endpoint name → statuses
	requests    []Request
	jwksFetches int
	logouts     []Logout
}

// The endpoint names of FailNext and the paths under the issuer.
const (
	EndpointDiscovery = "/.well-known/openid-configuration"
	EndpointAuthorize = "/authorize"
	EndpointToken     = "/token"
	EndpointJWKS      = "/jwks"
	EndpointLogout    = "/logout"
)

// DefaultUser are the claims of the signed-in user until SetUser.
func DefaultUser() Claims {
	return Claims{"sub": "user-1", "preferred_username": "alice", "groups": []any{"k8s-admins"}}
}

// New returns a provider for cfg.Issuer without a listener.
func New(cfg Config) (*Provider, error) {
	if cfg.Issuer == "" {
		return nil, errors.New("oidc fake: Config.Issuer is empty")
	}
	u, err := url.Parse(cfg.Issuer)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("oidc fake: issuer %q is not an absolute URL", cfg.Issuer)
	}
	if cfg.ClientID == "" {
		cfg.ClientID = "plumbline"
	}
	if cfg.ClientSecret == "" {
		cfg.ClientSecret = "client-secret"
	}
	if len(cfg.Algs) == 0 {
		cfg.Algs = []string{"RS256", "RS384", "ES256"}
	}
	if cfg.SigningAlg == "" {
		cfg.SigningAlg = "RS256"
	}
	if cfg.TokenLife == 0 {
		cfg.TokenLife = 5 * time.Minute
	}
	p := &Provider{
		cfg: cfg, prefix: strings.TrimSuffix(u.Path, "/"),
		keys: map[string]*key{}, user: DefaultUser(),
		codes: map[string]*code{}, failures: map[string][]int{},
	}
	for _, alg := range cfg.Algs {
		k, err := p.newKey(alg)
		if err != nil {
			return nil, err
		}
		p.keys[alg] = k
	}
	if _, ok := p.keys[cfg.SigningAlg]; !ok {
		return nil, fmt.Errorf("oidc fake: SigningAlg %s is not in Algs", cfg.SigningAlg)
	}
	return p, nil
}

// Start serves a new provider on an httptest server for the test. It
// closes at the end of the test.
func Start(t testing.TB, cfg Config) *Provider {
	t.Helper()
	var h handlerRef
	var srv *httptest.Server
	if cfg.TLS {
		srv = httptest.NewTLSServer(&h)
	} else {
		srv = httptest.NewServer(&h)
	}
	t.Cleanup(srv.Close)
	if cfg.Issuer == "" {
		cfg.Issuer = srv.URL + cfg.IssuerPath
	}
	p, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p.Server = srv
	h.p = p
	return p
}

// handlerRef lets Start create the server before the provider knows its
// issuer URL.
type handlerRef struct{ p *Provider }

func (h *handlerRef) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.p.ServeHTTP(w, r) }

// Issuer returns the issuer URL.
func (p *Provider) Issuer() string { return p.cfg.Issuer }

// ClientID returns the client ID.
func (p *Provider) ClientID() string { return p.cfg.ClientID }

// ClientSecret returns the client secret.
func (p *Provider) ClientSecret() string { return p.cfg.ClientSecret }

// Client returns an HTTP client that trusts the server of Start (also with
// TLS), or http.DefaultClient for New.
func (p *Provider) Client() *http.Client {
	if p.Server != nil {
		return p.Server.Client()
	}
	return http.DefaultClient
}

func (p *Provider) newKey(alg string) (*key, error) {
	var priv crypto.Signer
	var err error
	switch alg {
	case "RS256", "RS384", "RS512", "PS256", "PS384", "PS512":
		priv, err = rsa.GenerateKey(rand.Reader, 2048)
	case "ES256":
		priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "ES384":
		priv, err = ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	default:
		return nil, fmt.Errorf("oidc fake: unsupported alg %s", alg)
	}
	if err != nil {
		return nil, err
	}
	p.nextKid++
	return &key{alg: alg, kid: fmt.Sprintf("key-%d-%s", p.nextKid, strings.ToLower(alg)), priv: priv}, nil
}

// SetUser sets the claims of the next sign-ins (sub, preferred_username,
// groups and any other claim).
func (p *Provider) SetUser(c Claims) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.user = clone(c)
}

// FailNextAuthorize makes the next authorization requests redirect back
// with the error parameter code, for example access_denied.
func (p *Provider) FailNextAuthorize(codes ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.authErrs = append(p.authErrs, codes...)
}

// FailNext makes the next requests of endpoint (EndpointDiscovery,
// EndpointToken, EndpointJWKS, ...) answer the statuses.
func (p *Provider) FailNext(endpoint string, statuses ...int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failures[endpoint] = append(p.failures[endpoint], statuses...)
}

// RotateKey replaces the key of alg with a new key with a new kid; the
// JWKS then has only the new key. It returns the new kid.
func (p *Provider) RotateKey(alg string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	k, err := p.newKey(alg)
	if err != nil {
		return "", err
	}
	p.keys[alg] = k
	return k.kid, nil
}

// Kid returns the kid of the current key of alg.
func (p *Provider) Kid(alg string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if k, ok := p.keys[alg]; ok {
		return k.kid
	}
	return ""
}

// Requests returns the recorded requests.
func (p *Provider) Requests() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requests)
}

// JWKSFetches returns the number of JWKS requests.
func (p *Provider) JWKSFetches() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.jwksFetches
}

// Logouts returns the recorded calls of the end-session endpoint. The slice
// is never nil, so its JSON form is a list also before the first call (the
// kind admin route /_fake/oidc/logouts sends it as is).
func (p *Provider) Logouts() []Logout {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Logout{}, p.logouts...)
}

// Mint returns an ID token with the claims c plus iss, aud, iat and exp
// (as MintOptions say), signed as MintOptions say.
func (p *Provider) Mint(c Claims, o MintOptions) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mint(c, o)
}

// mint needs p.mu.
func (p *Provider) mint(c Claims, o MintOptions) (string, error) {
	now := time.Now()
	claims := clone(c)
	claims["iss"] = p.cfg.Issuer
	if o.Iss != "" {
		claims["iss"] = o.Iss
	}
	claims["aud"] = p.cfg.ClientID
	if o.Aud != nil {
		claims["aud"] = o.Aud
	}
	claims["iat"] = now.Unix()
	if !o.NoExp {
		exp := o.Exp
		if exp.IsZero() {
			exp = now.Add(p.cfg.TokenLife)
		}
		claims["exp"] = exp.Unix()
	}
	if !o.Nbf.IsZero() {
		claims["nbf"] = o.Nbf.Unix()
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	alg := o.Alg
	if alg == "" {
		alg = "RS256"
	}
	switch alg {
	case "none":
		h := map[string]any{"alg": "none", "typ": "JWT"}
		if o.Kid != "" && o.Kid != "-" {
			h["kid"] = o.Kid
		}
		hb, _ := json.Marshal(h)
		return b64(hb) + "." + b64(payload) + ".", nil
	case "HS256":
		rk, ok := p.keys["RS256"]
		if !ok {
			return "", errors.New("oidc fake: HS256 needs an RS256 key")
		}
		der, err := x509.MarshalPKIXPublicKey(rk.priv.Public())
		if err != nil {
			return "", err
		}
		kid := rk.kid
		if o.Kid != "" {
			kid = o.Kid
		}
		return sign(jose.HS256, der, kid, payload)
	}
	k, ok := p.keys[alg]
	if !ok {
		return "", fmt.Errorf("oidc fake: no key for %s", alg)
	}
	priv := k.priv
	if o.WrongKey {
		w, err := p.newKey(alg)
		if err != nil {
			return "", err
		}
		priv = w.priv
	}
	kid := k.kid
	if o.Kid != "" {
		kid = o.Kid
	}
	return sign(jose.SignatureAlgorithm(alg), priv, kid, payload)
}

func sign(alg jose.SignatureAlgorithm, priv any, kid string, payload []byte) (string, error) {
	var k any = priv
	if kid != "-" {
		k = jose.JSONWebKey{Key: priv, KeyID: kid, Algorithm: string(alg)}
	}
	s, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: k}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return "", err
	}
	jws, err := s.Sign(payload)
	if err != nil {
		return "", err
	}
	return jws.CompactSerialize()
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func clone(c Claims) Claims {
	out := make(Claims, len(c))
	for k, v := range c {
		out[k] = v
	}
	return out
}

func randomString() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return b64(b)
}

// ServeHTTP serves the endpoints under the path of the issuer.
func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, p.prefix)
	if !ok {
		http.NotFound(w, r)
		return
	}
	rec := Request{Method: r.Method, Path: path, Query: r.URL.Query()}
	if path == EndpointToken && r.Method == http.MethodPost {
		if _, _, ok := r.BasicAuth(); ok {
			rec.ClientAuth = "basic"
		} else if r.ParseForm() == nil && r.PostForm.Get("client_secret") != "" {
			rec.ClientAuth = "post"
		}
	}
	p.mu.Lock()
	p.requests = append(p.requests, rec)
	if path == EndpointJWKS {
		p.jwksFetches++
	}
	var fail int
	if q := p.failures[path]; len(q) > 0 {
		fail, p.failures[path] = q[0], q[1:]
	}
	p.mu.Unlock()
	if fail != 0 {
		http.Error(w, "injected failure", fail)
		return
	}
	switch {
	case path == EndpointDiscovery && r.Method == http.MethodGet:
		p.discovery(w)
	case path == EndpointJWKS && r.Method == http.MethodGet:
		p.jwks(w)
	case path == EndpointAuthorize && r.Method == http.MethodGet:
		p.authorize(w, r)
	case path == EndpointToken && r.Method == http.MethodPost:
		p.token(w, r)
	case path == EndpointLogout && r.Method == http.MethodGet:
		p.logout(w, r)
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (p *Provider) discovery(w http.ResponseWriter) {
	iss := p.cfg.Issuer
	d := map[string]any{
		"issuer":                                iss,
		"authorization_endpoint":                iss + EndpointAuthorize,
		"token_endpoint":                        iss + EndpointToken,
		"jwks_uri":                              iss + EndpointJWKS,
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
		"scopes_supported":                      []string{"openid", "profile", "email"},
	}
	if !p.cfg.OmitAlgs {
		d["id_token_signing_alg_values_supported"] = p.cfg.Algs
	}
	if !p.cfg.NoEndSession {
		d["end_session_endpoint"] = iss + EndpointLogout
	}
	writeJSON(w, http.StatusOK, d)
}

func (p *Provider) jwks(w http.ResponseWriter) {
	p.mu.Lock()
	set := jose.JSONWebKeySet{}
	for _, alg := range p.cfg.Algs {
		k := p.keys[alg]
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: k.priv.Public(), KeyID: k.kid, Algorithm: k.alg, Use: "sig"})
	}
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, set)
}

// redirectBack sends the browser to the redirect URI with the parameters.
func redirectBack(w http.ResponseWriter, r *http.Request, redirectURI string, params url.Values) {
	u, _ := url.Parse(redirectURI)
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	redirectURI := q.Get("redirect_uri")
	if q.Get("client_id") != p.cfg.ClientID {
		http.Error(w, "unknown client_id", http.StatusBadRequest)
		return
	}
	ru, err := url.Parse(redirectURI)
	if err != nil || !ru.IsAbs() || (len(p.cfg.RedirectURIs) > 0 && !slices.Contains(p.cfg.RedirectURIs, redirectURI)) {
		http.Error(w, "invalid redirect_uri", http.StatusBadRequest)
		return
	}
	state := q.Get("state")
	fail := func(code string) {
		v := url.Values{"error": {code}}
		if state != "" {
			v.Set("state", state)
		}
		redirectBack(w, r, redirectURI, v)
	}
	p.mu.Lock()
	var injected string
	if len(p.authErrs) > 0 {
		injected, p.authErrs = p.authErrs[0], p.authErrs[1:]
	}
	p.mu.Unlock()
	switch {
	case injected != "":
		fail(injected)
		return
	case q.Get("response_type") != "code":
		fail("unsupported_response_type")
		return
	case !slices.Contains(strings.Fields(q.Get("scope")), "openid"):
		fail("invalid_scope")
		return
	case q.Get("code_challenge") != "" && q.Get("code_challenge_method") != "S256":
		fail("invalid_request")
		return
	case p.cfg.RequirePKCE && q.Get("code_challenge") == "":
		fail("invalid_request")
		return
	}
	c := randomString()
	p.mu.Lock()
	p.codes[c] = &code{redirectURI: redirectURI, nonce: q.Get("nonce"), challenge: q.Get("code_challenge"),
		claims: clone(p.user), exp: time.Now().Add(time.Minute)}
	p.mu.Unlock()
	v := url.Values{"code": {c}}
	if state != "" {
		v.Set("state", state)
	}
	redirectBack(w, r, redirectURI, v)
}

func tokenError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

// S256 is the PKCE challenge of verifier (RFC 7636 Section 4.2).
func S256(verifier string) string {
	s := sha256.Sum256([]byte(verifier))
	return b64(s[:])
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	id, secret, basic := r.BasicAuth()
	if basic {
		// RFC 6749 Section 2.3.1: form-urlencoded in the Basic header.
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != p.cfg.ClientID || secret != p.cfg.ClientSecret {
		tokenError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	if r.PostForm.Get("grant_type") != "authorization_code" {
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.codes[r.PostForm.Get("code")]
	if !ok || c.used || time.Now().After(c.exp) {
		tokenError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	c.used = true
	if r.PostForm.Get("redirect_uri") != c.redirectURI {
		tokenError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	if c.challenge != "" && S256(r.PostForm.Get("code_verifier")) != c.challenge {
		tokenError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	claims := clone(c.claims)
	if c.nonce != "" {
		claims["nonce"] = c.nonce
	}
	idToken, err := p.mint(claims, MintOptions{Alg: p.cfg.SigningAlg})
	if err != nil {
		tokenError(w, http.StatusInternalServerError, "server_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": randomString(), "token_type": "Bearer",
		"expires_in": int(p.cfg.TokenLife.Seconds()), "id_token": idToken, "scope": "openid",
	})
}

func (p *Provider) logout(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	l := Logout{ClientID: q.Get("client_id"), PostLogoutRedirectURI: q.Get("post_logout_redirect_uri"), IDTokenHint: q.Get("id_token_hint")}
	p.mu.Lock()
	p.logouts = append(p.logouts, l)
	p.mu.Unlock()
	if l.PostLogoutRedirectURI != "" {
		if l.ClientID != p.cfg.ClientID {
			http.Error(w, "post_logout_redirect_uri needs the client_id", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, l.PostLogoutRedirectURI, http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("signed out\n"))
}
