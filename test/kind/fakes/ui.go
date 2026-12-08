package main

// The outside services of the Web UI tests (Spec 13.1.3, Spec 13.2 KT-05 and
// ST-06, M4 Q-93). Test only.
//
//  3. The test OIDC provider of internal/testfake/oidc on its own TLS
//     listener: the issuer of the mode oidc of the release plumbline and of
//     the mode gateway of the release plumbline-gw.
//  4. The OAuth web flow of the fake GitHub (internal/testfake/github
//     OAuth) on its own TLS listener: platform.webUrl for the mode github and
//     the GitHub account link. Its tokens work on the user routes of the
//     GitHub API listener, because both use the same fake.
//  5. The fake gateway: a small proxy in front of the api role of the
//     release plumbline-gw. It keeps a cookie session, signs the user in at
//     the test OIDC provider and sends the ID token in X-Oidc-Id-Token, as
//     the OIDC filter of Envoy Gateway with forwardIDToken does (Spec 8.5
//     mode gateway, Spec 12.5). Its /oauth2/sign_out redirects to the
//     end_session_endpoint.
//
// The test hosts reach each listener under one host name and port, inside
// the cluster through a Service and from the host through a NodePort with
// the same port number (test/kind/README.md, "Web UI").

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	fake "github.com/coderpunch/plumbline/internal/testfake/github"
	oidcfake "github.com/coderpunch/plumbline/internal/testfake/oidc"
)

// The cookies of the fake gateway. They have their own names, so they never
// collide with the cookies of Plumbline (Spec 8.7), which the proxy passes
// through unchanged.
const (
	gwSessionCookie = "kt-gw-session"
	gwStateCookie   = "kt-gw-state"
)

// refreshBefore is the time before the expiry of the ID token at which the
// fake gateway gets a new one. The OIDC filter of Envoy Gateway does it
// with refreshToken: true (Spec 12.5.2, ADR-038).
const refreshBefore = 30 * time.Second

// gwSession is one signed-in browser of the fake gateway.
type gwSession struct {
	claims  oidcfake.Claims // the user claims of the sign-in (no iss, aud, iat, exp, nonce)
	idToken string
	exp     time.Time
}

// gateway is the fake gateway.
type gateway struct {
	idp      *oidcfake.Provider
	public   *url.URL // the origin of the browser, ui.publicUrl of plumbline-gw
	header   string   // ui.gateway.idTokenHeader
	upstream *httputil.ReverseProxy

	mu       sync.Mutex
	sessions map[string]*gwSession // by cookie value
	signIns  int
	signOuts int
}

func newGateway(idp *oidcfake.Provider, public, upstream, header string) (*gateway, error) {
	pu, err := url.Parse(public)
	if err != nil || pu.Scheme != "https" || pu.Host == "" {
		return nil, fmt.Errorf("gateway public URL %q is not an https origin", public)
	}
	uu, err := url.Parse(upstream)
	if err != nil || uu.Host == "" {
		return nil, fmt.Errorf("gateway upstream %q is not an absolute URL", upstream)
	}
	g := &gateway{idp: idp, public: pu, header: header, sessions: map[string]*gwSession{}}
	g.upstream = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(uu)
			// Envoy keeps the Host of the browser.
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
		},
		// The live log is a stream (Spec 8.6): send each write at once.
		FlushInterval: -1,
	}
	return g, nil
}

func randomToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (g *gateway) callbackURL() string { return g.public.String() + "/oauth2/callback" }

func (g *gateway) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/oauth2/callback":
		g.callback(w, r)
		return
	case "/oauth2/sign_out":
		g.signOut(w, r)
		return
	case "/oauth2/signed-out":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("<!doctype html><title>Signed out</title><p id=\"signed-out\">Signed out of the fake gateway.</p>\n"))
		return
	}
	s := g.session(r)
	if s == nil {
		g.startSignIn(w, r)
		return
	}
	token, err := g.fresh(s)
	if err != nil {
		log.Printf("fake gateway: refreshing the ID token: %v", err)
		http.Error(w, "fake gateway: token refresh failed", http.StatusBadGateway)
		return
	}
	// The filter drops a client-sent header and sets it from the session
	// (Spec 8.5 mode gateway).
	r.Header.Del(g.header)
	r.Header.Set(g.header, token)
	g.upstream.ServeHTTP(w, r)
}

