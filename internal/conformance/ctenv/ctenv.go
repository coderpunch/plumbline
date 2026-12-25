// Package ctenv is the environment of the conformance tests CT-04, CT-05 and
// CT-08 (Spec 7.11 steps 1 and 2): a scratch database with the seeded data
// set, a fake GitHub with the platform users of the RBAC schemes, the
// Plumbline API keys of the scheme G, and the handlers of plumbline-api in
// each mode, built with the real authentication chain (Spec 8.2), the real
// GitHub RBAC (Spec 8.4) and the real API key store (Spec 8.3).
//
// It is a test helper: only tests import it. Its database tests skip without
// the build tag integration (dbtest.BaseURL, Spec 13.1.5).
package ctenv

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/apikey"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/roles/apirole"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// The fixed values of the environment.
const (
	Secret  = "ct-server-api-secret-0123456789abcdef0123" // 41 bytes (Spec 8.2)
	Version = "0.4.0-ct"
	Digest  = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	Image   = "ghcr.io/coderpunch/plumbline-job:45.3.2@" + Digest
)

// The platform users of the fake GitHub (Spec 7.2 short forms A, B, R).
const (
	UserAllow    = "ct-allow"    // rbac.systemAllowedUsers
	UserBypass   = "ct-bypass"   // rbac.bypassUsers
	UserReader   = "ct-reader"   // admin of coderpunch: org:write@coderpunch from the platform
	UserOutsider = "ct-outsider" // no membership and no repository
	tokenAllow   = "ghp_ctAllow000000000000000000000000000000"
	tokenBypass  = "ghp_ctBypass00000000000000000000000000000"
	tokenReader  = "ghp_ctReader00000000000000000000000000000"
	tokenOutside = "ghp_ctOutsider000000000000000000000000000"
	tokenRevoked = "ghp_ctRevoked0000000000000000000000000000"
)

// Creds are the Authorization values of the schemes.
type Creds struct {
	Secret      string // S with Bearer
	SecretPlain string // S without Bearer
	Bad         string // a wrong server secret
	Allow       string // A
	Bypass      string // B
	Reader      string // R: org:write on coderpunch through the platform
	Outsider    string // R without any platform scope
	Revoked     string // a platform token that GitHub refuses (401)
	GSystem     string // G: an API key with system
	GRBAC       string // G: an API key with org:write@coderpunch
	Limited     string // G: an API key without system and without a scope on the seed (the 403 of Spec 8.1)
	ReaderToken string // the token of Reader without Bearer, for the call counts of the fake
}

// Env is one seeded scratch database with its fake GitHub.
type Env struct {
	*logstoretest.Env
	GitHub *ghfake.Server
	Arts   *logstore.Artifacts
	Keys   *apikey.Store
	Seed   Seed
	Creds  Creds
	// deadURL is a GitHub endpoint that does not answer (a closed listener):
	// the "fake GitHub that does not answer" of Spec 7.11 step 3.
	deadURL string
}

// New makes the environment: the database of Spec 7.11 step 2, the fake
// GitHub users and the API keys.
func New(t *testing.T) *Env {
	t.Helper()
	e := &Env{Env: logstoretest.New(t)}
	e.GitHub = ghfake.New(t, ghfake.Config{Users: []ghfake.User{
		{ID: 9101, Login: UserAllow, Token: tokenAllow},
		{ID: 9102, Login: UserBypass, Token: tokenBypass},
		{ID: 9103, Login: UserReader, Token: tokenReader, Orgs: map[string]string{"coderpunch": "admin"}},
		{ID: 9104, Login: UserOutsider, Token: tokenOutside},
		{ID: 9105, Login: "ct-revoked", Token: tokenRevoked, Revoked: true},
	}})
	dead := httptest.NewServer(http.NotFoundHandler())
	e.deadURL = dead.URL
	dead.Close()
	stores, err := logstore.NewStores(config.LogStore{}, e.API)
	if err != nil {
		t.Fatal(err)
	}
	e.Arts = logstore.NewArtifacts(stores, 30, nil)
	e.Keys = &apikey.Store{Pool: e.API, Log: discard()}
	e.Creds = Creds{
		Secret: "Bearer " + Secret, SecretPlain: Secret, Bad: "Bearer ct-server-api-secret-0123456789abcdef012X",
		Allow: "Bearer " + tokenAllow, Bypass: "Bearer " + tokenBypass, Reader: "Bearer " + tokenReader,
		Outsider: "Bearer " + tokenOutside, Revoked: "Bearer " + tokenRevoked, ReaderToken: tokenReader,
	}
	e.Creds.GSystem = "Bearer " + e.key(t, "ct-system", "system")
	e.Creds.GRBAC = "Bearer " + e.key(t, "ct-rbac", "org:write@coderpunch")
	e.Creds.Limited = "Bearer " + e.key(t, "ct-limited", "repo:read@ct-none/none")
	e.seed(t, e.Config(harness.ModeStrict))
	return e
}

