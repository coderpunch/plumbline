// Package store persists orchestrator jobs in PostgreSQL (one `jobs` table):
// the durable queue (pending/running rows), per-run history (succeeded /
// failed / interrupted rows, pruned after a retention period), and the
// queries behind the /api endpoints.
//
// Concurrency model (multiple orchestrator replicas share one database):
//
//   - At most ONE pending row per job key (partial unique index) — enqueues
//     coalesce exactly like the in-memory queue.
//   - Claiming flips pending→running with FOR UPDATE SKIP LOCKED, and refuses
//     keys that already have a running row: a pending row enqueued
//     mid-run stays "parked" until the running one finishes, which preserves
//     the in-memory queue's run-again-after-current-run semantics across pods.
//   - Finish/heartbeat are guarded by `status='running' AND claimed_by=$me` so
//     a pod that lost ownership (stale-recovered by another pod) cannot
//     overwrite history or double-requeue.
//   - Rows whose heartbeat goes stale are marked interrupted and re-queued.
package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/queue"
)

// Job statuses. pending/running are queue states; the rest are history.
const (
	StatusPending     = "pending"
	StatusRunning     = "running"
	StatusSucceeded   = "succeeded"
	StatusFailed      = "failed"
	StatusInterrupted = "interrupted"
)

// ErrNotOwner: the guarded finish matched no row — the job was stale-recovered
// by another pod (or already finished). The caller must not retry.
var ErrNotOwner = errors.New("job is no longer owned by this pod (stale-recovered by another pod?)")

// arbitrary but fixed: serializes concurrent schema creation across replicas.
const schemaLockKey = 0x72656e6f76617465 // "renovate"

// schemaDDL is applied idempotently at every startup (IF NOT EXISTS
// throughout) — there is no migration versioning; schema changes ship by
// recreating the database, which the docs declare disposable.
const schemaDDL = `
	CREATE TABLE IF NOT EXISTS jobs (
		id              BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		key             TEXT NOT NULL,
		kind            TEXT NOT NULL,
		repo            TEXT NOT NULL DEFAULT '',
		installation_id BIGINT NOT NULL DEFAULT 0,
		reason          TEXT NOT NULL DEFAULT '',
		status          TEXT NOT NULL DEFAULT 'pending'
		                CHECK (status IN ('pending','running','succeeded','failed','interrupted')),
		priority        SMALLINT NOT NULL DEFAULT 0,
		enqueued_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
		started_at      TIMESTAMPTZ,
		finished_at     TIMESTAMPTZ,
		error           TEXT NOT NULL DEFAULT '',
		claimed_by      TEXT NOT NULL DEFAULT '',
		heartbeat_at    TIMESTAMPTZ
	);
	CREATE UNIQUE INDEX IF NOT EXISTS jobs_pending_key ON jobs (key) WHERE status = 'pending';
	CREATE INDEX IF NOT EXISTS jobs_pending_claim ON jobs (priority DESC, enqueued_at, id) WHERE status = 'pending';
	CREATE INDEX IF NOT EXISTS jobs_running_key ON jobs (key) WHERE status = 'running';
	CREATE INDEX IF NOT EXISTS jobs_status_id ON jobs (status, id DESC);
	CREATE INDEX IF NOT EXISTS jobs_repo_id ON jobs (repo, id DESC) WHERE repo <> '';
	CREATE INDEX IF NOT EXISTS jobs_finished ON jobs (finished_at)
		WHERE status IN ('succeeded','failed','interrupted');`

type Store struct {
	pool *pgxpool.Pool
	log  *slog.Logger
}

// Connect builds a pool from connString ("" is valid: pgx then reads the
// standard PG* environment variables) and verifies connectivity with a ping.
func Connect(ctx context.Context, connString string, maxConns int, log *slog.Logger) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(connString)
	if err != nil {
		return nil, fmt.Errorf("parsing database configuration: %w", err)
	}
	if maxConns < 4 {
		maxConns = 4
	}
	cfg.MaxConns = int32(maxConns)
	// Cycle connections so a CNPG failover doesn't leave the pool holding
	// sessions pinned to a demoted primary.
	cfg.MaxConnLifetime = 30 * time.Minute
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("creating database pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pinging database: %w", err)
	}
	return &Store{pool: pool, log: log}, nil
}

