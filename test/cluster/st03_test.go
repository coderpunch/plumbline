//go:build cluster

package cluster

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestST03PublicRoute calls the machine API paths through the public host
// name (ST-03; M4: again with the UI route, Spec 13.4.6). No route of Spec 12.5.1 matches /api, /system, /plumbline,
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
		// M4 (Spec 12.5.1 route plumbline-ui): only the prefixes /ui and
		// /oauth/ and the two exact paths of the OIDC filter; the webhook
		// route takes only POST; nothing else reaches Plumbline.
		{http.MethodGet, "/"},
		{http.MethodGet, "/webhook"},
		{http.MethodGet, "/uiapi"},
		{http.MethodGet, "/oauthx"},
		{http.MethodGet, "/oauth2/other"},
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

// TestST03UIRoute checks the UI route of M4 through the public host name
// (ST-03 with the UI route, Spec 13.4.6; Spec 12.5.1, 12.5.2; M4 C-4):
// without an Envoy session each path under /ui and /oauth/ gets the 302 of
// the OIDC filter to the Keycloak issuer with client_id=plumbline, also
// with a forged X-Oidc-Id-Token (the filter never trusts a header of the
// client); path tricks sent raw never reach the machine API of Plumbline.
func TestST03UIRoute(t *testing.T) {
	base := strings.TrimRight(need(t, envPublicURL)[envPublicURL], "/")
	issuer := strings.TrimRight(getenvDefault(envOIDCIssuer, defaultIssuer), "/")
	toIssuer := func(status int, h http.Header) bool {
		loc, err := url.Parse(h.Get("Location"))
		return status == http.StatusFound && err == nil &&
			strings.HasPrefix(loc.String(), issuer+"/protocol/openid-connect/auth") && loc.Query().Get("client_id") == "plumbline"
	}
	forged := "eyJhbGciOiJSUzI1NiIsImtpZCI6Imt0In0.eyJpc3MiOiJodHRwczovL2V4YW1wbGUiLCJzdWIiOiJ4In0.c2ln"
	for _, c := range []struct {
		name, path string
		hdr        http.Header
	}{
		{"ui", "/ui/", nil},
		{"ui page", "/ui/orgs/coderpunch", nil},
		{"ui static", "/ui/static/app.css", nil},
		{"oauth start", "/oauth/oidc/start", nil},
		{"oauth link", "/oauth/github/link", nil},
		{"forged token", "/ui/", http.Header{gatewayIDHeader: {forged}}},
		{"forged token on oauth", "/oauth/github/link", http.Header{gatewayIDHeader: {forged}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			status, h, body, err := doHTTPHeader(http.MethodGet, base+c.path, c.hdr, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !toIssuer(status, h) {
				t.Errorf("GET %s: %d to %s; want 302 to %s with client_id=plumbline", c.path, status, redact(h.Get("Location")), issuer)
			}
			if looksLikePlumbline(body) {
				t.Errorf("the answer has the shape of a Plumbline answer: %.200s", body)
			}
		})
	}

	// Path tricks, sent byte for byte: Envoy answers 400 or 404, or the
	// OIDC redirect when the path stays under /ui or /oauth/; never 200 and
	// never an answer of the machine API.
	for _, p := range []string{
		"/ui/../api/v1/repos/coderpunch/plumbline/-/jobs/latest",
		"/ui/%2e%2e/api/v1/repos/coderpunch/plumbline/-/jobs/latest",
		"/ui/%2E%2E/system/v1/status",
		"/ui/..%2fapi/v1/repos/coderpunch/plumbline/-/jobs/latest",
		"/ui/..%2Fplumbline/v1/openapi.yaml",
		"//api/v1/repos/coderpunch/plumbline/-/jobs/latest",
		"//plumbline/v1/openapi.yaml",
		"/ui/..;/api/v1/repos/coderpunch/plumbline/-/jobs/latest",
		"/oauth/../plumbline/v1/openapi.yaml",
		"/oauth/..%2f..%2fmetrics",
		"/ui/%2e%2e%2f%2e%2e%2fhealth",
	} {
		t.Run("raw "+p, func(t *testing.T) {
			status, h, body, err := rawRequest(base, http.MethodGet, p)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case status == http.StatusBadRequest || status == http.StatusNotFound:
			case toIssuer(status, h):
			default:
				t.Errorf("status %d (Location %s); want 400, 404 or 302 to the issuer", status, redact(h.Get("Location")))
			}
			if looksLikePlumbline(body) {
				t.Errorf("the answer has the shape of a Plumbline answer: %.200s", body)
			}
		})
	}
}
