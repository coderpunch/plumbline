package dispatch

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/model"
)

// Content-creation windows of Spec 6.7.
const (
	contentWindowMinute = 60 * time.Second
	contentWindowHour   = 3600 * time.Second
	// stateReadTimeout bounds the reads of one pass.
	// Design choice: Spec 3.3.12 gives no timeout for these reads; it is
	// queue.WriteTimeout, the timeout of the other short statements.
	stateReadTimeout = 10 * time.Second
)

// The reads of one pass. They need no fence: they write nothing, and the
// claim checks the fence (Spec 4.9.5).
const (
	// The pool_check rows of the pools (Spec 5.16.3). The current checksum
	// is matched in Go.
	poolCheckSQL = `SELECT pool, config_checksum, state FROM plumbline.pool_check WHERE pool = ANY ($1::text[])`

	// The content_created sums of the jobs of each organization that ended
	// in the two windows (Spec 6.7). On GitHub one organization has one
	// installation (Spec 6.7).
	//
	// Design choice: the end of a job is job_attempt.ended_at, which the
	// finalize sets (Spec 3.3.7); the row of job_result is the one of the
	// same attempt.
	contentSQL = `SELECT o.id, o.name,
       coalesce(sum(r.content_created) FILTER (WHERE a.ended_at > now() - make_interval(secs => $1)), 0)::int,
       coalesce(sum(r.content_created), 0)::int
  FROM plumbline.job_result r
  JOIN plumbline.job_attempt a ON a.job_id = r.job_id AND a.attempt = r.attempt
  JOIN plumbline.repo p ON p.id = r.repo_id
  JOIN plumbline.org o ON o.id = p.org_id
 WHERE a.ended_at > now() - make_interval(secs => $2)
   AND r.content_created > 0
 GROUP BY o.id, o.name`

	// Is any organization held by the GitHub budget (Spec 6.7)? The claim
	// has the condition itself; this read only sets the metric.
	rateHoldSQL = `SELECT EXISTS (SELECT 1 FROM plumbline.org
                WHERE rate_hold_until > now() AND enabled AND NOT suspended)`

	// The active entries by pool and state (Spec 10.4.5).
	activeSQL = `SELECT pool, state, count(*)::int FROM plumbline.job
 WHERE state <> 'pending' GROUP BY pool, state`
	// oldestActiveSQL is the age of the oldest active entry (Spec 10.4.5):
	// an active row is a claimed row, and the CHECK of Spec 3.2.6 makes
	// claimed_at not NULL exactly then.
	oldestActiveSQL = `SELECT coalesce(extract(epoch FROM now() - min(claimed_at)), 0)::float8
  FROM plumbline.job WHERE state <> 'pending'`
)

// PGState is the StateReader on PostgreSQL. It needs the role
// plumbline_controller (Spec 3.2.12).
type PGState struct {
	Pool *pgxpool.Pool
}

// Read implements StateReader: one read-only transaction.
func (s PGState) Read(ctx context.Context, checksums map[string]string) (State, error) {
	ctx, cancel := context.WithTimeout(ctx, stateReadTimeout)
	defer cancel()
	st := State{PoolChecks: map[string]model.PoolCheckState{}, Active: map[PoolState]int{}}
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		pools := make([]string, 0, len(checksums))
		for p := range checksums {
			pools = append(pools, p)
		}
		rows, err := tx.Query(ctx, poolCheckSQL, pools)
		if err != nil {
			return err
		}
		for rows.Next() {
			var pool, sum string
			var state model.PoolCheckState
			if err := rows.Scan(&pool, &sum, &state); err != nil {
				rows.Close()
				return err
			}
			if checksums[pool] == sum {
				st.PoolChecks[pool] = state
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		rows, err = tx.Query(ctx, contentSQL, contentWindowMinute.Seconds(), contentWindowHour.Seconds())
		if err != nil {
			return err
		}
		for rows.Next() {
			var c OrgContent
			if err := rows.Scan(&c.OrgID, &c.Org, &c.LastMinute, &c.LastHour); err != nil {
				rows.Close()
				return err
			}
			st.Content = append(st.Content, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		if err := tx.QueryRow(ctx, rateHoldSQL).Scan(&st.RateHold); err != nil {
			return err
		}

		if err := tx.QueryRow(ctx, oldestActiveSQL).Scan(&st.OldestActive); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, activeSQL)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k PoolState
			var n int
			if err := rows.Scan(&k.Pool, &k.State, &n); err != nil {
				return err
			}
			st.Active[k] = n
		}
		return rows.Err()
	})
	if err != nil {
		return State{}, err
	}
	return st, nil
}
