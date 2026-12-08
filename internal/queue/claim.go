package queue

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
)

// claimSQL is the claim of Spec 3.3.5, verbatim.
const claimSQL = `WITH candidate AS (
    SELECT j.id, o.id AS org_id, o.tenant_id, r.full_name,
           coalesce(ra.queue_name, oa.queue_name, 'main') AS queue_name
      FROM plumbline.job j
      JOIN plumbline.repo   r ON r.id = j.repo_id
      JOIN plumbline.org    o ON o.id = r.org_id
      JOIN plumbline.tenant t ON t.id = o.tenant_id
      LEFT JOIN plumbline.queue_assignment ra
             ON ra.scope = 'repo' AND ra.target = r.full_name_lower
      LEFT JOIN plumbline.queue_assignment oa
             ON oa.scope = 'org'  AND oa.target = o.name_lower
     WHERE j.state = 'pending'
       AND j.not_before <= now()
       AND r.state = 'installed' AND r.enabled
       AND o.enabled AND NOT o.suspended
       AND (o.rate_hold_until IS NULL OR o.rate_hold_until <= now())
       AND o.tenant_id = ANY ($2::text[])
       AND NOT (o.id = ANY ($6::bigint[]))
       AND ($3::boolean OR coalesce(ra.queue_name, oa.queue_name, 'main') = ANY ($4::text[]))
       AND NOT EXISTS (SELECT 1 FROM plumbline.job a
                        WHERE a.repo_id = j.repo_id AND a.state <> 'pending')
       AND NOT EXISTS (SELECT 1 FROM plumbline.job_cancel c WHERE c.job_id = j.id)
     ORDER BY j.priority DESC,
              t.last_dispatch_at ASC NULLS FIRST,
              o.last_dispatch_at ASC NULLS FIRST,
              j.order_at ASC, j.id ASC
     LIMIT 1
       FOR UPDATE OF j SKIP LOCKED
)
UPDATE plumbline.job j
   SET state            = 'claimed',
       claimed_at       = now(),
       claimed_epoch    = $1,
       attempts         = j.attempts + 1,
       pool             = $5,
       queue_at_dequeue = c.queue_name,
       last_alive       = NULL,
       log_key          = c.full_name || '/'
                          || to_char(now() AT TIME ZONE 'UTC', 'YYYYMMDD_HH24MISS')
                          || '_' || j.id::text || '.log'
  FROM candidate c
 WHERE j.id = c.id
RETURNING j.id, j.repo_id, c.org_id, c.tenant_id, j.reason, j.priority, j.attempts,
          j.checked_branches, j.queue_at_dequeue, j.log_key`

// The statements after the claim (Spec 3.3.5). The spec names the values
// that the claim returned "$id", "$attempts" and so on; here they are
// parameters: $1 id, $2 attempts, $3 repo_id, $4 epoch, $5 pool,
// $6 queue_at_dequeue, $7 log_key.
const (
	// Design choice: M3 Q-57. $8 is the dry-run flag of the pool
	// (job_attempt.dry_run, migration 0002, Spec 3.2.14).
	claimAttemptSQL = `INSERT INTO plumbline.job_attempt
       (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key, dry_run)
VALUES ($1, $2, $3, now(), $4, $5, $6, $7, $8)`
	claimTenantSQL = `UPDATE plumbline.tenant SET last_dispatch_at = now() WHERE id = $1`
	claimOrgSQL    = `UPDATE plumbline.org    SET last_dispatch_at = now() WHERE id = $1`
	// Design choice: the claim statement of Spec 3.3.5 stays verbatim; the
	// times of the wait-time metrics (Spec 10.4.5) come from this read of
	// the claimed row in the same transaction.
	claimTimesSQL = `SELECT added_at, claimed_at FROM plumbline.job WHERE id = $1`
)

