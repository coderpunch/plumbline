package retention_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
	"github.com/coderpunch/plumbline/internal/retention"
)

var ctx = context.Background()

// count reads a count with a WHERE condition on table.
func count(e *queuetest.Env, table, where string, args ...any) int64 {
	e.T.Helper()
	return e.Int(`SELECT count(*) FROM plumbline.`+table+` WHERE `+where, args...)
}

// TestControllerRetention: each controller rule of Spec 3.6.2 with the SQL
// of Spec 3.6.3, run by the role plumbline_controller behind the fence, so a
// missing grant fails the test. The rows that must stay are checked as well
// as the rows that must go. Each rule of retention.historyDays also has a row
// of about 60 days that must stay: it is older than retention.jobLogDays (30)
// and younger than retention.historyDays (120), so a rule that takes the
// wrong one of the two settings fails (IT-18, Spec 3.6.2).
func TestControllerRetention(t *testing.T) {
	e := queuetest.New(t)
	ctrl := e.Pool(dbtest.RoleController)
	fencer := leader.PoolFencer{Pool: ctrl}
	f := e.Lease(ctrl, leader.LeaseController)
	tasks := queue.NewTasks(ctrl, fencer)
	org := e.Org("default", "acme")
	repo := e.Repo(org, "acme/live")

	// job_history: 1500 old rows (two batches of 1000), one row of 60 days
	// and one new row.
	e.Exec(`INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, completed_at, attempts, outcome, termination)
SELECT gen_random_uuid(), $1, 'api-request', 1, now() - interval '200 days', now() - interval '121 days', 1, 'success', 'success'
  FROM generate_series(1, 1500)`, repo)
	e.Exec(`INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, completed_at, attempts, outcome, termination)
VALUES (gen_random_uuid(), $1, 'api-request', 1, now(), now() - interval '10 days', 1, 'success', 'success'),
       (gen_random_uuid(), $1, 'api-request', 1, now() - interval '61 days', now() - interval '60 days', 1, 'success', 'success')`, repo)

	// job_attempt: ended long ago, ended 60 days ago, ended recently, not ended.
	attempt := `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key, ended_at)
VALUES (gen_random_uuid(), 1, $1, now() - interval '200 days', 1, 'p', 'main', 'k', `
	e.Exec(attempt+`now() - interval '121 days')`, repo)
	e.Exec(attempt+`now() - interval '60 days')`, repo)
	e.Exec(attempt+`now() - interval '1 day')`, repo)
	e.Exec(attempt+`NULL)`, repo)

	// job_result and task_history: old (goes), 60 days and new (stay).
	e.Exec(`INSERT INTO plumbline.job_result (job_id, attempt, repo_id, received_at) VALUES (gen_random_uuid(), 1, $1, now() - interval '121 days'),
       (gen_random_uuid(), 1, $1, now() - interval '60 days'), (gen_random_uuid(), 1, $1, now())`, repo)
	e.Exec(`INSERT INTO plumbline.task_history (id, executor, type, action, reason, priority, added_at, attempts, completed_at, result)
VALUES ('old', 'api', 'internal', 'purge', 'cron', 1, now() - interval '200 days', 1, now() - interval '121 days', 'success'),
       ('mid', 'api', 'internal', 'purge', 'cron', 1, now() - interval '61 days', 1, now() - interval '60 days', 'success'),
       ('new', 'api', 'internal', 'purge', 'cron', 1, now(), 1, now(), 'success')`)

	// job_artifact: deleted and old (goes); deleted 60 days ago, deleted and
	// new, stored and old (stay).
	artifact := `INSERT INTO plumbline.job_artifact (job_id, attempt, repo_id, kind, store, location, encoding, state, created_at, expires_at, stored_at, sha256)
VALUES (gen_random_uuid(), 1, $1, 'debug-log', 's3', 'k', 'zstd', `
	e.Exec(artifact+`'deleted', now() - interval '121 days', now(), NULL, NULL)`, repo)
	e.Exec(artifact+`'deleted', now() - interval '60 days', now(), NULL, NULL)`, repo)
	e.Exec(artifact+`'deleted', now() - interval '10 days', now(), NULL, NULL)`, repo)
	e.Exec(artifact+`'stored', now() - interval '121 days', now() + interval '1 day', now(), '\x00')`, repo)

	// job_log_chunk: the rules of Spec 3.6.2 for the stdout chunks.
	active := uuid.New()
	e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool, queue_at_dequeue)
