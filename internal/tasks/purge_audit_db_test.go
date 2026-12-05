package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// Spec 8.3 jobs.purge, Spec 4.7.6, Spec 7.3.2: the hooks of the api role.
// AuditPurgeDone writes the one row ok with deleted, the actor and the
// actor kind of the request, in the purge transaction. AuditPurgeFailed
// writes the row failed only at the final failure of the task ("The task
// writes a failed row only at its final failure"): an attempt below the
// maximum writes no row, the last attempt writes one, and the purge rolls
// back. Runs as plumbline_api (Spec 3.2.12).
func TestPurgeAuditHooks(t *testing.T) {
	ctx := context.Background()
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	q := queue.New(api, nil)
	org := e.Org("default", "acme")
	repo := e.Repo(org, "acme/gone")
	if _, err := q.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonMainCommit), Priority: 1}); err != nil {
		t.Fatal(err)
	}
	e.Exec(`UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, repo)
	payload, _ := json.Marshal(Purge("api-key:0123456789abcdef").Payload)
	audit := func(result string) int64 {
		return e.Int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'jobs.purge' AND result = $1
   AND actor = 'api-key:0123456789abcdef' AND actor_kind = 'api-key' AND target IS NULL`, result)
	}

	// The attempts run through the runner: it calls the hook once the task
	// moved to task_history with failed (FinalFailer).
	tq := queue.NewTasks(api, nil)
	failing := PurgeHandler{Queue: q, DB: api, Failed: AuditPurgeFailed,
		Done: func(context.Context, pgx.Tx, PurgePayload, int64) error { return errors.New("insert refused") }}
	runAttempt := func(r *Runner) {
		t.Helper()
		e.Exec(`UPDATE plumbline.task SET not_before = now() WHERE action = 'purge'`)
		if ran, err := r.RunOnce(ctx, tq, nil); !ran || err != nil {
			t.Fatalf("RunOnce = %v, %v", ran, err)
		}
	}
	r := newRunner(t, model.ExecutorAPI, nil)
	if err := r.Register(model.TaskPurge, failing); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tq.Add(ctx, nil, Purge("api-key:0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= queue.TaskMaxAttempts; attempt++ {
		runAttempt(r)
		want := int64(0)
		if attempt == queue.TaskMaxAttempts {
			want = 1
		}
		if n := audit("failed"); n != want {
			t.Fatalf("attempt %d: %d failed rows, want %d", attempt, n, want)
		}
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.task_history WHERE action = 'purge' AND result = 'failed'`); n != 1 {
		t.Fatal("the purge task is not failed in task_history")
	}
	if r := e.Int(`SELECT (details = '{}'::jsonb)::int FROM plumbline.audit_log WHERE action = 'jobs.purge'`); r != 1 {
		t.Fatal("the failed row has details other than {}")
	}
	// MaxAttempts of the runner moves the final attempt.
	early, err := New(Config{Executor: model.ExecutorAPI, Holder: "pod/0123456789abcdef", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := early.Register(model.TaskPurge, failing); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tq.Add(ctx, nil, Purge("api-key:0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	if runAttempt(early); audit("failed") != 2 {
		t.Fatalf("MaxAttempts 1: %d failed rows", audit("failed"))
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1 AND state = 'pending'`, repo); n != 1 {
		t.Fatal("a failed purge moved the entry")
	}

	ok := PurgeHandler{Queue: q, DB: api, Done: AuditPurgeDone, Failed: AuditPurgeFailed}
	if err := ok.Handle(ctx, Run{Task: &queue.Task{Payload: payload, Attempts: queue.TaskMaxAttempts}}); err != nil {
		t.Fatal(err)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'jobs.purge' AND result = 'ok'
   AND actor = 'api-key:0123456789abcdef' AND actor_kind = 'api-key' AND details = '{"deleted": 1}'::jsonb`); n != 1 {
		t.Fatal("no ok row with deleted 1")
	}
	if audit("failed") != 2 {
		t.Fatal("a successful purge wrote a failed row")
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job_history WHERE repo_id = $1 AND outcome = 'purged'`, repo); n != 1 {
		t.Fatal("the entry is not purged")
	}

	// A payload without a requester: the actor system:purge, kind system.
	empty, _ := json.Marshal(PurgePayload{})
	if err := ok.Handle(ctx, Run{Task: &queue.Task{Payload: empty, Attempts: 1}}); err != nil {
		t.Fatal(err)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'jobs.purge' AND result = 'ok'
   AND actor = 'system:purge' AND actor_kind = 'system' AND details = '{"deleted": 0}'::jsonb`); n != 1 {
		t.Fatal("no ok row of the system actor")
	}
}

// TestPurgeLeaseExpiredFinalFailure: Spec 8.3 jobs.purge ("The task writes a
// `failed` row only at its final failure") with Spec 4.10.3 (final failure,
// lease expiry). A purge task whose worker dies on each attempt (the lease
// expires without a result) is claimed a fourth time: the runner moves it to
// task_history with failed without running the purge, and the requester of
// the answered request gets exactly one jobs.purge row failed with the actor
// and the actor kind of the payload. Runs as plumbline_api (Spec 3.2.12).
func TestPurgeLeaseExpiredFinalFailure(t *testing.T) {
	ctx := context.Background()
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	tq := queue.NewTasks(api, nil)
	id, added, err := tq.Add(ctx, nil, Purge("api-key:0123456789abcdef"))
	if err != nil || !added {
		t.Fatalf("Add = %q, %v, %v", id, added, err)
	}
	for i := 1; i <= queue.TaskMaxAttempts; i++ {
		got, err := tq.Claim(ctx, string(model.ExecutorAPI), "dead/0123456789abcde"+string(rune('0'+i)), time.Minute)
		if err != nil || got == nil || got.ID != id || got.Attempts != i {
			t.Fatalf("claim %d = %+v, %v", i, got, err)
		}
		e.Exec(`UPDATE plumbline.task SET lease_until = now() - interval '1 second' WHERE id = $1`, id)
	}

	r := newRunner(t, model.ExecutorAPI, nil)
	if err := r.Register(model.TaskPurge, PurgeHandler{Queue: queue.New(api, nil), DB: api,
		Done: AuditPurgeDone, Failed: AuditPurgeFailed}); err != nil {
		t.Fatal(err)
	}
	if ran, err := r.RunOnce(ctx, tq, nil); !ran || err != nil {
		t.Fatalf("RunOnce = %v, %v", ran, err)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.task_history WHERE id = $1 AND result = 'failed'`, id); n != 1 {
		t.Fatal("the purge task is not failed in task_history")
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'jobs.purge'`); n != 1 {
		t.Fatalf("%d jobs.purge rows, want 1", n)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'jobs.purge' AND result = 'failed'
   AND actor = 'api-key:0123456789abcdef' AND actor_kind = 'api-key' AND target IS NULL AND details = '{}'::jsonb`); n != 1 {
		t.Fatal("no jobs.purge failed row of the requester")
	}
}
