package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// endedJob inserts the job_attempt and job_result rows of a job of repo that
// ended ago with content content-creation lines (as the superuser).
func endedJob(e *queuetest.Env, repo int64, ago time.Duration, content int) {
	e.T.Helper()
	id := uuid.New()
	e.Exec(`INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key, ended_at)
VALUES ($1, 1, $2, now() - interval '2 hours', 1, 'default', 'main', 'k', now() - make_interval(secs => $3))`, id, repo, ago.Seconds())
	e.Exec(`INSERT INTO plumbline.job_result (job_id, attempt, repo_id, content_created) VALUES ($1, 1, $2, $3)`, id, repo, content)
}

// TestPGState reads the state of one pass as plumbline_controller (IT):
// the pool_check row of the current checksum (Spec 5.16.3), the
// content-creation sums of the two windows (Spec 6.7), the rate hold and the
// active entries by pool and state (Spec 10.4.5).
func TestPGState(t *testing.T) {
	e := queuetest.New(t)
	ctrl := e.Pool("plumbline_controller")
	ctx := context.Background()

	e.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state) VALUES
('default', 'abc', 'passed'), ('default', 'old', 'failed'), ('canary', 'x', 'running'), ('other', 'z', 'passed')`)
	org1 := e.Org("t1", "org1")
	org2 := e.Org("t1", "org2")
	r1 := e.Repo(org1, "org1/a")
	r2 := e.Repo(org1, "org1/b")
	r3 := e.Repo(org2, "org2/c")
	endedJob(e, r1, 30*time.Second, 50)
	endedJob(e, r2, 30*time.Minute, 20)
	endedJob(e, r1, 2*time.Hour, 100) // outside both windows
	endedJob(e, r3, 2*time.Hour, 7)
	e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool, queue_at_dequeue)
VALUES ($1, $2, 'api-request', 50, 'running', now(), 1, 'default', 'main')`, uuid.New(), r3)

	st, err := PGState{Pool: ctrl}.Read(ctx, map[string]string{"default": "abc", "canary": "y"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.PoolChecks) != 1 || st.PoolChecks["default"] != model.PoolCheckPassed {
		t.Errorf("PoolChecks = %v, want only default passed (canary has no row of its checksum)", st.PoolChecks)
	}
	if len(st.Content) != 1 || st.Content[0] != (OrgContent{OrgID: org1, Org: "org1", LastMinute: 50, LastHour: 70}) {
		t.Errorf("Content = %+v", st.Content)
	}
	if st.RateHold {
		t.Error("RateHold without a hold")
	}
	if n := st.Active[PoolState{Pool: "default", State: model.JobRunning}]; n != 1 || len(st.Active) != 1 {
		t.Errorf("Active = %v", st.Active)
	}
	// Spec 6.7 cold-L1 step 3: the active entries by tenant and pool.
	if n := st.ActiveTenantPool[TenantPool{Tenant: "t1", Pool: "default"}]; n != 1 || len(st.ActiveTenantPool) != 1 {
		t.Errorf("ActiveTenantPool = %v", st.ActiveTenantPool)
	}
	// Spec 10.4.5 plumbline_jobs_oldest_active_seconds: the age of the
	// oldest active entry (PlumblineJobStuck: > 3900 s, Spec 10.5.2).
	if st.OldestActive < 0 || st.OldestActive > 60 {
		t.Errorf("OldestActive = %v, want the age of the job claimed now", st.OldestActive)
	}
	e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool, queue_at_dequeue)
