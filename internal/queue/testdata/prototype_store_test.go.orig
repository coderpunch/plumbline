// Integration tests against a real PostgreSQL (skipped without
// TEST_DATABASE_URL; see internal/dbtest).
package store_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/store"
)

var ctx = context.Background()

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func setup(t *testing.T) (*store.Store, string) {
	t.Helper()
	url := dbtest.New(t)
	st, err := store.Connect(ctx, url, 8, discard())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	return st, url
}

func job(key string) queue.Job {
	return queue.Job{Key: "repo:" + key, Kind: "repo", Repo: key, InstallationID: 1, Reason: "test"}
}

func mustEnqueue(t *testing.T, st *store.Store, j queue.Job, want string) {
	t.Helper()
	got, err := st.Enqueue(ctx, j)
	if err != nil {
		t.Fatalf("Enqueue(%s): %v", j.Key, err)
	}
	if got != want {
		t.Fatalf("Enqueue(%s) = %q, want %q", j.Key, got, want)
	}
}

func mustClaim(t *testing.T, st *store.Store, by string) *store.Claimed {
	t.Helper()
	c, err := st.Claim(ctx, by)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEnsureSchemaIsIdempotentAndConcurrent(t *testing.T) {
	st, url := setup(t)
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			other, err := store.Connect(ctx, url, 4, discard())
			if err != nil {
				errs <- err
				return
			}
			defer other.Close()
			errs <- other.EnsureSchema(ctx)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent EnsureSchema: %v", err)
		}
	}
}

func TestEnqueueClassification(t *testing.T) {
	st, _ := setup(t)
	mustEnqueue(t, st, job("a"), "queued")
	mustEnqueue(t, st, job("a"), "coalesced")

	if c := mustClaim(t, st, "pod-a"); c == nil || c.Job.Key != "repo:a" {
		t.Fatalf("claim = %+v", c)
	}
	// key is running: a new pending row parks as the remembered rerun...
	mustEnqueue(t, st, job("a"), "rerun-scheduled")
	// ...and further events coalesce into it.
	mustEnqueue(t, st, job("a"), "coalesced")
}

func TestClaimParkingAndOrder(t *testing.T) {
	st, _ := setup(t)
	mustEnqueue(t, st, job("a"), "queued")
	mustEnqueue(t, st, job("b"), "queued")

	first := mustClaim(t, st, "pod-a")
	if first == nil || first.Job.Key != "repo:a" {
		t.Fatalf("first claim = %+v, want oldest (repo:a)", first)
	}
	// Park a rerun for the running key: it must not be claimable...
	mustEnqueue(t, st, job("a"), "rerun-scheduled")
	second := mustClaim(t, st, "pod-b")
	if second == nil || second.Job.Key != "repo:b" {
		t.Fatalf("second claim = %+v, want repo:b (parked repo:a must be skipped)", second)
	}
	if c := mustClaim(t, st, "pod-b"); c != nil {
		t.Fatalf("claim = %+v, want nil (only a parked row remains)", c)
	}
	// ...until the running one finishes.
	if err := st.Finish(ctx, first.ID, "pod-a", first.Job.Key, store.StatusSucceeded, "", false); err != nil {
		t.Fatal(err)
	}
	third := mustClaim(t, st, "pod-b")
	if third == nil || third.Job.Key != "repo:a" {
		t.Fatalf("claim after finish = %+v, want the parked repo:a", third)
	}
}

func TestFinishIsGuarded(t *testing.T) {
	st, _ := setup(t)
	mustEnqueue(t, st, job("a"), "queued")
	c := mustClaim(t, st, "pod-a")

	if err := st.Finish(ctx, c.ID, "pod-IMPOSTOR", c.Job.Key, store.StatusSucceeded, "", false); !errors.Is(err, store.ErrNotOwner) {
		t.Fatalf("finish by non-owner = %v, want ErrNotOwner", err)
	}
	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusSucceeded, "", false); err != nil {
		t.Fatal(err)
	}
	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusFailed, "", false); !errors.Is(err, store.ErrNotOwner) {
		t.Fatalf("double finish = %v, want ErrNotOwner", err)
	}
	rec, err := st.GetJob(ctx, c.ID)
	if err != nil || rec == nil || rec.Status != store.StatusSucceeded {
		t.Fatalf("job = %+v, %v; want succeeded (second finish must not overwrite)", rec, err)
	}
}

