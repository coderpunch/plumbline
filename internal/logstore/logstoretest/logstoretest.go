// Package logstoretest has the database fixtures of the tests of the
// packages logstore, jobapi and ingest: a migrated scratch database
// (dbtest.New), pools that log in as plumbline_api and plumbline_controller
// (so each test also checks the grants of Spec 3.2.12), and active jobs
// with a job API token.
package logstoretest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
)

// Env is one scratch database.
type Env struct {
	URL        string
	Admin      *pgx.Conn     // superuser, for fixtures and checks
	API        *pgxpool.Pool // plumbline_api
	Controller *pgxpool.Pool // plumbline_controller
}

// New makes a scratch database; it skips the test without the build tag
// integration, or without PLUMBLINE_TEST_DATABASE_URL or TEST_DATABASE_URL
// (dbtest.BaseURL, Spec 13.1.5).
func New(t testing.TB) *Env {
	t.Helper()
	u := dbtest.New(t)
	e := &Env{URL: u, Admin: dbtest.Conn(t, u)}
	e.API = pool(t, dbtest.URLAs(t, u, dbtest.RoleAPI))
	e.Controller = pool(t, dbtest.URLAs(t, u, dbtest.RoleController))
	e.Exec(t, `INSERT INTO plumbline.platform (type, endpoint) VALUES ('github', 'https://api.github.com/')`)
	e.Exec(t, `INSERT INTO plumbline.tenant (id) VALUES ('default')`)
	return e
}

func pool(t testing.TB, url string) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	p, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// Exec runs a statement as the superuser.
func (e *Env) Exec(t testing.TB, sql string, args ...any) {
	t.Helper()
	if _, err := e.Admin.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
}

// Int runs a query of one integer as the superuser.
func (e *Env) Int(t testing.TB, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := e.Admin.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
	return n
}

// Repo inserts the organization (once) and the repository fullName.
func (e *Env) Repo(t testing.TB, fullName string) (orgID, repoID int64) {
	t.Helper()
	org, name, _ := strings.Cut(fullName, "/")
	ctx := context.Background()
	err := e.Admin.QueryRow(ctx, `SELECT id FROM plumbline.org WHERE name = $1`, org).Scan(&orgID)
	if err != nil {
		orgID = e.Int(t, `INSERT INTO plumbline.org (tenant_id, platform_key, name, installation_id)
VALUES ('default', $1, $1, (SELECT coalesce(max(installation_id), 0) + 1 FROM plumbline.org)) RETURNING id`, org)
	}
	repoID = e.Int(t, `INSERT INTO plumbline.repo (org_id, platform_key, full_name, name)
VALUES ($1, $2, $2, $3) RETURNING id`, orgID, fullName, name)
	return orgID, repoID
}

// Job is an active job with attempt Attempt and its job API token.
type Job struct {
	ID        uuid.UUID
	OrgID     int64
	RepoID    int64
	FullName  string
	Attempt   int
	ClaimedAt time.Time
	LogKey    string
	Token     string // the job API token (base64url of 256 random bits)
	TokenHash [32]byte
}

// ActiveJob inserts a repository, a job in state running with attempt 1, its
// job_attempt row and a job_token row that expires in one hour.
func (e *Env) ActiveJob(t testing.TB, fullName string) Job {
	t.Helper()
	orgID, repoID := e.Repo(t, fullName)
	j := Job{ID: uuid.New(), OrgID: orgID, RepoID: repoID, FullName: fullName, Attempt: 1,
		ClaimedAt: time.Date(2026, 11, 28, 10, 30, 0, 0, time.UTC)}
	j.LogKey = fullName + "/" + j.ClaimedAt.Format("20060102_150405") + "_" + j.ID.String() + ".log"
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch,
       pool, queue_at_dequeue, attempts, log_key, size_class, started_at)
VALUES ($1, $2, 'hourly', 10, 'running', $3, 1, 'default', 'main', 1, $4, 'm', $3)`, j.ID, repoID, j.ClaimedAt, j.LogKey)
	e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 1, $2, $3, 1, 'default', 'main', $4)`, j.ID, repoID, j.ClaimedAt, j.LogKey)
	j.Token, j.TokenHash = e.AddToken(t, j, time.Hour)
	return j
}

// AddToken inserts a job_token row for the attempt of j that expires after
// ttl (negative: already expired). It returns the token and its hash.
func (e *Env) AddToken(t testing.TB, j Job, ttl time.Duration) (string, [32]byte) {
	t.Helper()
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(raw[:])
	e.Exec(t, `INSERT INTO plumbline.job_token (token_hash, job_id, attempt, repo_id, tenant_id, expires_at)
VALUES ($1, $2, $3, $4, 'default', now() + make_interval(secs => $5))`, hash[:], j.ID, j.Attempt, j.RepoID, ttl.Seconds())
	return base64.RawURLEncoding.EncodeToString(raw[:]), hash
}

// Finish moves the job of j to job_history with completed_at = now() - age,
// as the finalize does (Spec 3.3.7).
func (e *Env) Finish(t testing.TB, j Job, age time.Duration) {
	t.Helper()
	e.Exec(t, `WITH done AS (DELETE FROM plumbline.job WHERE id = $1 RETURNING *)
INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, claimed_at, completed_at, attempts,
       log_key, outcome, termination)
SELECT id, repo_id, reason, priority, added_at, claimed_at, now() - make_interval(secs => $2), attempts,
       log_key, 'success', 'success' FROM done`, j.ID, age.Seconds())
	e.Exec(t, `UPDATE plumbline.job_token SET revoked_at = now() WHERE job_id = $1`, j.ID)
}
