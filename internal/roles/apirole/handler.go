package apirole

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/apikey"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/rbac"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/server"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

// s3ResponseHeaderTimeout is the ResponseHeaderTimeout of the transport of
// the s3 log store: the time from the end of a request to the S3 answer.
//
// Design choice: Spec 10.1.2 row "The s3 log store is down" gives the
// effect "Log uploads get 5xx"; an S3 endpoint that accepts the connection
// and never answers must not hold a request until the context of its
// caller ends. The job API also bounds each debug log write, the body
// transfer included (jobapi.DefaultLogWriteTimeout).
const s3ResponseHeaderTimeout = 30 * time.Second

// The bounds of the bytes that wait in an S3 connection. The kernel uses up
// to two times the size of a socket buffer. Without a size it lets a buffer
// grow to a limit of the node, for example 32 MiB for the receive buffer and
// 4 MiB for the send buffer.
const (
	// s3ReceiveWindow is what S3 can send for one download before the
	// client of the download reads it (Spec 3.5.5): the receive window of an
	// HTTP/2 stream (the default of net/http is 4 MiB), and the receive
	// buffer of the connection, which holds the bytes over HTTP/1.1.
	s3ReceiveWindow = 1 << 20
	// s3SendBuffer is the send buffer of the connection: what an upload has
	// written before S3 takes it (Spec 3.5.4).
	s3SendBuffer = 256 << 10
)

// APIOptions are the inputs of the handler of port 8080 (Spec 7.3, Spec
// 7.4). Run fills them from the role; the conformance tests fill them with
// their scratch database and the fake GitHub, so that CT-04 and CT-05 run
// the wiring of the role (Design choice: M3 Q-5).
type APIOptions struct {
	Config *config.Config // the loaded configuration of the role api; required
	Pool   *pgxpool.Pool  // the pool of plumbline-api; required
	// Metrics are the metrics of the role: Common, API and the gatherer
	// of GET /metrics.
	Metrics *restapi.Metrics
	// GitHubRequests is plumbline_github_requests_total curried with the
	// role (Spec 10.4.2, C-16); nil: no counts.
	GitHubRequests *prometheus.CounterVec
	// HTTPClient is the client of the RBAC calls to GitHub (the client
	// HTTPS options, Spec 11.8.3); nil: the client of the configuration.
	HTTPClient *http.Client
	// GitHubBaseURL replaces the API endpoint of the RBAC calls; "" uses
	// platform.endpoint (Spec 8.4). Tests point it at the fake GitHub.
	GitHubBaseURL string
	// Transport is the transport of the s3 log store; nil: the reloading
	// transport of the client HTTPS options (Spec 3.5.2, Spec 11.8.3).
	Transport http.RoundTripper
	// Depot is the admin client of the depot-http replicas (nil: depot
	// operations answer 404 depot-disabled).
	Depot restapi.DepotAdmin
	// KnownDomains are the trust domains of the depot-kv purge; nil: the
	// domains of the configuration.
	KnownDomains map[string]struct{}
	// LiveLog is the live log Streamer of the replica (Spec 7.4); nil: a
	// new Streamer on Pool. The REST stream and the UI stream share it, so
	// the cap of Spec 10.2.3 counts both.
	LiveLog *livelog.Streamer
	// Outbox writes the typed events of the worker queue operations and of
	// the job queue (Spec 7.9); nil: events.NewOutbox of the configuration.
	// The role passes its one Outbox.
	Outbox *events.Outbox
	// Packages is the package index store of the package operations and the
	// Packages screen (Spec 7.7, Spec 8.6); nil: pkgindex.New().
	Packages pkgindex.Store
	Log      *slog.Logger
	Version  string
	Revision string
	BootTime time.Time
	Now      func() time.Time // nil: time.Now
}

