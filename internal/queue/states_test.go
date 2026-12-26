package queue_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// TestEpochFence: a write under a stale epoch fails with ErrNotLeader and
// changes nothing (Spec 3.4.3, rule 4 of Spec 3.3.1, Spec 2.8.4).
func TestEpochFence(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	old := s.f
	s.ExpireLease(leader.LeaseController)
	s.f = s.Lease(s.ctrl, leader.LeaseController)
	if s.f.Epoch != old.Epoch+1 {
		t.Fatalf("new epoch %d, want %d", s.f.Epoch, old.Epoch+1)
	}
	if c, err := s.q.Claim(ctx, old, all); !errors.Is(err, queue.ErrNotLeader) || c != nil {
		t.Fatalf("claim with the old epoch = %+v, %v; want ErrNotLeader", c, err)
	}
	c := s.mustClaim(t, repo)
	if _, err := s.q.Release(ctx, old, c.JobID, false); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("release with the old epoch = %v", err)
	}
	if err := s.q.MarkStarting(ctx, old, queue.Starting{JobID: c.JobID, Attempt: 1, PodName: "p", SizeClass: model.SizeS}); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("starting write with the old epoch = %v", err)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job WHERE id = $1 AND state = 'claimed' AND claimed_epoch = $2`, c.JobID, s.f.Epoch); n != 1 {
		t.Fatal("the stale writes changed the row")
	}
	// An expired lease fails the fence also for the holder of the epoch.
	s.ExpireLease(leader.LeaseController)
	if err := s.q.Finalize(ctx, s.f, success(c.JobID)); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("finalize after expiry = %v, want ErrNotLeader", err)
	}
	// A nil fencer (the api role) cannot run a fenced call.
	if _, err := s.aq.Claim(ctx, s.f, all); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("claim without a fencer = %v", err)
	}
}

// TestFenceBlocksTake: a take waits for a fenced transaction that runs, so
// the old write commits under the old epoch before the new epoch exists
// (Spec 3.4.3: FOR SHARE blocks the UPDATE of the take).
func TestFenceBlocksTake(t *testing.T) {
	s := setup(t)
	store := leader.NewStore(s.ctrl)
	s.ExpireLease(leader.LeaseController)
	tk, err := store.Take(ctx, leader.LeaseController, "old-pod/0123456789abcdef", time.Second)
	if err != nil || tk == nil {
		t.Fatalf("take: %v %v", tk, err)
	}
	inFence, release := make(chan struct{}), make(chan struct{})
	fenceDone := make(chan error, 1)
	go func() {
		fenceDone <- leader.PoolFencer{Pool: s.ctrl}.WithFence(ctx, tk.Fence, func(tx pgx.Tx) error {
			close(inFence)
			<-release
			_, err := tx.Exec(ctx, `UPDATE plumbline.tenant SET last_dispatch_at = now() WHERE id = 'default'`)
			return err
		})
	}()
	<-inFence
	time.Sleep(1200 * time.Millisecond) // the lease expired by the database clock
	took := make(chan *leader.Take, 1)
	go func() {
		nt, err := store.Take(ctx, leader.LeaseController, "new-pod/0123456789abcdef", time.Minute)
		if err != nil {
			t.Error(err)
		}
		took <- nt
	}()
	select {
	case nt := <-took:
		t.Fatalf("take passed while a fenced transaction ran: %+v", nt)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if err := <-fenceDone; err != nil {
		t.Fatalf("fenced write: %v", err)
	}
	nt := <-took
	if nt == nil || nt.Fence.Epoch != tk.Fence.Epoch+1 {
		t.Fatalf("take after the commit = %+v, want epoch %d", nt, tk.Fence.Epoch+1)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.tenant WHERE id = 'default' AND last_dispatch_at IS NOT NULL`); n != 1 {
		t.Fatal("the fenced write of the old epoch did not commit")
	}
}

