package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/apierr"
)

// Spec 7.2 "Headers" (Plumbline-Request-Id: "A UUID. The log line of the
// request has the same value") and Spec 10.6 rule 3: the request line of
// the listener middleware, for example of a UI request, carries the
// request ID of the response, whether server.Headers runs inside or
// outside the middleware (M4 round 2 R2-REST-01).
func TestInstrumentRequestID(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ui/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	for _, tc := range []struct {
		name string
		h    func(log *slog.Logger) http.Handler
	}{
		{"headers outside", func(log *slog.Logger) http.Handler {
			return Headers("v1", Instrument(ListenerAPI, nil, log, true, nil, mux))
		}},
		{"headers inside", func(log *slog.Logger) http.Handler {
			return Instrument(ListenerAPI, nil, log, true, nil, Headers("v1", mux))
		}},
	} {
		var buf strings.Builder
		rec := httptest.NewRecorder()
		tc.h(newTestLogger(&buf)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/orgs", nil))
		id := rec.Header().Get(apierr.HeaderRequestID)
		var line map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(buf.String())), &line); err != nil {
			t.Fatalf("%s: %v (%s)", tc.name, err, buf.String())
		}
		if id == "" || line["msg"] != "http request" || line["request_id"] != id {
			t.Errorf("%s: request line %v, response request ID %q", tc.name, line, id)
		}
	}
}
