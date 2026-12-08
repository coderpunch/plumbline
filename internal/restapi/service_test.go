package restapi

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// TestServiceErrors: the errors of the service layer (Spec 8.1: the UI and
// the REST handlers share the answers; Spec 8.4: 403, 401 and
// rbac-unavailable with the Retry-After of the platform).
func TestServiceErrors(t *testing.T) {
	ue := &auth.UnavailableError{RetryAfter: 30 * time.Second}
	other := apierr.New(apierr.CodeJobNotFound, "x")
	for in, want := range map[error]error{
		errForbidden{}:       auth.ErrForbidden,
		errUnauthenticated{}: auth.ErrUnauthenticated,
		other:                other,
	} {
		if got := serviceError(in); !errors.Is(got, want) {
			t.Errorf("serviceError(%v) = %v, want %v", in, got, want)
		}
	}
	if got := serviceError(errUndecided{ue: ue}); got != ue {
		t.Errorf("rbac-unavailable: %v", got)
	}
	s := NewHandler(testOptions(nil, testConfig("strict"))).Service()
	ctx := context.Background()
	if err := s.Authorize(ctx, nil, auth.Requirement{System: true}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Errorf("no principal: %v", err)
	}
	// Spec 8.4: the Authorizer of the REST handlers decides (static grants).
	viewer := uiRole(auth.RoleViewer)
	if err := s.Authorize(ctx, viewer, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoRead}, Org: "a", Repo: "b"}); err != nil {
		t.Errorf("viewer repo:read: %v", err)
	}
	if err := s.Authorize(ctx, viewer, auth.Requirement{System: true}); !errors.Is(err, auth.ErrForbidden) {
		t.Errorf("viewer system: %v", err)
	}
	// Design choice (Spec 4.6, U-02): the service enqueues only with the
	// reasons of the UI and the API.
	if _, err := s.Enqueue(ctx, viewer, "a/b", nil, model.ReasonScheduleAll); err == nil {
		t.Error("reason schedule-all passed")
	}
}

// TestServiceNames: Spec 7.2 rules 4 and 5 for the decoded names of the UI
// and the page size of Spec 7.2 for ui.pageSize (Spec 8.6).
func TestServiceNames(t *testing.T) {
	for org, ok := range map[string]bool{"acme": true, "a/b": true, "": false, "a//b": false, "-": false, "a\x00": false} {
		if (checkOrgName(org) == nil) != ok {
			t.Errorf("org %q: ok %v", org, !ok)
		}
	}
	for name, ok := range map[string]bool{"a/b": true, "a/b/c": true, "a": false, "a/": false, "a/-": false, "/b": false, "a/\x00": false} {
		if (checkOrgRepoName(name) == nil) != ok {
			t.Errorf("orgRepo %q: ok %v", name, !ok)
		}
	}
	for in, want := range map[int]int{-1: DefaultLimit, 0: DefaultLimit, 1: 1, 50: 50, MaxLimit + 1: MaxLimit} {
		if got := pageLimit(in); got != want {
			t.Errorf("pageLimit(%d) = %d, want %d", in, got, want)
		}
	}
}
