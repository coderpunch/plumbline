package dbtest_test

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/store"
)

// Spec 3.7.8: New makes one migrated database plumbline_test_<12 hex> for each
// test, owned by plumbline_migrate, and drops it at cleanup.
func TestNewMakesAMigratedScratchDatabase(t *testing.T) {
	ctx := context.Background()
	var name string
	t.Run("scratch", func(t *testing.T) {
		db := dbtest.New(t)
		u, err := url.Parse(db)
		if err != nil {
			t.Fatal(err)
		}
		name = strings.TrimPrefix(u.Path, "/")
		if len(name) != len("plumbline_test_")+12 || !strings.HasPrefix(name, "plumbline_test_") {
			t.Fatalf("database name = %q", name)
		}
		admin := dbtest.Conn(t, db)
		var owner string
		if err := admin.QueryRow(ctx, `SELECT datdba::regrole::text FROM pg_database WHERE datname = current_database()`).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		if owner != dbtest.RoleMigrate {
			t.Fatalf("database owner = %q", owner)
		}
		if err := store.CheckSchema(ctx, admin, store.RequiredSchemaController); err != nil {
			t.Fatalf("scratch database is not migrated: %v", err)
		}
		if other := dbtest.New(t); other == db {
			t.Fatal("two calls returned the same database")
		}
	})
	admin := dbtest.Conn(t, dbtest.BaseURL(t))
	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatalf("scratch database %s was not dropped", name)
	}
}

// Spec 3.7.8: the four roles have their real names and ConnAs logs in as
// each of them.
func TestConnAsLogsInAsEachRole(t *testing.T) {
	db := dbtest.New(t)
	want := []string{"plumbline_migrate", "plumbline_controller", "plumbline_api", "plumbline_webhook"}
	if len(dbtest.Roles) != len(want) {
		t.Fatalf("Roles = %v", dbtest.Roles)
	}
	for i, role := range dbtest.Roles {
		if role != want[i] {
			t.Fatalf("Roles = %v, want %v", dbtest.Roles, want)
		}
		var user, session string
		if err := dbtest.ConnAs(t, db, role).QueryRow(context.Background(), `SELECT current_user, session_user`).Scan(&user, &session); err != nil {
			t.Fatal(err)
		}
		if user != role || session != role {
			t.Fatalf("ConnAs(%s): current_user %s, session_user %s", role, user, session)
		}
	}
}