func TestFinishRequeuesKilledJob(t *testing.T) {
	st, _ := setup(t)
	mustEnqueue(t, st, job("a"), "queued")
	c := mustClaim(t, st, "pod-a")
	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusInterrupted, "sigterm", true); err != nil {
		t.Fatal(err)
	}
	requeued := mustClaim(t, st, "pod-b")
	if requeued == nil || requeued.Job.Key != "repo:a" {
		t.Fatalf("claim = %+v, want requeued repo:a", requeued)
	}
	if requeued.Job.Reason != "requeued (shutdown): test" {
		t.Errorf("requeued reason = %q", requeued.Job.Reason)
	}
}

func TestParkedRerunGoesToBackOfQueue(t *testing.T) {
	st, _ := setup(t)
	mustEnqueue(t, st, job("a"), "queued")
	c := mustClaim(t, st, "pod-a")
	mustEnqueue(t, st, job("a"), "rerun-scheduled") // parked while running
	time.Sleep(10 * time.Millisecond)
	mustEnqueue(t, st, job("b"), "queued") // enqueued AFTER the parked rerun

	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusSucceeded, "", false); err != nil {
		t.Fatal(err)
	}
	// In-memory semantics: the rerun re-enters at the BACK, so b runs first.
	if c := mustClaim(t, st, "pod-a"); c == nil || c.Job.Key != "repo:b" {
		t.Fatalf("claim = %+v, want repo:b before the bumped rerun", c)
	}
	if c := mustClaim(t, st, "pod-a"); c == nil || c.Job.Key != "repo:a" {
		t.Fatalf("claim = %+v, want the parked repo:a", c)
	}
}

func TestRecoverStaleRequeuesManagedJobs(t *testing.T) {
	st, url := setup(t)
	mustEnqueue(t, st, job("a"), "queued")
	c := mustClaim(t, st, "pod-a")

	conn := dbtest.Conn(t, url)
	if _, err := conn.Exec(ctx, `UPDATE jobs SET heartbeat_at = now() - interval '10 minutes' WHERE id = $1`, c.ID); err != nil {
		t.Fatal(err)
	}
	n, err := st.RecoverStale(ctx, 5*time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("RecoverStale = %d, %v; want 1", n, err)
	}
	// Healthy rows are untouched by another recovery pass.
	if n, err := st.RecoverStale(ctx, 5*time.Minute); err != nil || n != 0 {
		t.Fatalf("second RecoverStale = %d, %v; want 0", n, err)
	}

	requeued := mustClaim(t, st, "pod-b")
	if requeued == nil || requeued.Job.Key != "repo:a" || requeued.Job.Reason != "recovered: test" {
		t.Fatalf("claim = %+v, want recovered repo:a", requeued)
	}
	// The zombie pod's finish must be rejected.
	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusSucceeded, "", false); !errors.Is(err, store.ErrNotOwner) {
		t.Fatalf("zombie finish = %v, want ErrNotOwner", err)
	}
}

func TestHeartbeatCountsOwnedRows(t *testing.T) {
	st, _ := setup(t)
	mustEnqueue(t, st, job("a"), "queued")
	c := mustClaim(t, st, "pod-a")

	if matched, err := st.Heartbeat(ctx, "pod-a", []int64{c.ID}); err != nil || len(matched) != 1 || matched[0] != c.ID {
		t.Fatalf("Heartbeat = %v, %v; want [%d]", matched, err, c.ID)
	}
	if matched, err := st.Heartbeat(ctx, "pod-b", []int64{c.ID}); err != nil || len(matched) != 0 {
		t.Fatalf("Heartbeat by non-owner = %v, %v; want none", matched, err)
	}
}

