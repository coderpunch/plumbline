//go:build cluster

package cluster

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestST03PublicRoute calls the machine API paths through the public host
// name (ST-03). No route of Spec 12.5.1 matches /api, /system, /plumbline,
// /metrics or /health (EE-177, Spec 11.2.3), so Plumbline must get none of
// these requests. Envoy answers 404 for a path that no route matches (the
// inference of Spec 12.5.1). The check also refuses each answer that has
// the shape of a Plumbline answer: the error body of Spec 7.2, the OpenAPI
// file or the metrics text.
func TestST03PublicRoute(t *testing.T) {
	base := strings.TrimRight(need(t, envPublicURL)[envPublicURL], "/")
	if !strings.HasPrefix(base, "https://") {
		t.Fatalf("%s must be the https origin of the public host name", envPublicURL)
	}
	cases := []struct{ method, path string }{
		{http.MethodGet, "/api"},
		{http.MethodGet, "/api/v1/repos/coderpunch/plumbline/-/jobs/latest"},
		{http.MethodPost, "/api/v1/repos/coderpunch/plumbline/-/jobs/run"},
		{http.MethodGet, "/system"},
		{http.MethodGet, "/system/v1/status"},
		{http.MethodPost, "/system/v1/jobs/add"},
		{http.MethodGet, "/plumbline"},
		{http.MethodGet, "/plumbline/v1/openapi.yaml"}, // no authentication: Plumbline answers 200
		{http.MethodGet, "/plumbline/v1/jobs/00000000-0000-4000-8000-000000000003"},
		{http.MethodGet, "/metrics"},
		{http.MethodGet, "/health"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			var body []byte
			if c.method == http.MethodPost {
				body = []byte(`{"repository":"coderpunch/plumbline"}`)
			}
			status, got, err := doHTTP(c.method, base+c.path, http.Header{"Content-Type": {"application/json"}}, body)
			if err != nil {
				t.Fatal(err)
			}
			if status != http.StatusNotFound {
				t.Errorf("status %d, want 404 of the gateway (no route)", status)
			}
			if looksLikePlumbline(got) {
				t.Errorf("the answer has the shape of a Plumbline answer: %.200s", got)
			}
		})
	}
}

// looksLikePlumbline reports whether a body is an answer of plumbline-api:
// the ErrorResponse of Spec 7.2 (reason and message), the OpenAPI file or the
// Prometheus text of /metrics.
func looksLikePlumbline(b []byte) bool {
	var e map[string]any
	if json.Unmarshal(b, &e) == nil {
		if _, ok := e["reason"]; ok {
			return true
		}
		if _, ok := e["plumblineCode"]; ok {
			return true
		}
	}
	s := string(b)
	return strings.Contains(s, "openapi:") || strings.Contains(s, "# TYPE plumbline_") || strings.Contains(s, "plumbline_build_info")
}