// TestFenceLockTimeout: a fence that waits longer than lock_timeout for the
// lease row fails with ErrNotLeader (Spec 3.4.3).
func TestFenceLockTimeout(t *testing.T) {
	s := setup(t)
	tx, err := s.Admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// An UPDATE of the lease row (as a take or a renewal) holds the row lock.
	if _, err := tx.Exec(ctx, `UPDATE plumbline.leader_lease SET renewed_at = now() WHERE name = 'controller'`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = leader.PoolFencer{Pool: s.ctrl, LockTimeout: 200 * time.Millisecond}.WithFence(ctx, s.f, func(pgx.Tx) error {
		t.Error("fn ran behind a failed fence")
		return nil
	})
	if !errors.Is(err, leader.ErrNotLeader) {
		t.Fatalf("fence under a row lock = %v, want ErrNotLeader", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("fence waited %s, want about the lock timeout", d)
	}
}

// TestActiveStates: the writes of Spec 3.3.6 and the guard that an UPDATE
// that changes no row means that another step changed the job first.
func TestActiveStates(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	c := s.mustClaim(t, repo)

	if err := s.q.MarkRunning(ctx, s.f, c.JobID, 1, time.Now(), "n"); !errors.Is(err, queue.ErrStateChanged) {
		t.Fatalf("running before starting = %v, want ErrStateChanged", err)
	}
	hash := sha256.Sum256([]byte("token"))
	if err := s.q.AddJobToken(ctx, s.f, queue.JobTokenRow{TokenHash: hash, JobID: c.JobID, Attempt: 1, RepoID: repo,
		TenantID: c.TenantID, TTL: time.Hour}); err != nil {
		t.Fatalf("AddJobToken: %v", err)
	}
	exp := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	if err := s.q.MarkStarting(ctx, s.f, queue.Starting{JobID: c.JobID, Attempt: 1, PodName: "pod-a", ImageDigest: "sha256:x",
		RenovateVersion: "43.0.0", ValkeyUser: "plb-job-a", TokenExpiresAt: exp, SizeClass: model.SizeL}); err != nil {
		t.Fatalf("MarkStarting: %v", err)
	}
	if err := s.q.MarkStarting(ctx, s.f, queue.Starting{JobID: c.JobID, Attempt: 1, PodName: "pod-a", SizeClass: model.SizeL}); !errors.Is(err, queue.ErrStateChanged) {
		t.Fatalf("second starting write = %v, want ErrStateChanged", err)
	}
	started := time.Now().Truncate(time.Microsecond)
	if err := s.q.MarkRunning(ctx, s.f, c.JobID, 1, started, "node-1"); err != nil {
		t.Fatalf("MarkRunning: %v", err)
	}
	t0 := time.Now().Truncate(time.Microsecond)
	chunk := queue.Chunk{JobID: c.JobID, Attempt: 1, Rows: []queue.ChunkRow{
		{Seq: 0, Data: []byte{1}, RawBytes: 10, LineCount: 1, FirstTime: t0, LastTime: t0.Add(time.Second)},
		{Seq: 1, Data: []byte{2}, RawBytes: 10, LineCount: 1, FirstTime: t0.Add(time.Second), LastTime: t0.Add(2 * time.Second), RawPending: true},
	}}
	if err := s.q.StoreChunk(ctx, s.f, chunk); err != nil {
		t.Fatalf("StoreChunk: %v", err)
	}
	a, err := s.q.GetActive(ctx, c.JobID)
	if err != nil || a == nil {
		t.Fatalf("GetActive: %+v %v", a, err)
	}
	if a.State != model.JobRunning || a.PodName != "pod-a" || a.NodeName != "node-1" || a.SizeClass != model.SizeL ||
		a.ValkeyUser != "plb-job-a" || a.LastAlive == nil || !a.LastAlive.Equal(t0.Add(2*time.Second)) ||
		a.StartedAt == nil || !a.StartedAt.Equal(started) || a.TokenExpiresAt == nil || !a.TokenExpiresAt.Equal(exp) ||
		a.RepoFullName != "acme/a" || a.InstallationID == 0 || a.ClaimedEpoch != s.f.Epoch || a.Pool != "default" || a.Queue != "main" {
		t.Fatalf("active row %+v", a)
	}
	code := 137
	if err := s.q.MarkFinishing(ctx, s.f, c.JobID, &code, "Error", 90*time.Second); err != nil {
		t.Fatalf("MarkFinishing: %v", err)
	}
	if err := s.q.MarkFinishing(ctx, s.f, c.JobID, &code, "Error", time.Minute); !errors.Is(err, queue.ErrStateChanged) {
		t.Fatalf("second finishing = %v", err)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1
   AND expires_at BETWEEN now() + interval '80 seconds' AND now() + interval '100 seconds'`, c.JobID); n != 1 {
		t.Error("the finishing write did not move the token expiry to now() + grace")
	}
	a, _ = s.q.GetActive(ctx, c.JobID)
	if a.State != model.JobFinishing || a.PodExitCode == nil || *a.PodExitCode != 137 || a.PodReason != "Error" || a.FinishingAt == nil {
		t.Fatalf("finishing row %+v", a)
	}
	var podName, node string
	s.Scan(`SELECT pod_name, node_name FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = 1`, []any{c.JobID}, &podName, &node)
	if podName != "pod-a" || node != "node-1" {
		t.Errorf("job_attempt pod %s node %s", podName, node)
	}
}

// TestFinalize: the history row with flags, the attempt, the repository,
// the follow-up order, the tokens and the cancel request (Spec 3.3.7).
func TestFinalize(t *testing.T) {
	s := setup(t)
	repo, other := s.repo("a"), s.repo("b")
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	c := s.mustClaim(t, repo)
	s.start(t, c)
	hash := sha256.Sum256([]byte("t"))
	if err := s.q.AddJobToken(ctx, s.f, queue.JobTokenRow{TokenHash: hash, JobID: c.JobID, Attempt: 1, RepoID: repo, TenantID: "default", TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if err := s.aq.RequestCancel(ctx, c.JobID, "user:bob"); err != nil {
		t.Fatal(err)
	}
	follow := s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.enqueue(t, other, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.Exec(`UPDATE plumbline.job SET order_at = now() - interval '1 hour' WHERE id = $1`, follow.JobID)
	exit, dur, disk := 0, int64(4200), int64(1<<20)
	err := s.q.Finalize(ctx, s.f, queue.Final{
		JobID: c.JobID, Outcome: model.OutcomeSuccess, Termination: model.TerminationSuccess,
		RepoStatus: model.RepoStatusOnboarded, ExitCode: &exit, DurationMS: &dur, PeakDisk: &disk,
		Flags: []string{string(model.FlagChildOOM), string(model.FlagNoReport)}, K8sReason: "Completed",
	})
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	var (
		outcome, term, status string
		flags                 []string
		retried               *uuid.UUID
		attempts              int
		peakDisk              *int64
	)
	s.Scan(`SELECT outcome, termination, repo_status_after, flags, retried_into, attempts, peak_disk_bytes
  FROM plumbline.job_history WHERE id = $1`, []any{c.JobID}, &outcome, &term, &status, &flags, &retried, &attempts, &peakDisk)
	if outcome != "success" || term != "success" || status != "onboarded" || !slices.Equal(flags, []string{"child-oom", "no-report"}) ||
		retried != nil || attempts != 1 || peakDisk == nil || *peakDisk != disk {
		t.Fatalf("history %s %s %s %v %v %d %v", outcome, term, status, flags, retried, attempts, peakDisk)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1 AND ended_at IS NOT NULL
   AND outcome = 'success' AND flags = '{child-oom,no-report}' AND exit_code = 0 AND k8s_reason = 'Completed'`, c.JobID); n != 1 {
		t.Error("job_attempt not ended")
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.repo WHERE id = $1 AND status = 'onboarded' AND last_job_id = $2
   AND last_completed_at IS NOT NULL`, repo, c.JobID); n != 1 {
		t.Error("repository not updated")
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1 AND revoked_at IS NULL`, c.JobID); n != 0 {
		t.Error("token not revoked")
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, c.JobID); n != 0 {
		t.Error("cancel request not deleted")
	}
	// The follow-up entry goes behind the entries of the same priority.
	next := s.claim(t)
	if next == nil || next.RepoID != other {
		t.Fatalf("claim after finalize = %+v, want the other repository before the follow-up", next)
	}

	// An outcome without a repository status leaves the status unchanged.
	fc := s.mustClaim(t, repo)
	cancelled := model.OutcomeCancelled
	if err := s.q.Finalize(ctx, s.f, queue.Final{JobID: fc.JobID, Outcome: cancelled, Termination: cancelled.Termination(), ErrName: cancelled.ErrName()}); err != nil {
		t.Fatal(err)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.repo WHERE id = $1 AND status = 'onboarded'`, repo); n != 1 {
		t.Error("a NULL status changed the repository status")
	}
	if err := s.q.Finalize(ctx, s.f, queue.Final{JobID: next.JobID, Outcome: "nonsense", Termination: model.TerminationSuccess}); !errors.Is(err, queue.ErrInvalid) {
		t.Errorf("invalid outcome = %v", err)
	}
	if err := s.q.Finalize(ctx, s.f, queue.Final{JobID: next.JobID, Outcome: model.OutcomeSuccess, Termination: model.TerminationSuccess, Flags: []string{"x"}}); !errors.Is(err, queue.ErrInvalid) {
		t.Errorf("invalid flag = %v", err)
	}
}

// TestRelease: a release puts a claimed job back without a history row; a
// quota release moves not_before 30 s ahead, an API server release keeps
// it (Spec 3.3.14, ADR-026).
func TestRelease(t *testing.T) {
	for _, quota := range []bool{true, false} {
		t.Run(map[bool]string{true: "quota", false: "kube-api"}[quota], func(t *testing.T) {
			s := setup(t)
			repo := s.repo("a")
			s.enqueue(t, repo, model.ReasonMainCommit, 7, queue.ChangeInserted)
			c := s.mustClaim(t, repo)
			hash := sha256.Sum256([]byte("t"))
			if err := s.q.AddJobToken(ctx, s.f, queue.JobTokenRow{TokenHash: hash, JobID: c.JobID, Attempt: 1, RepoID: repo, TenantID: "default", TTL: time.Hour}); err != nil {
				t.Fatal(err)
			}
			var before time.Time
			s.Scan(`SELECT not_before FROM plumbline.job WHERE id = $1`, []any{c.JobID}, &before)
			follow, err := s.q.Release(ctx, s.f, c.JobID, quota)
			if err != nil || follow != nil {
				t.Fatalf("Release = %v, %v; want no follow-up", follow, err)
			}
			var (
				state    string
				attempts int
				nb       time.Time
				pool     *string
			)
			s.Scan(`SELECT state, attempts, not_before, pool FROM plumbline.job WHERE id = $1`, []any{c.JobID}, &state, &attempts, &nb, &pool)
			if state != "pending" || attempts != 0 || pool != nil {
				t.Fatalf("released row %s %d %v", state, attempts, pool)
			}
			if quota && nb.Before(time.Now().Add(25*time.Second)) {
				t.Errorf("quota release: not_before %s, want about now + 30 s", nb)
			}
			if !quota && !nb.Equal(before) {
				t.Errorf("API server release changed not_before from %s to %s", before, nb)
			}
			if n := s.Int(`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1`, c.JobID); n != 0 {
				t.Error("job_attempt row not deleted")
			}
			if n := s.Int(`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1 AND revoked_at IS NOT NULL`, c.JobID); n != 1 {
				t.Error("token not revoked")
			}
			if n := s.Int(`SELECT count(*) FROM plumbline.job_history`); n != 0 {
				t.Error("release wrote a history row")
			}
			if _, err := s.q.Release(ctx, s.f, c.JobID, quota); !errors.Is(err, queue.ErrStateChanged) {
				t.Errorf("release of a pending row = %v, want ErrStateChanged", err)
			}
			if !quota {
				again := s.mustClaim(t, repo)
				if again.JobID != c.JobID || again.Attempt != 1 || again.Priority != 7 {
					t.Errorf("claim after release = %+v, want the same job with attempt 1", again)
				}
			}
		})
	}
}

// TestReleaseWithFollowUp: with a follow-up entry, the release runs case B
// of Spec 3.3.8 with the outcome infra-failure (Spec 3.3.14).
func TestReleaseWithFollowUp(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	s.enqueue(t, repo, model.ReasonAPIRequest, 40, queue.ChangeInserted)
	c := s.mustClaim(t, repo)
	if _, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonScheduleHot), Priority: 5,
		CheckedBranches: []string{"dev"}}); err != nil {
		t.Fatal(err)
	}
	follow, err := s.q.Release(ctx, s.f, c.JobID, true)
	if err != nil || follow == nil {
		t.Fatalf("Release = %v, %v; want the follow-up", follow, err)
	}
	var (
		outcome, term, errName string
		retried                uuid.UUID
	)
	s.Scan(`SELECT outcome, termination, error_name, retried_into FROM plumbline.job_history WHERE id = $1`,
		[]any{c.JobID}, &outcome, &term, &errName, &retried)
	if outcome != "infra-failure" || term != "worker-failure" || errName != "infra-failure" || retried != *follow {
		t.Fatalf("history %s %s %s %s", outcome, term, errName, retried)
	}
	next := s.mustClaim(t, repo)
	if next.JobID != *follow || next.Priority != 40 || next.Reason != string(model.ReasonAPIRequest) || next.Attempt != 1 {
		t.Fatalf("follow-up %+v, want priority 40, reason api-request, attempt 1", next)
	}
}

// TestRetryCases: case A puts the row back with its ID, priority and
// attempt count; the next claim is attempt 2. Case B merges into the
// follow-up entry and finalizes with retried_into (Spec 3.3.8, Spec 5.10.2).
func TestRetryCases(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	s.enqueue(t, repo, model.ReasonMainCommit, 20, queue.ChangeInserted)
	c := s.mustClaim(t, repo)
	s.start(t, c)
	hash := sha256.Sum256([]byte("a1"))
	if err := s.q.AddJobToken(ctx, s.f, queue.JobTokenRow{TokenHash: hash, JobID: c.JobID, Attempt: 1, RepoID: repo, TenantID: "default", TTL: time.Hour}); err != nil {
		t.Fatal(err)
	}
	if err := s.q.MarkFinishing(ctx, s.f, c.JobID, nil, "", time.Minute); err != nil {
		t.Fatal(err)
	}
	o := model.OutcomeAccessTokenError
	req := queue.RetryRequest{
		Final:  queue.Final{JobID: c.JobID, Outcome: o, Termination: o.Termination(), Flags: []string{string(model.FlagNoReport)}},
		RepoID: repo, Attempt: 1, Delay: 60 * time.Second, Priority: c.Priority, Reason: c.Reason,
	}
	follow, err := s.q.Retry(ctx, s.f, req)
	if err != nil || follow != nil {
		t.Fatalf("case A: %v, %v", follow, err)
	}
	var (
		state    string
		attempts int
		nb       time.Time
		pod      *string
	)
	s.Scan(`SELECT state, attempts, not_before, pod_name FROM plumbline.job WHERE id = $1`, []any{c.JobID}, &state, &attempts, &nb, &pod)
	if state != "pending" || attempts != 1 || pod != nil || nb.Before(time.Now().Add(50*time.Second)) {
		t.Fatalf("case A row %s %d %s %v", state, attempts, nb, pod)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = 1
   AND outcome = 'access-token-error' AND ended_at IS NOT NULL AND flags = '{no-report}'`, c.JobID); n != 1 {
		t.Error("case A: attempt 1 not ended")
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_token WHERE job_id = $1 AND revoked_at IS NOT NULL`, c.JobID); n != 1 {
		t.Error("case A: token not revoked")
	}
	if _, err := s.q.Retry(ctx, s.f, req); !errors.Is(err, queue.ErrStateChanged) {
		t.Errorf("retry of a pending row = %v, want ErrStateChanged", err)
	}
	s.Exec(`UPDATE plumbline.job SET not_before = now() WHERE id = $1`, c.JobID)
	c2 := s.mustClaim(t, repo)
	if c2.JobID != c.JobID || c2.Attempt != 2 || c2.Priority != 20 || c2.LogKey == "" {
		t.Fatalf("second claim %+v", c2)
	}

	// Case B: a follow-up entry exists; the claimed row (no Pod) merges into it.
	parked, err := s.aq.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: repo, Reason: string(model.ReasonScheduleCold), Priority: 1, CheckedBranches: []string{"z"}})
	if err != nil {
		t.Fatal(err)
	}
	o = model.OutcomeInfraFailure
	req = queue.RetryRequest{
		Final:  queue.Final{JobID: c.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
		RepoID: repo, Attempt: 2, Priority: 20, Reason: string(model.ReasonMainCommit), CheckedBranches: []string{"a"},
	}
	follow, err = s.q.Retry(ctx, s.f, req)
	if err != nil || follow == nil || *follow != parked.JobID {
		t.Fatalf("case B: %v, %v; want %s", follow, err, parked.JobID)
	}
	var (
		retried  uuid.UUID
		hAttempt int
	)
	s.Scan(`SELECT retried_into, attempts FROM plumbline.job_history WHERE id = $1 AND outcome = 'infra-failure'`,
		[]any{c.JobID}, &retried, &hAttempt)
	if retried != parked.JobID || hAttempt != 2 {
		t.Fatalf("case B history %s %d", retried, hAttempt)
	}
	var (
		prio     int
		reason   string
		branches []string
	)
	s.Scan(`SELECT priority, reason, checked_branches FROM plumbline.job WHERE id = $1`, []any{parked.JobID}, &prio, &reason, &branches)
	if prio != 20 || reason != string(model.ReasonMainCommit) || !slices.Equal(branches, []string{"a", "z"}) {
		t.Fatalf("merged follow-up %d %s %v", prio, reason, branches)
	}
}

// TestCancelAndPurge: the cancel of a pending job, the cancel request of an
// active job, the system cancel with its reason, and the purge of pending
// rows only (Spec 3.3.9). The api calls run as plumbline_api, the system
// cancel as plumbline_controller.
func TestCancelAndPurge(t *testing.T) {
	s := setup(t)
	a, b, c := s.repo("a"), s.repo("b"), s.repo("c")
	s.enqueue(t, a, model.ReasonMainCommit, 1, queue.ChangeInserted)
	active := s.mustClaim(t, a)
	pb := s.enqueue(t, b, model.ReasonMainCommit, 1, queue.ChangeInserted)

	if ok, err := s.aq.CancelPending(ctx, active.JobID, "user:alice"); err != nil || ok {
		t.Fatalf("CancelPending of an active job = %v, %v; want false", ok, err)
	}
	if ok, err := s.aq.CancelPending(ctx, pb.JobID, "user:alice"); err != nil || !ok {
		t.Fatalf("CancelPending = %v, %v", ok, err)
	}
	// Both roles can run it (Spec 3.3.9).
	pc := s.enqueue(t, c, model.ReasonMainCommit, 1, queue.ChangeInserted)
	if ok, err := s.q.CancelPending(ctx, pc.JobID, "system:app-sync"); err != nil || !ok {
		t.Fatalf("CancelPending as the controller = %v, %v", ok, err)
	}
	var by, outcome, term, errName string
	s.Scan(`SELECT requested_by, outcome, termination, error_name FROM plumbline.job_history WHERE id = $1`,
		[]any{pb.JobID}, &by, &outcome, &term, &errName)
	if by != "user:alice" || outcome != "cancelled" || term != "purged" || errName != "cancelled" {
		t.Fatalf("cancel history %s %s %s %s", by, outcome, term, errName)
	}

	if err := s.aq.RequestCancel(ctx, active.JobID, "user:bob"); err != nil {
		t.Fatal(err)
	}
	if err := s.aq.RequestCancel(ctx, active.JobID, "user:carol"); err != nil {
		t.Fatalf("second request: %v", err)
	}
	got, err := s.q.GetActive(ctx, active.JobID)
	if err != nil || got == nil || got.Cancel != model.CancelRequestUser {
		t.Fatalf("active row cancel %+v %v", got, err)
	}

	// System cancel for an organization: one request for each active job.
	other := s.Org("default", "other")
	r1, r2 := s.Repo(other, "other/one"), s.Repo(other, "other/two")
	s.enqueue(t, r1, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.enqueue(t, r2, model.ReasonMainCommit, 1, queue.ChangeInserted)
	j1 := s.claim(t)
	s.enqueue(t, j1.RepoID, model.ReasonMainCommit, 1, queue.ChangeInserted) // a follow-up stays pending
	if _, err := s.q.RequestSystemCancel(ctx, s.f, "tenant", other, "suspend"); !errors.Is(err, queue.ErrInvalid) {
		t.Errorf("bad scope = %v", err)
	}
	if _, err := s.q.RequestSystemCancel(ctx, s.f, queue.SystemCancelOrg, other, "user"); !errors.Is(err, queue.ErrInvalid) {
		t.Errorf("bad reason = %v", err)
	}
	n, err := s.q.RequestSystemCancel(ctx, s.f, queue.SystemCancelOrg, other, string(model.CancelRequestSuspend))
	if err != nil || n != 1 {
		t.Fatalf("RequestSystemCancel(org) = %d, %v; want 1", n, err)
	}
	var reason string
	s.Scan(`SELECT requested_by, reason FROM plumbline.job_cancel WHERE job_id = $1`, []any{j1.JobID}, &by, &reason)
	if by != model.SystemAppSync || reason != "suspend" {
		t.Fatalf("system cancel row %s %s", by, reason)
	}
	if n, err := s.q.RequestSystemCancel(ctx, s.f, queue.SystemCancelOrg, other, "suspend"); err != nil || n != 0 {
		t.Fatalf("second system cancel = %d, %v; want 0 (ON CONFLICT DO NOTHING)", n, err)
	}
	if n, err := s.q.RequestSystemCancel(ctx, s.f, queue.SystemCancelRepo, a, string(model.CancelRequestRemoved)); err != nil || n != 0 {
		t.Fatalf("repo cancel with a user request = %d, %v; want 0", n, err)
	}
	list, err := s.q.ListActive(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListActive = %d rows, %v", len(list), err)
	}

	// Purge: only the pending rows of a suspended org, a disabled repository
	// or a removed repository; never an active row.
	s.enqueue(t, c, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.Exec(`UPDATE plumbline.org SET suspended = true WHERE id = $1`, other)
	moved, err := s.aq.PurgePending(ctx, "system:api")
	if err != nil || moved != 2 {
		t.Fatalf("PurgePending = %d, %v; want 2 (the pending rows of org other)", moved, err)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job WHERE id = $1`, j1.JobID); n != 1 {
		t.Error("purge removed an active row")
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1 AND state = 'pending'`, c); n != 1 {
		t.Error("purge removed a pending row of an enabled repository")
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_history WHERE outcome = 'purged' AND termination = 'purged'
   AND error_name = 'purged' AND requested_by = 'system:api'`); n != 2 {
		t.Errorf("purge history rows = %d, want 2", n)
	}
}

// TestNotifications: the enqueue and the cancel request notify
// plumbline_jobs; a task insert notifies plumbline_tasks with the executor
// (Spec 3.3.2, Spec 3.3.9, I-06).
func TestNotifications(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	lctx, cancel := context.WithCancel(ctx)
	got := make(chan string, 16)
	ready := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		pool := s.Pool(dbtest.RoleController)
		// Spin until LISTEN ran: a first notification marks readiness.
		go func() {
			for {
				select {
				case <-ready:
					return
				case <-time.After(20 * time.Millisecond):
					_, _ = s.Admin.Exec(ctx, `SELECT pg_notify('plumbline_inbox', 'ready')`)
				}
			}
		}()
		err := queue.Listen(lctx, pool, func(ch, payload string) {
			if payload == queue.PayloadResync {
				return // TestListenOneConnection covers it
			}
			if ch == queue.ChannelInbox {
				select {
				case <-ready:
				default:
					close(ready)
				}
				return
			}
			got <- ch + ":" + payload
		}, queue.ChannelJobs, queue.ChannelTasks, queue.ChannelInbox)
		if err != nil {
			t.Errorf("Listen: %v", err)
		}
	}()
	<-ready
	r := s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	tasks := queue.NewTasks(s.api, nil)
	if _, _, err := tasks.Add(ctx, nil, queue.NewTask{Executor: model.ExecutorAPI, Type: model.TaskInternal,
		Action: model.TaskPurge, Reason: model.TaskReasonAPIRequest}); err != nil {
		t.Fatal(err)
	}
	if err := s.aq.RequestCancel(ctx, r.JobID, "user:a"); err != nil {
		t.Fatal(err)
	}
	want := []string{"plumbline_jobs:enqueue", "plumbline_tasks:api", "plumbline_jobs:cancel"}
	for _, w := range want {
		select {
		case g := <-got:
			if g != w {
				t.Errorf("notification %q, want %q", g, w)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no notification %q", w)
		}
	}
	cancel()
	wg.Wait()
}

// TestResultReader: the controller reads the scalar columns of job_result
// (Spec 3.3.7, Spec 3.2.12).
func TestResultReader(t *testing.T) {
	s := setup(t)
	id := uuid.New()
	repo := s.repo("a")
	if r, err := s.q.JobResult(ctx, id, 1); err != nil || r != nil {
		t.Fatalf("JobResult without a row = %+v, %v", r, err)
	}
	s.Exec(`INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported, cli_status, cli_result,
        duration_ms, report_present, debug_log_present, disk_used_bytes, content_created, disk_use, artifact_errors)
VALUES ($1, 1, $2, 0, 'onboarded', 'done', 1234, true, true, 4096, 3, '[]', '[]')`, id, repo)
	r, err := s.q.JobResult(ctx, id, 1)
	if err != nil || r == nil {
		t.Fatalf("JobResult = %+v, %v", r, err)
	}
	if r.RepoID != repo || r.ExitCodeReported == nil || *r.ExitCodeReported != 0 || r.CLIStatus != "onboarded" ||
		r.CLIResult != "done" || r.DurationMS == nil || *r.DurationMS != 1234 || !r.ReportPresent || !r.DebugLogPresent ||
		r.RepoCacheStored || r.DiskUsedBytes == nil || *r.DiskUsedBytes != 4096 || r.ContentCreated == nil || *r.ContentCreated != 3 {
		t.Fatalf("JobResult = %+v", r)
	}
}

// flakyFencer fails the first n fenced transactions with a transient error,
// or commits the first one and then reports a lost answer.
type flakyFencer struct {
	mu       sync.Mutex
	inner    leader.Fencer
	failures int
	lostAck  bool
	calls    int
}

var errTransient = errors.New("connection reset")

func (ff *flakyFencer) WithFence(ctx context.Context, f leader.Fence, fn func(pgx.Tx) error) error {
	ff.mu.Lock()
	ff.calls++
	call := ff.calls
	ff.mu.Unlock()
	if call <= ff.failures {
		if ff.lostAck {
			if err := ff.inner.WithFence(ctx, f, fn); err != nil {
				return err
			}
		}
		return errTransient
	}
	return ff.inner.WithFence(ctx, f, fn)
}

// TestFinalizeRetries: a failed finalize is tried again with a back-off, 5
// attempts in all (Spec 3.3.7); an attempt that committed but lost its
// answer counts as done; ErrNotLeader is final.
func TestFinalizeRetries(t *testing.T) {
	s := setup(t)
	cases := []struct {
		name      string
		failures  int
		lostAck   bool
		wantErr   error
		wantCalls int
	}{
		{"two transient failures", 2, false, nil, 3},
		{"lost answer", 1, true, nil, 2},
		{"always failing", 10, false, errTransient, queue.FinalizeAttempts},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := s.repo(fmt.Sprintf("retry-%d", i))
			s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
			cl := s.mustClaim(t, repo)
			ff := &flakyFencer{inner: leader.PoolFencer{Pool: s.ctrl}, failures: c.failures, lostAck: c.lostAck}
			q := queue.New(s.ctrl, ff)
			q.SetFinalizeBackoff(time.Millisecond)
			err := q.Finalize(ctx, s.f, success(cl.JobID))
			if !errors.Is(err, c.wantErr) || (c.wantErr == nil && err != nil) {
				t.Fatalf("Finalize = %v, want %v", err, c.wantErr)
			}
			if ff.calls != c.wantCalls {
				t.Errorf("attempts %d, want %d", ff.calls, c.wantCalls)
			}
			if c.wantErr != nil {
				s.finish(t, cl.JobID)
			}
		})
	}
	stale := s.f
	stale.Epoch++
	ff := &flakyFencer{inner: leader.PoolFencer{Pool: s.ctrl}}
	q := queue.New(s.ctrl, ff)
	if err := q.Finalize(ctx, stale, success(uuid.New())); !errors.Is(err, queue.ErrNotLeader) || ff.calls != 1 {
		t.Fatalf("Finalize behind a stale fence = %v after %d attempts, want ErrNotLeader after 1", err, ff.calls)
	}
}

