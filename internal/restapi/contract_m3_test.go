package restapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// testRequest is the request of a call that a test builds by hand.
func testRequest() *http.Request { return httptest.NewRequest("GET", "/", nil) }

// counterOf reads the value of one counter.
func counterOf(t *testing.T, c prometheus.Counter) float64 {
	t.Helper()
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

// wantAPIError checks that err is an *apierr.Error with code.
func wantAPIError(t *testing.T, err error, code apierr.Code) *apierr.Error {
	t.Helper()
	e, ok := asAPIError(err)
	if !ok || e.Code != code {
		t.Fatalf("error %v, want code %s", err, code)
	}
	return e
}

// UT-10, Spec 7.2 "Pagination": limit from 1 to 10000, above 10000 becomes
// 10000, default 100 (getRepoJobs 20), else 400 invalid-limit with the
// message "Invalid limit".
func TestParseLimit(t *testing.T) {
	for _, tc := range []struct {
		q    string
		def  int
		want int
	}{
		{"", DefaultLimit, 100}, {"", DefaultLimitRepoJobs, 20}, {"limit=1", 100, 1}, {"limit=10000", 100, 10000},
		{"limit=10001", 100, 10000}, {"limit=99999999999999999999999", 20, 10000}, {"limit=42&limit=7", 100, 42},
	} {
		q, _ := url.ParseQuery(tc.q)
		got, err := parseLimit(q, tc.def)
		if err != nil || got != tc.want {
			t.Fatalf("%q: %d %v, want %d", tc.q, got, err, tc.want)
		}
	}
	for _, v := range []string{"limit=0", "limit=-1", "limit=abc", "limit=", "limit=1.5", "limit=-99999999999999999999999", "limit=1e3"} {
		q, _ := url.ParseQuery(v)
		_, err := parseLimit(q, DefaultLimit)
		if e := wantAPIError(t, err, apierr.CodeInvalidLimit); e.Message != "Invalid limit" {
			t.Fatalf("%q: message %q", v, e.Message)
		}
	}
}

// UT-10, Spec 7.2 invalid-parameter: the enum, boolean and number query
// parameters of Spec 7.3.5 and Spec 7.4.
func TestParseQueryParameters(t *testing.T) {
	q, _ := url.ParseQuery("state=active&details=true&stale=false&usagePercentage=12.5&bad=yes&state2=")
	if v, err := parseEnum(q, "state", orgStates, "installed"); err != nil || v != "active" {
		t.Fatalf("enum %q %v", v, err)
	}
	if v, err := parseEnum(q, "sort", []string{"name", "usage"}, "name"); err != nil || v != "name" {
		t.Fatalf("enum default %q %v", v, err)
	}
	for _, key := range []string{"bad", "state2"} {
		_, err := parseEnum(q, key, orgStates, "installed")
		wantAPIError(t, err, apierr.CodeInvalidParameter)
	}
	if _, err := parseEnum(q, "state", repoStates, "installed"); err == nil {
		t.Fatal("active is not a repository state")
	}
	if b, err := parseBool(q, "details"); err != nil || b == nil || !*b {
		t.Fatalf("bool true %v %v", b, err)
	}
	if b, err := parseBool(q, "stale"); err != nil || b == nil || *b {
		t.Fatalf("bool false %v %v", b, err)
	}
	if b, err := parseBool(q, "absent"); err != nil || b != nil {
		t.Fatalf("bool absent %v %v", b, err)
	}
	for _, v := range []string{"bad=yes", "bad=1", "bad=TRUE", "bad="} {
		q, _ := url.ParseQuery(v)
		_, err := parseBool(q, "bad")
		wantAPIError(t, err, apierr.CodeInvalidParameter)
	}
	if f, err := parseNumber(q, "usagePercentage", 0, 100); err != nil || f == nil || *f != 12.5 {
		t.Fatalf("number %v %v", f, err)
	}
	if f, err := parseNumber(q, "absent", 0, 100); err != nil || f != nil {
		t.Fatalf("number absent %v %v", f, err)
	}
	for _, v := range []string{"n=-1", "n=100.01", "n=NaN", "n=Inf", "n=abc", "n="} {
		q, _ := url.ParseQuery(v)
		_, err := parseNumber(q, "n", 0, 100)
		wantAPIError(t, err, apierr.CodeInvalidParameter)
	}
}

// UT-10, Spec 7.2 org rules 1 to 4 and the org table: the literal form,
// the %2F form, the rest of the path for getOrgStats, and 400
// invalid-org-repo for an empty segment or the segment -.
func TestSplitOrg(t *testing.T) {
	for _, tc := range []struct {
		path, prefix string
		rest         bool
		want         string
	}{
		{"/api/v1/orgs/coderpunch/-/repos", orgsPrefix, false, "coderpunch"},
		{"/api/v1/orgs/infrastructure/renovate/-/repos", orgsPrefix, false, "infrastructure/renovate"},
		{"/api/v1/orgs/infrastructure%2Frenovate/-/libyears", orgsPrefix, false, "infrastructure/renovate"},
		{"/api/v1/orgs/a/-/b/-/repos", orgsPrefix, false, "a"},
		{"/api/v1/orgs/Coder%20Punch/-/repos", orgsPrefix, false, "Coder Punch"},
		{"/api/v1/orgs/coderpunch", orgsPrefix, true, "coderpunch"},
		{"/api/v1/orgs/infrastructure/renovate", orgsPrefix, true, "infrastructure/renovate"},
		{"/api/v1/orgs/infrastructure%2Frenovate", orgsPrefix, true, "infrastructure/renovate"},
		{"/api/v1beta1/orgs/g%2Fsub/-/packages/graphql", "/api/v1beta1/orgs/", false, "g/sub"},
	} {
		got, err := SplitOrg(tc.path, tc.prefix, tc.rest)
		if err != nil || got != tc.want {
			t.Fatalf("%s: %q %v, want %q", tc.path, got, err, tc.want)
		}
	}
	for _, tc := range []struct {
		path string
		rest bool
	}{
		{"/api/v1/orgs//-/repos", false}, {"/api/v1/orgs/-/-/repos", false}, {"/api/v1/orgs/a//b/-/repos", false},
		{"/api/v1/orgs/a%2F%2Fb/-/repos", false}, {"/api/v1/orgs/a%2F-/-/repos", false}, {"/api/v1/orgs/a/repos", false},
		{"/api/v1/orgs/%zz/-/repos", false}, {"/api/v1/orgs/", true}, {"/api/v1/orgs/-", true}, {"/api/v1/orgs/a/", true},
		{"/system/v1/orgs/a/queue", false},
		// M3 round 3 RPT-02, SEC-02: U+0000 or a byte that is not UTF-8.
		{"/api/v1/orgs/a%00b/-/repos", false}, {"/api/v1/orgs/a%FF/-/libyears", false}, {"/api/v1/orgs/a%00", true},
		{"/api/v1/orgs/ok%2Fa%00/-/repos", false},
	} {
		_, err := SplitOrg(tc.path, orgsPrefix, tc.rest)
		wantAPIError(t, err, apierr.CodeInvalidOrgRepo)
	}
}

// UT-10, Spec 7.2 org table and rule 4: the org or orgRepo of the queue
// assignment paths is the text before the last segment queue; a group
// path whose last segment is queue ends with /queue/queue.
func TestSplitQueuePaths(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/system/v1/orgs/coderpunch/queue", "coderpunch"},
		{"/system/v1/orgs/group/queue/queue", "group/queue"},
		{"/system/v1/orgs/group%2Fsub/queue", "group/sub"},
		{"/system/v1/orgs/queue/queue", "queue"},
	} {
		got, err := SplitOrgQueue(tc.path)
		if err != nil || got != tc.want {
			t.Fatalf("%s: %q %v", tc.path, got, err)
		}
	}
	for _, p := range []string{"/system/v1/orgs//queue", "/system/v1/orgs/-/queue", "/system/v1/orgs/a//b/queue", "/system/v1/orgs/a",
		"/system/v1/orgs/a%00/queue", "/system/v1/orgs/a%FF/queue"} {
		_, err := SplitOrgQueue(p)
		wantAPIError(t, err, apierr.CodeInvalidOrgRepo)
	}
	for _, tc := range []struct{ path, org, repo string }{
		{"/system/v1/repos/coderpunch/h3xinfra/queue", "coderpunch", "h3xinfra"},
		{"/system/v1/repos/group/sub/project/queue", "group/sub", "project"},
		{"/system/v1/repos/group%2Fsub/project/queue", "group/sub", "project"},
		{"/system/v1/repos/coderpunch/queue/queue", "coderpunch", "queue"},
	} {
		org, repo, err := SplitOrgRepoQueue(tc.path)
		if err != nil || org != tc.org || repo != tc.repo {
			t.Fatalf("%s: %q %q %v", tc.path, org, repo, err)
		}
	}
	for _, p := range []string{
		"/system/v1/repos/coderpunch/queue", "/system/v1/repos/a/-/queue", "/system/v1/repos/-/b/queue",
		"/system/v1/repos/a//b/queue", "/system/v1/repos/a%2F/b/queue", "/system/v1/repos/a%2Fb/queue", "/system/v1/repos/a/b",
		"/system/v1/repos/a/b%00/queue", "/system/v1/repos/a%FF/b/queue",
	} {
		_, _, err := SplitOrgRepoQueue(p)
		wantAPIError(t, err, apierr.CodeInvalidOrgRepo)
	}
}

