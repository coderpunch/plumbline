package uiauth_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/audit"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/rbac"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
	"github.com/coderpunch/plumbline/internal/uiauth"
	"github.com/coderpunch/plumbline/internal/uiauth/uiauthtest"
)

const publicURL = "https://plumbline.example"

// fakeFlow is a FlowMode that records its calls.
type fakeFlow struct {
	name       string
	mu         sync.Mutex
	calls      []string
	signOut    string
	signOutErr error
	origin     string
}

func (f *fakeFlow) Name() string { return f.name }
func (f *fakeFlow) record(c string) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
}
func (f *fakeFlow) Start(w http.ResponseWriter, r *http.Request) {
	f.record("start")
	w.WriteHeader(http.StatusTeapot)
}
func (f *fakeFlow) Callback(w http.ResponseWriter, r *http.Request) {
	f.record("callback")
	w.WriteHeader(http.StatusTeapot)
}
func (f *fakeFlow) SignOutTarget(context.Context, *auth.Session) string { return f.signOut }

// oidcFlow is a fakeFlow with SignOutURL and EndSessionOrigin, as the mode
// oidc of group G2.
type oidcFlow struct{ *fakeFlow }

func (f oidcFlow) SignOutURL(context.Context) (string, error) { return f.signOut, f.signOutErr }
func (f oidcFlow) EndSessionOrigin(context.Context) (string, bool) {
	return f.origin, f.origin != ""
}

type fakeLinker struct{ got *auth.Session }

func (l *fakeLinker) Link(w http.ResponseWriter, _ *http.Request, s *auth.Session) {
	l.got = s
	w.WriteHeader(http.StatusTeapot)
}

// fakeGateway verifies tokens of the form "ok|<sub>|<group,group>"; "bad"
// is not valid, "down" is a fault of the issuer.
type fakeGateway struct{ origin string }

func (g fakeGateway) Verify(_ context.Context, raw string, _ time.Time) (uiauth.GatewayClaims, error) {
	switch {
	case raw == "down":
		return uiauth.GatewayClaims{}, errors.New("jwks fetch failed")
	case strings.HasPrefix(raw, "ok|"):
		p := strings.Split(raw, "|")
		var groups []string
		if p[2] != "" {
			groups = strings.Split(p[2], ",")
		}
		return uiauth.GatewayClaims{Issuer: "https://idp", Subject: p[1], PreferredUsername: p[1], Groups: groups,
			Alg: "RS256", Kid: "k1"}, nil
	}
	return uiauth.GatewayClaims{}, uiauth.ErrInvalidToken
}

func (g fakeGateway) EndSessionOrigin(context.Context) (string, bool) {
	return g.origin, g.origin != ""
}

// undecryptable is a Store whose tokens do not decrypt (Spec 8.5: no key
// line decrypts the stored token).
type undecryptable struct{ *uiauthtest.Store }

func (u undecryptable) Lookup(ctx context.Context, c string) (*auth.Session, *uiauth.PlatformTokenData, []byte, error) {
	s, _, h, err := u.Store.Lookup(ctx, c)
	return s, nil, h, err
}

type env struct {
	t      *testing.T
	cfg    *config.Config
	keys   *uiauthtest.Sealer
	store  *uiauthtest.Store
	svc    *uiauth.Service
	authz  auth.Authorizer
	oidc   oidcFlow
	github *fakeFlow
	linker *fakeLinker
	gh     *fakegh.Server
	reg    *prometheus.Registry
	logs   *bytes.Buffer
	now    time.Time
	pages  []int // statuses of the error pages
}

var (
	octo  = fakegh.User{ID: 11, Login: "octo", Token: "ghu_octo", Orgs: map[string]string{"acme": "admin"}}
	other = fakegh.User{ID: 12, Login: "other", Token: "ghu_other", Orgs: map[string]string{"acme": "member"}}
)

type envOpt func(*env, *uiauth.Options)

func newEnv(t *testing.T, modes []string, opts ...envOpt) *env {
	t.Helper()
	cfg := config.Defaults()
	cfg.UI.SignInModes = modes
	cfg.UI.PublicURL = publicURL
	cfg.UI.GitHub.ClientID = "Iv1.client"
	cfg.RBAC.OIDCGroups = map[string]string{"k8s-admins": auth.RoleAdmin, "ops": auth.RoleOperator, "view": auth.RoleViewer}
	cfg.RBAC.SystemAllowedUsers = []string{"octo"}
	cfg.RBAC.BypassUsers = []string{"other"}
	e := &env{t: t, cfg: cfg, keys: uiauthtest.NewSealer(3), now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC),
		reg: prometheus.NewRegistry(), logs: &bytes.Buffer{}}
	e.store = uiauthtest.NewStore(e.keys)
	e.store.Now = func() time.Time { return e.now }
	e.gh = fakegh.New(t, fakegh.Config{Users: []fakegh.User{octo, other}})
	m, err := metrics.NewAPI(e.reg, metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	g := rbac.New(rbac.Options{HTTP: e.gh.Client(), BaseURL: e.gh.Endpoint(), Config: cfg.RBAC, Now: func() time.Time { return e.now }})
	e.oidc = oidcFlow{&fakeFlow{name: "oidc", signOut: "https://idp/logout?client_id=x", origin: "https://idp"}}
	e.github = &fakeFlow{name: "github"}
	e.linker = &fakeLinker{}
	e.authz = g.Authorizer(auth.StaticAuthorizer{})
	o := uiauth.Options{Config: cfg, Keys: e.keys, Store: e.store, RBAC: g, Authorizer: e.authz,
		Metrics: m, Log: slog.New(slog.NewTextHandler(e.logs, nil)), Now: func() time.Time { return e.now },
		Modes: []uiauth.FlowMode{e.oidc, e.github}, Gateway: fakeGateway{origin: "https://idp"}, Linker: e.linker,
		ErrorPage: func(w http.ResponseWriter, _ *http.Request, status int) {
			e.pages = append(e.pages, status)
			w.WriteHeader(status)
		}}
	for _, f := range opts {
		f(e, &o)
	}
	e.svc, err = uiauth.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// session makes a session and returns its cookie.
func (e *env) session(mode, subject string, groups []string, tok *uiauth.PlatformTokenData) string {
	e.t.Helper()
	c, _, err := e.store.Create(context.Background(), uiauth.NewSession{Mode: mode, Subject: subject, Groups: groups,
		Token: tok, ExpiresAt: e.now.Add(12 * time.Hour)})
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

// seen is what the next handler saw.
type seen struct {
	called bool
	p      *auth.Principal
	s      *auth.Session
	csrf   string
	form   string
}

// do runs one request through Middleware and returns the response and
// what the next handler saw.
func (e *env) do(r *http.Request) (*httptest.ResponseRecorder, *seen) {
	sn := &seen{}
	h := e.svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sn.called = true
		sn.p, sn.s, sn.csrf = e.svc.PrincipalFrom(r.Context()), e.svc.SessionFrom(r.Context()), e.svc.CSRFTokenFrom(r.Context())
		if r.PostForm != nil {
			sn.form = r.PostForm.Get("v")
		}
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec, sn
}

func req(method, target, cookie string, hdr map[string]string, body string) *http.Request {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: uiauth.CookieSession, Value: cookie})
	}
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return r
}

func counter(t *testing.T, reg prometheus.Gatherer, result string) float64 {
	t.Helper()
	mfs, _ := reg.Gather()
	for _, mf := range mfs {
		if mf.GetName() != "plumbline_auth_requests_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			l := map[string]string{}
			for _, p := range m.GetLabel() {
				l[p.GetName()] = p.GetValue()
			}
			if l["scheme"] == "ui-session" && l["result"] == result {
				return m.GetCounter().GetValue()
			}
		}
	}
	var none dto.Metric
	return none.GetCounter().GetValue()
}

