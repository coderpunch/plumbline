package oidcmode

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/audit"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	fakeoidc "github.com/coderpunch/plumbline/internal/testfake/oidc"
	"github.com/coderpunch/plumbline/internal/uiauth"
	"github.com/coderpunch/plumbline/internal/uiauth/oidcdisc"
	"github.com/coderpunch/plumbline/internal/uiauth/uiauthtest"
)

const publicURL = "https://plumbline.example"

type env struct {
	p     *fakeoidc.Provider
	m     *OIDC
	store *uiauthtest.Store
	keys  *uiauthtest.Sealer
	now   time.Time
	// result is the count result that the last callback recorded (Spec
	// 8.1, Spec 10.10.22).
	result string
}

func newEnv(t *testing.T, pc fakeoidc.Config) *env {
	t.Helper()
	if pc.RedirectURIs == nil {
		pc.RedirectURIs = []string{publicURL + CallbackPath}
	}
	pc.RequirePKCE = true
	p := fakeoidc.Start(t, pc)
	cfg := &config.Config{}
	cfg.UI.SignInModes = []string{"oidc"}
	cfg.UI.PublicURL = publicURL + "/"
	cfg.UI.SessionAge = 12 * time.Hour
	cfg.UI.OIDC = config.UIOIDC{IssuerURL: config.URL(p.Issuer()), ClientID: p.ClientID(), Scopes: []string{"openid", "profile"}, GroupsClaim: "groups"}
	cfg.RBAC.OIDCGroups = map[string]string{"k8s-admins": "admin"}
	keys := uiauthtest.NewSealer(7)
	store := uiauthtest.NewStore(keys)
	e := &env{p: p, store: store, keys: keys, now: time.Now()}
	store.Now = func() time.Time { return e.now }
	e.m = New(Options{Config: cfg, ClientSecret: config.NewSecret(p.ClientSecret()), Store: store, Keys: keys,
		HTTPClient: p.Client(), Now: func() time.Time { return e.now }})
	return e
}

