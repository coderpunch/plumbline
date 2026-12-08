package uiauth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/uiauth"
	"github.com/coderpunch/plumbline/internal/uiauth/uiauthtest"
)

// brokenLookup is a Store whose session lookup fails (a database fault).
type brokenLookup struct{ *uiauthtest.Store }

func (brokenLookup) Lookup(context.Context, string) (*auth.Session, *uiauth.PlatformTokenData, []byte, error) {
	return nil, nil, nil, errors.New("connection refused")
}

// Spec 7.2 "Errors" ("plumbline-api writes the full internal error and the
// request ID to its log") and Spec 8.7 "Errors" ("The UI shows an error
// ID"): the log line of a fault of the UI authentication (the 503 page of
// an issuer fault, the 500 page of a session store fault) carries the
// Plumbline-Request-Id that the error page shows (M4 round 2 M4R2-E2E-1,
// M4R2-FP-02, R2-REST-01).
func TestFaultLogsRequestID(t *testing.T) {
	const id = "0193c5a4-7b6e-7c3d-9a0f-00000000e1d3"
	for _, tc := range []struct {
		name   string
		modes  []string
		opts   []envOpt
		cookie bool
		hdr    map[string]string
		code   int
		msg    string
	}{
		{"issuer fault", []string{"gateway"}, nil, false, map[string]string{"X-Oidc-Id-Token": "down", "Accept": "text/html"},
			http.StatusServiceUnavailable, "the UI authentication is not available"},
		{"session store fault", []string{"oidc"}, []envOpt{func(e *env, o *uiauth.Options) { o.Store = brokenLookup{e.store} }}, true,
			map[string]string{"Accept": "text/html"}, http.StatusInternalServerError, "the UI authentication failed"},
	} {
		e := newEnv(t, tc.modes, tc.opts...)
		cookie := ""
		if tc.cookie {
			cookie = e.session("oidc", "oidc:https://idp#a", []string{"view"}, nil)
		}
		h := e.svc.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		rec := httptest.NewRecorder()
		// server.Headers sets the ID before the UI handler runs.
		rec.Header().Set(apierr.HeaderRequestID, id)
		h.ServeHTTP(rec, req(http.MethodGet, "/ui/", cookie, tc.hdr, ""))
		if rec.Code != tc.code {
			t.Fatalf("%s: %d, want %d", tc.name, rec.Code, tc.code)
		}
		line := ""
		for _, l := range strings.Split(e.logs.String(), "\n") {
			if strings.Contains(l, `msg="`+tc.msg+`"`) {
				line = l
			}
		}
		if line == "" || !strings.Contains(line, "requestId="+id) || !strings.Contains(line, "path=/ui/") {
			t.Errorf("%s: the log line %q has no requestId %s and path (log %s)", tc.name, line, id, e.logs.String())
		}
	}
}
