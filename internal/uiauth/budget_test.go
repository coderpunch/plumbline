package uiauth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/audit"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
	fakeoidc "github.com/coderpunch/plumbline/internal/testfake/oidc"
	"github.com/coderpunch/plumbline/internal/uiauth"
	"github.com/coderpunch/plumbline/internal/uiauth/oidcmode"
)

// Spec 8.4 "Caches" ("The platform lookups of one request share one
// budget: the identity lookup, the permission lookups and the lookups of a
// list filter end 25 s after the start of the request, 5 s before the
// write deadline of 30 s"), Spec 7.1 (the Web UI has the same rules), M4
// round 4 M4R4-FP-1: the identity lookup of the stored GitHub token at the
// session check runs under the budget that the request context carries
// (restapi.WithLookupBudget), not under the request context alone. When
// the budget ends before GitHub answers, the session check does not wait
// and does not fail: the stored token is used unchecked (as for a GitHub
// that does not answer, M4R1-SEC-1), so the RBAC calls of the request map
// rbac-unavailable on their own.
func TestSessionCheckLookupBudget(t *testing.T) {
	const slow = 3 * time.Second
	for _, tc := range []struct {
		name string
		left time.Duration // of the budget at the request
	}{
		{"budget ends during the lookup", 200 * time.Millisecond},
		{"budget already ended", -time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, []string{"oidc", "github"})
			tok := func(u fakegh.User) *uiauth.PlatformTokenData {
				return &uiauth.PlatformTokenData{Token: u.Token, UserID: u.ID, Login: u.Login}
			}
			for _, s := range []struct{ mode, subject string }{{"oidc", "oidc:https://idp#l"}, {"github", "github:11"}} {
				u := other
				var groups []string
				if s.mode == "github" {
					u = octo
				} else {
					groups = []string{"view"}
				}
				c := e.session(s.mode, s.subject, groups, tok(u))
				// GitHub answers GET /user only after slow.
				e.gh.FailNextWith("GET /user", fakegh.Failure{Delay: slow})
				r := req("GET", "/ui/", c, nil, "")
				start := time.Now().Add(-restapi.AuthDeadline + tc.left)
				r = r.WithContext(restapi.WithLookupBudget(r.Context(), start))
				t0 := time.Now()
				rec, sn := e.do(r)
				if el := time.Since(t0); el >= slow {
					t.Fatalf("%s: the session check waited %v after the end of the budget", s.mode, el)
				}
				if rec.Code != 200 || !sn.called || sn.p == nil {
					t.Fatalf("%s: %d, pages %v", s.mode, rec.Code, e.pages)
				}
				if v, _, ok := auth.PlatformToken(sn.p); !ok || v != u.Token {
					t.Fatalf("%s: the stored token is not used unchecked", s.mode)
				}
			}
		})
	}
}

// Spec 8.4 "Caches": without a request budget (a caller other than the
// Web UI handler) the identity lookup still gets the budget AuthDeadline
// from its start; a GitHub that answers in time gives the checked user.
func TestSessionCheckWithoutBudget(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	c := e.session("github", "github:11", nil, &uiauth.PlatformTokenData{Token: octo.Token, UserID: octo.ID, Login: octo.Login})
	rec, sn := e.do(req("GET", "/ui/", c, nil, "").WithContext(context.Background()))
	if rec.Code != 200 || sn.p == nil || sn.p.Platform == nil || sn.p.Platform.Login != octo.Login {
		t.Fatalf("%d %+v", rec.Code, sn.p)
	}
}