// ST-06 support, Spec 8.7 "CSRF" and "Order of the UI checks" steps 4 to
// 6: each POST, PUT, PATCH and DELETE under /ui and /oauth needs a
// same-origin request and the CSRF token of its session (header
// X-CSRF-Token or form field _csrf, constant-time compare); else 403. A
// POST without a session gets 403; the token of session A fails on B; a
// body above 1 MiB gets the 400 page; GET and HEAD need no token.
func TestGuardMatrix(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	a := e.session("oidc", "oidc:https://idp#a", []string{"view"}, nil)
	b := e.session("oidc", "oidc:https://idp#b", []string{"view"}, nil)
	tokA, tokB := e.keys.CSRFToken(a), e.keys.CSRFToken(b)
	same := map[string]string{"X-CSRF-Token": tokA}
	type tc struct {
		name   string
		cookie string
		hdr    map[string]string
		body   string
		want   int
	}
	cases := []tc{
		{"no session", "", map[string]string{"X-CSRF-Token": tokA}, "", 403},
		{"no token", a, nil, "", 403},
		{"token of session B", a, map[string]string{"X-CSRF-Token": tokB}, "", 403},
		{"header token", a, same, "", 200},
		{"form token", a, nil, "_csrf=" + url.QueryEscape(tokA) + "&v=1", 200},
		{"wrong form token", a, nil, "_csrf=x", 403},
		{"Sec-Fetch-Site cross-site", a, map[string]string{"X-CSRF-Token": tokA, "Sec-Fetch-Site": "cross-site"}, "", 403},
		{"Sec-Fetch-Site same-origin", a, map[string]string{"X-CSRF-Token": tokA, "Sec-Fetch-Site": "same-origin"}, "", 200},
		{"Origin other", a, map[string]string{"X-CSRF-Token": tokA, "Origin": "https://evil.example"}, "", 403},
		{"Origin null", a, map[string]string{"X-CSRF-Token": tokA, "Origin": "null"}, "", 403},
		{"Origin same", a, map[string]string{"X-CSRF-Token": tokA, "Origin": publicURL}, "", 200},
		{"body above 1 MiB", a, nil, "_csrf=" + tokA + "&v=" + strings.Repeat("x", 1<<20), 400},
		{"body above 1 MiB with header token", a, same, "v=" + strings.Repeat("x", 1<<20), 400},
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, path := range []string{"/ui/admin/queues", "/ui/no/such/path", "/oauth/github/callback", "/ui/static/app.css"} {
			for _, c := range cases {
				want := c.want
				if method == http.MethodDelete && c.body != "" && want == 200 {
					want = 403 // net/http reads no form of a DELETE: the header only
				}
				rec, sn := e.do(req(method, path, c.cookie, c.hdr, c.body))
				if rec.Code != want || sn.called != (want == 200) {
					t.Errorf("%s %s %s: status %d (next %v), want %d", method, path, c.name, rec.Code, sn.called, want)
				}
				if want == 200 && (sn.p == nil || sn.p.Subject != "oidc:https://idp#a") {
					t.Errorf("%s %s %s: principal %v", method, path, c.name, sn.p)
				}
			}
		}
	}
	// The form value stays readable for the handler.
	if _, sn := e.do(req(http.MethodPost, "/ui/x", a, nil, "_csrf="+url.QueryEscape(tokA)+"&v=kept")); sn.form != "kept" {
		t.Errorf("form value %q", sn.form)
	}
	// GET and HEAD never need the token; the context carries it for pages.
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		rec, sn := e.do(req(m, "/ui/", a, map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site"}, ""))
		if rec.Code != 200 || sn.csrf != tokA {
			t.Errorf("%s: %d csrf %q", m, rec.Code, sn.csrf)
		}
	}
	if counter(t, e.reg, "denied") == 0 || counter(t, e.reg, "ok") == 0 {
		t.Error("plumbline_auth_requests_total{scheme=ui-session} has no denied or ok count")
	}
}

// Spec 8.7 "Order of the UI checks" step 5 (M4 Q-15, Q-31): in the modes
// oidc and github a page request without a session gets 303 to the
// sign-in page with the checked return path, another GET or HEAD gets 401,
// an unsafe method 403; static files and the sign-in paths need no
// session; Spec 8.1: the Authorization header is ignored.
func TestUnauthenticatedCookieModes(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	html := map[string]string{"Accept": "text/html,application/xhtml+xml"}
	for _, c := range []struct {
		method, path string
		hdr          map[string]string
		want         int
		location     string
	}{
		{"GET", "/ui/orgs/acme?x=1", html, 303, "/ui/sign-in?return=%2Fui%2Forgs%2Facme%3Fx%3D1"},
		{"HEAD", "/ui/", html, 303, "/ui/sign-in?return=%2Fui%2F"},
		{"GET", "/ui/..%2fapi", html, 303, "/ui/sign-in?return=%2Fui%2F"},
		{"GET", "/ui/repos/a/b/-/jobs/1/log/stream", map[string]string{"Accept": "text/event-stream"}, 401, ""},
		{"GET", "/ui/", map[string]string{"Accept": "*/*", "Authorization": "Bearer ghu_octo"}, 401, ""},
		{"GET", "/oauth/github/link?return=/ui/account", html, 303, "/ui/sign-in?return=%2Fui%2F"},
		{"GET", "/ui/static/app.12345678.css", nil, 200, ""},
		{"GET", "/ui/sign-in", html, 200, ""},
		{"GET", "/oauth/oidc/start", html, 200, ""},
		{"GET", "/oauth/oidc/callback", html, 200, ""},
		{"GET", "/oauth/github/callback", html, 200, ""},
		{"POST", "/ui/sign-out", nil, 403, ""},
	} {
		rec, sn := e.do(req(c.method, c.path, "", c.hdr, ""))
		if rec.Code != c.want || rec.Header().Get("Location") != c.location {
			t.Errorf("%s %s: %d %q, want %d %q", c.method, c.path, rec.Code, rec.Header().Get("Location"), c.want, c.location)
		}
		if c.want == 200 && sn.p != nil {
			t.Errorf("%s: a principal without a session", c.path)
		}
	}
	// An invalid or unknown cookie is no session.
	rec, _ := e.do(req("GET", "/ui/", "not-a-cookie", html, ""))
	if rec.Code != 303 {
		t.Errorf("bad cookie: %d", rec.Code)
	}
	if counter(t, e.reg, "invalid") == 0 {
		t.Error("no invalid count")
	}
}

// Spec 8.1 AuthenticateUI: the cookie only; ErrUnauthenticated without
// one, also with an Authorization header.
func TestAuthenticateUI(t *testing.T) {
	e := newEnv(t, []string{"oidc"})
	r := req("GET", "/ui/", "", map[string]string{"Authorization": "Bearer " + octo.Token}, "")
	if _, _, err := e.svc.AuthenticateUI(context.Background(), r); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("err = %v", err)
	}
	c := e.session("oidc", "oidc:https://idp#a", []string{"ops"}, nil)
	p, s, err := e.svc.AuthenticateUI(context.Background(), req("GET", "/ui/", c, nil, ""))
	if err != nil || p.Kind != auth.KindUISession || p.Subject != "oidc:https://idp#a" || p.ActorKind != "oidc" ||
		p.System || len(p.Grants) != 1 || s.Roles[0] != auth.RoleOperator {
		t.Fatalf("AuthenticateUI = %+v %+v %v", p, s, err)
	}
}

// Spec 8.4 UI user rules and Spec 8.5 group map (M4 Q-25): the role comes
// from the stored groups with the current rbac.oidcGroups at each request;
// no mapped group gives no role and no grant. Spec 8.5 (M4 Q-28): a
// session whose mode is no longer in ui.signInModes is deleted with its
// cookie.
func TestRolesAndModeRemoval(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	c := e.session("oidc", "oidc:https://idp#a", []string{"view", "k8s-admins"}, nil)
	_, sn := e.do(req("GET", "/ui/", c, nil, ""))
	if !sn.p.System || sn.s.Roles[0] != auth.RoleAdmin {
		t.Fatalf("admin: %+v %+v", sn.p, sn.s)
	}
	e.cfg.RBAC.OIDCGroups = map[string]string{"view": auth.RoleViewer}
	_, sn = e.do(req("GET", "/ui/", c, nil, ""))
	if sn.p.System || len(sn.p.Grants) != 2 || sn.s.Roles[0] != auth.RoleViewer {
		t.Fatalf("after the map change: %+v %+v", sn.p, sn.s)
	}
	e.cfg.RBAC.OIDCGroups = map[string]string{}
	_, sn = e.do(req("GET", "/ui/account", c, nil, ""))
	if sn.p.System || len(sn.p.Grants) != 0 || len(sn.s.Roles) != 0 {
		t.Fatalf("no role: %+v", sn.p)
	}
	e.cfg.UI.SignInModes = []string{"github"}
	rec, _ := e.do(req("GET", "/ui/", c, nil, ""))
	if rec.Code != 401 || !strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("mode removed: %d %q", rec.Code, rec.Header().Get("Set-Cookie"))
	}
	if n, _ := e.store.Count(context.Background()); n != 0 {
		t.Fatal("the row of a removed mode stays")
	}
	for _, r := range e.store.Audit[1:] {
		t.Errorf("unexpected audit row %+v", r)
	}
}

