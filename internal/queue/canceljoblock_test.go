package queue_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// waitAdvisory waits until n sessions wait for an advisory lock: the call
// in the goroutine of the test has reached the job lock and blocks there.
func (s *tenv) waitAdvisory(t *testing.T, n int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for s.Int(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = 'advisory'`) < n {
		if time.Now().After(deadline) {
			t.Fatal("no session waits for the job lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// holdJobLock takes the job lock of id in a new transaction of the role
// api, as RequestCancel does, and returns the transaction.
func (s *tenv) holdJobLock(t *testing.T, id uuid.UUID) pgx.Tx {
	t.Helper()
	tx, err := s.api.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	if err := queue.LockJob(ctx, tx, id); err != nil {
		t.Fatal(err)
	}
	return tx
}

// Spec 7.4 "Cancel" (a finished job gets 409 job-finished, no request) and
// Spec 3.6 (job_cancel rows are deleted at finalize): RequestCancel and the
// finalize of the same job are ordered by the job lock.
func TestRequestCancelAndFinalize(t *testing.T) {
	t.Run("finalize first", func(t *testing.T) {
		s := setup(t)
		repo := s.repo("a")
		s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
		c := s.mustClaim(t, repo)
		// A finalize in progress: the job lock, the row gone, no commit.
		tx, err := s.ctrl.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := queue.LockJob(ctx, tx, c.JobID); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM plumbline.job WHERE id = $1`, c.JobID); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.aq.RequestCancel(ctx, c.JobID, "user:bob") }()
		s.waitAdvisory(t, 1)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, queue.ErrNoJobRow) {
			t.Fatalf("RequestCancel after the finalize = %v, want ErrNoJobRow", err)
		}
		if n := s.Int(`SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, c.JobID); n != 0 {
			t.Fatalf("%d cancel rows for a finalized job", n)
		}
	})

	t.Run("request first", func(t *testing.T) {
		s := setup(t)
		repo := s.repo("a")
		s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
		c := s.mustClaim(t, repo)
		tx := s.holdJobLock(t, c.JobID)
		if _, err := tx.Exec(ctx, `INSERT INTO plumbline.job_cancel (job_id, requested_by) VALUES ($1, 'user:bob')`, c.JobID); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- s.q.Finalize(ctx, s.f, success(c.JobID)) }()
		// Finalize waits for the job lock, so it sees the request row.
		s.waitAdvisory(t, 1)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("Finalize: %v", err)
		}
		if n := s.Int(`SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, c.JobID); n != 0 {
			t.Fatalf("finalize left %d cancel rows", n)
		}
	})

	t.Run("request first, retry case B", func(t *testing.T) {
		s := setup(t)
		repo := s.repo("a")
		s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
		c := s.mustClaim(t, repo)
		s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted) // the follow-up entry
		tx := s.holdJobLock(t, c.JobID)
		if _, err := tx.Exec(ctx, `INSERT INTO plumbline.job_cancel (job_id, requested_by) VALUES ($1, 'user:bob')`, c.JobID); err != nil {
			t.Fatal(err)
		}
		o := model.OutcomeInfraFailure
		done := make(chan error, 1)
		go func() {
			_, err := s.q.Retry(ctx, s.f, queue.RetryRequest{
				Final:  queue.Final{JobID: c.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
				RepoID: repo, Attempt: 1, Priority: c.Priority, Reason: c.Reason,
			})
			done <- err
		}()
		// Case B waits for the job lock, so it sees the request and does
		// not merge (Spec 3.3.9).
		s.waitAdvisory(t, 1)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, queue.ErrCancelRequested) {
			t.Fatalf("Retry = %v, want ErrCancelRequested", err)
		}
		s.stillActive(t, c.JobID, model.JobClaimed)
	})
}
