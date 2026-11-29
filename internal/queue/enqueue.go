package queue

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
)

// enqueueSQL is the upsert of Spec 3.3.2, verbatim.
const enqueueSQL = `INSERT INTO plumbline.job AS j
       (id, repo_id, reason, priority, checked_branches, not_before, requested_by, trigger_ref)
VALUES ($1, $2, $3, $4, $5::text[], now() + make_interval(secs => $6), $7, $8)
ON CONFLICT (repo_id) WHERE state = 'pending' DO UPDATE
   SET priority         = GREATEST(j.priority, EXCLUDED.priority),
       reason           = CASE WHEN EXCLUDED.priority > j.priority
                               THEN EXCLUDED.reason ELSE j.reason END,
       checked_branches = ARRAY(SELECT DISTINCT b
                                  FROM unnest(j.checked_branches || EXCLUDED.checked_branches) AS b
                                 ORDER BY b),
       not_before       = LEAST(j.not_before, EXCLUDED.not_before)
RETURNING new.id,
          old.id IS NULL AS inserted,
          (old.priority         IS DISTINCT FROM new.priority
           OR old.not_before    IS DISTINCT FROM new.not_before
           OR old.checked_branches IS DISTINCT FROM new.checked_branches) AS changed`

// countSQL is the count query of Spec 3.3.5, verbatim.
const countSQL = `SELECT o.tenant_id, j.pool, count(*) AS active
  FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id
  JOIN plumbline.org  o ON o.id = r.org_id
 WHERE j.state <> 'pending'
 GROUP BY GROUPING SETS ((o.tenant_id), (j.pool), ())`

// Enqueue implements Queue (Spec 3.3.2). It runs in tx, so that the caller
// can run it with its other writes: the inbox worker with the update of the
// inbox row, a controller task inside its fence. A nil tx runs the enqueue
// in its own transaction with EnqueueTimeout.
//
// Design choice: the nil tx is a convenience of the API handlers that enqueue
// one job alone.
func (q *PG) Enqueue(ctx context.Context, tx pgx.Tx, r EnqueueRequest) (EnqueueResult, error) {
	if !model.Reason(r.Reason).Valid() || r.Priority < 0 || r.Delay < 0 || r.RepoID <= 0 {
		return EnqueueResult{}, fmt.Errorf("%w: enqueue of repository %d with reason %q, priority %d, delay %s",
			ErrInvalid, r.RepoID, r.Reason, r.Priority, r.Delay)
	}
	if tx == nil {
		var res EnqueueResult
		err := inTx(ctx, q.pool, EnqueueTimeout, func(tx pgx.Tx) error {
			var err error
			res, err = enqueue(ctx, tx, r)
			return err
		})
		return res, err
	}
	return enqueue(ctx, tx, r)
}

func enqueue(ctx context.Context, tx pgx.Tx, r EnqueueRequest) (EnqueueResult, error) {
	var (
		res               EnqueueResult
		inserted, changed bool
	)
	err := tx.QueryRow(ctx, enqueueSQL, uuid.New(), r.RepoID, r.Reason, r.Priority,
		textArray(r.CheckedBranches), seconds(r.Delay), nullText(r.RequestedBy), nullText(r.TriggerRef),
	).Scan(&res.JobID, &inserted, &changed)
	if err != nil {
		return EnqueueResult{}, err
	}
	switch {
	case inserted:
		res.Change = ChangeInserted
	case changed:
		res.Change = ChangeUpdated
	default:
		res.Change = ChangeUnchanged
	}
	// Spec 3.3.2: one wake-up at commit; equal payloads of one transaction
	// give one notification.
	if err := notify(ctx, tx, ChannelJobs, "enqueue"); err != nil {
		return EnqueueResult{}, err
	}
	return res, nil
}

// ActiveCounts implements Queue (Spec 3.3.5). A nil tx reads from the pool.
func (q *PG) ActiveCounts(ctx context.Context, tx pgx.Tx) (Counts, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if tx != nil {
		rows, err = tx.Query(ctx, countSQL)
	} else {
		rows, err = q.pool.Query(ctx, countSQL)
	}
	if err != nil {
		return Counts{}, err
	}
	defer rows.Close()
	c := Counts{ByTenant: map[string]int{}, ByPool: map[string]int{}}
	for rows.Next() {
		var (
			tenant, pool *string
			n            int
		)
		if err := rows.Scan(&tenant, &pool, &n); err != nil {
			return Counts{}, err
		}
		// An active row always has a tenant and a pool (CHECK of job), so a
		// NULL marks the grouping set.
		switch {
		case tenant != nil:
			c.ByTenant[*tenant] = n
		case pool != nil:
			c.ByPool[*pool] = n
		default:
			c.Total = n
		}
	}
	return c, rows.Err()
}
