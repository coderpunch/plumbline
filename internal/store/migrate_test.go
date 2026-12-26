package store_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/remediate/osv"
	"github.com/coderpunch/plumbline/internal/store"
)

const header = "-- plumbline:min-binary-schema 1\n-- plumbline:transaction on\n"

// Spec 3.7.1: file names, the two header lines and the version order.
func TestLoadMigrations(t *testing.T) {
	tests := []struct {
		name    string
		files   map[string]string
		want    []int
		wantErr string
	}{
		{name: "ordered", files: map[string]string{
			"0002_b.sql": "-- plumbline:min-binary-schema 1\n-- plumbline:transaction off\nSELECT 2;\n",
			"0001_a.sql": header + "SELECT 1;\n",
			"README.md":  "ignored",
		}, want: []int{1, 2}},
		{name: "bad name", files: map[string]string{"1_a.sql": header}, wantErr: "NNNN_<name>.sql"},
		{name: "upper-case name", files: map[string]string{"0001_Init.sql": header}, wantErr: "NNNN_<name>.sql"},
		{name: "no header", files: map[string]string{"0001_a.sql": "SELECT 1;\n\n\n"}, wantErr: "line 1"},
		{name: "short file", files: map[string]string{"0001_a.sql": "-- plumbline:min-binary-schema 1\n"}, wantErr: "two header lines"},
		{name: "bad transaction line", files: map[string]string{
			"0001_a.sql": "-- plumbline:min-binary-schema 1\n-- plumbline:transaction maybe\nSELECT 1;\n",
		}, wantErr: "line 2"},
		{name: "min-binary-schema above version", files: map[string]string{
			"0001_a.sql": "-- plumbline:min-binary-schema 2\n-- plumbline:transaction on\nSELECT 1;\n",
		}, wantErr: "newer than the file version"},
		// Spec 3.7.4: min-binary-schema is at most the version before, so
		// that the binaries of the release before keep running.
		{name: "min-binary-schema equal to a later version", files: map[string]string{
			"0001_a.sql": header,
			"0002_b.sql": "-- plumbline:min-binary-schema 2\n-- plumbline:transaction on\nSELECT 2;\n",
		}, wantErr: "at most the version before"},
		{name: "min-binary-schema of the version before", files: map[string]string{
			"0001_a.sql": header,
			"0002_b.sql": "-- plumbline:min-binary-schema 1\n-- plumbline:transaction off\nSELECT 2;\n",
			"0003_c.sql": "-- plumbline:min-binary-schema 2\n-- plumbline:transaction on\nSELECT 3;\n",
		}, want: []int{1, 2, 3}},
		{name: "gap", files: map[string]string{
			"0001_a.sql": header, "0003_c.sql": header,
		}, wantErr: "without a gap"},
		{name: "duplicate", files: map[string]string{
			"0001_a.sql": header, "0001_b.sql": header,
		}, wantErr: "without a gap"},
		{name: "empty", files: map[string]string{"README.md": "x"}, wantErr: "no migration files"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fsys := fstest.MapFS{}
			for name, body := range tc.files {
				fsys[name] = &fstest.MapFile{Data: []byte(body)}
			}
			migs, err := store.LoadMigrations(fsys)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []int
			for _, m := range migs {
				got = append(got, m.Version)
				if m.Checksum != sha256.Sum256([]byte(m.SQL)) {
					t.Errorf("version %d: checksum is not the SHA-256 of the file", m.Version)
				}
			}
			if len(got) != len(tc.want) || got[0] != tc.want[0] || got[len(got)-1] != tc.want[len(tc.want)-1] {
				t.Fatalf("versions = %v, want %v", got, tc.want)
			}
			if !migs[0].Transaction || migs[1].Transaction {
				t.Errorf("transaction flags = %v, %v; want on, off", migs[0].Transaction, migs[1].Transaction)
			}
		})
	}
}

