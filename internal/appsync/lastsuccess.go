package appsync

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/model"
)

// lastSuccessSQL is the end of the last App Sync without errors (Spec
// 10.4.5 plumbline_app_sync_last_success_timestamp_seconds), with the rule
// of syncRun.complete applied to task_history. It is the later of:
//   - the last app-sync row with the result success of an unscoped sync
//     (no installationId, installations or parentFireAt in the payload)
//     that is not the parent of batch children: no child names its fireAt;
//   - for each batch fire whose children all ended (none is left in the
//     task table) and no child that ended in the time of the fire failed,
//     the end of its last child.
const lastSuccessSQL = `WITH kids AS (
    SELECT (payload->>'parentFireAt')::timestamptz AS fire, completed_at, result
      FROM plumbline.task_history
     WHERE action = $1 AND payload ? 'parentFireAt'
    UNION ALL
    SELECT (payload->>'parentFireAt')::timestamptz, NULL, NULL
      FROM plumbline.task
     WHERE action = $1 AND payload ? 'parentFireAt'
), fires AS (
    SELECT fire, max(completed_at) AS done, bool_and(result IS NOT NULL) AS ended
      FROM kids
     GROUP BY fire
)
SELECT max(t) FROM (
    SELECT h.completed_at
      FROM plumbline.task_history h
     WHERE h.action = $1 AND h.result = 'success'
       AND NOT (h.payload ?| array['installationId', 'installations', 'parentFireAt'])
       AND NOT EXISTS (SELECT 1 FROM fires f WHERE f.fire = (h.payload->>'fireAt')::timestamptz)
    UNION ALL
    SELECT f.done
      FROM fires f
     WHERE f.ended
       AND NOT EXISTS (SELECT 1 FROM kids k
                        WHERE k.result <> 'success' AND k.completed_at BETWEEN f.fire AND f.done)
) AS x (t)`

// startupHistorySQL records the start-up App Sync, which runs inline and not
// as a task (Spec 4.2.7 step D), in task_history.
//
// Design choice: the start-up sync writes an app-sync row with the reason
// startup and the result success, so that the end of the last App Sync
// without errors is in the database for each path: a new leader after a
// failover or a rolling update runs no start-up sync (Spec 10.1.1 rule 8)
// and reads the value at the take (LastSuccess). The row ages out with the
// history TTL (Spec 3.6) like the other task rows.
const startupHistorySQL = `INSERT INTO plumbline.task_history
       (executor, type, action, reason, priority, added_at, attempts, result, id)
VALUES ($1, $2, $3, $4, $5, $6, 1, 'success', gen_random_uuid()::text)`

// Querier is the read of LastSuccess.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LastSuccess returns the end of the last App Sync without errors from
// task_history, and false when there is none. The controller sets
// plumbline_app_sync_last_success_timestamp_seconds with it at each lease
// take, before the export starts (Spec 10.4.5, Spec 10.5.1
// PlumblineAppSyncStale).
func LastSuccess(ctx context.Context, q Querier) (time.Time, bool, error) {
	var t *time.Time
	if err := q.QueryRow(ctx, lastSuccessSQL, string(model.TaskAppSync)).Scan(&t); err != nil {
		return time.Time{}, false, err
	}
	if t == nil {
		return time.Time{}, false, nil
	}
	return *t, true, nil
}

// recordStartup writes the history row of a successful start-up sync that
// began at start.
func recordStartup(ctx context.Context, tx pgx.Tx, start time.Time) error {
	a := model.TaskAppSync
	_, err := tx.Exec(ctx, startupHistorySQL, string(a.Executor()), string(model.TaskInternal), string(a),
		string(model.TaskReasonStartup), a.Priority(), start)
	return err
}