// U-35 rule, Spec 8.5 mode github, Spec 8.4 UI user rules: a github
// session gets the allowlist (system) and the bypass list (org:write@*)
// and keeps its token for the RBAC calls; an oidc session with a link
// gets the token but no list.
func TestGitHubSessionGrants(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	for _, tc := range []struct {
		mode   string
		u      fakegh.User
		system bool
		grants int
	}{
		{"github", octo, true, 0},
		{"github", other, false, 1},
		{"oidc", octo, false, 0},
	} {
		c := e.session(tc.mode, "x:"+tc.u.Login, nil, &uiauth.PlatformTokenData{Token: tc.u.Token, UserID: tc.u.ID, Login: tc.u.Login})
		rec, sn := e.do(req("GET", "/ui/", c, nil, ""))
		if rec.Code != 200 || sn.p.System != tc.system || len(sn.p.Grants) != tc.grants || sn.p.Platform == nil || sn.p.Platform.Login != tc.u.Login {
			t.Errorf("%s %s: %d %+v", tc.mode, tc.u.Login, rec.Code, sn.p)
			continue
		}
		if tok, _, ok := auth.PlatformToken(sn.p); !ok || tok != tc.u.Token {
			t.Errorf("%s %s: no platform token in the principal", tc.mode, tc.u.Login)
		}
	}
}

// Spec 8.2 systemApiAllowedUser ("Plumbline resolves the user name from
// the platform token"), Spec 8.4 UI user rules ("An allowlist user gets
// system only after an identity check that is younger than the rbac
// lifetime") and the U-35 rule: a github session takes the login for the
// allowlist and the bypass list from the identity lookup of each request,
// not from the login stored at sign-in. After a rename of the GitHub
// account (same id, new login) the session keeps no system: at once for a
// System operation (the fresh identity check sees the new login,
// auth.ErrForbidden), and for every request once the identity entry is
// renewed.
func TestGitHubSessionRename(t *testing.T) {
	e := newEnv(t, []string{"github"})
	c := e.session("github", "github:11", nil, &uiauth.PlatformTokenData{Token: octo.Token, UserID: octo.ID, Login: octo.Login})
	rec, sn := e.do(req("GET", "/ui/", c, nil, ""))
	if rec.Code != 200 || !sn.p.System {
		t.Fatalf("before the rename: %d %+v", rec.Code, sn.p)
	}
	// GitHub user 11 renames the account octo to bob.
	e.gh.SetUser(fakegh.User{ID: 11, Login: octo.Login, Token: "ghu_octo-gone"})
	e.gh.AddUser(fakegh.User{ID: 11, Login: "bob", Token: octo.Token, Orgs: octo.Orgs})
	// The identity entry (rbac-identity 1h) is older than the rbac lifetime
	// (5m): the request still has the cached login, the System check does
	// not pass.
	e.now = e.now.Add(10 * time.Minute)
	rec, sn = e.do(req("GET", "/ui/", c, nil, ""))
	if rec.Code != 200 || sn.p == nil {
		t.Fatalf("after the rename: %d", rec.Code)
	}
	if err := e.authz.Check(context.Background(), sn.p, auth.Requirement{System: true}); sn.p.System && !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("System check after the rename: %v", err)
	}
	// The next request takes the renewed login: no system, no bypass.
	rec, sn = e.do(req("GET", "/ui/", c, nil, ""))
	if rec.Code != 200 || sn.p == nil || sn.p.System || len(sn.p.Grants) != 0 || sn.p.Platform == nil || sn.p.Platform.Login != "bob" {
		t.Fatalf("request after the rename: %d %+v", rec.Code, sn.p)
	}
	// Without the System check the identity entry expires (1h) too.
	f := newEnv(t, []string{"github"})
	fc := f.session("github", "github:11", nil, &uiauth.PlatformTokenData{Token: octo.Token, UserID: octo.ID, Login: octo.Login})
	if rec, sn := f.do(req("GET", "/ui/", fc, nil, "")); rec.Code != 200 || !sn.p.System {
		t.Fatalf("before the rename: %d %+v", rec.Code, sn.p)
	}
	f.gh.SetUser(fakegh.User{ID: 11, Login: octo.Login, Token: "ghu_octo-gone"})
	f.gh.AddUser(fakegh.User{ID: 11, Login: "bob", Token: octo.Token, Orgs: octo.Orgs})
	f.now = f.now.Add(2 * time.Hour)
	if rec, sn := f.do(req("GET", "/ui/", fc, nil, "")); rec.Code != 200 || sn.p == nil || sn.p.System || sn.p.Platform.Login != "bob" {
		t.Fatalf("after the identity lifetime: %d %+v", rec.Code, sn.p)
	}
}

// Spec 8.5 "Sessions" and Spec 8.3 (ADR-038): a stored token that no key
// line decrypts is removed: a github session ends (session.sign-out,
// cause token-decrypt), a link ends (account.unlink, cause token-decrypt)
// and the request goes on with the role grants.
func TestTokenDecryptFailure(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"}, func(e *env, o *uiauth.Options) { o.Store = undecryptable{e.store} })
	tok := &uiauth.PlatformTokenData{Token: octo.Token, UserID: octo.ID, Login: octo.Login}
	gc := e.session("github", "github:11", nil, tok)
	oc := e.session("oidc", "oidc:https://idp#a", []string{"view"}, tok)
	rec, _ := e.do(req("GET", "/ui/", gc, map[string]string{"Accept": "text/html"}, ""))
	if rec.Code != 303 || !strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("github: %d %v", rec.Code, rec.Header())
	}
	rec, sn := e.do(req("GET", "/ui/", oc, nil, ""))
	if rec.Code != 200 || sn.p.Platform != nil || sn.s.HasPlatformToken || len(sn.p.Grants) != 2 {
		t.Fatalf("link: %d %+v", rec.Code, sn.p)
	}
	rows := e.store.Audit[2:]
	if len(rows) != 2 || rows[0].Action != audit.ActionSessionSignOut || rows[0].Details["cause"] != "token-decrypt" ||
		rows[0].Actor != "github:11" || rows[0].ActorKind != "github" ||
		rows[1].Action != audit.ActionAccountUnlink || rows[1].Details["cause"] != "token-decrypt" || rows[1].Actor != "oidc:https://idp#a" {
		t.Fatalf("audit rows %+v", rows)
	}
}

