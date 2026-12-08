package restapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coderpunch/plumbline/internal/apierr"
)

// Spec 7.2 "Errors" ("plumbline-api writes the full internal error and the
// request ID to its log") and Spec 8.7 "Errors" (the UI shows an error
// ID): the log lines of a service call carry the request ID of the UI
// request that the context holds (WithRequestID); a REST call carries the
// header of its answer (M4 round 2 R2-REST-01).
func TestCallRequestID(t *testing.T) {
	const id = "0193c5a4-7b6e-7c3d-9a0f-00000000e1d2"
	rec := httptest.NewRecorder()
	rec.Header().Set(apierr.HeaderRequestID, id)
	for _, tc := range []struct {
		name string
		c    *call
		want string
	}{
		{"service call with the UI request ID", &call{svc: true, sctx: WithRequestID(context.Background(), id)}, id},
		{"service call without one", &call{svc: true, sctx: context.Background()}, ""},
		{"REST call", &call{w: rec, r: httptest.NewRequest(http.MethodGet, "/api/v1/orgs", nil)}, id},
	} {
		if got := tc.c.requestID(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := RequestIDFrom(WithRequestID(context.Background(), id)); got != id {
		t.Errorf("RequestIDFrom: %q", got)
	}
	if got := RequestIDFrom(context.Background()); got != "" {
		t.Errorf("RequestIDFrom without an ID: %q", got)
	}
}
