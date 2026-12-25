package ui

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// sample fills the parameters of a route template.
func sample(t string) string {
	r := strings.NewReplacer("{orgRepo}", "acme/infra/web", "{jobId}", "0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b",
		"{org}", "acme", "{repo}", "web", "{name}", "q1", "{id}", "k1", "{handle}", "h1")
	return r.Replace(t)
}

func newTestUI(t *testing.T, a Auth) (http.Handler, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	h, err := New(Options{Config: config.Defaults(), Auth: a, Version: "v-test", Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return h, &logs
}

// M4 plan Section 2.6: New refuses a nil Config, and every template parses
// over the layout.
func TestNew(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New without Config: no error")
	}
	p, err := parsePages()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.byName[layoutName]; !ok {
		t.Fatal("no layout")
	}
}

// Spec 8.7 and M4 plan Section 2.6: every POST route takes the CSRF token,
// no GET route does.
func TestRouteCSRF(t *testing.T) {
	for _, rt := range Routes() {
		if rt.CSRF != (rt.Method == http.MethodPost) {
			t.Errorf("%s %s: csrf %v", rt.Method, rt.Template, rt.CSRF)
		}
		if rt.Grant == GrantPublic && rt.Method != http.MethodGet {
			t.Errorf("%s %s: a public POST", rt.Method, rt.Template)
		}
	}
}

// Spec 7.2 rule 3 (the repository name can contain /) and Spec 10.4.2 (the
// route label is the template).
func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		path, route string
		ps          Params
	}{
		{"/ui/repos/acme/web/-/jobs", "/ui/repos/{orgRepo}/-/jobs", Params{"orgRepo": "acme/web"}},
		{"/ui/repos/acme/infra/web/-/jobs/j1/log", "/ui/repos/{orgRepo}/-/jobs/{jobId}/log", Params{"orgRepo": "acme/infra/web", "jobId": "j1"}},
		{"/ui/orgs/acme", "/ui/orgs/{org}", Params{"org": "acme"}},
		{"/ui/admin/assignments/repo/acme/web", "/ui/admin/assignments/repo/{org}/{repo}", Params{"org": "acme", "repo": "web"}},
		{"/ui/", "/ui/", nil},
		{"/ui/repos/acme/-/jobs", "", nil},      // no repository part
		{"/ui/repos/acme//web/-/jobs", "", nil}, // empty segment
		{"/ui/orgs/", "", nil},
		{"/ui/orgs/acme/extra", "", nil},
		{"/ui/repos/acme/web/-/jobs/j1/log/x", "", nil},
	} {
		method := http.MethodGet
		if strings.HasPrefix(tc.path, "/ui/admin/assignments/") {
			method = http.MethodPost
		}
		rt, ps, _ := find(tc.path, method)
		got := ""
		if rt != nil {
			got = rt.template
		}
		if got != tc.route || (rt != nil && !equalParams(ps, tc.ps)) {
			t.Errorf("%s: route %q %v, want %q %v", tc.path, got, ps, tc.route, tc.ps)
		}
	}
}

func equalParams(a, b Params) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// Spec 10.4.2: the label route of plumbline_http_requests_total is the
// template of the route, the path of an /oauth path, else "other".
func TestRouteOf(t *testing.T) {
	if len(Routes()) != 37 {
		t.Fatalf("%d routes, want 37 (M5: the 4 Packages routes)", len(Routes()))
	}
	for _, rt := range Routes() {
		r := httptest.NewRequest(rt.Method, sample(rt.Template), nil)
		if got := RouteOf(r); got != rt.Template {
			t.Errorf("RouteOf(%s) = %q", sample(rt.Template), got)
		}
	}
	for path, want := range map[string]string{
		"/ui/nope":              "other",
		"/oauth/github/link":    "/oauth/github/link",
		"/oauth/github/unknown": "other",
		"/ui/static/app.css":    "/ui/static/{name}",
	} {
		if got := RouteOf(httptest.NewRequest(http.MethodGet, path, nil)); got != want {
			t.Errorf("RouteOf(%s) = %q, want %q", path, got, want)
		}
	}
}
