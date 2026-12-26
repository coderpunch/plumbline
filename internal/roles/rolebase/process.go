package rolebase

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/server"
	"github.com/coderpunch/plumbline/internal/store"
	"github.com/coderpunch/plumbline/internal/webhook"
)

// Intervals of the background loops of each role.
const (
	// SchemaCheckEvery is the schema check of plumbline-api and
	// plumbline-webhook: "at start and each 60 s (initial)" (Spec 3.7.3).
	// The gauge plumbline_schema_version follows it.
	SchemaCheckEvery = 60 * time.Second
	// SchemaWaitPoll is the wait of plumbline-api and plumbline-webhook for
	// a schema that is new enough (Spec 3.7.2: "They wait, with /readyz
	// false").
	//
	// Design choice: 5 s, the poll of I-06.
	SchemaWaitPoll = 5 * time.Second
	// PoolStatsEvery is the update of plumbline_db_pool_connections.
	//
	// Design choice: 15 s, the scrape interval of the chart.
	PoolStatsEvery = 15 * time.Second
	// CertExpiryEvery is the update of
	// plumbline_tls_certificate_expiry_timestamp_seconds (Spec 11.8.5 rule 5).
	CertExpiryEvery = time.Minute
)

// EndpointClient is the endpoint label of the client certificate of the
// client HTTPS options in plumbline_tls_certificate_expiry_timestamp_seconds
// (Spec 10.4.2).
const EndpointClient = "client"

// Process is one running role: the metrics of all roles, the probes, the
// listeners and the database pool.
type Process struct {
	Deps   *Deps
	Role   config.Role
	Common *metrics.Common
	// DB is the database of the probes and of the webhook handler. It
	// answers "database unavailable" until the pool is open, so the
	// listeners can start before the pool (Spec 10.1.4: /livez answers
	// during the migrations and the first connection).
	DB     *LazyDB
	Health *webhook.Health
	Probes *server.Probes
	Group  *server.Group

	pool *pgxpool.Pool
	wg   sync.WaitGroup
	stop context.CancelFunc
	bg   context.Context
	// ready is the readiness check of a role without a database
	// (SetReadyCheck).
	ready atomic.Pointer[func(ctx context.Context) (int, string)]
	// drainOnce starts the stop order of the listeners one time
	// (StartShutdown); drained is closed when it has ended.
	drainOnce sync.Once
	drained   chan struct{}
}

// Start makes the metrics of all roles (Spec 10.4.2) and the probes of the
// role with its requiredSchema (Spec 3.7.3). It logs the SHA-256 of the
// configuration file and the paths of the secret files that the role read
// (Spec 10.6 rule 4), and starts the dev mode warning (Spec 9.3).
//
// A role without a database (depot-http, Spec 9.1) gets no platform
// factory, and its /readyz is the check of SetReadyCheck (Spec 7.10); the
// common metrics leave out the database series (Spec 10.4.2).
func Start(d *Deps, role config.Role, requiredSchema int) (*Process, error) {
	if err := d.Defaults(); err != nil {
		return nil, err
	}
	common, err := metrics.NewCommon(d.Registry, metrics.Info{
		Role: string(role), Version: d.Version, Revision: d.Revision, ConfigSHA256: d.ConfigSHA256,
	})
	if err != nil {
		return nil, err
	}
	if d.Platform == nil && role.HasDatabase() {
		f, err := NewPlatform(d.Config, d.Version, d.HTTPClient, d.Log, common.GitHubRequests)
		if err != nil {
			return nil, err
		}
		d.Platform = f
	}
	db := &LazyDB{}
	health := webhook.NewHealth(db, requiredSchema, d.Log)
	p := &Process{Deps: d, Role: role, Common: common, DB: db, Health: health, Group: server.NewGroup(d.Log)}
	if role.HasDatabase() {
		p.Probes = server.NewProbes(health)
	} else {
		p.Probes = server.NewProbesFunc(p.readyCheck)
	}
	p.Group.WithProbes(p.Probes)
	p.Group.LimitConns(role, func(listener, reason string) {
		common.HTTPConnectionsRefused.WithLabelValues(listener, reason).Inc()
	})
	p.bg, p.stop = context.WithCancel(context.Background())
	// Spec 10.4.2: "client is the client certificate of the client HTTPS
	// options". Each role has outbound HTTPS (Spec 11.8.3); a certificate
	// that does not load stops the start.
	client, err := server.ClientCertSource(d.Config.Process.ClientHTTPS)
	if err != nil {
		p.stop()
		return nil, fmt.Errorf("the client HTTPS configuration: %w", err)
	}
	if client != nil {
		p.WatchCert(EndpointClient, client)
	}
	d.Log.Info("starting", "config_file", d.Config.Process.ConfigFile, "config_sha256", d.ConfigSHA256,
		"secret_files", SecretPaths(d.Config, role), "dev_mode", d.Config.Process.DevMode)
	if d.Config.Process.DevMode {
		p.Go(func(ctx context.Context) { devModeWarnings(ctx, p) })
	}
	return p, nil
}