// Spec 8.4 "Caches" (the identity lookup and the permission lookups of one
// request end 25 s after its start) and M4 round 5 (M4R5-UI-1): the System
// check of the Sessions delete (GET /user for a mode-github admin whose
// identity entry is older than the rbac lifetime) runs under the lookup
// budget of the request. When the budget ends before GitHub answers, the
// delete answers *auth.UnavailableError at once (the 503 page with
// Retry-After 60) and writes no row (Spec 8.3: no decision).
func TestDeleteSessionLookupBudget(t *testing.T) {
	const slow = 3 * time.Second
	e := newEnv(t, []string{"oidc", "github"})
	e.session("oidc", "oidc:https://idp#a", nil, nil)
	gc := e.session("github", "github:11", nil, &uiauth.PlatformTokenData{Token: octo.Token, UserID: octo.ID, Login: octo.Login})
	_, sn := e.do(req("GET", "/ui/", gc, nil, ""))
	if sn.p == nil || !sn.p.System {
		t.Fatalf("admin principal %+v", sn.p)
	}
	list, _, err := e.svc.ListSessions(context.Background(), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	var h string
	for i := range list {
		if list[i].Subject == "oidc:https://idp#a" {
			h = uiauth.Handle(&list[i])
		}
	}
	rows := len(e.store.Audit)
	// The identity entry is older than the rbac lifetime: the check asks
	// GitHub, which answers only after slow.
	e.now = e.now.Add(time.Hour)
	e.gh.FailNextWith("GET /user", fakegh.Failure{Delay: slow})
	ctx := restapi.WithLookupBudget(context.Background(), time.Now().Add(-restapi.AuthDeadline+200*time.Millisecond))
	t0 := time.Now()
	err = e.svc.DeleteSession(ctx, sn.p, h)
	if el := time.Since(t0); el >= slow {
		t.Fatalf("the delete waited %v after the end of the budget", el)
	}
	var ue *auth.UnavailableError
	if !errors.As(err, &ue) || ue.RetryAfter != auth.DefaultRetryAfter {
		t.Fatalf("err %v", err)
	}
	if len(e.store.Audit) != rows {
		t.Fatalf("rows %+v", e.store.Audit[rows:])
	}
	if l, _, _ := e.svc.ListSessions(context.Background(), "", 10); len(l) != len(list) {
		t.Fatal("the session was deleted")
	}
}

// slowIssuer delays each request to the issuer path delay, and holds each
// request to the path hang until release is closed (an issuer that
// accepts the connection and does not answer).
type slowIssuer struct {
	base        http.RoundTripper
	delay, hang string
	by          time.Duration
	release     chan struct{}
}

func (s slowIssuer) RoundTrip(r *http.Request) (*http.Response, error) {
	var wait <-chan time.Time
	switch {
	case strings.HasSuffix(r.URL.Path, s.hang):
		wait = nil
	case strings.HasSuffix(r.URL.Path, s.delay):
		wait = time.After(s.by)
	default:
		return s.base.RoundTrip(r)
	}
	select {
	case <-wait:
		return s.base.RoundTrip(r)
	case <-s.release:
		return nil, errors.New("released by the test")
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

// Spec 7.1 (a page has the write deadline of 30 s for the full response),
// Spec 8.4 "Caches" (the lookup budget of a request ends 25 s after its
// start, 5 s before the write deadline), Spec 8.5 mode oidc and Spec 8.7
// "Errors" (the error page with its error ID), M4 round 5 (M4R5-SI-1,
// M4R5-SEC-1, M4R5-UI-1, M4R5-TLS-1): a user with an oidc session and a
// linked GitHub token signs in again. The session check of the Middleware
// waits for a slow GET /user, the token endpoint answers late and the
// JWKS fetch for the ID token does not answer. The issuer calls of the
// callback end with the lookup budget of the request, so the 503 page is
// written before the budget ends plus a margin, never after the write
// deadline. The budget is shortened here by its start.
func TestSignInAgainRequestBudget(t *testing.T) {
	const (
		left  = 2 * time.Second        // of the budget at the start of the request
		steps = 500 * time.Millisecond // GET /user and the token endpoint each
	)
	p := fakeoidc.Start(t, fakeoidc.Config{RedirectURIs: []string{publicURL + "/oauth/oidc/callback"}, RequirePKCE: true})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var m *oidcmode.OIDC
	e := newEnv(t, []string{"oidc"}, func(e *env, o *uiauth.Options) {
		o.Config.UI.SessionAge = 12 * time.Hour
		o.Config.UI.OIDC = config.UIOIDC{IssuerURL: config.URL(p.Issuer()), ClientID: p.ClientID(), Scopes: []string{"openid"}, GroupsClaim: "groups"}
		hc := *p.Client()
		hc.Transport = slowIssuer{base: p.Client().Transport, delay: fakeoidc.EndpointToken, hang: fakeoidc.EndpointJWKS, by: steps, release: release}
		m = oidcmode.New(oidcmode.Options{Config: o.Config, ClientSecret: config.NewSecret(p.ClientSecret()), Store: e.store,
			Keys: e.keys, HTTPClient: &hc, ErrorPage: o.ErrorPage})
		o.Modes = []uiauth.FlowMode{m, e.github}
	})
	lc := e.session("oidc", "oidc:https://idp#l", []string{"view"}, &uiauth.PlatformTokenData{Token: other.Token, UserID: other.ID, Login: other.Login})
	h := e.svc.Middleware(e.svc.OAuthHandler())

	// The start of the sign-in (Spec 8.5 mode oidc step 2) and the
	// authorization at the issuer.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req("GET", "/oauth/oidc/start?return=%2Fui%2F", lc, nil, ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("start %d", rec.Code)
	}
	var authCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == uiauth.CookieAuth {
			authCookie = c
		}
	}
	nc := *p.Client()
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := nc.Get(rec.Header().Get("Location"))
	if err != nil || authCookie == nil {
		t.Fatalf("authorize: %v, auth cookie %v", err, authCookie)
	}
	resp.Body.Close()
	cb, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}

	// GitHub answers GET /user for the linked token only after steps.
	e.gh.FailNextWith("GET /user", fakegh.Failure{Delay: steps})
	r := req("GET", "/oauth/oidc/callback?"+cb.RawQuery, lc, nil, "")
	r.AddCookie(&http.Cookie{Name: authCookie.Name, Value: authCookie.Value})
	start := time.Now()
	r = r.WithContext(restapi.WithLookupBudget(r.Context(), start.Add(-restapi.AuthDeadline+left)))
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		done <- rec
	}()
	select {
	case rec := <-done:
		if took := time.Since(start); took < 2*steps || took > left+time.Second {
			t.Fatalf("the callback took %v", took)
		}
		if rec.Code != http.StatusServiceUnavailable || len(e.pages) == 0 || e.pages[len(e.pages)-1] != http.StatusServiceUnavailable {
			t.Fatalf("status %d, pages %v", rec.Code, e.pages)
		}
		// The only row is the sign-in of the session of the request: a
		// fault writes none (Spec 8.1, M4 critic C-11).
		if len(e.store.Audit) != 1 || e.store.Audit[0].Action != audit.ActionSessionSignIn || e.store.Audit[0].Result != audit.ResultOK {
			t.Fatalf("rows %+v", e.store.Audit)
		}
		if _, _, _, err := e.store.Lookup(context.Background(), lc); err != nil {
			t.Fatalf("the session of the request: %v", err)
		}
	case <-time.After(left + 4*time.Second):
		t.Fatal("the callback waits for the issuer after the end of the request budget")
	}
}
