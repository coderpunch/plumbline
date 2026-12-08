package githubmode

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/audit"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/rbac"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
	"github.com/coderpunch/plumbline/internal/uiauth"
	"github.com/coderpunch/plumbline/internal/uiauth/uiauthtest"
)

const publicURL = "https://plumbline.example"

type env struct {
	api   *fakegh.Server
	oauth *fakegh.OAuth
	m     *GitHub
	store *uiauthtest.Store
	keys  *uiauthtest.Sealer
	reqs  *prometheus.CounterVec
	now   time.Time
	// result is the count result that the last callback recorded (Spec
	// 8.1, Spec 10.10.22).
	result string
}

func newEnv(t *testing.T, oc fakegh.OAuthConfig, clientID string) *env {
	t.Helper()
	api := fakegh.New(t, fakegh.Config{Users: []fakegh.User{
		{ID: 41, Login: "octo", Token: "ghp_octo", Orgs: map[string]string{"acme": "member"}},
		{ID: 42, Login: "other", Token: "ghp_other"},
	}})
	oc.RedirectURI = publicURL + CallbackPath
	oc.RequirePKCE = true
	o := api.NewOAuth(oc)
	web := o.Start(t)
	cfg := &config.Config{}
	cfg.Platform.WebURL = config.URL(web + "/")
	cfg.UI.SignInModes = []string{"github"}
	cfg.UI.PublicURL = publicURL
	cfg.UI.SessionAge = 12 * time.Hour
	if clientID == "" {
		clientID = o.ClientID()
	}
	cfg.UI.GitHub = config.UIGitHub{ClientID: clientID, RedirectURI: config.URL(publicURL + CallbackPath)}
	reqs := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "plumbline_github_requests_total"}, []string{"endpoint", "code"})
	users := rbac.New(rbac.Options{HTTP: api.Client(), BaseURL: api.Endpoint(), GitHubRequests: reqs})
	keys := uiauthtest.NewSealer(9)
	store := uiauthtest.NewStore(keys)
	e := &env{api: api, oauth: o, store: store, keys: keys, reqs: reqs, now: time.Now()}
	store.Now = func() time.Time { return e.now }
	e.m = New(Options{Config: cfg, ClientSecret: config.NewSecret(o.ClientSecret()), Store: store, Keys: keys,
		HTTPClient: http.DefaultClient, Users: users, GitHubRequests: reqs, Now: func() time.Time { return e.now }})
	return e
}

// counterValue reads a counter through the client model (the project has
// no prometheus/testutil dependency).
func counterValue(c prometheus.Counter) float64 {
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		panic(err)
	}
	return m.GetCounter().GetValue()
}

func cookieOf(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func (e *env) begin(t *testing.T, rec *httptest.ResponseRecorder) (*url.URL, *http.Cookie) {
	t.Helper()
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("start: %d", rec.Code)
	}
	u, _ := url.Parse(rec.Header().Get("Location"))
	return u, cookieOf(rec, uiauth.CookieAuth)
}

func (e *env) start(t *testing.T, ret string) (*url.URL, *http.Cookie) {
	rec := httptest.NewRecorder()
	e.m.Start(rec, httptest.NewRequest(http.MethodGet, StartPath+"?return="+url.QueryEscape(ret), nil))
	return e.begin(t, rec)
}

