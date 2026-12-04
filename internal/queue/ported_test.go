package queue_test

// The test vectors of the prototype (Spec 2.8.3, Spec 2.8.4), ported to the
// SQL queue of Spec 3.3. The prototype results map to the EE changes of
// Spec 3.3.2: queued = inserted, coalesced = updated or unchanged,
// rerun-scheduled = inserted (the follow-up entry of Spec 3.3.4). The
// prototype finish with an owner check becomes the fenced finalize, and the
// requeue becomes the retry of Spec 3.3.8.

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

const (
	batch       = 10 // a scheduled priority
	interactive = 50 // an interactive priority
)

// TestCoalescesDuplicatePendingJobs: a duplicate of a pending entry merges
// into it (Spec 3.3.2, rule 1 of Spec 3.3.1, EE-044).
func TestCoalescesDuplicatePendingJobs(t *testing.T) {
	s := setup(t)
	blocker, a := s.repo("blocker"), s.repo("a")
	s.enqueue(t, blocker, model.ReasonAPIRequest, batch, queue.ChangeInserted)
	b := s.mustClaim(t, blocker)
	first := s.enqueue(t, a, model.ReasonAPIRequest, batch, queue.ChangeInserted)
	dup := s.enqueue(t, a, model.ReasonAPIRequest, batch, queue.ChangeUnchanged)
	if dup.JobID != first.JobID {
		t.Fatalf("duplicate got job %s, want the pending job %s", dup.JobID, first.JobID)
	}
	if n := s.pendingCount(a); n != 1 {
		t.Fatalf("pending rows of a = %d, want 1", n)
	}
	s.finish(t, b.JobID)
	c := s.mustClaim(t, a)
	s.finish(t, c.JobID)
	if n := s.Int(`SELECT count(*) FROM plumbline.job_history`); n != 2 {
		t.Errorf("history rows = %d, want 2", n)
	}
}

// TestRerunScheduledWhileRunning: an enqueue during a run gives one
// follow-up entry that runs after the first (Spec 3.3.4, ADR-004).
func TestRerunScheduledWhileRunning(t *testing.T) {
	s := setup(t)
	a := s.repo("a")
	s.enqueue(t, a, model.ReasonAPIRequest, batch, queue.ChangeInserted)
	first := s.mustClaim(t, a)
	follow := s.enqueue(t, a, model.ReasonWebUI, batch, queue.ChangeInserted)
	if c := s.claim(t); c != nil {
		t.Fatalf("claim = %+v, want nil: the follow-up entry waits (rule 3 of Spec 3.3.1)", c)
	}
	s.finish(t, first.JobID)
	second := s.mustClaim(t, a)
	if second.JobID != follow.JobID || first.Reason != string(model.ReasonAPIRequest) || second.Reason != string(model.ReasonWebUI) {
		t.Errorf("run order: %s then %s (%s), want api-request then web-ui", first.Reason, second.Reason, second.JobID)
	}
}

// TestPriorityOrderingAndPromotion: a higher priority is claimed before an
// older entry of a lower priority, and a duplicate with a higher priority
// promotes the pending entry (Spec 3.3.2 merge rules, Spec 3.3.5 order).
//
// The in-memory prototype put the promoted entry behind "hot". The SQL
// order of Spec 3.3.5 sorts by priority, then by age (order_at), so the
// older promoted entry batch-2 comes first, as in the prototype SQL test
// TestPriorityClaimOrderAndEscalation.
func TestPriorityOrderingAndPromotion(t *testing.T) {
	s := setup(t)
	first, b1, b2, hot := s.repo("first"), s.repo("batch-1"), s.repo("batch-2"), s.repo("hot")
	s.enqueue(t, first, model.ReasonMainCommit, batch, queue.ChangeInserted)
	c := s.mustClaim(t, first)
	s.enqueue(t, b1, model.ReasonScheduleHot, batch, queue.ChangeInserted)
	s.enqueue(t, b2, model.ReasonScheduleHot, batch, queue.ChangeInserted)
	s.enqueue(t, hot, model.ReasonAPIRequest, interactive, queue.ChangeInserted)
	s.enqueue(t, b2, model.ReasonAPIRequest, interactive, queue.ChangeUpdated)
	s.finish(t, c.JobID)

	var order []int64
	for range 3 {
		c := s.claim(t)
		if c == nil {
			t.Fatal("claim came up empty")
		}
		order = append(order, c.RepoID)
		s.finish(t, c.JobID)
	}
	want := []int64{b2, hot, b1}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("claim order = %v, want %v", order, want)
		}
	}
}

// TestRerunKeepsHighestPriority: a follow-up entry keeps the highest
// priority and its reason; a later lower priority never demotes it.
func TestRerunKeepsHighestPriority(t *testing.T) {
	s := setup(t)
	k := s.repo("k")
	s.enqueue(t, k, model.ReasonAPIRequest, interactive, queue.ChangeInserted)
	c := s.mustClaim(t, k)
	s.enqueue(t, k, model.ReasonAPIRequest, interactive, queue.ChangeInserted)
	s.enqueue(t, k, model.ReasonScheduleHot, batch, queue.ChangeUnchanged)
	s.finish(t, c.JobID)
	rerun := s.mustClaim(t, k)
	if rerun.Priority != interactive || rerun.Reason != string(model.ReasonAPIRequest) {
		t.Fatalf("rerun priority %d reason %s, want %d api-request", rerun.Priority, rerun.Reason, interactive)
	}
}

