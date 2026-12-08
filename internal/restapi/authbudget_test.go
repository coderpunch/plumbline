package restapi

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// slowAuthn is a platform lookup that gets no answer before the context of
// the call ends: it returns the context error, as rbac.GitHub does when its
// caller's context ends (not a platform failure). With "platform" it
// answers a platform principal at once. It keeps the deadline it saw.
type slowAuthn struct{ deadline *time.Time }

// AuthenticateUI implements auth.Authenticator (Spec 8.1): the REST tests
// send no UI request.
func (slowAuthn) AuthenticateUI(context.Context, *http.Request) (*auth.Principal, *auth.Session, error) {
	return nil, nil, auth.ErrUnauthenticated
}

func (a slowAuthn) AuthenticateAPI(ctx context.Context, r *http.Request) (*auth.Principal, error) {
	if d, ok := ctx.Deadline(); ok && a.deadline != nil {
		*a.deadline = d
	}
	if r.Header.Get("Authorization") == "platform" {
		return auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 9, Login: "alice"}, "gho_x", true, nil), nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// slowAuthz is a permission lookup that gets no answer before the context
// of the call ends.
type slowAuthz struct{ deadline *time.Time }

func (a slowAuthz) Check(ctx context.Context, _ *auth.Principal, _ auth.Requirement) error {
	if d, ok := ctx.Deadline(); ok && a.deadline != nil {
		*a.deadline = d
	}
	<-ctx.Done()
	return errors.Join(errors.New("rbac: decode /user/memberships/orgs"), ctx.Err())
}

func (slowAuthz) FilterOrgs(context.Context, *auth.Principal, []auth.Scope, []string) ([]string, error) {
	return nil, errors.New("not used")
}

func (slowAuthz) FilterRepos(context.Context, *auth.Principal, []auth.Scope, string, []string) ([]string, error) {
	return nil, errors.New("not used")
}

// Spec 8.4 "GitHub map" (429, 5xx or a timeout: the request gets 503
// strict / 500 ee with Retry-After), Spec 7.1 (write deadline of 30 s for
// the full response), Spec 7.2 rbac-unavailable, M3 round 4 R4-FP-03: the
// GitHub calls of the authentication and authorization steps of one
// request share one budget that ends AuthDeadline after the start, safely
// before ResponseWriteDeadline. A lookup that the budget ends gives
// rbac-unavailable with Retry-After, an answer that the client still gets.
func TestAuthDeadline(t *testing.T) {
	if AuthDeadline <= 0 || AuthDeadline > ResponseWriteDeadline-5*time.Second {
		t.Fatalf("AuthDeadline %v is not safely below ResponseWriteDeadline %v", AuthDeadline, ResponseWriteDeadline)
	}
	for _, tc := range []struct {
		name, mode, method, path, authz string
		status                          int
		message                         string
	}{
		{"identity strict", "strict", "GET", "/system/v1/status", "slow", 503, MessageRBACUnavailable},
		{"identity ee", "ee", "GET", "/api/v1/orgs", "slow", 500, apierr.MessageInternal},
		{"identity extension system row", "ee", "GET", "/plumbline/v1/pools", "slow", 503, MessageRBACUnavailable},
		{"permission strict", "strict", "GET", "/api/v1/orgs/coderpunch/-/libyears", "platform", 503, MessageRBACUnavailable},
		{"permission ee", "ee", "GET", "/api/v1/repos/coderpunch/app/-/libyears", "platform", 500, apierr.MessageInternal},
		{"permission extension", "ee", "GET", "/plumbline/v1/repos/coderpunch/app/-/post-run", "platform", 503, MessageRBACUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(tc.mode)
			cfg.RBAC.Enabled = true
			o := testOptions(nil, cfg)
			start := time.Now().Add(-AuthDeadline - time.Millisecond) // the budget has ended
			o.Now = func() time.Time { return start }
			var seen time.Time
			o.Authenticator = slowAuthn{deadline: &seen}
			o.Authorizer = slowAuthz{deadline: &seen}
			w := do(New(o), tc.method, tc.path, "", tc.authz)
			if w.Code != tc.status || w.Header().Get("Retry-After") != "60" {
				t.Fatalf("%d Retry-After %q; body %s", w.Code, w.Header().Get("Retry-After"), w.Body.String())
			}
			body := decode[errBody](t, w)
			if body.PlumblineCode != "rbac-unavailable" || body.Message != tc.message {
				t.Fatalf("body %+v", body)
			}
			if want := start.Add(AuthDeadline); !seen.Equal(want) {
				t.Fatalf("the lookup ran with the deadline %v, want %v", seen, want)
			}
		})
	}
}

