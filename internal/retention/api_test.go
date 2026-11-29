package retention_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
	"github.com/coderpunch/plumbline/internal/retention"
)

// TestSessionExpire: the task session-expire of plumbline-api deletes the
// expired sessions and the API key rows 90 days after the earlier of
// revoked_at and expires_at (Spec 3.6.2, Spec 3.6.3). It runs as
// plumbline_api.
func TestSessionExpire(t *testing.T) {
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	session := `INSERT INTO plumbline.ui_session (id_hash, subject, mode, csrf_hash, expires_at) VALUES (sha256($1::bytea), 's', 'oidc', '\x00', now() + $2::interval)`
	e.Exec(session, "expired", "-1 minute")
	e.Exec(session, "valid", "1 hour")
	key := `INSERT INTO plumbline.api_key (id, name, secret_hash, scopes, created_by, expires_at, revoked_at)
VALUES ($1, 'k', '\x00', '{read}', 'admin', now() + $2::interval, now() + $3::interval)`
	e.Exec(key, "revokedold", "1 year", "-91 days")    // goes
	e.Exec(key, "revokednew", "1 year", "-10 days")    // stays
	e.Exec(key, "expiredold", "-91 days", nil)         // goes: LEAST ignores NULL
	e.Exec(key, "expirednew", "-10 days", nil)         // stays
	e.Exec(key, "activekey1", "30 days", nil)          // stays
	e.Exec(key, "bothold123", "-200 days", "-95 days") // goes

	res, err := retention.SessionExpire(ctx, api)
	if err != nil {
		t.Fatalf("SessionExpire: %v", err)
	}
	if res.Deleted[retention.TargetUISession] != 1 || res.Deleted[retention.TargetAPIKey] != 3 {
		t.Fatalf("deleted %v, want 1 session and 3 keys", res.Deleted)
	}
	if n := count(e, "api_key", "id IN ('revokednew', 'expirednew', 'activekey1')"); n != 3 {
		t.Errorf("kept keys = %d, want 3", n)
	}
	if n := count(e, "ui_session", "expires_at > now()"); n != 1 {
		t.Error("the valid session is gone")
	}
}

// TestInboxCleanup: the inbox worker deletes the inbox rows older than 7
// days in batches of 1000 (Spec 3.6.3), as plumbline_api.
func TestInboxCleanup(t *testing.T) {
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body, received_at)
SELECT 'old-' || g, 'push', '\x7b7d', now() - interval '8 days' FROM generate_series(1, 1200) g`)
	e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body, received_at) VALUES ('new', 'push', '\x7b7d', now() - interval '6 days')`)
	n, err := retention.InboxCleanup(ctx, api, retention.DefaultSettings().WebhookInboxDays)
	if err != nil || n != 1200 {
		t.Fatalf("InboxCleanup = %d, %v; want 1200", n, err)
	}
	if left := count(e, "webhook_inbox", "true"); left != 1 {
		t.Errorf("inbox rows left = %d, want 1", left)
	}
	if _, err := retention.InboxCleanup(ctx, api, 0); err == nil {
		t.Error("zero days accepted")
	}
	// The controller role cannot run it: it can read only delivery_id.
	if _, err := retention.InboxCleanup(ctx, e.Pool(dbtest.RoleController), 7); err == nil {
		t.Error("the controller role deleted inbox rows")
	}
}

// TestLogExpire: the task log-expire deletes the object of each expired
// stored artifact and of each artifact that is still writing after 1 hour,
// deletes its parts and sets state = 'deleted' (Spec 3.6.3, U-26). A failed
// object delete leaves the row for the next run.
func TestLogExpire(t *testing.T) {
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	org := e.Org("default", "acme")
	repo := e.Repo(org, "acme/a")
	add := func(location, store, state, created, expires string) int64 {
		return e.Int(`INSERT INTO plumbline.job_artifact (job_id, attempt, repo_id, kind, store, location, encoding, state,
        created_at, expires_at, stored_at, sha256)
VALUES (gen_random_uuid(), 1, $1, 'debug-log', $2, $3, 'zstd', $4, now() + $5::interval, now() + $6::interval,
        CASE WHEN $4 = 'stored' THEN now() END, CASE WHEN $4 = 'stored' THEN '\x00'::bytea END)
RETURNING id`, repo, store, location, state, created, expires)
	}
	expired := add("s3://b/expired", "s3", "stored", "-31 days", "-1 day")
	parts := add("pg/expired", "postgres", "stored", "-31 days", "-1 day")
	e.Exec(`INSERT INTO plumbline.job_artifact_part (artifact_id, part_no, data) VALUES ($1, 0, '\x00'), ($1, 1, '\x00')`, parts)
	writing := add("s3://b/writing", "s3", "writing", "-2 hours", "30 days")
	add("s3://b/young-writing", "s3", "writing", "-10 minutes", "30 days")
	add("s3://b/valid", "s3", "stored", "-1 day", "29 days")
	failing := add("s3://b/failing", "s3", "stored", "-31 days", "-1 day")

	var (
		mu      sync.Mutex
		deleted []string
	)
	del := func(_ context.Context, store string, id int64, location string) error {
		if id == failing {
			return errors.New("s3 unavailable")
		}
		mu.Lock()
		deleted = append(deleted, store+":"+location)
		mu.Unlock()
		return nil
	}
	n, err := retention.LogExpire(ctx, api, del)
	if n != 3 || err == nil {
		t.Fatalf("LogExpire = %d, %v; want 3 and the error of the failing row", n, err)
	}
	if len(deleted) != 3 {
		t.Fatalf("object deletes %v", deleted)
	}
	for _, id := range []int64{expired, parts, writing} {
		if count(e, "job_artifact", "id = $1 AND state = 'deleted' AND deleted_at IS NOT NULL", id) != 1 {
			t.Errorf("artifact %d not marked deleted", id)
		}
	}
	if count(e, "job_artifact_part", "artifact_id = $1", parts) != 0 {
		t.Error("parts not deleted")
	}
	if count(e, "job_artifact", "id = $1 AND state = 'stored'", failing) != 1 {
		t.Error("the row of a failed delete changed")
	}
	if count(e, "job_artifact", "state = 'writing'") != 1 || count(e, "job_artifact", "state = 'stored' AND expires_at > now()") != 1 {
		t.Error("a young writing row or a valid row changed")
	}
}