func (e *env) authorize(t *testing.T, u *url.URL) url.Values {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(u.String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	return loc.Query()
}

func (e *env) callback(q url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, CallbackPath+"?"+q.Encode(), nil)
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

// Spec 8.5 mode github (EE-180): the OAuth flow of the App with PKCE S256
// at platform.webUrl, GET /user, the session with the token and the expiry
// cap of the user token; plumbline_github_requests_total counts the code
// exchange and the user read (Spec 10.4.2, M4 critic C-17).
func TestSignIn(t *testing.T) {
	for _, tc := range []struct {
		name      string
		expiresIn time.Duration
		capped    bool
	}{{"token expiry before sessionAge", 8 * time.Hour, true}, {"token without expiry", 0, false}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, fakegh.OAuthConfig{ExpiresIn: tc.expiresIn}, "")
			e.oauth.SignInAs("octo")
			u, ac := e.start(t, "/ui/orgs/acme")
			q := u.Query()
			if !strings.HasSuffix(u.Path, "/login/oauth/authorize") || q.Get("client_id") != e.oauth.ClientID() ||
				q.Get("redirect_uri") != publicURL+CallbackPath || q.Get("code_challenge_method") != "S256" || q.Has("scope") {
				t.Fatalf("authorization URL %s", u)
			}
			rec := e.callback(e.authorize(t, u), ac)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/ui/orgs/acme" {
				t.Fatalf("callback %d %s", rec.Code, rec.Header().Get("Location"))
			}
			// Spec 8.1, Spec 10.10.22: the callback counts ok.
			if e.result != "ok" {
				t.Fatalf("count result %q", e.result)
			}
			sc := cookieOf(rec, uiauth.CookieSession)
			s, tok, _, err := e.store.Lookup(context.Background(), sc.Value)
			if err != nil {
				t.Fatal(err)
			}
			if s.Mode != Mode || s.Subject != "github:41" || s.DisplayName != "octo" || s.PlatformLogin != "octo" || !s.HasPlatformToken {
				t.Fatalf("session %+v", s)
			}
			if tok == nil || !strings.HasPrefix(tok.Token, "ghu_") || tok.UserID != 41 || tok.Login != "octo" {
				t.Fatal("token data")
			}
			if tc.capped {
				if d := tok.Expiry.Sub(s.ExpiresAt); d != 0 || s.ExpiresAt.After(e.now.Add(8*time.Hour+time.Minute)) {
					t.Fatalf("expires %v, token %v", s.ExpiresAt, tok.Expiry)
				}
			} else if !s.ExpiresAt.Equal(e.now.Add(12*time.Hour)) || !tok.Expiry.IsZero() {
				t.Fatalf("expires %v", s.ExpiresAt)
			}
			// Spec 8.7: the cookie lasts until expires_at.
			if d := sc.Expires.Sub(s.ExpiresAt); sc.MaxAge <= 0 || d > time.Second || d < -time.Second {
				t.Fatalf("cookie %+v", sc)
			}
			if got := counterValue(e.reqs.WithLabelValues(EndpointAccessToken, "200")); got != 1 {
				t.Fatalf("exchange count %v", got)
			}
			if got := counterValue(e.reqs.WithLabelValues(rbac.EndpointUser, "200")); got != 1 {
				t.Fatalf("user count %v", got)
			}
			if last := e.store.Audit[len(e.store.Audit)-1]; last.Action != audit.ActionSessionSignIn || last.Result != audit.ResultOK {
				t.Fatalf("audit %+v", last)
			}
		})
	}
}

