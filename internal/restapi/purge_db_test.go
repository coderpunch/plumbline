package restapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// IT-04 purge part (Spec 13.2; FR-QUEUE-007), EE-115, Spec 7.3.2
// purgeFailedJobs, Spec 4.7.6 (U-17), Spec 8.3 jobs.purge: the API inserts
// one task purge with executor api, a second request merges into the
// waiting task (dedup key), both answer 200 with the OA message, and the
// API writes no ok row. The api task runner then moves the pending entries
// of a removed repository, a disabled repository, a suspended organization
// and an organization that is not enabled into job_history with outcome
// purged; an active job of a removed repository and a pending entry of an
// installed repository stay. The task writes one jobs.purge row ok with
// deleted, the actor and the actor kind of the request, in the purge
// transaction.
func TestPurgeFailedJobs(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	_, removed := e.Repo(t, "coderpunch/removed")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, removed)
	_, disabled := e.Repo(t, "coderpunch/disabled")
	e.Exec(t, `UPDATE plumbline.repo SET enabled = false, disabled_reason = 'archived' WHERE id = $1`, disabled)
	susp, suspRepo := e.Repo(t, "susp/repo")
	e.Exec(t, `UPDATE plumbline.org SET suspended = true WHERE id = $1`, susp)
	off, offRepo := e.Repo(t, "off/repo")
	e.Exec(t, `UPDATE plumbline.org SET enabled = false WHERE id = $1`, off)
	_, keep := e.Repo(t, "coderpunch/keep")
	for _, r := range []int64{removed, disabled, suspRepo, offRepo, keep} {
		e.pendingJob(t, r, 10, now)
	}
	active := e.ActiveJob(t, "gone/active")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, active.RepoID)

	for mode, h := range e.handlers() {
		w := do(h, "POST", "/system/v1/jobs/purge", "", authBearer)
		if w.Code != http.StatusOK || w.Body.String() != `{"message":"purge failed jobs task successfully enqueued"}`+"\n" {
			t.Fatalf("%s: %d %s", mode, w.Code, w.Body.String())
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task WHERE action = 'purge' AND executor = 'api'
   AND type = 'internal' AND reason = 'api-request' AND dedup_key = 'purge'`); n != 1 {
		t.Fatalf("%d purge tasks, want 1", n)
	}
	// The payload holds only requestedBy, so the api binary of the release
	// before reads it (Spec 3.7.5 step 4, Spec 10.7.2); the task derives the
	// actor kind (tasks.purgeActor).
	var payload tasks.PurgePayload
	var raw []byte
	if err := e.Admin.QueryRow(context.Background(), `SELECT payload FROM plumbline.task WHERE action = 'purge'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload != (tasks.PurgePayload{RequestedBy: "server-secret"}) {
		t.Fatalf("payload %s: %v", raw, err)
	}
	if rows := e.audits(t, "jobs.purge"); len(rows) != 0 {
		t.Fatalf("the API wrote %d jobs.purge rows; only the task writes ok", len(rows))
	}

	r, err := tasks.New(tasks.Config{Executor: model.ExecutorAPI, Holder: "api-test",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Register(model.TaskPurge, tasks.PurgeHandler{Queue: queue.New(e.API, nil), DB: e.API,
		Done: tasks.AuditPurgeDone, Failed: tasks.AuditPurgeFailed}); err != nil {
		t.Fatal(err)
	}
	if ran, err := r.RunOnce(context.Background(), queue.NewTasks(e.API, nil), nil); !ran || err != nil {
		t.Fatalf("run: %v %v", ran, err)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task_history WHERE action = 'purge' AND result = 'success'`); n != 1 {
		t.Fatal("the purge task did not succeed")
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job_history WHERE outcome = 'purged' AND repo_id = ANY($1)
   AND requested_by = 'server-secret'`, []int64{removed, disabled, suspRepo, offRepo}); n != 4 {
		t.Fatalf("%d purged history rows, want 4", n)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job WHERE state = 'pending' AND repo_id = $1`, keep); n != 1 {
		t.Fatal("the purge moved the entry of an installed repository")
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job WHERE id = $1 AND state = 'running'`, active.ID); n != 1 {
		t.Fatal("the purge touched an active job")
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.job_history WHERE id = $1`, active.ID); n != 0 {
		t.Fatal("the purge wrote a history row for an active job")
	}
	rows := e.audits(t, "jobs.purge")
	if len(rows) != 1 {
		t.Fatalf("%d jobs.purge rows, want 1", len(rows))
	}
	if a := rows[0]; a.Result != "ok" || a.Actor != "server-secret" || a.ActorKind != "server-secret" || a.Target != nil ||
		a.Details["deleted"] != float64(4) || len(a.Details) != 1 {
		t.Fatalf("jobs.purge row %+v", a)
	}
}

// Spec 8.3 jobs.purge: the API writes the rows denied (403 of a principal
// without system) and failed (an error at the call, with the code) and adds
// no task then; the payload keeps the actor and the actor kind of an API
// key.
func TestPurgeFailedJobsAuditAtCall(t *testing.T) {
	e := newEnv(t)
	key := &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:3f9c0a7e5d1b2c48", ActorKind: "api-key",
		Grants: []auth.Grant{{Scope: auth.ScopeOrgWrite, Org: auth.Any}}}
	o := testOptions(e.API, testConfig("strict"))
	o.Authenticator = seamAuth{p: key}
	h := New(o)
	wantError(t, do(h, "POST", "/system/v1/jobs/purge", "", "Bearer x"), 403, "")
	w := sendBody(e.strict, "POST", "/system/v1/jobs/purge", specBodyLimit+1, false)
	wantError(t, w, 400, "body-too-large")
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task`); n != 0 {
		t.Fatalf("%d tasks after refused purges", n)
	}
	rows := e.audits(t, "jobs.purge")
	if len(rows) != 2 || rows[0].Result != "denied" || rows[0].Actor != "api-key:3f9c0a7e5d1b2c48" ||
		rows[0].ActorKind != "api-key" || len(rows[0].Details) != 0 || rows[0].Target != nil ||
		rows[1].Result != "failed" || rows[1].Details["code"] != "body-too-large" || rows[1].Actor != "server-secret" {
		t.Fatalf("audit rows %+v", rows)
	}

	sysKey := &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:0123456789abcdef", ActorKind: "api-key", System: true}
	o.Authenticator = seamAuth{p: sysKey}
	if w := do(New(o), "POST", "/system/v1/jobs/purge", "", "Bearer x"); w.Code != http.StatusOK {
		t.Fatalf("system key: %d %s", w.Code, w.Body.String())
	}
	var raw []byte
	if err := e.Admin.QueryRow(context.Background(), `SELECT payload FROM plumbline.task WHERE action = 'purge'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	// Only requestedBy: the api binary of the release before decodes the
	// payload strictly (Spec 3.7.5 step 4, Spec 10.7.2).
	if string(raw) != `{"requestedBy": "api-key:0123456789abcdef"}` {
		t.Fatalf("payload %s", raw)
	}
}