// API is the handler of port 8080 with the parts that the role shares with
// the job API and the task runner.
type API struct {
	// Handler serves the REST paths and, with a sign-in mode, the UI paths
	// /ui and /oauth (Spec 8.7 "Order of the UI checks").
	Handler http.Handler
	Stores  *logstore.Stores
	Reader  *logstore.Reader
	Keys    *apikey.Store
	GitHub  *rbac.GitHub
	// Service is the service layer of the REST handler and the UI (Spec
	// 8.1, ADR-014).
	Service *restapi.Service
	// LiveLog is the live log Streamer of the REST stream and the UI
	// stream; the role stops it at the start of the drain (Spec 10.1).
	LiveLog *livelog.Streamer
	// UIAuth is the UI authentication (Spec 8.5); nil without a sign-in
	// mode.
	UIAuth *uiauth.Service
	// Packages is the package index store and Outbox the event writer of
	// the handler; the task runner and the remediate scan use the same.
	Packages pkgindex.Store
	Outbox   *events.Outbox
	warm     []func(context.Context)
}

// WarmUI starts the background discovery of the issuers of the modes oidc
// and gateway (Spec 8.5: "a background try at the start"). It never
// changes the readiness of the role (Spec 7.10).
func (a *API) WarmUI(ctx context.Context) {
	for _, w := range a.warm {
		w(ctx)
	}
}