// Spec 8.5 "GitHub account link": the auth cookie binds the link to the
// id_hash of the session; the link rotates the session ID and stores the
// token; account.link is written.
func TestLink(t *testing.T) {
	e := newEnv(t, fakegh.OAuthConfig{}, "")
	ctx := context.Background()
	cookie, s, err := e.store.Create(ctx, uiauth.NewSession{Mode: "oidc", Subject: "oidc:https://idp#u", ExpiresAt: e.now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	e.m.Link(rec, httptest.NewRequest(http.MethodGet, LinkPath+"?return=/ui/account", nil), s)
	u, ac := e.begin(t, rec)
	st, err := uiauth.OpenAuth(e.keys, ac.Value, e.now)
	if err != nil || st.Purpose != uiauth.PurposeLink || string(st.LinkSession) != string(s.IDHash) {
		t.Fatalf("auth state %+v %v", st, err)
	}
	q := e.authorize(t, u)

	// Another session of the browser: refused before the exchange.
	other, _, _ := e.store.Create(ctx, uiauth.NewSession{Mode: "oidc", Subject: "oidc:https://idp#v", ExpiresAt: e.now.Add(time.Hour)})
	// Spec 10.10.22: a refused link callback counts invalid.
	if rec := e.callback(q, ac, &http.Cookie{Name: uiauth.CookieSession, Value: other}); rec.Code != http.StatusForbidden || e.result != "invalid" {
		t.Fatalf("other session %d %q", rec.Code, e.result)
	}
	if rec := e.callback(q, ac); rec.Code != http.StatusForbidden || e.result != "invalid" {
		t.Fatalf("no session %d %q", rec.Code, e.result)
	}
	for _, r := range e.oauth.OAuthRequests() {
		if r.Path == "/login/oauth/access_token" {
			t.Fatal("an exchange for a refused link")
		}
	}

	rec = e.callback(q, ac, &http.Cookie{Name: uiauth.CookieSession, Value: cookie})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/ui/account" || e.result != "ok" {
		t.Fatalf("link %d %q", rec.Code, e.result)
	}
	nc := cookieOf(rec, uiauth.CookieSession)
	if nc == nil || nc.Value == cookie {
		t.Fatal("no new session cookie after the link")
	}
	if _, _, _, err := e.store.Lookup(ctx, cookie); err == nil {
		t.Fatal("the old cookie stays valid")
	}
	ls, tok, _, err := e.store.Lookup(ctx, nc.Value)
	if err != nil || ls.Subject != "oidc:https://idp#u" || ls.PlatformLogin != "octo" || tok == nil || tok.UserID != 41 {
		t.Fatalf("linked session %+v %v", ls, err)
	}
	if last := e.store.Audit[len(e.store.Audit)-1]; last.Action != audit.ActionAccountLink {
		t.Fatalf("audit %+v", last)
	}
	// A link writes no session.sign-in row.
	for _, row := range e.store.Audit {
		if row.Result == audit.ResultDenied {
			t.Fatalf("denied row for a link: %+v", row)
		}
	}
}

func TestLinkPreconditions(t *testing.T) {
	e := newEnv(t, fakegh.OAuthConfig{}, "")
	rec := httptest.NewRecorder()
	e.m.Link(rec, httptest.NewRequest(http.MethodGet, LinkPath, nil), &auth.Session{Mode: Mode})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("github session %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	e.m.Link(rec, httptest.NewRequest(http.MethodGet, LinkPath, nil), nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("no session %d", rec.Code)
	}
	n := newEnv(t, fakegh.OAuthConfig{}, "")
	n.m.oauth.ClientID = ""
	rec = httptest.NewRecorder()
	n.m.Link(rec, httptest.NewRequest(http.MethodGet, LinkPath, nil), &auth.Session{Mode: "oidc"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("no client id %d", rec.Code)
	}
	if e.m.Name() != Mode || e.m.SignOutTarget(context.Background(), nil) != "" {
		t.Fatal("name or sign-out target")
	}
}

// Spec 8.3: the causes of a denied session.sign-in row of the mode github.
func TestCallbackRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		run   func(t *testing.T, e *env) *httptest.ResponseRecorder
		cause string
	}{
		{"no auth cookie", func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, _ := e.start(t, "/ui/")
			return e.callback(e.authorize(t, u))
		}, CauseAuthCookie},
		{"auth cookie of the mode oidc", func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, _ := e.start(t, "/ui/")
			q := e.authorize(t, u)
			st, _ := uiauth.NewAuthState(uiauth.PurposeOIDC, "/ui/", nil, e.now)
			st.State = q.Get("state")
			v, _ := uiauth.SealAuth(e.keys, st)
			return e.callback(q, &http.Cookie{Name: uiauth.CookieAuth, Value: v})
		}, CauseAuthCookie},
		{"state", func(t *testing.T, e *env) *httptest.ResponseRecorder {
			u, ac := e.start(t, "/ui/")
			q := e.authorize(t, u)
			q.Set("state", "x")
			return e.callback(q, ac)
		}, CauseState},
		{"idp error", func(t *testing.T, e *env) *httptest.ResponseRecorder {
			e.oauth.FailNextAuthorize("access_denied")
			u, ac := e.start(t, "/ui/")
			return e.callback(e.authorize(t, u), ac)
		}, CauseIdPError},
		{"exchange", func(t *testing.T, e *env) *httptest.ResponseRecorder {
			e.oauth.FailNextExchange("bad_verification_code")
			u, ac := e.start(t, "/ui/")
			return e.callback(e.authorize(t, u), ac)
		}, CauseExchange},
		{"user lookup", func(t *testing.T, e *env) *httptest.ResponseRecorder {
			e.api.FailNext("GET /user", http.StatusBadGateway)
			u, ac := e.start(t, "/ui/")
			return e.callback(e.authorize(t, u), ac)
		}, CauseUserLookup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, fakegh.OAuthConfig{}, "")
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
			row := e.store.Audit[len(e.store.Audit)-1]
			if row.Action != audit.ActionSessionSignIn || row.Result != audit.ResultDenied || row.Details["cause"] != tc.cause ||
				row.Details["mode"] != Mode || row.Target != "" {
				t.Fatalf("row %+v", row)
			}
		})
	}
}