VALUES ($1, $2, 'api-request', 1, 'running', now(), 1, 'p', 'main')`, active, repo)
	withLog, noLog := uuid.New(), uuid.New()
	e.Exec(`INSERT INTO plumbline.job_result (job_id, attempt, repo_id, debug_log_present) VALUES ($1, 1, $2, true), ($3, 1, $2, false)`, withLog, repo, noLog)
	chunk := `INSERT INTO plumbline.job_log_chunk (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time, raw_pending)
VALUES ($1, 1, $2, '\x00', 1, 1, now() - $3::interval, now() - $3::interval, $4)`
	type chunkCase struct {
		job   uuid.UUID
		seq   int
		age   string
		raw   bool
		stays bool
	}
	chunks := []chunkCase{
		{withLog, 0, "3 days", false, false},   // debug log: 2 days
		{withLog, 1, "1 day", false, true},     // younger than 2 days
		{noLog, 0, "3 days", false, true},      // no debug log: log TTL 30 days
		{noLog, 1, "31 days", false, false},    // older than the log TTL
		{withLog, 2, "3 days", true, true},     // raw_pending: 7 days
		{withLog, 3, "8 days", true, false},    // raw_pending older than 7 days: lost
		{active, 0, "40 days", false, true},    // the job is still active
		{uuid.New(), 0, "20 days", true, true}, // no result: log TTL 30 days, also with raw_pending
	}
	for _, c := range chunks {
		e.Exec(chunk, c.job, c.seq, c.age, c.raw)
	}

	// job_token, job_cancel.
	e.Exec(`INSERT INTO plumbline.job_token (token_hash, job_id, attempt, repo_id, tenant_id, expires_at)
VALUES (sha256('a'), gen_random_uuid(), 1, $1, 'default', now() - interval '2 days'),
       (sha256('b'), gen_random_uuid(), 1, $1, 'default', now() - interval '1 hour')`, repo)
	e.Exec(`INSERT INTO plumbline.job_cancel (job_id, requested_by, requested_at)
VALUES (gen_random_uuid(), 'u', now() - interval '2 days'), (gen_random_uuid(), 'u', now()), ($1, 'u', now() - interval '2 days')`, active)

	// scheduler_fire: keep the newest row of each scheduler.
	e.Exec(`INSERT INTO plumbline.scheduler_fire (name, fire_at, epoch, inserted_at)
VALUES ('schedule-all', now() - interval '60 days', 1, now() - interval '60 days'),
       ('schedule-all', now() - interval '30 days', 1, now() - interval '30 days'),
       ('schedule-hot', now() - interval '8 days', 1, now() - interval '8 days'),
       ('schedule-hot', now() - interval '1 hour', 1, now() - interval '1 hour')`)

	// pool_check: 13 rows of pool p; c10 is the only one that goes (c11 is in
	// use, c12 runs).
	for i := range 13 {
		state := "passed"
		if i == 12 {
			state = "running"
		}
		e.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state, created_at)
VALUES ('p', $1, $2, now() - make_interval(hours => $3))`, checksum(i), state, i)
	}
	e.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state, created_at) VALUES ('q', 'other', 'failed', now() - interval '1 year')`)

	// event_outbox: delivered and old, undelivered and old (lost), new.
	e.Exec(`INSERT INTO plumbline.event_outbox (type, schema_version, event_key, payload, created_at, pending_sinks)
VALUES ('job.finished', 1, 'k', '{}', now() - interval '8 days', '{}'),
       ('job.finished', 1, 'k', '{}', now() - interval '8 days', '{http,log}'),
       ('job.finished', 1, 'k', '{}', now() - interval '8 days', '{http}'),
       ('job.finished', 1, 'k', '{}', now(), '{http}')`)

	// audit_log.
	e.Exec(`INSERT INTO plumbline.audit_log (at, actor, actor_kind, action, result)
VALUES (now() - interval '366 days', 'a', 'system', 'x', 'ok'), (now() - interval '10 days', 'a', 'system', 'x', 'ok')`)

	// Removed repositories and organizations.
	removed := func(o int64, name, age string) int64 {
		id := e.Repo(o, name)
		e.Exec(`UPDATE plumbline.repo SET state = 'removed', removed_at = now() - $2::interval WHERE id = $1`, id, age)
		return id
	}
	gone := removed(org, "acme/gone", "121 days")
	withHistory := removed(org, "acme/with-history", "121 days")
	e.Exec(`INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, attempts, outcome, termination)
