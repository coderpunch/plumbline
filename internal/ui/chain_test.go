package ui

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// securityHeaders are the headers of Spec 8.7 that each response under /ui
// and /oauth has (supports ST-06).
var securityHeaders = []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy", "Cross-Origin-Opener-Policy", "Cache-Control"}

// Spec 8.7 "Order of the UI checks" steps 2, 3, 5 and 7 (supports ST-06):
// the headers are on each response, also on redirects, error pages and the
// /oauth paths; the path check runs before the authentication (the Auth
// middleware) and answers the 404 page; /ui gets 308 to /ui/; the route
// lookup runs after the authentication: an unknown path gets the 404 page
// and a wrong method 405 with Allow.
func TestChainOrder(t *testing.T) {
	for _, tc := range []struct {
		method, target string
		code           int
		middleware     bool   // the Auth middleware ran
		location       string // Location
		allow          string
	}{
		{http.MethodGet, "/ui/./about", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/../ui/about", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/%2e%2e/ui/about", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/%2E/about", http.StatusNotFound, false, "", ""},
		{http.MethodPost, "/ui/%2e/sign-out", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui//about", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/orgs/a%2fb", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/orgs/a%2Fb", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/orgs/a%5cb", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/orgs/a%5Cb", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/orgs/a%00b", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/orgs/a%0Ab", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/orgs/a%7Fb", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui/orgs/a\\b", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/oauth/%2e%2e/ui/about", http.StatusNotFound, false, "", ""},
		{http.MethodGet, "/ui", http.StatusPermanentRedirect, false, "/ui/", ""},
		{http.MethodGet, "/ui?state=failed", http.StatusPermanentRedirect, false, "/ui/?state=failed", ""},
		{http.MethodHead, "/ui", http.StatusPermanentRedirect, false, "/ui/", ""},
		// Spec 8.7 "CSRF": an unsafe method on /ui is not redirected; it goes
		// through the Auth middleware, then the route lookup (404).
		{http.MethodPost, "/ui", http.StatusNotFound, true, "", ""},
		{http.MethodPost, "/ui?x=1", http.StatusNotFound, true, "", ""},
		{http.MethodPut, "/ui", http.StatusNotFound, true, "", ""},
		{http.MethodPatch, "/ui", http.StatusNotFound, true, "", ""},
		{http.MethodDelete, "/ui", http.StatusNotFound, true, "", ""},
		{http.MethodGet, "/ui/nope", http.StatusNotFound, true, "", ""},
		{http.MethodGet, "/ui/sign-out", http.StatusMethodNotAllowed, true, "", "POST"},
		{http.MethodPut, "/ui/admin/queues", http.StatusMethodNotAllowed, true, "", "GET, POST"},
		{http.MethodGet, "/oauth/github/callback", http.StatusFound, true, "", ""},
		{http.MethodGet, "/ui/static/nope.css", http.StatusNotFound, true, "", ""},
	} {
		f := &fakeAuth{}
		h, _, _ := newUI(t, Options{Auth: f})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.target, nil))
		name := tc.method + " " + tc.target
		if w.Code != tc.code {
			t.Errorf("%s: %d, want %d", name, w.Code, tc.code)
		}
		if ran := slices.Contains(f.calls, "middleware"); ran != tc.middleware {
			t.Errorf("%s: the Auth middleware ran: %v, want %v", name, ran, tc.middleware)
		}
		if got := w.Header().Get("Location"); got != tc.location {
			t.Errorf("%s: Location %q, want %q", name, got, tc.location)
		}
		if got := w.Header().Get("Allow"); got != tc.allow {
			t.Errorf("%s: Allow %q, want %q", name, got, tc.allow)
		}
		for _, k := range securityHeaders {
			if w.Header().Get(k) == "" {
				t.Errorf("%s: no header %s", name, k)
			}
		}
		if w.Code == http.StatusNotFound && !strings.Contains(w.Body.String(), `data-testid="error"`) {
			t.Errorf("%s: 404 without the error page", name)
		}
	}
}

