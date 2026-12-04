package appsync

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// cancelFailQueue is *queue.PG (with its PurgeOrg) whose next fails calls
// of RequestSystemCancel fail, as a short database error or a WriteTimeout
// does.
type cancelFailQueue struct {
	*queue.PG
	fails int
}

func (q *cancelFailQueue) RequestSystemCancel(ctx context.Context, f queue.Fence, scope string, id int64, reason string) (int, error) {
	if q.fails > 0 {
		q.fails--
		return 0, errors.New("write timeout")
	}
	return q.PG.RequestSystemCancel(ctx, f, scope, id, reason)
}

// TestRemovalCancelAfterRetry: Spec 4.3.5 rows "Repository not in the list"
// and "Installation not in the list" (a job_cancel row with the reason
// removed for the active job), Spec 3.3.9 (system stop) and Spec 4.2.2 with
// Spec 4.10.3 (a failed sync retries). The removal commits before the
// cancel request; when the request fails, the retried sync, which finds
// the row already removed, still writes the job_cancel row, and a third
// sync adds no request.
func TestRemovalCancelAfterRetry(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	cq := &cancelFailQueue{PG: ev.q}
	s, err := New(Options{Config: cfg, Discoverer: ev.disc, Fencer: ev.fencer, Queue: cq, Tasks: ev.tq,
		Log: slog.New(slog.DiscardHandler), Jitter: func(max time.Duration) time.Duration { return max / 2 }})
	if err != nil {
		t.Fatal(err)
	}
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))
	ev.disc.set(11, "beta", false, repo(10, "beta/x"))
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.e.Exec(`DELETE FROM plumbline.job`)
	activeB := ev.active("acme/b")
	activeX := ev.active("beta/x")

	cancelReason := func(job string) string {
		t.Helper()
		var reason string
		if n := ev.e.Int(`SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1::uuid`, job); n == 0 {
			return ""
		}
		ev.e.Scan(`SELECT reason FROM plumbline.job_cancel WHERE job_id = $1::uuid`, []any{job}, &reason)
		return reason
	}
	for _, tc := range []struct {
		name   string
		change func()
		job    string
		check  string // the removed row
	}{
		{"repository not in the list", func() { ev.disc.set(10, "acme", false, repo(1, "acme/a")) }, activeB,
			`SELECT count(*) FROM plumbline.repo WHERE full_name = 'acme/b' AND state = 'removed'`},
		{"installation not in the list", func() { ev.disc.drop(11) }, activeX,
			`SELECT count(*) FROM plumbline.org WHERE name = 'beta' AND removed_at IS NOT NULL`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.change()
			cq.fails = 1
			if _, err := s.Sync(ctx, ev.fence, Request{}); err == nil {
				t.Fatal("a failed cancel request must fail the sync, so that the task retries")
			}
			if n := ev.e.Int(tc.check); n != 1 {
				t.Fatalf("precondition: the removal committed before the cancel request (%d rows)", n)
			}
			if r := cancelReason(tc.job); r != "" {
				t.Fatalf("precondition: no job_cancel row after the failed request, got %q", r)
			}
			res, err := s.Sync(ctx, ev.fence, Request{})
			if err != nil {
				t.Fatal(err)
			}
			if r := cancelReason(tc.job); r != string(model.CancelRequestRemoved) || res.Cancels != 1 {
				t.Errorf("retried sync: job_cancel reason %q, cancels %d; want removed and 1", r, res.Cancels)
			}
			res, err = s.Sync(ctx, ev.fence, Request{})
			if err != nil || res.Cancels != 0 {
				t.Errorf("third sync: cancels %d, %v; want 0", res.Cancels, err)
			}
		})
	}
}

// insertCronSync inserts the app-sync task of a cron fire of the scheduler
// app-sync as leader.fireTaskSQL does (Spec 3.4.4): the payload of
// jsonb_build_object('scheduler', name, 'fireAt', fire_at).
func (ev *env) insertCronSync(fire time.Time) {
	ev.t.Helper()
	ev.e.Exec(`INSERT INTO plumbline.task (executor, type, action, reason, priority, payload, dedup_key)
VALUES ('controller', 'internal', 'app-sync', 'cron', 80,
        jsonb_build_object('scheduler', 'app-sync', 'fireAt', $1::timestamptz), 'app-sync@' || $1::timestamptz::text)`, fire)
}

// taskRunner is the controller task runner with the handler of App Sync.
type taskRunner struct {
	ev *env
	r  *tasks.Runner
}