VALUES (gen_random_uuid(), $1, 'api-request', 1, now(), 1, 'success', 'success')`, withHistory)
	withJob := removed(org, "acme/with-job", "121 days")
	e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority) VALUES (gen_random_uuid(), $1, 'api-request', 1)`, withJob)
	// A repository removed 60 days ago: older than the log TTL, younger than
	// the history TTL, so it stays.
	mid := removed(org, "acme/mid", "60 days")
	cacheOld := removed(org, "acme/cache-old", "31 days")
	cacheNew := removed(org, "acme/cache-new", "10 days")
	for _, r := range []int64{gone, cacheOld, cacheNew} {
		e.Exec(`INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, 1, '\x00', 1, 1, sha256('x'), gen_random_uuid())`, r)
	}
	orgGone := e.Org("default", "org-gone")
	orgTask := e.Org("default", "org-task")
	orgRepo := e.Org("default", "org-repo")
	e.Repo(orgRepo, "org-repo/x")
	for _, o := range []int64{orgGone, orgTask, orgRepo} {
		e.Exec(`UPDATE plumbline.org SET removed_at = now() - interval '121 days' WHERE id = $1`, o)
	}
	orgMid := e.Org("default", "org-mid")
	e.Exec(`UPDATE plumbline.org SET removed_at = now() - interval '60 days' WHERE id = $1`, orgMid)
	e.Exec(`INSERT INTO plumbline.task (executor, type, action, reason, org_id) VALUES ('controller', 'external', 'app-sync', 'cron', $1)`, orgTask)
	e.Exec(`INSERT INTO plumbline.rate_limit_snapshot (org_id, snapshot, updated_at) VALUES ($1, '{}', now())`, orgGone)

	jobsBefore := e.Int(`SELECT count(*) FROM plumbline.job`)
	s := retention.DefaultSettings()
	s.PoolChecksums = []string{checksum(11)}

	// A stale fence does nothing.
	stale := f
	stale.Epoch++
	if _, err := retention.RunController(ctx, fencer, stale, tasks, s); !errors.Is(err, leader.ErrNotLeader) {
		t.Fatalf("RunController behind a stale fence = %v, want ErrNotLeader", err)
	}

	res, err := retention.RunController(ctx, fencer, f, tasks, s)
	if err != nil {
		t.Fatalf("RunController: %v", err)
	}
	want := map[string]int64{
		retention.TargetJobHistory: 1500, retention.TargetJobAttempt: 1, retention.TargetJobResult: 1,
		retention.TargetTaskHistory: 1, retention.TargetJobArtifact: 1, retention.TargetJobLogChunk: 3,
		retention.TargetJobToken: 1, retention.TargetJobCancel: 1, retention.TargetSchedulerFire: 2,
		retention.TargetPoolCheck: 1, retention.TargetEventOutbox: 3, retention.TargetAuditLog: 1,
		retention.TargetRepoCache: 2, retention.TargetRepo: 1, retention.TargetOrg: 1,
	}
	for _, target := range retention.ControllerTargets {
		if res.Deleted[target] != want[target] {
			t.Errorf("deleted %s = %d, want %d", target, res.Deleted[target], want[target])
		}
	}
	if res.LostRaw != 1 || res.LostTyped["http"] != 2 || res.LostTyped["log"] != 1 || len(res.LostTyped) != 2 {
		t.Errorf("lost events raw %d typed %v, want raw 1, http 2, log 1", res.LostRaw, res.LostTyped)
	}

	checks := []struct {
		name  string
		table string
		where string
		args  []any
		want  int64
	}{
		{"history kept", "job_history", "true", nil, 3},
		{"history of 60 days", "job_history", "completed_at < now() - interval '59 days'", nil, 1},
		{"attempt not ended stays", "job_attempt", "ended_at IS NULL", nil, 1},
		{"ended attempts kept", "job_attempt", "ended_at IS NOT NULL", nil, 2},
		{"attempt of 60 days", "job_attempt", "ended_at < now() - interval '59 days'", nil, 1},
		{"result of 60 days", "job_result", "received_at < now() - interval '59 days'", nil, 1},
		{"task history kept", "task_history", "true", nil, 2},
		{"task history of 60 days", "task_history", "id = 'mid'", nil, 1},
		{"stored artifact stays", "job_artifact", "state = 'stored'", nil, 1},
		{"deleted artifacts kept", "job_artifact", "state = 'deleted'", nil, 2},
		{"deleted artifact of 60 days", "job_artifact", "state = 'deleted' AND created_at < now() - interval '59 days'", nil, 1},
		{"chunks left", "job_log_chunk", "true", nil, 5},
		{"chunk of the active job", "job_log_chunk", "job_id = $1", []any{active}, 1},
		{"token left", "job_token", "true", nil, 1},
		{"cancel of the active job", "job_cancel", "job_id = $1", []any{active}, 1},
		{"newest fire of schedule-all", "scheduler_fire", "name = 'schedule-all'", nil, 1},
		{"fires of schedule-hot", "scheduler_fire", "name = 'schedule-hot'", nil, 1},
		{"pool check in use", "pool_check", "config_checksum = $1", []any{checksum(11)}, 1},
		{"running pool check", "pool_check", "state = 'running'", nil, 1},
		{"pool checks of q", "pool_check", "pool = 'q'", nil, 1},
		{"outbox left", "event_outbox", "true", nil, 1},
		{"audit left", "audit_log", "true", nil, 1},
		{"cache of a new removal", "repo_cache", "repo_id = $1", []any{cacheNew}, 1},
		{"removed repo with history", "repo", "id = $1", []any{withHistory}, 1},
		{"removed repo with a job", "repo", "id = $1", []any{withJob}, 1},
		{"removed repo gone", "repo", "id = $1", []any{gone}, 0},
		{"repo removed 60 days ago", "repo", "id = $1", []any{mid}, 1},
		{"org removed 60 days ago", "org", "id = $1", []any{orgMid}, 1},
		{"org with a task", "org", "id = $1", []any{orgTask}, 1},
		{"org with a repository", "org", "id = $1", []any{orgRepo}, 1},
		{"org gone", "org", "id = $1", []any{orgGone}, 0},
		{"jobs untouched", "job", "true", nil, jobsBefore},
		{"session-expire task", "task", "action = 'session-expire' AND executor = 'api' AND reason = 'parent-task' AND dedup_key = 'session-expire' AND priority = 10", nil, 1},
	}
	for _, c := range chunks {
		if got := count(e, "job_log_chunk", "job_id = $1 AND seq = $2", c.job, c.seq) == 1; got != c.stays {
			t.Errorf("chunk %s age %s raw_pending %v: stays %v, want %v", c.job, c.age, c.raw, got, c.stays)
		}
	}
	for _, c := range checks {
		if got := count(e, c.table, c.where, c.args...); got != c.want {
			t.Errorf("%s: %d rows, want %d", c.name, got, c.want)
		}
	}

	// A second run deletes nothing and adds no second session-expire task.
	res, err = retention.RunController(ctx, fencer, f, tasks, s)
	if err != nil {
		t.Fatal(err)
	}
	for target, n := range res.Deleted {
		if n != 0 {
			t.Errorf("second run deleted %d rows of %s", n, target)
		}
	}
	if n := count(e, "task", "action = 'session-expire'"); n != 1 {
		t.Errorf("session-expire tasks = %d, want 1 (dedup_key)", n)
	}
	if _, err := retention.RunController(ctx, fencer, f, tasks, retention.Settings{}); err == nil {
		t.Error("zero settings accepted")
	}
}

