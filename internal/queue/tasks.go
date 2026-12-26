package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
)

// The task SQL of Spec 3.3.10, verbatim.
const (
	// taskAddSQL: the insert with the dedup clause of Spec 3.3.10. The spec
	// gives the clause, not the column list; the columns are those of
	// NewTask.
	taskAddSQL = `INSERT INTO plumbline.task
       (executor, type, action, reason, priority, org_id, repositories, payload, dedup_key, not_before)
VALUES ($1, $2, $3, $4, $5, $6, $7::text[], $8::jsonb, $9, now() + make_interval(secs => $10))
ON CONFLICT (dedup_key) WHERE state = 'pending' AND dedup_key IS NOT NULL DO NOTHING
RETURNING id`
	taskPendingIDSQL = `SELECT id FROM plumbline.task WHERE dedup_key = $1 AND state = 'pending'`

	// taskClaimSQL is the claim of Spec 3.3.10.
	// Design choice: RETURNING names the columns of taskRow instead of
	// the t.* of the spec SQL. pgx.RowToStructByName refuses a row column
	// that has no struct field, so with t.* a nullable column that a later
	// expand migration adds to plumbline.task would break every claim of
	// the binary of the release before (Spec 3.7.4, Spec 3.7.5).
	taskClaimSQL = `UPDATE plumbline.task t
   SET state = 'running', claimed_by = $2, attempts = t.attempts + 1,
       lease_until = now() + make_interval(secs => $3)
 WHERE t.id = (
       SELECT id FROM plumbline.task
        WHERE executor = $1 AND not_before <= now() AND action <> ALL ($4::text[])
          AND (state = 'pending' OR (state = 'running' AND lease_until < now()))
        ORDER BY priority DESC, added_at, id
        LIMIT 1
          FOR UPDATE SKIP LOCKED)
RETURNING t.id, t.executor, t.type, t.action, t.reason, t.priority, t.org_id, t.repositories, t.payload,
          t.dedup_key, t.state, t.added_at, t.not_before, t.attempts, t.claimed_by, t.lease_until, t.last_error`

	taskRenewSQL = `UPDATE plumbline.task SET lease_until = now() + make_interval(secs => $3)
 WHERE id = $1 AND claimed_by = $2 AND state = 'running'`

	taskAttemptsSQL = `SELECT attempts FROM plumbline.task
 WHERE id = $1 AND claimed_by = $2 AND state = 'running' FOR UPDATE`

	taskFailSQL = `UPDATE plumbline.task
   SET state = 'pending', claimed_by = NULL, lease_until = NULL, last_error = $3,
       not_before = now() + LEAST(interval '30 seconds' * power(2, attempts - 1),
                                  interval '15 minutes')
 WHERE id = $1 AND claimed_by = $2 AND state = 'running'`

	taskCompleteSQL = `WITH done AS (
    DELETE FROM plumbline.task WHERE id = $1 AND claimed_by = $2 RETURNING *
)
INSERT INTO plumbline.task_history
       (id, executor, type, action, reason, priority, org_id, repositories, payload,
        added_at, attempts, result, error)
SELECT id, executor, type, action, reason, priority, org_id, repositories, payload,
       added_at, attempts, $3::text, $4::text
  FROM done`
)

// ErrTaskNotHeld is the error of Fail and Complete when the holder no longer
// holds the task: its lease expired and another worker took it (Spec 3.3.10).
var ErrTaskNotHeld = errors.New("queue: the task is not held by this worker")

// PGTasks is the task queue of Spec 3.3.10 on PostgreSQL.
type PGTasks struct {
	pool   *pgxpool.Pool
	fencer leader.Fencer
	fence  *Fence // set by Fenced
}

var _ Tasks = (*PGTasks)(nil)

// NewTasks returns the task queue of pool. fencer is nil for plumbline-api;
// the controller passes its fencer and uses Fenced.
func NewTasks(pool *pgxpool.Pool, fencer leader.Fencer) *PGTasks {
	return &PGTasks{pool: pool, fencer: fencer}
}

