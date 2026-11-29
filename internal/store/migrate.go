package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// Design choice: the files live in internal/store/migrations, not in
// internal/migrations as Spec 3.7.1 names it, because go:embed reads only
// files below the package directory and this package owns the runner. The
// rules of Spec 3.7.1 apply unchanged.
//
//go:embed migrations/*.sql
var embeddedMigrations embed.FS

// MigrationLockKey is the session advisory lock key of the migration step:
// the ASCII text "plumbmig" (Spec 3.7.2, step 2; Spec 3.7.7).
const MigrationLockKey int64 = 8100978942395902311

// bootstrapDDL creates the schema and the version table before the first
// file (Spec 3.2.4, Spec 3.7.2 step 3). Verbatim from Spec 3.2.4.
const bootstrapDDL = `
CREATE SCHEMA IF NOT EXISTS plumbline AUTHORIZATION plumbline_migrate;

CREATE TABLE IF NOT EXISTS plumbline.schema_migrations (
    version            integer     PRIMARY KEY,
    name               text        NOT NULL,
    checksum           bytea       NOT NULL,             -- SHA-256 of the file
    min_binary_schema  integer     NOT NULL,             -- oldest binary schema that works with this one
    applied_at         timestamptz NOT NULL DEFAULT now(),
    applied_by         text        NOT NULL              -- Plumbline version of the runner
);`

// Migration is one embedded migration file (Spec 3.7.1).
type Migration struct {
	Version         int
	Name            string // the <name> part of NNNN_<name>.sql
	MinBinarySchema int
	Transaction     bool
	SQL             string
	Checksum        [sha256.Size]byte
}

// Errors of the runner. Each one stops the start (Spec 3.7.2).
var (
	// ErrChecksumMismatch: an applied file differs from the embedded file
	// (step 4).
	ErrChecksumMismatch = errors.New("applied migration differs from the embedded file")
	// ErrMissingMigration: the database has a newer version but not an older
	// embedded one. Forward-only order cannot apply it.
	ErrMissingMigration = errors.New("embedded migration is missing below the newest applied version")
)

var (
	fileNameRE  = regexp.MustCompile(`^([0-9]{4})_([a-z0-9_]+)\.sql$`)
	minSchemaRE = regexp.MustCompile(`^-- plumbline:min-binary-schema ([1-9][0-9]*)$`)
	txRE        = regexp.MustCompile(`^-- plumbline:transaction (on|off)$`)
)

// Migrations returns the embedded migrations in version order.
func Migrations() ([]Migration, error) {
	return loadMigrations(embeddedMigrations)
}

// loadMigrations reads the *.sql files of the directory "migrations" of fsys.
// Versions must run 1, 2, 3 ... without a gap (design choice: a gap is a
// packaging mistake).
func loadMigrations(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, fmt.Errorf("reading the migration files: %w", err)
	}
	var out []Migration
	for _, e := range entries {
		if e.IsDir() || path.Ext(e.Name()) != ".sql" {
			continue
		}
		m := fileNameRE.FindStringSubmatch(e.Name())
		if m == nil {
			return nil, fmt.Errorf("migration file %q: name is not NNNN_<name>.sql", e.Name())
		}
		data, err := fs.ReadFile(fsys, path.Join("migrations", e.Name()))
		if err != nil {
			return nil, fmt.Errorf("reading migration file %q: %w", e.Name(), err)
		}
		version, _ := strconv.Atoi(m[1])
		mig, err := parseMigration(version, m[2], data)
		if err != nil {
			return nil, fmt.Errorf("migration file %q: %w", e.Name(), err)
		}
		out = append(out, mig)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i, m := range out {
		if m.Version != i+1 {
			return nil, fmt.Errorf("migration versions must be 1 to %d without a gap or a duplicate; found %04d at position %d", len(out), m.Version, i+1)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no migration files")
	}
	return out, nil
}

// parseMigration checks the two header lines of Spec 3.7.1.
func parseMigration(version int, name string, data []byte) (Migration, error) {
	lines := bytes.SplitN(data, []byte("\n"), 3)
	if len(lines) < 3 {
		return Migration{}, errors.New("the file must start with the two header lines")
	}
	ms := minSchemaRE.FindSubmatch(bytes.TrimRight(lines[0], "\r"))
	if ms == nil {
		return Migration{}, errors.New("line 1 must be \"-- plumbline:min-binary-schema N\"")
	}
	tx := txRE.FindSubmatch(bytes.TrimRight(lines[1], "\r"))
	if tx == nil {
		return Migration{}, errors.New("line 2 must be \"-- plumbline:transaction on\" or \"off\"")
	}
	minSchema, _ := strconv.Atoi(string(ms[1]))
	if minSchema > version {
		return Migration{}, fmt.Errorf("min-binary-schema %d is newer than the file version %d", minSchema, version)
	}
	return Migration{
		Version:         version,
		Name:            name,
		MinBinarySchema: minSchema,
		Transaction:     string(tx[1]) == "on",
		SQL:             string(data),
		Checksum:        sha256.Sum256(data),
	}, nil
}

// MigrateResult says what one run of the runner did.
type MigrateResult struct {
	// Applied lists the versions that this run applied, in order.
	Applied []int
	// DatabaseAhead is true when the database has a version that the binary
	// does not embed; the run applied nothing (Spec 3.7.2, step 5).
	DatabaseAhead bool
	// State is the schema state after the run.
	State SchemaState
}

// Migrate runs the migration step of Spec 3.7.2 on one connection outside
// the pool. connString must name the role plumbline_migrate; an empty string
// makes pgx read the PG* variables. appliedBy is the Plumbline version that
// goes into schema_migrations.applied_by. The step ends with the
// compatibility check of Spec 3.7.3 for the controller (requiredSchema =
// SchemaVersion); its error stops the start.
func Migrate(ctx context.Context, connString, appliedBy string) (MigrateResult, error) {
	migs, err := Migrations()
	if err != nil {
		return MigrateResult{}, err
	}
	cfg, err := pgx.ParseConfig(connString)
	if err != nil {
		return MigrateResult{}, fmt.Errorf("parsing the migration connection settings: %w", err)
	}
	// Step 1: one connection outside the pool.
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return MigrateResult{}, fmt.Errorf("connecting for the migration: %w", err)
	}
	// Step 8: close the connection. The end of the session also releases the
	// lock.
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return runMigrations(ctx, conn, migs, appliedBy, SchemaVersion)
}