func devModeWarnings(ctx context.Context, p *Process) {
	warn := func() {
		p.Deps.Log.Warn("PLUMBLINE_DEV_MODE is on: http URLs, an unsigned webhook and a database without TLS verification are allowed; never use it in production (Spec 9.3)")
	}
	warn()
	t := time.NewTicker(DevModeWarnEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			warn()
		}
	}
}

// SetReadyCheck sets the readiness check of a role without a database
// (Spec 7.10). Before it, /readyz answers 503 "not ready".
func (p *Process) SetReadyCheck(check func(ctx context.Context) (int, string)) {
	p.ready.Store(&check)
}

func (p *Process) readyCheck(ctx context.Context) (int, string) {
	if c := p.ready.Load(); c != nil {
		return (*c)(ctx)
	}
	return http.StatusServiceUnavailable, webhook.BodyNotReady
}

// Go runs fn in the background until Close; ctx ends at Close.
func (p *Process) Go(fn func(ctx context.Context)) {
	p.wg.Go(func() { fn(p.bg) })
}

// Listen starts one listener of the role on its configured port with the
// limits of the role (Spec 7.1), the headers of every response (Spec 7.2
// "Headers") and the request metrics (Spec 10.4.2). route gives the route
// label; nil reads the pattern of an http.ServeMux.
func (p *Process) Listen(listener string, port int, h http.Handler, route server.RouteFunc, tc *tls.Config) error {
	d := p.Deps
	h = server.Instrument(listener, p.Common, d.Log, d.Config.Server.RequestLogger, route, server.Headers(d.Version, h))
	srv, err := server.New(p.Role, listener, d.Addr(listener, port), h, d.Log)
	if err != nil {
		return err
	}
	srv.TLSConfig = tc
	p.Common.InitListener(listener)
	addr, err := p.Group.Listen(listener, srv)
	if err != nil {
		return err
	}
	if d.OnListen != nil {
		d.OnListen(listener, addr)
	}
	return nil
}

// ListenMetrics starts port 9090 (Spec 10.4.1): GET /metrics of the
// registry, and with probes /livez and /readyz (Spec 7.1).
func (p *Process) ListenMetrics(withProbes bool) error {
	var probes *server.Probes
	if withProbes {
		probes = p.Probes
	}
	return p.Listen(server.ListenerMetrics, p.Deps.Config.Server.MetricsPort, server.MetricsMux(p.Deps.Registry, probes), nil, nil)
}

// HTTPS returns the TLS of the optional HTTPS listener of the webhook and api
// roles (Spec 11.8.2), or nil without an HTTPS configuration. A certificate
// that does not load is an error that stops the start and names the file
// (Spec 11.8.2). It reports the certificates in
// plumbline_tls_certificate_expiry_timestamp_seconds with the endpoints
// https, https-1, ... in the order of Spec 10.4.2 (baseConfig, then
// SNIConfig in the byte order of the names; server.ServerHTTPS keeps it).
func (p *Process) HTTPS() (*tls.Config, error) {
	c := p.Deps.Config.Process.ServerHTTPS
	if c == nil {
		return nil, nil
	}
	h, err := server.ServerHTTPS(c)
	if err != nil {
		return nil, err
	}
	// A client CA file that does not load later is logged as a certificate
	// file is (Spec 11.8.2).
	h.LogReloadErrors(p.Deps.Log)
	for i, src := range h.Sources {
		endpoint := server.ListenerHTTPS
		if i > 0 {
			endpoint = fmt.Sprintf("%s-%d", server.ListenerHTTPS, i)
		}
		p.WatchCert(endpoint, src)
	}
	return h.Config, nil
}

// ListenPublic starts the listeners of port 8080 and, with an HTTPS
// configuration, port 8443 (Spec 11.8.1, Spec 11.8.2). server.httpDisabled
// turns port 8080 off (EE-207); CHK-14 makes sure that HTTPS exists then.
func (p *Process) ListenPublic(h http.Handler, route server.RouteFunc) error {
	cfg := p.Deps.Config
	tc, err := p.HTTPS()
	if err != nil {
		return fmt.Errorf("the HTTPS configuration: %w", err)
	}
	if !cfg.Server.HTTPDisabled {
		if err := p.Listen(server.ListenerAPI, cfg.Server.HTTPPort, h, route, nil); err != nil {
			return err
		}
	}
	if tc != nil {
		if err := p.Listen(server.ListenerHTTPS, cfg.Server.HTTPSPort, h, route, tc); err != nil {
			return err
		}
	}
	return nil
}

