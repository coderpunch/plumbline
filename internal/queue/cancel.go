package queue

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
)

// The SQL of Spec 3.3.9, verbatim. The history inserts run through
// writeHistory, which writes job.finished for each moved row when a sink
// takes typed events (Spec 7.9).
const (
	cancelPendingSQL = `WITH c AS (
    DELETE FROM plumbline.job WHERE id = $1 AND state = 'pending' RETURNING *
)
INSERT INTO plumbline.job_history
       (id, repo_id, reason, priority, added_at, completed_at, attempts, checked_branches,
        requested_by, trigger_ref, outcome, termination, error_name)
SELECT id, repo_id, reason, priority, added_at, now(), attempts, checked_branches,
       $2::text, trigger_ref, 'cancelled', 'purged', 'cancelled'
  FROM c`

	requestCancelSQL = `INSERT INTO plumbline.job_cancel (job_id, requested_by) VALUES ($1, $2) ON CONFLICT DO NOTHING`

	systemCancelSQL = `INSERT INTO plumbline.job_cancel (job_id, requested_by, reason)
SELECT j.id, 'system:app-sync', $2::text
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
 WHERE j.state <> 'pending'
   AND (($3 = 'org' AND r.org_id = $1) OR ($3 = 'repo' AND r.id = $1))
ON CONFLICT DO NOTHING`

	purgeSQL = `WITH p AS (
    DELETE FROM plumbline.job j
     USING plumbline.repo r, plumbline.org o
     WHERE j.repo_id = r.id AND r.org_id = o.id AND j.state = 'pending'
       AND (r.state = 'removed' OR NOT r.enabled OR NOT o.enabled OR o.suspended)
    RETURNING j.*
)
INSERT INTO plumbline.job_history
       (id, repo_id, reason, priority, added_at, completed_at, attempts, checked_branches,
        requested_by, trigger_ref, outcome, termination, error_name)
SELECT id, repo_id, reason, priority, added_at, now(), attempts, checked_branches,
       $1::text, trigger_ref, 'purged', 'purged', 'purged'
  FROM p`

	// purgeOrgSQL is the purge of Spec 3.3.9 for one organization ($2),
	// with removed_at of the organization: App Sync moves the pending
	// entries of the removed, disabled or suspended repositories of one
	// organization into job_history with outcome purged (Spec 4.3.1,
	// Spec 4.3.4, Spec 4.3.5).
	purgeOrgSQL = `WITH p AS (
    DELETE FROM plumbline.job j
     USING plumbline.repo r, plumbline.org o
     WHERE j.repo_id = r.id AND r.org_id = o.id AND j.state = 'pending' AND o.id = $2
       AND (r.state = 'removed' OR NOT r.enabled OR NOT o.enabled OR o.suspended OR o.removed_at IS NOT NULL)
    RETURNING j.*
)
INSERT INTO plumbline.job_history
       (id, repo_id, reason, priority, added_at, completed_at, attempts, checked_branches,
        requested_by, trigger_ref, outcome, termination, error_name)
SELECT id, repo_id, reason, priority, added_at, now(), attempts, checked_branches,
       $1::text, trigger_ref, 'purged', 'purged', 'purged'
  FROM p`
)

// cancelOfSQL reads the cancel request of one job.
const cancelOfSQL = `SELECT reason FROM plumbline.job_cancel WHERE job_id = $1`

// cancelRequested returns a *CancelRequestedError if the job has a cancel
// request (Spec 3.3.9). Release and Retry run it before they put an active
// row back to pending.
func cancelRequested(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	var reason string
	err := tx.QueryRow(ctx, cancelOfSQL, id).Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &CancelRequestedError{Reason: model.CancelRequestReason(reason)}
}

// pendingCancelsSQL finds the pending rows with a cancel request
// (PendingCancelResolver). FOR UPDATE OF j: a concurrent cancel of the
// pending entry waits, and then the cancel below changes no row.
const pendingCancelsSQL = `SELECT j.id, c.requested_by
  FROM plumbline.job_cancel c
  JOIN plumbline.job j ON j.id = c.job_id AND j.state = 'pending'
 ORDER BY c.requested_at, j.id
   FOR UPDATE OF j`

// deleteCancelSQL deletes the request of a job (Spec 3.6.2).
const deleteCancelSQL = `DELETE FROM plumbline.job_cancel WHERE job_id = $1`