func cookieOf(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// start runs GET /oauth/oidc/start and returns the authorization URL and
// the auth cookie.
func (e *env) start(t *testing.T, ret string) (*url.URL, *http.Cookie) {
	t.Helper()
	rec := httptest.NewRecorder()
	e.m.Start(rec, httptest.NewRequest(http.MethodGet, StartPath+"?return="+url.QueryEscape(ret), nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("start: %d", rec.Code)
	}
	u, _ := url.Parse(rec.Header().Get("Location"))
	return u, cookieOf(rec, uiauth.CookieAuth)
}

// authorize follows the authorization URL at the fake and returns the
// callback query.
func (e *env) authorize(t *testing.T, u *url.URL) url.Values {
	t.Helper()
	c := e.p.Client()
	cp := *c
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := cp.Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if !strings.HasPrefix(loc.String(), publicURL+CallbackPath) {
		t.Fatalf("callback URL %s", loc)
	}
	return loc.Query()
}

func (e *env) callback(q url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	return e.callbackCtx(q, func(ctx context.Context) context.Context { return ctx }, cookies...)
}

// callbackCtx is callback with the request context of wrap.
func (e *env) callbackCtx(q url.Values, wrap func(context.Context) context.Context, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, CallbackPath+"?"+q.Encode(), nil)
	r = r.WithContext(wrap(r.Context()))
	for _, c := range cookies {
		if c != nil {
			r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
	}
	ctx, result := uiauth.WithCallbackResult(r.Context())
	rec := httptest.NewRecorder()
	e.m.Callback(rec, r.WithContext(ctx))
	e.result = result()
	return rec
}

// Spec 8.5 mode oidc steps 1 to 6, Spec 8.7 cookies: the full flow with
// PKCE S256, the session row and the 303 to the checked return path.
func TestFlow(t *testing.T) {
	e := newEnv(t, fakeoidc.Config{})
	u, ac := e.start(t, "/ui/repos/acme/app/-/jobs?x=1")
	q := u.Query()
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" ||
		q.Get("scope") != "openid profile" || len(q.Get("state")) < 22 || len(q.Get("nonce")) < 22 || q.Get("redirect_uri") != publicURL+CallbackPath {
		t.Fatalf("authorization URL %s", u)
	}
	if ac == nil || !ac.Secure || !ac.HttpOnly || ac.SameSite != http.SameSiteLaxMode || ac.MaxAge != 600 || ac.Path != "/" {
		t.Fatalf("auth cookie %+v", ac)
	}
	// An old session cookie of the browser: the new session replaces it
	// (Spec 8.5 step 5).
	old, _, err := e.store.Create(context.Background(), uiauth.NewSession{Mode: Mode, Subject: "oidc:x#old", ExpiresAt: e.now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	rec := e.callback(e.authorize(t, u), ac, &http.Cookie{Name: uiauth.CookieSession, Value: old})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/ui/repos/acme/app/-/jobs?x=1" {
		t.Fatalf("callback %d %s", rec.Code, rec.Header().Get("Location"))
	}
	// Spec 8.1, Spec 10.10.22: the callback counts ok.
	if e.result != "ok" {
		t.Fatalf("count result %q", e.result)
	}
	if c := cookieOf(rec, uiauth.CookieAuth); c == nil || c.MaxAge >= 0 {
		t.Fatalf("auth cookie not deleted: %+v", c)
	}
	sc := cookieOf(rec, uiauth.CookieSession)
	if sc == nil || sc.Value == old {
		t.Fatal("no new session cookie")
	}
	s, _, _, err := e.store.Lookup(context.Background(), sc.Value)
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode != Mode || s.Subject != oidcdisc.Subject(e.p.Issuer(), "user-1") || s.DisplayName != "alice" ||
		!slices.Equal(s.Roles, []string{auth.RoleAdmin}) || !slices.Equal(s.Groups, []string{"k8s-admins"}) || !s.ExpiresAt.Equal(e.now.Add(12*time.Hour)) {
		t.Fatalf("session %+v", s)
	}
	if _, _, _, err := e.store.Lookup(context.Background(), old); err == nil {
		t.Fatal("the old session stays")
	}
	last := e.store.Audit[len(e.store.Audit)-1]
	if last.Action != audit.ActionSessionSignIn || last.Result != audit.ResultOK {
		t.Fatalf("audit %+v", last)
	}
	// The token request used the client secret and the verifier.
	for _, r := range e.p.Requests() {
		if r.Path == fakeoidc.EndpointToken && r.ClientAuth == "" {
			t.Fatal("token request without client authentication")
		}
	}
}

// Spec 8.7 "Return path" at the start of the flow.
func TestStartReturnPath(t *testing.T) {
	e := newEnv(t, fakeoidc.Config{})
	for _, ret := range []string{"https://evil.example/", "//evil.example", "/ui/../admin", "/other", ""} {
		u, ac := e.start(t, ret)
		rec := e.callback(e.authorize(t, u), ac)
		if rec.Header().Get("Location") != "/ui/" {
			t.Errorf("return %q gave %q", ret, rec.Header().Get("Location"))
		}
	}
}

func lastDenied(t *testing.T, s *uiauthtest.Store) audit.Row {
	t.Helper()
	for i := len(s.Audit) - 1; i >= 0; i-- {
		if s.Audit[i].Result == audit.ResultDenied {
			return s.Audit[i]
		}
	}
	t.Fatal("no denied row")
	return audit.Row{}
}

// Spec 8.3 causes of a denied session.sign-in row, and the 403 page.
func TestCallbackRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		pc      fakeoidc.Config
		run     func(t *testing.T, e *env) *httptest.ResponseRecorder
		cause   string
		subject bool
	}{
		{"no auth cookie", fakeoidc.Config{}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, _ := e.start(t, "/ui/")
			return e.callback(e.authorize(t, u))
		}, CauseAuthCookie, false},
		{"auth cookie of another purpose", fakeoidc.Config{}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, _ := e.start(t, "/ui/")
			st, _ := uiauth.NewAuthState(uiauth.PurposeGitHub, "/ui/", nil, e.now)
			st.State = u.Query().Get("state")
			v, _ := uiauth.SealAuth(e.keys, st)
			return e.callback(e.authorize(t, u), &http.Cookie{Name: uiauth.CookieAuth, Value: v})
		}, CauseAuthCookie, false},
		{"expired auth cookie", fakeoidc.Config{}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, ac := e.start(t, "/ui/")
			q := e.authorize(t, u)
			e.now = e.now.Add(601 * time.Second)
			return e.callback(q, ac)
		}, CauseAuthCookie, false},
		{"changed auth cookie", fakeoidc.Config{}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, ac := e.start(t, "/ui/")
			ac.Value = ac.Value[:len(ac.Value)-2] + "AA"
			return e.callback(e.authorize(t, u), ac)
		}, CauseAuthCookie, false},
		{"state", fakeoidc.Config{}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, ac := e.start(t, "/ui/")
			q := e.authorize(t, u)
			q.Set("state", "forged")
			return e.callback(q, ac)
		}, CauseState, false},
		{"idp error", fakeoidc.Config{}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			e.p.FailNextAuthorize("access_denied")
			u, ac := e.start(t, "/ui/")
			return e.callback(e.authorize(t, u), ac)
		}, CauseIdPError, false},
		{"exchange", fakeoidc.Config{}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, ac := e.start(t, "/ui/")
			q := e.authorize(t, u)
			q.Set("code", "forged")
			return e.callback(q, ac)
		}, CauseExchange, false},
		{"expired id token", fakeoidc.Config{TokenLife: -time.Second}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, ac := e.start(t, "/ui/")
			return e.callback(e.authorize(t, u), ac)
		}, CauseIDToken, false},
		{"id token without sub", fakeoidc.Config{}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			e.p.SetUser(fakeoidc.Claims{"preferred_username": "nosub"})
			u, ac := e.start(t, "/ui/")
			return e.callback(e.authorize(t, u), ac)
		}, CauseIDToken, false},
		{"nonce", fakeoidc.Config{}, func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, ac := e.start(t, "/ui/")
			q := u.Query()
			q.Set("nonce", "other-nonce")
			u.RawQuery = q.Encode()
			return e.callback(e.authorize(t, u), ac)
		}, CauseNonce, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.pc)
			rec := tc.run(t, e)
			if rec.Code != http.StatusForbidden || cookieOf(rec, uiauth.CookieSession) != nil {
				t.Fatalf("status %d", rec.Code)
			}
			// Spec 10.10.22: a refused callback counts invalid.
			if e.result != "invalid" {
				t.Fatalf("count result %q", e.result)
			}
			if c := cookieOf(rec, uiauth.CookieAuth); c == nil || c.MaxAge >= 0 {
				t.Fatal("the auth cookie is not deleted")
			}
			row := lastDenied(t, e.store)
			if row.Action != audit.ActionSessionSignIn || row.Details["cause"] != tc.cause || row.Details["mode"] != Mode || row.Actor != "unknown" {
				t.Fatalf("row %+v", row)
			}
			if (row.Target != "") != tc.subject {
				t.Fatalf("target %q", row.Target)
			}
			if n, _ := e.store.Count(ctx); n != 0 {
				t.Fatalf("%d sessions after a refusal", n)
			}
		})
	}
}