// Spec 8.4 "List filters" (one lookup failure fails the list), M3 round 4
// R4-FP-03: a permission lookup of a list filter that the budget of the
// request ends fails the list with rbac-unavailable; a lookup whose
// request context ended (the client went away) stays an error of its own.
func TestVisibleAuthDeadline(t *testing.T) {
	h := New(testOptions(nil, testConfig("strict"))).(*Handler)
	h.authz = slowAuthz{}
	req := auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoRead}, Org: "coderpunch", Repo: "app"}
	p := auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 9, Login: "alice"}, "gho_x", false, nil)

	c := &call{r: testRequest(), p: p, mode: apierr.ModeStrict}
	actx, cancel := context.WithDeadlineCause(context.Background(), time.Now(), errAuthDeadline)
	defer cancel()
	c.actx = actx
	ok, err := h.visible(c, req)
	if ok {
		t.Fatal("visible")
	}
	if e := wantAPIError(t, err, apierr.CodeRBACUnavailable); e.RetryAfter != 60 {
		t.Fatalf("%+v", e)
	}

	gone, stop := context.WithCancel(context.Background())
	stop()
	c = &call{r: testRequest().WithContext(gone), p: p, mode: apierr.ModeStrict}
	gctx, gcancel := context.WithDeadlineCause(gone, time.Now().Add(time.Hour), errAuthDeadline)
	defer gcancel()
	c.actx = gctx
	if _, err := h.visible(c, req); err == nil {
		t.Fatal("no error")
	} else if _, undecided := errors.AsType[errUndecided](err); undecided {
		t.Fatalf("a request that ended gives rbac-unavailable: %v", err)
	}
}

// fastAuthz is a permission lookup that answers at once with err and keeps
// the deadline of each call.
type fastAuthz struct {
	slowAuthz
	deadlines *[]time.Time
	err       error
}

func (a fastAuthz) Check(ctx context.Context, _ *auth.Principal, _ auth.Requirement) error {
	d, _ := ctx.Deadline()
	*a.deadlines = append(*a.deadlines, d)
	return a.err
}