// Fenced implements Tasks.
func (t *PGTasks) Fenced(f Fence) Tasks {
	return &PGTasks{pool: t.pool, fencer: t.fencer, fence: &f}
}

// run runs fn in one transaction with the call timeout d: behind the fence
// for a fenced queue. fn gets the context of the call (Spec 3.3.12).
func (t *PGTasks) run(ctx context.Context, d time.Duration, fn func(context.Context, pgx.Tx) error) error {
	if t.fence == nil {
		return inTx(ctx, t.pool, d, fn)
	}
	if t.fencer == nil {
		return ErrNotLeader
	}
	return fencedCall(ctx, t.fencer, d, *t.fence, fn)
}

// Add implements Tasks. It runs in tx (a nil tx runs in its own transaction).
// added is false if an open task with the same dedup_key waits; id is then
// the ID of that task.
//
// Design choice: Add never runs behind the fence of Fenced: a controller
// task insert runs in the fenced transaction of its caller.
func (t *PGTasks) Add(ctx context.Context, tx pgx.Tx, n NewTask) (string, bool, error) {
	if err := checkNewTask(n); err != nil {
		return "", false, err
	}
	if tx == nil {
		var (
			id    string
			added bool
		)
		err := inTx(ctx, t.pool, WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			id, added, err = addTask(ctx, tx, n)
			return err
		})
		return id, added, err
	}
	return addTask(ctx, tx, n)
}

func checkNewTask(n NewTask) error {
	if !n.Executor.Valid() || !n.Type.Valid() || !n.Action.Valid() || n.Reason == "" || n.Delay < 0 {
		return fmt.Errorf("%w: task %q of executor %q, type %q, reason %q", ErrInvalid, n.Action, n.Executor, n.Type, n.Reason)
	}
	if n.Payload != nil {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(n.Payload, &obj); err != nil || obj == nil {
			return fmt.Errorf("%w: task payload is not a JSON object", ErrInvalid)
		}
	}
	return nil
}

func addTask(ctx context.Context, tx pgx.Tx, n NewTask) (string, bool, error) {
	payload := "{}"
	if n.Payload != nil {
		payload = string(n.Payload)
	}
	var id string
	err := tx.QueryRow(ctx, taskAddSQL, string(n.Executor), string(n.Type), string(n.Action), n.Reason, n.Priority,
		n.OrgID, textArray(n.Repositories), payload, nullText(n.DedupKey), seconds(n.Delay)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// An open task with the same dedup_key does the work (Spec 4.10.1).
		err = tx.QueryRow(ctx, taskPendingIDSQL, n.DedupKey).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, nil
		}
		return id, false, err
	}
	if err != nil {
		return "", false, err
	}
	// I-06: the executor is the payload.
	if err := notify(ctx, tx, ChannelTasks, string(n.Executor)); err != nil {
		return "", false, err
	}
	return id, true, nil
}

// taskRow is the row of the claim: the columns of Spec 3.2.7 that
// taskClaimSQL returns by name.
type taskRow struct {
	ID           string     `db:"id"`
	Executor     string     `db:"executor"`
	Type         string     `db:"type"`
	Action       string     `db:"action"`
	Reason       string     `db:"reason"`
	Priority     int        `db:"priority"`
	OrgID        *int64     `db:"org_id"`
	Repositories []string   `db:"repositories"`
	Payload      []byte     `db:"payload"`
	DedupKey     *string    `db:"dedup_key"`
	State        string     `db:"state"`
	AddedAt      time.Time  `db:"added_at"`
	NotBefore    time.Time  `db:"not_before"`
	Attempts     int        `db:"attempts"`
	ClaimedBy    *string    `db:"claimed_by"`
	LeaseUntil   *time.Time `db:"lease_until"`
	LastError    *string    `db:"last_error"`
}