func (s *Store) Close()                         { s.pool.Close() }
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// EnsureSchema applies the idempotent schema on ONE dedicated connection,
// inside a transaction serialized by pg_advisory_xact_lock — concurrent
// replicas starting at once cannot race the DDL.
func (s *Store) EnsureSchema(ctx context.Context) error {
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		return fmt.Errorf("connecting for schema setup: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx))

	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, schemaLockKey); err != nil {
		return fmt.Errorf("acquiring schema lock: %w", err)
	}
	if _, err := tx.Exec(ctx, schemaDDL); err != nil {
		return fmt.Errorf("applying schema: %w", err)
	}
	return tx.Commit(ctx)
}

// Enqueue inserts a pending job unless one with the same key is already
// pending. Returns "queued", "coalesced" or "rerun-scheduled" (a pending row
// was inserted while the same key is running: it stays parked until the
// running one finishes). Coalescing escalates priority — a pending batch row
// hit by an interactive duplicate is promoted, never demoted. The label can
// misreport transiently when racing a concurrent finish — the stored state is
// always consistent.
func (s *Store) Enqueue(ctx context.Context, job queue.Job) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO jobs (key, kind, repo, installation_id, reason, priority)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (key) WHERE status = 'pending' DO NOTHING
		RETURNING id`,
		job.Key, job.Kind, job.Repo, job.InstallationID, job.Reason, job.Priority).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := tx.Exec(ctx, `
			UPDATE jobs SET priority = GREATEST(priority, $2)
			WHERE key = $1 AND status = 'pending'`, job.Key, job.Priority); err != nil {
			return "", err
		}
		return "coalesced", tx.Commit(ctx)
	}
	if err != nil {
		return "", err
	}
	var running bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM jobs WHERE status = 'running' AND key = $1)`,
		job.Key).Scan(&running); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	if running {
		return "rerun-scheduled", nil
	}
	return "queued", nil
}

type Claimed struct {
	ID  int64
	Job queue.Job
}

