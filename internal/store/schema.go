package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// SchemaVersion is the newest migration that this binary embeds (Spec 3.7.3).
// A test checks it against the embedded files. Version 2 is the expand-only
// migration 0002 of milestone M3 (Design choice: M3 Q-46, Q-57, Q-83).
// Version 3 is migration 0003 of milestone M5, the remediate scan state
// (Design choice: M5 Q-69, C-1) and the storage of the repository caches
// (Spec 3.2.10).
const SchemaVersion = 3

// Required schema versions of the roles (Spec 3.7.3).
const (
	// RequiredSchemaController: the controller applies the files itself.
	RequiredSchemaController = SchemaVersion
	// RequiredSchemaAPI is the requiredSchema of plumbline-api and
	// plumbline-webhook: the schemaVersion of the release before.
	// Design choice: the first release has no release before it, so the value
	// is 1, the init schema; a value of 0 would let the roles run on an empty
	// database. M5 keeps it at 1 (C-1: at most 2): the code paths that read
	// an object of 0002 or 0003 check the schema version and have a fallback
	// (Spec 3.2.14; the remediate scan ends below schema 3).
	RequiredSchemaAPI = 1
)

// Errors of the compatibility check (Spec 3.7.3). /readyz answers
// "schema behind" for both (Spec 7.10, U-44).
var (
	// ErrSchemaBehind: max(version) is lower than requiredSchema, or the
	// version table does not exist yet.
	ErrSchemaBehind = errors.New("schema behind")
	// ErrSchemaTooNew: max(min_binary_schema) is newer than the schemaVersion
	// of the binary.
	ErrSchemaTooNew = errors.New("schema too new for this binary")
)

// SchemaState is the summary of plumbline.schema_migrations.
type SchemaState struct {
	// Version is max(version); 0 without applied migrations.
	Version int
	// MinBinarySchema is max(min_binary_schema); 0 without applied migrations.
	MinBinarySchema int
}

// Querier is the part of a pool, a connection or a transaction that
// ReadSchemaState uses.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const schemaStateSQL = `SELECT coalesce(max(version), 0), coalesce(max(min_binary_schema), 0)
FROM plumbline.schema_migrations`

// ReadSchemaState reads the schema state. Each role can run it: all roles
// have SELECT on schema_migrations (Spec 3.2.12). A missing schema, a missing
// table or a missing grant (the window between the bootstrap DDL and the
// commit of 0001) reads as version 0.
func ReadSchemaState(ctx context.Context, q Querier) (SchemaState, error) {
	var s SchemaState
	err := q.QueryRow(ctx, schemaStateSQL).Scan(&s.Version, &s.MinBinarySchema)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "42P01", "3F000", "42501": // undefined_table, invalid_schema_name, insufficient_privilege
			return SchemaState{}, nil
		}
	}
	if err != nil {
		return SchemaState{}, fmt.Errorf("reading the schema version: %w", err)
	}
	return s, nil
}

// Compatible applies the two start conditions of Spec 3.7.3 for a binary
// with schemaVersion binarySchema and the given requiredSchema.
func (s SchemaState) Compatible(requiredSchema, binarySchema int) error {
	if s.Version < requiredSchema {
		return fmt.Errorf("%w: database version %d, required %d", ErrSchemaBehind, s.Version, requiredSchema)
	}
	if s.MinBinarySchema > binarySchema {
		return fmt.Errorf("%w: the database needs binary schema %d, this binary has %d", ErrSchemaTooNew, s.MinBinarySchema, binarySchema)
	}
	return nil
}

// CheckSchema is the schema check of /readyz and of the start of each role
// (Spec 3.7.3, Spec 7.10, U-44): it reads the state and checks it against
// requiredSchema and SchemaVersion. A database error is returned as is
// (/readyz: "database unavailable"); an incompatible schema returns an error
// that wraps ErrSchemaBehind or ErrSchemaTooNew.
func CheckSchema(ctx context.Context, q Querier, requiredSchema int) error {
	s, err := ReadSchemaState(ctx, q)
	if err != nil {
		return err
	}
	return s.Compatible(requiredSchema, SchemaVersion)
}