// session returns the session of the gateway cookie, or nil.
func (g *gateway) session(r *http.Request) *gwSession {
	c, err := r.Cookie(gwSessionCookie)
	if err != nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sessions[c.Value]
}

// fresh returns the ID token of s, a new one when it expires within
// refreshBefore.
func (g *gateway) fresh(s *gwSession) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Until(s.exp) > refreshBefore {
		return s.idToken, nil
	}
	tok, err := g.idp.Mint(s.claims, oidcfake.MintOptions{})
	if err != nil {
		return "", err
	}
	claims, err := tokenClaims(tok)
	if err != nil {
		return "", err
	}
	s.idToken, s.exp = tok, claims.exp
	return tok, nil
}

// startSignIn redirects the browser to the authorization endpoint, as the
// filter does for a request without a session. The state cookie holds the
// state and the path to return to.
func (g *gateway) startSignIn(w http.ResponseWriter, r *http.Request) {
	state, verifier := randomToken(), randomToken()+randomToken()
	back := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		back += "?" + r.URL.RawQuery
	}
	g.setCookie(w, gwStateCookie, state+"|"+verifier+"|"+base64.RawURLEncoding.EncodeToString([]byte(back)), 600)
	q := url.Values{
		"response_type": {"code"}, "client_id": {g.idp.ClientID()}, "redirect_uri": {g.callbackURL()},
		"scope": {"openid profile"}, "state": {state}, "nonce": {randomToken()},
		"code_challenge": {oidcfake.S256(verifier)}, "code_challenge_method": {"S256"},
	}
	http.Redirect(w, r, g.idp.Issuer()+oidcfake.EndpointAuthorize+"?"+q.Encode(), http.StatusFound)
}

func (g *gateway) callback(w http.ResponseWriter, r *http.Request) {
	var state, verifier, backEnc string
	if c, err := r.Cookie(gwStateCookie); err == nil {
		if parts := strings.Split(c.Value, "|"); len(parts) == 3 {
			state, verifier, backEnc = parts[0], parts[1], parts[2]
		}
	}
	q := r.URL.Query()
	if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(q.Get("state"))) != 1 {
		http.Error(w, "fake gateway: state mismatch", http.StatusBadRequest)
		return
	}
	if e := q.Get("error"); e != "" {
		http.Error(w, "fake gateway: the identity provider answered "+e, http.StatusForbidden)
		return
	}
	tok, err := g.exchange(q.Get("code"), verifier)
	if err != nil {
		log.Printf("fake gateway: code exchange: %v", err)
		http.Error(w, "fake gateway: code exchange failed", http.StatusBadGateway)
		return
	}
	claims, err := tokenClaims(tok)
	if err != nil {
		http.Error(w, "fake gateway: bad ID token", http.StatusBadGateway)
		return
	}
	id := randomToken()
	g.mu.Lock()
	g.sessions[id] = &gwSession{claims: claims.user, idToken: tok, exp: claims.exp}
	g.signIns++
	g.mu.Unlock()
	g.setCookie(w, gwStateCookie, "", -1)
	g.setCookie(w, gwSessionCookie, id, 0)
	back := "/ui/"
	if b, err := base64.RawURLEncoding.DecodeString(backEnc); err == nil && strings.HasPrefix(string(b), "/") && !strings.HasPrefix(string(b), "//") {
		back = string(b)
	}
	http.Redirect(w, r, back, http.StatusFound)
}

