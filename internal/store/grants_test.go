package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/dbtest"
)

const (
	activeJob  = "00000000-0000-4000-8000-000000000001"
	pendingJob = "00000000-0000-4000-8000-000000000002"
	newJob     = "00000000-0000-4000-8000-000000000003"
)

// grantFixture inserts, as superuser, the rows that the ST-09 statements
// read: three repositories, one active and one pending job, a scheduler fire
// and a webhook delivery.
const grantFixture = `
SET search_path TO plumbline;
INSERT INTO tenant (id) VALUES ('default');
INSERT INTO org (tenant_id, platform_key, name, installation_id) VALUES ('default', '1', 'acme', 10);
INSERT INTO repo (org_id, platform_key, full_name, name)
SELECT id, k, 'acme/' || n, n FROM org, (VALUES ('11', 'one'), ('12', 'two'), ('13', 'three')) AS v (k, n);
INSERT INTO job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool, queue_at_dequeue)
SELECT '` + activeJob + `', id, 'hourly', 10, 'running', now(), 1, 'default', 'main' FROM repo WHERE name = 'one';
INSERT INTO job (id, repo_id, reason, priority)
SELECT '` + pendingJob + `', id, 'hourly', 10 FROM repo WHERE name = 'two';
INSERT INTO scheduler_fire (name, fire_at, epoch) VALUES ('schedule-hot', '2026-11-29T10:00:00Z', 1);
INSERT INTO webhook_inbox (delivery_id, event, body) VALUES ('d-1', 'push', '\x7b7d');
INSERT INTO job_result (job_id, attempt, repo_id, cli_status) SELECT '` + activeJob + `', 1, id, 'done' FROM repo WHERE name = 'one';
`

// outcome of one statement.
const (
	allowed = iota // runs; rows is checked when wantRows >= 0
	denied         // fails with SQLSTATE 42501 (grant or row-level security)
)

type grantCase struct {
	name     string
	sql      string
	want     int
	wantRows int64 // -1: not checked
}

