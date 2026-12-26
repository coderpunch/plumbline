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
	"io"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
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

// SocketBuffer is the size of the socket buffers of each connection (Spec
// 3.1.1 "Pool rules"). The kernel uses up to two times the value and counts
// it for the memory limit of the container (Spec 10.2.5, ADR-040). Without a
// value it lets a buffer grow to about 6 MiB while a large row waits. The
// database is in the cluster, with a round trip below 1 ms.
const SocketBuffer = 128 << 10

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
	tracers := multitracer.New()
	if t, ok := ctx.Value(tracerKey{}).(pgx.QueryTracer); ok {
		tracers = multitracer.New(t)
	}
	tracers.PoolReleaseTracers = append(tracers.PoolReleaseTracers, largeCloser{})
	cfg.ConnConfig.Tracer = tracers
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
	dial := cfg.ConnConfig.DialFunc
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if t, ok := c.(*net.TCPConn); ok && err == nil {
			// An error means that the connection is gone; the start message
			// of the protocol tells it.
			_ = t.SetReadBuffer(SocketBuffer)
			_ = t.SetWriteBuffer(SocketBuffer)
		}
		return c, err
	}
	r := &tlsReload{connString: o.ConnString, log: o.Log, last: &cfg.ConnConfig.Config}
	cfg.BeforeConnect = func(ctx context.Context, cc *pgx.ConnConfig) error {
		watchSize(cc)
		return r.beforeConnect(ctx, cc)
	}
	return cfg, nil
}

const (
	// maxKept is the memory that the large values of an idle connection can
	// keep (Spec 3.1.1 "Pool rules", Spec 10.2.5). A connection above it does
	// not stay in the pool.
	maxKept = 2 << 20
	// smallMessage is the size of the read buffer of pgx. Only a longer
	// message gets a buffer of its own, and only such a message counts.
	smallMessage = 8 << 10
	// keptPerByte is the memory that pgx can keep for one byte of a
	// statement. It puts all parameters of a statement into one array, which
	// grows by about a quarter each time, and each parameter keeps the array
	// of its time. With one parameter for each step this is 5.6 times the
	// bytes of a statement of up to 341 KiB.
	keptPerByte = 6
)

// sizeWatch counts the memory that pgx can keep for the large messages that
// one connection carried in its life, in both directions.
//
// pgx keeps the last parameter and the last row for each position of a value
// in a statement, until a later statement uses the position. Without a rule,
// each idle connection can keep a webhook body of 25 MiB or a repository
// cache of 32 MiB.
//
// Design choice (ADR-040): the count is for the life of the connection. The
// values of more than one statement can stay at the same time, so a limit for
// one message, or for one use of the connection, is not enough. The count is
// at the messages, not at the arguments of a statement: a tracer of pgx does
// not see the rows, and it does not see how long an encoded value is.
type sizeWatch struct {
	r    io.Reader
	w    io.Writer
	kept atomic.Int64
	// large: the last read was into the buffer of a large message. Only Read
	// uses it.
	large bool
}

// sizeWatchKey is the key of the sizeWatch in the custom data of a
// connection.
const sizeWatchKey = "plumbline.sizeWatch"

// watchSize gives the connection that comes from cc a sizeWatch.
func watchSize(cc *pgx.ConnConfig) {
	var w *sizeWatch
	build := cc.BuildFrontend
	cc.BuildFrontend = func(rd io.Reader, wr io.Writer) *pgproto3.Frontend {
		w = &sizeWatch{r: rd, w: wr} // a new one for each host that pgx tries
		return build(w, w)
	}
	cc.AfterConnect = func(_ context.Context, c *pgconn.PgConn) error {
		c.CustomData()[sizeWatchKey] = w
		return nil
	}
}

// Read counts the buffer of each message that is longer than the buffer of
// the connection. Such a buffer has up to two times the size of its message.
// The capacity of p shows it: p is the free part of the buffer. pgx reads the
// start of each message into the buffer of the connection, so two large
// messages always have a read into that buffer between them.
func (s *sizeWatch) Read(p []byte) (int, error) {
	large := cap(p) > smallMessage
	if large && !s.large {
		s.kept.Add(int64(cap(p)))
	}
	s.large = large
	return s.r.Read(p)
}

// Write gets all messages of a statement in one call.
func (s *sizeWatch) Write(p []byte) (int, error) {
	if len(p) > smallMessage {
		s.kept.Add(keptPerByte * int64(len(p)))
	}
	return s.w.Write(p)
}

// largeCloser closes a connection that can keep more than maxKept when it
// comes back to the pool. The pool then removes it. The connection for LISTEN is
// not in the pool, and a connection that holds an advisory lock is not back
// yet, so the rule does not close them.
//
// Design choice: it is a release tracer, which runs inside Release. With an
// AfterRelease hook, pgxpool gives each connection back in the background,
// so a caller that runs one statement after the other uses more than one
// connection.
type largeCloser struct{}

func (largeCloser) TraceRelease(_ *pgxpool.Pool, d pgxpool.TraceReleaseData) {
	w, ok := d.Conn.PgConn().CustomData()[sizeWatchKey].(*sizeWatch)
	if !ok || w.kept.Load() <= maxKept {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = d.Conn.Close(ctx)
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
// connection comes with MaxConnLifetime, a failover, the LISTEN connection,
// and often with the rule for large messages (largeCloser): one for each
// statement above 341 KiB, and one for about 18 statements of 20 KiB. The parse
// reads only the environment and small files and takes less than 0.1 ms. The
// connection itself takes about 6 ms, and about two times this with TLS. The
// statement that needs it waits for this time. A parse that fails (for
// example a file in the middle of a rewrite) keeps the TLS settings of the
// last good parse and logs a warning.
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
