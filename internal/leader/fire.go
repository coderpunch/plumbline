package leader

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/model"
)

// The SQL of Spec 3.4.4 and Spec 3.4.5.
const (
	fireInsertSQL = `INSERT INTO plumbline.scheduler_fire (name, fire_at, epoch, replay)
VALUES ($1, $2, $3, $4)
ON CONFLICT (name, fire_at) DO NOTHING
RETURNING fire_at`

	// fireTaskSQL is the task insert of Spec 3.4.4. The spec gives it for the
	// action schedule-fire: executor 'controller', action 'schedule-fire',
	// reason <name>, priority 0 and dedup_key <name>@<fire_at>. The cleanup
	// and repair schedulers use the action and the executor of Spec 3.6.4 and
	// Spec 4.10.2 with their fixed dedup_key ($4 to $7).
	//
	// Design choice: the reason of a cleanup or repair task is "cron", the
	// trigger of Spec 4.10.1; only schedule-fire has the scheduler name.
	fireTaskSQL = `INSERT INTO plumbline.task (executor, type, action, reason, priority, payload, dedup_key)
VALUES ($3, 'internal', $4, CASE WHEN $4 = 'schedule-fire' THEN $1::text ELSE 'cron' END, $5,
        jsonb_build_object('scheduler', $1::text, 'fireAt', $2::timestamptz),
        coalesce($6, $1::text || '@' || $2::timestamptz::text))
ON CONFLICT (dedup_key) WHERE state = 'pending' AND dedup_key IS NOT NULL DO NOTHING
RETURNING id`

	fireTaskIDSQL = `UPDATE plumbline.scheduler_fire SET task_id = $3 WHERE name = $1 AND fire_at = $2`

	fireNextSQL = `UPDATE plumbline.scheduler_state
   SET next_fire_at = $2, updated_at = now()
 WHERE name = $1`

	fireExistsSQL = `SELECT EXISTS (SELECT 1 FROM plumbline.scheduler_fire WHERE name = $1 AND fire_at = $2)`

	// syncStateSQL is the statement of Spec 3.4.5 with a RETURNING clause.
	syncStateSQL = `INSERT INTO plumbline.scheduler_state (name, cron, time_zone)
VALUES ($1, $2, $3)
ON CONFLICT (name) DO UPDATE
   SET cron = EXCLUDED.cron, time_zone = EXCLUDED.time_zone,
       configured_at = CASE WHEN (scheduler_state.cron, scheduler_state.time_zone)
                                 IS DISTINCT FROM (EXCLUDED.cron, EXCLUDED.time_zone)
                            THEN now() ELSE scheduler_state.configured_at END,
       updated_at = now()
RETURNING name, cron, time_zone, configured_at, last_scheduling, next_fire_at, updated_at`
)

// channelTasks is queue.ChannelTasks (I-06). The package queue imports this
// package, so the name is repeated here.
const channelTasks = "plumbline_tasks"

// PGFireStore is the FireStore of Spec 3.4.4 and Spec 3.4.5.
type PGFireStore struct {
	Pool   *pgxpool.Pool
	Fencer Fencer
}

var _ FireStore = (*PGFireStore)(nil)

// NewFireStore returns the fire store of pool; the fenced calls use fencer.
func NewFireStore(pool *pgxpool.Pool, fencer Fencer) *PGFireStore {
	return &PGFireStore{Pool: pool, Fencer: fencer}
}

// RecordFire implements FireStore: one fenced transaction (Spec 3.4.4).
func (s *PGFireStore) RecordFire(ctx context.Context, f Fence, r FireRequest) (FireResult, error) {
	if !r.Name.Valid() || r.FireAt.IsZero() {
		return FireResult{}, errors.New("leader: fire without a valid scheduler name or fire time")
	}
	action, executor := r.Action, r.Executor
	if action == "" {
		action, executor = model.TaskScheduleFire, model.ExecutorController
	}
	if !action.Valid() || !executor.Valid() {
		return FireResult{}, errors.New("leader: fire with an unknown task action or executor")
	}
	var res FireResult
	err := s.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
		res = FireResult{}
		var at time.Time
		err := tx.QueryRow(ctx, fireInsertSQL, string(r.Name), r.FireAt, f.Epoch, r.Replay).Scan(&at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // another leader recorded this fire: do nothing more
		}
		if err != nil {
			return err
		}
		res.Recorded = true
		var dedup *string
		if r.DedupKey != "" {
			dedup = &r.DedupKey
		}
		var id *string
		err = tx.QueryRow(ctx, fireTaskSQL, string(r.Name), r.FireAt, string(executor), string(action), r.Priority, dedup).Scan(&id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// An open task with the same dedup_key waits; task_id stays NULL.
		case err != nil:
			return err
		default:
			res.TaskID = *id
			if _, err := tx.Exec(ctx, fireTaskIDSQL, string(r.Name), r.FireAt, *id); err != nil {
				return err
			}
			// I-06: a task insert wakes the task workers of its executor.
			if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, channelTasks, string(executor)); err != nil {
				return err
			}
		}
		var next *time.Time
		if !r.NextFireAt.IsZero() {
			next = &r.NextFireAt
		}
		_, err = tx.Exec(ctx, fireNextSQL, string(r.Name), next)
		return err
	})
	if err != nil {
		return FireResult{}, err
	}
	return res, nil
}

// FireExists implements FireStore (Spec 3.4.5). It is a read and needs no fence.
func (s *PGFireStore) FireExists(ctx context.Context, name model.SchedulerName, fireAt time.Time) (bool, error) {
	var ok bool
	err := s.Pool.QueryRow(ctx, fireExistsSQL, string(name), fireAt).Scan(&ok)
	return ok, err
}

// SyncSchedulerState implements FireStore (Spec 3.4.5): one fenced transaction.
func (s *PGFireStore) SyncSchedulerState(ctx context.Context, f Fence, name model.SchedulerName, cron, timeZone string) (SchedulerState, error) {
	if !name.Valid() || cron == "" {
		return SchedulerState{}, errors.New("leader: scheduler state without a valid name or cron value")
	}
	if timeZone == "" {
		timeZone = "UTC"
	}
	var st SchedulerState
	err := s.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
		var n string
		return tx.QueryRow(ctx, syncStateSQL, string(name), cron, timeZone).Scan(
			&n, &st.Cron, &st.TimeZone, &st.ConfiguredAt, &st.LastScheduling, &st.NextFireAt, &st.UpdatedAt)
	})
	if err != nil {
		return SchedulerState{}, err
	}
	st.Name = name
	return st, nil
}