// ST-09 (Spec 3.2.12, Spec 11.4.1, NFR-SEC-005): for each role, allowed and
// refused statements on the key tables. Each statement runs in its own
// transaction, which the test rolls back.
func TestGrantsAndRowLevelSecurity(t *testing.T) {
	ctx := ctxT(t)
	db := dbtest.New(t)
	if _, err := dbtest.Conn(t, db).Exec(ctx, grantFixture); err != nil {
		t.Fatal(err)
	}

	cases := map[string][]grantCase{
		dbtest.RoleWebhook: {
			{"insert a delivery", `INSERT INTO webhook_inbox (delivery_id, platform, event, body)
				VALUES ('d-2', 'github', 'push', '\x7b7d') ON CONFLICT (delivery_id) DO NOTHING`, allowed, 1},
			{"duplicate delivery is a no-op", `INSERT INTO webhook_inbox (delivery_id, platform, event, body)
				VALUES ('d-1', 'github', 'push', '\x7b7d') ON CONFLICT (delivery_id) DO NOTHING`, allowed, 0},
			{"read delivery_id", `SELECT delivery_id FROM webhook_inbox`, allowed, -1},
			{"read schema_migrations", `SELECT max(version) FROM schema_migrations`, allowed, -1},
			{"read body", `SELECT body FROM webhook_inbox`, denied, -1},
			{"insert action", `INSERT INTO webhook_inbox (delivery_id, event, body, action) VALUES ('d-3', 'push', '\x7b7d', 'x')`, denied, -1},
			{"returning body", `INSERT INTO webhook_inbox (delivery_id, event, body) VALUES ('d-4', 'push', '\x7b7d') RETURNING body`, denied, -1},
			{"update", `UPDATE webhook_inbox SET attempts = 1`, denied, -1},
			{"delete", `DELETE FROM webhook_inbox`, denied, -1},
			{"read job", `SELECT id FROM job`, denied, -1},
			{"read pool_state", `SELECT pool FROM pool_state`, denied, -1},
			{"ddl", `CREATE TABLE plumbline.x (id int)`, denied, -1},
		},
		dbtest.RoleController: {
			{"update scheduler_fire.task_id", `UPDATE scheduler_fire SET task_id = 't-1' WHERE name = 'schedule-hot'`, allowed, 1},
			{"update scheduler_fire.epoch", `UPDATE scheduler_fire SET epoch = 2`, denied, -1},
			{"insert a system cancel", `INSERT INTO job_cancel (job_id, requested_by, reason)
				VALUES ('` + activeJob + `', 'system:app-sync', 'removed')`, allowed, 1},
			{"update job_cancel", `UPDATE job_cancel SET reason = 'user'`, denied, -1},
			{"change an active job", `UPDATE job SET state = 'finishing', finishing_at = now() WHERE id = '` + activeJob + `'`, allowed, 1},
			{"read delivery_id", `SELECT delivery_id FROM webhook_inbox`, allowed, -1},
			{"read webhook body", `SELECT body FROM webhook_inbox`, denied, -1},
			{"inbox retention delete", `DELETE FROM webhook_inbox WHERE received_at < now()`, denied, -1},
			{"read job_result scalars", `SELECT cli_status, disk_used_bytes FROM job_result`, allowed, -1},
			{"read artifact_errors", `SELECT artifact_errors FROM job_result`, denied, -1},
			{"read api_key", `SELECT id FROM api_key`, denied, -1},
			{"read ui_session", `SELECT subject FROM ui_session`, denied, -1},
			{"read artifact parts", `SELECT data FROM job_artifact_part`, denied, -1},
			{"read repo cache data", `SELECT data FROM repo_cache`, denied, -1},
			{"renew own lease", `UPDATE leader_lease SET holder = 'c-1' WHERE name = 'controller'`, allowed, 1},
			{"events lease is invisible to the update", `UPDATE leader_lease SET holder = 'c-1' WHERE name = 'events'`, allowed, 0},
			// Migration 0002 (Design choice: M3 Q-83, Q-57): the leader writes pool_state.
			{"upsert pool_state", `INSERT INTO pool_state (pool, config_checksum, image) VALUES ('default', 'c1', 'img:1')
				ON CONFLICT (pool) DO UPDATE SET image_state = 'usable', updated_at = now()`, allowed, 1},
			{"delete pool_state", `DELETE FROM pool_state WHERE pool = 'gone'`, allowed, 0},
			{"claim writes dry_run", `UPDATE job_attempt SET dry_run = true WHERE false`, allowed, 0},
			// Migration 0003 (Design choice: M5 Q-69): the scan runs in the api role only.
			{"read remediate_ecosystem", `SELECT ecosystem FROM remediate_ecosystem`, denied, -1},
			{"read remediate_advisory_seen", `SELECT advisory_id FROM remediate_advisory_seen`, denied, -1},
			{"ddl", `CREATE TABLE plumbline.x (id int)`, denied, -1},
		},
		dbtest.RoleAPI: {
			{"insert a pending job", `INSERT INTO job (id, repo_id, reason, priority)
				SELECT '` + newJob + `', id, 'api-request', 50 FROM repo WHERE name = 'three'`, allowed, 1},
			{"insert an active job", `INSERT INTO job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool, queue_at_dequeue)
				SELECT '` + newJob + `', id, 'api-request', 50, 'claimed', now(), 1, 'default', 'main' FROM repo WHERE name = 'three'`, denied, -1},
			{"move a job out of pending", `UPDATE job SET state = 'claimed', claimed_at = now(), claimed_epoch = 1,
				pool = 'default', queue_at_dequeue = 'main' WHERE id = '` + pendingJob + `'`, denied, -1},
			{"change a pending job", `UPDATE job SET priority = 90 WHERE id = '` + pendingJob + `'`, allowed, 1},
			{"active job is invisible to the update", `UPDATE job SET priority = 90 WHERE id = '` + activeJob + `'`, allowed, 0},
			{"active job is invisible to the delete", `DELETE FROM job WHERE id = '` + activeJob + `'`, allowed, 0},
			{"purge a pending job", `DELETE FROM job WHERE id = '` + pendingJob + `'`, allowed, 1},
			{"read an active job", `SELECT id FROM job WHERE id = '` + activeJob + `'`, allowed, -1},
			{"request a cancel", `INSERT INTO job_cancel (job_id, requested_by) VALUES ('` + activeJob + `', 'user:a')`, allowed, 1},
			{"renew events lease", `UPDATE leader_lease SET holder = 'a-1' WHERE name = 'events'`, allowed, 1},
			{"controller lease is invisible to the update", `UPDATE leader_lease SET holder = 'a-1' WHERE name = 'controller'`, allowed, 0},
			{"update repo report columns", `UPDATE repo SET vulnerable_at = now(), updated_at = now() WHERE name = 'one'`, allowed, 1},
			{"update repo full_name", `UPDATE repo SET full_name = 'acme/other' WHERE name = 'one'`, denied, -1},
			{"write org", `INSERT INTO org (tenant_id, platform_key, name) VALUES ('default', '2', 'other')`, denied, -1},
			{"insert into the inbox", `INSERT INTO webhook_inbox (delivery_id, event, body) VALUES ('d-5', 'push', '\x7b7d')`, denied, -1},
			{"read webhook body", `SELECT body FROM webhook_inbox`, allowed, -1},
			{"inbox retention delete", `DELETE FROM webhook_inbox WHERE received_at < now() - interval '7 days'`, allowed, 0},
			{"update scheduler fire", `UPDATE scheduler_fire SET task_id = 't-1'`, denied, -1},
			{"change job history", `UPDATE job_history SET attempts = 2`, denied, -1},
			// Migration 0002 (Design choice: M3 Q-83, Q-57): the api only reads.
			{"read pool_state", `SELECT pool, config_checksum, renovate_version, image_state FROM pool_state`, allowed, -1},
			{"write pool_state", `INSERT INTO pool_state (pool, config_checksum, image) VALUES ('x', 'c', 'i')`, denied, -1},
			{"read job_attempt.dry_run", `SELECT dry_run FROM job_attempt`, allowed, -1},
			{"write job_attempt.dry_run", `UPDATE job_attempt SET dry_run = true`, denied, -1},
			// Migration 0003 (Design choice: M5 Q-69): the remediate scan state.
			{"upsert remediate_ecosystem", `INSERT INTO remediate_ecosystem (ecosystem, last_modified_seen, last_scan_at)
				VALUES ('npm', now(), now()) ON CONFLICT (ecosystem) DO UPDATE SET last_scan_at = now()`, allowed, 1},
			{"prune remediate_advisory_seen", `DELETE FROM remediate_advisory_seen WHERE seen_at < now()`, allowed, 0},
			{"ddl", `CREATE TABLE plumbline.x (id int)`, denied, -1},
		},
	}

	for role, list := range cases {
		t.Run(role, func(t *testing.T) {
			conn := dbtest.ConnAs(t, db, role)
			var user string
			if err := conn.QueryRow(ctx, `SELECT current_user`).Scan(&user); err != nil || user != role {
				t.Fatalf("logged in as %q (%v), want %q", user, err, role)
			}
			if _, err := conn.Exec(ctx, `SET search_path TO plumbline`); err != nil {
				t.Fatal(err)
			}
			for _, tc := range list {
				t.Run(tc.name, func(t *testing.T) { runGrantCase(t, ctx, conn, tc) })
			}
		})
	}
}

