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