// UT-10, Spec 7.3.5 "State filters" (EE-082): the SQL condition of each
// state value; the organization filter uses removed_at, not enabled.
func TestStateWhere(t *testing.T) {
	for state, want := range map[string]string{
		"installed": "o.removed_at IS NULL", "active": "o.removed_at IS NULL AND NOT o.suspended",
		"suspended": "o.removed_at IS NULL AND o.suspended", "uninstalled": "o.removed_at IS NOT NULL", "all": "true",
		"enabled": "false",
	} {
		if got := orgStateWhere(state); got != want {
			t.Fatalf("org %s: %q", state, got)
		}
	}
	for state, want := range map[string]string{
		"installed": "r.removed_at IS NULL", "uninstalled": "r.removed_at IS NOT NULL", "all": "true", "active": "false",
	} {
		if got := repoStateWhere(state); got != want {
			t.Fatalf("repo %s: %q", state, got)
		}
	}
	for _, s := range slices.Concat(orgStates, installedOrgStates) {
		if orgStateWhere(s) == "false" {
			t.Fatalf("org state %s has no condition", s)
		}
	}
}

// UT-10, Spec 7.2 "Pagination": the API escapes %, _ and \ in q before it
// builds the LIKE pattern.
func TestEscapeLike(t *testing.T) {
	for in, want := range map[string]string{"plain": "plain", `50%_a\b`: `50\%\_a\\b`, "": ""} {
		if got := escapeLike(in); got != want {
			t.Fatalf("%q: %q, want %q", in, got, want)
		}
	}
}