// TestStoreChunkTransactions (Spec 3.3.6): a flush goes in transactions of at
// most 1 MiB of compressed chunks, and of at least one chunk. After an error
// the chunks before the refused part are stored, in their order.
func TestStoreChunkTransactions(t *testing.T) {
	s := setup(t)
	repo := s.repo("a")
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	c := s.mustClaim(t, repo)
	s.start(t, c)
	t0 := time.Now().UTC().Truncate(time.Second)
	rows := func(from int, sizes ...int) (out []queue.ChunkRow) {
		for i, n := range sizes {
			at := t0.Add(time.Duration(from+i) * time.Second)
			out = append(out, queue.ChunkRow{Seq: from + i, Data: make([]byte, n), RawBytes: n, LineCount: 1, FirstTime: at, LastTime: at})
		}
		return out
	}
	const kib = 1 << 10
	// Four transactions: 0 and 1; 2; 3 alone above the limit; 4 and 5.
	if err := s.q.StoreChunk(ctx, s.f, queue.Chunk{JobID: c.JobID, Attempt: 1,
		Rows: rows(0, 512*kib, 512*kib, 600*kib, 1100*kib, 512*kib, 100*kib)}); err != nil {
		t.Fatal(err)
	}
	if n := s.Int(`SELECT count(DISTINCT xmin::text) FROM plumbline.job_log_chunk WHERE job_id = $1`, c.JobID); n != 4 {
		t.Errorf("%d transactions, want 4", n)
	}
	if n := s.Int(`SELECT max(n) FROM (SELECT sum(length(data)) FILTER (WHERE seq <> 3) AS n FROM plumbline.job_log_chunk
   WHERE job_id = $1 GROUP BY xmin::text) t`, c.JobID); n > 1<<20 {
		t.Errorf("one transaction stored %d bytes, want at most 1 MiB", n)
	}
	a, err := s.q.GetActive(ctx, c.JobID)
	if err != nil || a == nil || a.LastAlive == nil || !a.LastAlive.Equal(t0.Add(5*time.Second)) {
		t.Fatalf("active row %+v %v; want last_alive of the newest chunk", a, err)
	}

	again := rows(6, 800*kib, 800*kib)
	again[1].Seq = 5 // stored before: the unique key refuses the second transaction
	if err := s.q.StoreChunk(ctx, s.f, queue.Chunk{JobID: c.JobID, Attempt: 1, Rows: again}); err == nil {
		t.Fatal("a chunk with a stored seq was accepted")
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_log_chunk WHERE job_id = $1`, c.JobID); n != 7 {
		t.Errorf("%d chunks after the error, want the 6 of the first flush and the first of the second", n)
	}
}
