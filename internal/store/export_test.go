package store

import (
	"context"
	"io/fs"
	"time"

	"github.com/jackc/pgx/v5"
)

// LoadMigrations exposes loadMigrations to the external tests.
func LoadMigrations(fsys fs.FS) ([]Migration, error) { return loadMigrations(fsys) }

// RunMigrations exposes the runner steps with a chosen file set and binary
// schema version.
func RunMigrations(ctx context.Context, conn *pgx.Conn, migs []Migration, appliedBy string, binarySchema int) (MigrateResult, error) {
	return runMigrations(ctx, conn, migs, appliedBy, binarySchema)
}

// PoolConfig exposes poolConfig: the pgxpool settings that Open uses.
var PoolConfig = poolConfig

// SetMigrateConnectTimeout sets the connect bound of Migrate for one test.
func SetMigrateConnectTimeout(t interface{ Cleanup(func()) }, d time.Duration) {
	old := migrateConnectTimeout
	migrateConnectTimeout = d
	t.Cleanup(func() { migrateConnectTimeout = old })
}