// Spec 8.3 "Audit catalogue": the targets queue:<name>, org:<org> and
// repo:<org>/<repo>, with the stored name first, then the spelling of the
// request if a row can have it, else NULL.
func TestAuditTargets(t *testing.T) {
	for in, want := range map[string]string{
		"default": "queue:default", "all": "queue:all", "a_b-1": "queue:a_b-1", "Bad": "", "": "",
		strings.Repeat("q", 64): "queue:" + strings.Repeat("q", 64), strings.Repeat("q", 65): "", "a/b": "",
	} {
		if got := queueTarget(in); got != want {
			t.Fatalf("queue %q: %q", in, got)
		}
	}
	for _, tc := range []struct{ stored, requested, want string }{
		{"CoderPunch", "coderpunch", "org:CoderPunch"}, {"", "new-org", "org:new-org"}, {"", "group/sub", "org:group/sub"},
		{"", "a b", ""}, {"", "", ""}, {"", "a//b", ""},
	} {
		if got := orgTarget(tc.stored, tc.requested); got != tc.want {
			t.Fatalf("org %+v: %q", tc, got)
		}
	}
	for _, tc := range []struct{ stored, requested, want string }{
		{"CoderPunch/H3xinfra", "coderpunch/h3xinfra", "repo:CoderPunch/H3xinfra"},
		{"", "coderpunch/new", "repo:coderpunch/new"}, {"", "a/../b", ""}, {"", "single", ""}, {"", "a/b c", ""},
	} {
		if got := repoTarget(tc.stored, tc.requested); got != tc.want {
			t.Fatalf("repo %+v: %q", tc, got)
		}
	}
}

// UT-10, Spec 7.2 org rule 3 and rules 2 to 4: the route of each M3 path,
// with the fixed org paths before {org}, getRepositoryStats as the last
// route of /api/v1/repos, and the queue paths by suffix.
func TestRouteMatchM3(t *testing.T) {
	for _, tc := range []struct{ method, path, op string }{
		{"GET", "/api/v1/orgs", "getOrgs"},
		{"GET", "/api/v1/orgs/-/libyears", "systemLibYears"},
		{"GET", "/api/v1/orgs/-/rate-limit", "getOrgRateLimitSnapshots"},
		{"GET", "/api/v1/orgs/coderpunch/-/libyears", "orgLibYears"},
		{"GET", "/api/v1/orgs/group/sub/-/rate-limit", "getOrgRateLimitSnapshot"},
		{"GET", "/api/v1/orgs/group%2Fsub/-/repos", "getOrgRepos"},
		{"GET", "/api/v1/orgs/coderpunch", "getOrgStats"},
		{"GET", "/api/v1/orgs/group/sub", "getOrgStats"},
		{"GET", "/api/v1/orgs/-", "getOrgStats"},
		{"GET", "/api/v1/repos/coderpunch/h3xinfra", "getRepositoryStats"},
		{"GET", "/api/v1/repos/group/sub/project", "getRepositoryStats"},
		{"GET", "/api/v1/repos/coderpunch/h3xinfra/-/jobs", "getRepoJobs"},
		{"GET", "/api/v1/repos/coderpunch/h3xinfra/-/jobs/latest", "downloadJobLogsPublic"},
		{"POST", "/api/v1/repos/coderpunch/h3xinfra/-/jobs/run", "enqueueRepoJobPublic"},
		{"GET", "/api/v1/repos/coderpunch/h3xinfra/-/libyears", "repoLibYears"},
		{"GET", "/api/v1/repos/coderpunch/h3xinfra/-/pulls", "getPullRequests"},
		{"GET", "/api/v1/repos/coderpunch/h3xinfra/-/dashboard", "getRepositoryDashboard"},
		{"POST", "/system/v1/jobs/purge", "purgeFailedJobs"},
		{"GET", "/system/v1/queues", "listWorkerQueues"},
		{"POST", "/system/v1/queues", "createWorkerQueue"},
		{"PATCH", "/system/v1/queues/batch", "updateWorkerQueue"},
		{"DELETE", "/system/v1/queues/batch", "deleteWorkerQueue"},
		{"PATCH", "/system/v1/orgs/coderpunch/queue", "assignOrgQueue"},
		{"DELETE", "/system/v1/orgs/group/queue/queue", "clearOrgQueue"},
		{"PATCH", "/system/v1/repos/coderpunch/h3xinfra/queue", "assignRepoQueue"},
		{"DELETE", "/system/v1/repos/group/sub/project/queue", "clearRepoQueue"},
		{"GET", "/plumbline/v1/repos/coderpunch/h3xinfra/-/post-run", "getPostRunRepositoryInfo"},
		{"GET", "/plumbline/v1/pools", "listPools"},
		{"GET", "/plumbline/v1/api-keys", "listApiKeys"},
		{"POST", "/plumbline/v1/api-keys", "createApiKey"},
		{"DELETE", "/plumbline/v1/api-keys/0123456789abcdef", "revokeApiKey"},
		{"GET", "/plumbline/v1/audit", "listAuditLog"},
		{"HEAD", "/api/v1/orgs", "getOrgs"},
	} {
		rt, _, _ := find(tc.path, tc.method)
		if rt == nil || rt.op != tc.op {
			t.Fatalf("%s %s: %v, want %s", tc.method, tc.path, rt, tc.op)
		}
	}
	for _, tc := range []struct{ method, path, allow string }{
		{"GET", "/api/v1/orgs/-/unknown", ""},
		{"GET", "/api/v1/orgs/coderpunch/-/unknown", ""},
		{"GET", "/api/v1/repos/coderpunch/h3xinfra/-/unknown", ""},
		{"GET", "/api/v1/repos/coderpunch/h3xinfra/-/jobs/a/b", ""},
		{"GET", "/system/v1/queues/", ""},
		{"GET", "/plumbline/v1/api-keys/", ""},
		{"PUT", "/system/v1/queues", "GET, POST"},
		{"GET", "/system/v1/orgs/coderpunch/queue", "PATCH, DELETE"},
		{"POST", "/api/v1/orgs/-/libyears", "GET"},
		{"POST", "/api/v1/repos/coderpunch/h3xinfra/-/jobs/1", "GET"},
		{"DELETE", "/plumbline/v1/api-keys", "GET, POST"},
	} {
		rt, _, allow := find(tc.path, tc.method)
		if rt != nil || strings.Join(allow, ", ") != tc.allow {
			t.Fatalf("%s %s: %v allow %v, want %q", tc.method, tc.path, rt, allow, tc.allow)
		}
	}
	_, params, _ := find("/api/v1/repos/coderpunch/h3xinfra/-/jobs/latest", "GET")
	if len(params) != 2 || params[1] != "latest" {
		t.Fatalf("params %q", params)
	}
	// Spec 7.3.4 downloadJobLogsPublic: a path without the jobId segment,
	// or without the orgRepo, matches the operation, so that the handler
	// answers 400 "Missing jobId or orgRepo path params" (OA:L843-L854).
	for _, tc := range []struct{ path, param string }{
		{"/api/v1/repos/coderpunch/h3xinfra/-/jobs/", ""},
		{"/api/v1/repos//-/jobs/latest", "latest"},
		{"/api/v1/repos//-/jobs/", ""},
	} {
		rt, params, _ := find(tc.path, "GET")
		if rt == nil || rt.op != "downloadJobLogsPublic" || len(params) != 2 || params[1] != tc.param {
			t.Fatalf("%s: %v %q", tc.path, rt, params)
		}
	}
	_, params, _ = find("/plumbline/v1/api-keys/0123456789abcdef", "DELETE")
	if len(params) != 1 || params[0] != "0123456789abcdef" {
		t.Fatalf("params %q", params)
	}
}