// Spec 8.5 step 4: "The allowed algorithms are the values of
// id_token_signing_alg_values_supported of the discovery document, else
// RS256."
func TestIDTokenAlgorithms(t *testing.T) {
	for _, tc := range []struct {
		name string
		pc   fakeoidc.Config
		ok   bool
	}{
		{"discovery list", fakeoidc.Config{Algs: []string{"ES256"}, SigningAlg: "ES256"}, true},
		{"no list, RS256", fakeoidc.Config{OmitAlgs: true}, true},
		{"no list, ES256 refused", fakeoidc.Config{OmitAlgs: true, Algs: []string{"RS256", "ES256"}, SigningAlg: "ES256"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.pc)
			u, ac := e.start(t, "/ui/")
			rec := e.callback(e.authorize(t, u), ac)
			if (rec.Code == http.StatusSeeOther) != tc.ok {
				t.Fatalf("status %d", rec.Code)
			}
		})
	}
}

// Spec 8.5: until the discovery works, the sign-in answers the 503 page;
// a fault writes no audit row (M4 critic C-11).
func TestDiscoveryFault(t *testing.T) {
	e := newEnv(t, fakeoidc.Config{})
	e.p.FailNext(fakeoidc.EndpointDiscovery, 503)
	rec := httptest.NewRecorder()
	e.m.Start(rec, httptest.NewRequest(http.MethodGet, StartPath, nil))
	if rec.Code != http.StatusServiceUnavailable || cookieOf(rec, uiauth.CookieAuth) != nil {
		t.Fatalf("start %d", rec.Code)
	}
	if _, err := e.m.SignOutURL(context.Background()); !oidcdisc.IsFault(err) {
		t.Fatalf("sign-out within the backoff: %v", err)
	}
	if len(e.store.Audit) != 0 {
		t.Fatal("an audit row for a fault")
	}
	if _, ok := e.m.EndSessionOrigin(context.Background()); ok {
		t.Fatal("an origin before the discovery")
	}
}

