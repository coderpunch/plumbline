package restapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// auditRow is one audit_log row.
type auditRow struct {
	Actor, ActorKind, Action, Result string
	Target                           *string
	Details                          map[string]any
}

func (e *env) audits(t *testing.T, action string) []auditRow {
	t.Helper()
	rows, err := e.Admin.Query(context.Background(), `SELECT actor, actor_kind, action, result, target, details
  FROM plumbline.audit_log WHERE action = $1 ORDER BY id`, action)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var a auditRow
		if err := rows.Scan(&a.Actor, &a.ActorKind, &a.Action, &a.Result, &a.Target, &a.Details); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// EE-114, Spec 7.3.2 requestAppSync: one task app-sync with executor
// controller; a waiting task absorbs the second request; both answer 200
// with the OA message; each call writes the audit row sync.request (Spec
// 8.3). Both modes, both header forms; a bad secret gets 401.
func TestRequestAppSync(t *testing.T) {
	e := newEnv(t)
	for mode, h := range e.handlers() {
		for _, a := range []string{authBearer, authPlain} {
			w := do(h, "POST", "/system/v1/sync", "", a)
			if w.Code != http.StatusOK || w.Body.String() != `{"message":"sync task successfully enqueued"}`+"\n" {
				t.Fatalf("%s: %d %s", mode, w.Code, w.Body.String())
			}
		}
		if w := do(h, "POST", "/system/v1/sync", "", authBad); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: bad secret %d", mode, w.Code)
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task WHERE action = 'app-sync' AND executor = 'controller'
   AND type = 'internal' AND reason = 'api-request' AND dedup_key = 'app-sync:all'`); n != 1 {
		t.Fatalf("%d app-sync tasks", n)
	}
	rows := e.audits(t, "sync.request")
	if len(rows) != 4 {
		t.Fatalf("%d audit rows", len(rows))
	}
	for _, r := range rows {
		if r.Actor != "server-secret" || r.ActorKind != "server-secret" || r.Result != "ok" || r.Target != nil || len(r.Details) != 0 {
			t.Fatalf("audit row %+v", r)
		}
	}
}

// specBodyLimit is the body limit of Spec 7.1 "HTTP server limits" (EE API
// and extension API, 1 MiB initial), stated here from the spec and not only
// from the constant BodyLimit.
const specBodyLimit = 1 << 20

// sendBody sends one request with a body of n bytes to h: with a
// Content-Length, or chunked (ContentLength -1).
func sendBody(h http.Handler, method, target string, n int, chunked bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(strings.Repeat("x", n)))
	if chunked {
		r.Body = io.NopCloser(io.MultiReader(strings.NewReader(strings.Repeat("x", n))))
		r.ContentLength = -1
		r.TransferEncoding = []string{"chunked"}
	}
	r.Host = "plumbline.lan.example"
	r.Header.Set("Authorization", authBearer)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(context.Background()))
	return w
}

// Spec 7.1 "HTTP server limits": the limit of 1 MiB applies to all request
// bodies on port 8080, also on the operations that take no body. A body
// above it gets 400 body-too-large, sent with a Content-Length or chunked,
// in the error shape of the mode of the call (the extension API is always
// strict, Spec 7.2), and the operation does not run: no app-sync task, no
// cancel request. A body of exactly the limit is not above it.
func TestBodyLimitAllRoutes(t *testing.T) {
	e := newEnv(t)
	run := e.ActiveJob(t, "coderpunch/running")
	_, pendRepo := e.Repo(t, "coderpunch/pending")
	pend := e.pendingJob(t, pendRepo, 10, time.Now())
	// One case for each operation of the route table; the op names the route.
	cases := []struct {
		op, method, target string
		ext                bool
	}{
		{"getPrometheusMetrics", "GET", "/metrics", false},
		{"requestAppSync", "POST", "/system/v1/sync", false},
		{"enqueueRepoJob", "POST", "/system/v1/jobs/add", false},
		{"getStatus", "GET", "/system/v1/status", false},
		{"getTaskQueue", "GET", "/system/v1/tasks/queue", false},
		{"getJobQueue", "GET", "/system/v1/jobs/queue", false},
		{"downloadJobLogs", "GET", "/system/v1/jobs/logs/" + run.ID.String(), false},
		{"enqueueRepoJobPublic", "POST", "/api/v1/repos/coderpunch/pending/-/jobs/run", false},
		{opOpenAPI, "GET", "/plumbline/v1/openapi.yaml", true},
		{opJobDetail, "GET", "/plumbline/v1/jobs/" + run.ID.String(), true},
		{opCancelJob, "POST", "/plumbline/v1/jobs/" + run.ID.String() + "/cancel", true},
		{opCancelJob, "POST", "/plumbline/v1/jobs/" + pend.String() + "/cancel", true},
		{opDepotStats, "GET", "/plumbline/v1/depot/stats", true},
		{opDepotPurge, "POST", "/plumbline/v1/depot/purge", true},
		{opDepotKVPurge, "POST", "/plumbline/v1/depot/kv/purge", true},
		{opRollbackRC, "POST", "/plumbline/v1/repos/coderpunch/pending/-/repo-cache/rollback", true},
		{opDeleteRC, "DELETE", "/plumbline/v1/repos/coderpunch/pending/-/repo-cache", true},
		// The M3 routes (Spec 7.3.1 rows 3, 11 to 18, 20 to 22 and 26 to 35;
		// Spec 7.4).
		{"purgeFailedJobs", "POST", "/system/v1/jobs/purge", false},
		{"listWorkerQueues", "GET", "/system/v1/queues", false},
		{"createWorkerQueue", "POST", "/system/v1/queues", false},
		{"updateWorkerQueue", "PATCH", "/system/v1/queues/batch", false},
		{"deleteWorkerQueue", "DELETE", "/system/v1/queues/batch", false},
		{"assignOrgQueue", "PATCH", "/system/v1/orgs/coderpunch/queue", false},
		{"clearOrgQueue", "DELETE", "/system/v1/orgs/coderpunch/queue", false},
		{"assignRepoQueue", "PATCH", "/system/v1/repos/coderpunch/pending/queue", false},
		{"clearRepoQueue", "DELETE", "/system/v1/repos/coderpunch/pending/queue", false},
		{"downloadJobLogsPublic", "GET", "/api/v1/repos/coderpunch/running/-/jobs/" + run.ID.String(), false},
		{"getRepoJobs", "GET", "/api/v1/repos/coderpunch/pending/-/jobs", false},
		{"repoLibYears", "GET", "/api/v1/repos/coderpunch/pending/-/libyears", false},
		{"getPullRequests", "GET", "/api/v1/repos/coderpunch/pending/-/pulls", false},
		{"getRepositoryDashboard", "GET", "/api/v1/repos/coderpunch/pending/-/dashboard", false},
		{"getRepositoryStats", "GET", "/api/v1/repos/coderpunch/pending", false},
		{"getOrgs", "GET", "/api/v1/orgs", false},
		{"systemLibYears", "GET", "/api/v1/orgs/-/libyears", false},
		{"getOrgRateLimitSnapshots", "GET", "/api/v1/orgs/-/rate-limit", false},
		{"getOrgStats", "GET", "/api/v1/orgs/coderpunch", false},
		{"orgLibYears", "GET", "/api/v1/orgs/coderpunch/-/libyears", false},
		{"getOrgRateLimitSnapshot", "GET", "/api/v1/orgs/coderpunch/-/rate-limit", false},
		{"getOrgRepos", "GET", "/api/v1/orgs/coderpunch/-/repos", false},
		{opPostRun, "GET", "/plumbline/v1/repos/coderpunch/pending/-/post-run", true},
		{opListPools, "GET", "/plumbline/v1/pools", true},
		{opListAPIKeys, "GET", "/plumbline/v1/api-keys", true},
		{opCreateAPIKey, "POST", "/plumbline/v1/api-keys", true},
		{opRevokeAPIKey, "DELETE", "/plumbline/v1/api-keys/0123456789abcdef", true},
		{opListAudit, "GET", "/plumbline/v1/audit", true},
		// The M4 route (Spec 7.4 streamJobLog).
		{opStreamJobLog, "GET", "/plumbline/v1/jobs/" + run.ID.String() + "/log/stream", true},
		// The M5 package routes (Spec 7.3.1 rows 5, 6, 23 to 25; Spec 7.7).
		{"systemPackagesGraphql", "POST", "/system/v1beta1/packages/graphql", false},
		{"enqueueSystemPackageJobs", "POST", "/system/v1beta1/packages/npm/lodash/jobs", false},
		{"orgPackagesGraphql", "POST", "/api/v1beta1/orgs/coderpunch/-/packages/graphql", false},
		{"repoPackagesGraphql", "POST", "/api/v1beta1/repos/coderpunch/pending/-/packages/graphql", false},
		{"enqueueOrgPackageJobs", "POST", "/api/v1beta1/orgs/coderpunch/-/packages/npm/lodash/jobs", false},
	}
	covered := map[string]bool{}
	for _, tc := range cases {
		covered[tc.op] = true
	}
	for _, rt := range routes {
		if !covered[rt.op] {
			t.Fatalf("route %s has no case", rt.op)
		}
	}
	for mode, h := range e.handlers() {
		for _, tc := range cases {
			for _, chunked := range []bool{false, true} {
				w := sendBody(h, tc.method, tc.target, specBodyLimit+1, chunked)
				b := wantError(t, w, http.StatusBadRequest, "body-too-large")
				wantMode := apierr.Mode(mode)
				if tc.ext {
					wantMode = apierr.ModeStrict
				}
				if want := apierr.Reason(http.StatusBadRequest, apierr.CodeBodyTooLarge, wantMode); b.Reason != want {
					t.Fatalf("%s %s chunked=%v: reason %q, want %q", mode, tc.op, chunked, b.Reason, want)
				}
			}
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task WHERE action IN ('app-sync', 'depot-kv-purge', 'purge')`); n != 0 {
		t.Fatalf("%d app-sync, depot-kv-purge or purge tasks after refused requests", n)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue`); n != 1 {
		t.Fatalf("%d worker queues after refused requests, want main only", n)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job_cancel`); n != 0 {
		t.Fatalf("%d cancel rows after refused requests", n)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job WHERE state = 'pending'`); n != 1 {
		t.Fatalf("%d pending jobs, want 1: a refused request cancelled or added a job", n)
	}
	// Spec 8.3: the refused sync.request calls write failed rows with the
	// code of the answer, never an ok row.
	for _, r := range e.audits(t, "sync.request") {
		if r.Result != "failed" || r.Details["code"] != "body-too-large" {
			t.Fatalf("audit row %+v", r)
		}
	}
	// Exactly the limit is not above it.
	for _, chunked := range []bool{false, true} {
		if w := sendBody(e.strict, "POST", "/system/v1/sync", specBodyLimit, chunked); w.Code != http.StatusOK {
			t.Fatalf("body of the limit, chunked=%v: %d %s", chunked, w.Code, w.Body.String())
		}
	}
}

// EE-116, Spec 7.3.2 enqueueRepoJob: the rules 1 to 4 and the table of
// the upsert results; the audit row job.enqueue (Spec 8.3).
func TestEnqueueRepoJob(t *testing.T) {
	e := newEnv(t)
	_, repoID := e.Repo(t, "CoderPunch/H3xinfra")
	orgRemoved, removed := e.Repo(t, "gone/repo")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, removed)
	_ = orgRemoved
	orgSusp, _ := e.Repo(t, "susp/repo")
	e.Exec(t, `UPDATE plumbline.org SET suspended = true WHERE id = $1`, orgSusp)
	// Spec 7.3.2 rule 2, Spec 4.7.2: an enqueue needs enabled = true.
	_, disabled := e.Repo(t, "coderpunch/disabled")
	e.Exec(t, `UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id = $1`, disabled)

	const path = "/system/v1/jobs/add"
	bad := []struct {
		name, body string
		status     int
		code, msg  string
	}{
		{"empty body", "", 400, "invalid-body", MessageMissingRepository},
		{"no repository", `{"checkedBranches":["a"]}`, 400, "invalid-body", MessageMissingRepository},
		{"empty repository", `{"repository":""}`, 400, "invalid-body", MessageMissingRepository},
		{"unknown field", `{"repository":"coderpunch/h3xinfra","x":1}`, 400, "invalid-body", ""},
		{"not JSON", `{"repository":`, 400, "invalid-body", ""},
		{"wrong type", `{"repository":"coderpunch/h3xinfra","checkedBranches":"main"}`, 400, "invalid-body", ""},
		// Spec 7.2 "a field fails the schema": OA AddJobRequest gives
		// checkedBranches type array without null (M3 review M3R2-API-01).
		{"branches null", `{"repository":"coderpunch/h3xinfra","checkedBranches":null}`, 400, "invalid-body", MessageBranchesNotArray},
		// Spec 7.2 "Extension fields": AddJobRequest has additionalProperties
		// false, and JSON Schema keys are case-sensitive.
		{"key case", `{"REPOSITORY":"coderpunch/h3xinfra","checkedbranches":["renovate/x"]}`, 400, "invalid-body", ""},
		{"null", `null`, 400, "invalid-body", ""},
		// Spec 7.3.2 rules 1 and 2: 400 is only for an absent repository or a
		// bad checkedBranches list. A name that no row can have (Spec 3.2.4)
		// is a repository that is not in the database.
		{"one segment", `{"repository":"coderpunch"}`, 404, "repo-not-installed", MessageRepoNotInstalled},
		{"empty segment", `{"repository":"a//b"}`, 404, "repo-not-installed", MessageRepoNotInstalled},
		{"dash segment", `{"repository":"a/-"}`, 404, "repo-not-installed", MessageRepoNotInstalled},
		{"dot-dot segment", `{"repository":"a/.."}`, 404, "repo-not-installed", MessageRepoNotInstalled},
		{"dot segment", `{"repository":"./b"}`, 404, "repo-not-installed", MessageRepoNotInstalled},
		{"long name", `{"repository":"a/` + strings.Repeat("b", 600) + `"}`, 404, "repo-not-installed", MessageRepoNotInstalled},
		{"unknown", `{"repository":"coderpunch/nothing"}`, 404, "repo-not-installed", MessageRepoNotInstalled},
		{"removed", `{"repository":"gone/repo"}`, 404, "repo-not-installed", MessageRepoNotInstalled},
		{"suspended", `{"repository":"susp/repo"}`, 404, "installation-suspended", MessageRepoNotInstalled},
		{"disabled", `{"repository":"coderpunch/disabled"}`, 404, "repo-not-installed", MessageRepoNotInstalled},
		{"too large", `{"repository":"` + strings.Repeat("a", BodyLimit) + `"}`, 400, "body-too-large", ""},
		// Spec 7.3.2, Spec 11.5.5 TM-22: each checkedBranches item is checked
		// before the enqueue; a bad item is a client error, not 500.
		{"branch NUL", `{"repository":"coderpunch/h3xinfra","checkedBranches":["a\u0000b"]}`, 400, "invalid-body", ""},
		{"branch control", `{"repository":"coderpunch/h3xinfra","checkedBranches":["a\nb"]}`, 400, "invalid-body", ""},
		{"branch DEL", `{"repository":"coderpunch/h3xinfra","checkedBranches":["a\u007fb"]}`, 400, "invalid-body", ""},
		{"branch empty", `{"repository":"coderpunch/h3xinfra","checkedBranches":["main",""]}`, 400, "invalid-body", ""},
		{"branch long", `{"repository":"coderpunch/h3xinfra","checkedBranches":["` + strings.Repeat("b", MaxBranchBytes+1) + `"]}`,
			400, "invalid-body", ""},
		{"branches many", `{"repository":"coderpunch/h3xinfra","checkedBranches":` + branchList(MaxCheckedBranches+1) + `}`,
			400, "invalid-body", ""},
	}
	for mode, h := range e.handlers() {
		for _, tc := range bad {
			w := do(h, "POST", path, tc.body, authBearer)
			b := wantError(t, w, tc.status, tc.code)
			if tc.msg != "" && b.Message != tc.msg {
				t.Fatalf("%s %s: message %q", mode, tc.name, b.Message)
			}
			if b.Reason != http.StatusText(tc.status) {
				t.Fatalf("%s %s: reason %q", mode, tc.name, b.Reason)
			}
		}
	}

	// Spec 8.3: the target is set before the error check, so the failed
	// job.enqueue row of a bad checkedBranches list carries repo:<org>/<repo>
	// (the stored full_name, else the spelling of the request if a repo row
	// can have it, else NULL). Spec 7.3.2: the 400 comes before the 404 of
	// an unknown repository (M3 review finding SW-02).
	branchFailed := 0
	for mode, h := range e.handlers() {
		for _, tc := range []struct{ repo, target string }{
			{"coderpunch/h3xinfra", "repo:CoderPunch/H3xinfra"},
			{"CODERPUNCH/H3XINFRA", "repo:CoderPunch/H3xinfra"},
			{"coderpunch/nothing", "repo:coderpunch/nothing"},
			{"a//b", "NULL"},
		} {
			for _, branches := range []string{`[""]`, `["a\u0000b"]`, branchList(MaxCheckedBranches + 1), `null`} {
				body := `{"repository":"` + tc.repo + `","checkedBranches":` + branches + `}`
				wantError(t, do(h, "POST", path, body, authBearer), 400, "invalid-body")
				if r := e.lastAudit(t, "job.enqueue"); r.Result != "failed" || r.Details["code"] != "invalid-body" || r.target() != tc.target {
					t.Fatalf("%s %s %s: audit row %+v target %s", mode, tc.repo, branches, r, r.target())
				}
				branchFailed++
			}
		}
	}

	type resp struct{ Message, JobID, Status, Change string }
	steps := []struct {
		body   string
		status int
		change string
		msg    string
	}{
		{`{"repository":"coderpunch/h3xinfra"}`, 201, "inserted", MessageJobInserted},
		{`{"repository":"CODERPUNCH/h3xinfra"}`, 200, "unchanged", MessageJobUnchanged},
		{`{"repository":"coderpunch/h3xinfra","checkedBranches":["renovate/lodash-4.x"]}`, 200, "updated", MessageJobUpdated},
		// The bounds themselves pass.
		{`{"repository":"coderpunch/h3xinfra","checkedBranches":["renovate/lodash-4.x","` +
			strings.Repeat("b", MaxBranchBytes) + `"]}`, 200, "updated", MessageJobUpdated},
		{`{"repository":"coderpunch/h3xinfra","checkedBranches":` + branchList(MaxCheckedBranches) + `}`, 200, "updated",
			MessageJobUpdated},
	}
	var jobID string
	for i, s := range steps {
		h := e.strict
		if i%2 == 1 {
			h = e.ee
		}
		w := do(h, "POST", path, s.body, authPlain)
		if w.Code != s.status {
			t.Fatalf("step %d: %d %s", i, w.Code, w.Body.String())
		}
		r := decode[resp](t, w)
		if r.Change != s.change || r.Message != s.msg || r.Status != "pending" {
			t.Fatalf("step %d: %+v", i, r)
		}
		if jobID == "" {
			jobID = r.JobID
		} else if r.JobID != jobID {
			t.Fatalf("step %d names job %s, want %s", i, r.JobID, jobID)
		}
	}
	var (
		prio     int
		reason   string
		by       string
		branches []string
	)
	if err := e.Admin.QueryRow(context.Background(), `SELECT priority, reason, requested_by, checked_branches
  FROM plumbline.job WHERE id = $1 AND repo_id = $2 AND state = 'pending'`, jobID, repoID).Scan(&prio, &reason, &by, &branches); err != nil {
		t.Fatal(err)
	}
	if prio != 130 || reason != "api-request" || by != "server-secret" {
		t.Fatalf("job row: %d %s %s", prio, reason, by)
	}
	// Spec 3.3.2 merge rules: the stored list keeps the first 100 items of
	// the sorted union of the 102 branches ("renovate/b-099" and
	// "renovate/lodash-4.x" sort last and are dropped).
	wantBranches := []string{strings.Repeat("b", MaxBranchBytes)}
	for i := range MaxCheckedBranches - 1 {
		wantBranches = append(wantBranches, fmt.Sprintf("renovate/b-%03d", i))
	}
	if !slices.Equal(branches, wantBranches) {
		t.Fatalf("job row: %d branches %v, want %v", len(branches), branches, wantBranches)
	}

	// Spec 3.3.2 / ADR-004: a running job and no pending entry give a new
	// follow-up entry, 201.
	e.Exec(t, `UPDATE plumbline.job SET state = 'running', claimed_at = now(), claimed_epoch = 1, pool = 'default',
  queue_at_dequeue = 'main', attempts = 1 WHERE id = $1`, jobID)
	w := do(e.strict, "POST", path, `{"repository":"coderpunch/h3xinfra"}`, authBearer)
	if r := decode[resp](t, w); w.Code != 201 || r.JobID == jobID || r.Status != "pending" {
		t.Fatalf("follow-up: %d %+v", w.Code, r)
	}

	ok := e.audits(t, "job.enqueue")
	var okRows, failed int
	for _, a := range ok {
		switch a.Result {
		case "ok":
			okRows++
			if a.Target == nil || *a.Target != "repo:CoderPunch/H3xinfra" || a.Details["jobId"] == nil || a.Details["enqueueResult"] == nil {
				t.Fatalf("ok row %+v", a)
			}
		case "failed":
			failed++
			if _, has := a.Details["code"]; !has {
				t.Fatalf("failed row without code %+v", a)
			}
		}
	}
	if okRows != 4+2 || failed != 2*len(bad)+branchFailed {
		t.Fatalf("audit rows: %d ok, %d failed", okRows, failed)
	}
	// Spec 8.3: a 404 repo-not-installed for a name that the database does
	// not have uses the spelling of the request; a name that no repo row can
	// have (Spec 3.2.4) gives the target NULL; a removed repository uses the
	// stored name.
	targets := map[string]int{}
	for _, a := range ok {
		if a.Result != "failed" || a.Details["code"] != "repo-not-installed" {
			continue
		}
		key := "NULL"
		if a.Target != nil {
			key = *a.Target
		}
		targets[key]++
	}
	wantTargets := map[string]int{"repo:coderpunch/nothing": 2, "repo:a/-": 2, "repo:gone/repo": 2, "repo:coderpunch/disabled": 2,
		"repo:a/" + strings.Repeat("b", 600): 2, "NULL": 8}
	if !maps.Equal(targets, wantTargets) {
		t.Fatalf("repo-not-installed targets %v, want %v", targets, wantTargets)
	}
	if w := do(e.strict, "POST", path, `{"repository":"coderpunch/h3xinfra"}`, authBad); w.Code != 401 {
		t.Fatalf("bad secret: %d", w.Code)
	}
}

// EE-131, Spec 7.3.4 enqueueRepoJobPublic (S in M1): the path names the
// repository; the body is empty, {} or EnqueueJobOptions; no audit row
// (Spec 8.3: an operation that needs only RBAC scopes).
func TestEnqueueRepoJobPublic(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/warren")
	const path = "/api/v1/repos/coderpunch/warren/-/jobs/run"
	for mode, h := range e.handlers() {
		wantError(t, do(h, "POST", path, `{"repository":"x/y"}`, authBearer), 400, "invalid-body")
		// Spec 7.2: EnqueueJobOptions is strict and case-sensitive; Spec
		// 7.3.4: the body is empty, {} or EnqueueJobOptions, so null is refused.
		wantError(t, do(h, "POST", path, `{"CheckedBranches":["main"]}`, authBearer), 400, "invalid-body")
		wantError(t, do(h, "POST", path, `null`, authBearer), 400, "invalid-body")
		wantError(t, do(h, "POST", path, `[]`, authBearer), 400, "invalid-body")
		// Spec 7.2: OA EnqueueJobOptions gives checkedBranches type array
		// without null (M3 review M3R2-API-01).
		if b := wantError(t, do(h, "POST", path, `{"checkedBranches":null}`, authBearer), 400, "invalid-body"); b.Message != MessageBranchesNotArray {
			t.Fatalf("%s: null checkedBranches: message %q", mode, b.Message)
		}
		// Spec 11.5.5 TM-22: the checkedBranches items are checked as in enqueueRepoJob.
		wantError(t, do(h, "POST", path, `{"checkedBranches":["a\u0000b"]}`, authBearer), 400, "invalid-body")
		wantError(t, do(h, "POST", path, `{"checkedBranches":[""]}`, authBearer), 400, "invalid-body")
		wantError(t, do(h, "POST", path, `{"checkedBranches":["`+strings.Repeat("b", MaxBranchBytes+1)+`"]}`, authBearer),
			400, "invalid-body")
		wantError(t, do(h, "POST", path, `{"checkedBranches":`+branchList(MaxCheckedBranches+1)+`}`, authBearer),
			400, "invalid-body")
		wantError(t, do(h, "POST", "/api/v1/repos/coderpunch/-/jobs/run", "", authBearer), 400, "invalid-org-repo")
		wantError(t, do(h, "POST", "/api/v1/repos/coderpunch/none/-/jobs/run", "", authBearer), 404, "repo-not-installed")
		if w := do(h, "POST", path, "", authBad); w.Code != 401 {
			t.Fatalf("%s: bad secret %d", mode, w.Code)
		}
	}
	for i, s := range []struct {
		body   string
		status int
		change string
	}{
		{"", 201, "inserted"}, {"{}", 200, "unchanged"}, {`{"checkedBranches":["main"]}`, 200, "updated"},
	} {
		w := do(e.strict, "POST", path, s.body, authBearer)
		if w.Code != s.status || !strings.Contains(w.Body.String(), `"change":"`+s.change+`"`) {
			t.Fatalf("step %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log`); n != 0 {
		t.Fatalf("%d audit rows", n)
	}
}

// EE-131, Spec 7.3.1 row 19, Spec 8.4: enqueueRepoJobPublic with the
// static grants of an API key and the platform RBAC of the Authorizer
// (M3). repo:write or org:write on the repository passes; a static grant
// for one name, or a platform scope, gives 403 for a repository without a
// row (Spec 8.4 "List filters": the answer does not show whether a private
// repository exists), while a grant on * gives 404 repo-not-installed like
// the server API secret; a removed or disabled repository with a row gives
// 404 (Spec 7.3.2 rule 2, Spec 4.7.2); an Authorizer that the platform does
// not answer gives rbac-unavailable: 503 in strict mode, 500 in ee mode,
// each with Retry-After (Spec 7.2). The operation writes no audit row.
func TestEnqueueRepoJobPublicGrants(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/warren")
	_, gone := e.Repo(t, "coderpunch/gone")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, gone)
	_, off := e.Repo(t, "coderpunch/off")
	e.Exec(t, `UPDATE plumbline.repo SET enabled = false, disabled_reason = 'rule' WHERE id = $1`, off)
	key := func(grants ...auth.Grant) *auth.Principal {
		return &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:3f9c0a7e5d1b2c48", ActorKind: "api-key", Grants: grants}
	}
	handler := func(mode string, p *auth.Principal, az auth.Authorizer) http.Handler {
		o := testOptions(e.API, testConfig(mode))
		o.Authenticator = seamAuth{p: p}
		o.Authorizer = az
		return New(o)
	}
	path := func(repo string) string { return "/api/v1/repos/coderpunch/" + repo + "/-/jobs/run" }
	cases := []struct {
		name   string
		p      *auth.Principal
		repo   string
		status int
		code   string
	}{
		{"repo:write on the repository", key(auth.Grant{Scope: auth.ScopeRepoWrite, Org: "coderpunch", Repo: "warren"}), "warren", 0, ""},
		{"repo:read only", key(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "warren"}), "warren", 403, ""},
		{"org:read only", key(auth.Grant{Scope: auth.ScopeOrgRead, Org: "coderpunch"}), "warren", 403, ""},
		{"org:write on the organization", key(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "CoderPunch"}), "warren", 0, ""},
		{"grant of another organization", key(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "other"}), "warren", 403, ""},
		{"one-name grant, no row", key(auth.Grant{Scope: auth.ScopeRepoWrite, Org: "coderpunch", Repo: "none"}), "none", 403, ""},
		{"org grant, no row", key(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "coderpunch"}), "none", 403, ""},
		{"org:write on *, no row", key(auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any}), "none", 404, "repo-not-installed"},
		{"repo:write on */*, no row", key(auth.Grant{Scope: auth.ScopeRepoWrite, Org: auth.Any, Repo: auth.Any}), "none", 404,
			"repo-not-installed"},
		{"one-name grant, removed row", key(auth.Grant{Scope: auth.ScopeRepoWrite, Org: "coderpunch", Repo: "gone"}), "gone", 404,
			"repo-not-installed"},
		{"one-name grant, disabled row", key(auth.Grant{Scope: auth.ScopeRepoWrite, Org: "coderpunch", Repo: "off"}), "off", 404,
			"repo-not-installed"},
	}
	for _, mode := range []string{"strict", "ee"} {
		for _, tc := range cases {
			w := do(handler(mode, tc.p, nil), "POST", path(tc.repo), "", "Bearer x")
			// status 0: the enqueue runs (201 inserted, then 200 unchanged).
			if tc.status >= 400 {
				wantError(t, w, tc.status, tc.code)
			} else if w.Code != http.StatusCreated && w.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", mode, tc.name, w.Code, w.Body.String())
			}
		}
	}
	// The secret: 404 for an unknown, a removed and a disabled repository.
	for _, h := range e.handlers() {
		for _, repo := range []string{"none", "gone", "off"} {
			wantError(t, do(h, "POST", path(repo), "", authBearer), 404, "repo-not-installed")
		}
	}

	// Platform RBAC through the Authorizer (Spec 8.4): the scope comes from
	// the platform, so a repository without a row gives 403.
	gh := auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 42, Login: "octo"}, "ghp_test", false, nil)
	var asked []auth.Requirement
	platform := checkAuthz{check: func(p *auth.Principal, req auth.Requirement) error {
		asked = append(asked, req)
		if p != gh || req.System || !slices.Contains(req.AnyOf, auth.ScopeRepoWrite) || !slices.Contains(req.AnyOf, auth.ScopeOrgWrite) {
			return auth.ErrForbidden
		}
		if req.Repo == "denied" {
			return auth.ErrForbidden
		}
		return nil
	}}
	if w := do(handler("strict", gh, platform), "POST", path("warren"), "", "Bearer ghp_test"); w.Code != 200 {
		t.Fatalf("platform repo:write: %d %s", w.Code, w.Body.String())
	}
	if len(asked) != 1 || asked[0].Org != "coderpunch" || asked[0].Repo != "warren" {
		t.Fatalf("requirements %+v", asked)
	}
	wantError(t, do(handler("strict", gh, platform), "POST", path("denied"), "", "Bearer ghp_test"), 403, "")
	wantError(t, do(handler("ee", gh, platform), "POST", path("none"), "", "Bearer ghp_test"), 403, "")
	unavailable := checkAuthz{check: func(*auth.Principal, auth.Requirement) error {
		return &auth.UnavailableError{RetryAfter: 30 * time.Second}
	}}
	for mode, status := range map[string]int{"strict": 503, "ee": 500} {
		w := do(handler(mode, gh, unavailable), "POST", path("warren"), "", "Bearer ghp_test")
		b := wantError(t, w, status, "rbac-unavailable")
		if w.Header().Get("Retry-After") != "30" || b.Reason != http.StatusText(status) {
			t.Fatalf("%s: Retry-After %q, body %+v", mode, w.Header().Get("Retry-After"), b)
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log`); n != 0 {
		t.Fatalf("%d audit rows; row 19 needs only RBAC scopes", n)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job WHERE repo_id = ANY($1)`, []int64{gone, off}); n != 0 {
		t.Fatal("an enqueue reached a removed or disabled repository")
	}
}

