package queue_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// cancelOf checks that err is ErrCancelRequested with the reason want.
func cancelOf(t *testing.T, what string, err error, want model.CancelRequestReason) {
	t.Helper()
	if !errors.Is(err, queue.ErrCancelRequested) {
		t.Fatalf("%s = %v, want ErrCancelRequested", what, err)
	}
	if got, ok := queue.CancelRequestOf(err); !ok || got != want {
		t.Fatalf("%s: cancel reason %q (%v), want %q", what, got, ok, want)
	}
}

// stillActive checks that the row keeps its state and its cancel request
// and that no history row exists: the cancel path of Spec 5.10.1 then ends
// the job.
func (s *tenv) stillActive(t *testing.T, id uuid.UUID, state model.JobState) {
	t.Helper()
	var got string
	s.Scan(`SELECT state FROM plumbline.job WHERE id = $1`, []any{id}, &got)
	if got != string(state) {
		t.Fatalf("state %s, want %s", got, state)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, id); n != 1 {
		t.Fatal("the cancel request is gone")
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_history WHERE id = $1`, id); n != 0 {
		t.Fatal("a history row was written")
	}
}

// cancelled finalizes the job with the outcome cancelled, as the cancel
// path does, and checks that the finalize deletes the request (Spec 3.3.7,
// Spec 3.6.2).
func (s *tenv) cancelled(t *testing.T, id uuid.UUID) {
	t.Helper()
	o := model.OutcomeCancelled
	if err := s.q.Finalize(ctx, s.f, queue.Final{JobID: id, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()}); err != nil {
		t.Fatalf("Finalize(cancelled): %v", err)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, id); n != 0 {
		t.Fatal("finalize left the cancel request")
	}
}

// TestReleaseWithCancelRequest: Spec 3.3.9 ("The outcome is cancelled, and
// the job gets no retry") and Spec 5.1 ("A cancel request for a claimed row
// ends the job with cancelled before the Pod create"). A release (Spec
// 3.3.14) of a claimed row with a cancel request does not put the row back
// to pending: the claim never takes a pending row with a request
// (Spec 3.3.5), so the repository would never run again. It also does not
// run case B with infra-failure when a follow-up entry exists.
func TestReleaseWithCancelRequest(t *testing.T) {
	for _, tc := range []struct {
		name     string
		quota    bool
		followUp bool
	}{
		{"quota", true, false},
		{"kube-api", false, false},
		{"quota with follow-up", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := setup(t)
			repo := s.repo("a")
			s.enqueue(t, repo, model.ReasonMainCommit, 7, queue.ChangeInserted)
			c := s.mustClaim(t, repo)
			var follow queue.EnqueueResult
			if tc.followUp {
				follow = s.enqueue(t, repo, model.ReasonScheduleHot, 3, queue.ChangeInserted)
			}
			if err := s.aq.RequestCancel(ctx, c.JobID, "user:bob"); err != nil {
				t.Fatal(err)
			}
			id, err := s.q.Release(ctx, s.f, c.JobID, tc.quota)
			if id != nil {
				t.Fatalf("Release merged into the follow-up %s", id)
			}
			cancelOf(t, "Release", err, model.CancelRequestUser)
			s.stillActive(t, c.JobID, model.JobClaimed)
			if tc.followUp {
				var prio int
				s.Scan(`SELECT priority FROM plumbline.job WHERE id = $1 AND state = 'pending'`, []any{follow.JobID}, &prio)
				if prio != 3 {
					t.Fatalf("follow-up priority %d, want 3: a cancel does not touch the follow-up entry (Spec 4.7)", prio)
				}
			}
			s.cancelled(t, c.JobID)
		})
	}
}

// TestRetryWithCancelRequest: Spec 3.3.9 and Spec 5.10.1: a cancel request
// that arrives before the retry transaction of Spec 3.3.8 ends the job with
// cancelled and no retry. Case A does not put the row back to pending, and
// case B does not merge the job into the follow-up entry.
func TestRetryWithCancelRequest(t *testing.T) {
	for _, followUp := range []bool{false, true} {
		t.Run(map[bool]string{false: "case A", true: "case B"}[followUp], func(t *testing.T) {
			s := setup(t)
			repo := s.repo("a")
			s.enqueue(t, repo, model.ReasonMainCommit, 20, queue.ChangeInserted)
			c := s.mustClaim(t, repo)
			s.start(t, c)
			if err := s.q.MarkFinishing(ctx, s.f, c.JobID, nil, "", time.Minute); err != nil {
				t.Fatal(err)
			}
			if followUp {
				s.enqueue(t, repo, model.ReasonScheduleCold, 1, queue.ChangeInserted)
			}
			n, err := s.q.RequestSystemCancel(ctx, s.f, queue.SystemCancelRepo, repo, string(model.CancelRequestSuspend))
			if err != nil || n != 1 {
				t.Fatalf("RequestSystemCancel = %d, %v", n, err)
			}
			o := model.OutcomeInfraFailure
			id, err := s.q.Retry(ctx, s.f, queue.RetryRequest{
				Final:  queue.Final{JobID: c.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
				RepoID: repo, Attempt: 1, Priority: c.Priority, Reason: c.Reason,
			})
			if id != nil {
				t.Fatalf("Retry merged into the follow-up %s", id)
			}
			cancelOf(t, "Retry", err, model.CancelRequestSuspend)
			s.stillActive(t, c.JobID, model.JobFinishing)
			if n := s.Int(`SELECT count(*) FROM plumbline.job_attempt WHERE job_id = $1 AND ended_at IS NOT NULL`, c.JobID); n != 0 {
				t.Error("the retry ended the attempt")
			}
			s.cancelled(t, c.JobID)
		})
	}
}

// TestResolvePendingCancels: Spec 3.3.9 and Spec 5.10.1. plumbline-api
// reads the state and inserts the request without a row lock, so a request
// can land on a row that a retry or a release has just put back to pending.
// The claim never takes such a row (Spec 3.3.5) and the cancel scan of the
// active rows does not see it. The controller ends it with the cancel of a
// pending job, with the actor of the request, and deletes the request
// (Spec 3.6.2). Rows that are active or have no request stay.
func TestResolvePendingCancels(t *testing.T) {
	s := setup(t)
	a, b, c := s.repo("a"), s.repo("b"), s.repo("c")

	// a: a retry put the row back to pending; then the request landed.
	s.enqueue(t, a, model.ReasonMainCommit, 20, queue.ChangeInserted)
	ja := s.mustClaim(t, a)
	o := model.OutcomeInfraFailure
	if id, err := s.q.Retry(ctx, s.f, queue.RetryRequest{
		Final:  queue.Final{JobID: ja.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
		RepoID: a, Attempt: 1, Priority: ja.Priority, Reason: ja.Reason,
	}); err != nil || id != nil {
		t.Fatalf("Retry = %v, %v", id, err)
	}
	if err := s.aq.RequestCancel(ctx, ja.JobID, "user:bob"); err != nil {
		t.Fatal(err)
	}
	// b: an active row with a request stays for the cancel path.
	s.enqueue(t, b, model.ReasonMainCommit, 10, queue.ChangeInserted)
	jb := s.mustClaim(t, b)
	if err := s.aq.RequestCancel(ctx, jb.JobID, "user:carol"); err != nil {
		t.Fatal(err)
	}
	// c: a pending row without a request stays.
	jc := s.enqueue(t, c, model.ReasonMainCommit, 1, queue.ChangeInserted)

	stale := s.f
	stale.Epoch++
	if _, err := s.q.ResolvePendingCancels(ctx, stale); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("ResolvePendingCancels with a stale fence = %v, want ErrNotLeader", err)
	}
	n, err := s.q.ResolvePendingCancels(ctx, s.f)
	if err != nil || n != 1 {
		t.Fatalf("ResolvePendingCancels = %d, %v; want 1", n, err)
	}
	var by, outcome, term, errName string
	s.Scan(`SELECT requested_by, outcome, termination, error_name FROM plumbline.job_history WHERE id = $1`,
		[]any{ja.JobID}, &by, &outcome, &term, &errName)
	if by != "user:bob" || outcome != "cancelled" || term != "purged" || errName != "cancelled" {
		t.Fatalf("history %s %s %s %s", by, outcome, term, errName)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, ja.JobID); n != 0 {
		t.Error("the request of the cancelled pending row is still there")
	}
	s.stillActive(t, jb.JobID, model.JobClaimed)
	if s.pendingCount(c) != 1 || s.Int(`SELECT count(*) FROM plumbline.job WHERE id = $1`, jc.JobID) != 1 {
		t.Error("a pending row without a request was removed")
	}
	// The repository runs again: a new enqueue inserts a new entry.
	s.enqueue(t, a, model.ReasonMainCommit, 1, queue.ChangeInserted)
	if n, err := s.q.ResolvePendingCancels(ctx, s.f); err != nil || n != 0 {
		t.Fatalf("second ResolvePendingCancels = %d, %v; want 0", n, err)
	}
}