// Spec 8.1 and M4 critic C-11: a JWKS that Plumbline cannot get at the
// callback is a fault: the 503 page, no audit row, no session and no count
// result (no invalid count).
func TestCallbackJWKSFault(t *testing.T) {
	e := newEnv(t, fakeoidc.Config{})
	u, ac := e.start(t, "/ui/")
	q := e.authorize(t, u)
	e.p.FailNext(fakeoidc.EndpointJWKS, http.StatusServiceUnavailable)
	rec := e.callback(q, ac)
	if rec.Code != http.StatusServiceUnavailable || cookieOf(rec, uiauth.CookieSession) != nil {
		t.Fatalf("status %d", rec.Code)
	}
	if len(e.store.Audit) != 0 || e.result != "" {
		t.Fatalf("audit %+v, count result %q", e.store.Audit, e.result)
	}
}

// Spec 8.5 mode oidc sign-out: end_session_endpoint with client_id and
// post_logout_redirect_uri, no id_token_hint; /ui/sign-in without one.
func TestSignOutTarget(t *testing.T) {
	e := newEnv(t, fakeoidc.Config{})
	got := e.m.SignOutTarget(context.Background(), &auth.Session{Mode: Mode})
	u, err := url.Parse(got)
	if err != nil || !strings.HasPrefix(got, e.p.Issuer()+fakeoidc.EndpointLogout+"?") {
		t.Fatalf("target %q", got)
	}
	q := u.Query()
	if q.Get("client_id") != e.p.ClientID() || q.Get("post_logout_redirect_uri") != publicURL+"/ui/sign-in" || q.Has("id_token_hint") {
		t.Fatalf("query %v", q)
	}
	if o, ok := e.m.EndSessionOrigin(context.Background()); !ok || o != e.p.Server.URL {
		t.Fatalf("origin %q", o)
	}
	n := newEnv(t, fakeoidc.Config{NoEndSession: true})
	if got := n.m.SignOutTarget(context.Background(), nil); got != "" {
		t.Fatalf("without end_session_endpoint: %q", got)
	}
	if n.m.Name() != "oidc" {
		t.Fatal("name")
	}
}

// hangTransport holds each request whose path ends with suffix until the
// context of the request ends (a token endpoint that accepts the
// connection and does not answer) or release is closed; it sends other
// requests to base.
type hangTransport struct {
	base    http.RoundTripper
	suffix  string
	release chan struct{}
}

func (h hangTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, h.suffix) {
		return h.base.RoundTrip(r)
	}
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-h.release:
		return nil, errors.New("released by the test")
	}
}