// Spec 8.7 "CSRF" and "Order of the UI checks" steps 4 to 7 (supports
// ST-06): a POST, PUT, PATCH or DELETE of the exact path /ui, cross-site,
// without a session or without the token, gets the 403 of the Auth
// middleware, not the 308 to /ui/ (a route answer of step 7).
func TestUnsafeRootRefused(t *testing.T) {
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, target := range []string{"/ui", "/ui?x=1"} {
			for _, hdr := range []map[string]string{
				{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, // cross-site, no session, no token
				{"Sec-Fetch-Site": "same-origin"},                                  // no session, no token
				{"Sec-Fetch-Site": "same-origin", "X-CSRF-Token": "wrong"},         // a wrong token
			} {
				f := &fakeAuth{refuseUnsafe: true}
				h, _, _ := newUI(t, Options{Auth: f})
				r := httptest.NewRequest(m, target, nil)
				for k, v := range hdr {
					r.Header.Set(k, v)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				name := m + " " + target + " " + hdr["Sec-Fetch-Site"]
				if w.Code != http.StatusForbidden || w.Header().Get("Location") != "" {
					t.Errorf("%s: %d Location %q, want 403 without Location", name, w.Code, w.Header().Get("Location"))
				}
				if !slices.Contains(f.calls, "middleware") {
					t.Errorf("%s: the Auth middleware did not run", name)
				}
				for _, k := range securityHeaders {
					if w.Header().Get(k) == "" {
						t.Errorf("%s: no header %s", name, k)
					}
				}
			}
		}
	}
}

// Spec 8.5 (M4 Q-14): the Auth middleware wraps every request; /oauth goes
// to Auth.OAuthHandler; POST /ui/sign-out and POST /ui/account/unlink go
// to Auth.
func TestAuthDispatch(t *testing.T) {
	f := &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &auth.Session{Mode: "oidc"}}
	h, _ := newTestUI(t, f)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/oauth/github/callback"},
		{http.MethodPost, "/ui/sign-out"},
		{http.MethodPost, "/ui/account/unlink"},
	} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, tc.path, nil))
	}
	want := []string{"middleware", "oauth /oauth/github/callback", "middleware", "sign-out", "middleware", "unlink"}
	if !slices.Equal(f.calls, want) {
		t.Fatalf("calls = %v, want %v", f.calls, want)
	}
}

