// Package store owns the PostgreSQL connection pool, the embedded schema
// migrations and the schema version check of Plumbline (Spec 3.1, 3.2, 3.7).
//
// The queue, lease and retention SQL of Section 3.3 to Section 3.6 live in
// their own packages; they take the pool that Open returns.
package store

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// MinStartAttempt is the smallest time budget of one first-connection
// attempt. Each attempt ends at the end of the start window, but not before
// this budget, so the last attempt does not get a near-zero budget (Spec
// 3.1.1). Thus Open returns at most MinStartAttempt after the start window.
//
// Design choice: the spec gives only the 45 s window; 3 s is the wait
// between two attempts.
const MinStartAttempt = 3 * time.Second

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
	if t, ok := ctx.Value(tracerKey{}).(pgx.QueryTracer); ok {
		cfg.ConnConfig.Tracer = t
	}
	retry := o.StartRetry
	if retry <= 0 {
		retry = DefaultStartRetry
	}
	deadline := time.Now().Add(retry)
	for {
		pool, err := connectOnce(ctx, cfg, max(time.Until(deadline), MinStartAttempt))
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

type tracerKey struct{}

// WithTracer returns ctx with a pgx tracer that Open gives to each
// connection of the pool. The roles count their database errors with it
// (Spec 10.4.2 plumbline_db_errors_total).
//
// Design choice: the tracer comes through the context of Open, so the
// injected Deps.OpenPool of the roles keeps its signature.
func WithTracer(ctx context.Context, t pgx.QueryTracer) context.Context {
	return context.WithValue(ctx, tracerKey{}, t)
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
	r := &tlsReload{connString: o.ConnString, log: o.Log, last: &cfg.ConnConfig.Config}
	cfg.BeforeConnect = r.beforeConnect
	return cfg, nil
}

// tlsReload gives each new connection the TLS settings of the current CA
// file (PGSSLROOTCERT or sslrootcert). Spec 11.8.5 rule 3: "The Go roles read
// a certificate file again when it changes. They need no restart." pgconn
// reads the CA file only in ParseConfig, and with verify-ca its chain check
// keeps the CA pool of that parse, so a new CA (step 4 of the CA change)
// would fail every new connection until a restart.
//
// Design choice: the hook parses the connection settings again before each
// new connection and takes only the TLS settings of that parse. A new
// connection is rare (MaxConnLifetime, a failover, the LISTEN connection),
// and the parse reads only the environment and small files. A parse that
// fails (for example a file in the middle of a rewrite) keeps the TLS
// settings of the last good parse and logs a warning.
type tlsReload struct {
	connString string
	log        *slog.Logger

	mu   sync.Mutex
	last *pgconn.Config // the last good parse
}

func (r *tlsReload) beforeConnect(_ context.Context, cc *pgx.ConnConfig) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if fresh, err := pgconn.ParseConfig(r.connString); err != nil {
		if r.log != nil {
			// pgconn redacts the password in its parse errors.
			r.log.Warn("database TLS settings not read again; the last good settings stay", "error", err.Error())
		}
	} else if sameHosts(fresh, r.last) {
		r.last = fresh
	}
	if !sameHosts(&cc.Config, r.last) {
		return nil
	}
	cc.TLSConfig = cloneTLS(r.last.TLSConfig)
	for i := range cc.Fallbacks {
		cc.Fallbacks[i].TLSConfig = cloneTLS(r.last.Fallbacks[i].TLSConfig)
	}
	return nil
}

// sameHosts reports whether a and b connect to the same hosts in the same
// order, so that their TLS settings (each with its server name) match.
func sameHosts(a, b *pgconn.Config) bool {
	if a.Host != b.Host || a.Port != b.Port || len(a.Fallbacks) != len(b.Fallbacks) {
		return false
	}
	for i, f := range a.Fallbacks {
		g := b.Fallbacks[i]
		if f.Host != g.Host || f.Port != g.Port || (f.TLSConfig == nil) != (g.TLSConfig == nil) {
			return false
		}
	}
	return (a.TLSConfig == nil) == (b.TLSConfig == nil)
}

func cloneTLS(c *tls.Config) *tls.Config {
	if c == nil {
		return nil
	}
	return c.Clone()
}

// connectOnce makes one first-connection attempt. The ping has the time
// budget of the attempt, because the context of the process has no deadline
// and pgxpool waits up to 2 minutes for a connection that has no
// connect_timeout (Spec 3.1.1). At the end of the budget the ping returns,
// and pool.Close stops the connection that pgxpool still makes in the
// background. The pool itself gets ctx: it keeps that context for its
// background work after Open returns.
func connectOnce(ctx context.Context, cfg *pgxpool.Config, budget time.Duration) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("creating the database pool: %w", err)
	}
	pctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pinging the database: %w", err)
	}
	return pool, nil
}
