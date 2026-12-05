package restapi

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// storeLines stores lines as the stdout chunks of attempt 1 of the job,
// as the controller does (Spec 5.11).
func (e *env) storeLines(t *testing.T, jobID uuid.UUID, lines ...string) {
	t.Helper()
	cw, err := logstore.NewChunkWriter(logstore.ChunkWriterConfig{JobID: jobID, Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 11, 28, 10, 31, 0, 0, time.UTC)
	for i, l := range lines {
		cw.WriteLine(ts.Add(time.Duration(i)*time.Second), []byte(l))
	}
	c, ok := cw.Flush()
	if !ok {
		t.Fatal("no chunk")
	}
	for _, r := range c.Rows {
		e.Exec(t, `INSERT INTO plumbline.job_log_chunk (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time)
VALUES ($1, 1, $2, $3, $4, $5, $6, $7)`, jobID, r.Seq, r.Data, r.RawBytes, r.LineCount, r.FirstTime, r.LastTime)
	}
}

// logsNotFound is the LogsNotFound body (OA:L2846-L2856).
type logsNotFound struct {
	Message, JobID, LogLocation, PlumblineCode string
}

// EE-122, U-43, U-27, Spec 7.3.2 and Spec 7.3.4 downloadJobLogs: the JSON
// Lines as text/plain without change; latest needs repository; LogsNotFound
// with log not found, log expired and the codes; the 400 of the path.
func TestDownloadJobLogs(t *testing.T) {
	e := newEnv(t)
	lines := []string{`{"level":30,"msg":"Repository started"}`, `{"level":30,"msg":"Repository finished","result":"done"}`}

	running := e.ActiveJob(t, "coderpunch/live")
	e.storeLines(t, running.ID, lines[0])

	done := e.ActiveJob(t, "coderpunch/h3xinfra")
	e.storeLines(t, done.ID, lines...)
	e.Finish(t, done, time.Minute)
	older := e.ActiveJob(t, "coderpunch/h3xinfra-old")
	e.Exec(t, `UPDATE plumbline.job SET repo_id = $1 WHERE id = $2`, done.RepoID, older.ID)
	e.Exec(t, `UPDATE plumbline.job_attempt SET repo_id = $1 WHERE job_id = $2`, done.RepoID, older.ID)
	e.Finish(t, older, time.Hour)

	nolog := e.ActiveJob(t, "coderpunch/nolog")
	e.Finish(t, nolog, time.Minute)
	expired := e.ActiveJob(t, "coderpunch/expired")
	e.Finish(t, expired, 400*24*time.Hour)

	for mode, h := range e.handlers() {
		for _, tc := range []struct {
			name, path string
			body       string
		}{
			{"finished", "/system/v1/jobs/logs/" + done.ID.String(), strings.Join(lines, "\n") + "\n"},
			{"active", "/system/v1/jobs/logs/" + running.ID.String(), lines[0] + "\n"},
			{"latest", "/system/v1/jobs/logs/latest?repository=CoderPunch/h3xinfra", strings.Join(lines, "\n") + "\n"},
			{"same repository", "/system/v1/jobs/logs/" + done.ID.String() + "?repository=coderpunch/h3xinfra", strings.Join(lines, "\n") + "\n"},
		} {
			w := do(h, "GET", tc.path, "", authBearer)
			if w.Code != 200 || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" || w.Body.String() != tc.body {
				t.Fatalf("%s %s: %d %q %q", mode, tc.name, w.Code, w.Header().Get("Content-Type"), w.Body.String())
			}
		}

		for _, tc := range []struct {
			name, path, jobID, msg, code string
			location                     bool
		}{
			{"unknown job", "/system/v1/jobs/logs/fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", "fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", "log not found", "job-not-found", false},
			{"no log", "/system/v1/jobs/logs/" + nolog.ID.String(), nolog.ID.String(), "log not found", "log-not-found", true},
			{"expired", "/system/v1/jobs/logs/" + expired.ID.String(), expired.ID.String(), "log expired", "log-expired", true},
			{"other repository", "/system/v1/jobs/logs/" + done.ID.String() + "?repository=coderpunch/nolog", done.ID.String(), "log not found", "job-not-found", false},
			// Spec 7.11: jobId has the schema JobId (uuid); no job gives the nil UUID.
			{"latest without a finished job", "/system/v1/jobs/logs/latest?repository=coderpunch/live", "00000000-0000-0000-0000-000000000000", "log not found", "log-not-found", false},
			// Spec 7.3.1 row 10, Spec 7.2: the only 404 of downloadJobLogs is
			// LogsNotFound (OA:L2198-L2203), also for an unknown repository.
			{"unknown repository with latest", "/system/v1/jobs/logs/latest?repository=coderpunch/none", "00000000-0000-0000-0000-000000000000", "log not found", "repo-not-installed", false},
			{"unknown repository with a UUID", "/system/v1/jobs/logs/" + done.ID.String() + "?repository=coderpunch/none", done.ID.String(), "log not found", "repo-not-installed", false},
			// Spec 7.3.4: a name that no row can have (Spec 3.2.4) is an
			// unknown repository too, not a 400 invalid-org-repo.
			{"malformed repository with latest", "/system/v1/jobs/logs/latest?repository=x", "00000000-0000-0000-0000-000000000000", "log not found", "repo-not-installed", false},
			{"malformed repository with a UUID", "/system/v1/jobs/logs/" + done.ID.String() + "?repository=a//b", done.ID.String(), "log not found", "repo-not-installed", false},
		} {
			w := do(h, "GET", tc.path, "", authPlain)
			if w.Code != 404 || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
				t.Fatalf("%s %s: %d %s", mode, tc.name, w.Code, w.Body.String())
			}
			b := decode[logsNotFound](t, w)
			if b.Message != tc.msg || b.JobID != tc.jobID || b.PlumblineCode != tc.code || (b.LogLocation != "") != tc.location {
				t.Fatalf("%s %s: %+v", mode, tc.name, b)
			}
			if tc.location && !strings.HasSuffix(b.LogLocation, ".log") {
				t.Fatalf("%s %s: logLocation %q", mode, tc.name, b.LogLocation)
			}
		}

		b := wantError(t, do(h, "GET", "/system/v1/jobs/logs/", "", authBearer), 400, "invalid-parameter")
		if b.Message != MessageNoJobID {
			t.Fatalf("%s: %q", mode, b.Message)
		}
		wantError(t, do(h, "GET", "/system/v1/jobs/logs", "", authBearer), 400, "invalid-parameter")
		wantError(t, do(h, "GET", "/system/v1/jobs/logs/latest", "", authBearer), 400, "latest-needs-repository")
		wantError(t, do(h, "GET", "/system/v1/jobs/logs/not-a-uuid", "", authBearer), 400, "invalid-parameter")
		// Spec 7.3.4: the path is checked before the repository.
		wantError(t, do(h, "GET", "/system/v1/jobs/logs/not-a-uuid?repository=coderpunch/none", "", authBearer), 400, "invalid-parameter")
		if w := do(h, "GET", "/system/v1/jobs/logs/"+done.ID.String(), "", authBad); w.Code != 401 || w.Body.Len() != 0 {
			t.Fatalf("%s: bad secret %d", mode, w.Code)
		}
	}
}