// Spec 8.5 (ADR-038, M4 Q-27): GitHub refused the stored token. Mode
// github: the session ends with session.sign-out cause token-refused and
// a page request goes to the sign-in page. Link: the token goes with
// account.unlink cause token-refused, the request continues with the role
// grants. TokenRefused does the same for a refusal at an RBAC call of the
// service layer.
func TestTokenRefused(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	revoked := octo
	revoked.Revoked = true
	e.gh.SetUser(revoked)
	tok := &uiauth.PlatformTokenData{Token: octo.Token, UserID: octo.ID, Login: octo.Login}
	gc := e.session("github", "github:11", nil, tok)
	rec, _ := e.do(req("GET", "/ui/orgs/acme", gc, map[string]string{"Accept": "text/html"}, ""))
	if rec.Code != 303 || !strings.HasPrefix(rec.Header().Get("Location"), "/ui/sign-in?return=") {
		t.Fatalf("github: %d %v", rec.Code, rec.Header())
	}
	if len(e.store.Audit) != 2 || e.store.Audit[1].Details["cause"] != "token-refused" || e.store.Audit[1].Action != audit.ActionSessionSignOut {
		t.Fatalf("rows %+v", e.store.Audit)
	}

	// TokenRefused on a link session: the retry request has the role
	// grants and no token.
	f := newEnv(t, []string{"oidc"})
	lc := f.session("oidc", "oidc:https://idp#l", []string{"view"}, &uiauth.PlatformTokenData{Token: other.Token, UserID: other.ID, Login: other.Login})
	_, sn := f.do(req("GET", "/ui/", lc, nil, ""))
	if sn.p.Platform == nil {
		t.Fatal("link token not used")
	}
	var retried *http.Request
	h := f.svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		retried = f.svc.TokenRefused(w, r)
	}))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req("GET", "/ui/orgs/acme", lc, nil, ""))
	p := f.svc.PrincipalFrom(retried.Context())
	if retried == nil || p.Platform != nil || len(p.Grants) != 2 || rec.Code != 200 {
		t.Fatalf("retry %v %+v", retried, p)
	}
	last := f.store.Audit[len(f.store.Audit)-1]
	if last.Action != audit.ActionAccountUnlink || last.Details["cause"] != "token-refused" || last.Details["platformLogin"] != "other" {
		t.Fatalf("row %+v", last)
	}
	// TokenRefused on a github session: 303 to the sign-in page, no retry.
	f.cfg.UI.SignInModes = []string{"oidc", "github"}
	gc2 := f.session("github", "github:12", nil, &uiauth.PlatformTokenData{Token: other.Token, UserID: other.ID, Login: other.Login})
	h = f.svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		retried = f.svc.TokenRefused(w, r)
	}))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req("GET", "/ui/", gc2, nil, ""))
	if retried != nil || rec.Code != 303 || rec.Header().Get("Location") != "/ui/sign-in?return=%2Fui%2F" {
		t.Fatalf("github TokenRefused: %d %v", rec.Code, rec.Header())
	}
}

// Spec 8.5 mode github ("If GitHub answers 401 for the stored token at an
// RBAC call, Plumbline deletes the github session, writes session.sign-out
// with cause: token-refused (Section 8.3) and redirects to the sign-in
// page"), Spec 8.5 Sign-out (303 to /ui/sign-in) and M4 round 5
// (M4R5-SI-2): when the session check of the Middleware finds the refusal,
// an unsafe request (sign-out, an action) gets the same 303 to the sign-in
// page as a page request, with the default return path (Spec 8.7), not the
// 403 page of a request without a session. It counts invalid (Spec 8.1)
// and never reaches the handler. A GET that is no page request keeps 401.
// A stored token that no key line decrypts ends the session the same way
// (Spec 8.5).
func TestTokenRefusedUnsafe(t *testing.T) {
	want := "/ui/sign-in?return=" + url.QueryEscape(uiauth.DefaultReturn)
	for _, tc := range []struct {
		name, method, target string
		hdr                  map[string]string
		decrypt              bool // the token does not decrypt (else GitHub refuses it)
		code                 int
		cause                string
	}{
		{"sign-out", "POST", "/ui/sign-out", nil, false, 303, "token-refused"},
		{"run job", "POST", "/ui/repos/acme%2Fx/-/jobs/run", nil, false, 303, "token-refused"},
		{"delete with header", "DELETE", "/ui/admin/keys/k1", map[string]string{"X-CSRF-Token": "x"}, false, 303, "token-refused"},
		{"sign-out, token does not decrypt", "POST", "/ui/sign-out", nil, true, 303, "token-decrypt"},
		{"non-page GET", "GET", "/ui/orgs/acme", nil, false, 401, "token-refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opts []envOpt
			if tc.decrypt {
				opts = append(opts, func(e *env, o *uiauth.Options) { o.Store = undecryptable{e.store} })
			}
			e := newEnv(t, []string{"oidc", "github"}, opts...)
			revoked := octo
			revoked.Revoked = true
			e.gh.SetUser(revoked)
			gc := e.session("github", "github:11", nil, &uiauth.PlatformTokenData{Token: octo.Token, UserID: octo.ID, Login: octo.Login})
			body := ""
			if tc.method == "POST" {
				body = "_csrf=x"
			}
			rec, sn := e.do(req(tc.method, tc.target, gc, tc.hdr, body))
			if rec.Code != tc.code || sn.called {
				t.Fatalf("%d %v, handler called %v", rec.Code, rec.Header(), sn.called)
			}
			if tc.code == 303 && rec.Header().Get("Location") != want {
				t.Fatalf("Location %q", rec.Header().Get("Location"))
			}
			if !strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") {
				t.Fatalf("the session cookie stays: %v", rec.Header())
			}
			var outs []audit.Row
			for _, row := range e.store.Audit {
				if row.Action == audit.ActionSessionSignOut {
					outs = append(outs, row)
				}
			}
			if len(outs) != 1 || outs[0].Details["cause"] != tc.cause {
				t.Fatalf("sign-out rows %+v", outs)
			}
			if counter(t, e.reg, "invalid") != 1 || counter(t, e.reg, "ok") != 0 {
				t.Fatalf("invalid %v ok %v", counter(t, e.reg, "invalid"), counter(t, e.reg, "ok"))
			}
		})
	}
}

// Spec 8.5 mode gateway (ST-05 at the unit level for the session part;
// M4 critic C-11, Q-30): no or an invalid token gives the 401 page, the
// metric invalid and no audit row and no cookie; a fault of the issuer
// gives the 503 page with Retry-After and no invalid count; the first
// valid request makes a session with its cookie and session.sign-in and
// logs alg and kid; the next request with the cookie keeps it; a changed
// subject makes a new session; a changed group changes the role; static
// files need no token.
func TestGateway(t *testing.T) {
	e := newEnv(t, []string{"gateway"})
	hdr := func(tok string) map[string]string {
		return map[string]string{"X-Oidc-Id-Token": tok, "Accept": "text/html"}
	}
	for _, tok := range []string{"", "bad"} {
		rec, _ := e.do(req("GET", "/ui/", "", hdr(tok), ""))
		if rec.Code != 401 || rec.Header().Get("Set-Cookie") != "" {
			t.Fatalf("token %q: %d %v", tok, rec.Code, rec.Header())
		}
	}
	if counter(t, e.reg, "invalid") != 2 || len(e.store.Audit) != 0 {
		t.Fatalf("invalid %v rows %v", counter(t, e.reg, "invalid"), e.store.Audit)
	}
	rec, _ := e.do(req("GET", "/ui/", "", hdr("down"), ""))
	if rec.Code != 503 || rec.Header().Get("Retry-After") != "30" || counter(t, e.reg, "invalid") != 2 || len(e.store.Audit) != 0 {
		t.Fatalf("fault: %d %v", rec.Code, rec.Header())
	}
	if rec, _ := e.do(req("GET", "/ui/static/app.css", "", nil, "")); rec.Code != 200 {
		t.Fatalf("static: %d", rec.Code)
	}
	// Also the sign-in paths need the token in the mode gateway.
	if rec, _ := e.do(req("GET", "/oauth/github/callback", "", hdr(""), "")); rec.Code != 401 {
		t.Fatalf("callback without token: %d", rec.Code)
	}

	rec, sn := e.do(req("GET", "/ui/", "", hdr("ok|alice|view"), ""))
	cookies := rec.Result().Cookies()
	if rec.Code != 200 || len(cookies) != 1 || cookies[0].Name != uiauth.CookieSession || cookies[0].MaxAge <= 0 {
		t.Fatalf("first request: %d %v", rec.Code, cookies)
	}
	c1 := cookies[0].Value
	if sn.p.Subject != "oidc:https://idp#alice" || sn.p.ActorKind != "gateway" || sn.s.Roles[0] != auth.RoleViewer || sn.csrf != e.keys.CSRFToken(c1) {
		t.Fatalf("principal %+v %+v", sn.p, sn.s)
	}
	if !strings.Contains(e.logs.String(), "alg=RS256") || !strings.Contains(e.logs.String(), "kid=k1") {
		t.Fatalf("log %q", e.logs.String())
	}
	if len(e.store.Audit) != 1 || e.store.Audit[0].Action != audit.ActionSessionSignIn || e.store.Audit[0].ActorKind != "gateway" {
		t.Fatalf("rows %+v", e.store.Audit)
	}
	// The cookie keeps the session; a POST with its CSRF token passes.
	rec, sn = e.do(req("POST", "/ui/sign-out", c1, map[string]string{"X-Oidc-Id-Token": "ok|alice|view", "X-CSRF-Token": e.keys.CSRFToken(c1)}, ""))
	if rec.Code != 200 || rec.Header().Get("Set-Cookie") != "" || !sn.called {
		t.Fatalf("second request: %d %v", rec.Code, rec.Header())
	}
	// A group change changes the role at once.
	_, sn = e.do(req("GET", "/ui/", c1, hdr("ok|alice|k8s-admins"), ""))
	if !sn.p.System || sn.s.Roles[0] != auth.RoleAdmin {
		t.Fatalf("group change: %+v", sn.p)
	}
	// A changed subject: the session of the cookie goes, a new one comes.
	rec, sn = e.do(req("GET", "/ui/", c1, hdr("ok|bob|"), ""))
	if len(rec.Result().Cookies()) != 1 || sn.p.Subject != "oidc:https://idp#bob" || sn.p.System || len(sn.p.Grants) != 0 {
		t.Fatalf("subject change: %v %+v", rec.Result().Cookies(), sn.p)
	}
	if n, _ := e.store.Count(context.Background()); n != 1 {
		t.Fatalf("%d sessions after the subject change", n)
	}
	// A cookie without a token is nothing in the mode gateway.
	if rec, _ := e.do(req("GET", "/ui/", rec.Result().Cookies()[0].Value, hdr(""), "")); rec.Code != 401 {
		t.Fatalf("cookie without token: %d", rec.Code)
	}
}