// Spec 3.7.3: schemaVersion is the newest embedded file. Spec 3.2: 0001 holds
// the 34 tables of the catalogue besides schema_migrations.
func TestEmbeddedMigrations(t *testing.T) {
	migs, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if last := migs[len(migs)-1].Version; last != store.SchemaVersion {
		t.Fatalf("newest embedded migration = %d, SchemaVersion = %d", last, store.SchemaVersion)
	}
	first := migs[0]
	if first.Name != "init" || !first.Transaction || first.MinBinarySchema != 1 {
		t.Fatalf("0001 = %+v", first)
	}
	if n := strings.Count(first.SQL, "CREATE TABLE "); n != 34 {
		t.Fatalf("0001 has %d CREATE TABLE statements, want 34", n)
	}
}

// Spec 3.7.4: each embedded migration works with the binaries of the
// release before. A file newer than the schemaVersion of the release before
// (RequiredSchemaAPI, Spec 3.7.3) has a min-binary-schema of at most that
// version, so the old api and webhook stay ready during the upgrade
// (Spec 3.7.5).
func TestEmbeddedMigrationsAllowTheReleaseBefore(t *testing.T) {
	migs, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migs {
		if m.Version > store.RequiredSchemaAPI && m.MinBinarySchema > store.RequiredSchemaAPI {
			t.Errorf("%04d_%s: min-binary-schema %d is newer than %d, the schemaVersion of the release before",
				m.Version, m.Name, m.MinBinarySchema, store.RequiredSchemaAPI)
		}
	}
}

// sqlCommentRE matches the -- line comments and the /* */ block comments.
var sqlCommentRE = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)

// Spec 3.7.4: a migration must not contain TRUNCATE (also Spec 3.6: the
// cleanup never uses TRUNCATE). The other statements of the list (a DELETE
// of user data, a DROP that a supported binary reads) are allowed as contract
// steps or on other data; the review checks them.
func TestEmbeddedMigrationsHaveNoTruncate(t *testing.T) {
	migs, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	truncate := regexp.MustCompile(`(?i)\bTRUNCATE\b`)
	for _, m := range migs {
		if truncate.MatchString(sqlCommentRE.ReplaceAllString(m.SQL, "")) {
			t.Errorf("%04d_%s contains TRUNCATE", m.Version, m.Name)
		}
	}
	// The check itself: a statement is found, a comment is not.
	if !truncate.MatchString(sqlCommentRE.ReplaceAllString("-- note\ntruncate plumbline.job;", "")) ||
		truncate.MatchString(sqlCommentRE.ReplaceAllString("-- never TRUNCATE\n/* TRUNCATE */ SELECT 1;", "")) {
		t.Fatal("the TRUNCATE check does not work")
	}
}

