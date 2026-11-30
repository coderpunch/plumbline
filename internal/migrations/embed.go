// Package migrations holds the migration files of Spec 3.7.1:
// NNNN_<name>.sql in this directory, embedded in the binary. The runner of
// Spec 3.7.2 is in the package store.
package migrations

import "embed"

// FS holds the *.sql files of this directory at its root.
//
//go:embed *.sql
var FS embed.FS