// Spec 8.5 sign-out targets (M4 Q-17) and Spec 8.3: POST /ui/sign-out
// deletes the session (session.sign-out {mode}) and the cookie and
// redirects with 303: oidc to the end-session URL (503 page until the
// discovery worked), gateway to ui.gateway.signOutPath, github to
// /ui/sign-in.
func TestSignOut(t *testing.T) {
	for _, tc := range []struct {
		modes   []string
		mode    string
		failURL bool
		want    int
		target  string
	}{
		{[]string{"oidc"}, "oidc", false, 303, "https://idp/logout?client_id=x"},
		{[]string{"oidc"}, "oidc", true, 503, ""},
		{[]string{"github"}, "github", false, 303, "/ui/sign-in"},
		{[]string{"gateway"}, "gateway", false, 303, "/oauth2/sign_out"},
	} {
		e := newEnv(t, tc.modes)
		if tc.failURL {
			e.oidc.signOutErr = errors.New("discovery failed")
		}
		var tok *uiauth.PlatformTokenData
		if tc.mode == "github" {
			tok = &uiauth.PlatformTokenData{Token: other.Token, UserID: other.ID, Login: other.Login}
		}
		c := e.session(tc.mode, "oidc:https://idp#alice", []string{"view"}, tok)
		hdr := map[string]string{"X-CSRF-Token": e.keys.CSRFToken(c), "X-Oidc-Id-Token": "ok|alice|view"}
		h := e.svc.Middleware(http.HandlerFunc(e.svc.SignOut))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req("POST", "/ui/sign-out", c, hdr, ""))
		if rec.Code != tc.want || rec.Header().Get("Location") != tc.target {
			t.Errorf("%s: %d %q", tc.mode, rec.Code, rec.Header().Get("Location"))
			continue
		}
		n, _ := e.store.Count(context.Background())
		if tc.want == 503 {
			if n != 1 {
				t.Errorf("%s: the session went on a failed sign-out", tc.mode)
			}
			continue
		}
		last := e.store.Audit[len(e.store.Audit)-1]
		if n != 0 || !strings.Contains(rec.Header().Get("Set-Cookie"), "Max-Age=0") ||
			last.Action != audit.ActionSessionSignOut || last.Details["mode"] != tc.mode || last.ActorKind != tc.mode {
			t.Errorf("%s: rows %d, cookie %q, row %+v", tc.mode, n, rec.Header().Get("Set-Cookie"), last)
		}
	}
}

// Spec 8.5 account link (M4 Q-14): POST /ui/account/unlink removes the
// token (account.unlink {platformLogin}) and redirects to the Account page
// with a fixed result; a github session has no link (404).
func TestUnlink(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	c := e.session("oidc", "oidc:https://idp#a", nil, &uiauth.PlatformTokenData{Token: other.Token, UserID: other.ID, Login: other.Login})
	h := e.svc.Middleware(http.HandlerFunc(e.svc.Unlink))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req("POST", "/ui/account/unlink", c, map[string]string{"X-CSRF-Token": e.keys.CSRFToken(c)}, ""))
	if rec.Code != 303 || rec.Header().Get("Location") != "/ui/account?result=unlinked" {
		t.Fatalf("unlink: %d %v", rec.Code, rec.Header())
	}
	last := e.store.Audit[len(e.store.Audit)-1]
	if last.Action != audit.ActionAccountUnlink || last.Details["platformLogin"] != "other" || last.Details["cause"] != nil {
		t.Fatalf("row %+v", last)
	}
	// Spec 8.3 account.unlink (details platformLogin): an unlink that finds
	// no stored token (a second tab, a session never linked) removes
	// nothing and writes no row; the answer is the same redirect.
	n := e.session("oidc", "oidc:https://idp#n", nil, nil)
	rows := len(e.store.Audit)
	for _, sc := range []string{c, n} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req("POST", "/ui/account/unlink", sc, map[string]string{"X-CSRF-Token": e.keys.CSRFToken(sc)}, ""))
		if rec.Code != 303 || rec.Header().Get("Location") != "/ui/account?result=unlinked" {
			t.Fatalf("unlink without a link: %d %v", rec.Code, rec.Header())
		}
	}
	if len(e.store.Audit) != rows {
		t.Fatalf("audit rows of an unlink without a link: %+v", e.store.Audit[rows:])
	}
	g := e.session("github", "github:12", nil, &uiauth.PlatformTokenData{Token: other.Token, UserID: other.ID, Login: other.Login})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req("POST", "/ui/account/unlink", g, map[string]string{"X-CSRF-Token": e.keys.CSRFToken(g)}, ""))
	if rec.Code != 404 {
		t.Fatalf("github unlink: %d", rec.Code)
	}
}

// chunkedBody is a body without a declared length (Transfer-Encoding
// chunked: ContentLength -1).
type chunkedBody struct{ n int }

func (b *chunkedBody) Read(p []byte) (int, error) {
	if b.n == 0 {
		return 0, io.EOF
	}
	k := min(len(p), b.n)
	for i := range p[:k] {
		p[i] = 'x'
	}
	b.n -= k
	return k, nil
}