func runGrantCase(t *testing.T, ctx context.Context, conn *pgx.Conn, tc grantCase) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	tag, err := tx.Exec(ctx, tc.sql)
	var pgErr *pgconn.PgError
	switch tc.want {
	case allowed:
		if err != nil {
			t.Fatalf("refused: %v", err)
		}
		if tc.wantRows >= 0 && tag.RowsAffected() != tc.wantRows {
			t.Fatalf("rows = %d, want %d", tag.RowsAffected(), tc.wantRows)
		}
	case denied:
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Fatalf("error = %v, want SQLSTATE 42501", err)
		}
	}
}

// Spec 11.4.1: plumbline_migrate owns every object; no runtime role owns a
// table or bypasses row-level security, and both policy tables have it on.
func TestOwnershipAndRLSFlags(t *testing.T) {
	ctx := ctxT(t)
	admin := dbtest.Conn(t, dbtest.New(t))
	var foreign int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'plumbline' AND c.relowner <> 'plumbline_migrate'::regrole`).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	if foreign != 0 {
		t.Fatalf("%d objects of schema plumbline are not owned by plumbline_migrate", foreign)
	}
	var bypass int
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_roles
		WHERE rolname LIKE 'plumbline\_%' AND (rolsuper OR rolbypassrls)`).Scan(&bypass); err != nil {
		t.Fatal(err)
	}
	if bypass != 0 {
		t.Fatalf("%d Plumbline roles are superusers or bypass row-level security", bypass)
	}
	rows, err := admin.Query(ctx, `SELECT relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'plumbline' AND c.relrowsecurity ORDER BY relname`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "job" || names[1] != "leader_lease" {
		t.Fatalf("tables with row-level security = %v, want [job leader_lease]", names)
	}
}