// Spec 8.7 "Order of the UI checks" step 8 and Spec 8.6 rules: the grant of
// each route. A user without a role who opens /ui/ gets 303 to
// /ui/account, each other screen the 403 page; the scopes of Spec 8.6 on
// the organization or repository of the path; the system grant for an
// admin screen and for a POST System action, before the handler (the
// service operation of the route then writes the denied audit row, Spec
// 8.3; TestAdminActionsDeniedFirst).
func TestAuthorize(t *testing.T) {
	viewer, operator, admin := uiPrincipal(auth.RoleViewer), uiPrincipal(auth.RoleOperator), uiPrincipal(auth.RoleAdmin)
	noRole := uiPrincipal("")
	for _, tc := range []struct {
		name     string
		method   string
		grant    Grant
		ps       Params
		p        *auth.Principal
		ok       bool
		code     int
		location string
		req      *auth.Requirement
	}{
		{"public without a session", http.MethodGet, GrantPublic, nil, nil, true, 0, "", nil},
		{"session without a session", http.MethodGet, GrantSession, nil, nil, false, http.StatusUnauthorized, "", nil},
		{"session, no role", http.MethodGet, GrantSession, nil, noRole, true, 0, "", nil},
		{"/ui/ no role", http.MethodGet, GrantAnyScope, nil, noRole, false, http.StatusSeeOther, "/ui/account", nil},
		{"/ui/ viewer", http.MethodGet, GrantAnyScope, nil, viewer, true, 0, "", nil},
		// Spec 8.6 rules: "Each other screen gives this user the 403 page"
		// (About included; M4 Q-16).
		{"about no role", http.MethodGet, GrantScoped, nil, noRole, false, http.StatusForbidden, "", nil},
		{"about viewer", http.MethodGet, GrantScoped, nil, viewer, true, 0, "", nil},
		{"org screen no role", http.MethodGet, GrantOrgAny, Params{"org": "acme"}, noRole, false, http.StatusForbidden, "", nil},
		{"org screen viewer", http.MethodGet, GrantOrgAny, Params{"org": "acme"}, viewer, true, 0, "", nil},
		{"org report viewer", http.MethodGet, GrantOrgWrite, Params{"org": "acme"}, viewer, false, http.StatusForbidden, "",
			&auth.Requirement{AnyOf: []auth.Scope{auth.ScopeOrgWrite}, Org: "acme"}},
		{"org report operator", http.MethodGet, GrantOrgWrite, Params{"org": "acme"}, operator, true, 0, "",
			&auth.Requirement{AnyOf: []auth.Scope{auth.ScopeOrgWrite}, Org: "acme"}},
		{"repo read viewer", http.MethodGet, GrantRepoRead, Params{"orgRepo": "acme/infra/web%20app"}, viewer, true, 0, "",
			&auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoRead, auth.ScopeOrgWrite}, Org: "acme/infra", Repo: "web app"}},
		{"repo write viewer", http.MethodPost, GrantRepoWrite, Params{"orgRepo": "acme/web"}, viewer, false, http.StatusForbidden, "",
			&auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoWrite, auth.ScopeOrgWrite}, Org: "acme", Repo: "web"}},
		{"repo write operator", http.MethodPost, GrantRepoWrite, Params{"orgRepo": "acme/web"}, operator, true, 0, "",
			&auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoWrite, auth.ScopeOrgWrite}, Org: "acme", Repo: "web"}},
		{"admin screen operator", http.MethodGet, GrantSystem, nil, operator, false, http.StatusForbidden, "", &auth.Requirement{System: true}},
		{"admin screen admin", http.MethodGet, GrantSystem, nil, admin, true, 0, "", &auth.Requirement{System: true}},
		{"admin action viewer", http.MethodPost, GrantSystem, nil, viewer, false, http.StatusForbidden, "", &auth.Requirement{System: true}},
		{"admin action admin", http.MethodPost, GrantSystem, nil, admin, true, 0, "", &auth.Requirement{System: true}},
	} {
		svc := &fakeServices{}
		_, u, _ := newUI(t, Options{Auth: &fakeAuth{p: tc.p}, Services: svc})
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, "/ui/x", nil)
		got := u.authorize(w, r, &route{method: tc.method, grant: tc.grant}, tc.ps)
		if got != tc.ok {
			t.Errorf("%s: authorize = %v, want %v", tc.name, got, tc.ok)
		}
		if !tc.ok && (w.Code != tc.code || w.Header().Get("Location") != tc.location) {
			t.Errorf("%s: %d Location %q, want %d %q", tc.name, w.Code, w.Header().Get("Location"), tc.code, tc.location)
		}
		switch {
		case tc.req == nil && len(svc.reqs) > 0:
			t.Errorf("%s: Authorize called with %+v", tc.name, svc.reqs)
		case tc.req != nil && (len(svc.reqs) != 1 || !equalRequirement(svc.reqs[0], *tc.req)):
			t.Errorf("%s: requirements %+v, want %+v", tc.name, svc.reqs, *tc.req)
		}
	}
}

func equalRequirement(a, b auth.Requirement) bool {
	return a.System == b.System && slices.Equal(a.AnyOf, b.AnyOf) && a.Org == b.Org && a.Repo == b.Repo
}

// Spec 8.6 "Screens" (grant column) and M4 plan Section 2.6: the grant of
// each route of the table.
func TestRouteGrants(t *testing.T) {
	want := map[string]Grant{
		"GET /ui/static/{name}":                          GrantPublic,
		"GET /ui/sign-in":                                GrantPublic,
		"GET /ui/account":                                GrantSession,
		"GET /ui/about":                                  GrantScoped,
		"GET /ui/":                                       GrantAnyScope,
		"GET /ui/orgs/{org}":                             GrantOrgAny,
		"GET /ui/orgs/{org}/-/report":                    GrantOrgWrite,
		"GET /ui/repos/{orgRepo}/-/jobs":                 GrantRepoRead,
		"POST /ui/repos/{orgRepo}/-/jobs/run":            GrantRepoWrite,
		"POST /ui/repos/{orgRepo}/-/jobs/{jobId}/cancel": GrantRepoWrite,
		"GET /ui/admin/audit":                            GrantSystem,
		"POST /ui/admin/sessions/{handle}/delete":        GrantSystem,
	}
	for _, rt := range Routes() {
		if g, ok := want[rt.Method+" "+rt.Template]; ok && g != rt.Grant {
			t.Errorf("%s %s: grant %d, want %d", rt.Method, rt.Template, rt.Grant, g)
		}
		if strings.HasPrefix(rt.Template, "/ui/admin/") && rt.Grant != GrantSystem {
			t.Errorf("%s %s: an admin route without the system grant", rt.Method, rt.Template)
		}
	}
}