// Spec 7.3.1 and Spec 7.4 (Design choice: M3 Q-5; M5 plan F item 9):
// Routes lists the 35 EE operations of OA (with the 5 package operations of
// M5) and the 15 extension operations of M4 (streamJobLog, M4 Q-41), each
// once, with its gate (Spec 7.1 "API switches").
func TestRoutes(t *testing.T) {
	ee := []string{
		"getPrometheusMetrics", "requestAppSync", "purgeFailedJobs", "enqueueRepoJob", "getStatus", "getTaskQueue",
		"getJobQueue", "downloadJobLogs", "listWorkerQueues", "createWorkerQueue", "updateWorkerQueue",
		"deleteWorkerQueue", "assignOrgQueue", "clearOrgQueue", "assignRepoQueue", "clearRepoQueue",
		"enqueueRepoJobPublic", "downloadJobLogsPublic", "getRepoJobs", "systemLibYears", "orgLibYears",
		"getOrgRateLimitSnapshots", "getOrgRateLimitSnapshot", "repoLibYears", "getOrgs", "getOrgRepos",
		"getOrgStats", "getPullRequests", "getRepositoryStats", "getRepositoryDashboard",
		"systemPackagesGraphql", "enqueueSystemPackageJobs", "orgPackagesGraphql", "repoPackagesGraphql",
		"enqueueOrgPackageJobs",
	}
	ext := []string{
		"getPlumblineOpenAPI", "getJobDetail", "cancelJob", "getPostRunRepositoryInfo", "listPools", "getDepotStats",
		"purgeDepotHttp", "purgeDepotKv", "rollbackRepoCache", "deleteRepoCache", "listApiKeys", "createApiKey",
		"revokeApiKey", "listAuditLog", "streamJobLog",
	}
	var gotEE, gotExt []string
	gates := map[string]string{}
	for _, ri := range Routes() {
		if ri.Ext != strings.HasPrefix(ri.Template, "/plumbline/") {
			t.Fatalf("%s: Ext %v", ri.Op, ri.Ext)
		}
		if ri.Ext {
			gotExt = append(gotExt, ri.Op)
		} else {
			gotEE = append(gotEE, ri.Op)
		}
		gates[ri.Op] = ri.Gate
		if ri.System != (strings.HasPrefix(ri.Template, "/system/") || slices.Contains([]string{
			"listPools", "getDepotStats", "purgeDepotHttp", "purgeDepotKv", "rollbackRepoCache", "deleteRepoCache",
			"listApiKeys", "createApiKey", "revokeApiKey", "listAuditLog",
		}, ri.Op)) {
			t.Fatalf("%s: System %v", ri.Op, ri.System)
		}
	}
	slices.Sort(gotEE)
	slices.Sort(gotExt)
	slices.Sort(ee)
	slices.Sort(ext)
	if !slices.Equal(gotEE, ee) || !slices.Equal(gotExt, ext) {
		t.Fatalf("routes\n%v\n%v", gotEE, gotExt)
	}
	for op, want := range map[string]string{
		"getOrgs": "reporting", "getRepositoryStats": "reporting", "systemLibYears": "reporting",
		"getRepoJobs": "jobs", "downloadJobLogsPublic": "jobs", "purgeFailedJobs": "system", "clearRepoQueue": "system",
		"listAuditLog": "extension", "streamJobLog": "extension", "getPlumblineOpenAPI": "none", "getPrometheusMetrics": "metrics",
		"systemPackagesGraphql": "system-packages", "enqueueSystemPackageJobs": "system-packages",
		"orgPackagesGraphql": "packages", "repoPackagesGraphql": "packages", "enqueueOrgPackageJobs": "packages",
	} {
		if gates[op] != want {
			t.Fatalf("%s: gate %q, want %q", op, gates[op], want)
		}
	}
	// Spec 8.3: each System operation of the audit catalogue has its action.
	for op, action := range map[string]string{
		"purgeFailedJobs": "jobs.purge", "createWorkerQueue": "queue.create", "updateWorkerQueue": "queue.update",
		"deleteWorkerQueue": "queue.delete", "assignOrgQueue": "assignment.set", "clearOrgQueue": "assignment.clear",
		"assignRepoQueue": "assignment.set", "clearRepoQueue": "assignment.clear", "createApiKey": "api-key.create",
		"revokeApiKey": "api-key.revoke", "listWorkerQueues": "", "listAuditLog": "", "getOrgs": "",
		// Spec 8.3: only the System package trigger writes a row.
		"enqueueSystemPackageJobs": "package-jobs.enqueue", "systemPackagesGraphql": "", "orgPackagesGraphql": "",
		"repoPackagesGraphql": "", "enqueueOrgPackageJobs": "",
	} {
		i := slices.IndexFunc(routes, func(rt *route) bool { return rt.op == op })
		if i < 0 || routes[i].audit != action {
			t.Fatalf("%s: audit %v", op, i)
		}
	}
}