// The exchange counts also a failed answer (Spec 10.4.2).
func TestExchangeCountedWithoutAnswer(t *testing.T) {
	e := newEnv(t, fakegh.OAuthConfig{}, "")
	u, ac := e.start(t, "/ui/")
	q := e.authorize(t, u)
	e.oauth.Server.Close()
	if rec := e.callback(q, ac); rec.Code != http.StatusForbidden {
		t.Fatalf("status %d", rec.Code)
	}
	if got := counterValue(e.reqs.WithLabelValues(EndpointAccessToken, "error")); got != 1 {
		t.Fatalf("count %v", got)
	}
}

// Spec 8.3 (session.sign-in is "Written at: The callback of the mode oidc
// or github") and Spec 8.5 "GitHub account link" (M4 round 1 M4R1-SI-3):
// when github is not a sign-in mode, /oauth/github/callback serves only the
// link, so an absent or unreadable auth cookie, and an auth cookie of the
// purpose github, are a refused link: the 403 page, the auth cookie
// deleted, no audit row. When github is a sign-in mode, the same callback
// keeps the denied session.sign-in row with the cause auth-cookie.
func TestCallbackAuthCookieLinkOnly(t *testing.T) {
	for _, tc := range []struct {
		name  string
		modes []string
		row   bool
	}{
		{"github is a sign-in mode", []string{"oidc", "github"}, true},
		{"link only (oidc)", []string{"oidc"}, false},
		{"link only (gateway)", []string{"gateway"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, fakegh.OAuthConfig{}, "")
			u, ac := e.start(t, "/ui/") // an auth cookie of the purpose github
			q := e.authorize(t, u)
			e.m.o.Config.UI.SignInModes = tc.modes
			for _, c := range []struct {
				name   string
				cookie *http.Cookie
			}{
				{"no auth cookie", nil},
				{"unreadable auth cookie", &http.Cookie{Name: uiauth.CookieAuth, Value: "x"}},
				{"expired auth cookie", ac},
			} {
				before := len(e.store.Audit)
				if c.name == "expired auth cookie" {
					e.now = e.now.Add(time.Hour)
				}
				rec := e.callback(q, c.cookie)
				if rec.Code != http.StatusForbidden || cookieOf(rec, uiauth.CookieSession) != nil || e.result != "invalid" {
					t.Fatalf("%s: status %d, count result %q", c.name, rec.Code, e.result)
				}
				if ck := cookieOf(rec, uiauth.CookieAuth); ck == nil || ck.MaxAge >= 0 {
					t.Fatalf("%s: the auth cookie is not deleted", c.name)
				}
				rows := e.store.Audit[before:]
				switch {
				case tc.row && (len(rows) != 1 || rows[0].Action != audit.ActionSessionSignIn || rows[0].Result != audit.ResultDenied ||
					rows[0].Details["cause"] != CauseAuthCookie):
					t.Fatalf("%s: rows %+v, want one denied session.sign-in row", c.name, rows)
				case !tc.row && len(rows) != 0:
					t.Fatalf("%s: rows %+v, want none", c.name, rows)
				}
			}
		})
	}
	// An auth cookie of the purpose github that still opens is refused when
	// github is no sign-in mode: no exchange, no session, no row.
	e := newEnv(t, fakegh.OAuthConfig{}, "")
	e.oauth.SignInAs("octo")
	u, ac := e.start(t, "/ui/")
	q := e.authorize(t, u)
	e.m.o.Config.UI.SignInModes = []string{"oidc"}
	rec := e.callback(q, ac)
	if rec.Code != http.StatusForbidden || cookieOf(rec, uiauth.CookieSession) != nil || len(e.store.Audit) != 0 {
		t.Fatalf("purpose github without the mode: %d rows %+v", rec.Code, e.store.Audit)
	}
	for _, r := range e.oauth.OAuthRequests() {
		if r.Path == EndpointAccessToken {
			t.Fatal("an exchange for the purpose github without the mode")
		}
	}
}