// BuildAPI builds the handler of port 8080 as plumbline-api serves it:
// the log stores with the s3 keys (Spec 3.5.2), the authentication chain of
// Spec 8.2 (server secret, Plumbline API keys of Spec 8.3, GitHub platform
// tokens of Spec 8.4), the GitHub RBAC Authorizer (with or without
// rbac.enabled), and restapi.New. It does no I/O: the s3 start check is
// CheckS3.
func BuildAPI(o APIOptions) (*API, error) {
	cfg := o.Config
	if cfg == nil || o.Pool == nil {
		return nil, errors.New("apirole: BuildAPI needs Config and Pool")
	}
	log := o.Log
	if log == nil {
		log = slog.Default()
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	transport := o.Transport
	if transport == nil {
		wrap, err := server.ReloadingTransport(cfg.Process.ClientHTTPS, log)
		if err != nil {
			return nil, err
		}
		base := http.DefaultTransport.(*http.Transport).Clone()
		// Spec 10.1.2 "The s3 log store is down": an S3 endpoint that
		// accepts the connection and sends no answer ends each request.
		base.ResponseHeaderTimeout = s3ResponseHeaderTimeout
		base.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: s3ReceiveWindow}
		dial := base.DialContext
		base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dial(ctx, network, addr)
			if t, ok := c.(*net.TCPConn); ok && err == nil {
				// An error means that the connection is gone; the request tells it.
				_ = t.SetReadBuffer(s3ReceiveWindow)
				_ = t.SetWriteBuffer(s3SendBuffer)
			}
			return c, err
		}
		transport = wrap(base)
	}
	stores, err := logstore.NewStores(cfg.LogStore, o.Pool, logstore.StoresOptions{
		S3AccessKeyID: cfg.Secrets.S3AccessKeyID, S3SecretAccessKey: cfg.Secrets.S3SecretAccessKey,
		Transport: transport, DevMode: cfg.Process.DevMode,
	})
	if err != nil {
		return nil, err
	}
	reader := logstore.NewReader(o.Pool, stores, cfg.Retention.JobLogDays)

	client := o.HTTPClient
	if client == nil {
		if client, err = server.HTTPClient(cfg.Process.ClientHTTPS, log); err != nil {
			return nil, err
		}
	}
	base := o.GitHubBaseURL
	if base == "" {
		base = strings.TrimSuffix(string(cfg.Platform.Endpoint), "/")
	}
	ro := rbac.Options{
		HTTP: client, BaseURL: base, UserAgent: "plumbline/" + o.Version, Config: cfg.RBAC,
		GitHubRequests: o.GitHubRequests, Visibility: rbac.DBVisibility{Pool: o.Pool},
		Log: log.With("component", "rbac"), Now: now,
	}
	if o.Metrics != nil {
		ro.Metrics = o.Metrics.API
	}
	gh := rbac.New(ro)
	keys := &apikey.Store{Pool: o.Pool, Now: now, Log: log.With("component", "apikey")}

	// Spec 8.2 "Absent file" and the rules of the secret: a secret that
	// fails the rules turns the scheme off (the load check CHK-04 refused
	// it before; restapi.New does the same for its own chain).
	secret, err := auth.NewServerSecret(cfg.Secrets.APIServerSecret.Lines())
	if err != nil {
		log.Error("the server API secret fails the rules of Spec 8.2; the scheme is off", "error", err.Error())
		secret = nil
	}
	// The rbac Authorizer is wired whatever rbac.enabled says. With RBAC
	// off it uses no platform scope (the static grants decide each scoped
	// check and the list filters), but a System operation of an allowlist
	// platform token still uses the identity entry only if the entry is
	// younger than the rbac lifetime (Spec 8.4 "Caches"): the allowlist
	// works with or without rbac.enabled (Spec 8.2 systemApiAllowedUser).
	authz := gh.Authorizer(auth.StaticAuthorizer{})
	live := o.LiveLog
	if live == nil {
		live = livelog.New(livelog.Options{DB: o.Pool, Now: now, Log: log.With("component", "livelog")})
	}
	chain := &auth.Chain{Secret: secret, Keys: keys, Platform: gh, RBAC: cfg.RBAC}
	outbox := o.Outbox
	if outbox == nil {
		outbox = events.NewOutbox(cfg.Events)
	}
	packages := o.Packages
	if packages == nil {
		packages = pkgindex.New()
	}
	var am *metrics.API
	if o.Metrics != nil {
		am = o.Metrics.API
	}
	gql, err := packageEngine(cfg, o.Pool, packages, am, log)
	if err != nil {
		return nil, err
	}
	ropts := restapi.Options{
		Pool: o.Pool, Queue: queue.New(o.Pool, nil).WithOutbox(outbox), Tasks: queue.NewTasks(o.Pool, nil), Logs: reader, Config: cfg,
		Metrics: o.Metrics, Log: log.With("component", "restapi"), Version: o.Version, Revision: o.Revision,
		BootTime: o.BootTime, Depot: o.Depot, KnownDomains: o.KnownDomains,
		Authenticator: chain, Authorizer: authz, Keys: keys, LiveLog: live,
		Packages: packages, PackageGraphQL: gql, Outbox: outbox,
		// Design choice: no Now. The handler uses its clock for the auth
		// deadline and the write deadline of the connection, both wall time.
	}
	rest := restapi.NewHandler(ropts)
	a := &API{Stores: stores, Reader: reader, Keys: keys, GitHub: gh, Service: rest.Service(), LiveLog: live,
		Packages: packages, Outbox: outbox}
	u, err := buildUI(uiParts{o: o, log: log, now: now, client: client, gh: gh, authz: authz, rest: rest,
		reader: reader, live: live})
	if err != nil {
		return nil, err
	}
	var uiHandler http.Handler
	if u != nil {
		// Spec 8.1: one Authenticator; the UI half reads only the
		// session cookie or the Gateway header.
		chain.UI = u.auth
		a.UIAuth, a.warm, uiHandler = u.auth, u.warm, u.handler
	}
	a.Handler = dispatch(rest, uiHandler)
	return a, nil
}

// CheckS3 is the start check of the s3 log store (Spec 3.5.2, Design
// choice: M3 Q-77): for the type s3 it writes and deletes the probe object.
// A refusal (for example NoSuchBucket or AccessDenied) stops the start with
// an error that names the bucket and never the keys. No answer, or an
// answer of 500 or more, after the tries of Probe logs a warning and the
// role starts: an S3 outage must not stop the EE API (Spec 7.10 has no log
// store readiness check).
func CheckS3(ctx context.Context, cfg config.LogStore, stores *logstore.Stores, log *slog.Logger) error {
	if cfg.Type != logstore.TypeS3 || stores.S3() == nil {
		return nil
	}
	err := stores.S3().Probe(ctx)
	if err == nil {
		return nil
	}
	if se, ok := errors.AsType[*logstore.S3Error](err); ok && se.Transient() {
		log.Warn("the s3 log store does not answer the start check or answers with an outage; the role starts and new uploads retry (Spec 3.5.2)",
			"error", err.Error())
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("the s3 log store refused the start check: %w", err)
}
