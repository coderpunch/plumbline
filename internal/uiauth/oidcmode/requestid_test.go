package oidcmode

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	fakeoidc "github.com/coderpunch/plumbline/internal/testfake/oidc"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

// faultyStore is a Store whose session insert and denied audit row fail
// (a database fault).
type faultyStore struct{ uiauth.Store }

func (faultyStore) Create(context.Context, uiauth.NewSession) (string, *auth.Session, error) {
	return "", nil, errors.New("connection refused")
}

func (faultyStore) AuditDenied(context.Context, string, string, string) error {
	return errors.New("connection refused")
}

// Spec 7.2 "Errors" ("plumbline-api writes the full internal error and the
// request ID to its log") and Spec 8.7 "Errors" ("The UI shows an error
// ID"): the log lines of a failed OIDC sign-in carry the Plumbline-Request-Id
// that the error page shows (M4 round 2 M4R2-FP-02, R2-REST-01).
func TestFailureLogsRequestID(t *testing.T) {
	const id = "0193c5a4-7b6e-7c3d-9a0f-00000000e1d4"
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, e *env, rec *httptest.ResponseRecorder)
		code int
		msg  string
	}{
		{"issuer fault", func(t *testing.T, e *env, rec *httptest.ResponseRecorder) {
			e.p.FailNext(fakeoidc.EndpointDiscovery, 503)
			e.m.Start(rec, httptest.NewRequest(http.MethodGet, StartPath, nil))
		}, http.StatusServiceUnavailable, "the OIDC issuer is not available for a UI sign-in"},
		{"session insert fault", func(t *testing.T, e *env, rec *httptest.ResponseRecorder) {
			u, ac := e.start(t, "/ui/")
			r := httptest.NewRequest(http.MethodGet, CallbackPath+"?"+e.authorize(t, u).Encode(), nil)
			r.AddCookie(&http.Cookie{Name: ac.Name, Value: ac.Value})
			e.m.Callback(rec, r)
		}, http.StatusInternalServerError, "a UI sign-in failed"},
		{"denied audit row fault", func(t *testing.T, e *env, rec *httptest.ResponseRecorder) {
			u, _ := e.start(t, "/ui/")
			q := e.authorize(t, u)
			e.m.Callback(rec, httptest.NewRequest(http.MethodGet, CallbackPath+"?"+q.Encode(), nil))
		}, http.StatusForbidden, "the audit row of a refused UI sign-in failed"},
	} {
		e := newEnv(t, fakeoidc.Config{})
		var logs bytes.Buffer
		e.m.o.Log = slog.New(slog.NewTextHandler(&logs, nil))
		e.m.o.Store = faultyStore{e.store}
		rec := httptest.NewRecorder()
		// server.Headers sets the ID before the UI handler runs.
		rec.Header().Set(apierr.HeaderRequestID, id)
		tc.run(t, e, rec)
		if rec.Code != tc.code {
			t.Fatalf("%s: %d, want %d", tc.name, rec.Code, tc.code)
		}
		line := ""
		for _, l := range strings.Split(logs.String(), "\n") {
			if strings.Contains(l, `msg="`+tc.msg+`"`) {
				line = l
			}
		}
		if line == "" || !strings.Contains(line, "requestId="+id) {
			t.Errorf("%s: the log line %q has no requestId %s (log %s)", tc.name, line, id, logs.String())
		}
	}
}