// WatchCert keeps plumbline_tls_certificate_expiry_timestamp_seconds of
// endpoint up to date (Spec 10.4.2, Spec 11.8.5 rule 5). The source logs a
// failed reload with the role logger while it keeps the last good
// certificate (Spec 11.8.2).
func (p *Process) WatchCert(endpoint string, src *server.CertSource) {
	src.LogReloadErrors(p.Deps.Log)
	set := func() {
		if t := src.NotAfter(); !t.IsZero() {
			p.Common.TLSCertExpiry.WithLabelValues(endpoint).Set(float64(t.Unix()))
		}
	}
	set()
	p.Go(func(ctx context.Context) {
		t := time.NewTicker(CertExpiryEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				_ = src.Err() // reloads a changed file
				set()
			}
		}
	})
}

// OpenPool opens the database pool (Spec 3.1.1: the first connection is
// retried for 45 s, then the process exits) and starts the pool and schema
// gauges.
//
// The pool counts its database errors in plumbline_db_errors_total (Spec
// 10.4.2) through the tracer of store.WithTracer, also each failed connect
// of the start retry.
func (p *Process) OpenPool(ctx context.Context) (*pgxpool.Pool, error) {
	pool, err := p.Deps.OpenPool(store.WithTracer(ctx, newDBErrorTracer(p.Common.DBErrors)))
	if err != nil {
		return nil, fmt.Errorf("opening the database: %w", err)
	}
	p.pool = pool
	p.DB.Set(pool)
	// Spec 3.1.1: the one LISTEN connection of the process logs with the
	// component logger.
	queue.SetListenLogger(p.Deps.Log)
	p.Go(func(ctx context.Context) { p.poolStats(ctx, pool) })
	p.Go(func(ctx context.Context) { p.schemaGauge(ctx, pool) })
	return pool, nil
}