// Claim implements Queue (Spec 3.3.5): one fenced transaction. It returns nil
// and no error if no job can start now.
func (q *PG) Claim(ctx context.Context, f Fence, c ClaimFilter) (*Claimed, error) {
	if c.Pool == "" {
		return nil, fmt.Errorf("%w: claim without a pool", ErrInvalid)
	}
	held := c.HeldOrgs
	if held == nil {
		held = []int64{}
	}
	var out *Claimed
	err := q.fenced(ctx, ClaimTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
		out = nil
		var cl Claimed
		err := tx.QueryRow(ctx, claimSQL, f.Epoch, textArray(c.Tenants), c.AllQueues, textArray(c.Queues), c.Pool, held).Scan(
			&cl.JobID, &cl.RepoID, &cl.OrgID, &cl.TenantID, &cl.Reason, &cl.Priority, &cl.Attempt,
			&cl.CheckedBranches, &cl.Queue, &cl.LogKey)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, claimAttemptSQL, cl.JobID, cl.Attempt, cl.RepoID, f.Epoch, c.Pool, cl.Queue, cl.LogKey, c.DryRun); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, claimTenantSQL, cl.TenantID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, claimOrgSQL, cl.OrgID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, claimTimesSQL, cl.JobID).Scan(&cl.AddedAt, &cl.ClaimedAt); err != nil {
			return err
		}
		out = &cl
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// releaseSQL is the release of Spec 3.3.14, verbatim.
const releaseSQL = `UPDATE plumbline.job
   SET state = 'pending', attempts = attempts - 1, claimed_at = NULL, claimed_epoch = NULL,
       pool = NULL, queue_at_dequeue = NULL, size_class = NULL, log_key = NULL, last_alive = NULL,
       not_before = CASE WHEN $3 THEN GREATEST(not_before, now() + interval '30 seconds')
                         ELSE not_before END
 WHERE id = $1 AND state = 'claimed'
   AND NOT EXISTS (SELECT 1 FROM plumbline.job p
                    WHERE p.repo_id = $2 AND p.state = 'pending')
RETURNING attempts + 1 AS released_attempt`

// The statements after the release (Spec 3.3.14): $1 id, $2 released_attempt.
const (
	releaseAttemptSQL = `DELETE FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = $2`
	releaseTokenSQL   = `UPDATE plumbline.job_token SET revoked_at = now()
 WHERE job_id = $1 AND attempt = $2 AND revoked_at IS NULL`
)

// jobForMergeSQL reads the values of an active row that the release and the
// retry need: the repository ID ($2 of the release) and the values that case
// B merges into the follow-up entry.
const jobForMergeSQL = `SELECT repo_id, state, priority, reason, checked_branches
  FROM plumbline.job WHERE id = $1 AND state <> 'pending' FOR UPDATE`

type activeRow struct {
	repoID   int64
	state    model.JobState
	priority int
	reason   string
	branches []string
}

func readActive(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*activeRow, error) {
	var a activeRow
	err := tx.QueryRow(ctx, jobForMergeSQL, id).Scan(&a.repoID, &a.state, &a.priority, &a.reason, &a.branches)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// errFollowUp is the internal signal "a follow-up entry exists": the
// transaction rolls back and case B runs (Spec 3.3.8, Spec 3.3.14).
var errFollowUp = errors.New("queue: follow-up entry exists")

// Release implements Queue (Spec 3.3.14). If a follow-up entry exists, it
// runs case B of Spec 3.3.8 with the outcome infra-failure and returns the
// ID of the follow-up entry. If the job has a cancel request, it changes
// nothing and returns a *CancelRequestedError (ErrCancelRequested).
func (q *PG) Release(ctx context.Context, f Fence, id uuid.UUID, quota bool) (*uuid.UUID, error) {
	// Design choice: at most two rounds, as in Retry. A follow-up entry that
	// a cancel or a purge removed before case B gives the release again.
	for range 2 {
		follow, err := q.release(ctx, f, id, quota)
		if !errors.Is(err, errNoFollowUp) {
			return follow, err
		}
	}
	return nil, ErrStateChanged
}

func (q *PG) release(ctx context.Context, f Fence, id uuid.UUID, quota bool) (*uuid.UUID, error) {
	var row *activeRow
	err := q.fenced(ctx, WriteTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, err = readActive(ctx, tx, id)
		if err != nil {
			return err
		}
		if row == nil || row.state != model.JobClaimed {
			return ErrStateChanged
		}
		// Spec 3.3.9, Spec 5.10.1: a job with a cancel request ends with
		// cancelled; it does not go back to pending, and case B does not run.
		if err := cancelRequested(ctx, tx, id); err != nil {
			return err
		}
		var released int
		err = tx.QueryRow(ctx, releaseSQL, id, row.repoID, quota).Scan(&released)
		if errors.Is(err, pgx.ErrNoRows) || uniqueViolation(err, "job_one_pending") {
			return errFollowUp
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, releaseAttemptSQL, id, released); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, releaseTokenSQL, id, released)
		return err
	})
	if !errors.Is(err, errFollowUp) {
		return nil, err
	}
	// Spec 3.3.14: the only release that writes a history row.
	o := model.OutcomeInfraFailure
	return q.retryCaseB(ctx, f, RetryRequest{
		Final: Final{
			JobID:       id,
			Outcome:     o,
			Termination: o.Termination(),
			ErrName:     o.ErrName(),
		},
		RepoID:          row.repoID,
		Priority:        row.priority,
		Reason:          row.reason,
		CheckedBranches: row.branches,
	})
}