// exchange runs the token request of the code flow against the provider in
// this process, with client_secret_post and the PKCE verifier.
func (g *gateway) exchange(code, verifier string) (string, error) {
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {g.callbackURL()},
		"client_id": {g.idp.ClientID()}, "client_secret": {g.idp.ClientSecret()}, "code_verifier": {verifier},
	}
	iu, err := url.Parse(g.idp.Issuer())
	if err != nil {
		return "", err
	}
	req := httptest.NewRequest(http.MethodPost, iu.Path+oidcfake.EndpointToken, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	g.idp.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return "", fmt.Errorf("token endpoint answered %d", rec.Code)
	}
	var ans struct {
		IDToken string `json:"id_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &ans); err != nil || ans.IDToken == "" {
		return "", errors.New("token answer has no id_token")
	}
	return ans.IDToken, nil
}

// signOut is the logout path of the filter: it ends the gateway session and
// redirects to the end_session_endpoint of the provider.
func (g *gateway) signOut(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(gwSessionCookie); err == nil {
		g.mu.Lock()
		delete(g.sessions, c.Value)
		g.mu.Unlock()
	}
	g.mu.Lock()
	g.signOuts++
	g.mu.Unlock()
	g.setCookie(w, gwSessionCookie, "", -1)
	q := url.Values{"client_id": {g.idp.ClientID()}, "post_logout_redirect_uri": {g.public.String() + "/oauth2/signed-out"}}
	http.Redirect(w, r, g.idp.Issuer()+oidcfake.EndpointLogout+"?"+q.Encode(), http.StatusFound)
}

// stats are the counters of GET /_fake/gateway.
func (g *gateway) stats() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return map[string]int{"sessions": len(g.sessions), "signIns": g.signIns, "signOuts": g.signOuts}
}

// idClaims are the parts of an ID token that the gateway reads.
type idClaims struct {
	user oidcfake.Claims
	exp  time.Time
}

// tokenClaims decodes the payload of an ID token of the provider in this
// process. The gateway does not check the signature: it got the token from
// its own provider. Plumbline checks it (Spec 8.5).
func tokenClaims(tok string) (idClaims, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return idClaims{}, errors.New("not a JWS")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return idClaims{}, err
	}
	var c oidcfake.Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return idClaims{}, err
	}
	exp, ok := c["exp"].(float64)
	if !ok {
		return idClaims{}, errors.New("no exp")
	}
	for _, k := range []string{"iss", "aud", "iat", "exp", "nbf", "nonce"} {
		delete(c, k)
	}
	return idClaims{user: c, exp: time.Unix(int64(exp), 0)}, nil
}

// uiAdmin adds the record and control views of the UI fakes under /_fake/
// of the GitHub API listener (the NodePort of the tests):
//
//	POST /_fake/oidc/user        body: the claims of the next sign-ins (sub, preferred_username, groups)
//	GET  /_fake/oidc/logouts     the calls of the end_session_endpoint
//	GET  /_fake/oidc/requests    the requests of the provider
//	POST /_fake/oauth/signin?login=<login>  the GitHub user who approves the next OAuth requests
//	GET  /_fake/oauth/requests   the requests of the OAuth routes (no secret, code or token)
//	GET  /_fake/gateway          the counters of the fake gateway
func uiAdmin(mux *http.ServeMux, idp *oidcfake.Provider, oauth *fake.OAuth, gw *gateway) {
	mux.HandleFunc("POST /_fake/oidc/user", func(w http.ResponseWriter, r *http.Request) {
		var c oidcfake.Claims
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&c); err != nil || c["sub"] == nil {
			http.Error(w, "body: a JSON object with sub", http.StatusBadRequest)
			return
		}
		idp.SetUser(c)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /_fake/oidc/logouts", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, idp.Logouts()) })
	mux.HandleFunc("GET /_fake/oidc/requests", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, idp.Requests()) })
	mux.HandleFunc("POST /_fake/oauth/signin", func(w http.ResponseWriter, r *http.Request) {
		login := r.URL.Query().Get("login")
		if login == "" {
			http.Error(w, "login is required", http.StatusBadRequest)
			return
		}
		oauth.SignInAs(login)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /_fake/oauth/requests", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, oauth.OAuthRequests()) })
	mux.HandleFunc("GET /_fake/gateway", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, gw.stats()) })
}
