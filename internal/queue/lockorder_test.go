package queue_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// waitRowLock waits until a session waits for a row lock (the transaction
// ID of the holder or the tuple): the call in the goroutine of the test
// has reached a locked row and blocks there.
func (s *tenv) waitRowLock(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for s.Int(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()
   AND wait_event_type = 'Lock' AND wait_event IN ('transactionid', 'tuple')`) < 1 {
		if time.Now().After(deadline) {
			t.Fatal("no session waits for a row lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestCaseBLockOrder: case B of Spec 3.3.8 (Retry and the release of
// Spec 3.3.14) locks the repository row before the follow-up entry, in the
// order of Finalize and App Sync (Spec 3.4.3). A transaction that locks the
// repository row and then the pending rows of the repository, as App Sync
// step 8 does (Spec 4.3), does not deadlock with case B (no SQLSTATE 40P01).
func TestCaseBLockOrder(t *testing.T) {
	cases := []struct {
		name string
		run  func(s *tenv, c *queue.Claimed) (*uuid.UUID, error)
	}{
		{"retry", func(s *tenv, c *queue.Claimed) (*uuid.UUID, error) {
			o := model.OutcomeInfraFailure
			return s.q.Retry(ctx, s.f, queue.RetryRequest{
				Final:  queue.Final{JobID: c.JobID, Outcome: o, Termination: o.Termination(), ErrName: o.ErrName()},
				RepoID: c.RepoID, Attempt: 1, Priority: c.Priority, Reason: c.Reason,
			})
		}},
		{"release", func(s *tenv, c *queue.Claimed) (*uuid.UUID, error) {
			return s.q.Release(ctx, s.f, c.JobID, true)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := setup(t)
			repo := s.repo("a")
			s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
			c := s.mustClaim(t, repo)
			parked := s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted) // the follow-up entry

			// App Sync step 8: the repository row first (repoRemoveSQL).
			tx, err := s.ctrl.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `UPDATE plumbline.repo SET updated_at = now() WHERE id = $1`, repo); err != nil {
				t.Fatal(err)
			}
			type result struct {
				follow *uuid.UUID
				err    error
			}
			done := make(chan result, 1)
			go func() {
				follow, err := tc.run(s, c)
				done <- result{follow, err}
			}()
			s.waitRowLock(t)
			// Then the pending rows of the repository (pendingLockSQL).
			if _, err := tx.Exec(ctx, `SELECT 1 FROM plumbline.job WHERE repo_id = $1 AND state = 'pending' FOR UPDATE`, repo); err != nil {
				t.Fatalf("App Sync lock of the pending row: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			r := <-done
			if r.err != nil || r.follow == nil || *r.follow != parked.JobID {
				t.Fatalf("case B = %v, %v; want %s and no deadlock", r.follow, r.err, parked.JobID)
			}
			if n := s.Int(`SELECT count(*) FROM plumbline.job_history WHERE id = $1 AND retried_into = $2`, c.JobID, parked.JobID); n != 1 {
				t.Fatalf("%d history rows with retried_into, want 1", n)
			}
		})
	}
}