// TestClaimParkingAndOrder: the oldest entry first; a follow-up entry is not
// claimable until its active row ends (rule 3 of Spec 3.3.1).
func TestClaimParkingAndOrder(t *testing.T) {
	s := setup(t)
	a, b := s.repo("a"), s.repo("b")
	s.enqueue(t, a, model.ReasonAPIRequest, batch, queue.ChangeInserted)
	s.enqueue(t, b, model.ReasonAPIRequest, batch, queue.ChangeInserted)
	first := s.mustClaim(t, a)
	s.enqueue(t, a, model.ReasonAPIRequest, batch, queue.ChangeInserted)
	s.mustClaim(t, b)
	if c := s.claim(t); c != nil {
		t.Fatalf("claim = %+v, want nil (only a follow-up entry remains)", c)
	}
	s.finish(t, first.JobID)
	third := s.mustClaim(t, a)
	if third.JobID == first.JobID {
		t.Fatal("claim after finalize returned the finished job")
	}
}

// TestFinishIsGuarded: the epoch fence replaces the owner check of the
// prototype (Spec 3.3.13, Spec 3.4.3). A finalize under a stale epoch
// fails; a second finalize changes nothing.
func TestFinishIsGuarded(t *testing.T) {
	s := setup(t)
	a := s.repo("a")
	s.enqueue(t, a, model.ReasonAPIRequest, batch, queue.ChangeInserted)
	c := s.mustClaim(t, a)

	stale := s.f
	stale.Epoch--
	if err := s.q.Finalize(ctx, stale, success(c.JobID)); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("finalize with a stale epoch = %v, want ErrNotLeader", err)
	}
	impostor := s.f
	impostor.Holder = "other-pod/0123456789abcdef"
	if err := s.q.Finalize(ctx, impostor, success(c.JobID)); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("finalize by another holder = %v, want ErrNotLeader", err)
	}
	s.finish(t, c.JobID)
	failed := success(c.JobID)
	failed.Outcome, failed.Termination = model.OutcomeCLIError, model.TerminationCLIError
	if err := s.q.Finalize(ctx, s.f, failed); !errors.Is(err, queue.ErrStateChanged) {
		t.Fatalf("double finalize = %v, want ErrStateChanged", err)
	}
	var outcome string
	s.Scan(`SELECT outcome FROM plumbline.job_history WHERE id = $1`, []any{c.JobID}, &outcome)
	if outcome != string(model.OutcomeSuccess) {
		t.Fatalf("outcome %s, want success (the second finalize must not overwrite)", outcome)
	}
}

