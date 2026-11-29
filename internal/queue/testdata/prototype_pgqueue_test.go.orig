// Integration tests against a real PostgreSQL (skipped without
// TEST_DATABASE_URL; see internal/dbtest).
package pgqueue_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/pgqueue"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/store"
)

var ctx = context.Background()

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func fastOpts() pgqueue.Options {
	return pgqueue.Options{
		Poll:         20 * time.Millisecond,
		Heartbeat:    50 * time.Millisecond,
		StaleAfter:   5 * time.Minute,
		RecoverEvery: time.Hour, // recovery exercised explicitly in store tests
		PruneEvery:   time.Hour,
	}
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	url := dbtest.New(t)
	st, err := store.Connect(ctx, url, 16, discard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	return st
}

func repoJob(key string) queue.Job {
	return queue.Job{Key: "repo:" + key, Kind: "repo", Repo: key, InstallationID: 1, Reason: "test"}
}

func notKilled() bool { return false }

// waitFor polls until cond() or the deadline; fails the test on timeout.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Two "replicas" share one database: a key must never run on both at once,
// jobs spread across pods, and an enqueue-while-running yields exactly one
// follow-up run.
func TestCrossReplicaExclusivityAndRerun(t *testing.T) {
	st := newStore(t)

	var mu sync.Mutex
	active := map[string]int{}
	overlaps := 0
	runs := map[string]int{}
	execute := func(j queue.Job, slot int) error {
		mu.Lock()
		active[j.Key]++
		if active[j.Key] > 1 {
			overlaps++
		}
		runs[j.Key]++
		mu.Unlock()
		time.Sleep(120 * time.Millisecond)
		mu.Lock()
		active[j.Key]--
		mu.Unlock()
		return nil
	}

	qa := pgqueue.New(st, 2, execute, notKilled, "pod-a", fastOpts(), discard())
	qb := pgqueue.New(st, 2, execute, notKilled, "pod-b", fastOpts(), discard())

	for _, k := range []string{"r1", "r2", "r3", "r4"} {
		if _, err := qa.Enqueue(repoJob(k)); err != nil {
			t.Fatal(err)
		}
	}
	// Wait until r1 is running somewhere, then request a rerun via the OTHER pod.
	waitFor(t, "r1 to start", func() bool { mu.Lock(); defer mu.Unlock(); return runs["repo:r1"] >= 1 })
	if _, err := qb.Enqueue(repoJob("r1")); err != nil {
		t.Fatal(err)
	}

	waitFor(t, "all runs to finish", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runs["repo:r1"] >= 2 && runs["repo:r2"] >= 1 && runs["repo:r3"] >= 1 && runs["repo:r4"] >= 1
	})
	waitFor(t, "queue to drain", func() bool {
		qs, err := st.QueueSnapshot(ctx)
		return err == nil && qs.PendingCount == 0 && len(qs.Running) == 0
	})

	mu.Lock()
	defer mu.Unlock()
	if overlaps != 0 {
		t.Fatalf("same key ran concurrently %d time(s)", overlaps)
	}
	if runs["repo:r1"] != 2 {
		t.Fatalf("r1 ran %d times, want exactly 2 (one rerun)", runs["repo:r1"])
	}
}