// deadlineWriter records the write deadlines that http.ResponseController
// sets.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (d *deadlineWriter) SetWriteDeadline(t time.Time) error {
	d.deadlines = append(d.deadlines, t)
	return nil
}

// Spec 7.1 (M4 critic addition C-14): a UI page has the write deadline of
// 30 s for the full response; the log download and the live log stream
// set none before the first write.
func TestWriteDeadline(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	h, _, _ := newUI(t, Options{Now: func() time.Time { return now }})
	for path, want := range map[string]bool{
		"/ui/about":         true,
		"/ui/sign-in":       true,
		"/ui/static/x.css":  true,
		"/oauth/oidc/start": true,
		"/ui/repos/acme/web/-/jobs/0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b/log":        false,
		"/ui/repos/acme/web/-/jobs/0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b/log/stream": false,
	} {
		w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		switch {
		case want && (len(w.deadlines) != 1 || !w.deadlines[0].Equal(now.Add(restapi.ResponseWriteDeadline))):
			t.Errorf("%s: deadlines %v, want one at now+30s", path, w.deadlines)
		case !want && len(w.deadlines) != 0:
			t.Errorf("%s: deadlines %v, want none before the first write", path, w.deadlines)
		}
	}
}

// Spec 8.7 "CSRF" and Spec 7.1: a request body above 1 MiB gets the 400
// page.
func TestBodyLimit(t *testing.T) {
	_, u, _ := newUI(t, Options{})
	h := u.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			u.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	for size, want := range map[int]int{restapi.BodyLimit - 10: http.StatusNoContent, restapi.BodyLimit + 1: http.StatusBadRequest} {
		body := "a=" + strings.Repeat("x", size-2)
		r := httptest.NewRequest(http.MethodPost, "/ui/admin/queues", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("body of %d bytes: %d, want %d", size, w.Code, want)
		}
	}
}

// tokenPrincipal is the principal of a session with a GitHub token and no
// role: a session of mode github, or a linked account without a role.
func tokenPrincipal() *auth.Principal {
	s := &auth.Session{Mode: "github", Subject: "github:42", PlatformLogin: "octocat", HasPlatformToken: true}
	return auth.NewUIPrincipal(s, false, nil, &auth.PlatformUser{ID: 42, Login: "octocat"}, "gho-test-token")
}