// Spec 7.1 "API switches": the Reporting operations need api.enabled and
// api.enableReporting; with the switch off they get 404 api-disabled
// before the authentication (Spec 8.1 order).
func TestReportingSwitch(t *testing.T) {
	cfg := testConfig("ee")
	cfg.API.EnableReporting = false
	h := noDBHandler(t, cfg)
	for _, p := range []string{"/api/v1/orgs", "/api/v1/orgs/-/libyears", "/api/v1/orgs/coderpunch", "/api/v1/repos/a/b", "/api/v1/repos/a/b/-/pulls"} {
		wantError(t, do(h, "GET", p, "", ""), http.StatusNotFound, "api-disabled")
	}
	// The Jobs operations keep their own switch.
	if w := do(h, "GET", "/api/v1/repos/a/b/-/jobs", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("jobs: %d", w.Code)
	}
}

// fakeAuthn authenticates by the header value: "platform" a platform token
// principal with System, "key" an API key principal without grants, "down"
// gives an UnavailableError.
type fakeAuthn struct{}

// AuthenticateUI implements auth.Authenticator (Spec 8.1): the REST tests
// send no UI request.
func (fakeAuthn) AuthenticateUI(context.Context, *http.Request) (*auth.Principal, *auth.Session, error) {
	return nil, nil, auth.ErrUnauthenticated
}

func (fakeAuthn) AuthenticateAPI(_ context.Context, r *http.Request) (*auth.Principal, error) {
	switch r.Header.Get("Authorization") {
	case "platform":
		return auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 9, Login: "alice"}, "gho_x", true, nil), nil
	case "key":
		return &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:0123456789abcdef", ActorKind: auth.KindAPIKey}, nil
	case "down":
		return nil, &auth.UnavailableError{RetryAfter: 30 * time.Second}
	}
	return nil, auth.ErrUnauthenticated
}

// fakeAuthz answers every Check with err; calls counts the calls.
type fakeAuthz struct {
	err   error
	calls int
}

func (f *fakeAuthz) Check(context.Context, *auth.Principal, auth.Requirement) error {
	f.calls++
	return f.err
}

func (f *fakeAuthz) FilterOrgs(_ context.Context, _ *auth.Principal, _ []auth.Scope, orgs []string) ([]string, error) {
	return orgs, f.err
}

func (f *fakeAuthz) FilterRepos(_ context.Context, _ *auth.Principal, _ []auth.Scope, _ string, repos []string) ([]string, error) {
	return repos, f.err
}

// Spec 7.2 rbac-unavailable, Spec 8.4 and Design choice M3 Q-4, Q-17, Q-18:
// the answer of the Authorizer maps to 403, to rbac-unavailable (503 in
// strict mode; 500 with the one 500 body in ee mode; Retry-After in both)
// or to 500 internal. The extension API always answers 503 (critic
// addition C-5). An identity lookup without an answer gives the same
// rbac-unavailable answer instead of 401.
func TestAuthorizeAnswers(t *testing.T) {
	for _, tc := range []struct {
		name, mode, path, authz string
		err                     error
		status                  int
		code, message           string
		retry                   string
	}{
		{"forbidden", "strict", "/system/v1/status", "key", auth.ErrForbidden, 403, "", "", ""},
		{"unavailable strict", "strict", "/system/v1/status", "key", &auth.UnavailableError{RetryAfter: 30 * time.Second},
			503, "rbac-unavailable", MessageRBACUnavailable, "30"},
		{"unavailable ee", "ee", "/system/v1/status", "key", &auth.UnavailableError{},
			500, "rbac-unavailable", apierr.MessageInternal, "60"},
		{"unavailable ee extension", "ee", "/plumbline/v1/depot/stats", "key", &auth.UnavailableError{RetryAfter: 2 * time.Second},
			503, "rbac-unavailable", MessageRBACUnavailable, "2"},
		{"other error", "ee", "/system/v1/status", "key", errors.New("lookup broke"), 500, "internal", apierr.MessageInternal, ""},
		{"identity down strict", "strict", "/system/v1/status", "down", nil, 503, "rbac-unavailable", MessageRBACUnavailable, "30"},
		{"identity down ee", "ee", "/system/v1/sync", "down", nil, 500, "rbac-unavailable", apierr.MessageInternal, "30"},
		{"identity down extension", "ee", "/plumbline/v1/jobs/" + "0d9c6b8e-0000-4000-8000-000000000000", "down", nil,
			503, "rbac-unavailable", MessageRBACUnavailable, "30"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := testOptions(nil, testConfig(tc.mode))
			o.Authenticator = fakeAuthn{}
			o.Authorizer = &fakeAuthz{err: tc.err}
			w := do(New(o), "GET", tc.path, "", tc.authz)
			if tc.path == "/system/v1/sync" {
				w = do(New(o), "POST", tc.path, "", tc.authz)
			}
			if w.Code != tc.status || w.Header().Get("Retry-After") != tc.retry {
				t.Fatalf("%d Retry-After %q; body %s", w.Code, w.Header().Get("Retry-After"), w.Body.String())
			}
			b := decode[errBody](t, w)
			if b.PlumblineCode != tc.code || (tc.message != "" && b.Message != tc.message) {
				t.Fatalf("body %+v", b)
			}
			if tc.status == 500 && b.Reason != "Internal Server Error" {
				t.Fatalf("reason %q", b.Reason)
			}
			if strings.Contains(w.Body.String(), "lookup broke") {
				t.Fatal("the internal error is in the response")
			}
		})
	}
}

