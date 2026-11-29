package queue

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
)

// The SQL of Spec 3.3.9, verbatim.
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

// CancelPending implements Queue (Spec 3.3.9): it moves a pending job into
// history. It returns false if the job is not pending (no row, or active).
func (q *PG) CancelPending(ctx context.Context, id uuid.UUID, actor string) (bool, error) {
	if actor == "" {
		return false, fmt.Errorf("%w: cancel without an actor", ErrInvalid)
	}
	var n int64
	err := inTx(ctx, q.pool, WriteTimeout, func(tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, cancelPendingSQL, id, actor)
		n = ct.RowsAffected()
		return err
	})
	return n > 0, err
}

// RequestCancel implements Queue (Spec 3.3.9, Spec 5.10.1): a cancel request
// with the reason user for an active job, and a wake-up of the controller.
func (q *PG) RequestCancel(ctx context.Context, id uuid.UUID, actor string) error {
	if actor == "" {
		return fmt.Errorf("%w: cancel request without an actor", ErrInvalid)
	}
	return inTx(ctx, q.pool, WriteTimeout, func(tx pgx.Tx) error {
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
	err := q.fenced(ctx, WriteTimeout, f, func(tx pgx.Tx) error {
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
	err := inTx(ctx, q.pool, WriteTimeout, func(tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, purgeSQL, actor)
		n = ct.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// OrgPurger is the purge of one organization (Spec 4.3.1, Spec 4.3.4,
// Spec 4.3.5). *PG implements it.
//
// Design choice: not in the Go block of Spec 3.3.12, and a separate
// interface so that the implementations of Queue stay as they are.
type OrgPurger interface {
	PurgeOrg(ctx context.Context, f Fence, tx pgx.Tx, orgID int64, actor string) (int, error)
}

var _ OrgPurger = (*PG)(nil)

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
	run := func(tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, purgeOrgSQL, actor, orgID)
		n = ct.RowsAffected()
		return err
	}
	var err error
	if tx == nil {
		err = q.fenced(ctx, WriteTimeout, f, run)
	} else {
		err = run(tx)
	}
	if err != nil {
		return 0, err
	}
	return int(n), nil
}