func (ev *env) runner(s *Syncer) *taskRunner {
	ev.t.Helper()
	r, err := tasks.New(tasks.Config{Executor: model.ExecutorController, Holder: ev.fence.Holder, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		ev.t.Fatal(err)
	}
	if err := r.Register(model.TaskAppSync, s); err != nil {
		ev.t.Fatal(err)
	}
	return &taskRunner{ev: ev, r: r}
}

// once runs one task (with no back-off wait) and reports whether one ran.
func (tr *taskRunner) once() bool {
	tr.ev.t.Helper()
	tr.ev.e.Exec(`UPDATE plumbline.task SET not_before = now() WHERE state = 'pending'`)
	ran, err := tr.r.RunOnce(ctx, tr.ev.tq.Fenced(tr.ev.fence), &tr.ev.fence)
	if err != nil {
		tr.ev.t.Fatal(err)
	}
	return ran
}

func (tr *taskRunner) all() {
	for tr.once() {
	}
}

func (ev *env) lastSuccess() (time.Time, bool) {
	ev.t.Helper()
	at, ok, err := LastSuccess(ctx, ev.e.Admin)
	if err != nil {
		ev.t.Fatal(err)
	}
	return at, ok
}

// TestLastSuccessBatch: Spec 10.4.5
// plumbline_app_sync_last_success_timestamp_seconds ("End of the last App
// Sync without errors"), Spec 10.5.1 PlumblineAppSyncStale and Spec 4.2.5.
// In the mode batch the periodic parent task only inserts the children: it
// does not set the gauge, and its success row in task_history is not an
// App Sync without errors. A fire whose child fails leaves the gauge and
// LastSuccess alone. The gauge moves when the last child of one fire ends
// while no child of that fire failed, and LastSuccess then gives the end
// of that child.
func TestLastSuccessBatch(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	cfg.Sync.Mode = "batch"
	cfg.Sync.BatchSize = 1
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	ev.disc.set(11, "beta", false, repo(2, "beta/b"))
	ev.disc.failPage[11] = 1 // GET /installation/repositories fails for beta
	tr := ev.runner(ev.syncer(cfg))

	ev.insertCronSync(time.Now())
	tr.all()
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.task_history WHERE action = 'app-sync' AND result = 'failed'`); n != 1 {
		t.Fatalf("precondition: the child of beta ends failed (%d failed rows)", n)
	}
	if g := gauge(t, ev.m.AppSyncLastSuccess); g != 0 {
		t.Errorf("a fire with a failed child set the gauge to %v", g)
	}
	if at, ok := ev.lastSuccess(); ok {
		t.Errorf("a fire with a failed child gives LastSuccess %v", at)
	}

	delete(ev.disc.failPage, 11)
	ev.insertCronSync(time.Now())
	if !tr.once() || gauge(t, ev.m.AppSyncLastSuccess) != 0 {
		t.Fatalf("the parent task alone set the gauge to %v", gauge(t, ev.m.AppSyncLastSuccess))
	}
	if !tr.once() || gauge(t, ev.m.AppSyncLastSuccess) != 0 {
		t.Fatalf("the first child of two set the gauge to %v", gauge(t, ev.m.AppSyncLastSuccess))
	}
	if at, ok := ev.lastSuccess(); ok {
		t.Errorf("a fire with a pending child gives LastSuccess %v", at)
	}
	before := time.Now().Add(-time.Second)
	tr.all()
	if g := gauge(t, ev.m.AppSyncLastSuccess); g < float64(before.Unix()) {
		t.Errorf("the last child of a fire without errors leaves the gauge at %v", g)
	}
	var end time.Time
	ev.e.Scan(`SELECT max(completed_at) FROM plumbline.task_history WHERE action = 'app-sync' AND reason = 'parent-task'`, nil, &end)
	if at, ok := ev.lastSuccess(); !ok || !at.Equal(end) {
		t.Errorf("LastSuccess = %v, %v; want the end of the last child %v", at, ok, end)
	}
}

// TestLastSuccessScope: Spec 10.4.5 and Spec 10.5.1. A scoped sync (a
// webhook sync of one installation) is not a full App Sync: it neither sets
// the gauge nor gives LastSuccess. An unscoped sync without errors (the
// periodic sync of the mode bulk) does both.
func TestLastSuccessScope(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	s := ev.syncer(cfg)
	tr := ev.runner(s)
	if _, _, err := ev.tq.Add(ctx, nil, tasks.WebhookAppSync(10, nil)); err != nil {
		t.Fatal(err)
	}
	tr.all()
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.task_history WHERE action = 'app-sync' AND result = 'success'`); n != 1 {
		t.Fatalf("precondition: the webhook sync succeeded (%d rows)", n)
	}
	if g := gauge(t, ev.m.AppSyncLastSuccess); g != 0 {
		t.Errorf("a scoped sync set the gauge to %v", g)
	}
	if at, ok := ev.lastSuccess(); ok {
		t.Errorf("a scoped sync gives LastSuccess %v", at)
	}

	ev.insertCronSync(time.Now())
	before := time.Now().Add(-time.Second)
	tr.all()
	if g := gauge(t, ev.m.AppSyncLastSuccess); g < float64(before.Unix()) {
		t.Errorf("the periodic bulk sync leaves the gauge at %v", g)
	}
	var end time.Time
	ev.e.Scan(`SELECT completed_at FROM plumbline.task_history WHERE action = 'app-sync' AND reason = 'cron'`, nil, &end)
	if at, ok := ev.lastSuccess(); !ok || !at.Equal(end) {
		t.Errorf("LastSuccess = %v, %v; want the end of the periodic sync %v", at, ok, end)
	}
}