VALUES ($1, $2, 'api-request', 50, 'claimed', now() - interval '4000 seconds', 1, 'default', 'main')`, uuid.New(), r2)
	if st, err = (PGState{Pool: ctrl}).Read(ctx, nil); err != nil || st.OldestActive <= 3900 || st.OldestActive > 4100 {
		t.Errorf("OldestActive = %v, %v; want about 4000 (above the 3900 of PlumblineJobStuck)", st.OldestActive, err)
	}
	e.Exec(`DELETE FROM plumbline.job WHERE state <> 'pending'`)
	if st, err = (PGState{Pool: ctrl}).Read(ctx, nil); err != nil || st.OldestActive != 0 {
		t.Errorf("OldestActive without an active entry = %v, %v; want 0", st.OldestActive, err)
	}
	e.Exec(`UPDATE plumbline.org SET rate_hold_until = now() + interval '1 hour' WHERE id = $1`, org2)
	if st, err = (PGState{Pool: ctrl}).Read(ctx, nil); err != nil || !st.RateHold {
		t.Errorf("RateHold = %v, %v", st.RateHold, err)
	}
}

// okStarter accepts each claim and leaves the row claimed.
type okStarter struct{ jobs chan *queue.Claimed }

func (s okStarter) Start(_ context.Context, _ queue.Fence, job *queue.Claimed, _ string) (StartResult, error) {
	s.jobs <- job
	return StartOK, nil
}

// TestDispatchPostgres runs the dispatcher on the queue of PostgreSQL as
// plumbline_controller (IT): the claim filter leaves out the organization
// that the gate content-limit holds (Spec 4.9.5), each claim runs behind the
// fence, and NOTIFY plumbline_jobs after an enqueue wakes the loop
// (Spec 4.9.1, I-06).
func TestDispatchPostgres(t *testing.T) {
	e := queuetest.New(t)
	ctrl := e.Pool("plumbline_controller")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fence := e.Lease(ctrl, leader.LeaseController)
	q := queue.New(ctrl, leader.PoolFencer{Pool: ctrl})

	org1 := e.Org("t1", "org1")
	org2 := e.Org("t1", "org2")
	held := e.Repo(org1, "org1/a")
	free := e.Repo(org2, "org2/b")
	later := e.Repo(org2, "org2/c")
	endedJob(e, held, 10*time.Second, 64) // 80 % of 80 a minute
	e.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state) VALUES ('default', 'abc', 'passed')`)
	for _, r := range []int64{held, free} {
		if _, err := q.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: r, Reason: string(model.ReasonAPIRequest), Priority: 50}); err != nil {
			t.Fatal(err)
		}
	}

	cfg := testConfig()
	cfg.Tenants[0].Orgs = []string{"org1", "org2"}
	bigTenant(cfg) // the start rate of 2 a minute would hold the third claim
	starts := okStarter{jobs: make(chan *queue.Claimed, 10)}
	d, err := New(Options{
		Config: cfg, Queue: q, State: PGState{Pool: ctrl}, Starter: starts,
		Images: fakeImages{"default": true}, Checksums: fakeChecksums{"default": "abc"},
		Cluster: &fakeCluster{ready: 3, schedulable: 3}, Listen: PoolListener(ctrl), Poll: time.Hour,
		Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx, fence) }()

	select {
	case j := <-starts.jobs:
		if j.RepoID != free || j.Queue != config.QueueMain {
			t.Errorf("claimed repository %d queue %q, want %d main", j.RepoID, j.Queue, free)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no claim")
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1 AND state = 'pending'`, held); n != 1 {
		t.Errorf("the entry of the held organization is not pending: %d", n)
	}
	// The poll is one hour: only the NOTIFY of the enqueue can start this claim.
	time.Sleep(200 * time.Millisecond) // LISTEN is open after the first pass
	if _, err := q.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: later, Reason: string(model.ReasonAPIRequest), Priority: 50}); err != nil {
		t.Fatal(err)
	}
	select {
	case j := <-starts.jobs:
		if j.RepoID != later {
			t.Errorf("claimed repository %d, want %d", j.RepoID, later)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("NOTIFY did not wake the loop")
	}
	// A lost lease stops the dispatch with ErrNotLeader at the next claim.
	e.ExpireLease(leader.LeaseController)
	e.Lease(ctrl, leader.LeaseController)
	if _, err := q.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: free, Reason: string(model.ReasonAPIRequest), Priority: 50}); err != nil {
		t.Fatal(err)
	}
	e.Exec(`DELETE FROM plumbline.job WHERE state <> 'pending'`)
	d.Wake()
	select {
	case err := <-done:
		if !errors.Is(err, queue.ErrNotLeader) {
			t.Errorf("Run = %v, want ErrNotLeader", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop after the lease loss")
	}
}
