// Package aggregate holds the organization aggregate of Spec 7.6
// "LibYears" (U-28, U-49): the recompute query of one organization and the
// list of the organizations for the task rollup-repair.
//
// Three writers run the query: the ingest in step 7 (plumbline-api), the
// finalize after the update of repo.status (Spec 3.3.7) and the task
// rollup-repair (plumbline-controller). The query sums only checked
// columns and the controller grants of Spec 3.2.12; this package parses no
// job data and imports no decoder, so the controller can link it (ST-15,
// ADR-013).
package aggregate

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// OrgSQL is the recompute of one organization of Spec 7.6 "LibYears",
// verbatim except that each table name has the schema plumbline. $1 is
// org.id.
//
// Design decision, ADR-040: libYears.managers keeps 200 names and adds the
// others to the name other. Each repository can have 200 names of its own,
// so the value would grow with the repositories, and each reader of the
// organization decodes it. The names that the most repositories have come
// first, then those with the largest sums: one hostile repository can give
// the largest value to 200 names, and they must not hide the other names.
const OrgSQL = `WITH r AS (
  SELECT rp.id, rp.status, rp.state, rr.libyears
    FROM plumbline.repo rp
    LEFT JOIN plumbline.repo_report rr ON rr.repo_id = rp.id
   WHERE rp.org_id = $1
),
i AS (SELECT * FROM r WHERE state = 'installed'),
pr AS (
  SELECT count(*) FILTER (WHERE p.state = 'open')   AS open,
         count(*) FILTER (WHERE p.state = 'merged') AS merged,
         count(*) FILTER (WHERE p.ignored)          AS ignored,
         count(*)                                   AS total
    FROM plumbline.pull_request p JOIN i ON i.id = p.repo_id
)
INSERT INTO plumbline.org_aggregate (org_id, repo_counts, status_counts, pr_counts, libyears, updated_at)
SELECT $1,
       jsonb_build_object(
         'installed',   (SELECT count(*) FROM r WHERE state = 'installed'),
         'uninstalled', (SELECT count(*) FROM r WHERE state = 'removed'),
         'total',       (SELECT count(*) FROM r)),
       (SELECT coalesce(jsonb_object_agg(s, n), '{}'::jsonb)
                 || jsonb_build_object('total', coalesce(sum(n), 0))
          FROM (SELECT CASE status WHEN 'new' THEN 'unknown'
                                   WHEN 'kernel-out-of-memory' THEN 'resource-limit'
                                   ELSE status END AS s,
                       count(*) AS n
                  FROM i GROUP BY 1) c),
       (SELECT to_jsonb(pr) FROM pr),
       jsonb_build_object(
         'libYears', jsonb_build_object(
            'total',    (SELECT coalesce(sum((libyears -> 'libYears' ->> 'total')::numeric), 0) FROM i),
            'managers', (SELECT coalesce(jsonb_object_agg(k, v), '{}'::jsonb) FROM (
                           SELECT CASE WHEN n <= 200 THEN key ELSE 'other' END AS k, sum(v) AS v
                             FROM (SELECT m.key, sum(m.value::numeric) AS v,
                                          row_number() OVER (ORDER BY count(*) DESC, sum(m.value::numeric) DESC, m.key) AS n
                                     FROM i, jsonb_each_text(i.libyears -> 'libYears' -> 'managers') m
                                    GROUP BY m.key) s
                            GROUP BY 1) x)),
         'dependencyStatus', jsonb_build_object(
            'outdated', (SELECT coalesce(sum((libyears -> 'dependencyStatus' ->> 'outdated')::int), 0) FROM i),
            'total',    (SELECT coalesce(sum((libyears -> 'dependencyStatus' ->> 'total')::int), 0) FROM i))),
       now()
ON CONFLICT (org_id) DO UPDATE
   SET repo_counts   = EXCLUDED.repo_counts,
       status_counts = EXCLUDED.status_counts,
       pr_counts     = EXCLUDED.pr_counts,
       libyears      = EXCLUDED.libyears,
       updated_at    = EXCLUDED.updated_at`

// Execer is the part of a transaction that RecomputeOrg uses.
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// orgLockSQL takes the organization lock of the aggregate until the
// transaction ends. Under READ COMMITTED, OrgSQL computes the new row from
// the snapshot of its statement start; without the lock, a recompute that
// then waits for the org_aggregate row of a concurrent writer of the same
// organization would overwrite the committed result of that writer with
// sums that miss its change (Spec 7.6: "The status counts then follow each
// job end"). The lock is its own statement, so OrgSQL takes its snapshot
// after the lock is held.
//
// Design choice: the two-key form pg_advisory_xact_lock(int4, int4), with
// the first key 1886151015 (the bytes "plag") and the second the low 32
// bits of org.id. It needs no table grant, so plumbline_api (ingest step
// 7) and plumbline_controller (finalize, rollup-repair) both take it. Each
// writer takes it as the last lock of its transaction and holds no other
// organization lock, so it adds no deadlock. Two organizations with the
// same low 32 bits only wait for each other.
const orgLockSQL = `SELECT pg_advisory_xact_lock(1886151015, $1::bigint::bit(32)::int4)`

// orgExistsSQL guards the insert of OrgSQL against an organization that the
// retention deleted after the caller read its ID (the foreign key of
// org_aggregate would fail the transaction).
const orgExistsSQL = `SELECT EXISTS (SELECT 1 FROM plumbline.org WHERE id = $1)`

// RecomputeOrg runs OrgSQL for the organization orgID in the transaction of
// the caller (Spec 7.6: the ingest in step 7, the finalize after the update
// of repo.status, the task rollup-repair). An organization without a row
// writes nothing. It first takes the organization lock (orgLockSQL), so
// the writers of one organization run the query one after the other.
//
// Design choice: the existence check is a plain read, not a row lock, so
// that the role plumbline_api, which has only SELECT on org, can run it.
func RecomputeOrg(ctx context.Context, tx Execer, orgID int64) error {
	if _, err := tx.Exec(ctx, orgLockSQL, orgID); err != nil {
		return fmt.Errorf("aggregate: locking organization %d: %w", orgID, err)
	}
	var exists bool
	if err := tx.QueryRow(ctx, orgExistsSQL, orgID).Scan(&exists); err != nil {
		return fmt.Errorf("aggregate: reading organization %d: %w", orgID, err)
	}
	if !exists {
		return nil
	}
	if _, err := tx.Exec(ctx, OrgSQL, orgID); err != nil {
		return fmt.Errorf("aggregate: recompute of organization %d: %w", orgID, err)
	}
	return nil
}

// Querier is the part of a pool or a transaction that OrgIDs uses.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// orgIDsSQL lists every org row: the task rollup-repair recomputes also a
// removed organization until the retention deletes its row (Spec 7.6).
const orgIDsSQL = `SELECT id FROM plumbline.org ORDER BY id`

// OrgIDs returns the ID of each org row, in ID order.
func OrgIDs(ctx context.Context, q Querier) ([]int64, error) {
	rows, err := q.Query(ctx, orgIDsSQL)
	if err != nil {
		return nil, fmt.Errorf("aggregate: listing the organizations: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("aggregate: listing the organizations: %w", err)
	}
	return ids, nil
}
