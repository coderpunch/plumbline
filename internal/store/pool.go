// Package store owns the PostgreSQL connection pool, the embedded schema
// migrations and the schema version check of Plumbline (Spec 3.1, 3.2, 3.7).
//
// The queue, lease and retention SQL of Section 3.3 to Section 3.6 live in
// their own packages; they take the pool that Open returns.
package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool settings for CNPG failovers, ported from
// prototype:internal/store/store.go:L95-L99 (Spec 3.1.1, Spec 2.8.3): no
// connection stays on a demoted primary after a failover.
const (
	MaxConnLifetime   = 30 * time.Minute
	MaxConnIdleTime   = 5 * time.Minute
	HealthCheckPeriod = 30 * time.Second
)

// DefaultStartRetry is how long Open retries the first connection before it
// gives up and the process exits (Spec 3.1.1, ported from
// prototype:internal/app/app.go:L238-L255).
const DefaultStartRetry = 45 * time.Second

// startRetryInterval is the wait between two first-connection attempts
// (prototype:internal/app/app.go:L250).
const startRetryInterval = 3 * time.Second

// Options are the database settings of one process: the keys database.* of
// Spec 9.2 and the connection string. The config package fills them.
type Options struct {
	// ConnString is a libpq URL or key/value string. Empty: pgx reads the
	// standard PG* variables (Spec 3.1.1, EE-092).
	ConnString string
	// MaxConns is database.maxConnections (Spec 9.2): initial controller 8,
	// api 16, webhook 4. It must be at least 1.
	MaxConns int32
	// IAMAuth is database.iamAuth (Spec 9.2). It is M7 only (EE-093, partial):
	// true stops the start.
	IAMAuth bool
	// StartRetry is how long Open retries the first connection. Zero means
	// DefaultStartRetry.
	StartRetry time.Duration
	// Log receives one warning for each failed first-connection attempt. Nil
	// means no log.
	Log *slog.Logger
}

// ErrIAMAuthNotSupported is the start stop for database.iamAuth=true before
// M7 (Spec 9.2, EE-093).
var ErrIAMAuthNotSupported = errors.New("database.iamAuth is not supported before milestone M7")

// Open builds the pgx pool with the Plumbline pool settings and waits until
// the first ping answers, for at most Options.StartRetry (Spec 3.1.1).
func Open(ctx context.Context, o Options) (*pgxpool.Pool, error) {
	cfg, err := poolConfig(o)
	if err != nil {
		return nil, err
	}
	retry := o.StartRetry
	if retry <= 0 {
		retry = DefaultStartRetry
	}
	deadline := time.Now().Add(retry)
	for {
		pool, err := connectOnce(ctx, cfg)
		if err == nil {
			return pool, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 || ctx.Err() != nil {
			return nil, err
		}
		if o.Log != nil {
			o.Log.Warn("database not reachable yet, retrying", "error", err.Error())
		}
		wait := min(startRetryInterval, remaining)
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, err
		case <-t.C:
		}
	}
}

func poolConfig(o Options) (*pgxpool.Config, error) {
	if o.IAMAuth {
		return nil, ErrIAMAuthNotSupported
	}
	if o.MaxConns < 1 {
		return nil, fmt.Errorf("database.maxConnections must be at least 1, got %d", o.MaxConns)
	}
	cfg, err := pgxpool.ParseConfig(o.ConnString)
	if err != nil {
		// pgconn redacts the password in its parse errors.
		return nil, fmt.Errorf("parsing the database connection settings: %w", err)
	}
	cfg.MaxConns = o.MaxConns
	cfg.MaxConnLifetime = MaxConnLifetime
	cfg.MaxConnIdleTime = MaxConnIdleTime
	cfg.HealthCheckPeriod = HealthCheckPeriod
	return cfg, nil
}

func connectOnce(ctx context.Context, cfg *pgxpool.Config) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("creating the database pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pinging the database: %w", err)
	}
	return pool, nil
}