// Spec 8.7 "CSRF" ("A request body above the limit of Section 7.1 (1 MiB)
// gets the 400 page"), Spec 7.1 and M4 critic C-14: the limit holds for
// each unsafe request, also when the token comes in the header and the
// handler reads no body. A chunked body of 2 MiB (no Content-Length, not
// a form) to POST /ui/sign-out or POST /ui/account/unlink gets 400; the
// session and the link stay. A body at the limit passes.
func TestBodyLimitHeaderToken(t *testing.T) {
	e := newEnv(t, []string{"oidc"})
	tok := &uiauth.PlatformTokenData{Token: other.Token, UserID: other.ID, Login: other.Login}
	for _, tc := range []struct {
		path string
		h    http.HandlerFunc
	}{
		{"/ui/sign-out", e.svc.SignOut},
		{"/ui/account/unlink", e.svc.Unlink},
	} {
		for _, size := range []int{2 << 20, 1<<20 + 1} {
			c := e.session("oidc", "oidc:https://idp#a", nil, tok)
			rows := len(e.store.Audit)
			r := httptest.NewRequest(http.MethodPost, tc.path, &chunkedBody{n: size})
			r.ContentLength, r.TransferEncoding = -1, []string{"chunked"}
			r.Header.Set("Content-Type", "application/octet-stream")
			r.Header.Set("X-CSRF-Token", e.keys.CSRFToken(c))
			r.AddCookie(&http.Cookie{Name: uiauth.CookieSession, Value: c})
			rec := httptest.NewRecorder()
			e.svc.Middleware(tc.h).ServeHTTP(rec, r)
			if rec.Code != 400 {
				t.Errorf("%s with a chunked body of %d bytes: %d, want 400", tc.path, size, rec.Code)
			}
			s, data, _, err := e.store.Lookup(context.Background(), c)
			if err != nil || !s.HasPlatformToken || data == nil || len(e.store.Audit) != rows {
				t.Errorf("%s: the action ran: %+v %v %+v", tc.path, s, err, e.store.Audit[rows:])
			}
		}
		// A body at the limit passes; a form handler still reads it.
		c := e.session("oidc", "oidc:https://idp#a", nil, tok)
		r := httptest.NewRequest(http.MethodPost, tc.path, &chunkedBody{n: 1 << 20})
		r.ContentLength, r.TransferEncoding = -1, []string{"chunked"}
		r.Header.Set("X-CSRF-Token", e.keys.CSRFToken(c))
		r.AddCookie(&http.Cookie{Name: uiauth.CookieSession, Value: c})
		rec := httptest.NewRecorder()
		e.svc.Middleware(tc.h).ServeHTTP(rec, r)
		if rec.Code != 303 {
			t.Errorf("%s with a body of 1 MiB: %d, want 303", tc.path, rec.Code)
		}
	}
	// The buffered body stays readable for the handler (postForm).
	c := e.session("oidc", "oidc:https://idp#b", nil, nil)
	r := httptest.NewRequest(http.MethodPost, "/ui/x", io.MultiReader(strings.NewReader("v=kept")))
	r.ContentLength, r.TransferEncoding = -1, []string{"chunked"}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-CSRF-Token", e.keys.CSRFToken(c))
	r.AddCookie(&http.Cookie{Name: uiauth.CookieSession, Value: c})
	var got string
	rec := httptest.NewRecorder()
	e.svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.PostFormValue("v")
	})).ServeHTTP(rec, r)
	if got != "kept" {
		t.Errorf("form value after the body check: %q", got)
	}
}

// Spec 8.6 Sessions screen and Spec 8.3 (ADR-038, M4 critic C-6): the
// handle is base64url(id_hash); a caller without system gets ErrForbidden
// and a denied row; an unknown handle gives ErrNoSession and a failed row
// with the target NULL; an admin deletes a session with an ok row.
func TestDeleteSession(t *testing.T) {
	e := newEnv(t, []string{"oidc"})
	c := e.session("oidc", "oidc:https://idp#a", nil, nil)
	list, next, err := e.svc.ListSessions(context.Background(), "", 10)
	if err != nil || len(list) != 1 || next != "" {
		t.Fatalf("list %v %v", list, err)
	}
	h := uiauth.Handle(&list[0])
	if strings.Contains(h, c) || h == c {
		t.Fatal("the handle is the cookie")
	}
	viewer := &auth.Principal{Kind: auth.KindUISession, Subject: "oidc:https://idp#v", ActorKind: "oidc"}
	admin := &auth.Principal{Kind: auth.KindUISession, Subject: "oidc:https://idp#root", ActorKind: "oidc", System: true}
	if err := e.svc.DeleteSession(context.Background(), viewer, h); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if err := e.svc.DeleteSession(context.Background(), admin, "AAAA"); !errors.Is(err, uiauth.ErrNoSession) {
		t.Fatalf("unknown handle: %v", err)
	}
	if err := e.svc.DeleteSession(context.Background(), admin, "!!"); !errors.Is(err, uiauth.ErrNoSession) {
		t.Fatalf("bad handle: %v", err)
	}
	if err := e.svc.DeleteSession(context.Background(), admin, h); err != nil {
		t.Fatal(err)
	}
	rows := e.store.Audit[1:]
	want := []audit.Row{
		{Actor: "oidc:https://idp#v", ActorKind: "oidc", Action: audit.ActionSessionDelete, Target: "session:oidc:https://idp#a", Result: "denied"},
		{Actor: "oidc:https://idp#root", ActorKind: "oidc", Action: audit.ActionSessionDelete, Result: "failed"},
		{Actor: "oidc:https://idp#root", ActorKind: "oidc", Action: audit.ActionSessionDelete, Result: "failed"},
		{Actor: "oidc:https://idp#root", ActorKind: "oidc", Action: audit.ActionSessionDelete, Target: "session:oidc:https://idp#a", Result: "ok"},
	}
	if len(rows) != len(want) {
		t.Fatalf("rows %+v", rows)
	}
	for i, w := range want {
		g := rows[i]
		if g.Actor != w.Actor || g.ActorKind != w.ActorKind || g.Action != w.Action || g.Target != w.Target || g.Result != w.Result || g.Details["code"] != nil {
			t.Errorf("row %d = %+v, want %+v", i, g, w)
		}
	}
}