// Spec 7.1 (a page has the write deadline of 30 s for the full response)
// and Spec 8.7 (the error pages show an error ID): a token endpoint that
// does not answer gets at most the callback budget (uiauth.CallbackTimeout,
// here shortened), so the denied row (cause exchange, Spec 8.3) and the
// 403 page come well before the write deadline. The default budget leaves
// room for one JWKS fetch of oidcdisc (10 s) inside the 30 s.
func TestCallbackTokenEndpointHangs(t *testing.T) {
	if uiauth.CallbackTimeout > 10*time.Second {
		t.Fatalf("uiauth.CallbackTimeout %v leaves no room in the 30 s write deadline", uiauth.CallbackTimeout)
	}
	if New(Options{Config: &config.Config{}}).callTimeout != uiauth.CallbackTimeout {
		t.Fatal("the default call timeout is not uiauth.CallbackTimeout")
	}
	e := newEnv(t, fakeoidc.Config{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	hc := *e.p.Client()
	hc.Transport = hangTransport{base: e.p.Client().Transport, suffix: fakeoidc.EndpointToken, release: release}
	e.m = New(Options{Config: e.m.o.Config, ClientSecret: e.m.o.ClientSecret, Store: e.store, Keys: e.keys,
		HTTPClient: &hc, Now: func() time.Time { return e.now }, CallTimeout: 300 * time.Millisecond})
	u, ac := e.start(t, "/ui/")
	q := e.authorize(t, u)
	done := make(chan *httptest.ResponseRecorder, 1)
	began := time.Now()
	go func() { done <- e.callback(q, ac) }()
	select {
	case rec := <-done:
		if rec.Code != http.StatusForbidden || cookieOf(rec, uiauth.CookieSession) != nil {
			t.Fatalf("status %d", rec.Code)
		}
		if row := lastDenied(t, e.store); row.Details["cause"] != CauseExchange {
			t.Fatalf("denied row %+v", row)
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Fatalf("the callback took %v", took)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the callback waits for a token endpoint that does not answer")
	}
}

// Spec 7.1 (a page has the write deadline of 30 s for the full response),
// Spec 8.1 and Spec 8.5 (an issuer that does not answer is a fault: the 503
// page, no audit row, no count), Spec 8.4 "Caches" (the lookup budget of a
// request ends 25 s after its start, 5 s before the write deadline) and M4
// round 5 (M4R5-SI-1, M4R5-SEC-1): every issuer call of the callback, also
// the discovery and the key fetch of the ID token check, ends at the
// earlier of the callback budget and the end of the lookup budget of the
// request. A session check of the Middleware that used most of the budget
// (a slow GET /user for a linked token) then still leaves the page inside
// the write deadline.
func TestCallbackRequestBudget(t *testing.T) {
	const left = 400 * time.Millisecond // of the request budget at the callback
	budget := func(ctx context.Context) context.Context {
		return restapi.WithLookupBudget(ctx, time.Now().Add(-restapi.AuthDeadline+left))
	}
	none := func(ctx context.Context) context.Context { return ctx }
	for _, tc := range []struct {
		name        string
		hang        string // the issuer path that does not answer
		otherCopy   bool   // the callback runs on a replica without the discovery
		wrap        func(context.Context) context.Context
		callTimeout time.Duration
	}{
		{"JWKS hangs, the budget ends", fakeoidc.EndpointJWKS, false, budget, 0},
		{"token endpoint hangs, the budget ends", fakeoidc.EndpointToken, false, budget, 0},
		{"discovery hangs on another replica, the budget ends", fakeoidc.EndpointDiscovery, true, budget, 0},
		{"JWKS hangs, the callback budget ends", fakeoidc.EndpointJWKS, false, none, left},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, fakeoidc.Config{})
			u, ac := e.start(t, "/ui/")
			q := e.authorize(t, u)
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			hc := *e.p.Client()
			hc.Transport = hangTransport{base: e.p.Client().Transport, suffix: tc.hang, release: release}
			m := New(Options{Config: e.m.o.Config, ClientSecret: e.m.o.ClientSecret, Store: e.store, Keys: e.keys,
				HTTPClient: &hc, Now: func() time.Time { return e.now }, CallTimeout: tc.callTimeout})
			if !tc.otherCopy {
				// This replica ran the start: its discovery works.
				if _, err := m.disc.Metadata(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			e.m = m
			done := make(chan *httptest.ResponseRecorder, 1)
			began := time.Now()
			go func() { done <- e.callbackCtx(q, tc.wrap, ac) }()
			select {
			case rec := <-done:
				if rec.Code != http.StatusServiceUnavailable || cookieOf(rec, uiauth.CookieSession) != nil {
					t.Fatalf("status %d", rec.Code)
				}
				if len(e.store.Audit) != 0 || e.result != "" {
					t.Fatalf("audit %+v, count result %q", e.store.Audit, e.result)
				}
				if took := time.Since(began); took > left+2*time.Second {
					t.Fatalf("the callback took %v", took)
				}
			case <-time.After(left + 4*time.Second):
				t.Fatal("the callback waits for the issuer after the end of its budget")
			}
		})
	}
}