// requiredDetailFields are the required fields of JobDetail in
// api/plumbline-v1.yaml.
func requiredDetailFields(t *testing.T, schema string) []string {
	t.Helper()
	doc := loadOpenAPI(t)
	s := doc.Components.Schemas[schema]
	if len(s.Required) == 0 {
		t.Fatalf("schema %s has no required list", schema)
	}
	return s.Required
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func wantKeys(t *testing.T, what string, m map[string]any, want []string) {
	t.Helper()
	w := slices.Clone(want)
	sort.Strings(w)
	if got := keys(m); !slices.Equal(got, w) {
		t.Fatalf("%s: fields %v, want %v", what, got, w)
	}
}

// Spec 7.4 "Job detail": the null rules of a pending, a running and a
// finished job; each field is always present (CT-05 in part: the fields
// equal the required list of the contract file).
func TestJobDetail(t *testing.T) {
	e := newEnv(t)
	detailFields := requiredDetailFields(t, "JobDetail")
	attemptFields := requiredDetailFields(t, "JobAttempt")
	resultFields := requiredDetailFields(t, "JobResult")

	_, pendRepo := e.Repo(t, "coderpunch/pending")
	pend := e.pendingJob(t, pendRepo, 130, time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))

	run := e.ActiveJob(t, "coderpunch/running")
	e.Exec(t, `UPDATE plumbline.job SET pod_name = 'plb-job-x', node_name = 'node-1', image_digest = $2,
  renovate_version = '45.3.2', last_alive = now(), requested_by = 'server-secret', trigger_ref = 'delivery-1'
 WHERE id = $1`, run.ID, testDigest)
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, cli_status, disk_used_bytes, http_requests)
VALUES ($1, 1, $2, 'activated', 4096, '{"api.github.com": 12}')`, run.ID, run.RepoID)

	fin := e.ActiveJob(t, "coderpunch/finished")
	e.Exec(t, `UPDATE plumbline.job_attempt SET pod_name = 'plb-job-f', node_name = 'node-2', started_at = claimed_at,
  ended_at = claimed_at + interval '1 minute', outcome = 'cli-error', flags = '{logged-errors}', exit_code = 1
 WHERE job_id = $1`, fin.ID)
	e.Finish(t, fin, time.Minute)
	e.Exec(t, `UPDATE plumbline.job_history SET outcome = 'kernel-out-of-memory', termination = 'cli-error',
  flags = '{child-oom}', error_name = 'kernel-out-of-memory', repo_status_after = 'kernel-out-of-memory',
  duration_ms = 60000, peak_disk_bytes = 99, queue_at_dequeue = 'main', pool = 'default', retried_into = $2
 WHERE id = $1`, fin.ID, pend)

	for mode, h := range e.handlers() {
		get := func(id uuid.UUID) map[string]any {
			w := do(h, "GET", "/plumbline/v1/jobs/"+id.String(), "", authBearer)
			if w.Code != 200 {
				t.Fatalf("%s %s: %d %s", mode, id, w.Code, w.Body.String())
			}
			m := decode[map[string]any](t, w)
			wantKeys(t, mode+" detail", m, detailFields)
			for _, a := range m["attemptList"].([]any) {
				wantKeys(t, mode+" attempt", a.(map[string]any), attemptFields)
			}
			if r, ok := m["result"].(map[string]any); ok {
				wantKeys(t, mode+" result", r, resultFields)
			}
			return m
		}
		check := func(what string, m map[string]any, want map[string]any) {
			t.Helper()
			for k, v := range want {
				if got := m[k]; !equalJSON(got, v) {
					t.Errorf("%s %s: %s = %#v, want %#v", mode, what, k, got, v)
				}
			}
		}

		check("pending", get(pend), map[string]any{
			"state": "pending", "status": "pending", "plumblineOutcome": nil, "flags": []any{},
			"reason": "schedule-hot", "priority": 130.0, "checkedBranches": []any{}, "requestedBy": nil,
			"addedAt": "2026-11-28T09:00:00.000Z", "notBefore": "2026-11-28T09:00:00.000Z", "claimedAt": nil,
			"startedAt": nil, "completedAt": nil, "durationMs": nil, "attempts": 0.0, "queueName": "main",
			"pool": nil, "sizeClass": nil, "podName": nil, "nodeName": nil, "logLocation": nil,
			"cancelRequested": false, "result": nil, "attemptList": []any{}, "peakMemoryBytes": nil, "error": nil,
		})
		check("running", get(run.ID), map[string]any{
			"state": "running", "status": "running", "plumblineOutcome": nil, "flags": []any{},
			"pool": "default", "queueName": "main", "sizeClass": "m", "imageDigest": testDigest,
			"renovateVersion": "45.3.2", "podName": "plb-job-x", "nodeName": "node-1", "logLocation": run.LogKey,
			"requestedBy": "server-secret", "triggerRef": "delivery-1", "claimedAt": "2026-11-28T10:30:00.000Z",
			"startedAt": "2026-11-28T10:30:00.000Z", "peakDiskBytes": 4096.0, "repositoryStatusAfter": nil,
			"retriedInto": nil, "completedAt": nil,
		})
		r := get(run.ID)
		check("running result", r["result"].(map[string]any), map[string]any{
			"cliStatus": "activated", "cliResult": nil, "reportPresent": false, "diskUsedBytes": 4096.0,
			"httpRequests": map[string]any{"api.github.com": 12.0}, "contentCreated": nil,
		})
		check("finished", get(fin.ID), map[string]any{
			"state": "finished", "status": "cli-error", "plumblineOutcome": "kernel-out-of-memory",
			"flags": []any{"child-oom"}, "notBefore": nil, "durationMs": 60000.0, "peakDiskBytes": 99.0,
			"error":                 map[string]any{"name": "kernel-out-of-memory", "message": ""},
			"repositoryStatusAfter": "resource-limit", "retriedInto": pend.String(),
			"podName": "plb-job-f", "nodeName": "node-2", "queueName": "main", "result": nil,
		})
		f := get(fin.ID)
		a := f["attemptList"].([]any)[0].(map[string]any)
		check("finished attempt", a, map[string]any{
			"attempt": 1.0, "outcome": "cli-error", "flags": []any{"logged-errors"}, "exitCode": 1.0,
			"pool": "default", "queueName": "main", "logLocation": fin.LogKey, "podName": "plb-job-f",
		})
		if strings.Contains(do(h, "GET", "/plumbline/v1/jobs/"+run.ID.String(), "", authBearer).Body.String(), "valkey") {
			t.Fatalf("%s: the detail names valkey_user", mode)
		}

		wantError(t, do(h, "GET", "/plumbline/v1/jobs/fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", "", authBearer), 404, "job-not-found")
		wantError(t, do(h, "GET", "/plumbline/v1/jobs/nope", "", authBearer), 400, "invalid-parameter")
		if w := do(h, "GET", "/plumbline/v1/jobs/"+run.ID.String(), "", authBad); w.Code != 401 || w.Body.Len() != 0 {
			t.Fatalf("%s: bad secret %d", mode, w.Code)
		}
	}
}

// equalJSON compares decoded JSON values.
func equalJSON(a, b any) bool {
	switch av := a.(type) {
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for i := range av {
			if !equalJSON(av[i], bv[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok || len(av) != len(bv) {
			return false
		}
		for k := range av {
			if !equalJSON(av[k], bv[k]) {
				return false
			}
		}
		return true
	}
	return a == b
}

// Spec 7.4 "Cancel" and Spec 3.3.9: pending 200 (history row cancelled,
// purged), active 202 (job_cancel row, NOTIFY), finished 409 job-finished
// with the machine code in reason also in ee mode (the extension API is
// always strict, Spec 7.2), unknown 404 job-not-found.
func TestCancelJob(t *testing.T) {
	e := newEnv(t)
	_, pendRepo := e.Repo(t, "coderpunch/pending")
	run := e.ActiveJob(t, "coderpunch/running")
	fin := e.ActiveJob(t, "coderpunch/finished")
	e.Finish(t, fin, time.Minute)

	for mode, h := range e.handlers() {
		pend := e.pendingJob(t, pendRepo, 10, time.Now())
		w := do(h, "POST", "/plumbline/v1/jobs/"+pend.String()+"/cancel", "", authBearer)
		if w.Code != 200 || w.Body.String() != `{"jobId":"`+pend.String()+`","state":"cancelled"}`+"\n" {
			t.Fatalf("%s pending: %d %s", mode, w.Code, w.Body.String())
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.job_history WHERE id = $1 AND outcome = 'cancelled'
   AND termination = 'purged' AND requested_by = 'server-secret'`, pend); n != 1 {
			t.Fatalf("%s: history row %d", mode, n)
		}

		for range 2 {
			w = do(h, "POST", "/plumbline/v1/jobs/"+run.ID.String()+"/cancel", "", authPlain)
			if w.Code != 202 || w.Body.String() != `{"jobId":"`+run.ID.String()+`","state":"cancel-requested"}`+"\n" {
				t.Fatalf("%s active: %d %s", mode, w.Code, w.Body.String())
			}
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1 AND reason = 'user'
   AND requested_by = 'server-secret'`, run.ID); n != 1 {
			t.Fatalf("%s: %d cancel rows", mode, n)
		}

		b := wantError(t, do(h, "POST", "/plumbline/v1/jobs/"+fin.ID.String()+"/cancel", "", authBearer), 409, "job-finished")
		if b.Reason != "job-finished" {
			t.Fatalf("%s: 409 reason %q", mode, b.Reason)
		}
		wantError(t, do(h, "POST", "/plumbline/v1/jobs/"+uuid.NewString()+"/cancel", "", authBearer), 404, "job-not-found")
		if w := do(h, "POST", "/plumbline/v1/jobs/"+run.ID.String()+"/cancel", "", authBad); w.Code != 401 {
			t.Fatalf("%s: bad secret %d", mode, w.Code)
		}
	}
	// The detail shows the request.
	m := decode[map[string]any](t, do(e.strict, "GET", "/plumbline/v1/jobs/"+run.ID.String(), "", authBearer))
	if m["cancelRequested"] != true {
		t.Fatalf("cancelRequested %v", m["cancelRequested"])
	}
}

// finishingQueue is the queue of the handler with a finalize of the job
// between the state read of cancelJob and its cancel request: the race of
// a job in state finishing whose finalize commits first.
type finishingQueue struct {
	queue.Queue
	t   *testing.T
	env *env
	job logstoretest.Job
}

func (q finishingQueue) RequestCancel(ctx context.Context, id uuid.UUID, actor string) error {
	q.env.Finish(q.t, q.job, 0)
	return q.Queue.RequestCancel(ctx, id, actor)
}

// Spec 7.4 "Cancel" (a finished job gets 409 job-finished) and Spec 3.6
// (job_cancel rows are deleted at finalize): a cancel request for a job
// whose row is gone inserts no job_cancel row, and the handler then
// answers from the new state.
func TestCancelJobFinalizedDuringCancel(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// The queue alone: no row in plumbline.job, no request row.
	done := e.ActiveJob(t, "coderpunch/done")
	e.Finish(t, done, time.Minute)
	if err := queue.New(e.API, nil).RequestCancel(ctx, done.ID, "user:bob"); !errors.Is(err, queue.ErrNoJobRow) {
		t.Fatalf("RequestCancel of a finished job = %v, want ErrNoJobRow", err)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, done.ID); n != 0 {
		t.Fatalf("%d cancel rows for a finished job", n)
	}

	// The handler: the finalize commits between the read and the request.
	for _, mode := range []string{"strict", "ee"} {
		j := e.ActiveJob(t, "coderpunch/finishing-"+mode)
		e.Exec(t, `UPDATE plumbline.job SET state = 'finishing', finishing_at = now() WHERE id = $1`, j.ID)
		o := testOptions(e.API, testConfig(mode))
		o.Queue = finishingQueue{Queue: o.Queue, t: t, env: e, job: j}
		b := wantError(t, do(New(o), "POST", "/plumbline/v1/jobs/"+j.ID.String()+"/cancel", "", authBearer), 409, "job-finished")
		if b.Reason != "job-finished" {
			t.Fatalf("%s: 409 reason %q", mode, b.Reason)
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, j.ID); n != 0 {
			t.Fatalf("%s: %d cancel rows for a finalized job", mode, n)
		}
	}
}

// Spec 8.1 order: the switch comes before the authentication, also for a
// job that exists.
func TestExtensionSwitchOff(t *testing.T) {
	env := logstoretest.New(t)
	cfg := testConfig("strict")
	cfg.API.EnableExtension = false
	h := New(testOptions(env.API, cfg))
	j := env.ActiveJob(t, "coderpunch/h3xinfra")
	for _, p := range []string{"/plumbline/v1/jobs/" + j.ID.String(), "/plumbline/v1/jobs/" + j.ID.String() + "/cancel"} {
		method := "GET"
		if strings.HasSuffix(p, "cancel") {
			method = "POST"
		}
		wantError(t, do(h, method, p, "", authBearer), 404, "api-disabled")
	}
	if n := env.Int(t, `SELECT count(*) FROM plumbline.job_cancel`); n != 0 {
		t.Fatal("a cancel ran with the switch off")
	}
}

// Spec 8.4 "Plumbline operations" (ADR-037, M3 critic addition C-6) and
// Spec 8.1 order of the checks: with rbac.enabled false, a platform token
// (here an allowlist user, who has System) gets 403 on each scoped row of
// /plumbline/v1, before the handler reads the job or the repository: an
// unknown jobId, a malformed jobId and a known jobId all give 403, so the
// answer does not show which job IDs exist (M3 round 3 R3-AUTH-1).
func TestExtensionScopedRowsPlatformTokenRBACOff(t *testing.T) {
	e := newEnv(t)
	run := e.ActiveJob(t, "coderpunch/running")
	alice := auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 9, Login: "alice"}, "gho_x", true, nil)
	unknown := "00000000-0000-4000-8000-000000000000"
	for _, mode := range []string{"strict", "ee"} {
		h := e.as(mode, alice, nil, func(cfg *config.Config) { cfg.RBAC.Enabled = false })
		for _, tc := range []struct{ method, path string }{
			{"GET", "/plumbline/v1/jobs/" + unknown},
			{"POST", "/plumbline/v1/jobs/" + unknown + "/cancel"},
			{"GET", "/plumbline/v1/jobs/not-a-uuid"},
			{"GET", "/plumbline/v1/jobs/" + run.ID.String()},
			{"POST", "/plumbline/v1/jobs/" + run.ID.String() + "/cancel"},
			{"GET", "/plumbline/v1/repos/coderpunch/no-such-repo/-/post-run"},
			{"GET", "/plumbline/v1/repos/coderpunch/running/-/post-run"},
		} {
			if w := do(h, tc.method, tc.path, "", authBearer); w.Code != 403 {
				t.Fatalf("%s %s %s: %d %s, want 403", mode, tc.method, tc.path, w.Code, w.Body.String())
			}
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job_cancel`); n != 0 {
		t.Fatal("a cancel ran for a platform token with RBAC off")
	}
}