// hangTransport holds each request whose path ends with suffix until the
// context of the request ends (an endpoint that accepts the connection and
// does not answer) or release is closed; it sends other requests to base.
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

// hangUsers is a UserResolver whose GET /user does not answer until the
// context ends or release is closed.
type hangUsers struct{ release chan struct{} }

func (h hangUsers) Resolve(ctx context.Context, _ string) (*auth.PlatformUser, error) {
	select {
	case <-ctx.Done():
		return nil, &auth.UnavailableError{RetryAfter: auth.DefaultRetryAfter}
	case <-h.release:
		return nil, errors.New("released by the test")
	}
}

// Spec 7.1 (a page has the write deadline of 30 s for the full response)
// and Spec 8.7 (the error pages show an error ID): the code exchange and
// GET /user of a callback together get at most the callback budget
// (uiauth.CallbackTimeout, here shortened) from the start of the callback,
// so the denied row (Spec 8.3) and the 403 page come well before the write
// deadline when the token endpoint or GET /user does not answer.
func TestCallbackHangs(t *testing.T) {
	if New(Options{Config: &config.Config{}}).callTimeout != uiauth.CallbackTimeout {
		t.Fatal("the default call timeout is not uiauth.CallbackTimeout")
	}
	for _, tc := range []struct {
		name  string
		token bool // the token endpoint hangs; else GET /user
		cause string
	}{
		{"token endpoint", true, CauseExchange},
		{"GET /user", false, CauseUserLookup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, fakegh.OAuthConfig{}, "")
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			o := e.m.o
			o.CallTimeout = 300 * time.Millisecond
			if tc.token {
				o.HTTPClient = &http.Client{Transport: hangTransport{base: http.DefaultTransport, suffix: EndpointAccessToken, release: release}}
			} else {
				o.Users = hangUsers{release: release}
			}
			e.m = New(o)
			u, ac := e.start(t, "/ui/")
			q := e.authorize(t, u)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- e.callback(q, ac) }()
			select {
			case rec := <-done:
				if rec.Code != http.StatusForbidden || cookieOf(rec, uiauth.CookieSession) != nil {
					t.Fatalf("status %d", rec.Code)
				}
				row := e.store.Audit[len(e.store.Audit)-1]
				if row.Result != audit.ResultDenied || row.Details["cause"] != tc.cause {
					t.Fatalf("row %+v", row)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the callback waits for a call that does not answer")
			}
		})
	}
}