// branchList is a JSON list of n distinct branch names.
func branchList(n int) string {
	items := make([]string, n)
	for i := range items {
		items[i] = fmt.Sprintf(`"renovate/b-%03d"`, i)
	}
	return "[" + strings.Join(items, ",") + "]"
}

// fixture jobs of the queue, status and detail tests.
func (e *env) pendingJob(t *testing.T, repoID int64, prio int, added time.Time) uuid.UUID {
	t.Helper()
	id := uuid.New()
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority, added_at, order_at, not_before)
VALUES ($1, $2, 'schedule-hot', $3, $4, $4, $4)`, id, repoID, prio, added)
	return id
}

// EE-121, Spec 7.3.2 getJobQueue: running then pending, the Job fields,
// queueName (effective for pending, at dequeue for active), plumblinePool,
// 100 jobs together and the cursor pages (Spec 7.2).
func TestGetJobQueue(t *testing.T) {
	e := newEnv(t)
	active := e.ActiveJob(t, "coderpunch/active")
	_, assigned := e.Repo(t, "coderpunch/assigned")
	e.Exec(t, `INSERT INTO plumbline.worker_queue (name) VALUES ('canary')`)
	e.Exec(t, `INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ('repo', 'coderpunch/assigned', 'canary')`)
	base := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	high := e.pendingJob(t, assigned, 130, base.Add(time.Hour))
	for i := range 104 {
		_, r := e.Repo(t, "bulk/r"+strings.Repeat("x", i%3)+uuid.NewString()[:8])
		e.pendingJob(t, r, 10, base.Add(time.Duration(i)*time.Second))
	}

	type page struct {
		Running []map[string]any `json:"running"`
		Pending []map[string]any `json:"pending"`
	}
	w := do(e.strict, "GET", "/system/v1/jobs/queue", "", authBearer)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	p := decode[page](t, w)
	if len(p.Running)+len(p.Pending) != 100 || len(p.Running) != 1 {
		t.Fatalf("%d running, %d pending", len(p.Running), len(p.Pending))
	}
	r := p.Running[0]
	if r["jobId"] != active.ID.String() || r["queueName"] != "main" || r["plumblinePool"] != "default" ||
		r["repository"] != "coderpunch/active" || r["organizationName"] != "coderpunch" || r["attempts"] != 1.0 ||
		r["startedAt"] != "2026-11-28T10:30:00.000Z" {
		t.Fatalf("running job %v", r)
	}
	if v, has := r["plumblineOutcome"]; !has || v != nil {
		t.Fatalf("plumblineOutcome of an active job: %v", r)
	}
	first := p.Pending[0]
	if first["jobId"] != high.String() || first["queueName"] != "canary" || first["plumblinePool"] != nil {
		t.Fatalf("first pending %v", first)
	}
	if _, has := first["startedAt"]; has {
		t.Fatalf("a pending job has startedAt: %v", first)
	}
	cur := w.Header().Get("x-next-cursor")
	if cur == "" || !strings.HasPrefix(w.Header().Get("Link"), "</system/v1/jobs/queue?cursor=") {
		t.Fatalf("no next page: %v", w.Header())
	}
	w = do(e.ee, "GET", "/system/v1/jobs/queue?cursor="+cur, "", authPlain)
	p2 := decode[page](t, w)
	if w.Code != 200 || len(p2.Running) != 0 || len(p2.Pending) != 6 || w.Header().Get("Link") != "" ||
		w.Header().Get("x-next-cursor") != "" {
		t.Fatalf("page 2: %d %d %d %v", w.Code, len(p2.Running), len(p2.Pending), w.Header())
	}
	seen := map[any]bool{}
	for _, j := range append(p.Pending, p2.Pending...) {
		if seen[j["jobId"]] {
			t.Fatalf("job %v twice", j["jobId"])
		}
		seen[j["jobId"]] = true
	}
	if len(seen) != 105 {
		t.Fatalf("%d pending jobs over the pages", len(seen))
	}
	wantError(t, do(e.strict, "GET", "/system/v1/jobs/queue?cursor=bogus", "", authBearer), 400, "invalid-cursor")
	other := EncodeCursor("getTaskQueue", "", []string{"0", "2026-11-28T09:00:00Z", "x"})
	wantError(t, do(e.strict, "GET", "/system/v1/jobs/queue?cursor="+other, "", authBearer), 400, "invalid-cursor")
	if w := do(e.strict, "GET", "/system/v1/jobs/queue", "", ""); w.Code != 401 {
		t.Fatalf("no auth %d", w.Code)
	}
}

// Spec 7.3.2 getJobQueue ("in the claim order of Section 4.9") and Spec
// 4.9.4 step 4: the age of a pending entry is order_at, not added_at. A
// follow-up entry whose order_at moved to the end of the run of its
// repository (finalize, Spec 3.3.7) sorts after a younger entry of the same
// priority, also across a cursor boundary (Spec 7.2 keyset). addedAt stays
// the real enqueue time.
func TestGetJobQueueOrderAt(t *testing.T) {
	e := newEnv(t)
	base := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	t1, t2, t3 := base.Add(time.Hour), base.Add(2*time.Hour), base.Add(3*time.Hour)
	// 99 older entries fill the first page up to the entry of B.
	for i := range queuePageSize - 1 {
		_, r := e.Repo(t, "fill/r"+uuid.NewString()[:8])
		e.pendingJob(t, r, 50, base.Add(time.Duration(i)*time.Second))
	}
	_, repoA := e.Repo(t, "coderpunch/a")
	_, repoB := e.Repo(t, "coderpunch/b")
	a := e.pendingJob(t, repoA, 50, t1)
	b := e.pendingJob(t, repoB, 50, t2)
	// The run of A ended at t3: finalize moved order_at of its follow-up entry.
	e.Exec(t, `UPDATE plumbline.job SET order_at = $2 WHERE id = $1`, a, t3)

	type page struct {
		Running []map[string]any `json:"running"`
		Pending []map[string]any `json:"pending"`
	}
	for mode, h := range e.handlers() {
		w := do(h, "GET", "/system/v1/jobs/queue", "", authBearer)
		p := decode[page](t, w)
		if w.Code != 200 || len(p.Running) != 0 || len(p.Pending) != queuePageSize {
			t.Fatalf("%s page 1: %d, %d running, %d pending", mode, w.Code, len(p.Running), len(p.Pending))
		}
		if last := p.Pending[queuePageSize-1]; last["jobId"] != b.String() {
			t.Fatalf("%s: the last entry of page 1 is %v, want B %s (order_at t2 < t3)", mode, last["jobId"], b)
		}
		cur := w.Header().Get("x-next-cursor")
		if cur == "" {
			t.Fatalf("%s: no next page", mode)
		}
		w = do(h, "GET", "/system/v1/jobs/queue?cursor="+cur, "", authBearer)
		p2 := decode[page](t, w)
		if w.Code != 200 || len(p2.Pending) != 1 || p2.Pending[0]["jobId"] != a.String() || w.Header().Get("x-next-cursor") != "" {
			t.Fatalf("%s page 2: %d %v", mode, w.Code, p2.Pending)
		}
		if got := p2.Pending[0]["addedAt"]; got != FormatTime(t1) {
			t.Fatalf("%s: addedAt of A %v, want the enqueue time %s", mode, got, FormatTime(t1))
		}
	}
}

// EE-120, Spec 7.3.2 and Spec 4.10.4 getTaskQueue: the Task fields, the id
// as a string (EE-096), the organization of an external task, the claim
// order, 100 items and the cursor pages.
func TestGetTaskQueue(t *testing.T) {
	e := newEnv(t)
	orgID, _ := e.Repo(t, "coderpunch/h3xinfra")
	e.Exec(t, `INSERT INTO plumbline.task (executor, type, action, reason, priority, org_id, repositories, dedup_key)