// Spec 8.4 "Platform tokens can call only the scoped rows, with RBAC on"
// (critic addition C-6): a platform token gets 403 on each System row of
// /plumbline/v1, also with System (an allowlist user), and on the scoped
// rows of /plumbline/v1 with rbac.enabled false. The System rows of
// /system keep the allowlist rule.
func TestAuthorizePlatformTokenOnExtension(t *testing.T) {
	route := func(op string) *route {
		i := slices.IndexFunc(routes, func(rt *route) bool { return rt.op == op })
		return routes[i]
	}
	platform := auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 9, Login: "alice"}, "gho_x", true, nil)
	for _, tc := range []struct {
		op      string
		rbac    bool
		req     auth.Requirement
		allowed bool
	}{
		{opListPools, true, auth.Requirement{System: true}, false},
		{opCreateAPIKey, true, auth.Requirement{System: true}, false},
		{opListAudit, false, auth.Requirement{System: true}, false},
		{opDepotStats, true, auth.Requirement{System: true}, false},
		{opJobDetail, false, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoRead}}, false},
		{opPostRun, false, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoRead}}, false},
		{opJobDetail, true, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoRead}}, true},
		{opCancelJob, true, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoWrite}}, true},
		{"getStatus", false, auth.Requirement{System: true}, true},
		{"getOrgs", false, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeOrgWrite}}, true},
	} {
		cfg := testConfig("strict")
		cfg.RBAC.Enabled = tc.rbac
		o := testOptions(nil, cfg)
		authz := &fakeAuthz{}
		o.Authorizer = authz
		h := New(o).(*Handler)
		c := &call{r: testRequest(), rt: route(tc.op), p: platform, mode: apierr.ModeStrict}
		err := h.authorize(c, tc.req)
		if _, forbidden := err.(errForbidden); forbidden == tc.allowed || (tc.allowed && err != nil) {
			t.Fatalf("%s rbac %v: %v", tc.op, tc.rbac, err)
		}
		if !tc.allowed && authz.calls != 0 {
			t.Fatalf("%s: the Authorizer was called", tc.op)
		}
		// An API key with the same requirement reaches the Authorizer.
		key := &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:1", System: true}
		if err := h.authorize(&call{r: testRequest(), rt: route(tc.op), p: key, mode: apierr.ModeStrict}, tc.req); err != nil {
			t.Fatalf("%s key: %v", tc.op, err)
		}
	}
}

// Spec 8.4 and U-34: visible answers from a static grant without the
// Authorizer; else ErrForbidden skips the row, an UnavailableError fails
// the request with rbac-unavailable and any other error fails it.
func TestVisible(t *testing.T) {
	req := auth.Requirement{AnyOf: []auth.Scope{auth.ScopeRepoRead, auth.ScopeOrgWrite}, Org: "coderpunch", Repo: "h3xinfra"}
	for _, tc := range []struct {
		name string
		p    *auth.Principal
		err  error
		want bool
		code apierr.Code
		fail bool
	}{
		{name: "server secret", p: auth.ServerSecretPrincipal(), err: errors.New("not called"), want: true},
		{name: "static repo grant", p: &auth.Principal{Grants: []auth.Grant{{Scope: auth.ScopeRepoRead, Org: "CoderPunch", Repo: "h3xinfra"}}},
			err: errors.New("not called"), want: true},
		{name: "authorizer yes", p: &auth.Principal{}, want: true},
		{name: "authorizer no", p: &auth.Principal{}, err: auth.ErrForbidden},
		{name: "unavailable", p: &auth.Principal{}, err: &auth.UnavailableError{}, code: apierr.CodeRBACUnavailable, fail: true},
		{name: "broken", p: &auth.Principal{}, err: errors.New("broken"), fail: true},
	} {
		o := testOptions(nil, testConfig("ee"))
		o.Authorizer = &fakeAuthz{err: tc.err}
		h := New(o).(*Handler)
		got, err := h.visible(&call{r: testRequest(), p: tc.p, mode: apierr.ModeEE}, req)
		if got != tc.want || (err != nil) != tc.fail {
			t.Fatalf("%s: %v %v", tc.name, got, err)
		}
		if tc.code != "" {
			if e := wantAPIError(t, err, tc.code); e.RetryAfter != 60 || e.Message != apierr.MessageInternal {
				t.Fatalf("%s: %+v", tc.name, e)
			}
		}
	}
	h := New(testOptions(nil, testConfig("ee"))).(*Handler)
	sys := &auth.Principal{System: true}
	if ok, err := h.visible(&call{r: testRequest(), p: sys}, auth.Requirement{System: true}); !ok || err != nil {
		t.Fatalf("system: %v %v", ok, err)
	}
}