// Spec 8.5 "The sign-in paths": /oauth dispatches to the mode of each path
// only when ui.signInModes has it; the GitHub callback also serves the
// account link; the link needs a session of the modes oidc or gateway;
// only GET (and HEAD).
func TestOAuthHandler(t *testing.T) {
	e := newEnv(t, []string{"oidc"})
	h := e.svc.OAuthHandler()
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/oauth/oidc/start", 418},
		{"GET", "/oauth/oidc/callback", 418},
		{"GET", "/oauth/github/start", 404},    // github is not a sign-in mode
		{"GET", "/oauth/github/callback", 418}, // the link callback
		{"GET", "/oauth/github/link", 303},     // no session
		{"GET", "/oauth/other", 404},
		// Spec 8.7 "Order of the UI checks" step 7: 405 with Allow only for
		// a known path; an unknown path (or a path of a mode that is not
		// configured) is the 404 page for each method.
		{"POST", "/oauth/oidc/start", 405},
		{"DELETE", "/oauth/oidc/callback", 405},
		{"POST", "/oauth/github/callback", 405}, // the link callback
		{"POST", "/oauth/other", 404},
		{"PUT", "/oauth/github/start", 404},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req(c.method, c.path, "", nil, ""))
		if rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
		if allow := rec.Header().Get("Allow"); (c.want == 405) != (allow != "") || (allow != "" && allow != "GET, HEAD") {
			t.Errorf("%s %s: Allow %q", c.method, c.path, allow)
		}
	}
	// Spec 8.7 step 7 through steps 4 to 6: a signed-in POST with the CSRF
	// token to an unknown /oauth path gets 404, to a known path 405.
	sc := e.session("oidc", "oidc:https://idp#p", nil, nil)
	for path, want := range map[string]int{"/oauth/nothing-here": 404, "/oauth/oidc/start": 405} {
		rec := httptest.NewRecorder()
		e.svc.Middleware(h).ServeHTTP(rec, req("POST", path, sc, map[string]string{"X-CSRF-Token": e.keys.CSRFToken(sc), "Origin": publicURL}, ""))
		if rec.Code != want {
			t.Errorf("POST %s with a session: %d, want %d", path, rec.Code, want)
		}
	}
	c := e.session("oidc", "oidc:https://idp#a", nil, nil)
	rec, _ := e.do(req("GET", "/oauth/github/link?return=/ui/account", c, nil, ""))
	if rec.Code != 200 { // the recorder of do answers 200 after next
		t.Fatalf("link through Middleware: %d", rec.Code)
	}
	mw := e.svc.Middleware(h)
	rec = httptest.NewRecorder()
	mw.ServeHTTP(rec, req("GET", "/oauth/github/link?return=/ui/account", c, nil, ""))
	if rec.Code != 418 || e.linker.got == nil || e.linker.got.Subject != "oidc:https://idp#a" {
		t.Fatalf("link: %d %+v", rec.Code, e.linker.got)
	}
	// No client ID: no link.
	f := newEnv(t, []string{"oidc", "github"})
	f.cfg.UI.GitHub.ClientID = ""
	if f.svc.LinkURL("/ui/account") != "" {
		t.Fatal("LinkURL without a client ID")
	}
	rec = httptest.NewRecorder()
	f.svc.OAuthHandler().ServeHTTP(rec, req("GET", "/oauth/github/start", "", nil, ""))
	if rec.Code != 418 {
		t.Fatalf("github start: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	f.svc.Middleware(f.svc.OAuthHandler()).ServeHTTP(rec, req("GET", "/oauth/github/link", f.session("oidc", "oidc:x#y", nil, nil), nil, ""))
	if rec.Code != 404 {
		t.Fatalf("link without client ID: %d", rec.Code)
	}
}

// Spec 8.7 CSP form-action: the origins of the end_session_endpoint and of
// an absolute ui.gateway.signOutPath, each once; Spec 8.5 the sign-in
// buttons are GET links with the checked return path; the link URL.
func TestOriginsAndLinks(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	if got := e.svc.FormActionOrigins(context.Background()); len(got) != 1 || got[0] != "https://idp" {
		t.Errorf("oidc origins %v", got)
	}
	links := e.svc.SignInLinks("/ui/orgs/acme")
	if len(links) != 2 || links[0].Mode != "oidc" || links[0].URL != "/oauth/oidc/start?return=%2Fui%2Forgs%2Facme" ||
		links[1].URL != "/oauth/github/start?return=%2Fui%2Forgs%2Facme" {
		t.Errorf("links %+v", links)
	}
	if l := e.svc.SignInLinks("https://evil/"); l[0].URL != "/oauth/oidc/start?return=%2Fui%2F" {
		t.Errorf("hostile return %+v", l)
	}
	if u := e.svc.LinkURL("/ui/account"); u != "/oauth/github/link?return=%2Fui%2Faccount" {
		t.Errorf("LinkURL %q", u)
	}
	g := newEnv(t, []string{"gateway"}, func(_ *env, o *uiauth.Options) {
		o.Config.UI.Gateway.SignOutPath = "https://auth.example:443/logout"
	})
	if got := g.svc.FormActionOrigins(context.Background()); len(got) != 2 || got[0] != "https://idp" || got[1] != "https://auth.example" {
		t.Errorf("gateway origins %v", got)
	}
	if len(g.svc.SignInLinks("/ui/")) != 0 {
		t.Error("mode gateway has sign-in links")
	}
}

// New refuses a wiring without the part of a configured mode.
func TestNewWiring(t *testing.T) {
	for _, tc := range []struct {
		name string
		f    envOpt
	}{
		{"no oidc flow", func(_ *env, o *uiauth.Options) { o.Modes = nil }},
		{"no gateway", func(_ *env, o *uiauth.Options) { o.Config.UI.SignInModes = []string{"gateway"}; o.Gateway = nil }},
		{"no keys", func(_ *env, o *uiauth.Options) { o.Keys = nil }},
		{"no store", func(_ *env, o *uiauth.Options) { o.Store = nil }},
		{"bad public URL", func(_ *env, o *uiauth.Options) { o.Config.UI.PublicURL = "relative" }},
	} {
		e := &env{t: t}
		cfg := config.Defaults()
		cfg.UI.SignInModes = []string{"oidc"}
		cfg.UI.PublicURL = publicURL
		o := uiauth.Options{Config: cfg, Keys: uiauthtest.NewSealer(1), Store: uiauthtest.NewStore(uiauthtest.NewSealer(1)),
			Modes: []uiauth.FlowMode{&fakeFlow{name: "oidc"}}}
		tc.f(e, &o)
		if _, err := uiauth.New(o); err == nil {
			t.Errorf("%s: New accepts it", tc.name)
		}
	}
}

// Spec 8.7 "Order of the UI checks" step 5 and Spec 8.5 mode gateway
// (Result row: "Not there or not valid: 401 page with a reload link"): in
// the mode gateway every request without a valid ID token gets the 401
// page, also a POST, PUT, PATCH or DELETE with a correct origin; only the
// modes oidc and github give 403 to an unsafe method without a session.
// The invalid count goes up by one each time; no audit row (Spec 8.3).
func TestGatewayUnsafeWithoutToken(t *testing.T) {
	e := newEnv(t, []string{"gateway"})
	n := 0
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, tok := range []string{"", "bad"} {
			hdr := map[string]string{"Origin": publicURL, "X-CSRF-Token": "x"}
			if tok != "" {
				hdr["X-Oidc-Id-Token"] = tok
			}
			rec, sn := e.do(req(method, "/ui/sign-out", "", hdr, ""))
			n++
			if rec.Code != http.StatusUnauthorized || sn.called || rec.Header().Get("Set-Cookie") != "" {
				t.Errorf("%s token %q: %d (next %v), want the 401 page", method, tok, rec.Code, sn.called)
			}
			if got := counter(t, e.reg, "invalid"); got != float64(n) {
				t.Errorf("%s token %q: invalid count %v, want %d", method, tok, got, n)
			}
		}
	}
	if len(e.store.Audit) != 0 {
		t.Fatalf("audit rows %+v", e.store.Audit)
	}
}

// Spec 8.5 "GitHub account link": "The link ends with the session, or at
// the expiry of the user token if that comes first." A link whose user
// token expired gives no platform user and no token, and the Session of
// the request shows no link (HasPlatformToken false, no login), so the
// Account page offers the link again. Spec 8.3 lists no audit action for
// the expiry, so no row is written. A github session with an expired token
// is no session.
func TestExpiredLinkToken(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	expired := &uiauth.PlatformTokenData{Token: other.Token, UserID: other.ID, Login: other.Login, Expiry: e.now.Add(-time.Second)}
	c := e.session("oidc", "oidc:https://idp#a", []string{"view"}, expired)
	rows := len(e.store.Audit)
	rec, sn := e.do(req("GET", "/ui/account", c, nil, ""))
	if rec.Code != 200 || sn.p.Platform != nil || sn.s.HasPlatformToken || sn.s.PlatformLogin != "" || len(sn.p.Grants) != 2 {
		t.Fatalf("expired link: %d %+v %+v", rec.Code, sn.p, sn.s)
	}
	if _, _, ok := auth.PlatformToken(sn.p); ok {
		t.Fatal("the expired token is in the principal")
	}
	if len(e.store.Audit) != rows {
		t.Fatalf("audit rows %+v", e.store.Audit[rows:])
	}
	g := e.session("github", "github:12", nil, expired)
	if rec, sn := e.do(req("GET", "/ui/", g, nil, "")); rec.Code != 401 || sn.called {
		t.Fatalf("expired github session: %d", rec.Code)
	}
}

