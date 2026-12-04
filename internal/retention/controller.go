package retention

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// step is one cleanup statement of the controller (Spec 3.6.2, Spec 3.6.3).
type step struct {
	target string
	sql    string
	args   func(Settings) []any
	// batched: the statement deletes at most BatchSize rows; the runner
	// repeats it until a batch deletes no row. A statement without a LIMIT
	// deletes all its rows in one run.
	batched bool
	// scan reads a statement that returns rows (the job_log_chunk and the
	// event_outbox counts) instead of a command tag.
	scan func(pgx.Rows, *Result) (int64, error)
}

func days(pick func(Settings) int) func(Settings) []any {
	return func(s Settings) []any { return []any{pick(s)} }
}

func noArgs(Settings) []any { return nil }

// controllerSteps are the controller rows of Spec 3.6.2 in the order of
// Spec 3.6.3: history, stdout chunks, fire records, configuration checks,
// outbox, then the removed repositories (history first, then caches, then
// the repository rows). Spec 3.6.3 gives the SQL of job_history,
// job_log_chunk, scheduler_fire, pool_check, event_outbox, repo_cache, repo
// and org; the other statements follow the rules of Spec 3.6.2 with the
// same form ("one statement for each table; job_attempt uses ended_at,
// job_result received_at").
//
// Design choice: the order of the rows that Spec 3.6.3 does not place:
// job_artifact (state deleted), job_token and job_cancel come after the
// history tables, audit_log after the outbox.
var controllerSteps = []step{
	{target: TargetJobHistory, batched: true, args: days(func(s Settings) int { return s.HistoryDays }), sql: `
DELETE FROM plumbline.job_history
 WHERE id IN (SELECT id FROM plumbline.job_history
               WHERE completed_at < now() - make_interval(days => $1)
               ORDER BY completed_at LIMIT 1000)`},
	{target: TargetJobAttempt, batched: true, args: days(func(s Settings) int { return s.HistoryDays }), sql: `
DELETE FROM plumbline.job_attempt
 WHERE (job_id, attempt) IN (SELECT job_id, attempt FROM plumbline.job_attempt
                              WHERE ended_at < now() - make_interval(days => $1)
                              ORDER BY ended_at LIMIT 1000)`},
	{target: TargetJobResult, batched: true, args: days(func(s Settings) int { return s.HistoryDays }), sql: `
DELETE FROM plumbline.job_result
 WHERE (job_id, attempt) IN (SELECT job_id, attempt FROM plumbline.job_result
                              WHERE received_at < now() - make_interval(days => $1)
                              ORDER BY received_at LIMIT 1000)`},
	{target: TargetTaskHistory, batched: true, args: days(func(s Settings) int { return s.HistoryDays }), sql: `
DELETE FROM plumbline.task_history
 WHERE id IN (SELECT id FROM plumbline.task_history
               WHERE completed_at < now() - make_interval(days => $1)
               ORDER BY completed_at LIMIT 1000)`},
	// Spec 3.6.2: a job_artifact row with state deleted stays until the
	// history TTL. Design choice: the age is created_at, the only time column
	// that plumbline_controller may select (Spec 3.2.12).
	{target: TargetJobArtifact, batched: true, args: days(func(s Settings) int { return s.HistoryDays }), sql: `
DELETE FROM plumbline.job_artifact
 WHERE id IN (SELECT id FROM plumbline.job_artifact
               WHERE state = 'deleted' AND created_at < now() - make_interval(days => $1)
               ORDER BY id LIMIT 1000)`},
	// Spec 3.6.3 with $1 = retention.liveLogChunkDays (the literal 2 days)
	// and $2 = the log TTL.
	{target: TargetJobLogChunk, batched: true, scan: scanChunks,
		args: func(s Settings) []any { return []any{s.LiveLogChunkDays, s.JobLogDays} }, sql: `
WITH gone AS (
    DELETE FROM plumbline.job_log_chunk
     WHERE chunk_id IN (
           SELECT k.chunk_id
             FROM plumbline.job_log_chunk k
             LEFT JOIN plumbline.job_result r ON r.job_id = k.job_id AND r.attempt = k.attempt
            WHERE k.last_time < now() - CASE WHEN coalesce(r.debug_log_present, false)
                                             THEN make_interval(days => $1)
                                             ELSE make_interval(days => $2) END
              AND (NOT k.raw_pending OR k.last_time < now() - interval '7 days')
              AND NOT EXISTS (SELECT 1 FROM plumbline.job j WHERE j.id = k.job_id)
            LIMIT 1000)
    RETURNING raw_pending
)
SELECT count(*) AS deleted, count(*) FILTER (WHERE raw_pending) AS lost FROM gone`},
	// Spec 3.6.2: job_token 1 day after expires_at.
	{target: TargetJobToken, batched: true, args: noArgs, sql: `
DELETE FROM plumbline.job_token
 WHERE token_hash IN (SELECT token_hash FROM plumbline.job_token
                       WHERE expires_at < now() - interval '1 day'
                       ORDER BY expires_at LIMIT 1000)`},
	// Spec 3.6.2: job_cancel rows without a job after 1 day.
	{target: TargetJobCancel, args: noArgs, sql: `
DELETE FROM plumbline.job_cancel c
 WHERE c.requested_at < now() - interval '1 day'
   AND NOT EXISTS (SELECT 1 FROM plumbline.job j WHERE j.id = c.job_id)`},
	{target: TargetSchedulerFire, args: noArgs, sql: `
DELETE FROM plumbline.scheduler_fire f
 WHERE f.inserted_at < now() - interval '7 days'
   AND f.fire_at < (SELECT max(g.fire_at) FROM plumbline.scheduler_fire g WHERE g.name = f.name)`},
	// Spec 3.6.3 with $1 = $3 of the spec (the checksums in use).
	{target: TargetPoolCheck, args: func(s Settings) []any { return []any{poolChecksums(s)} }, sql: `
DELETE FROM plumbline.pool_check c
 WHERE c.state NOT IN ('pending', 'running')
   AND NOT (c.config_checksum = ANY ($1::text[]))
   AND (c.pool, c.config_checksum) IN (
       SELECT x.pool, x.config_checksum
         FROM (SELECT pool, config_checksum,
                      row_number() OVER (PARTITION BY pool
                                         ORDER BY created_at DESC, config_checksum) AS n
                 FROM plumbline.pool_check) x
        WHERE x.n > 10)`},
	// Spec 3.6.3 with $1 = retention.eventOutboxDays (the literal 7 days).
	// Design choice: the statement returns pending_sinks of each deleted row
	// instead of one count, so that the caller can count the lost events by
	// the label sink of plumbline_events_dropped_total.
	{target: TargetEventOutbox, batched: true, scan: scanOutbox,
		args: days(func(s Settings) int { return s.EventOutboxDays }), sql: `
WITH gone AS (
    DELETE FROM plumbline.event_outbox
     WHERE id IN (SELECT id FROM plumbline.event_outbox
                   WHERE created_at < now() - make_interval(days => $1) ORDER BY id LIMIT 1000)
    RETURNING pending_sinks
)
SELECT pending_sinks FROM gone`},
	// Spec 3.6.2: audit_log after 365 days (retention.auditDays).
	{target: TargetAuditLog, batched: true, args: days(func(s Settings) int { return s.AuditDays }), sql: `
DELETE FROM plumbline.audit_log
 WHERE id IN (SELECT id FROM plumbline.audit_log
               WHERE at < now() - make_interval(days => $1)
               ORDER BY id LIMIT 1000)`},
	// Spec 3.6.3 with $1 = retention.removedRepoCacheDays (the literal 30 days).
	{target: TargetRepoCache, args: days(func(s Settings) int { return s.RemovedRepoCacheDays }), sql: `
DELETE FROM plumbline.repo_cache
 WHERE repo_id IN (SELECT id FROM plumbline.repo
                    WHERE state = 'removed' AND removed_at < now() - make_interval(days => $1))`},
	{target: TargetRepo, args: days(func(s Settings) int { return s.HistoryDays }), sql: `
DELETE FROM plumbline.repo r
 WHERE r.state = 'removed' AND r.removed_at < now() - make_interval(days => $1)
   AND NOT EXISTS (SELECT 1 FROM plumbline.job_history h WHERE h.repo_id = r.id)
   AND NOT EXISTS (SELECT 1 FROM plumbline.job j WHERE j.repo_id = r.id)`},
	{target: TargetOrg, args: days(func(s Settings) int { return s.HistoryDays }), sql: `
DELETE FROM plumbline.org o
 WHERE o.removed_at < now() - make_interval(days => $1)
   AND NOT EXISTS (SELECT 1 FROM plumbline.repo r WHERE r.org_id = o.id)
   AND NOT EXISTS (SELECT 1 FROM plumbline.task t WHERE t.org_id = o.id)`},
}

