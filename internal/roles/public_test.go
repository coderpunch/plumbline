package roles_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/roles"
)

// TestAPIPublicListener covers port 8080 of plumbline-api as a client sees
// it through the listener, not the bare restapi handler:
//
//   - Spec 7.2 "Paths and the orgRepo parameter" rules 1 and 5: a path with
//     an empty segment reaches the router unchanged and gets 400
//     invalid-org-repo, not a redirect to a cleaned path; a "." segment
//     reaches the router too.
//   - Spec 7.2 "Headers": Plumbline-Version and Plumbline-Request-Id are on
//     every response of every listener, the probes and /metrics too.
func TestAPIPublicListener(t *testing.T) {
	u := dbtest.New(t)
	f := newFixture(t, "api:\n  enabled: true\n  enableJobs: true\n")
	r := start(t, config.RoleAPI, roles.Deps{Config: f.load(t, config.RoleAPI), OpenPool: openAs(u, dbtest.RoleAPI, t)},
		"api", "metrics", "job-api")
	waitBody(t, r.url("api", "/readyz"), 200, "ready")
	noRedirect := &http.Client{Transport: insecure.Transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	for _, c := range []struct{ path, code string }{
		{"/api/v1/repos/org//repo/-/jobs/run", "invalid-org-repo"},
		// "." is a segment that rule 5 allows: the router sees it, no redirect.
		{"/api/v1/repos/org/./x/-/jobs/run", "repo-not-installed"},
	} {
		path := c.path
		req, err := http.NewRequest(http.MethodPost, r.url("api", path), bytes.NewReader([]byte(`{}`)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 40)) // the server secret of the fixture
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			PlumblineCode string `json:"plumblineCode"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if resp.StatusCode/100 == 3 || body.PlumblineCode != c.code {
			t.Errorf("POST %s: %d %q (Location %q), want %s from the router (Spec 7.2 rules 1 and 5)",
				path, resp.StatusCode, body.PlumblineCode, resp.Header.Get("Location"), c.code)
		}
	}

	for _, c := range []struct{ listener, path string }{
		{"api", "/health"}, {"api", "/livez"}, {"api", "/readyz"}, {"metrics", "/metrics"},
		{"api", "/api/v1/repos/org//repo/-/jobs"}, {"job-api", "/job/v1/repo-cache"},
	} {
		resp, err := insecure.Get(r.url(c.listener, c.path))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if v := resp.Header.Get("Plumbline-Version"); v != "1.0.0-test" {
			t.Errorf("%s %s: Plumbline-Version %q", c.listener, c.path, v)
		}
		if id := resp.Header.Get("Plumbline-Request-Id"); len(id) != 36 {
			t.Errorf("%s %s: Plumbline-Request-Id %q, want a UUID", c.listener, c.path, id)
		}
	}
}