// ResolvePendingCancels implements PendingCancelResolver.
func (q *PG) ResolvePendingCancels(ctx context.Context, f Fence) (int, error) {
	var n int
	err := q.fenced(ctx, WriteTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
		n = 0
		rows, err := tx.Query(ctx, pendingCancelsSQL)
		if err != nil {
			return err
		}
		type req struct {
			id    uuid.UUID
			actor string
		}
		var reqs []req
		for rows.Next() {
			var r req
			if err := rows.Scan(&r.id, &r.actor); err != nil {
				rows.Close()
				return err
			}
			reqs = append(reqs, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range reqs {
			moved, err := q.writeHistory(ctx, tx, cancelPendingSQL, r.id, r.actor)
			if err != nil {
				return err
			}
			if moved == 0 {
				continue
			}
			if _, err := tx.Exec(ctx, deleteCancelSQL, r.id); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// CancelPending implements Queue (Spec 3.3.9): it moves a pending job into
// history. It returns false if the job is not pending (no row, or active).
func (q *PG) CancelPending(ctx context.Context, id uuid.UUID, actor string) (bool, error) {
	if actor == "" {
		return false, fmt.Errorf("%w: cancel without an actor", ErrInvalid)
	}
	var n int64
	err := inTx(ctx, q.pool, WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		n, err = q.writeHistory(ctx, tx, cancelPendingSQL, id, actor)
		return err
	})
	return n > 0, err
}

// jobRowSQL finds the row of a job, in any state (RequestCancel).
const jobRowSQL = `SELECT 1 FROM plumbline.job WHERE id = $1`

// RequestCancel implements Queue (Spec 3.3.9, Spec 5.10.1): a cancel request
// with the reason user for an active job, and a wake-up of the controller.
func (q *PG) RequestCancel(ctx context.Context, id uuid.UUID, actor string) error {
	if actor == "" {
		return fmt.Errorf("%w: cancel request without an actor", ErrInvalid)
	}
	return inTx(ctx, q.pool, WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
		// The job lock waits for a repository cache upload in its write (Spec 7.5).
		if err := LockJob(ctx, tx, id); err != nil {
			return err
		}
		// Spec 7.4 "Cancel", Spec 3.6: a finished job gets no request
		// row; finalize deletes the request rows of the job.
		//
		// Design choice: a check of the job row after the job lock and
		// before the verbatim insert of Spec 3.3.9. Finalize takes the job
		// lock too, so a finalize that came first has committed and left
		// no row (ErrNoJobRow), and a later finalize waits for this commit,
		// and its delete of job_cancel then sees the new row. (FOR SHARE is
		// not possible: the row-level security of Spec 3.2.12 lets
		// plumbline_api lock only pending rows.)
		var one int
		err := tx.QueryRow(ctx, jobRowSQL, id).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoJobRow
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, requestCancelSQL, id, actor); err != nil {
			return err
		}
		return notify(ctx, tx, ChannelJobs, "cancel")
	})
}

// RequestSystemCancel implements Queue (Spec 3.3.9, ADR-026): one fenced
// transaction that inserts a request for each active job of the
// organization or repository. It returns the number of new requests.
//
// Design choice: it sends the same wake-up as a user cancel, so that the
// cancel path of Spec 5.10.1 needs one signal for both.
func (q *PG) RequestSystemCancel(ctx context.Context, f Fence, scope string, id int64, reason string) (int, error) {
	r := model.CancelRequestReason(reason)
	if (scope != SystemCancelOrg && scope != SystemCancelRepo) || !r.System() {
		return 0, fmt.Errorf("%w: system cancel with scope %q and reason %q", ErrInvalid, scope, reason)
	}
	var n int64
	err := q.fenced(ctx, WriteTimeout, f, func(ctx context.Context, tx pgx.Tx) error {
		// The job locks wait for the repository cache uploads in their write (Spec 7.5).
		if _, err := tx.Exec(ctx, systemJobLockSQL, id, scope); err != nil {
			return err
		}
		ct, err := tx.Exec(ctx, systemCancelSQL, id, reason, scope)
		if err != nil {
			return err
		}
		n = ct.RowsAffected()
		if n == 0 {
			return nil
		}
		return notify(ctx, tx, ChannelJobs, "cancel")
	})
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// PurgePending implements Queue (Spec 3.3.9, EE-049, U-17): it moves the
// pending rows of removed, disabled or suspended repositories into history.
// It never changes an active row. It returns the number of rows moved.
func (q *PG) PurgePending(ctx context.Context, actor string) (int, error) {
	if actor == "" {
		return 0, fmt.Errorf("%w: purge without an actor", ErrInvalid)
	}
	var n int64
	err := inTx(ctx, q.pool, WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		n, err = q.PurgePendingTx(ctx, tx, actor)
		return err
	})
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// PurgePendingTx implements Queue: the purge SQL of Spec 3.3.9 in the
// transaction of the caller (Design choice: M3 Q-34). The purge task writes
// the jobs.purge audit row with the count in the same transaction.
func (q *PG) PurgePendingTx(ctx context.Context, tx pgx.Tx, actor string) (int64, error) {
	if actor == "" {
		return 0, fmt.Errorf("%w: purge without an actor", ErrInvalid)
	}
	if tx == nil {
		return 0, fmt.Errorf("%w: purge without a transaction", ErrInvalid)
	}
	return q.writeHistory(ctx, tx, purgeSQL, actor)
}

// OrgPurger is the purge of one organization (Spec 4.3.1, Spec 4.3.4,
// Spec 4.3.5). *PG implements it.
//
// Design choice: not in the Go block of Spec 3.3.12, and a separate
// interface so that the implementations of Queue stay as they are.
type OrgPurger interface {
	PurgeOrg(ctx context.Context, f Fence, tx pgx.Tx, orgID int64, actor string) (int, error)
}

var (
	_ OrgPurger             = (*PG)(nil)
	_ PendingCancelResolver = (*PG)(nil)
)

// PurgeOrg moves the pending rows of the removed, disabled or suspended
// repositories of one organization, or of all its repositories if the
// organization is removed, disabled or suspended, into history with outcome
// purged. It never changes an active row and returns the number of rows
// moved. [controller]
//
// With tx nil it runs in its own fenced transaction. A caller that passes
// tx runs it in that transaction, which must be a fenced transaction of
// the same fence (as with the tx of Enqueue); App Sync passes the
// transaction of its organization change.
func (q *PG) PurgeOrg(ctx context.Context, f Fence, tx pgx.Tx, orgID int64, actor string) (int, error) {
	if actor == "" || orgID <= 0 {
		return 0, fmt.Errorf("%w: purge of organization %d with actor %q", ErrInvalid, orgID, actor)
	}
	var n int64
	run := func(ctx context.Context, tx pgx.Tx) error {
		var err error
		n, err = q.writeHistory(ctx, tx, purgeOrgSQL, actor, orgID)
		return err
	}
	var err error
	if tx == nil {
		err = q.fenced(ctx, WriteTimeout, f, run)
	} else {
		err = run(ctx, tx)
	}
	if err != nil {
		return 0, err
	}
	return int(n), nil
}