// Claim atomically takes the most urgent claimable pending job (interactive
// before batch, FIFO within a class), or nil.
//
// Safety: the partial unique index allows at most one pending row per key, so
// two pods can never claim the same key from two rows; SKIP LOCKED makes them
// pick different rows. The NOT EXISTS keeps a parked rerun row unclaimable
// while its key is running: the parked row's INSERT waited on the unique
// index for the claiming transaction to commit, so any snapshot that sees the
// parked pending row also sees its key's running row.
func (s *Store) Claim(ctx context.Context, claimedBy string) (*Claimed, error) {
	var c Claimed
	err := s.pool.QueryRow(ctx, `
		UPDATE jobs SET status = 'running', started_at = now(), heartbeat_at = now(), claimed_by = $1
		WHERE id = (
			SELECT j.id FROM jobs j
			WHERE j.status = 'pending'
			  AND NOT EXISTS (SELECT 1 FROM jobs r
			                  WHERE r.status = 'running' AND r.key = j.key)
			ORDER BY j.priority DESC, j.enqueued_at, j.id
			LIMIT 1
			FOR UPDATE SKIP LOCKED)
		RETURNING id, key, kind, repo, installation_id, reason, priority`,
		claimedBy).Scan(&c.ID, &c.Job.Key, &c.Job.Kind, &c.Job.Repo, &c.Job.InstallationID, &c.Job.Reason, &c.Job.Priority)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// Heartbeat refreshes heartbeat_at for this pod's running jobs and returns
// the ids that actually matched — an id missing from the result was either
// stale-recovered by another pod (the caller should log loudly if the job is
// still running locally) or finished concurrently (benign).
func (s *Store) Heartbeat(ctx context.Context, claimedBy string, ids []int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE jobs SET heartbeat_at = now()
		WHERE id = ANY($1) AND status = 'running' AND claimed_by = $2
		RETURNING id`, ids, claimedBy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matched []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		matched = append(matched, id)
	}
	return matched, rows.Err()
}

// Finish records a queue-managed run's terminal status. All in one guarded
// transaction:
//
//  1. running→terminal only if this pod still owns the row (ErrNotOwner
//     otherwise — after a stale recovery the row must not be overwritten).
//  2. A parked rerun row for the key is bumped to the back of the queue
//     (enqueued_at = now()), matching the in-memory queue's fairness.
//  3. requeue (shutdown killed the run): re-insert a pending row so the work
//     survives the restart; coalesces with a parked rerun if one exists.
func (s *Store) Finish(ctx context.Context, id int64, claimedBy, key, status, errText string, requeue bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	tag, err := tx.Exec(ctx, `
		UPDATE jobs SET status = $1, finished_at = now(), error = $2
		WHERE id = $3 AND status = 'running' AND claimed_by = $4`,
		status, errText, id, claimedBy)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotOwner
	}
	if _, err := tx.Exec(ctx, `
		UPDATE jobs SET enqueued_at = now() WHERE key = $1 AND status = 'pending'`, key); err != nil {
		return err
	}
	if requeue {
		// DO UPDATE, not DO NOTHING: coalescing with a lower-priority parked
		// row must escalate it, never demote the interrupted job (same
		// invariant as Enqueue).
		if _, err := tx.Exec(ctx, `
			INSERT INTO jobs (key, kind, repo, installation_id, reason, priority)
			SELECT key, kind, repo, installation_id, 'requeued (shutdown): ' || reason, priority
			FROM jobs WHERE id = $1
			ON CONFLICT (key) WHERE status = 'pending'
			DO UPDATE SET priority = GREATEST(jobs.priority, EXCLUDED.priority)`, id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RecoverStale marks running rows whose heartbeat is older than staleAfter as
// interrupted and re-queues them. Returns how many rows were recovered.
func (s *Store) RecoverStale(ctx context.Context, staleAfter time.Duration) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	rows, err := tx.Query(ctx, `
		UPDATE jobs SET status = 'interrupted', finished_at = now(),
			error = 'lost heartbeat (pod crashed or lost database connectivity)'
		WHERE status = 'running' AND heartbeat_at < now() - make_interval(secs => $1)
		RETURNING key, kind, repo, installation_id, reason, priority`,
		staleAfter.Seconds())
	if err != nil {
		return 0, err
	}
	var recovered []queue.Job
	for rows.Next() {
		var j queue.Job
		if err := rows.Scan(&j.Key, &j.Kind, &j.Repo, &j.InstallationID, &j.Reason, &j.Priority); err != nil {
			rows.Close()
			return 0, err
		}
		recovered = append(recovered, j)
	}
	rows.Close()
	if rows.Err() != nil {
		return 0, rows.Err()
	}
	for _, j := range recovered {
		if _, err := tx.Exec(ctx, `
			INSERT INTO jobs (key, kind, repo, installation_id, reason, priority)
			VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (key) WHERE status = 'pending'
			DO UPDATE SET priority = GREATEST(jobs.priority, EXCLUDED.priority)`,
			j.Key, j.Kind, j.Repo, j.InstallationID, "recovered: "+j.Reason, j.Priority); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(recovered), nil
}

// Prune deletes finished rows older than retention (0 = keep forever) and, as
// a backstop against claimerless deployments, pending rows older than 7 days.
func (s *Store) Prune(ctx context.Context, retention time.Duration) (finished, orphanedPending int64, err error) {
	if retention > 0 {
		tag, err := s.pool.Exec(ctx, `
			DELETE FROM jobs
			WHERE status IN ('succeeded','failed','interrupted')
			  AND finished_at < now() - make_interval(secs => $1)`, retention.Seconds())
		if err != nil {
			return 0, 0, err
		}
		finished = tag.RowsAffected()
	}
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM jobs WHERE status = 'pending' AND enqueued_at < now() - interval '7 days'`)
	if err != nil {
		return finished, 0, err
	}
	return finished, tag.RowsAffected(), nil
}

// QueueStats is the cluster-wide view behind Snapshot()/GET /status.
type QueueStats struct {
	Pending      []string
	Running      []string
	PendingCount int
	Succeeded    int
	Failed       int
}

const snapshotListCap = 500

