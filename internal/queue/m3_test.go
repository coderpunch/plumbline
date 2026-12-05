package queue_test

import (
	"testing"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// TestClaimDryRun: the claim writes job_attempt.dry_run from the filter, the
// flag of pools[].dryRun: full (Design choice: M3 Q-57, migration 0002).
func TestClaimDryRun(t *testing.T) {
	s := setup(t)
	dry, wet := s.repo("dry"), s.repo("wet")
	s.enqueue(t, dry, model.ReasonMainCommit, 2, queue.ChangeInserted)
	s.enqueue(t, wet, model.ReasonMainCommit, 1, queue.ChangeInserted)

	f := all
	f.DryRun = true
	c, err := s.q.Claim(ctx, s.f, f)
	if err != nil || c == nil || c.RepoID != dry {
		t.Fatalf("claim = %+v, %v", c, err)
	}
	c2 := s.mustClaim(t, wet)
	var gotDry, gotWet bool
	s.Scan(`SELECT dry_run FROM plumbline.job_attempt WHERE job_id = $1`, []any{c.JobID}, &gotDry)
	s.Scan(`SELECT dry_run FROM plumbline.job_attempt WHERE job_id = $1`, []any{c2.JobID}, &gotWet)
	if !gotDry || gotWet {
		t.Errorf("dry_run = %v / %v, want true / false", gotDry, gotWet)
	}
}

// TestPurgePendingTx: the purge SQL of Spec 3.3.9 runs in the transaction of
// the caller (Design choice: M3 Q-34): a rollback keeps the rows, a commit
// moves them, and the count is returned.
func TestPurgePendingTx(t *testing.T) {
	s := setup(t)
	gone := s.repo("gone")
	s.enqueue(t, gone, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id = $1`, gone)

	if _, err := s.aq.PurgePendingTx(ctx, nil, "system:api"); err == nil {
		t.Error("PurgePendingTx without a transaction: no error")
	}
	run := func(commit bool) int64 {
		tx, err := s.api.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := s.aq.PurgePendingTx(ctx, tx, ""); err == nil {
			t.Error("PurgePendingTx without an actor: no error")
		}
		n, err := s.aq.PurgePendingTx(ctx, tx, "user:a")
		if err != nil {
			t.Fatal(err)
		}
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return n
	}
	if n := run(false); n != 1 || s.pendingCount(gone) != 1 {
		t.Fatalf("rolled back: n = %d, pending = %d; want 1, 1", n, s.pendingCount(gone))
	}
	if n := run(true); n != 1 || s.pendingCount(gone) != 0 {
		t.Fatalf("committed: n = %d, pending = %d; want 1, 0", n, s.pendingCount(gone))
	}
}
