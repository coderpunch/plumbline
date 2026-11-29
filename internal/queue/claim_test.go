package queue_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// TestClaimTimes: the claim returns job.added_at and job.claimed_at, the
// two times of the job wait-time metrics (Spec 10.4.5, EE-205: "Seconds from
// enqueue to the claim").
func TestClaimTimes(t *testing.T) {
	s := setup(t)
	repo := s.repo("wait")
	s.enqueue(t, repo, model.ReasonMainCommit, 1, queue.ChangeInserted)
	s.Exec(`UPDATE plumbline.job SET added_at = now() - interval '1 hour' WHERE repo_id = $1`, repo)

	c := s.mustClaim(t, repo)
	var added, claimed time.Time
	s.Scan(`SELECT added_at, claimed_at FROM plumbline.job WHERE id = $1`, []any{c.JobID}, &added, &claimed)
	if !c.AddedAt.Equal(added) || !c.ClaimedAt.Equal(claimed) {
		t.Fatalf("claim times %v %v, want the row values %v %v", c.AddedAt, c.ClaimedAt, added, claimed)
	}
	if wait := c.ClaimedAt.Sub(c.AddedAt); wait < time.Hour || wait > time.Hour+time.Minute {
		t.Errorf("wait %v, want about 1 h", wait)
	}
}

// TestPurgeOrg: the purge of one organization (Spec 3.3.9 for one org,
// Spec 4.3.1, Spec 4.3.4, Spec 4.3.5) moves only the pending rows of that
// organization whose repository is removed or disabled, or all of them if
// the organization is removed or suspended; never an active row and never a
// row of another organization. It is fenced; with a transaction it runs in
// that transaction.
func TestPurgeOrg(t *testing.T) {
	s := setup(t)
	kept, disabled, active := s.repo("kept"), s.repo("disabled"), s.repo("active")
	other := s.Org("default", "other")
	otherRepo := s.Repo(other, "other/x")
	for _, r := range []int64{kept, disabled, active, otherRepo} {
		s.enqueue(t, r, model.ReasonMainCommit, 1, queue.ChangeInserted)
	}
	// Only the repository active may be claimed.
	s.Exec(`UPDATE plumbline.job SET not_before = now() + interval '1 hour' WHERE repo_id <> $1`, active)
	s.mustClaim(t, active)
	s.enqueue(t, active, model.ReasonMainCommit, 1, queue.ChangeInserted) // the follow-up entry
	s.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id = $1`, disabled)
	s.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id = $1`, otherRepo)

	if _, err := s.aq.PurgeOrg(ctx, s.f, nil, s.org, model.SystemAppSync); err == nil {
		t.Error("PurgeOrg without a fencer: no error")
	}
	if _, err := s.q.PurgeOrg(ctx, s.f, nil, s.org, ""); err == nil {
		t.Error("PurgeOrg without an actor: no error")
	}
	n, err := s.q.PurgeOrg(ctx, s.f, nil, s.org, model.SystemAppSync)
	if err != nil || n != 1 {
		t.Fatalf("PurgeOrg = %d, %v; want 1 (the disabled repository)", n, err)
	}
	if s.pendingCount(disabled) != 0 || s.pendingCount(kept) != 1 || s.pendingCount(otherRepo) != 1 {
		t.Errorf("pending rows: disabled %d, kept %d, other org %d", s.pendingCount(disabled), s.pendingCount(kept), s.pendingCount(otherRepo))
	}

	// The organization is removed: all its pending rows go, in the caller's
	// transaction; the active row stays.
	s.Exec(`UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, s.org)
	err = leader.PoolFencer{Pool: s.ctrl}.WithFence(ctx, s.f, func(tx pgx.Tx) error {
		var err error
		n, err = s.q.PurgeOrg(ctx, s.f, tx, s.org, model.SystemAppSync)
		return err
	})
	if err != nil || n != 2 {
		t.Fatalf("PurgeOrg of the removed org = %d, %v; want 2", n, err)
	}
	if a := s.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1 AND state <> 'pending'`, active); a != 1 {
		t.Error("purge removed an active row")
	}
	if h := s.Int(`SELECT count(*) FROM plumbline.job_history WHERE outcome = 'purged' AND termination = 'purged'
   AND error_name = 'purged' AND requested_by = $1`, model.SystemAppSync); h != 3 {
		t.Errorf("history rows = %d, want 3", h)
	}
}