// Spec 3.7.3 (IT-01): refuse an old schema; binary N-1 runs on schema N only
// if min_binary_schema allows it.
func TestSchemaStateCompatible(t *testing.T) {
	tests := []struct {
		name             string
		state            store.SchemaState
		required, binary int
		want             error
	}{
		{"empty database", store.SchemaState{}, 1, 1, store.ErrSchemaBehind},
		{"current", store.SchemaState{Version: 1, MinBinarySchema: 1}, 1, 1, nil},
		{"old schema refused", store.SchemaState{Version: 1, MinBinarySchema: 1}, 2, 2, store.ErrSchemaBehind},
		{"binary N-1 on schema N allowed", store.SchemaState{Version: 2, MinBinarySchema: 1}, 1, 1, nil},
		{"binary N-1 on schema N refused", store.SchemaState{Version: 2, MinBinarySchema: 2}, 1, 1, store.ErrSchemaTooNew},
		{"api one release back", store.SchemaState{Version: 1, MinBinarySchema: 1}, 1, 2, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.state.Compatible(tc.required, tc.binary)
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("Compatible = %v, want %v", err, tc.want)
			}
		})
	}
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// IT-01, Spec 3.7.2: the migration applies to an empty database as
// plumbline_migrate, owns every object, records the file and releases the
// lock. A second run is a no-op.
func TestMigrateEmptyDatabaseAndRerun(t *testing.T) {
	ctx := ctxT(t)
	db := dbtest.NewEmpty(t)
	migURL := dbtest.URLAs(t, db, dbtest.RoleMigrate)

	res, err := store.Migrate(ctx, migURL, "v-test")
	if err != nil {
		t.Fatal(err)
	}
	// Schema 3 (M5): 0001, the expand-only 0002 and 0003, all min-binary-schema 1.
	if len(res.Applied) != 3 || res.Applied[0] != 1 || res.Applied[1] != 2 || res.Applied[2] != 3 || res.DatabaseAhead {
		t.Fatalf("first run = %+v, want Applied [1 2 3]", res)
	}
	if res.State != (store.SchemaState{Version: store.SchemaVersion, MinBinarySchema: 1}) {
		t.Fatalf("state = %+v", res.State)
	}

	admin := dbtest.Conn(t, db)
	var tables, notOwned int
	if err := admin.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE tableowner <> 'plumbline_migrate')
		FROM pg_tables WHERE schemaname = 'plumbline'`).Scan(&tables, &notOwned); err != nil {
		t.Fatal(err)
	}
	// 35 tables of 0001 (34 and schema_migrations), pool_state of 0002, and
	// 0003: remediate_ecosystem and remediate_advisory_seen in, remediate_state out.
	if tables != 37 || notOwned != 0 {
		t.Fatalf("tables = %d (want 37), not owned by plumbline_migrate = %d", tables, notOwned)
	}
	var schemaOwner string
	if err := admin.QueryRow(ctx, `SELECT nspowner::regrole::text FROM pg_namespace WHERE nspname = 'plumbline'`).Scan(&schemaOwner); err != nil {
		t.Fatal(err)
	}
	if schemaOwner != dbtest.RoleMigrate {
		t.Fatalf("schema owner = %s", schemaOwner)
	}

	migs, _ := store.Migrations()
	var (
		name, appliedBy string
		checksum        []byte
		minBinary       int
		appliedAt       time.Time
	)
	if err := admin.QueryRow(ctx, `SELECT name, checksum, min_binary_schema, applied_by, applied_at
		FROM plumbline.schema_migrations WHERE version = 1`).Scan(&name, &checksum, &minBinary, &appliedBy, &appliedAt); err != nil {
		t.Fatal(err)
	}
	if name != "init" || string(checksum) != string(migs[0].Checksum[:]) || minBinary != 1 || appliedBy != "v-test" {
		t.Fatalf("schema_migrations row = %q %x %d %q", name, checksum, minBinary, appliedBy)
	}
	var lastAppliedAt time.Time
	if err := admin.QueryRow(ctx, `SELECT max(applied_at) FROM plumbline.schema_migrations`).Scan(&lastAppliedAt); err != nil {
		t.Fatal(err)
	}
	assertNoAdvisoryLock(t, admin)

	res, err = store.Migrate(ctx, migURL, "v-test-2")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) != 0 {
		t.Fatalf("second run applied %v, want nothing", res.Applied)
	}
	// The second run writes no row and changes no applied_at value.
	var count int
	var lastAppliedAt2 time.Time
	if err := admin.QueryRow(ctx, `SELECT count(*), max(applied_at) FROM plumbline.schema_migrations`).Scan(&count, &lastAppliedAt2); err != nil {
		t.Fatal(err)
	}
	if count != store.SchemaVersion || !lastAppliedAt2.Equal(lastAppliedAt) {
		t.Fatalf("after the second run: %d rows, max applied_at %v (was %v)", count, lastAppliedAt2, lastAppliedAt)
	}
	var appliedAt2 time.Time
	if err := admin.QueryRow(ctx, `SELECT applied_at FROM plumbline.schema_migrations WHERE version = 1`).Scan(&appliedAt2); err != nil {
		t.Fatal(err)
	}
	if !appliedAt2.Equal(appliedAt) {
		t.Fatalf("after the second run: applied_at of version 1 %v (was %v)", appliedAt2, appliedAt)
	}
	assertNoAdvisoryLock(t, admin)
}

// assertNoAdvisoryLock: the lock lives only for the migration step (U-39).
func assertNoAdvisoryLock(t *testing.T, admin *pgx.Conn) {
	t.Helper()
	var n int
	if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d advisory locks held after the migration step", n)
	}
}

// IT-01, Spec 3.7.2 step 4: a changed applied file stops the start.
func TestMigrateChecksumMismatchStops(t *testing.T) {
	ctx := ctxT(t)
	db := dbtest.New(t)
	migURL := dbtest.URLAs(t, db, dbtest.RoleMigrate)
	admin := dbtest.Conn(t, db)

	t.Run("embedded file changed", func(t *testing.T) {
		migs, err := store.Migrations()
		if err != nil {
			t.Fatal(err)
		}
		migs[0].SQL += "\n-- edited after release\n"
		migs[0].Checksum = sha256.Sum256([]byte(migs[0].SQL))
		conn := dbtest.Conn(t, migURL)
		_, err = store.RunMigrations(ctx, conn, migs, "v-test", store.SchemaVersion)
		if !errors.Is(err, store.ErrChecksumMismatch) {
			t.Fatalf("error = %v, want ErrChecksumMismatch", err)
		}
		assertNoAdvisoryLock(t, admin)
	})
	t.Run("stored checksum changed", func(t *testing.T) {
		if _, err := admin.Exec(ctx, `UPDATE plumbline.schema_migrations SET checksum = '\x00' WHERE version = 1`); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Migrate(ctx, migURL, "v-test"); !errors.Is(err, store.ErrChecksumMismatch) {
			t.Fatalf("error = %v, want ErrChecksumMismatch", err)
		}
	})
}

// Spec 3.7.2 step 5 and 9: a database with an unknown version gets no file;
// the start goes on only if min_binary_schema allows this binary.
func TestMigrateDatabaseAhead(t *testing.T) {
	ctx := ctxT(t)
	db := dbtest.New(t)
	migURL := dbtest.URLAs(t, db, dbtest.RoleMigrate)
	admin := dbtest.Conn(t, db)

	ahead := store.SchemaVersion + 1
	if _, err := admin.Exec(ctx, `INSERT INTO plumbline.schema_migrations (version, name, checksum, min_binary_schema, applied_by)
		VALUES ($1, 'future', '\x01', 1, 'v-next')`, ahead); err != nil {
		t.Fatal(err)
	}
	res, err := store.Migrate(ctx, migURL, "v-test")
	if err != nil {
		t.Fatalf("binary N-1 on a compatible schema N: %v", err)
	}
	if !res.DatabaseAhead || len(res.Applied) != 0 || res.State.Version != ahead {
		t.Fatalf("result = %+v", res)
	}

	if _, err := admin.Exec(ctx, `INSERT INTO plumbline.schema_migrations (version, name, checksum, min_binary_schema, applied_by)
		VALUES ($1, 'contract', '\x02', $1, 'v-next-2')`, ahead+1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, migURL, "v-test"); !errors.Is(err, store.ErrSchemaTooNew) {
		t.Fatalf("error = %v, want ErrSchemaTooNew", err)
	}
}

func synthetic(version int, name string, tx bool, sql string) store.Migration {
	mode := "on"
	if !tx {
		mode = "off"
	}
	body := "-- plumbline:min-binary-schema 1\n-- plumbline:transaction " + mode + "\n" + sql
	return store.Migration{Version: version, Name: name, MinBinarySchema: 1, Transaction: tx, SQL: body, Checksum: sha256.Sum256([]byte(body))}
}

// Spec 3.7.2 step 6: files apply in order, a "transaction off" file runs
// outside a transaction block, and a failing file leaves no trace.
func TestMigrateLaterFiles(t *testing.T) {
	ctx := ctxT(t)
	db := dbtest.New(t)
	migURL := dbtest.URLAs(t, db, dbtest.RoleMigrate)
	admin := dbtest.Conn(t, db)
	base, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	// The synthetic files follow the embedded ones (schema N).
	n := store.SchemaVersion
	base = base[:n:n]
	m2 := synthetic(n+1, "add_note", true, "CREATE TABLE plumbline.note (id int);\nALTER TABLE plumbline.note ADD COLUMN body text;\n")
	m3 := synthetic(n+2, "note_index", false, "CREATE INDEX CONCURRENTLY note_id ON plumbline.note (id);\n")
	bad := synthetic(n+3, "broken", true, "CREATE TABLE plumbline.half (id int);\nSELECT * FROM plumbline.missing;\n")

	conn := dbtest.Conn(t, migURL)
	res, err := store.RunMigrations(ctx, conn, append(base, m2, m3), "v-test", n+2)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Applied) != 2 || res.Applied[0] != n+1 || res.Applied[1] != n+2 {
		t.Fatalf("applied = %v, want [%d %d]", res.Applied, n+1, n+2)
	}

	if _, err := store.RunMigrations(ctx, conn, append(base, m2, m3, bad), "v-test", n+3); err == nil {
		t.Fatal("broken migration applied without an error")
	}
	var half bool
	var maxVersion int
	if err := admin.QueryRow(ctx, `SELECT to_regclass('plumbline.half') IS NOT NULL,
		(SELECT max(version) FROM plumbline.schema_migrations)`).Scan(&half, &maxVersion); err != nil {
		t.Fatal(err)
	}
	if half || maxVersion != n+2 {
		t.Fatalf("after a failing file: table half exists = %v, max version = %d", half, maxVersion)
	}
	assertNoAdvisoryLock(t, admin)
}

// Forward-only order: a missing file below the newest applied version stops
// the start (design choice, Spec 3.7.1).
func TestMigrateMissingFileStops(t *testing.T) {
	ctx := ctxT(t)
	db := dbtest.New(t)
	conn := dbtest.Conn(t, dbtest.URLAs(t, db, dbtest.RoleMigrate))
	base, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	n := store.SchemaVersion
	base = base[:n:n]
	m2 := synthetic(n+1, "two", true, "SELECT 2;\n")
	m3 := synthetic(n+2, "three", true, "SELECT 3;\n")
	if _, err := store.RunMigrations(ctx, conn, append(base, m3), "v-test", n+2); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RunMigrations(ctx, conn, append(base, m2, m3), "v-test", n+2); !errors.Is(err, store.ErrMissingMigration) {
		t.Fatalf("error = %v, want ErrMissingMigration", err)
	}
}

// IT-01: two runners at the same time; the advisory lock lets one apply each
// file one time. A held lock makes both runners wait, so they really overlap.
func TestMigrateConcurrentRunners(t *testing.T) {
	ctx := ctxT(t)
	db := dbtest.NewEmpty(t)
	migURL := dbtest.URLAs(t, db, dbtest.RoleMigrate)
	holder := dbtest.Conn(t, db)
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock($1)`, store.MigrationLockKey); err != nil {
		t.Fatal(err)
	}

	const runners = 2
	results := make([]store.MigrateResult, runners)
	errs := make([]error, runners)
	var wg sync.WaitGroup
	for i := range runners {
		wg.Go(func() { results[i], errs[i] = store.Migrate(ctx, migURL, "v-test") })
	}

	deadline := time.Now().Add(20 * time.Second)
	for {
		var waiting int
		if err := holder.QueryRow(ctx, `SELECT count(*) FROM pg_locks
			WHERE locktype = 'advisory' AND NOT granted
			  AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == runners {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d runners wait on the migration lock", waiting)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_unlock($1)`, store.MigrationLockKey); err != nil {
		t.Fatal(err)
	}
	wg.Wait()

	applied := 0
	for i := range runners {
		if errs[i] != nil {
			t.Fatalf("runner %d: %v", i, errs[i])
		}
		applied += len(results[i].Applied)
	}
	if applied != store.SchemaVersion {
		t.Fatalf("the runners applied %d files in total, want %d", applied, store.SchemaVersion)
	}
	var rows int
	if err := holder.QueryRow(ctx, `SELECT count(*) FROM plumbline.schema_migrations`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != store.SchemaVersion {
		t.Fatalf("schema_migrations has %d rows", rows)
	}
}

// Spec 3.7.3, Spec 7.10, U-44: the schema check of /readyz, run by the
// roles that never migrate.
func TestCheckSchema(t *testing.T) {
	ctx := ctxT(t)
	empty := dbtest.NewEmpty(t)
	migrated := dbtest.New(t)
	for _, role := range []string{dbtest.RoleAPI, dbtest.RoleWebhook, dbtest.RoleController} {
		t.Run(role, func(t *testing.T) {
			if err := store.CheckSchema(ctx, dbtest.ConnAs(t, empty, role), store.RequiredSchemaAPI); !errors.Is(err, store.ErrSchemaBehind) {
				t.Fatalf("empty database: %v, want ErrSchemaBehind", err)
			}
			if err := store.CheckSchema(ctx, dbtest.ConnAs(t, migrated, role), store.RequiredSchemaAPI); err != nil {
				t.Fatalf("migrated database: %v", err)
			}
			if err := store.CheckSchema(ctx, dbtest.ConnAs(t, migrated, role), store.SchemaVersion+1); !errors.Is(err, store.ErrSchemaBehind) {
				t.Fatalf("required schema above the database: %v, want ErrSchemaBehind", err)
			}
		})
	}
	// Spec 3.7.2: the bootstrap ran, but 0001 has not granted USAGE yet.
	t.Run("bootstrap only", func(t *testing.T) {
		admin := dbtest.Conn(t, empty)
		if _, err := admin.Exec(ctx, `CREATE SCHEMA plumbline AUTHORIZATION plumbline_migrate;
			CREATE TABLE plumbline.schema_migrations (version int, min_binary_schema int)`); err != nil {
			t.Fatal(err)
		}
		if err := store.CheckSchema(ctx, dbtest.ConnAs(t, empty, dbtest.RoleWebhook), store.RequiredSchemaAPI); !errors.Is(err, store.ErrSchemaBehind) {
			t.Fatalf("error = %v, want ErrSchemaBehind", err)
		}
	})
}

// Migration 0002 (Design choice: M3 Q-46, Q-57, Q-83; Spec 3.7.4): the file
// is expand-only and keeps min-binary-schema 1, so the api and webhook of
// schema 1 run on it. The objects exist with their defaults and CHECK.
func TestMigration0002Objects(t *testing.T) {
	migs, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) < 2 || migs[1].Name != "m3" || migs[1].MinBinarySchema != 1 || !migs[1].Transaction {
		t.Fatalf("0002 = %+v", migs[1])
	}
	if store.RequiredSchemaController != store.SchemaVersion || store.RequiredSchemaAPI != 1 {
		t.Fatalf("required schemas = %d / %d, want %d / 1", store.RequiredSchemaController, store.RequiredSchemaAPI, store.SchemaVersion)
	}
	for _, bad := range []string{"DROP ", "RENAME ", "ALTER COLUMN", "DELETE FROM", "UPDATE plumbline"} {
		if strings.Contains(sqlCommentRE.ReplaceAllString(migs[1].SQL, ""), bad) {
			t.Errorf("0002 contains %q; it must be expand-only (Spec 3.7.4)", bad)
		}
	}

	ctx := ctxT(t)
	db := dbtest.New(t)
	admin := dbtest.Conn(t, db)
	var dryDefault, idx string
	if err := admin.QueryRow(ctx, `SELECT column_default FROM information_schema.columns
		WHERE table_schema = 'plumbline' AND table_name = 'job_attempt' AND column_name = 'dry_run' AND is_nullable = 'NO'`).Scan(&dryDefault); err != nil {
		t.Fatalf("job_attempt.dry_run: %v", err)
	}
	if dryDefault != "false" {
		t.Errorf("job_attempt.dry_run default = %q", dryDefault)
	}
	if err := admin.QueryRow(ctx, `SELECT indexdef FROM pg_indexes WHERE schemaname = 'plumbline' AND indexname = 'job_history_repo_added'`).Scan(&idx); err != nil {
		t.Fatalf("index job_history_repo_added: %v", err)
	}
	if !strings.Contains(idx, "(repo_id, added_at DESC, id DESC)") {
		t.Errorf("index = %s", idx)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO plumbline.pool_state (pool, config_checksum, image) VALUES ('p', 'c', 'i')`); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := admin.QueryRow(ctx, `SELECT image_state FROM plumbline.pool_state WHERE pool = 'p'`).Scan(&state); err != nil || state != "pending" {
		t.Fatalf("image_state default = %q (%v)", state, err)
	}
	if _, err := admin.Exec(ctx, `UPDATE plumbline.pool_state SET image_state = 'broken'`); err == nil {
		t.Error("image_state CHECK accepts 'broken'")
	}
}

// Migration 0003 (Design choice: M5 Q-69, C-1; Spec 3.7.3, 3.7.4): the
// remediate scan state. The file keeps min-binary-schema 1, uses
// schema-qualified names, and drops only remediate_state, which no binary
// reads. The new tables exist with their keys, the two bounds of each CHECK
// (Spec 3.2.15: 1 to 64 and 1 to 256 bytes) and cascade, and
// remediate_state is gone.
func TestMigration0003Objects(t *testing.T) {
	migs, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) < 3 || migs[2].Name != "m5" || migs[2].MinBinarySchema != 1 || !migs[2].Transaction {
		t.Fatalf("0003 = %+v", migs[2])
	}
	// The header cites Spec 3.2.15, whose text has landed, and no "until
	// the text lands" note: the SHA-256 of the file freezes its comments at
	// the release too (Spec 3.7.1, Spec 3.7.2 step 4).
	if !strings.Contains(migs[2].SQL, "-- Spec 3.2.15 (ADR-039).") || strings.Contains(migs[2].SQL, "text lands") {
		t.Error("the header of 0003 does not cite Spec 3.2.15, or still waits for its text")
	}
	body := sqlCommentRE.ReplaceAllString(migs[2].SQL, "")
	// Spec 3.2.10, Spec 3.2.15: this ALTER COLUMN is no change for a binary.
	const storage = "ALTER TABLE plumbline.repo_cache ALTER COLUMN data SET STORAGE EXTERNAL;"
	for _, want := range []string{"CREATE TABLE plumbline.remediate_ecosystem", "CREATE TABLE plumbline.remediate_advisory_seen",
		"DROP TABLE plumbline.remediate_state;", storage} {
		if !strings.Contains(body, want) {
			t.Errorf("0003 lacks %q", want)
		}
	}
	// The only destructive statement is the DROP of the unread table.
	if n := strings.Count(body, "DROP "); n != 1 {
		t.Errorf("0003 has %d DROP statements, want 1", n)
	}
	for _, bad := range []string{"RENAME ", "ALTER COLUMN", "DELETE FROM", "UPDATE plumbline"} {
		if strings.Contains(strings.Replace(body, storage, "", 1), bad) {
			t.Errorf("0003 contains %q (Spec 3.7.4)", bad)
		}
	}

	ctx := ctxT(t)
	db := dbtest.New(t)
	admin := dbtest.Conn(t, db)
	var gone *string
	if err := admin.QueryRow(ctx, `SELECT to_regclass('plumbline.remediate_state')::text`).Scan(&gone); err != nil || gone != nil {
		t.Fatalf("remediate_state still exists (%v, %v)", gone, err)
	}
	var mode string
	if err := admin.QueryRow(ctx, `SELECT attstorage::text FROM pg_attribute
		WHERE attrelid = 'plumbline.repo_cache'::regclass AND attname = 'data'`).Scan(&mode); err != nil || mode != "e" {
		t.Errorf("the storage of repo_cache.data = %q (%v), want e (EXTERNAL, Spec 3.2.10)", mode, err)
	}
	if _, err := admin.Exec(ctx, `INSERT INTO plumbline.remediate_ecosystem (ecosystem, last_modified_seen, last_scan_at)
		VALUES ('npm', now(), now());
		INSERT INTO plumbline.remediate_advisory_seen (ecosystem, advisory_id, modified) VALUES ('npm', 'GHSA-1', now())`); err != nil {
		t.Fatal(err)
	}
	// Spec 3.2.15: both CHECKs have an exact upper bound. An ecosystem of 64
	// bytes and an advisory ID of 256 bytes fit; one byte more is refused
	// below. The parser limit of Spec 4.11.3 is the same 256 bytes
	// (osv.MaxIDBytes: a longer ID is a broken record), so each ID that the
	// scan reads fits the seen set. A lower bound in the file would refuse
	// the seen row in the transaction of the last enqueue of the ecosystem
	// on each run, and that transaction holds the enqueues and the watermark.
	if osv.MaxIDBytes != 256 {
		t.Errorf("osv.MaxIDBytes = %d, want 256: the CHECK of remediate_advisory_seen.advisory_id (Spec 3.2.15)", osv.MaxIDBytes)
	}
	for name, sql := range map[string]string{
		"ecosystem of 64 bytes":    `INSERT INTO plumbline.remediate_ecosystem VALUES (repeat('x', 64), now(), now())`,
		"advisory ID of 256 bytes": `INSERT INTO plumbline.remediate_advisory_seen (ecosystem, advisory_id, modified) VALUES ('npm', repeat('x', 256), now())`,
	} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}
	// Each refusal has the SQLSTATE of its rule, so that a typo in a
	// statement or another constraint cannot pass for it: 23514
	// check_violation, 23503 foreign_key_violation, 23505 unique_violation.
	for _, c := range []struct{ name, sql, code string }{
		{"empty ecosystem", `INSERT INTO plumbline.remediate_ecosystem VALUES ('', now(), now())`, "23514"},
		{"long ecosystem", `INSERT INTO plumbline.remediate_ecosystem VALUES (repeat('x', 65), now(), now())`, "23514"},
		{"empty advisory", `INSERT INTO plumbline.remediate_advisory_seen (ecosystem, advisory_id, modified) VALUES ('npm', '', now())`, "23514"},
		{"long advisory", `INSERT INTO plumbline.remediate_advisory_seen (ecosystem, advisory_id, modified) VALUES ('npm', repeat('x', 257), now())`, "23514"},
		{"unknown ecosystem", `INSERT INTO plumbline.remediate_advisory_seen (ecosystem, advisory_id, modified) VALUES ('PyPI', 'x', now())`, "23503"},
		{"duplicate seen", `INSERT INTO plumbline.remediate_advisory_seen (ecosystem, advisory_id, modified) VALUES ('npm', 'GHSA-1', now())`, "23505"},
	} {
		_, err := admin.Exec(ctx, c.sql)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != c.code {
			t.Errorf("%s: error %v, want SQLSTATE %s", c.name, err, c.code)
		}
	}
	var seen int
	if _, err := admin.Exec(ctx, `DELETE FROM plumbline.remediate_ecosystem WHERE ecosystem = 'npm'`); err != nil {
		t.Fatal(err)
	}
	if err := admin.QueryRow(ctx, `SELECT count(*) FROM plumbline.remediate_advisory_seen`).Scan(&seen); err != nil || seen != 0 {
		t.Fatalf("seen rows after the ecosystem delete = %d (%v), want 0 (ON DELETE CASCADE)", seen, err)
	}
}

// IT-01, Spec 3.7.3 (C-1): "binary N-1 against schema N". The api and
// webhook of M4 (schemaVersion 2, requiredSchema 1) and those of M5 start
// on schema 3, because 0003 keeps min-binary-schema 1.
func TestReleaseBeforeRunsOnSchema3(t *testing.T) {
	ctx := ctxT(t)
	db := dbtest.New(t)
	for _, role := range []string{dbtest.RoleAPI, dbtest.RoleWebhook} {
		state, err := store.ReadSchemaState(ctx, dbtest.ConnAs(t, db, role))
		if err != nil {
			t.Fatal(err)
		}
		if state != (store.SchemaState{Version: 3, MinBinarySchema: 1}) {
			t.Fatalf("%s: state = %+v", role, state)
		}
		for _, binary := range []int{2, store.SchemaVersion} {
			if err := state.Compatible(store.RequiredSchemaAPI, binary); err != nil {
				t.Errorf("%s: binary schema %d on schema 3: %v", role, binary, err)
			}
		}
	}
}