// retryInfra runs the steps of a retry for infra-failure on a claimed job:
// finishing, then the retry transaction (Spec 3.3.8).
func (s *tenv) retryInfra(t *testing.T, c *queue.Claimed) *queue.Claimed {
	t.Helper()
	s.start(t, c)
	if err := s.q.MarkFinishing(ctx, s.f, c.JobID, nil, "", time.Minute); err != nil {
		t.Fatal(err)
	}
	o := model.OutcomeInfraFailure
	follow, err := s.q.Retry(ctx, s.f, queue.RetryRequest{
		Final:  queue.Final{JobID: c.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
		RepoID: c.RepoID, Attempt: c.Attempt, Priority: c.Priority, Reason: c.Reason, CheckedBranches: c.CheckedBranches,
	})
	if err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if follow != nil {
		return &queue.Claimed{JobID: *follow}
	}
	return nil
}

// start runs the writes "Secret and Pod created" and "Container started".
func (s *tenv) start(t *testing.T, c *queue.Claimed) {
	t.Helper()
	if err := s.q.MarkStarting(ctx, s.f, queue.Starting{JobID: c.JobID, Attempt: c.Attempt, PodName: "plb-" + c.JobID.String(),
		ValkeyUser: "plb-job-" + c.JobID.String(), TokenExpiresAt: time.Now().Add(time.Hour), SizeClass: model.SizeM}); err != nil {
		t.Fatalf("MarkStarting: %v", err)
	}
	if err := s.q.MarkRunning(ctx, s.f, c.JobID, c.Attempt, time.Now(), "node-1"); err != nil {
		t.Fatalf("MarkRunning: %v", err)
	}
}

// TestPriorityClaimOrderAndEscalation: interactive entries before older
// batch entries; a duplicate escalates a pending batch entry; the priority
// survives a retry (Spec 3.3.8 case A keeps the priority).
func TestPriorityClaimOrderAndEscalation(t *testing.T) {
	s := setup(t)
	b1, b2, hot := s.repo("batch-1"), s.repo("batch-2"), s.repo("hot")
	s.enqueue(t, b1, model.ReasonScheduleHot, batch, queue.ChangeInserted)
	s.enqueue(t, b2, model.ReasonScheduleHot, batch, queue.ChangeInserted)
	s.enqueue(t, hot, model.ReasonAPIRequest, interactive, queue.ChangeInserted)
	s.enqueue(t, b2, model.ReasonAPIRequest, interactive, queue.ChangeUpdated)

	var order []int64
	for range 3 {
		c := s.claim(t)
		if c == nil {
			t.Fatal("claim came up empty")
		}
		order = append(order, c.RepoID)
		s.finish(t, c.JobID)
	}
	if want := []int64{b2, hot, b1}; order[0] != want[0] || order[1] != want[1] || order[2] != want[2] {
		t.Fatalf("claim order = %v, want %v", order, want)
	}

	killed := s.repo("killed")
	s.enqueue(t, killed, model.ReasonAPIRequest, interactive, queue.ChangeInserted)
	c := s.mustClaim(t, killed)
	if f := s.retryInfra(t, c); f != nil {
		t.Fatalf("retry went to case B (%s), want case A", f.JobID)
	}
	again := s.mustClaim(t, killed)
	if again.JobID != c.JobID || again.Priority != interactive || again.Attempt != 2 {
		t.Fatalf("retried claim = %+v, want job %s with priority %d, attempt 2", again, c.JobID, interactive)
	}
}

// TestRequeueEscalatesParkedBatchRow: a retry with a follow-up entry merges
// into it and keeps the higher priority (Spec 3.3.8 case B).
func TestRequeueEscalatesParkedBatchRow(t *testing.T) {
	s := setup(t)
	r := s.repo("r")
	s.enqueue(t, r, model.ReasonAPIRequest, interactive, queue.ChangeInserted)
	c := s.mustClaim(t, r)
	parked := s.enqueue(t, r, model.ReasonScheduleCold, batch, queue.ChangeInserted)

	follow := s.retryInfra(t, c)
	if follow == nil || follow.JobID != parked.JobID {
		t.Fatalf("retry follow-up = %+v, want the parked entry %s", follow, parked.JobID)
	}
	requeued := s.mustClaim(t, r)
	if requeued.JobID != parked.JobID || requeued.Priority != interactive || requeued.Reason != string(model.ReasonAPIRequest) {
		t.Fatalf("requeued = %+v, want the parked entry escalated to %d with reason api-request", requeued, interactive)
	}
	if requeued.Attempt != 1 {
		t.Errorf("follow-up attempt %d, want 1", requeued.Attempt)
	}
}

// TestCrossReplicaExclusivityAndRerun: two concurrent claimers never run one
// repository twice at a time (job_one_active, Spec 3.3.1 rule 2), jobs
// spread over both, and an enqueue during a run gives exactly one follow-up
// run.
func TestCrossReplicaExclusivityAndRerun(t *testing.T) {
	s := setup(t)
	repos := map[int64]string{}
	for _, n := range []string{"r1", "r2", "r3", "r4"} {
		id := s.repo(n)
		repos[id] = n
		s.enqueue(t, id, model.ReasonAPIRequest, batch, queue.ChangeInserted)
	}
	var (
		mu       sync.Mutex
		active   = map[int64]int{}
		runs     = map[string]int{}
		overlaps int
		errs     []error
	)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				c, err := s.q.Claim(ctx, s.f, all)
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
					return
				}
				if c == nil {
					time.Sleep(10 * time.Millisecond)
					continue
				}
				mu.Lock()
				active[c.RepoID]++
				if active[c.RepoID] > 1 {
					overlaps++
				}
				runs[repos[c.RepoID]]++
				mu.Unlock()
				time.Sleep(120 * time.Millisecond)
				mu.Lock()
				active[c.RepoID]--
				mu.Unlock()
				if err := s.q.Finalize(ctx, s.f, success(c.JobID)); err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
					return
				}
			}
		}()
	}
	waitFor(t, "r1 to start", func() bool { mu.Lock(); defer mu.Unlock(); return runs["r1"] >= 1 })
	var r1 int64
	for id, n := range repos {
		if n == "r1" {
			r1 = id
		}
	}
	// The rerun comes from the other role, as from another replica.
	s.enqueue(t, r1, model.ReasonWebUI, batch, "")
	waitFor(t, "all runs", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return runs["r1"] >= 2 && runs["r2"] >= 1 && runs["r3"] >= 1 && runs["r4"] >= 1
	})
	waitFor(t, "the queue to drain", func() bool { return s.Int(`SELECT count(*) FROM plumbline.job`) == 0 })
	close(done)
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(errs) > 0 {
		t.Fatalf("claimer errors: %v", errs)
	}
	if overlaps != 0 {
		t.Fatalf("one repository ran %d time(s) at the same time", overlaps)
	}
	if runs["r1"] != 2 {
		t.Errorf("r1 ran %d times, want 2 (one run plus one follow-up)", runs["r1"])
	}
}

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