// A job enqueued while no worker is alive is picked up by the next one —
// the durability contract.
func TestPersistedPendingJobIsPickedUp(t *testing.T) {
	st := newStore(t)
	if _, err := st.Enqueue(ctx, repoJob("waiting")); err != nil {
		t.Fatal(err)
	}

	done := make(chan queue.Job, 1)
	pgqueue.New(st, 1, func(j queue.Job, _ int) error {
		done <- j
		return nil
	}, notKilled, "pod-a", fastOpts(), discard())

	select {
	case j := <-done:
		if j.Key != "repo:waiting" {
			t.Fatalf("ran %s", j.Key)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("persisted job was never claimed")
	}
}

// A failure while the app is killing children records interrupted + requeue;
// a plain failure records failed without requeue. The kill phase mirrors
// production (main.go): Stop() always precedes Shutdown(), so the requeued
// row stays pending for the next pod instead of being reclaimed locally.
func TestKilledRunIsRequeuedFailureIsNot(t *testing.T) {
	st := newStore(t)
	killed := false
	var mu sync.Mutex
	isKilled := func() bool { mu.Lock(); defer mu.Unlock(); return killed }

	started := make(chan struct{}, 4)
	release := make(chan struct{})
	q := pgqueue.New(st, 1, func(j queue.Job, _ int) error {
		started <- struct{}{}
		<-release
		return errors.New("renovate exited with signal: terminated")
	}, isKilled, "pod-a", fastOpts(), discard())

	// Phase 1: plain failure.
	if _, err := q.Enqueue(repoJob("fails")); err != nil {
		t.Fatal(err)
	}
	<-started
	release <- struct{}{}
	waitFor(t, "failed job to be recorded", func() bool {
		jobs, err := st.ListJobs(ctx, store.JobFilter{Status: store.StatusFailed})
		return err == nil && len(jobs) == 1
	})
	if jobs, _ := st.ListJobs(ctx, store.JobFilter{Status: store.StatusPending}); len(jobs) != 0 {
		t.Fatalf("plain failure must not requeue, found %d pending", len(jobs))
	}

	// Phase 2: the same failure during a killing drain.
	if _, err := q.Enqueue(repoJob("killed")); err != nil {
		t.Fatal(err)
	}
	<-started // job is running now
	q.Stop()
	mu.Lock()
	killed = true
	mu.Unlock()
	release <- struct{}{}
	waitFor(t, "interrupted job to be recorded", func() bool {
		jobs, err := st.ListJobs(ctx, store.JobFilter{Status: store.StatusInterrupted})
		return err == nil && len(jobs) == 1
	})
	waitFor(t, "requeued pending row", func() bool {
		jobs, err := st.ListJobs(ctx, store.JobFilter{Status: store.StatusPending, Repo: "killed"})
		return err == nil && len(jobs) == 1
	})
}

// Regression test: a claim RPC in flight during Stop() must keep OnIdle from
// firing — otherwise a graceful shutdown exits while the claim commits a
// 'running' row nobody owns, stranding the job until stale recovery. The
// claim is pinned in-flight with a table lock.
func TestStopWaitsForInFlightClaim(t *testing.T) {
	url := dbtest.New(t)
	st, err := store.Connect(ctx, url, 16, discard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Enqueue(ctx, repoJob("pinned")); err != nil {
		t.Fatal(err)
	}

	// Hold an exclusive table lock so the claim UPDATE blocks mid-flight.
	locker := dbtest.Conn(t, url)
	tx, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE jobs IN EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	ran := make(chan struct{}, 1)
	q := pgqueue.New(st, 1, func(j queue.Job, _ int) error {
		ran <- struct{}{}
		return nil
	}, notKilled, "pod-a", fastOpts(), discard())

	// Wait until the claim UPDATE is genuinely blocked on the lock.
	probe := dbtest.Conn(t, url)
	waitFor(t, "claim to block on the table lock", func() bool {
		var n int
		err := probe.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query LIKE '%SKIP LOCKED%'`).Scan(&n)
		return err == nil && n >= 1
	})

	q.Stop()
	idle := q.OnIdle()
	select {
	case <-idle:
		t.Fatal("OnIdle fired while a claim was in flight (shutdown would strand the job)")
	case <-time.After(300 * time.Millisecond):
	}

	// Release the lock: the claim lands after draining; the job must still be
	// registered, executed, and finished before OnIdle fires.
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-idle:
	case <-time.After(15 * time.Second):
		t.Fatal("OnIdle never fired after the in-flight claim resolved")
	}
	select {
	case <-ran:
	default:
		t.Fatal("the claimed job never executed")
	}
	waitFor(t, "no running rows left", func() bool {
		qs, err := st.QueueSnapshot(ctx)
		return err == nil && len(qs.Running) == 0 && qs.Succeeded == 1
	})
}

func TestStopDrainsAndOnIdle(t *testing.T) {
	st := newStore(t)
	release := make(chan struct{})
	started := make(chan struct{}, 8)
	q := pgqueue.New(st, 1, func(j queue.Job, _ int) error {
		started <- struct{}{}
		<-release
		return nil
	}, notKilled, "pod-a", fastOpts(), discard())

	if _, err := q.Enqueue(repoJob("running")); err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := q.Enqueue(repoJob("stays-pending")); err != nil {
		t.Fatal(err)
	}

	q.Stop()
	idle := q.OnIdle()
	select {
	case <-idle:
		t.Fatal("OnIdle fired while a job is still running")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-idle:
	case <-time.After(15 * time.Second):
		t.Fatal("OnIdle never fired after the running job finished")
	}

	// Draining abandons nothing: the pending row survives for the next pod.
	jobs, err := st.ListJobs(ctx, store.JobFilter{Status: store.StatusPending, Repo: "stays-pending"})
	if err != nil || len(jobs) != 1 {
		t.Fatalf("pending after drain = %d, %v; want 1", len(jobs), err)
	}
	// And enqueues while draining are still accepted (durability beats drain).
	if r, err := q.Enqueue(repoJob("late")); err != nil || r != "queued" {
		t.Fatalf("enqueue while draining = %q, %v; want queued", r, err)
	}

	snap, err := q.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if snap.Completed != 1 || snap.Queued != 2 {
		t.Fatalf("snapshot = %+v; want 1 completed, 2 pending", snap.Stats)
	}
}

// Interactive (webhook) jobs overtake batch (sweep) jobs waiting in the
// shared queue — CE-style "webhooks first".
func TestInteractiveJobsOvertakeBatch(t *testing.T) {
	st := newStore(t)
	release := make(chan struct{})
	started := make(chan queue.Job, 8)
	q := pgqueue.New(st, 1, func(j queue.Job, _ int) error {
		started <- j
		<-release
		return nil
	}, notKilled, "pod-a", fastOpts(), discard())

	if _, err := q.Enqueue(repoJob("first")); err != nil { // occupies the slot
		t.Fatal(err)
	}
	<-started
	batch1, batch2 := repoJob("batch-1"), repoJob("batch-2")
	hot := repoJob("hot")
	hot.Priority = queue.PriorityInteractive
	for _, j := range []queue.Job{batch1, batch2, hot} {
		if _, err := q.Enqueue(j); err != nil {
			t.Fatal(err)
		}
	}

	var order []string
	for i := 0; i < 3; i++ {
		release <- struct{}{}
		j := <-started
		order = append(order, j.Repo)
	}
	release <- struct{}{}

	if order[0] != "hot" || order[1] != "batch-1" || order[2] != "batch-2" {
		t.Fatalf("execution order = %v, want hot first", order)
	}
}