VALUES ('controller', 'external', 'app-sync', 'webhook', 80, $1, '{coderpunch/h3xinfra}', 'app-sync:1')`, orgID)
	// Spec 4.10.4, OA TaskExternal (OA:L2795-L2808): an external app-sync
	// task of a new installation has no org row yet (Spec 4.2.2).
	e.Exec(t, `INSERT INTO plumbline.task (executor, type, action, reason, priority, repositories, dedup_key, payload)
VALUES ('controller', 'external', 'app-sync', 'webhook', 70, '{}', 'app-sync:2', '{"installationId":2,"fromWebhook":true}')`)
	e.Exec(t, `INSERT INTO plumbline.task (executor, type, action, reason, priority, added_at)
SELECT 'api', 'internal', 'log-expire', 'cron', 10, now() - make_interval(secs => g) FROM generate_series(1, 101) g`)
	type page []map[string]any
	w := do(e.strict, "GET", "/system/v1/tasks/queue", "", authBearer)
	p := decode[page](t, w)
	if w.Code != 200 || len(p) != 100 {
		t.Fatalf("%d, %d items", w.Code, len(p))
	}
	ext := p[0]
	if _, ok := ext["id"].(string); !ok || ext["action"] != "app-sync" || ext["type"] != "external" ||
		ext["organizationName"] != "coderpunch" || ext["installationId"] == nil || ext["suspended"] != false ||
		ext["attempts"] != 0.0 || ext["reason"] != "webhook" {
		t.Fatalf("external task %v", ext)
	}
	if repos, _ := ext["repositories"].([]any); len(repos) != 1 {
		t.Fatalf("repositories %v", ext["repositories"])
	}
	// Design choice of Spec 4.10.4 (no org row): the view shows the task
	// as internal, as TaskInternal allows a task without an organization.
	noOrg := p[1]
	if _, has := noOrg["organizationName"]; has || noOrg["type"] != "internal" || noOrg["action"] != "app-sync" {
		t.Fatalf("external task without an org row %v", noOrg)
	}
	in := p[2]
	if _, has := in["organizationName"]; has || in["type"] != "internal" {
		t.Fatalf("internal task %v", in)
	}
	if repos, ok := in["repositories"].([]any); !ok || len(repos) != 0 {
		t.Fatalf("internal repositories %v", in["repositories"])
	}
	cur := w.Header().Get("x-next-cursor")
	w = do(e.ee, "GET", "/system/v1/tasks/queue?cursor="+cur, "", authBearer)
	p2 := decode[page](t, w)
	if w.Code != 200 || len(p2) != 3 || w.Header().Get("Link") != "" {
		t.Fatalf("page 2: %d %d", w.Code, len(p2))
	}
	seen := map[any]bool{}
	for _, it := range append(p, p2...) {
		seen[it["id"]] = true
	}
	if len(seen) != 103 {
		t.Fatalf("%d tasks over the pages", len(seen))
	}
	wantError(t, do(e.strict, "GET", "/system/v1/tasks/queue?cursor="+EncodeCursor("getTaskQueue", "", []string{"x", "y", "z"}), "", authBearer),
		400, "invalid-cursor")
}

// EE-119, U-20, Spec 7.3.8 getStatus: the field rules and the extension
// field build.
func TestGetStatus(t *testing.T) {
	e := newEnv(t)
	active := e.ActiveJob(t, "coderpunch/active")
	done := e.ActiveJob(t, "coderpunch/done")
	e.Finish(t, done, time.Minute)
	e.Exec(t, `UPDATE plumbline.job_history SET outcome = 'cli-error', termination = 'cli-error', error_name = 'cli-error',
  queue_at_dequeue = 'main', started_at = now() - interval '2 minutes' WHERE id = $1`, done.ID)
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, artifact_errors) VALUES ($1, 1, $2, '{"a":[{"fileName":"x"}]}')`,
		done.ID, done.RepoID)
	old := e.ActiveJob(t, "coderpunch/old")
	e.Finish(t, old, 3*time.Hour) // before bootTime: not processed
	_, pend := e.Repo(t, "coderpunch/pending")
	e.pendingJob(t, pend, 10, time.Now())
	_, gone := e.Repo(t, "coderpunch/gone")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, gone)
	e.Exec(t, `UPDATE plumbline.platform SET last_valid_webhook_at = '2026-11-28T10:11:42.007Z'`)
	e.Exec(t, `INSERT INTO plumbline.scheduler_state (name, cron, last_scheduling) VALUES
  ('schedule-hot', '5 * * * *', '2026-11-28T10:05:00Z'), ('app-sync', '0 */4 * * *', NULL)`)

	for mode, h := range e.handlers() {
		w := do(h, "GET", "/system/v1/status", "", authBearer)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", mode, w.Code, w.Body.String())
		}
		var st map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		get := func(path string) any {
			var v any = st
			for _, k := range strings.Split(path, ".") {
				v = v.(map[string]any)[k]
			}
			return v
		}
		want := map[string]any{
			"bootTime":                                   FormatTime(e.boot),
			"platform":                                   "github",
			"endpoint":                                   "https://api.github.com/",
			"app.repositoryCount":                        4.0,
			"app.organizationCount":                      1.0,
			"scheduler.hotJobs.cron":                     "5 * * * *",
			"scheduler.hotJobs.lastScheduling":           "2026-11-28T10:05:00.000Z",
			"scheduler.sync.cron":                        "0 */4 * * *",
			"scheduler.sync.lastScheduling":              nil,
			"scheduler.allJobs.cron":                     "30 0 1 * *",
			"scheduler.allJobs.lastScheduling":           nil,
			"webhooks.lastValidWebhookReceived":          "2026-11-28T10:11:42.007Z",
			"jobs.history.processed":                     1.0,
			"jobs.queue.size":                            1.0,
			"jobs.history.lastFinished.jobId":            done.ID.String(),
			"jobs.history.lastFinished.status":           "cli-error",
			"jobs.history.lastFinished.plumblineOutcome": "cli-error",
			"jobs.history.lastFinished.err.name":         "cli-error",
			"jobs.history.lastFinished.queueName":        "main",
			"renovateVersion":                            "45.3.2",
			"build.version":                              testVersion,
			"build.commit":                               "0123abc",
			"build.renovateVersion":                      "45.3.2",
			"build.jobImageDigest":                       testDigest,
		}
		for k, v := range want {
			if got := get(k); got != v {
				t.Errorf("%s: %s = %v, want %v", mode, k, got, v)
			}
		}
		if lf := get("jobs.history.lastFinished").(map[string]any); lf["artifactErrors"] == nil || lf["finishedAt"] == nil {
			t.Errorf("%s: lastFinished %v", mode, lf)
		}
		if lic, ok := st["license"].(map[string]any); !ok || len(lic) != 0 {
			t.Errorf("%s: license %v", mode, st["license"])
		}
		inProg := get("jobs.queue.inProgress").([]any)
		if len(inProg) != 1 || inProg[0].(map[string]any)["jobId"] != active.ID.String() {
			t.Errorf("%s: inProgress %v", mode, inProg)
		}
		for _, k := range []string{"jobs.history.lastEnqueueDate", "jobs.history.lastDispatchDate"} {
			if s, _ := get(k).(string); !strings.HasSuffix(s, "Z") || len(s) != len(TimeFormat) {
				t.Errorf("%s: %s = %v", mode, k, get(k))
			}
		}
	}
	if w := do(e.strict, "GET", "/system/v1/status", "", authBad); w.Code != 401 {
		t.Fatalf("bad secret %d", w.Code)
	}
}