func (s *Store) QueueSnapshot(ctx context.Context) (*QueueStats, error) {
	var qs QueueStats
	if err := s.pool.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status = 'pending'),
		       count(*) FILTER (WHERE status = 'succeeded'),
		       count(*) FILTER (WHERE status = 'failed')
		FROM jobs`).Scan(&qs.PendingCount, &qs.Succeeded, &qs.Failed); err != nil {
		return nil, err
	}
	keys := func(sql string) ([]string, error) {
		rows, err := s.pool.Query(ctx, sql)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				return nil, err
			}
			out = append(out, k)
		}
		return out, rows.Err()
	}
	var err error
	if qs.Pending, err = keys(`SELECT key FROM jobs WHERE status = 'pending'
		ORDER BY priority DESC, enqueued_at, id LIMIT ` + fmt.Sprint(snapshotListCap)); err != nil {
		return nil, err
	}
	if qs.Running, err = keys(`SELECT key FROM jobs WHERE status = 'running'
		ORDER BY started_at, id LIMIT ` + fmt.Sprint(snapshotListCap)); err != nil {
		return nil, err
	}
	return &qs, nil
}

// JobRecord is one row as served by the /api endpoints.
type JobRecord struct {
	ID              int64      `json:"id"`
	Key             string     `json:"key"`
	Kind            string     `json:"kind"`
	Repo            string     `json:"repo,omitempty"`
	InstallationID  int64      `json:"installationId,omitempty"`
	Reason          string     `json:"reason"`
	Status          string     `json:"status"`
	Priority        int        `json:"priority"` // 1 = interactive (webhook), 0 = batch
	EnqueuedAt      time.Time  `json:"enqueuedAt"`
	StartedAt       *time.Time `json:"startedAt,omitempty"`
	FinishedAt      *time.Time `json:"finishedAt,omitempty"`
	DurationSeconds *float64   `json:"durationSeconds,omitempty"`
	Error           string     `json:"error,omitempty"`
	ClaimedBy       string     `json:"claimedBy,omitempty"`
}

const jobColumns = `id, key, kind, repo, installation_id, reason, status, priority,
	enqueued_at, started_at, finished_at, error, claimed_by`

func scanJob(row pgx.Row) (*JobRecord, error) {
	var j JobRecord
	if err := row.Scan(&j.ID, &j.Key, &j.Kind, &j.Repo, &j.InstallationID, &j.Reason,
		&j.Status, &j.Priority, &j.EnqueuedAt, &j.StartedAt, &j.FinishedAt, &j.Error, &j.ClaimedBy); err != nil {
		return nil, err
	}
	if j.StartedAt != nil && j.FinishedAt != nil {
		d := j.FinishedAt.Sub(*j.StartedAt).Seconds()
		j.DurationSeconds = &d
	}
	return &j, nil
}

// JobFilter narrows ListJobs; zero values mean "any".
type JobFilter struct {
	Status string
	Kind   string
	Repo   string
	Limit  int
}

// ListJobs returns jobs newest-first.
func (s *Store) ListJobs(ctx context.Context, f JobFilter) ([]JobRecord, error) {
	where := []string{"TRUE"}
	args := []any{}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.Status != "" {
		add("status = $%d", f.Status)
	}
	if f.Kind != "" {
		add("kind = $%d", f.Kind)
	}
	if f.Repo != "" {
		add("repo = $%d", f.Repo)
	}
	if f.Limit <= 0 {
		f.Limit = 50
	}
	args = append(args, f.Limit)
	sql := fmt.Sprintf(`SELECT %s FROM jobs WHERE %s ORDER BY id DESC LIMIT $%d`,
		jobColumns, strings.Join(where, " AND "), len(args))
	return s.queryJobs(ctx, sql, args...)
}

// GetJob returns one job or nil.
func (s *Store) GetJob(ctx context.Context, id int64) (*JobRecord, error) {
	j, err := scanJob(s.pool.QueryRow(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return j, err
}

// RepoStatuses returns the latest job per repository (repo-kind jobs only;
// sweep runs are recorded per installation and have no repo).
func (s *Store) RepoStatuses(ctx context.Context, limit int) ([]JobRecord, error) {
	if limit <= 0 {
		limit = 500
	}
	return s.queryJobs(ctx, fmt.Sprintf(`
		SELECT DISTINCT ON (repo) %s FROM jobs
		WHERE repo <> ''
		ORDER BY repo, id DESC
		LIMIT $1`, jobColumns), limit)
}

func (s *Store) queryJobs(ctx context.Context, sql string, args ...any) ([]JobRecord, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []JobRecord{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}
