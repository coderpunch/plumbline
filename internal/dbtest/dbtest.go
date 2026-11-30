// Package dbtest provides scratch PostgreSQL databases for integration tests
// (Spec 3.7.8, port of prototype:internal/dbtest/dbtest.go).
//
// All tests share one disposable PostgreSQL instance. Each call of New makes
// a new database plumbline_test_<12 hex> in it, owned by plumbline_migrate,
// and runs all migrations. The four Plumbline roles have their real names,
// because migration 0001 names them in its grants; the helper creates them
// one time for the instance if they do not exist.
//
// The tests that use it are tests of the level pg: they run only with the
// build tag integration (Spec 13.1.5); without the tag they skip. The
// instance URL comes from PLUMBLINE_TEST_DATABASE_URL (Spec 9.3). It must
// name a superuser, or a role that can create roles and databases. Without
// the variable, local runs skip the test and CI runs (CI set) fail.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/store"
)

// The four database roles of Spec 3.2.2.
const (
	RoleMigrate    = "plumbline_migrate"
	RoleController = "plumbline_controller"
	RoleAPI        = "plumbline_api"
	RoleWebhook    = "plumbline_webhook"
)

// Roles lists the four roles in a fixed order.
var Roles = []string{RoleMigrate, RoleController, RoleAPI, RoleWebhook}

// rolePassword is the login password of the test roles. The instance is
// disposable and serves only tests.
const rolePassword = "plumbline-test"

// rolesLockKey serializes the role creation of parallel test processes on one
// instance (ASCII "plbroles").
const rolesLockKey int64 = 0x706c62726f6c6573

// BaseURL returns the URL of the test instance. It skips the test when no URL
// is set, or fails it in CI (Spec 3.7.8, Spec 13.1).
//
// Spec 13.1.5: "Go build tags select the levels: no tag for go, integration
// for pg". A database test is a pg test: without the build tag integration
// it always skips, so that the go level `go test ./...` uses no database
// (Spec 13.1.2), also in CI and with a URL. The CI fail rule applies only
// with the tag.
//
// Design choice: TEST_DATABASE_URL, the prototype variable, is a fallback for
// PLUMBLINE_TEST_DATABASE_URL, so existing development setups keep working.
//
// Design choice: the tag is read here, in the one helper that every
// database test calls, and not in a build constraint of each test file, so
// that the test files of a package that mix go and pg tests compile at both
// levels and the go tests keep running at the go level.
func BaseURL(t testing.TB) string {
	t.Helper()
	base, skip, fail := baseURL(os.Getenv)
	if fail != "" {
		t.Fatal(fail)
	}
	if skip != "" {
		t.Skip(skip)
	}
	return base
}

// baseURL is the decision of BaseURL: the URL, or the reason to skip or to
// fail the test.
func baseURL(getenv func(string) string) (base, skip, fail string) {
	if !integration {
		return "", "database test of the level pg; run it with go test -tags integration (Spec 13.1.5)", ""
	}
	base = getenv("PLUMBLINE_TEST_DATABASE_URL")
	if base == "" {
		base = getenv("TEST_DATABASE_URL")
	}
	if base == "" {
		if getenv("CI") != "" {
			return "", "", "PLUMBLINE_TEST_DATABASE_URL is not set; database tests must run in CI"
		}
		return "", "PLUMBLINE_TEST_DATABASE_URL not set; skipping database integration test", ""
	}
	return base, "", ""
}

// New creates a scratch database, runs all migrations as plumbline_migrate
// and returns a superuser connection string for it. The database is dropped
// when the test finishes.
func New(t testing.TB) string {
	t.Helper()
	u := NewEmpty(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := store.Migrate(ctx, URLAs(t, u, RoleMigrate), "dbtest"); err != nil {
		t.Fatalf("migrating scratch database: %v", err)
	}
	return u
}

// NewEmpty is New without the migrations: the database exists, is owned by
// plumbline_migrate and has no schema plumbline. The migration tests use it.
func NewEmpty(t testing.TB) string {
	t.Helper()
	base := BaseURL(t)

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "plumbline_test_" + hex.EncodeToString(suffix[:])

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connecting to the test instance: %v", err)
	}
	defer func() { _ = admin.Close(context.Background()) }()
	if err := ensureRoles(ctx, admin); err != nil {
		t.Fatalf("creating the Plumbline roles: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER "+RoleMigrate); err != nil {
		t.Fatalf("creating scratch database: %v", err)
	}

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		admin, err := pgx.Connect(ctx, base)
		if err != nil {
			t.Logf("dropping scratch database %s: %v", name, err)
			return
		}
		defer func() { _ = admin.Close(ctx) }()
		// FORCE kicks any connection a test forgot to close.
		if _, err := admin.Exec(ctx, fmt.Sprintf("DROP DATABASE %s WITH (FORCE)", name)); err != nil {
			t.Logf("dropping scratch database %s: %v", name, err)
		}
	})

	pu, err := url.Parse(base)
	if err != nil {
		t.Fatalf("the test database URL is not a URL: %v", err)
	}
	pu.Path = "/" + name
	return pu.String()
}

// ensureRoles creates the four login roles one time for the instance. A
// transaction-scoped advisory lock serializes parallel test processes. Roles
// that exist stay as they are.
func ensureRoles(ctx context.Context, admin *pgx.Conn) error {
	tx, err := admin.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, rolesLockKey); err != nil {
		return err
	}
	for _, role := range Roles {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, role).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		// No role owns a table except plumbline_migrate, and no role has
		// BYPASSRLS (Spec 11.4.1).
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS`,
			pgx.Identifier{role}.Sanitize(), rolePassword)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// URLAs returns connString with the user and password of one of the four
// roles.
func URLAs(t testing.TB, connString, role string) string {
	t.Helper()
	if !slices.Contains(Roles, role) {
		t.Fatalf("unknown Plumbline role %q", role)
	}
	u, err := url.Parse(connString)
	if err != nil {
		t.Fatalf("the test database URL is not a URL: %v", err)
	}
	u.User = url.UserPassword(role, rolePassword)
	return u.String()
}

// Conn opens a direct superuser connection for fixtures (inserting rows,
// inspecting rows); closed automatically. A superuser bypasses row-level
// security.
func Conn(t testing.TB, connString string) *pgx.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, connString)
	if err != nil {
		t.Fatalf("connecting to scratch database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// ConnAs opens a connection that logs in as one of the four roles, to test
// the grants and the row-level security (Spec 3.7.8, ST-09); closed
// automatically.
func ConnAs(t testing.TB, connString, role string) *pgx.Conn {
	t.Helper()
	return Conn(t, URLAs(t, connString, role))
}