// Spec 7.3.8 on an empty database: no lastFinished, the counts 0, an empty
// inProgress list.
func TestGetStatusEmpty(t *testing.T) {
	e := newEnv(t)
	w := do(e.strict, "GET", "/system/v1/status", "", authBearer)
	body := w.Body.String()
	if w.Code != 200 || strings.Contains(body, "lastFinished") || !strings.Contains(body, `"inProgress":[]`) ||
		!strings.Contains(body, `"lastEnqueueDate":null`) || !strings.Contains(body, `"processed":0`) {
		t.Fatalf("%d %s", w.Code, body)
	}
}

// seamAuth is an Authenticator of the M3 seam: one principal for any
// credential.
type seamAuth struct{ p *auth.Principal }

// AuthenticateUI implements auth.Authenticator (Spec 8.1): the REST tests
// send no UI request.
func (seamAuth) AuthenticateUI(context.Context, *http.Request) (*auth.Principal, *auth.Session, error) {
	return nil, nil, auth.ErrUnauthenticated
}

func (s seamAuth) AuthenticateAPI(_ context.Context, r *http.Request) (*auth.Principal, error) {
	if r.Header.Get("Authorization") == "" {
		return nil, auth.ErrUnauthenticated
	}
	return s.p, nil
}

// Spec 8.1, Spec 8.3, Spec 8.4 through the Authenticator seam: a principal
// without system gets 403 with an ErrorResponse on a System operation, and
// an operation of the audit catalogue writes the row denied; a repository
// grant passes the scoped operations; podName and nodeName are null for a
// caller without system (Spec 7.4).
func TestAuthenticatorSeam(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/h3xinfra")
	run := e.ActiveJob(t, "coderpunch/running")
	e.Exec(t, `UPDATE plumbline.job SET pod_name = 'plb-job-x', node_name = 'node-1' WHERE id = $1`, run.ID)
	key := &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:3f9c0a7e5d1b2c48", ActorKind: "api-key",
		Grants: []auth.Grant{{Scope: auth.ScopeRepoWrite, Org: "coderpunch", Repo: "h3xinfra"},
			{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "running"}}}
	o := testOptions(e.API, testConfig("strict"))
	o.Authenticator = seamAuth{p: key}
	h := New(o)

	b := wantError(t, do(h, "POST", "/system/v1/sync", "", "Bearer x"), 403, "")
	if b.Reason != "Forbidden" {
		t.Fatalf("403 body %+v", b)
	}
	wantError(t, do(h, "GET", "/system/v1/status", "", "Bearer x"), 403, "")
	rows := e.audits(t, "sync.request")
	if len(rows) != 1 || rows[0].Result != "denied" || rows[0].Actor != "api-key:3f9c0a7e5d1b2c48" ||
		rows[0].ActorKind != "api-key" || len(rows[0].Details) != 0 {
		t.Fatalf("audit %+v", rows)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task`); n != 0 {
		t.Fatal("a denied sync added a task")
	}

	if w := do(h, "POST", "/api/v1/repos/coderpunch/h3xinfra/-/jobs/run", "", "Bearer x"); w.Code != 201 {
		t.Fatalf("repo:write: %d %s", w.Code, w.Body.String())
	}
	wantError(t, do(h, "POST", "/api/v1/repos/coderpunch/running/-/jobs/run", "", "Bearer x"), 403, "")
	m := decode[map[string]any](t, do(h, "GET", "/plumbline/v1/jobs/"+run.ID.String(), "", "Bearer x"))
	if m["podName"] != nil || m["nodeName"] != nil || m["jobId"] != run.ID.String() {
		t.Fatalf("detail for a caller without system: %v", m)
	}
	wantError(t, do(h, "POST", "/plumbline/v1/jobs/"+run.ID.String()+"/cancel", "", "Bearer x"), 403, "")
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job_cancel`); n != 0 {
		t.Fatal("a cancel ran without repo:write")
	}
	// With the server secret the detail has the Pod.
	m = decode[map[string]any](t, do(e.strict, "GET", "/plumbline/v1/jobs/"+run.ID.String(), "", authBearer))
	if m["podName"] != "plb-job-x" || m["nodeName"] != "node-1" {
		t.Fatalf("detail for the secret: %v", m)
	}
}