// runMigrations does steps 2 to 7 and 9 of Spec 3.7.2 on conn. binarySchema
// is the schemaVersion of the binary for the check of step 9.
func runMigrations(ctx context.Context, conn *pgx.Conn, migs []Migration, appliedBy string, binarySchema int) (res MigrateResult, err error) {
	// Step 2: the session lock. The other replica waits here. It is a
	// session lock, because one step can have more than one transaction.
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, MigrationLockKey); err != nil {
		return res, fmt.Errorf("taking the migration lock: %w", err)
	}
	// Step 7: release the lock. The lock lives only for the migration step
	// (U-39).
	defer func() {
		if _, uerr := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, MigrationLockKey); uerr != nil && err == nil {
			err = fmt.Errorf("releasing the migration lock: %w", uerr)
		}
	}()

	// Step 3.
	if _, err := conn.Exec(ctx, bootstrapDDL); err != nil {
		return res, fmt.Errorf("creating the schema and the version table: %w", err)
	}

	// Step 4.
	applied, err := readApplied(ctx, conn)
	if err != nil {
		return res, err
	}
	known := make(map[int]Migration, len(migs))
	for _, m := range migs {
		known[m.Version] = m
	}
	maxApplied := 0
	for _, a := range applied {
		maxApplied = max(maxApplied, a.version)
		m, ok := known[a.version]
		if !ok {
			res.DatabaseAhead = true
			continue
		}
		if !bytes.Equal(a.checksum, m.Checksum[:]) || a.name != m.Name {
			return res, fmt.Errorf("%w: version %04d (%s)", ErrChecksumMismatch, a.version, a.name)
		}
	}

	// Step 5: a newer database gets no file from this binary.
	if !res.DatabaseAhead {
		done := make(map[int]bool, len(applied))
		for _, a := range applied {
			done[a.version] = true
		}
		// Step 6: each new file in version order.
		for _, m := range migs {
			if done[m.Version] {
				continue
			}
			if m.Version < maxApplied {
				return res, fmt.Errorf("%w: version %04d, newest applied %04d", ErrMissingMigration, m.Version, maxApplied)
			}
			if err := applyMigration(ctx, conn, m, appliedBy); err != nil {
				return res, err
			}
			res.Applied = append(res.Applied, m.Version)
		}
	}

	// Step 9: the compatibility check of Spec 3.7.3 (requiredSchema of the
	// controller is its schemaVersion). Done here on the open connection; the
	// check only reads.
	if res.State, err = ReadSchemaState(ctx, conn); err != nil {
		return res, err
	}
	return res, res.State.Compatible(binarySchema, binarySchema)
}

type appliedMigration struct {
	version  int
	name     string
	checksum []byte
}

func readApplied(ctx context.Context, conn *pgx.Conn) ([]appliedMigration, error) {
	rows, err := conn.Query(ctx, `SELECT version, name, checksum FROM plumbline.schema_migrations ORDER BY version`)
	if err != nil {
		return nil, fmt.Errorf("reading the applied migrations: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (appliedMigration, error) {
		var a appliedMigration
		err := r.Scan(&a.version, &a.name, &a.checksum)
		return a, err
	})
	if err != nil {
		return nil, fmt.Errorf("reading the applied migrations: %w", err)
	}
	return out, nil
}

const insertMigrationSQL = `INSERT INTO plumbline.schema_migrations
    (version, name, checksum, min_binary_schema, applied_by) VALUES ($1, $2, $3, $4, $5)`

// applyMigration runs one file (Spec 3.7.2, step 6). transaction on: BEGIN,
// the file, the INSERT into schema_migrations, COMMIT. transaction off: the
// file alone, then the INSERT.
func applyMigration(ctx context.Context, conn *pgx.Conn, m Migration, appliedBy string) error {
	args := []any{m.Version, m.Name, m.Checksum[:], m.MinBinarySchema, appliedBy}
	if !m.Transaction {
		// Exec without arguments uses the simple protocol, outside a
		// transaction block.
		if _, err := conn.Exec(ctx, m.SQL); err != nil {
			return fmt.Errorf("applying migration %04d_%s: %w", m.Version, m.Name, err)
		}
		if _, err := conn.Exec(ctx, insertMigrationSQL, args...); err != nil {
			return fmt.Errorf("recording migration %04d_%s: %w", m.Version, m.Name, err)
		}
		return nil
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Exec without arguments uses the simple protocol, so the file can hold
	// many statements.
	if _, err := tx.Exec(ctx, m.SQL); err != nil {
		return fmt.Errorf("applying migration %04d_%s: %w", m.Version, m.Name, err)
	}
	if _, err := tx.Exec(ctx, insertMigrationSQL, args...); err != nil {
		return fmt.Errorf("recording migration %04d_%s: %w", m.Version, m.Name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing migration %04d_%s: %w", m.Version, m.Name, err)
	}
	return nil
}
