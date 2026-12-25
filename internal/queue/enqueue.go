package queue

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
)

// enqueueSQL is the upsert of Spec 3.3.2, verbatim. The merged
// checkedBranches list keeps the first model.MaxCheckedBranches items of
// the sorted union (ORDER BY b LIMIT 100).
const enqueueSQL = `INSERT INTO plumbline.job AS j
       (id, repo_id, reason, priority, checked_branches, not_before, requested_by, trigger_ref)
VALUES ($1, $2, $3, $4, $5::text[], now() + make_interval(secs => $6), $7, $8)
ON CONFLICT (repo_id) WHERE state = 'pending' DO UPDATE
   SET priority         = GREATEST(j.priority, EXCLUDED.priority),
       reason           = CASE WHEN EXCLUDED.priority > j.priority
                               THEN EXCLUDED.reason ELSE j.reason END,
       checked_branches = ARRAY(SELECT DISTINCT b
                                  FROM unnest(j.checked_branches || EXCLUDED.checked_branches) AS b
                                 ORDER BY b LIMIT 100),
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
	// Spec 3.3.2 $5: the caller gives at most 100 items, each in the bounds
	// of Spec 7.3.2. The insert stores $5 without a LIMIT, so a list out of
	// bounds is refused here.
	if len(r.CheckedBranches) > model.MaxCheckedBranches ||
		slices.ContainsFunc(r.CheckedBranches, func(b string) bool { return !model.ValidCheckedBranch(b) }) {
		return EnqueueResult{}, fmt.Errorf("%w: enqueue of repository %d with %d checked branches out of the bounds of Spec 7.3.2",
			ErrInvalid, r.RepoID, len(r.CheckedBranches))
	}
	if tx == nil {
		var res EnqueueResult
		err := inTx(ctx, q.pool, EnqueueTimeout, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			res, err = q.enqueue(ctx, tx, r)
			return err
		})
		return res, err
	}
	return q.enqueue(ctx, tx, r)
}

func (q *PG) enqueue(ctx context.Context, tx pgx.Tx, r EnqueueRequest) (EnqueueResult, error) {
	var (
		res               EnqueueResult
		inserted, changed bool
	)
	branches, err := sortedBranches(ctx, tx, r.CheckedBranches)
	if err != nil {
		return EnqueueResult{}, err
	}
	err = tx.QueryRow(ctx, enqueueSQL, uuid.New(), r.RepoID, r.Reason, r.Priority,
		branches, seconds(r.Delay), nullText(r.RequestedBy), nullText(r.TriggerRef),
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
	// Spec 7.9: job.queued in the transaction of the upsert, for the
	// results inserted and updated.
	if err := q.writeQueued(ctx, tx, r.RepoID, res); err != nil {
		return EnqueueResult{}, err
	}
	// Spec 3.3.2: one wake-up at commit; equal payloads of one transaction
	// give one notification.
	if err := notify(ctx, tx, ChannelJobs, "enqueue"); err != nil {
		return EnqueueResult{}, err
	}
	return res, nil
}

// sortBranchesSQL sorts a list and drops its duplicates with the same
// expression as the update path of enqueueSQL, so the order follows the
// collation of the database in both paths.
const sortBranchesSQL = `SELECT ARRAY(SELECT DISTINCT b FROM unnest($1::text[]) AS b ORDER BY b)`

// sortedBranches is $5 of the enqueue: the list sorted and without
// duplicates, and an empty array for none. Spec 3.3.2: "The checkedBranches
// lists merge into one sorted list without duplicates". The update path of
// the statement writes this form; the insert stores $5 as it is. Thus,
// without this step, the next equal request reports a change.
//
// Design choice: the sort runs in the database (one more statement, only
// for a list of two or more), because the order of ORDER BY depends on the
// collation of the database and a Go sort uses the byte order.
func sortedBranches(ctx context.Context, tx pgx.Tx, b []string) ([]string, error) {
	if len(b) < 2 {
		return slices.Clone(textArray(b)), nil
	}
	var out []string
	if err := tx.QueryRow(ctx, sortBranchesSQL, b).Scan(&out); err != nil {
		return nil, err
	}
	return out, nil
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
