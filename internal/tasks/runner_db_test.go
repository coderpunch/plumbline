package tasks

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// TestRunnerOnPostgres: the runner against queue.PGTasks as the role
// controller (IT-04 task queue, Spec 4.10.1 to Spec 4.10.3): the dedup keys
// of Spec 4.10.2 fold equal inserts, a failure retries with a later
// not_before, success writes task_history, and a fence of an old epoch
// claims nothing.
func TestRunnerOnPostgres(t *testing.T) {
	ctx := context.Background()
	e := queuetest.New(t)
	pool := e.Pool(dbtest.RoleController)
	fencer := leader.PoolFencer{Pool: pool}
	q := queue.NewTasks(pool, fencer)
	fence := e.Lease(pool, leader.LeaseController)

	id1, added, err := q.Add(ctx, nil, WebhookAppSync(42, nil))
	if err != nil || !added {
		t.Fatalf("Add = %q, %v, %v", id1, added, err)
	}
	id2, added, err := q.Add(ctx, nil, WebhookAppSync(42, nil))
	if err != nil || added || id2 != id1 {
		t.Fatalf("second Add with app-sync:42 = %q, %v, %v; want the first task", id2, added, err)
	}
	if _, added, err := q.Add(ctx, nil, AppSync(model.TaskReasonCron, AppSyncPayload{}, nil)); err != nil || !added {
		t.Fatalf("app-sync:all must not fold into app-sync:42: %v %v", added, err)
	}
	var typ, key, reason string
	var prio int
	e.Scan(`SELECT type, dedup_key, reason, priority FROM plumbline.task WHERE id = $1`, []any{id1}, &typ, &key, &reason, &prio)
	if typ != "external" || key != "app-sync:42" || reason != "webhook" || prio != 80 {
		t.Errorf("webhook app-sync row: %s %s %s %d", typ, key, reason, prio)
	}

	r, err := New(Config{Executor: model.ExecutorController, Holder: fence.Holder})
	if err != nil {
		t.Fatal(err)
	}
	fails := 0
	_ = r.Register(model.TaskAppSync, HandlerFunc(func(_ context.Context, run Run) error {
		var p AppSyncPayload
		if err := Decode(run.Task.Payload, &p); err != nil {
			return Permanent(err)
		}
		if p.InstallationID == 42 && fails == 0 {
			fails++
			return errors.New("platform down")
		}
		return nil
	}))
	fq := q.Fenced(fence)
	for range 2 {
		if ran, err := r.RunOnce(ctx, fq, &fence); !ran || err != nil {
			t.Fatalf("RunOnce = %v, %v", ran, err)
		}
	}
	// The failed task waits for its back-off; the other one succeeded.
	var state, lastErr string
	var attempts int
	var wait time.Duration
	e.Scan(`SELECT state, attempts, last_error, extract(epoch FROM not_before - now())::int * interval '1 second'
              FROM plumbline.task WHERE id = $1`, []any{id1}, &state, &attempts, &lastErr, &wait)
	if state != "pending" || attempts != 1 || lastErr != "platform down" || wait < 20*time.Second {
		t.Errorf("retry row: %s %d %q %s", state, attempts, lastErr, wait)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.task_history WHERE result = 'success' AND action = 'app-sync'`); n != 1 {
		t.Errorf("task_history success rows: %d", n)
	}
	if ran, err := r.RunOnce(ctx, fq, &fence); ran || err != nil {
		t.Errorf("the retry must wait for not_before: %v %v", ran, err)
	}
	// After a new take, the old fence claims nothing.
	e.Exec(`UPDATE plumbline.task SET not_before = now() WHERE id = $1`, id1)
	e.ExpireLease(leader.LeaseController)
	_ = e.Lease(pool, leader.LeaseController)
	if _, err := r.RunOnce(ctx, fq, &fence); !errors.Is(err, leader.ErrNotLeader) {
		t.Errorf("claim behind an old fence: %v, want ErrNotLeader", err)
	}
}