func poolChecksums(s Settings) []string {
	if s.PoolChecksums == nil {
		return []string{}
	}
	return s.PoolChecksums
}

func scanChunks(rows pgx.Rows, r *Result) (int64, error) {
	var deleted, lost int64
	if _, err := pgx.ForEachRow(rows, []any{&deleted, &lost}, func() error { return nil }); err != nil {
		return 0, err
	}
	r.LostRaw += lost
	return deleted, nil
}

func scanOutbox(rows pgx.Rows, r *Result) (int64, error) {
	var (
		sinks []string
		n     int64
	)
	_, err := pgx.ForEachRow(rows, []any{&sinks}, func() error {
		n++
		for _, s := range sinks {
			r.LostTyped[s]++
		}
		return nil
	})
	return n, err
}

// SessionExpireTask is the api task that the retention task adds at its end
// (Spec 3.6.4, Spec 4.10.2): reason parent-task, dedup_key session-expire.
func SessionExpireTask() queue.NewTask {
	a := model.TaskSessionExpire
	return queue.NewTask{
		Executor: a.Executor(), Type: model.TaskInternal, Action: a,
		Reason: model.TaskReasonParentTask, Priority: a.Priority(), DedupKey: string(a),
	}
}

// RunController runs the controller cleanup of the task retention (Spec
// 3.6.4): all controller rows of Spec 3.6.2 in the order of Spec 3.6.3, each
// batch in one fenced transaction with RetentionBatchTimeout. Then it adds the
// api task session-expire through tasks. It stops at the first error, for
// example ErrNotLeader, and returns the counts so far with it.
//
// The cleanup never uses TRUNCATE and never deletes a pending or active job
// row (Spec 3.6.4).
func RunController(ctx context.Context, fencer leader.Fencer, f leader.Fence, tasks queue.Tasks, s Settings) (Result, error) {
	res := newResult()
	if !s.valid() {
		return res, errors.New("retention: all day values must be positive")
	}
	for _, st := range controllerSteps {
		for {
			n, err := runStep(ctx, fencer, f, st, s, &res)
			if err != nil {
				return res, fmt.Errorf("retention %s: %w", st.target, err)
			}
			res.Deleted[st.target] += n
			if !st.batched || n == 0 {
				break
			}
		}
	}
	bctx, cancel := context.WithTimeout(ctx, queue.WriteTimeout)
	defer cancel()
	err := fencer.WithFence(bctx, f, func(tx pgx.Tx) error {
		_, _, err := tasks.Add(bctx, tx, SessionExpireTask())
		return err
	})
	if err != nil {
		return res, fmt.Errorf("retention: adding the task session-expire: %w", err)
	}
	return res, nil
}

func runStep(ctx context.Context, fencer leader.Fencer, f leader.Fence, st step, s Settings, res *Result) (int64, error) {
	bctx, cancel := context.WithTimeout(ctx, queue.RetentionBatchTimeout)
	defer cancel()
	var (
		n     int64
		batch Result
	)
	err := fencer.WithFence(bctx, f, func(tx pgx.Tx) error {
		n, batch = 0, newResult()
		if st.scan == nil {
			ct, err := tx.Exec(bctx, st.sql, st.args(s)...)
			n = ct.RowsAffected()
			return err
		}
		rows, err := tx.Query(bctx, st.sql, st.args(s)...)
		if err != nil {
			return err
		}
		n, err = st.scan(rows, &batch)
		return err
	})
	if err != nil {
		return 0, err
	}
	// The counts of lost events count only after the commit of the batch.
	res.LostRaw += batch.LostRaw
	for k, v := range batch.LostTyped {
		res.LostTyped[k] += v
	}
	return n, nil
}
