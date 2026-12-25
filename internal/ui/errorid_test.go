package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// pageErrorID is the error ID that an error page shows (Spec 8.7).
var pageErrorID = regexp.MustCompile(`data-testid="error-id">([^<]+)<`)

// ctxServices records the request ID that the context of a service call
// carries, and answers the log download with a body that fails after the
// first byte.
type ctxServices struct {
	*screenServices
	gotID string
}

func (c *ctxServices) RepoJobs(ctx context.Context, p *auth.Principal, orgRepo, cursor string, limit int) (restapi.Page[restapi.JobReport], error) {
	c.gotID = restapi.RequestIDFrom(ctx)
	return c.screenServices.RepoJobs(ctx, p, orgRepo, cursor, limit)
}

// brokenBody returns one byte, then a fault of the log store.
type brokenBody struct{ n int }

func (b *brokenBody) Read(p []byte) (int, error) {
	if b.n == 0 {
		b.n++
		p[0] = 'x'
		return 1, nil
	}
	return 0, errors.New(secretText)
}
func (*brokenBody) Close() error { return nil }

func (c *ctxServices) OpenJobLog(_ context.Context, _ *auth.Principal, _ string, id uuid.UUID) (*logstore.JobLog, error) {
	return &logstore.JobLog{JobID: id, Body: &brokenBody{}}, nil
}

// logLines parses the JSON log lines of buf.
func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if l == "" {
			continue
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("log line %q: %v", l, err)
		}
		out = append(out, m)
	}
	return out
}

// Spec 7.2 "Errors" ("plumbline-api writes the full internal error and the
// request ID to its log"), Spec 7.2 "Headers" (Plumbline-Request-Id: "The
// log line of the request has the same value") and Spec 8.7 "Errors" ("The
// UI shows an error ID"): the error line of a failed UI request carries the
// request ID that the error page shows, so an operator finds the cause of
// a reported error ID in the log (M4 round 2 M4R2-E2E-1, M4R2-FP-02,
// R2-REST-01). The context of each service call carries the ID too, so the
// log lines of the shared REST cores have it (restapi call.requestID).
func TestErrorIDInLog(t *testing.T) {
	const id = "0193c5a4-7b6e-7c3d-9a0f-00000000e1d0"
	base := "/ui/repos/acme/web/-/jobs"
	for _, tc := range []struct {
		name   string
		path   string
		err    error
		code   int
		msg    string // the logged message
		page   bool   // the response is an error page with the error ID
		svcCtx bool   // the service call RepoJobs ran
	}{
		{"service fault", base, errors.New(secretText), http.StatusInternalServerError, "ui request failed", true, true},
		{"apierr internal", base, &apierr.Error{Code: apierr.CodeInternal, Message: "internal error", Err: errors.New(secretText)},
			http.StatusInternalServerError, "ui request failed", true, true},
		{"download after the first byte", base + "/" + testJobID + "/log", nil, http.StatusOK,
			"ui log download failed after the first byte", false, false},
	} {
		var logs bytes.Buffer
		cfg := config.Defaults()
		cfg.UI.SignInModes = []string{"oidc"}
		p := uiPrincipal(auth.RoleViewer)
		svc := &ctxServices{screenServices: &screenServices{err: tc.err}}
		h, err := New(Options{Config: cfg, Version: "v-test", Services: svc,
			Auth: &fakeAuth{p: p, s: &auth.Session{Mode: "oidc", Subject: p.Subject}, csrf: "tok-1"},
			Log:  slog.New(slog.NewJSONHandler(&logs, nil))})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		// server.Headers sets the ID before the UI handler runs.
		w.Header().Set(apierr.HeaderRequestID, id)
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.code {
			t.Fatalf("%s: %d, want %d", tc.name, w.Code, tc.code)
		}
		if tc.page {
			m := pageErrorID.FindStringSubmatch(w.Body.String())
			if m == nil || m[1] != id {
				t.Fatalf("%s: the page shows the error ID %v, want %s", tc.name, m, id)
			}
		}
		if tc.svcCtx && svc.gotID != id {
			t.Errorf("%s: the service call has the request ID %q, want %q", tc.name, svc.gotID, id)
		}
		found := false
		for _, l := range logLines(t, &logs) {
			if l["msg"] != tc.msg {
				continue
			}
			found = true
			if l["requestId"] != id || l["method"] != http.MethodGet || l["path"] != tc.path {
				t.Errorf("%s: the log line %v has not requestId %s, method and path", tc.name, l, id)
			}
		}
		if !found {
			t.Errorf("%s: no log line %q in %s", tc.name, tc.msg, logs.String())
		}
	}
}

// Spec 7.2 "Errors" and Spec 10.6 rule 6: a template failure answers a
// plain 500; its log line carries the request ID of the response.
func TestTemplateFailureLogsRequestID(t *testing.T) {
	const id = "0193c5a4-7b6e-7c3d-9a0f-00000000e1d1"
	var logs bytes.Buffer
	rd, err := newRenderer(config.Defaults(), "v-test", slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	w.Header().Set(apierr.HeaderRequestID, id)
	rd.execute(w, httptest.NewRequest(http.MethodGet, "/ui/about", nil), http.StatusOK, "no-such-page", Page{})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", w.Code)
	}
	lines := logLines(t, &logs)
	if len(lines) != 1 || lines[0]["msg"] != "ui template failed" || lines[0]["requestId"] != id {
		t.Fatalf("log %v", lines)
	}
}