// Spec 10.4 plumbline_auth_requests_total: a refused credential counts
// invalid under the scheme of its form; a valid one counts ok or denied
// under its Principal.Kind.
func TestCountAuthSchemes(t *testing.T) {
	for v, want := range map[string]string{
		"plb_0123456789abcdef_x": auth.KindAPIKey, "ghp_abc": auth.KindPlatformToken, "github_pat_abc": auth.KindPlatformToken,
		"gho_abc": auth.KindPlatformToken, "ghu_abc": auth.KindPlatformToken, "ghs_abc": auth.KindPlatformToken,
		"ghr_abc": auth.KindPlatformToken, "some-secret": auth.KindServerSecret,
	} {
		if got := credentialScheme(v); got != want {
			t.Fatalf("%q: %s", v, got)
		}
	}
	o := testOptions(nil, testConfig("strict"))
	h := New(o)
	do(h, "POST", "/system/v1/sync", "", "Bearer plb_0123456789abcdef_"+strings.Repeat("a", 43))
	do(h, "POST", "/system/v1/sync", "", "gho_abc")
	do(h, "POST", "/system/v1/sync", "", authBad)
	for scheme, want := range map[string]float64{auth.KindAPIKey: 1, auth.KindPlatformToken: 1, auth.KindServerSecret: 1} {
		if got := counterOf(t, o.Metrics.API.AuthRequests.WithLabelValues(scheme, "invalid")); got != want {
			t.Fatalf("%s invalid: %v", scheme, got)
		}
	}
	o = testOptions(nil, testConfig("strict"))
	o.Authenticator = fakeAuthn{}
	o.Authorizer = &fakeAuthz{err: auth.ErrForbidden}
	do(New(o), "POST", "/system/v1/sync", "", "key")
	if got := counterOf(t, o.Metrics.API.AuthRequests.WithLabelValues(auth.KindAPIKey, "denied")); got != 1 {
		t.Fatalf("api-key denied: %v", got)
	}
}

// Spec 7.4 (Design choice: M3 Q-51): the copies of PostRunRepositoryInfo
// and PostRunPullRequestSummary in the contract file have the same members
// as OA, and each names its source.
func TestContractOACopies(t *testing.T) {
	load := func(path string) map[string]any {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		return doc["components"].(map[string]any)["schemas"].(map[string]any)
	}
	oa := load(filepath.Join("..", "..", "third_party", "mend", "openapi-enterprise.yaml"))
	own := load(contractFile)
	for _, name := range []string{"PostRunRepositoryInfo", "PostRunPullRequestSummary"} {
		copied := own[name].(map[string]any)
		if copied["x-source"] != "third_party/mend/openapi-enterprise.yaml#/components/schemas/"+name {
			t.Fatalf("%s: x-source %v", name, copied["x-source"])
		}
		delete(copied, "x-source")
		if !reflect.DeepEqual(copied, oa[name]) {
			t.Fatalf("%s differs from OA:\n%v\n%v", name, copied, oa[name])
		}
	}
}

// Spec 7.2 (paths), Spec 7.3.1 rows 5, 6, 23 to 25 (M5 plan F item 9):
// the router finds the package operations; an org with %2F or the literal
// form, an escaped packageName (%40, %2F), a datasource named graphql and
// an empty segment (the handler answers 400) match.
func TestRouteMatchM5(t *testing.T) {
	for _, tc := range []struct {
		path, op string
		params   []string
	}{
		{"/system/v1beta1/packages/graphql", "systemPackagesGraphql", nil},
		{"/system/v1beta1/packages/npm/lodash/jobs", "enqueueSystemPackageJobs", []string{"npm", "lodash"}},
		{"/system/v1beta1/packages/npm/%40angular%2Fcore/jobs", "enqueueSystemPackageJobs", []string{"npm", "%40angular%2Fcore"}},
		{"/system/v1beta1/packages/graphql/x/jobs", "enqueueSystemPackageJobs", []string{"graphql", "x"}},
		{"/system/v1beta1/packages//lodash/jobs", "enqueueSystemPackageJobs", []string{"", "lodash"}},
		{"/system/v1beta1/packages/npm//jobs", "enqueueSystemPackageJobs", []string{"npm", ""}},
		{"/api/v1beta1/orgs/coderpunch/-/packages/graphql", "orgPackagesGraphql", []string{"/api/v1beta1/orgs/coderpunch/-/packages/graphql"}},
		{"/api/v1beta1/orgs/group%2Fsub/-/packages/graphql", "orgPackagesGraphql", []string{"/api/v1beta1/orgs/group%2Fsub/-/packages/graphql"}},
		{"/api/v1beta1/orgs/group/sub/-/packages/graphql", "orgPackagesGraphql", []string{"/api/v1beta1/orgs/group/sub/-/packages/graphql"}},
		{"/api/v1beta1/repos/coderpunch/h3xinfra/-/packages/graphql", "repoPackagesGraphql", []string{"/api/v1beta1/repos/coderpunch/h3xinfra/-/packages/graphql"}},
		{"/api/v1beta1/orgs/coderpunch/-/packages/npm/%40angular%2Fcore/jobs", "enqueueOrgPackageJobs",
			[]string{"/api/v1beta1/orgs/coderpunch/-/packages/npm/%40angular%2Fcore/jobs", "npm", "%40angular%2Fcore"}},
		{"/api/v1beta1/orgs/group/sub/-/packages/graphql/x/jobs", "enqueueOrgPackageJobs",
			[]string{"/api/v1beta1/orgs/group/sub/-/packages/graphql/x/jobs", "graphql", "x"}},
		{"/api/v1beta1/orgs/coderpunch/-/packages//lodash/jobs", "enqueueOrgPackageJobs",
			[]string{"/api/v1beta1/orgs/coderpunch/-/packages//lodash/jobs", "", "lodash"}},
	} {
		rt, params, _ := find(tc.path, http.MethodPost)
		if rt == nil || rt.op != tc.op || !slices.Equal(params, tc.params) {
			t.Errorf("POST %s: %v %q, want %s %q", tc.path, rt, params, tc.op, tc.params)
		}
		// Spec 7.7: POST only; another method gets 405 with Allow: POST.
		if rt, _, allow := find(tc.path, http.MethodGet); rt != nil || !slices.Equal(allow, []string{"POST"}) {
			t.Errorf("GET %s: %v allow %v", tc.path, rt, allow)
		}
	}
	for _, p := range []string{
		"/system/v1beta1/packages/npm/@angular/core/jobs", // packageName is one segment
		"/system/v1beta1/packages/npm/lodash",
		"/system/v1beta1/packages/npm/lodash/jobs/x",
		"/system/v1beta1/packages/graphql/x",
		"/system/v1/packages/graphql",
		"/api/v1beta1/orgs/-/packages/graphql",
		"/api/v1beta1/orgs/coderpunch/-/packages/npm/lodash",
		"/api/v1beta1/orgs/coderpunch/-/libyears",
		"/api/v1/orgs/coderpunch/-/packages/graphql",
		"/api/v1/repos/coderpunch/h3xinfra/-/packages/graphql",
		"/api/v1beta1/repos/coderpunch/h3xinfra",
	} {
		if rt, _, allow := find(p, http.MethodPost); rt != nil || len(allow) != 0 {
			t.Errorf("POST %s: %v allow %v, want no route", p, rt, allow)
		}
	}
}