// Spec 8.4 "Caches" ("The platform lookups of one request share one
// budget: the identity lookup, the permission lookups and the lookups of a
// list filter end 25 s after the start of the request, 5 s before the
// write deadline of 30 s") and Spec 7.1 ("The Web UI on port 8080 has the
// same rules"), M4 round 4 M4R4-FP-1: the service calls of one UI request
// share the budget that WithLookupBudget put in the request context at
// its start, not a budget of their own from the start of each call. A
// lookup that the budget ends gives *auth.UnavailableError with Retry-After
// 60 s at the end of the budget; the database calls keep the request
// context.
func TestServiceLookupBudget(t *testing.T) {
	req := auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoRead}, Org: "coderpunch", Repo: "app"}
	viewer := uiRole(auth.RoleViewer)

	t.Run("calls of one request share its budget", func(t *testing.T) {
		h := NewHandler(testOptions(nil, testConfig("strict")))
		var seen []time.Time
		h.authz = fastAuthz{deadlines: &seen}
		s := h.Service()
		start := time.Now().Add(-10 * time.Second) // the page started 10 s ago
		ctx := WithLookupBudget(context.Background(), start)
		for range 3 {
			if err := s.Authorize(ctx, viewer, req); err != nil {
				t.Fatal(err)
			}
		}
		for i, d := range seen {
			if want := start.Add(AuthDeadline); !d.Equal(want) {
				t.Errorf("call %d: deadline %v, want %v (the start of the request + AuthDeadline)", i, d, want)
			}
		}
		if len(seen) != 3 {
			t.Fatalf("%d lookups", len(seen))
		}
	})

	t.Run("without a request budget", func(t *testing.T) {
		h := NewHandler(testOptions(nil, testConfig("strict")))
		var seen []time.Time
		h.authz = fastAuthz{deadlines: &seen}
		before := time.Now()
		if err := h.Service().Authorize(context.Background(), viewer, req); err != nil {
			t.Fatal(err)
		}
		if len(seen) != 1 || seen[0].Before(before.Add(AuthDeadline)) || seen[0].After(time.Now().Add(AuthDeadline)) {
			t.Fatalf("deadlines %v, want AuthDeadline from the call", seen)
		}
	})

	t.Run("the end of the budget gives rbac-unavailable", func(t *testing.T) {
		h := NewHandler(testOptions(nil, testConfig("strict")))
		var seen time.Time
		h.authz = slowAuthz{deadline: &seen}
		// The identity lookup of the session check used up the budget but
		// 200 ms.
		start := time.Now().Add(-AuthDeadline + 200*time.Millisecond)
		ctx := WithLookupBudget(context.Background(), start)
		t0 := time.Now()
		err := h.Service().Authorize(ctx, viewer, req)
		if el := time.Since(t0); el > 5*time.Second {
			t.Fatalf("the lookup ran %v after the end of the budget", el)
		}
		ue, ok := errors.AsType[*auth.UnavailableError](err)
		if !ok || ue.RetryAfter != 60*time.Second {
			t.Fatalf("%v, want *auth.UnavailableError with Retry-After 60 s", err)
		}
		if want := start.Add(AuthDeadline); !seen.Equal(want) {
			t.Fatalf("the lookup ran with the deadline %v, want %v", seen, want)
		}
	})

	t.Run("the database calls keep the request context", func(t *testing.T) {
		s := NewHandler(testOptions(nil, testConfig("strict"))).Service()
		start := time.Now()
		ctx := WithLookupBudget(context.Background(), start)
		err := s.run(ctx, viewer, "", func(c *call) error {
			if _, ok := c.ctx().Deadline(); ok {
				t.Error("the context of the database calls has the deadline of the lookup budget")
			}
			if d, ok := c.authCtx().Deadline(); !ok || !d.Equal(start.Add(AuthDeadline)) {
				t.Errorf("lookup deadline %v %v", d, ok)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

// LookupContext and BudgetEnded (Spec 8.4 "Caches"): the earlier of the
// request budget and AuthDeadline from now; the end of the budget is not
// a client that went away.
func TestLookupContext(t *testing.T) {
	late := WithLookupBudget(context.Background(), time.Now().Add(time.Hour))
	lctx, cancel := LookupContext(late)
	defer cancel()
	if d, _ := lctx.Deadline(); d.After(time.Now().Add(AuthDeadline)) {
		t.Errorf("deadline %v after AuthDeadline from now", d)
	}
	ended := WithLookupBudget(context.Background(), time.Now().Add(-AuthDeadline))
	ectx, ecancel := LookupContext(ended)
	defer ecancel()
	<-ectx.Done()
	if !BudgetEnded(ended, ectx) {
		t.Error("BudgetEnded false at the end of the budget")
	}
	gone, stop := context.WithCancel(ended)
	stop()
	gctx, gcancel := LookupContext(gone)
	defer gcancel()
	if BudgetEnded(gone, gctx) {
		t.Error("BudgetEnded true for a request that ended")
	}
}