// key creates an API key with the store of Spec 8.3 and returns its full
// value plb_<id>_<secret>.
func (e *Env) key(t *testing.T, name string, scopes ...string) string {
	t.Helper()
	var full string
	err := pgx.BeginFunc(context.Background(), e.API, func(tx pgx.Tx) error {
		_, k, err := e.Keys.Create(context.Background(), tx, name, scopes, time.Now().Add(24*time.Hour), "server-secret")
		full = k.Full
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return full
}

func discard() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// The pools of the configuration (Spec 9.2): default with a pool_state row
// and a passed check; exec, an exec pool of the declared queue q-exec
// (TM-23) without a pool_state row and with a failed check; spare without
// any row (Spec 7.4 "Pools", M3 critic addition C-13).
const (
	PoolDefault = "default"
	PoolExec    = "exec"
	PoolSpare   = "spare"
)

// The queues of the data set (Spec 7.11 step 2: locked, assigned and
// declared).
const (
	QueueDeclared = "q-declared" // declared in the file, not locked
	QueueExec     = "q-exec"     // declared, the queue of the exec pool
	QueueLocked   = "q-locked"   // API-managed, locked
	QueueAssigned = "q-assigned" // API-managed, not locked, assigned to coderpunch/status-new
	QueueOpen     = "q-open"     // API-managed, not locked, not assigned
	OrgDeclared   = "declorg"    // the declared organization assignment (to q-declared)
	RepoDeclared  = "coderpunch/declared"
)

// Config is the configuration of the role api for mode: every API switch
// on, rbac.enabled with the allowlist and the bypass list, the pools, the
// declared queues and assignments.
func (e *Env) Config(mode harness.Mode) *config.Config {
	cfg := config.Defaults()
	cfg.API.Enabled = true
	cfg.API.EnableSystem = true
	cfg.API.EnableJobs = true
	cfg.API.EnableReporting = true
	cfg.API.EnableExtension = true
	cfg.API.BetaPackagesEnabled = true // Spec 7.1, Spec 7.7: the 5 package operations (M5)
	cfg.API.EnablePrometheusMetrics = true
	cfg.API.CompatMode = string(mode)
	cfg.Secrets.APIServerSecret = config.NewSecret(Secret)
	cfg.RBAC.Enabled = true
	cfg.RBAC.SystemAllowedUsers = []string{UserAllow}
	cfg.RBAC.BypassUsers = []string{UserBypass}
	pool := func(name string, queues []string) config.Pool {
		p := config.Pool{Name: name, Queues: queues, Class: "m", Image: Image, ImageVariant: "slim", MaxConcurrentJobs: 2,
			JobTimeoutMinutes: 30, Depot: config.PoolDepot{KV: "off"}, Egress: "public443"}
		return p
	}
	exec := pool(PoolExec, []string{QueueExec})
	exec.RenovateConfig = config.RenovateConfig{"allowedCommands": []any{"^npm ci$"}}
	cfg.Pools = []config.Pool{pool(PoolDefault, []string{config.QueueMain, QueueDeclared, QueueOpen}), exec,
		pool(PoolSpare, []string{config.QueueAll})}
	cfg.Queues = []config.Queue{{Name: QueueDeclared, Description: "Declared in the file"},
		{Name: QueueExec, Description: "Exec pool", Locked: true}}
	cfg.Assignments = config.Assignments{Orgs: map[string]string{OrgDeclared: QueueDeclared},
		Repos: map[string]string{RepoDeclared: QueueDeclared}}
	return cfg
}

// Options change one handler.
type Options struct {
	Mode harness.Mode
	// Mod changes the configuration of the handler.
	Mod func(*config.Config)
	// Pool replaces the database pool (BrokenPool: the 500 of Spec 7.2).
	Pool *pgxpool.Pool
	// GitHubDown points the RBAC calls at an endpoint that does not answer.
	GitHubDown bool
	// Depot is the admin client of the depot-http replicas.
	Depot restapi.DepotAdmin
	// KnownDomains are the known trust domains of the depot-kv purge
	// (Spec 7.4).
	KnownDomains map[string]struct{}
	// Registry receives the metrics; nil: a new registry.
	Registry *prometheus.Registry
	// LiveLog serves the live log streams of streamJobLog (Spec 7.4); nil:
	// a Streamer of the pool with the initial values.
	LiveLog *livelog.Streamer
}

// Handler builds the handler of port 8080 of plumbline-api with the builder
// of the role (apirole.BuildAPI, M3 plan Q-5): the auth.Chain of Spec 8.2
// with the server secret, the API key store and the GitHub RBAC on the fake
// GitHub, and the rbac Authorizer (Spec 8.4).
func (e *Env) Handler(t *testing.T, o Options) http.Handler {
	t.Helper()
	cfg := e.Config(o.Mode)
	if o.Mod != nil {
		o.Mod(cfg)
	}
	reg := o.Registry
	if reg == nil {
		reg = prometheus.NewRegistry()
	}
	common, err := metrics.NewCommon(reg, metrics.Info{Role: "api", Version: Version})
	if err != nil {
		t.Fatal(err)
	}
	am, err := metrics.NewAPI(reg, metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	pool := e.API
	if o.Pool != nil {
		pool = o.Pool
	}
	base := e.GitHub.URL
	if o.GitHubDown {
		base = e.deadURL
	}
	ll := o.LiveLog
	if ll == nil {
		ll = livelog.New(livelog.Options{DB: pool, Log: discard()})
	}
	api, err := apirole.BuildAPI(apirole.APIOptions{
		Config: cfg, Pool: pool, Metrics: &restapi.Metrics{Common: common, API: am, Gatherer: reg},
		GitHubRequests: common.GitHubRequests, HTTPClient: http.DefaultClient, GitHubBaseURL: base,
		Transport: http.DefaultTransport, Depot: o.Depot, KnownDomains: o.KnownDomains, LiveLog: ll,
		Log: discard(), Version: Version, Revision: "0123abc", BootTime: time.Now().Add(-time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	return api.Handler
}

// BrokenPool is a pool of a server that refuses each connection: the
// internal fault of Spec 7.2.
func BrokenPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), "postgres://plumbline_api:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// Handlers are the handlers of one compatibility mode.
type Handlers struct {
	OK         http.Handler // every switch on, rbac.enabled
	RBACOff    http.Handler // rbac.enabled false: B gets 403, A has System only (Spec 8.4)
	Off        http.Handler // the switches System, Jobs, Reporting and Extension off (master on)
	MasterOff  http.Handler // api.enabled false
	MetricsOff http.Handler // api.enablePrometheusMetrics false
	Broken     http.Handler // a database that does not answer
	Down       http.Handler // a GitHub that does not answer the RBAC calls
}

// Handlers returns the handlers of mode.
func (e *Env) Handlers(t *testing.T, mode harness.Mode) Handlers {
	t.Helper()
	return Handlers{
		OK:      e.Handler(t, Options{Mode: mode}),
		RBACOff: e.Handler(t, Options{Mode: mode, Mod: func(c *config.Config) { c.RBAC.Enabled = false }}),
		Off: e.Handler(t, Options{Mode: mode, Mod: func(c *config.Config) {
			c.API.EnableSystem, c.API.EnableJobs, c.API.EnableReporting, c.API.EnableExtension = false, false, false, false
		}}),
		MasterOff:  e.Handler(t, Options{Mode: mode, Mod: func(c *config.Config) { c.API.Enabled = false }}),
		MetricsOff: e.Handler(t, Options{Mode: mode, Mod: func(c *config.Config) { c.API.EnablePrometheusMetrics = false }}),
		Broken:     e.Handler(t, Options{Mode: mode, Pool: BrokenPool(t)}),
		Down:       e.Handler(t, Options{Mode: mode, GitHubDown: true}),
	}
}