// Spec 7.1 "API switches" and Spec 7.7 "Transport and limits" (Design
// choices: M5 Q-25, Q-32): the package operations need master, Reporting
// and Packages, the System ones also System; a switch that is off gives
// 404 api-disabled before the authentication; another method gets 405 with
// Allow: POST before the switch check; without Packages or PackageGraphQL
// in Options an operation answers 500 internal.
func TestPackageSwitches(t *testing.T) {
	system := []string{"/system/v1beta1/packages/graphql", "/system/v1beta1/packages/npm/lodash/jobs"}
	scoped := []string{"/api/v1beta1/orgs/coderpunch/-/packages/graphql",
		"/api/v1beta1/repos/coderpunch/h3xinfra/-/packages/graphql",
		"/api/v1beta1/orgs/coderpunch/-/packages/npm/lodash/jobs"}
	on := func(mode string) *config.Config {
		cfg := testConfig(mode)
		cfg.API.BetaPackagesEnabled = true
		return cfg
	}
	for _, mode := range []string{"strict", "ee"} {
		for _, tc := range []struct {
			name          string
			off           func(*config.Config)
			system, other bool // the operations stay on
		}{
			{"all on", func(*config.Config) {}, true, true},
			{"master off", func(c *config.Config) { c.API.Enabled = false }, false, false},
			{"reporting off", func(c *config.Config) { c.API.EnableReporting = false }, false, false},
			{"packages off", func(c *config.Config) { c.API.BetaPackagesEnabled = false }, false, false},
			{"system off", func(c *config.Config) { c.API.EnableSystem = false }, false, true},
			{"jobs and extension off", func(c *config.Config) { c.API.EnableJobs, c.API.EnableExtension = false, false }, true, true},
		} {
			cfg := on(mode)
			tc.off(cfg)
			h := noDBHandler(t, cfg)
			check := func(p string, open bool) {
				t.Helper()
				if open {
					// No credential: the switch passed, the authentication refuses.
					if w := do(h, "POST", p, "{}", ""); w.Code != http.StatusUnauthorized {
						t.Errorf("%s %s %s: %d, want 401", mode, tc.name, p, w.Code)
					}
					wantError(t, do(h, "POST", p, `{"query":"{__typename}"}`, authBearer), http.StatusInternalServerError, "internal")
				} else {
					wantError(t, do(h, "POST", p, "{}", authBearer), http.StatusNotFound, "api-disabled")
				}
				w := do(h, "GET", p, "", "")
				if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "POST" {
					t.Errorf("%s %s GET %s: %d Allow %q", mode, tc.name, p, w.Code, w.Header().Get("Allow"))
				}
			}
			for _, p := range system {
				check(p, tc.system)
			}
			for _, p := range scoped {
				check(p, tc.other)
			}
		}
	}
	// The default configuration has the Packages switch off.
	if config.Defaults().API.BetaPackagesEnabled {
		t.Fatal("api.betaPackagesEnabled defaults to true")
	}
}

// Spec 8.3 (package-jobs.enqueue): the target is package:<datasource>/<packageName>
// with the decoded values, or NULL for a path that does not decode.
func TestTargetPackage(t *testing.T) {
	for _, tc := range []struct {
		ds, pn, want string
	}{
		{"npm", "lodash", "package:npm/lodash"},
		{"npm", "%40angular%2Fcore", "package:npm/@angular/core"},
		{"", "lodash", ""},
		{"npm", "", ""},
		{"npm", "%zz", ""},
		{"npm", "a%00b", ""},
		{"%ff", "x", ""},
	} {
		c := &call{params: []string{tc.ds, tc.pn}}
		targetPackage(nil, c)
		if c.target != tc.want {
			t.Errorf("%q %q: target %q, want %q", tc.ds, tc.pn, c.target, tc.want)
		}
	}
	if _, err := decodePackageSegment("%40scope%2Fname", "packageName"); err != nil {
		t.Fatal(err)
	}
	_, err := decodePackageSegment("", "datasource")
	if e, ok := asAPIError(err); !ok || e.Code != apierr.CodeInvalidParameter {
		t.Fatalf("empty segment: %v", err)
	}
}