func (p *Process) poolStats(ctx context.Context, pool *pgxpool.Pool) {
	t := time.NewTicker(PoolStatsEvery)
	defer t.Stop()
	for {
		s := pool.Stat()
		p.Common.DBPoolConnections.WithLabelValues("idle").Set(float64(s.IdleConns()))
		p.Common.DBPoolConnections.WithLabelValues("used").Set(float64(s.AcquiredConns()))
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (p *Process) schemaGauge(ctx context.Context, pool *pgxpool.Pool) {
	t := time.NewTicker(SchemaCheckEvery)
	defer t.Stop()
	for {
		p.ReadSchemaVersion(ctx, pool)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// ReadSchemaVersion sets plumbline_schema_version from schema_migrations
// (Spec 10.4.2). It returns the state, or the zero state after an error.
func (p *Process) ReadSchemaVersion(ctx context.Context, q store.Querier) store.SchemaState {
	qctx, cancel := context.WithTimeout(ctx, webhook.ReadyTimeout)
	defer cancel()
	s, err := store.ReadSchemaState(qctx, q)
	if err != nil {
		if ctx.Err() == nil {
			// The pool tracer counts the error (Spec 10.4.2).
			p.Deps.Log.Warn("reading the schema version failed", "error", err.Error())
		}
		return store.SchemaState{}
	}
	p.Common.SchemaVersion.Set(float64(s.Version))
	return s
}

// WaitSchema waits until the schema is compatible with requiredSchema (Spec
// 3.7.2: plumbline-api and plumbline-webhook never migrate; they wait with
// /readyz false). It returns the error of ctx.
func (p *Process) WaitSchema(ctx context.Context, pool *pgxpool.Pool, requiredSchema int) error {
	for {
		s := p.ReadSchemaVersion(ctx, pool)
		err := s.Compatible(requiredSchema, store.SchemaVersion)
		if err == nil {
			return nil
		}
		p.Deps.Log.Warn("waiting for the database schema", "error", err.Error())
		t := time.NewTimer(SchemaWaitPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Close is the end of the stop order (Shutdown runs first): it stops the
// background loops and closes the pool.
func (p *Process) Close() {
	p.stop()
	p.wg.Wait()
	if p.pool != nil {
		p.pool.Close()
	}
}

// StartShutdown starts the stop order of the listeners in the background:
// readiness off, the drain delay, the drain within server.shutdownGrace and
// the close (server.Group.ShutdownAt). It takes the time of the stop one
// time, at the first call, and the drain delay and the grace count from it
// (Spec 10.1). The returned channel is closed when the listeners have
// stopped; later calls return the same channel. A role with other work at
// the stop starts the drain first and stops that work beside it, so the
// work does not move the drain.
func (p *Process) StartShutdown() <-chan struct{} {
	p.drainOnce.Do(func() {
		p.drained = make(chan struct{})
		stop := time.Now()
		go func() {
			defer close(p.drained)
			if err := p.Group.ShutdownAt(stop, p.Deps.Config.Server.ShutdownGrace); err != nil {
				p.Deps.Log.Warn("listeners closed with open requests", "error", err.Error())
			}
		}()
	})
	return p.drained
}

// Shutdown runs the stop order of the listeners (StartShutdown) and waits
// for its end.
func (p *Process) Shutdown() { <-p.StartShutdown() }

// SecretPaths lists the paths of the secret files that the role read (Spec
// 10.6 rule 4). It never gives a value.
func SecretPaths(cfg *config.Config, role config.Role) []string {
	s := cfg.Secrets
	var out []string
	add := func(set bool, path config.Path) {
		if set && path != "" {
			out = append(out, string(path))
		}
	}
	add(s.GitHubAppKey != nil, cfg.GitHub.AppKeyFile)
	add(!s.WebhookSecret.IsZero(), cfg.Webhook.SecretFile)
	add(!s.APIServerSecret.IsZero(), cfg.API.ServerSecretFile)
	add(!s.SessionKey.IsZero(), cfg.UI.SessionKeyFile)
	add(!s.EncryptionKey.IsZero(), cfg.UI.EncryptionKeyFile)
	add(!s.OIDCClientSecret.IsZero(), cfg.UI.OIDC.ClientSecretFile)
	add(!s.GitHubOAuthClientSecret.IsZero(), cfg.UI.GitHub.ClientSecretFile)
	add(!s.ValkeyAdminPassword.IsZero(), cfg.Depot.KV.AdminPasswordFile)
	add(!s.DepotHTTPAdminToken.IsZero(), cfg.Depot.HTTP.AdminTokenFile)
	add(!s.MergeConfidenceKey.IsZero(), cfg.Depot.MergeConfidence.KeyFile)
	add(!s.S3AccessKeyID.IsZero(), cfg.LogStore.S3.AccessKeyIDFile)
	add(!s.S3SecretAccessKey.IsZero(), cfg.LogStore.S3.SecretAccessKeyFile)
	add(!s.EventsHTTPHMACSecret.IsZero(), cfg.Events.HTTP.HMACSecretFile)
	add(!s.GitHubComToken.IsZero(), cfg.GitHub.GitHubComTokenFile)
	// Spec 7.9, Spec 9.3 "Kafka files": the api role read the file:// values
	// and the ssl.*.location files of the two Kafka maps (M5 CFG-3).
	if role == config.RoleAPI && s.Kafka.Global != nil {
		for _, p := range cfg.Events.Kafka.KafkaFilePaths() {
			add(true, p)
		}
	}
	if role == config.RoleController {
		for _, t := range cfg.Tenants {
			for _, f := range []config.Path{t.HostRulesFile, t.RenovateSecretsFile, t.PrivateKeyFile, t.NpmrcFile, t.JobEnvFile} {
				add(true, f)
			}
		}
		for _, r := range cfg.RepositoryRules {
			for _, f := range r.HostRulesFiles {
				add(true, f)
			}
		}
	}
	return out
}

// LazyDB is the webhook.DB of a pool that opens later. Before Set, each call
// fails with ErrNotConnected.
type LazyDB struct{ p atomic.Pointer[pgxpool.Pool] }

// ErrNotConnected is the error of a LazyDB before its pool is open.
var ErrNotConnected = errors.New("roles: the database is not connected yet")

// Set makes the pool available.
func (l *LazyDB) Set(p *pgxpool.Pool) { l.p.Store(p) }

// Begin implements webhook.DB.
func (l *LazyDB) Begin(ctx context.Context) (pgx.Tx, error) {
	if p := l.p.Load(); p != nil {
		return p.Begin(ctx)
	}
	return nil, ErrNotConnected
}

// Ping implements webhook.DB.
func (l *LazyDB) Ping(ctx context.Context) error {
	if p := l.p.Load(); p != nil {
		return p.Ping(ctx)
	}
	return ErrNotConnected
}

// QueryRow implements webhook.DB.
func (l *LazyDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if p := l.p.Load(); p != nil {
		return p.QueryRow(ctx, sql, args...)
	}
	return errRow{ErrNotConnected}
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

var _ webhook.DB = (*LazyDB)(nil)

// StartErr is the result of a start step that failed: nil when ctx ended
// first (SIGTERM during the start is a clean stop), else err.
func StartErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}