// Spec 8.4 ("A user without a role and without a GitHub scope gets the
// Account page at /ui/, and the 403 page on each other screen"), Spec 8.5
// "Group map" ("unless a GitHub account link gives scopes") and Spec 8.6
// rules: a GitHub token alone is not a scope. A session with a token whose
// GitHub map gives no scope on an installed organization or repository
// gets 303 to /ui/account on /ui/, the 403 page on About and on the
// organization screen, and a navigation without Organizations and About;
// with a mapped scope it gets the screens. The scope test runs once for
// each request, and a GitHub fault gives the 503 page.
func TestTokenWithoutScope(t *testing.T) {
	pools := []restapi.PoolImage{{Name: "default", Image: "ghcr.io/x/job:45.3.2@sha256:aaa", Digest: "sha256:aaa"}}
	session := &auth.Session{Mode: "github", Subject: "github:42", PlatformLogin: "octocat", HasPlatformToken: true}
	for _, tc := range []struct {
		name, path string
		orgs       []restapi.UIOrg
		orgsErr    error
		code       int
		location   string
		want       []string
		absent     []string
	}{
		{"/ui/ without a scope", "/ui/", nil, nil, http.StatusSeeOther, "/ui/account", nil, nil},
		{"about without a scope", "/ui/about", nil, nil, http.StatusForbidden, "", []string{`data-testid="error"`},
			[]string{"sha256:aaa", `data-testid="nav-orgs"`, `data-testid="nav-about"`}},
		{"org screen without a scope", "/ui/orgs/acme", nil, nil, http.StatusForbidden, "", []string{`data-testid="error"`}, nil},
		{"account without a scope", "/ui/account", nil, nil, http.StatusOK, "", []string{`data-testid="no-role"`, `data-testid="nav-account"`},
			[]string{`data-testid="nav-orgs"`, `data-testid="nav-about"`}},
		{"about with a scope", "/ui/about", []restapi.UIOrg{{}}, nil, http.StatusOK, "", []string{"sha256:aaa", `data-testid="nav-orgs"`, `data-testid="nav-about"`}, nil},
		{"account with a scope", "/ui/account", []restapi.UIOrg{{}}, nil, http.StatusOK, "", []string{`data-testid="nav-orgs"`, `data-testid="nav-about"`},
			[]string{`data-testid="no-role"`}},
		{"about, GitHub fault", "/ui/about", nil, &auth.UnavailableError{}, http.StatusServiceUnavailable, "", nil, []string{"sha256:aaa"}},
	} {
		svc := &fakeServices{pools: pools, orgs: tc.orgs, orgsErr: tc.orgsErr}
		h, _, _ := newUI(t, Options{Auth: &fakeAuth{p: tokenPrincipal(), s: session}, Services: svc})
		w := get(h, tc.path)
		if w.Code != tc.code || w.Header().Get("Location") != tc.location {
			t.Errorf("%s: %d Location %q, want %d %q", tc.name, w.Code, w.Header().Get("Location"), tc.code, tc.location)
		}
		checkBody(t, tc.name, w.Body.String(), tc.want, tc.absent)
		if svc.orgCalls != 1 {
			t.Errorf("%s: %d scope reads, want 1 for the request", tc.name, svc.orgCalls)
		}
	}
	// A static grant or the system grant needs no GitHub read.
	svc := &fakeServices{pools: pools}
	h, _, _ := newUI(t, Options{Auth: &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: session}, Services: svc})
	if w := get(h, "/ui/about"); w.Code != http.StatusOK || svc.orgCalls != 0 {
		t.Errorf("viewer: %d, %d scope reads", w.Code, svc.orgCalls)
	}
}

// Spec 8.4 "Caches" ("The platform lookups of one request share one
// budget: ... end 25 s after the start of the request, 5 s before the
// write deadline of 30 s") and Spec 7.1 (the Web UI has the same rules),
// M4 round 4 M4R4-FP-1: the guard sets the lookup budget once at the start
// of each UI request, before the session check, also on the per-write
// routes that have no write deadline; the request context itself keeps no
// deadline, so the database calls do not end with the budget.
func TestLookupBudget(t *testing.T) {
	_, u, _ := newUI(t, Options{})
	for _, path := range []string{
		"/ui/",
		"/ui/orgs/acme",
		"/ui/repos/acme/web/-/jobs/0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b/log",
		"/ui/repos/acme/web/-/jobs/0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b/log/stream",
	} {
		var got time.Time
		var plain bool
		h := u.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(20 * time.Millisecond) // a later lookup keeps the budget of the start
			_, plain = r.Context().Deadline()
			plain = !plain
			lctx, cancel := restapi.LookupContext(r.Context())
			defer cancel()
			got, _ = lctx.Deadline()
		}))
		before := time.Now()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		after := time.Now()
		if got.Before(before.Add(restapi.AuthDeadline)) || got.After(after.Add(restapi.AuthDeadline-20*time.Millisecond)) {
			t.Errorf("%s: lookup deadline %v, want the start of the request + %v (%v..%v)", path, got, restapi.AuthDeadline,
				before.Add(restapi.AuthDeadline), after.Add(restapi.AuthDeadline))
		}
		if !plain {
			t.Errorf("%s: the request context has a deadline", path)
		}
	}
}
