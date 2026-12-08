package restapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Spec 8.3 "failed: the action started and gave an error"; Spec 8.4 and
// Spec 7.2 rbac-unavailable: an allowlist user whose identity entry is
// older than the rbac lifetime gets the System freshness re-check (GET
// /user); when GitHub does not answer it, the Authorizer gives an
// UnavailableError and the request gets rbac-unavailable (503 strict, 500
// ee). The authorization did not decide and the action did not start, so
// no audit row is written, as for the same outage at the authentication
// step (Design choice: M3 round 2 F-5). A 403 still writes one denied row.
func TestRBACUnavailableWritesNoAuditRow(t *testing.T) {
	e := newEnv(t)
	e.queue(t, "q1", "", false, false)
	e.Repo(t, "coderpunch/a")
	allowlist := ghUser()
	allowlist.System = true
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/system/v1/sync", ""},
		{"POST", "/system/v1/jobs/add", `{"repository":"coderpunch/a"}`},
		{"POST", "/system/v1/jobs/purge", ""},
		{"POST", "/system/v1/queues", `{"name":"q2"}`},
		{"PATCH", "/system/v1/queues/q1", `{"description":"x"}`},
		{"DELETE", "/system/v1/queues/q1", ""},
		{"PATCH", "/system/v1/orgs/coderpunch/queue", `{"queue":"q1"}`},
		{"DELETE", "/system/v1/orgs/coderpunch/queue", ""},
		{"PATCH", "/system/v1/repos/coderpunch/a/queue", `{"queue":"q1"}`},
		{"DELETE", "/system/v1/repos/coderpunch/a/queue", ""},
	} {
		for mode, status := range map[string]int{"strict": http.StatusServiceUnavailable, "ee": http.StatusInternalServerError} {
			w := do(e.as(mode, allowlist, rbacDown), tc.method, tc.path, tc.body, "Bearer ghp_test")
			wantError(t, w, status, "rbac-unavailable")
			if w.Header().Get("Retry-After") != "30" {
				t.Fatalf("%s %s %s: Retry-After %q", mode, tc.method, tc.path, w.Header().Get("Retry-After"))
			}
			if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log`); n != 0 {
				t.Fatalf("%s %s %s: %d audit rows for an authorization that did not decide", mode, tc.method, tc.path, n)
			}
		}
	}
	// The 403 of the same operation writes one denied row (Spec 8.3).
	notAllowlist := ghUser()
	w := do(e.as("strict", notAllowlist, rbacFake(func(auth.Requirement) bool { return false })), "POST",
		"/system/v1/queues", `{"name":"q2"}`, "Bearer ghp_test")
	if w.Code != http.StatusForbidden {
		t.Fatalf("403 case: %d %s", w.Code, w.Body.String())
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log WHERE action = 'queue.create' AND result = 'denied'`); n != 1 {
		t.Fatalf("%d denied rows, want 1", n)
	}
}

// Spec 8.3 audit catalogue rules: "A 403 writes one denied row. Plumbline
// sets the target before it checks for the error, so failed and denied
// rows have the target." queue:<name> uses the name of the request when it
// matches the queue name pattern; repo:<org>/<repo> uses the stored name,
// else the spelling of the request if a row can have it. The target of
// queue.create and job.enqueue is in the request body, so a denied row
// reads it from the body (M3 round 3 SW3-02). A body that does not give a
// name, or one above the body limit, gives target NULL; the answer stays
// 403 in each case.
func TestDeniedRowTargetFromBody(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/h3xinfra")
	key := keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any})
	big := `{"name":"large","description":"` + strings.Repeat("x", specBodyLimit) + `"}`
	for _, tc := range []struct {
		path, body, action, target string
	}{
		{"/system/v1/queues", `{"name":"large"}`, "queue.create", "queue:large"},
		{"/system/v1/queues", `{"name":"large","description":"d"}`, "queue.create", "queue:large"},
		{"/system/v1/queues", `{"name":"Not A Queue"}`, "queue.create", "NULL"},
		{"/system/v1/queues", `{"name":`, "queue.create", "NULL"},
		{"/system/v1/queues", ``, "queue.create", "NULL"},
		{"/system/v1/queues", big, "queue.create", "NULL"},
		{"/system/v1/jobs/add", `{"repository":"CoderPunch/H3xinfra"}`, "job.enqueue", "repo:coderpunch/h3xinfra"},
		{"/system/v1/jobs/add", `{"repository":"acme/unknown","checkedBranches":["main"]}`, "job.enqueue", "repo:acme/unknown"},
		{"/system/v1/jobs/add", `{"repository":"one-segment"}`, "job.enqueue", "NULL"},
		{"/system/v1/jobs/add", `{"repository":"coderpunch/a\u0000"}`, "job.enqueue", "NULL"},
		{"/system/v1/jobs/add", `[]`, "job.enqueue", "NULL"},
	} {
		for _, mode := range []string{"strict", "ee"} {
			w := do(e.as(mode, key, nil), "POST", tc.path, tc.body, authBearer)
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s %s %.40q: %d %s", mode, tc.path, tc.body, w.Code, w.Body.String())
			}
			a := e.lastAudit(t, tc.action)
			if a.Result != "denied" || a.target() != tc.target {
				t.Fatalf("%s %s %.40q: %s target %s, want denied target %s", mode, tc.path, tc.body, a.Result,
					a.target(), tc.target)
			}
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name = 'large'`); n != 0 {
		t.Fatal("a denied request created the queue")
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job`); n != 0 {
		t.Fatal("a denied request added a job")
	}
}
