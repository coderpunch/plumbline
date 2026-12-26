package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// failingQueue is a queue.Queue whose Enqueue fails for one repository.
type failingQueue struct {
	queue.Queue
	failRepo int64
}

func (f failingQueue) Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error) {
	if r.RepoID == f.failRepo {
		return queue.EnqueueResult{}, errors.New("enqueue failed")
	}
	return f.Queue.Enqueue(ctx, tx, r)
}

// fanoutEnv is a scratch database with the plumbline_api pool, its queues
// and a counter vector in the form of plumbline_jobs_enqueued_total.
type fanoutEnv struct {
	*queuetest.Env
	q       queue.Queue
	tq      queue.Tasks
	api     interface{ TxBeginner }
	counter *prometheus.CounterVec
}

func newFanoutEnv(t *testing.T) *fanoutEnv {
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	return &fanoutEnv{Env: e, q: queue.New(api, nil), tq: queue.NewTasks(api, nil), api: api,
		counter: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "plumbline_jobs_enqueued_total"}, []string{"reason", "result"})}
}

// claim inserts the package-fanout task of ids and claims it as holder.
func (e *fanoutEnv) claim(t *testing.T, ids []int64, holder string) *queue.Task {
	t.Helper()
	ctx := context.Background()
	n, err := PackageFanout(nil, ids, "req-"+holder, "api-key:0a")
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, e.api, func(tx pgx.Tx) error {
		_, _, err := e.tq.Add(ctx, tx, n)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	task, err := e.tq.Claim(ctx, string(model.ExecutorAPI), holder, time.Minute)
	if err != nil || task == nil {
		t.Fatalf("claim: %v %v", task, err)
	}
	return task
}

// reload returns the task as a new claim would see it (payload with done).
func (e *fanoutEnv) reload(t *testing.T, task *queue.Task) *queue.Task {
	t.Helper()
	var raw []byte
	e.Scan(`SELECT payload FROM plumbline.task WHERE id = $1`, []any{task.ID}, &raw)
	c := *task
	c.Payload = raw
	return &c
}

func (e *fanoutEnv) handler(q queue.Queue, cfg *config.Config) PackageFanoutHandler {
	return PackageFanoutHandler{DB: e.api, Queue: q, Config: cfg, JobsEnqueued: e.counter,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// TestPackageFanoutHandler: Spec 7.7 "Package job trigger" (EE-165, U-31,
// IT-19 package part): one job per eligible repository with the reason
// package-api-request, priority 25 plus the offset of the repository rule
// (Spec 4.6), requested_by from the payload, not_before now; a removed,
// disabled or uninstalled repository and a repository of a suspended or
// removed organization are skipped without an error; an existing pending
// entry is upserted, not duplicated; each upsert counts with its result
// (Design choice: M5 Q-36).
func TestPackageFanoutHandler(t *testing.T) {
	ctx := context.Background()
	e := newFanoutEnv(t)
	org := e.Org("default", "acme")
	a, b, c := e.Repo(org, "acme/a"), e.Repo(org, "acme/b"), e.Repo(org, "acme/c")
	disabled, removed := e.Repo(org, "acme/disabled"), e.Repo(org, "acme/removed")
	e.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id = $1`, disabled)
	e.Exec(`UPDATE plumbline.repo SET removed_at = now(), state = 'removed' WHERE id = $1`, removed)
	susp := e.Org("default", "susp")
	inSusp := e.Repo(susp, "susp/x")
	e.Exec(`UPDATE plumbline.org SET suspended = true WHERE id = $1`, susp)
	gone := e.Org("default", "gone")
	inGone := e.Repo(gone, "gone/x")
	e.Exec(`UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, gone)
	// b has a pending entry of a lower priority: the upsert updates it.
	if _, err := e.q.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: b, Reason: string(model.ReasonMainCommit), Priority: 1}); err != nil {
		t.Fatal(err)
	}
	// c has a pending entry of a higher priority: unchanged.
	if _, err := e.q.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: c, Reason: string(model.ReasonAPIRequest), Priority: 130}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	five := 5
	cfg.RepositoryRules = []config.RepositoryRule{{Name: "boost", Match: []string{"acme/a"}, PriorityOffset: &five}}

	task := e.claim(t, []int64{a, b, c, disabled, removed, inSusp, inGone}, "w1")
	if err := e.handler(e.q, cfg).Handle(ctx, Run{Task: task}); err != nil {
		t.Fatal(err)
	}
	type job struct {
		reason, by string
		prio       int
		delay      bool
	}
	read := func(repo int64) (job, int64) {
		var j job
		n := e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1`, repo)
		if n == 0 {
			return j, 0
		}
		e.Scan(`SELECT reason, coalesce(requested_by, ''), priority, not_before > now() + interval '5 seconds'
  FROM plumbline.job WHERE repo_id = $1 AND state = 'pending'`, []any{repo}, &j.reason, &j.by, &j.prio, &j.delay)
		return j, n
	}
	if j, n := read(a); n != 1 || j.reason != "package-api-request" || j.prio != 30 || j.by != "api-key:0a" || j.delay {
		t.Errorf("acme/a: %+v (%d rows), want package-api-request at 25+5 by api-key:0a now", j, n)
	}
	if j, n := read(b); n != 1 || j.reason != "package-api-request" || j.prio != 25 {
		t.Errorf("acme/b: %+v (%d rows), want the pending entry raised to 25", j, n)
	}
	if j, n := read(c); n != 1 || j.prio != 130 {
		t.Errorf("acme/c: %+v (%d rows), want the higher entry kept", j, n)
	}
	for _, r := range []int64{disabled, removed, inSusp, inGone} {
		if _, n := read(r); n != 0 {
			t.Errorf("repo %d: %d jobs, want none (Spec 4.7.2 rule)", r, n)
		}
	}
	reason := string(model.ReasonPackageAPIRequest)
	for res, want := range map[string]float64{queue.ChangeInserted: 1, queue.ChangeUpdated: 1, queue.ChangeUnchanged: 1} {
		if got := testutil.ToFloat64(e.counter.WithLabelValues(reason, res)); got != want {
			t.Errorf("counter %s = %v, want %v", res, got, want)
		}
	}
	var p PackageFanoutPayload
	if err := json.Unmarshal(e.reload(t, task).Payload, &p); err != nil || p.Done != 7 {
		t.Fatalf("checkpoint %+v %v, want done 7", p, err)
	}
	// A rerun of the finished task (lease expiry after the last batch)
	// enqueues nothing.
	if err := e.handler(e.q, cfg).Handle(ctx, Run{Task: e.reload(t, task)}); err != nil {
		t.Fatal(err)
	}
	if got := testutil.ToFloat64(e.counter.WithLabelValues(reason, queue.ChangeUnchanged)); got != 1 {
		t.Errorf("rerun counted %v unchanged, want no new upsert", got-1)
	}

	// A bad payload is a permanent error.
	bad := &queue.Task{ID: task.ID, Payload: json.RawMessage(`{"repoIds":"x"}`)}
	if err := e.handler(e.q, cfg).Handle(ctx, Run{Task: bad}); !errors.As(err, new(permanent)) {
		t.Errorf("bad payload: %v, want permanent", err)
	}
}

// TestPackageFanoutCheckpoint: Spec 7.7 "Checkpoint" (Design choice: M5
// Q-36): batches of 500 repositories; a failure in batch 2 keeps batch 1
// committed with payload.done 500; the retry starts there, so no repository
// of batch 1 gets a second job, also one whose job is already claimed; a
// worker that lost the claim rolls its batch back. Spec 7.7 "Package job
// trigger" and Spec 10.4.2: plumbline_jobs_enqueued_total counts the
// results of the upserts of committed batches only, because an upsert of a
// rolled-back batch has no result (the rule of the scheduler test "a
// rolled-back batch was counted").
func TestPackageFanoutCheckpoint(t *testing.T) {
	// specBatch is the literal of Spec 7.7 ("batches of 500 repositories,
	// one transaction for each batch"), not PackageFanoutBatch, so that a
	// change of the constant fails this test. The fixture has 520
	// repositories, so batch 2 exists, and the failing repository ids[510]
	// is in batch 2 only with a batch size of 500.
	const specBatch = 500
	ctx := context.Background()
	e := newFanoutEnv(t)
	org := e.Org("default", "bulk")
	rows, err := e.Admin.Query(ctx, `INSERT INTO plumbline.repo (org_id, platform_key, full_name, name)
SELECT $1, 'repo:bulk/r' || g, 'bulk/r' || g, 'r' || g FROM generate_series(1, 520) g RETURNING id`, org)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) != 520 {
		t.Fatalf("repos: %d %v", len(ids), err)
	}
	// counted checks the counter after a step: every committed upsert of
	// this test inserts a job, so updated and unchanged stay 0.
	reason := string(model.ReasonPackageAPIRequest)
	counted := func(step string, inserted float64) {
		t.Helper()
		for res, want := range map[string]float64{queue.ChangeInserted: inserted, queue.ChangeUpdated: 0, queue.ChangeUnchanged: 0} {
			if got := testutil.ToFloat64(e.counter.WithLabelValues(reason, res)); got != want {
				t.Errorf("%s: counter %s = %v, want %v (only the upserts of a committed batch count)", step, res, got, want)
			}
		}
	}
	cfg := config.Defaults()
	task := e.claim(t, ids, "w1")
	fail := failingQueue{Queue: e.q, failRepo: ids[510]}
	if err := e.handler(fail, cfg).Handle(ctx, Run{Task: task}); err == nil {
		t.Fatal("batch 2 failed, want an error")
	}
	var p PackageFanoutPayload
	if err := json.Unmarshal(e.reload(t, task).Payload, &p); err != nil || p.Done != specBatch {
		t.Fatalf("checkpoint done %d (%v), want %d", p.Done, err, specBatch)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = ANY($1)`, ids); n != specBatch {
		t.Fatalf("%d jobs after the failure, want the %d of batch 1 (batch 2 rolled back)", n, specBatch)
	}
	// The 10 upserts of batch 2 before the failure (ids[500..509]) rolled
	// back with it.
	counted("after the failure in batch 2", specBatch)
	// The job of a repository of batch 1 is claimed before the retry.
	e.Exec(`UPDATE plumbline.job SET state = 'claimed', claimed_at = now(), claimed_epoch = 1, pool = 'default',
  queue_at_dequeue = 'main' WHERE repo_id = $1`, ids[0])

	// A worker without the claim: its batch rolls back.
	other := *e.reload(t, task)
	other.ClaimedBy = "w2"
	if err := e.handler(e.q, cfg).Handle(ctx, Run{Task: &other}); !errors.Is(err, ErrFanoutLeaseLost) {
		t.Fatalf("other worker: %v, want ErrFanoutLeaseLost", err)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = ANY($1)`, ids); n != specBatch {
		t.Fatalf("%d jobs after the refused batch, want %d", n, specBatch)
	}
	// The 20 upserts of the refused batch rolled back with its checkpoint.
	counted("after the refused batch of w2", specBatch)

	if err := e.handler(e.q, cfg).Handle(ctx, Run{Task: e.reload(t, task)}); err != nil {
		t.Fatal(err)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = ANY($1)`, ids); n != int64(len(ids)) {
		t.Fatalf("%d jobs after the retry, want one for each of the %d repositories (IT-19)", n, len(ids))
	}
	counted("after the retry", float64(len(ids)))
	if n := e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1`, ids[0]); n != 1 {
		t.Fatalf("the claimed repository of batch 1 has %d jobs, want 1", n)
	}
}
