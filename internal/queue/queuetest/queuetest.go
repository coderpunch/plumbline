// Package queuetest holds the database fixtures of the queue, lease and
// retention tests (Spec 3.7.8): a migrated scratch database, pools that log
// in as the Plumbline roles, and rows of tenant, org and repo.
package queuetest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
)

// Env is one scratch database with a superuser connection for fixtures.
type Env struct {
	T     testing.TB
	URL   string
	Admin *pgx.Conn
}

// New creates a migrated scratch database. It skips the test without the
// build tag integration, or without PLUMBLINE_TEST_DATABASE_URL or
// TEST_DATABASE_URL (dbtest.BaseURL, Spec 13.1.5).
func New(t testing.TB) *Env {
	t.Helper()
	u := dbtest.New(t)
	return &Env{T: t, URL: u, Admin: dbtest.Conn(t, u)}
}

// Pool returns a pool that logs in as role (dbtest.URLAs), so that a missing
// grant or a row-level security policy fails the test.
func (e *Env) Pool(role string) *pgxpool.Pool {
	e.T.Helper()
	cfg, err := pgxpool.ParseConfig(dbtest.URLAs(e.T, e.URL, role))
	if err != nil {
		e.T.Fatal(err)
	}
	cfg.MaxConns = 8
	p, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		e.T.Fatal(err)
	}
	e.T.Cleanup(p.Close)
	return p
}

// Exec runs a fixture statement as the superuser.
func (e *Env) Exec(sql string, args ...any) {
	e.T.Helper()
	if _, err := e.Admin.Exec(context.Background(), sql, args...); err != nil {
		e.T.Fatalf("fixture %q: %v", sql, err)
	}
}

// Int reads one integer as the superuser.
func (e *Env) Int(sql string, args ...any) int64 {
	e.T.Helper()
	var n int64
	if err := e.Admin.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.T.Fatalf("query %q: %v", sql, err)
	}
	return n
}

// Scan reads one row as the superuser.
func (e *Env) Scan(sql string, args []any, dest ...any) {
	e.T.Helper()
	if err := e.Admin.QueryRow(context.Background(), sql, args...).Scan(dest...); err != nil {
		e.T.Fatalf("query %q: %v", sql, err)
	}
}

// Org inserts an organization of tenant (the tenant row too, if needed) and
// returns its ID.
func (e *Env) Org(tenant, name string) int64 {
	e.T.Helper()
	e.Exec(`INSERT INTO plumbline.tenant (id) VALUES ($1) ON CONFLICT DO NOTHING`, tenant)
	return e.Int(`INSERT INTO plumbline.org (tenant_id, platform_key, name, installation_id)
VALUES ($1, 'org:' || $2::text, $2, abs(hashtext($2::text))::bigint) RETURNING id`, tenant, name)
}

// Repo inserts an installed, enabled repository of org and returns its ID.
func (e *Env) Repo(orgID int64, fullName string) int64 {
	e.T.Helper()
	parts := strings.Split(fullName, "/")
	return e.Int(`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name)
VALUES ($1, 'repo:' || $2::text, $2, $3) RETURNING id`, orgID, fullName, parts[len(parts)-1])
}

// Lease takes the lease name with pool for a new holder and a TTL of one
// minute. It fails the test if the take does not pass.
func (e *Env) Lease(pool *pgxpool.Pool, name string) leader.Fence {
	e.T.Helper()
	h, err := leader.NewHolder("test-pod")
	if err != nil {
		e.T.Fatal(err)
	}
	tk, err := leader.NewStore(pool).Take(context.Background(), name, h, time.Minute)
	if err != nil || tk == nil {
		e.T.Fatalf("take of lease %s: %v, %v", name, tk, err)
	}
	return tk.Fence
}

// ExpireLease ends the lease name at once (as the superuser), so that the
// next take passes.
func (e *Env) ExpireLease(name string) {
	e.T.Helper()
	e.Exec(`UPDATE plumbline.leader_lease SET expires_at = now() - interval '1 second' WHERE name = $1`, name)
}