func (r taskRow) task() *Task {
	t := &Task{
		ID: r.ID, Executor: model.TaskExecutor(r.Executor), Type: model.TaskType(r.Type),
		Action: model.TaskAction(r.Action), Reason: r.Reason, Priority: r.Priority, OrgID: r.OrgID,
		Repositories: r.Repositories, Payload: json.RawMessage(r.Payload), DedupKey: textOf(r.DedupKey),
		State: model.TaskState(r.State), AddedAt: r.AddedAt, NotBefore: r.NotBefore, Attempts: r.Attempts,
		ClaimedBy: textOf(r.ClaimedBy), LastError: textOf(r.LastError),
	}
	if r.LeaseUntil != nil {
		t.LeaseUntil = *r.LeaseUntil
	}
	return t
}

// Claim implements Tasks: one task of the executor, or nil if none waits.
func (t *PGTasks) Claim(ctx context.Context, executor, holder string, lease time.Duration, except ...string) (*Task, error) {
	if !model.TaskExecutor(executor).Valid() || holder == "" || lease <= 0 {
		return nil, fmt.Errorf("%w: task claim of executor %q", ErrInvalid, executor)
	}
	if except == nil {
		except = []string{} // NULL would exclude each action
	}
	var out *Task
	err := t.run(ctx, ClaimTimeout, func(ctx context.Context, tx pgx.Tx) error {
		out = nil
		rows, err := tx.Query(ctx, taskClaimSQL, executor, holder, seconds(lease), except)
		if err != nil {
			return err
		}
		r, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[taskRow])
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = r.task()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Renew implements Tasks. false means that another worker took the task.
func (t *PGTasks) Renew(ctx context.Context, id, holder string, lease time.Duration) (bool, error) {
	if lease <= 0 {
		return false, fmt.Errorf("%w: task lease %s", ErrInvalid, lease)
	}
	var n int64
	err := t.run(ctx, WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
		ct, err := tx.Exec(ctx, taskRenewSQL, id, holder, seconds(lease))
		n = ct.RowsAffected()
		return err
	})
	return n > 0, err
}

// Fail implements Tasks (Spec 3.3.10, Spec 4.10.3). Below maxAttempts the
// task goes back to pending with the back-off; at the maximum, or when a
// pending task with the same dedup_key waits (unique violation of
// task_dedup), it completes with "failed". final reports the second case.
func (t *PGTasks) Fail(ctx context.Context, id, holder, errText string, maxAttempts int) (bool, error) {
	if maxAttempts < 1 {
		return false, fmt.Errorf("%w: maxAttempts %d", ErrInvalid, maxAttempts)
	}
	final := false
	err := t.run(ctx, WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
		final = false
		var attempts int
		err := tx.QueryRow(ctx, taskAttemptsSQL, id, holder).Scan(&attempts)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskNotHeld
		}
		if err != nil {
			return err
		}
		if attempts < maxAttempts {
			_, err = tx.Exec(ctx, taskFailSQL, id, holder, nullText(errText))
			return err
		}
		final = true
		return completeTask(ctx, tx, id, holder, string(model.TaskFailed), errText)
	})
	if uniqueViolation(err, "task_dedup") {
		// Spec 3.3.10: the pending task with the same key does the work.
		return true, t.Complete(ctx, id, holder, string(model.TaskFailed), errText)
	}
	if err != nil {
		return false, err
	}
	return final, nil
}

// Complete implements Tasks: it moves the task into task_history with the
// result success, failed or cancelled. errText "" gives NULL.
func (t *PGTasks) Complete(ctx context.Context, id, holder, result, errText string) error {
	if !model.TaskResult(result).Valid() {
		return fmt.Errorf("%w: task result %q", ErrInvalid, result)
	}
	return t.run(ctx, WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
		return completeTask(ctx, tx, id, holder, result, errText)
	})
}

func completeTask(ctx context.Context, tx pgx.Tx, id, holder, result, errText string) error {
	ct, err := tx.Exec(ctx, taskCompleteSQL, id, holder, result, nullText(errText))
	if err != nil {
		return err
	}
	if ct.RowsAffected() == 0 {
		return ErrTaskNotHeld
	}
	return nil
}