func TestPrune(t *testing.T) {
	st, url := setup(t)
	conn := dbtest.Conn(t, url)

	mustEnqueue(t, st, job("old-done"), "queued")
	c := mustClaim(t, st, "pod-a")
	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusSucceeded, "", false); err != nil {
		t.Fatal(err)
	}
	mustEnqueue(t, st, job("orphan"), "queued")
	mustEnqueue(t, st, job("fresh"), "queued")
	if _, err := conn.Exec(ctx, `UPDATE jobs SET finished_at = now() - interval '40 days' WHERE key = 'repo:old-done'`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE jobs SET enqueued_at = now() - interval '8 days' WHERE key = 'repo:orphan'`); err != nil {
		t.Fatal(err)
	}

	finished, orphaned, err := st.Prune(ctx, 30*24*time.Hour)
	if err != nil || finished != 1 || orphaned != 1 {
		t.Fatalf("Prune = %d, %d, %v; want 1, 1", finished, orphaned, err)
	}
	// Retention 0 keeps finished history forever (orphan backstop still runs).
	if finished, _, err := st.Prune(ctx, 0); err != nil || finished != 0 {
		t.Fatalf("Prune(0) = %d, %v; want 0 finished", finished, err)
	}
	var left int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM jobs`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Fatalf("rows left = %d, want just repo:fresh", left)
	}
}

func TestListGetAndRepoStatuses(t *testing.T) {
	st, _ := setup(t)
	for _, k := range []string{"x", "y"} {
		mustEnqueue(t, st, job(k), "queued")
		c := mustClaim(t, st, "pod-a")
		if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusSucceeded, "", false); err != nil {
			t.Fatal(err)
		}
	}
	// second, failing run for x — becomes its latest.
	mustEnqueue(t, st, job("x"), "queued")
	c := mustClaim(t, st, "pod-a")
	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusFailed, "boom", false); err != nil {
		t.Fatal(err)
	}
	// an installation job: must not appear in RepoStatuses (repo = '').
	mustEnqueue(t, st, queue.Job{Key: "installation:1", Kind: "installation", InstallationID: 1, Reason: "r"}, "queued")

	all, err := st.ListJobs(ctx, store.JobFilter{Limit: 10})
	if err != nil || len(all) != 4 {
		t.Fatalf("ListJobs = %d jobs, %v; want 4", len(all), err)
	}
	if all[0].ID < all[1].ID {
		t.Error("ListJobs must be newest-first")
	}
	failed, err := st.ListJobs(ctx, store.JobFilter{Status: store.StatusFailed})
	if err != nil || len(failed) != 1 || failed[0].Repo != "x" || failed[0].Error != "boom" {
		t.Fatalf("failed jobs = %+v, %v", failed, err)
	}
	if failed[0].DurationSeconds == nil {
		t.Error("finished job must report a duration")
	}
	byRepo, err := st.ListJobs(ctx, store.JobFilter{Repo: "y"})
	if err != nil || len(byRepo) != 1 {
		t.Fatalf("repo filter = %+v, %v", byRepo, err)
	}

	if rec, err := st.GetJob(ctx, 999999); err != nil || rec != nil {
		t.Fatalf("GetJob(missing) = %+v, %v; want nil, nil", rec, err)
	}

	repos, err := st.RepoStatuses(ctx, 100)
	if err != nil || len(repos) != 2 {
		t.Fatalf("RepoStatuses = %d, %v; want 2 (x, y; no '' pseudo-repo)", len(repos), err)
	}
	for _, r := range repos {
		if r.Repo == "x" && r.Status != store.StatusFailed {
			t.Errorf("latest x = %s, want its most recent (failed) run", r.Status)
		}
	}
}

func TestQueueSnapshot(t *testing.T) {
	st, _ := setup(t)
	mustEnqueue(t, st, job("p1"), "queued")
	mustEnqueue(t, st, job("p2"), "queued")
	c := mustClaim(t, st, "pod-a")
	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusSucceeded, "", false); err != nil {
		t.Fatal(err)
	}
	c2 := mustClaim(t, st, "pod-a")

	qs, err := st.QueueSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if qs.PendingCount != 0 || qs.Succeeded != 1 || qs.Failed != 0 {
		t.Fatalf("snapshot counts = %+v", qs)
	}
	if len(qs.Running) != 1 || qs.Running[0] != c2.Job.Key {
		t.Fatalf("running = %v", qs.Running)
	}
}

