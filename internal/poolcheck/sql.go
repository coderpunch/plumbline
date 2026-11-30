package poolcheck

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
)

// The statements of the table pool_check (Spec 3.2, Spec 5.16.3). Each runs
// in a fenced transaction of the controller leader (Spec 3.4.3).
const (
	// The rows of the adoption (Spec 5.16.3, Spec 5.16.6): the rows of the
	// current checksums and each running row. The ages use the database
	// clock, so the retry times do not depend on the clock of this host.
	readRowsSQL = `SELECT pool, config_checksum, state, attempts,
       coalesce(extract(epoch FROM now() - started_at), 0)::float8,
       coalesce(extract(epoch FROM now() - finished_at), 0)::float8
  FROM plumbline.pool_check
 WHERE state = 'running' OR config_checksum = ANY ($1::text[])`

	// Spec 5.16.3, at the start of the controller: error gets pending and
	// attempts = 0. Design choice: exit_code and message of the old attempt
	// are cleared, so the API does not show an old error with pending.
	resetErrorSQL = `UPDATE plumbline.pool_check
   SET state = 'pending', attempts = 0, exit_code = NULL, message = NULL
 WHERE pool = $1 AND config_checksum = $2 AND state = 'error'`

	// resetErrorBeforeStartSQL is the reset of the first term of a process:
	// only an error row that ended before the process started. $3 is the
	// age of the process in seconds, so the start time is on the database
	// clock of finished_at (Spec 5.16.6: a leader change is not a start).
	resetErrorBeforeStartSQL = resetErrorSQL + `
   AND (finished_at IS NULL OR finished_at < now() - make_interval(secs => $3::float8))`

	// Spec 5.16.3: no row, insert a row with the state pending.
	insertSQL = `INSERT INTO plumbline.pool_check (pool, config_checksum) VALUES ($1, $2)
ON CONFLICT (pool, config_checksum) DO NOTHING`
	readRowSQL = `SELECT state, attempts FROM plumbline.pool_check WHERE pool = $1 AND config_checksum = $2`

	// Spec 5.16.3: pending or error to running when the Kubernetes API
	// accepted the Pod; attempts counts the accepted Pods.
	markRunningSQL = `UPDATE plumbline.pool_check
   SET state = 'running', attempts = attempts + 1, exit_code = NULL, message = NULL,
       started_at = now(), finished_at = NULL
 WHERE pool = $1 AND config_checksum = $2 AND state IN ('pending', 'error')
RETURNING attempts`

	// Spec 5.16.3, D-4: the rows that are not running, for the delete of
	// the rows of old checksums and of pools that are no longer configured.
	idleRowsSQL = `SELECT pool, config_checksum FROM plumbline.pool_check WHERE state <> 'running'`
	// The delete checks the state again: only the leader writes the table.
	deleteIdleRowSQL = `DELETE FROM plumbline.pool_check
 WHERE pool = $1 AND config_checksum = $2 AND state <> 'running'`

	// Spec 5.16.5: the result of the attempt, in one fenced transaction.
	finishSQL = `UPDATE plumbline.pool_check
   SET state = $3, exit_code = $4, message = $5, finished_at = now()
 WHERE pool = $1 AND config_checksum = $2 AND state = 'running'
RETURNING attempts`
)

// errRowChanged is the answer of a write whose row is not in the expected
// state. Only the leader writes the table, so this is a bug or a manual
// change of the row.
var errRowChanged = errors.New("poolcheck: the pool_check row is not in the expected state")

// row is one row of readRowsSQL.
type row struct {
	pool, sum   string
	state       model.PoolCheckState
	attempts    int
	startedAge  time.Duration // now() - started_at, 0 for NULL
	finishedAge time.Duration // now() - finished_at, 0 for NULL
}

func readRows(ctx context.Context, tx pgx.Tx, sums []string) ([]row, error) {
	rows, err := tx.Query(ctx, readRowsSQL, sums)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		var r row
		var started, finished float64
		if err := rows.Scan(&r.pool, &r.sum, &r.state, &r.attempts, &started, &finished); err != nil {
			return nil, err
		}
		r.startedAge = seconds(started)
		r.finishedAge = seconds(finished)
		out = append(out, r)
	}
	return out, rows.Err()
}

func seconds(s float64) time.Duration {
	if s < 0 {
		return 0
	}
	return time.Duration(s * float64(time.Second))
}

// insertRow inserts the pending row of a new checksum and returns the row
// as it is then.
func insertRow(ctx context.Context, tx pgx.Tx, pool, sum string) (model.PoolCheckState, int, error) {
	if _, err := tx.Exec(ctx, insertSQL, pool, sum); err != nil {
		return "", 0, err
	}
	var state model.PoolCheckState
	var attempts int
	err := tx.QueryRow(ctx, readRowSQL, pool, sum).Scan(&state, &attempts)
	return state, attempts, err
}

func markRunning(ctx context.Context, tx pgx.Tx, pool, sum string) (int, error) {
	var attempts int
	err := tx.QueryRow(ctx, markRunningSQL, pool, sum).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errRowChanged
	}
	return attempts, err
}

func finish(ctx context.Context, tx pgx.Tx, pool, sum string, e ending) (int, error) {
	var msg *string
	if m := clipMessage(e.message); m != "" {
		msg = &m
	}
	var attempts int
	err := tx.QueryRow(ctx, finishSQL, pool, sum, string(e.state), e.exit, msg).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errRowChanged
	}
	return attempts, err
}

// rowKey is the key of a pool_check row.
type rowKey struct{ pool, sum string }

func readIdleRows(ctx context.Context, tx pgx.Tx) ([]rowKey, error) {
	rows, err := tx.Query(ctx, idleRowsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rowKey
	for rows.Next() {
		var k rowKey
		if err := rows.Scan(&k.pool, &k.sum); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func deleteIdleRow(ctx context.Context, tx pgx.Tx, pool, sum string) (int64, error) {
	tag, err := tx.Exec(ctx, deleteIdleRowSQL, pool, sum)
	return tag.RowsAffected(), err
}