// Spec 8.5 "GitHub account link" and mode github, Spec 8.4 "Caches" (M4
// round 1 M4R1-SEC-1): the session check needs no answer of GitHub. When
// the identity cache entry of the stored token has expired and GET /user
// answers 503, the request does not fail: a link session keeps its role
// grants and its token (a later RBAC call that needs GitHub maps
// rbac-unavailable on its own), a github session stays; POST /ui/sign-out
// deletes the session and POST /ui/account/unlink deletes the token. No
// token is removed and no audit row is written for the outage; only a 401
// of GitHub (or another user) removes the token.
func TestGitHubUnavailableAtSessionCheck(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	tok := func(u fakegh.User) *uiauth.PlatformTokenData {
		return &uiauth.PlatformTokenData{Token: u.Token, UserID: u.ID, Login: u.Login}
	}
	lc := e.session("oidc", "oidc:https://idp#l", []string{"view"}, tok(other))
	gc := e.session("github", "github:11", nil, tok(octo))
	// Fill the identity cache, then let it expire (rbac-identity 1h).
	for _, c := range []string{lc, gc} {
		if rec, _ := e.do(req("GET", "/ui/", c, nil, "")); rec.Code != 200 {
			t.Fatalf("first request: %d", rec.Code)
		}
	}
	e.now = e.now.Add(2 * time.Hour)
	rows := len(e.store.Audit)
	down := func() { e.gh.FailNext("GET /user", http.StatusServiceUnavailable) }

	down()
	rec, sn := e.do(req("GET", "/ui/orgs/acme", lc, nil, ""))
	if rec.Code != 200 || len(sn.p.Grants) != 2 || sn.p.Platform == nil || sn.p.Platform.Login != "other" || !sn.s.HasPlatformToken {
		t.Fatalf("link page: %d %+v", rec.Code, sn.p)
	}
	if v, _, ok := auth.PlatformToken(sn.p); !ok || v != other.Token {
		t.Fatal("the link token is not kept")
	}
	down()
	rec, sn = e.do(req("GET", "/ui/", gc, nil, ""))
	if rec.Code != 200 || !sn.p.System || sn.p.Platform == nil || sn.p.Platform.Login != "octo" {
		t.Fatalf("github page: %d %+v", rec.Code, sn.p)
	}
	if len(e.store.Audit) != rows {
		t.Fatalf("audit rows for an outage: %+v", e.store.Audit[rows:])
	}

	down()
	rec = httptest.NewRecorder()
	e.svc.Middleware(http.HandlerFunc(e.svc.Unlink)).ServeHTTP(rec,
		req("POST", "/ui/account/unlink", lc, map[string]string{"X-CSRF-Token": e.keys.CSRFToken(lc)}, ""))
	if rec.Code != 303 || rec.Header().Get("Location") != "/ui/account?result=unlinked" {
		t.Fatalf("unlink: %d %v", rec.Code, rec.Header())
	}
	if s, data, _, err := e.store.Lookup(context.Background(), lc); err != nil || s.HasPlatformToken || data != nil {
		t.Fatalf("the token stays after the unlink: %+v %v", s, err)
	}

	down()
	rec = httptest.NewRecorder()
	e.svc.Middleware(http.HandlerFunc(e.svc.SignOut)).ServeHTTP(rec,
		req("POST", "/ui/sign-out", gc, map[string]string{"X-CSRF-Token": e.keys.CSRFToken(gc)}, ""))
	if rec.Code != 303 || rec.Header().Get("Location") != "/ui/sign-in" {
		t.Fatalf("sign-out: %d %v", rec.Code, rec.Header())
	}
	if _, _, _, err := e.store.Lookup(context.Background(), gc); !errors.Is(err, uiauth.ErrNoSession) {
		t.Fatalf("the github session stays after the sign-out: %v", err)
	}
	last := e.store.Audit[len(e.store.Audit)-1]
	if last.Action != audit.ActionSessionSignOut || last.Details["cause"] != nil {
		t.Fatalf("sign-out row %+v", last)
	}
}

// Spec 8.1 "The UI middleware counts each UI request one time", Spec
// 10.10.22 and the 10.1 row "UI sign-in fails": a callback of the modes
// oidc and github counts its own result, invalid when it refuses the
// credential and ok when it makes a session or a link; the session cookie
// of the request does not count in addition. A fault of the callback
// counts nothing (Spec 8.1). The sign-in page and the start of a flow carry
// no credential and count nothing.
func TestCallbackCount(t *testing.T) {
	html := map[string]string{"Accept": "text/html"}
	for _, tc := range []struct {
		name      string
		modes     []string
		path      string
		session   bool
		gateway   string
		record    string // "ok", "invalid" or "" (a fault)
		ok, inval float64
	}{
		{"oidc refused", []string{"oidc"}, "/oauth/oidc/callback", false, "", "invalid", 0, 1},
		{"oidc refused with an old session", []string{"oidc"}, "/oauth/oidc/callback", true, "", "invalid", 0, 1},
		{"oidc session made", []string{"oidc"}, "/oauth/oidc/callback", false, "", "ok", 1, 0},
		{"oidc session replaced", []string{"oidc"}, "/oauth/oidc/callback", true, "", "ok", 1, 0},
		{"oidc fault", []string{"oidc"}, "/oauth/oidc/callback", false, "", "", 0, 0},
		{"github refused", []string{"github"}, "/oauth/github/callback", false, "", "invalid", 0, 1},
		{"github link made", []string{"oidc"}, "/oauth/github/callback", true, "", "ok", 1, 0},
		{"sign-in page", []string{"oidc"}, "/ui/sign-in", false, "", "", 0, 0},
		{"start", []string{"oidc"}, "/oauth/oidc/start", false, "", "", 0, 0},
		// The mode gateway counts the Gateway token of the request, once.
		{"gateway link refused", []string{"gateway"}, "/oauth/github/callback", false, "ok|alice|", "invalid", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.modes)
			cookie := ""
			if tc.session {
				cookie = e.session("oidc", "oidc:https://idp#a", nil, nil)
			}
			hdr := map[string]string{"Accept": html["Accept"]}
			if tc.gateway != "" {
				hdr[e.cfg.UI.Gateway.IDTokenHeader] = tc.gateway
			}
			h := e.svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch tc.record {
				case "ok":
					uiauth.CallbackResult(r.Context(), true)
				case "invalid":
					uiauth.CallbackResult(r.Context(), false)
				}
				w.WriteHeader(http.StatusTeapot)
			}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req("GET", tc.path, cookie, hdr, ""))
			if rec.Code != http.StatusTeapot {
				t.Fatalf("status %d", rec.Code)
			}
			if ok, inval := counter(t, e.reg, "ok"), counter(t, e.reg, "invalid"); ok != tc.ok || inval != tc.inval {
				t.Fatalf("ok %v invalid %v, want %v %v", ok, inval, tc.ok, tc.inval)
			}
		})
	}
	// Without the middleware, a result goes nowhere.
	uiauth.CallbackResult(context.Background(), false)
}

// Spec 8.1 "The UI middleware counts each UI request one time" and Spec
// 10.4.2 plumbline_auth_requests_total: a request with a valid session
// counts exactly one result. A CSRF refusal counts only denied, never ok in
// addition; a 400 refusal of the body (above 1 MiB, or a form that does not
// parse) counts denied, because the request with its session is refused
// before the CSRF check can pass; a request that reaches the handler
// counts ok.
func TestMiddlewareCountsOnce(t *testing.T) {
	e := newEnv(t, []string{"oidc"})
	a := e.session("oidc", "oidc:https://idp#a", []string{"view"}, nil)
	tok := e.keys.CSRFToken(a)
	big := "v=" + strings.Repeat("x", 1<<20)
	for _, tc := range []struct {
		name, method string
		hdr          map[string]string
		body         string
		chunked      bool
		want         int
		ok, denied   float64
	}{
		{"GET page", "GET", nil, "", false, 200, 1, 0},
		{"POST with the token", "POST", map[string]string{"X-CSRF-Token": tok}, "", false, 200, 1, 0},
		{"POST with a wrong form token", "POST", nil, "_csrf=x", false, 403, 0, 1},
		{"POST without a token", "POST", nil, "", false, 403, 0, 1},
		{"POST cross-site", "POST", map[string]string{"X-CSRF-Token": tok, "Sec-Fetch-Site": "cross-site"}, "", false, 403, 0, 1},
		{"POST declared body above 1 MiB", "POST", map[string]string{"X-CSRF-Token": tok}, big, false, 400, 0, 1},
		{"POST chunked body above 1 MiB", "POST", map[string]string{"X-CSRF-Token": tok}, big, true, 400, 0, 1},
		{"POST form that does not parse", "POST", nil, "_csrf=%zz", false, 400, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok0, denied0, inval0 := counter(t, e.reg, "ok"), counter(t, e.reg, "denied"), counter(t, e.reg, "invalid")
			r := req(tc.method, "/ui/admin/queues", a, tc.hdr, tc.body)
			if tc.chunked {
				r.ContentLength = -1
			}
			rec, _ := e.do(r)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d", rec.Code, tc.want)
			}
			ok, denied, inval := counter(t, e.reg, "ok")-ok0, counter(t, e.reg, "denied")-denied0, counter(t, e.reg, "invalid")-inval0
			if ok != tc.ok || denied != tc.denied || inval != 0 {
				t.Errorf("ok +%v denied +%v invalid +%v, want ok +%v denied +%v invalid +0", ok, denied, inval, tc.ok, tc.denied)
			}
		})
	}
}