// Interactive jobs are claimed before older batch jobs; coalescing escalates
// a pending batch row; priority survives requeue and stale recovery.
func TestPriorityClaimOrderAndEscalation(t *testing.T) {
	st, url := setup(t)
	interactive := func(key string) queue.Job {
		j := job(key)
		j.Priority = queue.PriorityInteractive
		return j
	}

	mustEnqueue(t, st, job("batch-1"), "queued")
	mustEnqueue(t, st, job("batch-2"), "queued")
	mustEnqueue(t, st, interactive("hot"), "queued")
	// Escalation: an interactive duplicate promotes the pending batch row.
	mustEnqueue(t, st, interactive("batch-2"), "coalesced")

	var order []string
	for i := 0; i < 3; i++ {
		c := mustClaim(t, st, "pod-a")
		if c == nil {
			t.Fatalf("claim %d came up empty", i)
		}
		order = append(order, c.Job.Repo)
		if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusSucceeded, "", false); err != nil {
			t.Fatal(err)
		}
	}
	// hot enqueued after batch-2 but same class once promoted: FIFO by
	// enqueued_at within the interactive class puts batch-2's older row first.
	want := []string{"batch-2", "hot", "batch-1"}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("claim order = %v, want %v", order, want)
		}
	}

	// Priority survives a shutdown requeue...
	mustEnqueue(t, st, interactive("killed"), "queued")
	c := mustClaim(t, st, "pod-a")
	if c.Job.Priority != queue.PriorityInteractive {
		t.Fatalf("claimed priority = %d", c.Job.Priority)
	}
	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusInterrupted, "sigterm", true); err != nil {
		t.Fatal(err)
	}
	requeued := mustClaim(t, st, "pod-a")
	if requeued == nil || requeued.Job.Priority != queue.PriorityInteractive {
		t.Fatalf("requeued = %+v, want interactive priority preserved", requeued)
	}

	// ...and a stale recovery.
	conn := dbtest.Conn(t, url)
	if _, err := conn.Exec(ctx, `UPDATE jobs SET heartbeat_at = now() - interval '10 minutes' WHERE id = $1`, requeued.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := st.RecoverStale(ctx, 5*time.Minute); err != nil || n != 1 {
		t.Fatalf("RecoverStale = %d, %v", n, err)
	}
	recovered := mustClaim(t, st, "pod-b")
	if recovered == nil || recovered.Job.Priority != queue.PriorityInteractive {
		t.Fatalf("recovered = %+v, want interactive priority preserved", recovered)
	}
}

// Requeue and recovery must never demote: coalescing an interrupted
// interactive job onto a parked batch row escalates the row.
func TestRequeueEscalatesParkedBatchRow(t *testing.T) {
	st, url := setup(t)
	hot := queue.Job{Key: "installation:9", Kind: "installation", InstallationID: 9,
		Reason: "webhook", Priority: queue.PriorityInteractive}
	mustEnqueue(t, st, hot, "queued")
	c := mustClaim(t, st, "pod-a")

	// A sweep parks a batch-priority row for the same key while it runs.
	batch := queue.Job{Key: "installation:9", Kind: "installation", InstallationID: 9, Reason: "sweep"}
	mustEnqueue(t, st, batch, "rerun-scheduled")

	// Shutdown-kill requeue path: the parked row must be escalated, not left at batch.
	if err := st.Finish(ctx, c.ID, "pod-a", c.Job.Key, store.StatusInterrupted, "sigterm", true); err != nil {
		t.Fatal(err)
	}
	requeued := mustClaim(t, st, "pod-b")
	if requeued == nil || requeued.Job.Priority != queue.PriorityInteractive {
		t.Fatalf("requeued = %+v, want escalated interactive priority", requeued)
	}

	// Stale-recovery path: same invariant.
	mustEnqueue(t, st, batch, "rerun-scheduled") // park another batch row behind the running job
	conn := dbtest.Conn(t, url)
	if _, err := conn.Exec(ctx, `UPDATE jobs SET heartbeat_at = now() - interval '10 minutes' WHERE id = $1`, requeued.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := st.RecoverStale(ctx, 5*time.Minute); err != nil || n != 1 {
		t.Fatalf("RecoverStale = %d, %v", n, err)
	}
	recovered := mustClaim(t, st, "pod-b")
	if recovered == nil || recovered.Job.Priority != queue.PriorityInteractive {
		t.Fatalf("recovered = %+v, want escalated interactive priority", recovered)
	}
}