func checksum(i int) string { return "c" + string(rune('a'+i)) }

// TestSessionExpireTask: the task of Spec 4.10.2 that the retention adds.
func TestSessionExpireTask(t *testing.T) {
	n := retention.SessionExpireTask()
	if n.Executor != model.ExecutorAPI || n.Type != model.TaskInternal || n.Action != model.TaskSessionExpire ||
		n.Reason != model.TaskReasonParentTask || n.Priority != 10 || n.DedupKey != "session-expire" {
		t.Errorf("task %+v", n)
	}
}

// TestSettings: the defaults of Spec 3.6.1 and Spec 9.2, and the map from
// the section retention.
func TestSettings(t *testing.T) {
	d := retention.DefaultSettings()
	if d.HistoryDays != 120 || d.JobLogDays != 30 || d.LiveLogChunkDays != 2 || d.EventOutboxDays != 7 ||
		d.AuditDays != 365 || d.RemovedRepoCacheDays != 30 || d.WebhookInboxDays != 7 {
		t.Errorf("defaults %+v", d)
	}
	c := config.Retention{JobLogDays: 1, HistoryDays: 2, WebhookInboxDays: 3, EventOutboxDays: 4, AuditDays: 5,
		LiveLogChunkDays: 6, RemovedRepoCacheDays: 7}
	got := retention.FromConfig(c)
	want := retention.Settings{JobLogDays: 1, HistoryDays: 2, WebhookInboxDays: 3, EventOutboxDays: 4, AuditDays: 5,
		LiveLogChunkDays: 6, RemovedRepoCacheDays: 7}
	if got.JobLogDays != want.JobLogDays || got.HistoryDays != want.HistoryDays || got.WebhookInboxDays != want.WebhookInboxDays ||
		got.EventOutboxDays != want.EventOutboxDays || got.AuditDays != want.AuditDays ||
		got.LiveLogChunkDays != want.LiveLogChunkDays || got.RemovedRepoCacheDays != want.RemovedRepoCacheDays {
		t.Errorf("FromConfig = %+v, want %+v", got, want)
	}
}
