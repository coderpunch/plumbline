// Package restapi is the HTTP API of port 8080 of plumbline-api (Spec 7.1
// to 7.4): the EE REST common contract, the System API, the Jobs and
// Reporting operations, GET /metrics and the extension API. Milestone M1
// (Spec 13.4.3) has the minimal System API, row 19 and the job detail and
// cancel; M2 (Spec 13.4.4) the five depot operations; M3 (Spec 13.4.5) the
// other EE operations except the 5 package operations of M5, the worker
// queue API, the API key, audit, pools and post-run operations.
//
// The handler serves only these paths. The role wiring mounts the health
// endpoints of Spec 7.10 and the UI paths next to it.
package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/api"
	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/apikey"
	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// The HTTP server limits of the role plumbline-api (Spec 7.1 "HTTP server
// limits", ADR-030). The role wiring uses them for each listener of the
// role. The job API (port 8444, internal/jobapi) sets its own read
// deadline of 300 s on its upload routes.
const (
	ReadHeaderTimeout = 10 * time.Second
	ReadTimeout       = 60 * time.Second
	// WriteTimeout is none: the handler sets its write deadline.
	WriteTimeout = time.Duration(0)
	IdleTimeout  = 90 * time.Second
	// ResponseWriteDeadline is the deadline of the full response that the
	// handler sets through http.ResponseController.
	ResponseWriteDeadline = 30 * time.Second
	// AuthDeadline is the budget of the platform lookups of one request:
	// the authentication step and every authorization of the request
	// (Spec 8.2, Spec 8.4; list filters too) end their GitHub calls
	// AuthDeadline after the start of the request. A lookup that the budget
	// ends gives rbac-unavailable with Retry-After, as the timeout of one
	// call does (Spec 8.4 "GitHub map"). Design choice: M3 round 4
	// R4-FP-03. Each call has its own timeout of 10 s (rbac.CallTimeout),
	// but one request can chain many calls; 5 s below
	// ResponseWriteDeadline, the answer still reaches the client (Spec 7.1).
	AuthDeadline = ResponseWriteDeadline - 5*time.Second
	// LogWriteDeadline is the deadline of each write of a log download: the
	// handler moves it forward before each write; none runs before the first.
	LogWriteDeadline = 30 * time.Second
	// BodyLimit is the limit of each request body on port 8080 (1 MiB,
	// initial). A body above it gets 400 body-too-large.
	BodyLimit = apierr.DefaultBodyLimit
)

// NewServer returns the http.Server of port 8080 with the limits of Spec
// 7.1. The caller sets TLSConfig for the optional server TLS (Spec 11.8).
func NewServer(addr string, h http.Handler, errorLog *slog.Logger) *http.Server {
	s := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
	}
	if errorLog != nil {
		s.ErrorLog = slog.NewLogLogger(errorLog.Handler(), slog.LevelWarn)
	}
	return s
}

// HeaderEEVersion is sent only in ee mode on port 8080 (Spec 7.2 "Headers",
// EE-110). Its value is the Plumbline version (ADR-011).
const HeaderEEVersion = "Renovate-EE-Version"

// The values of the label listener of the HTTP metrics (Spec 10.4.7):
// port 8080 and the EE-206 HTTPS listener (Spec 11.8.2).
const (
	ListenerAPI   = "api"
	ListenerHTTPS = "https"
)

// listenerOf is the label listener of a request. The role serves this
// handler on port 8080 and on the HTTPS listener (Spec 11.8.1, Spec
// 11.8.2), and Instrument leaves the REST routes to this handler.
//
// Design choice: the HTTPS listener is the only TLS listener of the
// handler (port 8080 is plain HTTP), so a request with a TLS connection
// state is a request of the https listener.
func listenerOf(r *http.Request) string {
	if r.TLS != nil {
		return ListenerHTTPS
	}
	return ListenerAPI
}

// Metrics are the metric sets that the handler writes. Each field is
// optional.
type Metrics struct {
	Common *metrics.Common // plumbline_http_requests_total, plumbline_jobs_enqueued_total
	API    *metrics.API    // plumbline_auth_requests_total
	// Gatherer serves GET /metrics on port 8080 when
	// api.enablePrometheusMetrics is on (Spec 7.3.7).
	Gatherer prometheus.Gatherer
}

// Options are the parts of the handler.
type Options struct {
	Pool   *pgxpool.Pool // as plumbline_api
	Queue  queue.Queue   // queue.New(pool, nil)
	Tasks  queue.Tasks   // queue.NewTasks(pool, nil)
	Logs   *logstore.Reader
	Config *config.Config
	// Metrics is optional.
	Metrics *Metrics
	Log     *slog.Logger
	// Version is the Plumbline SemVer version of the header
	// Plumbline-Version (EE-110) and of Status.build.version.
	Version string
	// Revision is the commit of the build (Status.build.commit).
	Revision string
	// BootTime is the start time of the process (Status.bootTime). Zero
	// means the time of New.
	BootTime time.Time
	// Authenticator overrides the scheme of M1 (the server API secret of
	// Config.Secrets.APIServerSecret). In M3 the role wiring sets an
	// *auth.Chain with the API keys and the platform resolver (Spec 8.2).
	Authenticator auth.Authenticator
	// Authorizer overrides auth.StaticAuthorizer. In M3 the role wiring
	// always sets the rbac Authorizer: it uses platform scopes only with
	// rbac.enabled, and checks the identity of an allowlist platform token
	// for each System operation in both cases (Spec 8.2, Spec 8.4 "Caches").
	Authorizer auth.Authorizer
	// Keys is the api_key store of the key operations of Spec 7.4. Nil: the
	// key operations answer 500 internal (a wiring error); the chain then
	// refuses each plb_ value (M3 plan Section 2.6).
	Keys *apikey.Store
	// Now is the clock of the stale flags, isStale and the key expiry
	// (tests). Nil: time.Now.
	Now func() time.Time
	// Depot is the admin client of the depot-http replicas
	// (replicas.Client). The role wiring sets it when depot.http.enabled is
	// true (Spec 7.4).
	Depot DepotAdmin
	// KnownDomains is the set of the known trust domains of the depot-kv
	// purge (Spec 7.4). Nil: jobconfig.KnownDomainIDs(Config).
	KnownDomains map[string]struct{}
	// LiveLog serves the live log stream of streamJobLog (Spec 7.4). Nil:
	// the stream route answers 500 internal (a wiring error; M4 plan
	// Section 2.9).
	LiveLog *livelog.Streamer
	// Packages reads the package index of the package job triggers (Spec
	// 7.7). Nil: the package routes answer 500 internal (a wiring error;
	// M5 plan Section 2.5).
	Packages pkgindex.Store
	// PackageGraphQL is the GraphQL engine of the three GraphQL operations
	// (Spec 7.7). Nil: they answer 500 internal (a wiring error).
	PackageGraphQL pkgindex.GraphQL
	// Outbox writes the event queue.changed of the worker queue operations
	// (Spec 7.9). Nil writes none.
	Outbox *events.Outbox
}

// openAPIFile is the contract file api/plumbline-v1.yaml (Spec 7.4).
var openAPIFile = []byte(api.PlumblineV1)

// Handler is the http.Handler of the REST paths of port 8080.
type Handler struct {
	pool     *pgxpool.Pool
	queue    queue.Queue
	tasks    queue.Tasks
	logs     *logstore.Reader
	cfg      *config.Config
	mode     apierr.Mode
	authn    auth.Authenticator
	authz    auth.Authorizer
	metrics  Metrics
	log      *slog.Logger
	version  string
	revision string
	boot     time.Time
	priority func(r model.Reason, repoFullName string) int
	now      func() time.Time
	depot    DepotAdmin
	keys     *apikey.Store
	// knownDomains are the trust domains of the depot-kv purge (Spec 7.4).
	knownDomains map[string]struct{}
	// liveLog serves streamJobLog (Spec 7.4); nil answers 500 internal.
	liveLog *livelog.Streamer
	// packages, packageGQL and outbox are the parts of M5 (Options).
	packages   pkgindex.Store
	packageGQL pkgindex.GraphQL
	outbox     *events.Outbox
}

// New returns the handler of port 8080. Options.Config must be the loaded
// configuration of the role api: the start checks (CHK-04, ST-04) already
// refused a weak server secret. New checks the secret again; a line that
// fails the rules of Spec 8.2 turns the scheme off and logs an error.
func New(o Options) http.Handler { return NewHandler(o) }

// newHandler is New with the handler type (NewHandler).
func newHandler(o Options) *Handler {
	h := &Handler{
		pool: o.Pool, queue: o.Queue, tasks: o.Tasks, logs: o.Logs, cfg: o.Config,
		authn: o.Authenticator, authz: o.Authorizer, log: o.Log,
		version: o.Version, revision: o.Revision, boot: o.BootTime, now: time.Now,
		depot: o.Depot, knownDomains: o.KnownDomains, keys: o.Keys, liveLog: o.LiveLog,
		packages: o.Packages, packageGQL: o.PackageGraphQL, outbox: o.Outbox,
	}
	if o.Now != nil {
		h.now = o.Now
	}
	if h.log == nil {
		h.log = slog.Default()
	}
	if o.Metrics != nil {
		h.metrics = *o.Metrics
	}
	if h.cfg == nil {
		h.cfg = config.Defaults()
	}
	h.mode = apierr.ModeStrict
	if h.cfg.API.CompatMode == string(apierr.ModeEE) {
		h.mode = apierr.ModeEE
	}
	if h.boot.IsZero() {
		h.boot = time.Now()
	}
	if h.authn == nil {
		secret, err := auth.NewServerSecret(h.cfg.Secrets.APIServerSecret.Lines())
		if err != nil {
			h.log.Error("the server API secret fails the rules of Spec 8.2; the scheme is off", "error", err.Error())
			secret = nil
		}
		h.authn = auth.APIAuthenticator{Secret: secret}
	}
	if h.authz == nil {
		h.authz = auth.StaticAuthorizer{}
	}
	h.priority = priorityFunc(h.cfg, h.log)
	if h.knownDomains == nil {
		h.knownDomains = jobconfig.KnownDomainIDs(h.cfg)
	}
	return h
}

// priorityFunc is the effective priority of Spec 4.6 for a reason and a
// repository: the base of ADR-021 or limits.jobPriorities, plus the
// priorityOffset of the repository rule (Spec 4.3.2).
func priorityFunc(cfg *config.Config, log *slog.Logger) func(model.Reason, string) int {
	res, err := rules.NewResolver(cfg.RepositoryRules)
	if err != nil {
		// The start checks refuse bad rules; this keeps the base priority.
		log.Error("the repository rules do not compile; the API uses the base priorities", "error", err.Error())
		return func(r model.Reason, repo string) int { return rules.Priority(cfg, r, rules.OrgOf(repo), 0, false) }
	}
	return func(r model.Reason, repo string) int {
		return rules.Priority(cfg, r, rules.OrgOf(repo), res.Resolve(repo).PriorityOffset, false)
	}
}

// gate is the set of API switches that an operation needs (Spec 7.1 "API
// switches").
type gate uint8

const (
	gateNone      gate = iota // the OpenAPI file of the extension API
	gateMetrics               // getPrometheusMetrics: the metrics switch only
	gateSystem                // master, System
	gateJobs                  // master, Jobs
	gateExtension             // master, Extension
	gateReporting             // master, Reporting
	// gatePackages: the organization and repository package operations
	// (EE-135 to EE-137): master, Reporting, Packages (Spec 7.1).
	gatePackages
	// gateSystemPackages: the System package operations (EE-117, EE-118):
	// master, System, Reporting, Packages (Spec 7.1).
	gateSystemPackages
)

// String is the gate name of RouteInfo.Gate.
func (g gate) String() string {
	switch g {
	case gateMetrics:
		return "metrics"
	case gateSystem:
		return "system"
	case gateJobs:
		return "jobs"
	case gateExtension:
		return "extension"
	case gateReporting:
		return "reporting"
	case gatePackages:
		return "packages"
	case gateSystemPackages:
		return "system-packages"
	}
	return "none"
}

// open reports whether the switches of g are on.
func (h *Handler) open(g gate) bool {
	a := h.cfg.API
	switch g {
	case gateMetrics:
		return a.EnablePrometheusMetrics
	case gateSystem:
		return a.Enabled && a.EnableSystem
	case gateJobs:
		return a.Enabled && a.EnableJobs
	case gateExtension:
		return a.Enabled && a.EnableExtension
	case gateReporting:
		return a.Enabled && a.EnableReporting
	case gatePackages:
		return a.Enabled && a.EnableReporting && a.BetaPackagesEnabled
	case gateSystemPackages:
		return a.Enabled && a.EnableSystem && a.EnableReporting && a.BetaPackagesEnabled
	}
	return true
}

// call is one operation: the operation context (the route, the principal,
// the mode, the audit target and details, the contexts of the request and
// of the platform lookups) and, for a REST request, its HTTP parts (w, r,
// params). A call of the service layer (Service, Spec 8.1: "The UI and the
// REST handlers call the same service layer with the principal"; M4 Q-1)
// has no HTTP parts: svc is true, w and r are nil, and sctx is the context
// of the caller. The operation cores that both paths share use only the
// operation context; the REST handlers read the request and write the
// answer.
type call struct {
	w      http.ResponseWriter
	r      *http.Request
	rt     *route
	params []string // the escaped path parameters of the route
	p      *auth.Principal
	mode   apierr.Mode
	// svc marks a call of the service layer (M4 Q-1): no HTTP parts.
	svc bool
	// sctx is the context of a service call (the request context of the
	// UI handler); a REST call uses the context of r.
	sctx context.Context
	// next is the cursor of the next page that cutPage gave ("" on the last
	// page): a service call returns it in Page.Next; a REST call also has it
	// in the headers Link and x-next-cursor (Spec 7.2).
	next string
	// target is the audit target of the operation once the handler knows
	// it (Spec 8.3), for the rows denied and failed.
	target string
	// details are the catalogue keys of the action that the handler knows,
	// for the rows denied and failed (Spec 8.3; design choice M2 Q-68).
	details map[string]any
	// actx is the context of the platform lookups (authCtx).
	actx context.Context
	// start is the start of the request on the clock of the handler (the
	// start of the write deadline of ServeHTTP); zero for a service call.
	// The GraphQL time limit runs from it (Spec 7.7 "Time limit").
	start time.Time
}

func (c *call) ctx() context.Context {
	if c.sctx != nil {
		return c.sctx
	}
	return c.r.Context()
}

// op is the operation of c, "" for a service call without a REST
// operation (Service.Authorize, Service.OrgHolds).
func (c *call) op() string {
	if c.rt == nil {
		return ""
	}
	return c.rt.op
}

// requestID is the request ID of the log lines of c (Spec 7.2 "Errors",
// Spec 10.6 rule 6): the header Plumbline-Request-Id of the answer; for a
// service call, the request ID of the UI request that its context carries
// (WithRequestID), so the log lines of the shared cores have the error ID
// of the UI page (Spec 8.7 "Errors").
func (c *call) requestID() string {
	switch {
	case c.w != nil:
		return apierr.RequestID(c.w)
	case c.sctx != nil:
		return RequestIDFrom(c.sctx)
	}
	return ""
}

// requestIDKey is the context key of WithRequestID.
type requestIDKey struct{}

// WithRequestID returns ctx with the request ID of the UI request that
// makes service calls with it (Spec 7.2 "Errors": the log has the request
// ID). The UI handler sets the Plumbline-Request-Id of its response.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestIDFrom returns the request ID of WithRequestID, or "".
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// errAuthDeadline is the cause of the end of the lookup budget of a request
// (AuthDeadline).
var errAuthDeadline = errors.New("restapi: the platform lookups of the request used up their budget")

// lookupBudgetKey is the context key of the end of the lookup budget of a
// UI request (WithLookupBudget).
type lookupBudgetKey struct{}

// WithLookupBudget returns ctx with the lookup budget of a request that
// started at start: its platform lookups end at start + AuthDeadline, 5 s
// before the write deadline (Spec 8.4 "Caches"; Spec 7.1: the Web UI has
// the same rules). The Web UI sets it once for each request; the identity
// lookup of the session check (LookupContext) and each call of the
// service layer (Service.run) then share it. The deadline of ctx itself
// does not change, so the database calls of the request do not end with
// the budget.
//
// Design choice: the budget runs on the wall clock, as the deadline of a
// context must.
func WithLookupBudget(ctx context.Context, start time.Time) context.Context {
	return context.WithValue(ctx, lookupBudgetKey{}, start.Add(AuthDeadline))
}

// LookupContext returns the context of the platform lookups of the request
// of ctx (Spec 8.4 "Caches"): ctx with the end of the budget that
// WithLookupBudget put in ctx, or AuthDeadline from now without one (the
// earlier of the two), and the cause errAuthDeadline.
func LookupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	end := time.Now().Add(AuthDeadline)
	if b, ok := ctx.Value(lookupBudgetKey{}).(time.Time); ok && b.Before(end) {
		end = b
	}
	return context.WithDeadlineCause(ctx, end, errAuthDeadline)
}

// BudgetEnded reports whether lctx, the LookupContext of ctx, ended because
// the lookup budget of the request ended while ctx is still live: an error
// of a lookup on lctx is then no answer of the platform (Spec 8.4: a
// timeout gives rbac-unavailable with Retry-After), not a client that went
// away.
func BudgetEnded(ctx, lctx context.Context) bool {
	return ctx.Err() == nil && errors.Is(context.Cause(lctx), errAuthDeadline)
}

// authCtx is the context of the platform lookups of the request: the
// request context with the deadline AuthDeadline after its start
// (ServeHTTP). A call built without ServeHTTP uses the request context.
func (c *call) authCtx() context.Context {
	if c.actx != nil {
		return c.actx
	}
	return c.ctx()
}

// lookupErr maps the error of a platform lookup that the budget of the
// request ended to *auth.UnavailableError (Spec 8.4: a timeout gives
// rbac-unavailable with Retry-After; no cache keeps it, because the lookup
// returned an error). A decision (ErrForbidden, ErrUnauthenticated), an
// UnavailableError, and any error after the client went away stay as they
// are.
func (c *call) lookupErr(err error) error {
	if err == nil || c.actx == nil || !BudgetEnded(c.ctx(), c.actx) ||
		errors.Is(err, auth.ErrForbidden) || errors.Is(err, auth.ErrUnauthenticated) {
		return err
	}
	if _, ok := errors.AsType[*auth.UnavailableError](err); ok {
		return err
	}
	return &auth.UnavailableError{RetryAfter: auth.DefaultRetryAfter}
}

// route is one operation of Spec 7.3.1 or Spec 7.4.
type route struct {
	op       string // operationId, or the extension name
	method   string
	template string // the path template: the metric label route and the OpenAPI path
	gate     gate
	public   bool   // no authentication (getPrometheusMetrics, the OpenAPI file)
	system   bool   // Requirement{System: true}; else the handler authorizes
	ext      bool   // the extension API: always strict (Spec 7.2)
	stream   bool   // a log download: the write deadline moves before each write
	body     bool   // the handler reads the request body with readBody
	audit    string // the audit action of Spec 8.3, or ""
	match    func(escapedPath string) ([]string, bool)
	serve    func(h *Handler, c *call) error
	// target sets c.target from the path before the authorization of a
	// System route, so that a denied row, and a failed row of an error that
	// the handler finds before its own lookup, carry the target (Spec 8.3).
	// An org or repo target reads the stored name of the row.
	target func(h *Handler, c *call)
	// bodyTarget sets c.target from the request body for the denied row of
	// a System route whose target is in the body (Spec 8.3); see
	// targetFromBody.
	bodyTarget func(h *Handler, c *call, body []byte)
}

func exact(p string) func(string) ([]string, bool) {
	return func(s string) ([]string, bool) { return nil, s == p }
}

// The operation names of the extension API in the route table (Spec 7.4).
const (
	opOpenAPI   = "getPlumblineOpenAPI"
	opJobDetail = "getJobDetail"
	opCancelJob = "cancelJob"
	// The depot operations of M2 (Spec 7.4, ADR-036).
	opDepotStats   = "getDepotStats"
	opDepotPurge   = "purgeDepotHttp"
	opDepotKVPurge = "purgeDepotKv"
	opRollbackRC   = "rollbackRepoCache"
	opDeleteRC     = "deleteRepoCache"
	// The extension operations of M3 (Spec 7.4).
	opPostRun      = "getPostRunRepositoryInfo"
	opListPools    = "listPools"
	opListAPIKeys  = "listApiKeys"
	opCreateAPIKey = "createApiKey"
	opRevokeAPIKey = "revokeApiKey"
	opListAudit    = "listAuditLog"
	// The live log stream of M4 (Spec 7.4; M4 Q-41).
	opStreamJobLog = "streamJobLog"
)

// routes is the route table of M1 to M5. The order is the order of the
// match: the fixed paths /api/v1/orgs, /api/v1/orgs/-/libyears and
// /api/v1/orgs/-/rate-limit come before the paths with {org} (Spec 7.2 org
// rule 3), and getRepositoryStats is the last route of /api/v1/repos.
var routes = []*route{
	{op: "getPrometheusMetrics", method: http.MethodGet, template: "/metrics", gate: gateMetrics, public: true,
		match: exact("/metrics"), serve: (*Handler).getPrometheusMetrics},
	{op: "requestAppSync", method: http.MethodPost, template: "/system/v1/sync", gate: gateSystem, system: true,
		audit: "sync.request", match: exact("/system/v1/sync"), serve: (*Handler).requestAppSync},
	{op: "enqueueRepoJob", method: http.MethodPost, template: "/system/v1/jobs/add", gate: gateSystem, system: true,
		audit: "job.enqueue", body: true, match: exact("/system/v1/jobs/add"), bodyTarget: bodyTargetEnqueue,
		serve: (*Handler).enqueueRepoJob},
	{op: "getStatus", method: http.MethodGet, template: "/system/v1/status", gate: gateSystem, system: true,
		match: exact("/system/v1/status"), serve: (*Handler).getStatus},
	{op: "getTaskQueue", method: http.MethodGet, template: "/system/v1/tasks/queue", gate: gateSystem, system: true,
		match: exact("/system/v1/tasks/queue"), serve: (*Handler).getTaskQueue},
	{op: "getJobQueue", method: http.MethodGet, template: "/system/v1/jobs/queue", gate: gateSystem, system: true,
		match: exact("/system/v1/jobs/queue"), serve: (*Handler).getJobQueue},
	{op: "downloadJobLogs", method: http.MethodGet, template: "/system/v1/jobs/logs/{jobId}", gate: gateSystem,
		system: true, stream: true, match: matchJobLogs, serve: (*Handler).downloadJobLogs},
	{op: "enqueueRepoJobPublic", method: http.MethodPost, template: "/api/v1/repos/{orgRepo}/-/jobs/run",
		gate: gateJobs, body: true, match: matchRepoRoute("jobs/run"), serve: (*Handler).enqueueRepoJobPublic},
	// M3 System operations (Spec 7.3.1 rows 3 and 11 to 18, Spec 7.3.3).
	{op: "purgeFailedJobs", method: http.MethodPost, template: "/system/v1/jobs/purge", gate: gateSystem,
		system: true, audit: "jobs.purge", match: exact("/system/v1/jobs/purge"), serve: (*Handler).purgeFailedJobs},
	{op: "listWorkerQueues", method: http.MethodGet, template: "/system/v1/queues", gate: gateSystem, system: true,
		match: exact("/system/v1/queues"), serve: (*Handler).listWorkerQueues},
	{op: "createWorkerQueue", method: http.MethodPost, template: "/system/v1/queues", gate: gateSystem,
		system: true, body: true, audit: "queue.create", match: exact("/system/v1/queues"),
		bodyTarget: bodyTargetQueue, serve: (*Handler).createWorkerQueue},
	{op: "updateWorkerQueue", method: http.MethodPatch, template: "/system/v1/queues/{queueName}",
		gate: gateSystem, system: true, body: true, audit: "queue.update", match: matchSegment(queuesPrefix),
		target: targetQueue, serve: (*Handler).updateWorkerQueue},
	{op: "deleteWorkerQueue", method: http.MethodDelete, template: "/system/v1/queues/{queueName}",
		gate: gateSystem, system: true, audit: "queue.delete", match: matchSegment(queuesPrefix),
		target: targetQueue, serve: (*Handler).deleteWorkerQueue},
	{op: "assignOrgQueue", method: http.MethodPatch, template: "/system/v1/orgs/{org}/queue", gate: gateSystem,
		system: true, body: true, audit: "assignment.set", match: matchSuffix(systemOrgsPrefix, queueSuffix),
		target: targetOrg, serve: (*Handler).assignOrgQueue},
	{op: "clearOrgQueue", method: http.MethodDelete, template: "/system/v1/orgs/{org}/queue", gate: gateSystem,
		system: true, audit: "assignment.clear", match: matchSuffix(systemOrgsPrefix, queueSuffix),
		target: targetOrg, serve: (*Handler).clearOrgQueue},
	{op: "assignRepoQueue", method: http.MethodPatch, template: "/system/v1/repos/{orgRepo}/queue",
		gate: gateSystem, system: true, body: true, audit: "assignment.set",
		match: matchSuffix(systemReposPrefix, queueSuffix), target: targetRepo, serve: (*Handler).assignRepoQueue},
	{op: "clearRepoQueue", method: http.MethodDelete, template: "/system/v1/repos/{orgRepo}/queue",
		gate: gateSystem, system: true, audit: "assignment.clear", match: matchSuffix(systemReposPrefix, queueSuffix),
		target: targetRepo, serve: (*Handler).clearRepoQueue},
	// M5 System package operations (Spec 7.3.1 rows 5 and 6, Spec 7.7):
	// POST only; another method gets 405 with Allow: POST before the switch
	// check (Spec 7.7 "Transport and limits"; Design choice: M5 Q-25).
	{op: "systemPackagesGraphql", method: http.MethodPost, template: "/system/v1beta1/packages/graphql",
		gate: gateSystemPackages, system: true, body: true, match: exact(systemPackagesGraphQLPath),
		serve: (*Handler).systemPackagesGraphql},
	{op: "enqueueSystemPackageJobs", method: http.MethodPost,
		template: "/system/v1beta1/packages/{datasource}/{packageName}/jobs", gate: gateSystemPackages, system: true,
		audit: "package-jobs.enqueue", match: matchSystemPackageJobs, target: targetPackage,
		serve: (*Handler).enqueueSystemPackageJobs},
	// M3 Jobs operations (Spec 7.3.1 rows 20 and 21, Spec 7.3.4).
	{op: "downloadJobLogsPublic", method: http.MethodGet, template: "/api/v1/repos/{orgRepo}/-/jobs/{jobId}",
		gate: gateJobs, stream: true, match: matchRepoParam("jobs"), serve: (*Handler).downloadJobLogsPublic},
	{op: "getRepoJobs", method: http.MethodGet, template: "/api/v1/repos/{orgRepo}/-/jobs", gate: gateJobs,
		match: matchRepoRoute("jobs"), serve: (*Handler).getRepoJobs},
	// M3 Reporting operations (Spec 7.3.1 rows 22, 26 to 35, Spec 7.3.5).
	{op: "getOrgs", method: http.MethodGet, template: "/api/v1/orgs", gate: gateReporting,
		match: exact(orgsBase), serve: (*Handler).getOrgs},
	{op: "systemLibYears", method: http.MethodGet, template: "/api/v1/orgs/-/libyears", gate: gateReporting,
		match: exact(orgsPrefix + "-/libyears"), serve: (*Handler).systemLibYears},
	{op: "getOrgRateLimitSnapshots", method: http.MethodGet, template: "/api/v1/orgs/-/rate-limit",
		gate: gateReporting, match: exact(orgsPrefix + "-/rate-limit"), serve: (*Handler).getOrgRateLimitSnapshots},
	{op: "orgLibYears", method: http.MethodGet, template: "/api/v1/orgs/{org}/-/libyears", gate: gateReporting,
		match: matchOrgRoute("libyears"), serve: (*Handler).orgLibYears},
	{op: "getOrgRateLimitSnapshot", method: http.MethodGet, template: "/api/v1/orgs/{org}/-/rate-limit",
		gate: gateReporting, match: matchOrgRoute("rate-limit"), serve: (*Handler).getOrgRateLimitSnapshot},
	{op: "getOrgRepos", method: http.MethodGet, template: "/api/v1/orgs/{org}/-/repos", gate: gateReporting,
		match: matchOrgRoute("repos"), serve: (*Handler).getOrgRepos},
	{op: "getOrgStats", method: http.MethodGet, template: "/api/v1/orgs/{org}", gate: gateReporting,
		match: matchOrgStats, serve: (*Handler).getOrgStats},
	{op: "repoLibYears", method: http.MethodGet, template: "/api/v1/repos/{orgRepo}/-/libyears",
		gate: gateReporting, match: matchRepoRoute("libyears"), serve: (*Handler).repoLibYears},
	{op: "getPullRequests", method: http.MethodGet, template: "/api/v1/repos/{orgRepo}/-/pulls",
		gate: gateReporting, match: matchRepoRoute("pulls"), serve: (*Handler).getPullRequests},
	{op: "getRepositoryDashboard", method: http.MethodGet, template: "/api/v1/repos/{orgRepo}/-/dashboard",
		gate: gateReporting, match: matchRepoRoute("dashboard"), serve: (*Handler).getRepositoryDashboard},
	// M5 organization and repository package operations (Spec 7.3.1 rows
	// 23 to 25, Spec 7.7); the handler authorizes (org:write, repo:write).
	{op: "orgPackagesGraphql", method: http.MethodPost, template: "/api/v1beta1/orgs/{org}/-/packages/graphql",
		gate: gatePackages, body: true, match: matchOrgRouteAt(orgsBetaPrefix, "packages/graphql"),
		serve: (*Handler).orgPackagesGraphql},
	{op: "repoPackagesGraphql", method: http.MethodPost, template: "/api/v1beta1/repos/{orgRepo}/-/packages/graphql",
		gate: gatePackages, body: true, match: matchRepoRouteAt(repoBetaPrefix, "packages/graphql"),
		serve: (*Handler).repoPackagesGraphql},
	{op: "enqueueOrgPackageJobs", method: http.MethodPost,
		template: "/api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs", gate: gatePackages,
		match: matchOrgPackageJobs, serve: (*Handler).enqueueOrgPackageJobs},
	{op: "getRepositoryStats", method: http.MethodGet, template: "/api/v1/repos/{orgRepo}", gate: gateReporting,
		match: matchRepoStats, serve: (*Handler).getRepositoryStats},
	{op: opOpenAPI, method: http.MethodGet, template: "/plumbline/v1/openapi.yaml", gate: gateNone, public: true,
		ext: true, match: exact("/plumbline/v1/openapi.yaml"), serve: (*Handler).getOpenAPI},
	{op: opJobDetail, method: http.MethodGet, template: "/plumbline/v1/jobs/{jobId}", gate: gateExtension,
		ext: true, match: matchExtJob(""), serve: (*Handler).getJobDetail},
	{op: opCancelJob, method: http.MethodPost, template: "/plumbline/v1/jobs/{jobId}/cancel", gate: gateExtension,
		ext: true, match: matchExtJob("cancel"), serve: (*Handler).cancelJob},
	// Spec 7.4: the live log stream (M4): scoped, the write deadline moves
	// at each write.
	{op: opStreamJobLog, method: http.MethodGet, template: "/plumbline/v1/jobs/{jobId}/log/stream",
		gate: gateExtension, ext: true, stream: true, match: matchExtJob("log/stream"), serve: (*Handler).streamJobLog},
	// Spec 7.4: each depot operation needs system; the four that change
	// state write one audit row (Spec 8.3); the stats read writes none.
	{op: opDepotStats, method: http.MethodGet, template: "/plumbline/v1/depot/stats", gate: gateExtension,
		system: true, ext: true, match: exact("/plumbline/v1/depot/stats"), serve: (*Handler).getDepotStats},
	{op: opDepotPurge, method: http.MethodPost, template: "/plumbline/v1/depot/purge", gate: gateExtension,
		system: true, ext: true, body: true, audit: "depot.purge", match: exact("/plumbline/v1/depot/purge"),
		serve: (*Handler).purgeDepotHTTP},
	{op: opDepotKVPurge, method: http.MethodPost, template: "/plumbline/v1/depot/kv/purge", gate: gateExtension,
		system: true, ext: true, body: true, audit: "depot.kv-purge", match: exact("/plumbline/v1/depot/kv/purge"),
		serve: (*Handler).purgeDepotKv},
	{op: opRollbackRC, method: http.MethodPost, template: "/plumbline/v1/repos/{orgRepo}/-/repo-cache/rollback",
		gate: gateExtension, system: true, ext: true, audit: "repo-cache.rollback",
		match: matchExtRepoRoute("repo-cache/rollback"), serve: (*Handler).rollbackRepoCache},
	{op: opDeleteRC, method: http.MethodDelete, template: "/plumbline/v1/repos/{orgRepo}/-/repo-cache",
		gate: gateExtension, system: true, ext: true, audit: "repo-cache.delete",
		match: matchExtRepoRoute("repo-cache"), serve: (*Handler).deleteRepoCache},
	// M3 extension operations (Spec 7.4).
	{op: opPostRun, method: http.MethodGet, template: "/plumbline/v1/repos/{orgRepo}/-/post-run",
		gate: gateExtension, ext: true, match: matchExtRepoRoute("post-run"),
		serve: (*Handler).getPostRunRepositoryInfo},
	{op: opListPools, method: http.MethodGet, template: "/plumbline/v1/pools", gate: gateExtension, system: true,
		ext: true, match: exact("/plumbline/v1/pools"), serve: (*Handler).listPools},
	{op: opListAPIKeys, method: http.MethodGet, template: "/plumbline/v1/api-keys", gate: gateExtension,
		system: true, ext: true, match: exact(apiKeysBase), serve: (*Handler).listAPIKeys},
	{op: opCreateAPIKey, method: http.MethodPost, template: "/plumbline/v1/api-keys", gate: gateExtension,
		system: true, ext: true, body: true, audit: "api-key.create", match: exact(apiKeysBase),
		serve: (*Handler).createAPIKey},
	{op: opRevokeAPIKey, method: http.MethodDelete, template: "/plumbline/v1/api-keys/{id}", gate: gateExtension,
		system: true, ext: true, audit: "api-key.revoke", match: matchSegment(apiKeysBase + "/"),
		target: targetAPIKey, serve: (*Handler).revokeAPIKey},
	{op: opListAudit, method: http.MethodGet, template: "/plumbline/v1/audit", gate: gateExtension, system: true,
		ext: true, match: exact("/plumbline/v1/audit"), serve: (*Handler).listAuditLog},
}

// The target functions of the System routes whose path names the target
// (Spec 8.3: "Plumbline sets the target before it checks for the error, so
// failed and denied rows have the target"). A path error is the handler's
// to answer; the target then stays NULL.
func targetQueue(_ *Handler, c *call) { _, _ = queueNameParam(c) }

// targetOrg is the target org:<org> of assignOrgQueue and clearOrgQueue:
// the stored organization name when the row exists, else the spelling of
// the request (Spec 8.3).
func targetOrg(h *Handler, c *call) {
	if org, err := orgPath(c); err == nil {
		c.target = orgTarget(h.storedOrgName(c.ctx(), org), org)
	}
}

// targetRepo is the target repo:<org>/<repo> of assignRepoQueue and
// clearRepoQueue: the stored repo.full_name when the row exists, else the
// spelling of the request (Spec 8.3).
func targetRepo(h *Handler, c *call) {
	if full, err := repoPath(c); err == nil {
		c.target = repoTarget(h.storedRepoName(c.ctx(), full), full)
	}
}

// bodyTargetQueue is the target queue:<name> of a denied queue.create: the
// name of the body if it matches the queue name pattern (Spec 8.3).
func bodyTargetQueue(_ *Handler, c *call, body []byte) {
	var req CreateWorkerQueueRequest
	if apierr.DecodeStrictBytes(body, &req) == nil && req.Name != nil {
		c.target = queueTarget(*req.Name)
	}
}

// bodyTargetEnqueue is the target repo:<org>/<repo> of a denied
// job.enqueue: the stored name when the row exists, else the spelling of
// the body if a row can have it (Spec 8.3).
func bodyTargetEnqueue(h *Handler, c *call, body []byte) {
	var req AddJobRequest
	if apierr.DecodeStrictBytes(body, &req) == nil && req.Repository != nil && *req.Repository != "" {
		c.target = repoTarget(h.storedRepoName(c.ctx(), *req.Repository), *req.Repository)
	}
}

func targetAPIKey(_ *Handler, c *call) {
	if id, err := url.PathUnescape(c.params[0]); err == nil {
		c.target = apiKeyTarget(id)
	}
}

// RouteInfo describes one route of the table (Design choice: M3 Q-5): the
// conformance tests and UT-11 compare their lists with it.
type RouteInfo struct {
	Op       string // operationId, or the extension name of Spec 7.4
	Method   string
	Template string // the path template of the OpenAPI file
	Ext      bool   // the extension API (always strict, Spec 7.2)
	System   bool   // the route needs System before the handler (Spec 8.4)
	Gate     string // none, metrics, system, jobs, reporting or extension
}

// Routes returns the route table in match order.
func Routes() []RouteInfo {
	out := make([]RouteInfo, 0, len(routes))
	for _, rt := range routes {
		out = append(out, RouteInfo{Op: rt.op, Method: rt.method, Template: rt.template, Ext: rt.ext,
			System: rt.system, Gate: rt.gate.String()})
	}
	return out
}

// The fixed path parts of the M3 routes.
const (
	queuesPrefix      = "/system/v1/queues/"
	systemOrgsPrefix  = "/system/v1/orgs/"
	systemReposPrefix = "/system/v1/repos/"
	queueSuffix       = "/queue"
	orgsBase          = "/api/v1/orgs"
	orgsPrefix        = orgsBase + "/"
	apiKeysBase       = "/plumbline/v1/api-keys"
)

// matchSegment matches prefix followed by one non-empty escaped segment;
// the parameter is the escaped segment.
func matchSegment(prefix string) func(string) ([]string, bool) {
	return func(p string) ([]string, bool) {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok || rest == "" || strings.Contains(rest, "/") {
			return nil, false
		}
		return []string{rest}, true
	}
}

// matchSuffix matches prefix, then one or more characters, then suffix:
// /system/v1/orgs/{org}/queue and /system/v1/repos/{orgRepo}/queue, where
// the parameter is the text before the last segment queue (Spec 7.2 rule 4
// and the org table). The parameter is the escaped path; the handler splits
// it with SplitOrgQueue or SplitOrgRepoQueue after the authentication.
func matchSuffix(prefix, suffix string) func(string) ([]string, bool) {
	return func(p string) ([]string, bool) {
		if len(p) < len(prefix)+len(suffix) || !strings.HasPrefix(p, prefix) || !strings.HasSuffix(p, suffix) {
			return nil, false
		}
		return []string{p}, true
	}
}

// matchRepoParam matches /api/v1/repos/{orgRepo}/-/<tail>/{param} with one
// escaped segment as param. The parameters are the escaped path and the
// escaped segment. An empty segment, or an empty orgRepo, also matches, so
// that the handler of downloadJobLogsPublic (the only user) answers 400
// "Missing jobId or orgRepo path params" (Spec 7.3.4, OA:L843-L854).
func matchRepoParam(tail string) func(string) ([]string, bool) {
	return func(p string) ([]string, bool) {
		rest, ok := strings.CutPrefix(p, repoPrefix)
		if !ok {
			return nil, false
		}
		_, after, found := strings.Cut(rest, "/-/")
		if !found {
			return nil, false
		}
		param, ok := strings.CutPrefix(after, tail+"/")
		if !ok || strings.Contains(param, "/") {
			return nil, false
		}
		return []string{p, param}, true
	}
}

// matchRepoStats matches GET /api/v1/repos/{orgRepo}, where orgRepo is the
// rest of the path (Spec 7.2 rule 3). A path with /-/ belongs to another
// operation or to none, so it does not match.
func matchRepoStats(p string) ([]string, bool) {
	rest, ok := strings.CutPrefix(p, repoPrefix)
	if !ok || strings.Contains(rest, "/-/") {
		return nil, false
	}
	return []string{p}, true
}

// matchOrgRoute matches /api/v1/orgs/{org}/-/<tail>, where org is the text
// between /orgs/ and the first /-/ (Spec 7.2 org table). The fixed paths
// /api/v1/orgs/-/... have no text before a /-/, so they do not match. The
// parameter is the escaped path; the handler splits it with SplitOrg.
func matchOrgRoute(tail string) func(string) ([]string, bool) {
	return matchOrgRouteAt(orgsPrefix, tail)
}

// matchOrgRouteAt is matchOrgRoute for the org prefix prefix: /api/v1/orgs/
// or /api/v1beta1/orgs/ (Spec 7.2 org table).
func matchOrgRouteAt(prefix, tail string) func(string) ([]string, bool) {
	return func(p string) ([]string, bool) {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok {
			return nil, false
		}
		_, after, found := strings.Cut(rest, "/-/")
		if !found || after != tail {
			return nil, false
		}
		return []string{p}, true
	}
}

// matchOrgStats matches GET /api/v1/orgs/{org}, where org is the rest of
// the path after /orgs/ (Spec 7.2 org table). A path with /-/, or a path
// of the fixed form /api/v1/orgs/-/..., does not match.
func matchOrgStats(p string) ([]string, bool) {
	rest, ok := strings.CutPrefix(p, orgsPrefix)
	if !ok || strings.Contains(rest, "/-/") || strings.HasPrefix(rest, "-/") {
		return nil, false
	}
	return []string{p}, true
}

// matchJobLogs matches /system/v1/jobs/logs/{jobId}. The path without the
// segment, or with an empty one, also matches, so that the handler answers
// 400 "No jobId specified in the path" (OA:L388-L398).
func matchJobLogs(p string) ([]string, bool) {
	const base = "/system/v1/jobs/logs"
	if p == base {
		return []string{""}, true
	}
	rest, ok := strings.CutPrefix(p, base+"/")
	if !ok || strings.Contains(rest, "/") {
		return nil, false
	}
	return []string{rest}, true
}

// matchRepoRoute matches /api/v1/repos/{orgRepo}/-/<tail>. The parameter is
// the escaped path after /api/v1/repos/; the handler splits it with
// SplitOrgRepo, so that a bad orgRepo gets its 400 after the switch and the
// authentication steps (Spec 8.1 order of the checks).
func matchRepoRoute(tail string) func(string) ([]string, bool) {
	return matchRepoRouteAt(repoPrefix, tail)
}

// matchRepoRouteAt is matchRepoRoute for the repository prefix prefix:
// /api/v1/repos/ or /api/v1beta1/repos/ (Spec 7.2 rule 2). The handler
// splits the parameter with SplitOrgRepo(param, prefix).
func matchRepoRouteAt(prefix, tail string) func(string) ([]string, bool) {
	return func(p string) ([]string, bool) {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok {
			return nil, false
		}
		_, after, found := strings.Cut(rest, "/-/")
		if !found || after != tail {
			return nil, false
		}
		return []string{p}, true
	}
}

const repoPrefix = "/api/v1/repos/"

// The fixed path parts of the M5 package routes (Spec 7.3.1 rows 5, 6, 23
// to 25).
const (
	systemPackagesGraphQLPath = "/system/v1beta1/packages/graphql"
	systemPackagesPrefix      = "/system/v1beta1/packages/"
	orgsBetaPrefix            = "/api/v1beta1/orgs/"
	repoBetaPrefix            = "/api/v1beta1/repos/"
	packageJobsSuffix         = "jobs"
)

// matchSystemPackageJobs matches
// /system/v1beta1/packages/{datasource}/{packageName}/jobs: three segments
// after the prefix, the last one jobs. The parameters are the escaped
// datasource and packageName segments. An empty segment also matches, so
// that the handler answers 400 (Spec 7.7 "Package job trigger" step 1). A
// datasource graphql is a datasource: the GraphQL path has one segment.
func matchSystemPackageJobs(p string) ([]string, bool) {
	rest, ok := strings.CutPrefix(p, systemPackagesPrefix)
	if !ok {
		return nil, false
	}
	segs := strings.Split(rest, "/")
	if len(segs) != 3 || segs[2] != packageJobsSuffix {
		return nil, false
	}
	return segs[:2], true
}

// matchOrgPackageJobs matches
// /api/v1beta1/orgs/{org}/-/packages/{datasource}/{packageName}/jobs, where
// org is the text between /orgs/ and the first /-/ (Spec 7.2 org table).
// The parameters are the escaped path (the handler splits the org with
// SplitOrg(param, orgsBetaPrefix, false)) and the escaped datasource and
// packageName segments; an empty segment also matches (handler 400).
func matchOrgPackageJobs(p string) ([]string, bool) {
	rest, ok := strings.CutPrefix(p, orgsBetaPrefix)
	if !ok {
		return nil, false
	}
	_, after, found := strings.Cut(rest, "/-/")
	if !found {
		return nil, false
	}
	segs := strings.Split(after, "/")
	if len(segs) != 4 || segs[0] != "packages" || segs[3] != packageJobsSuffix {
		return nil, false
	}
	return []string{p, segs[1], segs[2]}, true
}

// decodePackageSegment decodes one escaped path segment one time (Spec 7.2 rule 1:
// %40angular%2Fcore becomes @angular/core). A segment that does not decode,
// an empty value and a value that is not text (isText) get 400
// invalid-parameter (Spec 7.7 "Package job trigger" step 1).
func decodePackageSegment(escaped, name string) (string, error) {
	d, err := url.PathUnescape(escaped)
	if err != nil || d == "" || !isText(d) {
		return "", apierr.New(apierr.CodeInvalidParameter, "the path parameter "+name+" is empty or not valid")
	}
	return d, nil
}

// packageTarget is the audit target package:<datasource>/<packageName> of
// package-jobs.enqueue (Spec 8.3).
func packageTarget(datasource, packageName string) string {
	return "package:" + datasource + "/" + packageName
}

// targetPackage sets the target of enqueueSystemPackageJobs from the path
// before the authorization: the decoded values, or NULL for a path that
// does not decode (Spec 8.3).
func targetPackage(_ *Handler, c *call) {
	ds, err := decodePackageSegment(c.params[0], "datasource")
	if err != nil {
		return
	}
	pn, err := decodePackageSegment(c.params[1], "packageName")
	if err != nil {
		return
	}
	c.target = packageTarget(ds, pn)
}

// matchExtJob matches /plumbline/v1/jobs/{jobId} (tail "") and
// /plumbline/v1/jobs/{jobId}/<tail>, where tail has one or more segments
// (cancel, log/stream). The parameter is the escaped jobId segment.
func matchExtJob(tail string) func(string) ([]string, bool) {
	var want []string
	if tail != "" {
		want = strings.Split(tail, "/")
	}
	return func(p string) ([]string, bool) {
		rest, ok := strings.CutPrefix(p, "/plumbline/v1/jobs/")
		if !ok {
			return nil, false
		}
		segs := strings.Split(rest, "/")
		if len(segs) != 1+len(want) || segs[0] == "" || !slices.Equal(segs[1:], want) {
			return nil, false
		}
		return segs[:1], true
	}
}

// find returns the route of the path and method. A path that a route
// matches with another method gives the allowed methods.
func find(path, method string) (*route, []string, []string) {
	var allow []string
	for _, rt := range routes {
		params, ok := rt.match(path)
		if !ok {
			continue
		}
		if rt.method == method || (method == http.MethodHead && rt.method == http.MethodGet) {
			return rt, params, nil
		}
		if !slices.Contains(allow, rt.method) {
			allow = append(allow, rt.method)
		}
	}
	return nil, nil, allow
}

// ServeHTTP implements http.Handler: the order of the checks of Spec 8.1 is
// route, API switch, authentication, authorization, handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := h.now()
	sw := &statusWriter{ResponseWriter: w}
	path := r.URL.EscapedPath()
	hd := sw.Header()
	// The listener sets the request ID of every response (server.Headers,
	// Spec 7.2 "Headers"); the log line reuses it.
	reqID := hd.Get(apierr.HeaderRequestID)
	if reqID == "" {
		reqID = uuid.NewString()
	}
	hd.Set(apierr.HeaderRequestID, reqID)
	if h.version != "" {
		hd.Set(apierr.HeaderVersion, h.version)
	}
	if isRESTPath(path) {
		hd.Set("Cache-Control", "no-store")
	}

	rt, params, allow := find(path, r.Method)
	mode := h.mode
	if (rt != nil && rt.ext) || strings.HasPrefix(path, "/plumbline/") {
		mode = apierr.ModeStrict
	}
	if mode == apierr.ModeEE && h.version != "" && eePath(path) {
		hd.Set(HeaderEEVersion, h.version)
	}
	label := "other"
	if rt != nil {
		label = rt.template
	}
	c := &call{w: sw, r: r, rt: rt, params: params, mode: mode, start: start}
	defer func() {
		h.observe(listenerOf(r), label, metrics.MethodLabel(r.Method), sw.code(), start)
		if h.cfg.Server.RequestLogger {
			// Spec 10.6 rule 3: the one debug line of the request. The
			// listener middleware writes no line for these paths
			// (server.RouteSkip), so the line has the route template and
			// the principal kind that only this handler knows.
			h.log.Debug("http request", "request_id", reqID, "method", r.Method, "route", label,
				"status", sw.code(), "duration_ms", h.now().Sub(start).Milliseconds(), "caller", callerKind(c.p))
		}
	}()

	switch {
	case rt == nil && len(allow) > 0:
		hd.Set("Allow", strings.Join(allow, ", "))
		writePlain(sw, r, http.StatusMethodNotAllowed, "the method "+r.Method+" is not allowed on this path")
		return
	case rt == nil:
		writePlain(sw, r, http.StatusNotFound, "no operation has this path")
		return
	}

	if !h.open(rt.gate) {
		if rt.gate == gateMetrics {
			writeHTML404(sw)
			return
		}
		apierr.Write(sw, r, mode, apierr.New(apierr.CodeAPIDisabled, "the API switch of the operation "+rt.op+" is off"))
		return
	}

	rc := http.NewResponseController(sw)
	if !rt.stream {
		_ = rc.SetWriteDeadline(start.Add(ResponseWriteDeadline))
	}

	// Spec 8.4, Spec 7.1 (M3 round 4 R4-FP-03): one budget for the platform
	// lookups of the request.
	actx, cancel := context.WithDeadlineCause(r.Context(), start.Add(AuthDeadline), errAuthDeadline)
	defer cancel()
	c.actx = actx

	if !rt.public {
		// An API key check reads the database, not the platform: it keeps
		// the request context, so a slow database stays a fault (500).
		lctx := actx
		if strings.HasPrefix(auth.Credential(r.Header.Get("Authorization")), auth.KeyPrefix) {
			lctx = r.Context()
		}
		p, err := h.authn.AuthenticateAPI(lctx, r)
		if lctx == actx {
			err = c.lookupErr(err)
		}
		if ue, ok := errors.AsType[*auth.UnavailableError](err); ok {
			// Spec 8.4 and Spec 7.2: the identity lookup of a platform
			// token did not get an answer; no cache keeps the result.
			// Design choice: M3 Q-17 (also on the System operations).
			apierr.Write(sw, r, mode, rbacUnavailable(mode, ue))
			return
		}
		if err != nil && !errors.Is(err, auth.ErrUnauthenticated) {
			// Spec 7.2: an internal fault of the check (for example a
			// database that is not reachable) gives 500 internal; the full
			// error and the request ID go to the log (Spec 10.6 rule 6).
			// It is not an invalid credential (Spec 8.1).
			apierr.WriteInternal(sw, r, h.log, fmt.Errorf("authentication: %w", err))
			return
		}
		if err != nil || p == nil {
			h.countAuth(r, "invalid")
			apierr.WriteUnauthorized(sw)
			return
		}
		c.p = p
		if !rt.system && h.platformTokenRefused(c, false) {
			// Spec 8.4, M3 critic addition C-6: with rbac.enabled false a
			// platform token gets 403 on each scoped row of /plumbline/v1.
			// The check runs in the authorization step, before the handler
			// reads the job or the repository, so the answer does not depend
			// on whether the job or the repository exists (Spec 8.1 order).
			h.countAuthResult(p.Kind, "denied")
			h.fail(c, errForbidden{})
			return
		}
		if rt.system {
			if rt.target != nil {
				rt.target(h, c)
			}
			if err := h.authorize(c, auth.Requirement{System: true}); err != nil {
				if _, denied := err.(errForbidden); denied && rt.bodyTarget != nil {
					h.targetFromBody(w, c)
				}
				h.fail(c, err)
				return
			}
		}
	}

	if err := limitBody(w, rt, r); err != nil {
		h.fail(c, err)
		return
	}

	if err := rt.serve(h, c); err != nil {
		h.fail(c, err)
	}
}

// targetFromBody sets the audit target of the denied row of a System route
// whose target is in the request body: queue.create and job.enqueue (Spec
// 8.3: "Plumbline sets the target before it checks for the error, so
// failed and denied rows have the target"; M3 round 3 SW3-02).
//
// Design choice: the body is read only for the denied row, after the
// authorization refused the request, and with the limit of Spec 7.1. A
// body above the limit, or one that does not decode, gives target NULL;
// the answer stays 403 in each case, and the operation does not run.
func (h *Handler) targetFromBody(w http.ResponseWriter, c *call) {
	if c.r.ContentLength > BodyLimit {
		return
	}
	c.r.Body = http.MaxBytesReader(w, c.r.Body, BodyLimit)
	body, err := readBody(c.r)
	if err != nil {
		return
	}
	c.rt.bodyTarget(h, c, body)
}

// limitBody applies the body limit of Spec 7.1 ("HTTP server limits":
// all request bodies on port 8080) to the request of rt before the
// operation runs. A Content-Length above BodyLimit is refused at once. The
// body of each route reads through http.MaxBytesReader. A route that takes
// no body reads it here (up to BodyLimit+1 bytes), so that a chunked body
// above the limit is also refused before the operation runs.
//
// Design choice: the check runs after the authentication and the
// authorization step of ServeHTTP and before the handler. A handler that
// authorizes for the repository of the job (Spec 8.4) does that after its
// own checks of the path and the body, as for a bad jobId.
func limitBody(w http.ResponseWriter, rt *route, r *http.Request) error {
	if r.ContentLength > BodyLimit {
		return errBodyTooLarge()
	}
	r.Body = http.MaxBytesReader(w, r.Body, BodyLimit)
	if rt.body {
		return nil
	}
	_, err := readBody(r)
	return err
}

// CallerNone is the kind of caller of a request without a valid credential
// in the request log line (Spec 10.6 rule 3).
const CallerNone = "none"

// callerKind is the kind of caller of the request log line: the
// Principal.Kind (Spec 8.1), or CallerNone.
func callerKind(p *auth.Principal) string {
	if p == nil {
		return CallerNone
	}
	return p.Kind
}

// eePath reports the paths whose answers carry Renovate-EE-Version in ee
// mode: the EE REST API under /api/ and /system/ (Spec 7.2 "Headers").
// /metrics and the extension API do not carry it.
func eePath(p string) bool {
	return strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/system/")
}

// isRESTPath reports the paths with Cache-Control: no-store (Spec 7.2).
func isRESTPath(p string) bool {
	for _, pre := range []string{"/api/", "/system/", "/plumbline/"} {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// errForbidden is the 403 answer (Spec 7.2, EE-106). It has no machine
// code in the table of Spec 7.2.
type errForbidden struct{}

func (errForbidden) Error() string { return "forbidden" }

// authorize checks the requirement of an operation for the principal of c.
// The answer of the Authorizer maps like this (Spec 8.1, Spec 8.4; Design
// choice: M3 Q-4): auth.ErrForbidden gives 403; *auth.UnavailableError
// gives rbac-unavailable (503 strict, 500 ee, always 503 on the extension
// API because c.mode is strict there, Spec 7.2); any other error gives
// 500 internal.
//
// Spec 8.4 "Platform tokens can call only the scoped rows, with RBAC on":
// a platform token gets 403 on each System row of /plumbline/v1, also for
// an allowlist user with System, and on each scoped row of /plumbline/v1
// when rbac.enabled is false (M3 critic addition C-6).
func (h *Handler) authorize(c *call, req auth.Requirement) error {
	if h.platformTokenRefused(c, req.System) {
		h.countCall(c, "denied")
		return errForbidden{}
	}
	err := c.lookupErr(h.authz.Check(c.authCtx(), c.p, req))
	if err == nil {
		h.countCall(c, "ok")
		return nil
	}
	if ue, ok := errors.AsType[*auth.UnavailableError](err); ok {
		return errUndecided{rbacUnavailable(c.mode, ue), ue}
	}
	if errors.Is(err, auth.ErrForbidden) {
		h.countCall(c, "denied")
		return errForbidden{}
	}
	if errors.Is(err, auth.ErrUnauthenticated) {
		// Spec 8.1, Spec 8.4 "Caches": the platform refused the token at
		// a scope refresh; the request gets 401 without a body.
		h.countCall(c, "invalid")
		return errUnauthenticated{}
	}
	return fmt.Errorf("authorization of %s: %w", c.op(), err)
}

// platformTokenRefused is the rule of Spec 8.4 "Platform tokens can call
// only the scoped rows, with RBAC on" (M3 critic addition C-6): a platform
// token gets 403 on a route of /plumbline/v1 when the requirement is System,
// and on each route of /plumbline/v1 when rbac.enabled is false.
func (h *Handler) platformTokenRefused(c *call, system bool) bool {
	return c.p != nil && c.p.Kind == auth.KindPlatformToken && c.rt != nil && c.rt.ext &&
		(system || !h.cfg.RBAC.Enabled)
}

// errUndecided is the rbac-unavailable answer of the authorization step:
// the platform did not answer the lookup (Spec 8.4), so the authorization
// did not decide and the action did not start. It writes no audit row.
//
// Spec 8.3 "Audit catalogue": an rbac-unavailable answer writes no audit
// row. Spec 8.3 writes failed for "the action started and gave an error"
// and denied for a 403; neither holds here. The same outage at
// the authentication step (an identity lookup without an answer) writes no
// row either, so the audit log does not depend on the age of the identity
// cache (M3 round 2 F-5).
type errUndecided struct {
	e  *apierr.Error
	ue *auth.UnavailableError // the answer of the lookup, for the service layer
}

func (u errUndecided) Error() string { return u.e.Error() }
func (u errUndecided) Unwrap() error { return u.e }

// errUnauthenticated is the 401 answer of a token that the platform
// refused after the authentication step (Spec 8.1). It writes no audit row:
// the request has no valid principal.
type errUnauthenticated struct{}

func (errUnauthenticated) Error() string { return "unauthenticated" }

// MessageRBACUnavailable is the message of rbac-unavailable in strict mode
// (Spec 7.2). The ee mode has the one 500 body (message "internal error").
const MessageRBACUnavailable = "the platform does not answer the permission lookup; retry later"

// rbacUnavailable is the answer of Spec 7.2 for rbac-unavailable: 503 in
// strict mode, 500 in ee mode with reason Internal Server Error and message
// "internal error", Retry-After in both modes (Design choice: M3 Q-18).
func rbacUnavailable(mode apierr.Mode, ue *auth.UnavailableError) *apierr.Error {
	msg := MessageRBACUnavailable
	if mode == apierr.ModeEE {
		msg = apierr.MessageInternal
	}
	return &apierr.Error{Code: apierr.CodeRBACUnavailable, Message: msg, RetryAfter: ue.RetryAfterSeconds()}
}

// fail writes the answer of a refused or failed operation and its audit
// row (Spec 8.3: denied for a 403 of a System operation of the catalogue,
// failed for an action that started and gave an error). A 401 and an
// authorization that did not decide (errUndecided) write no row.
func (h *Handler) fail(c *call, err error) {
	h.auditFailure(c, err)
	switch err.(type) {
	case errUnauthenticated:
		apierr.WriteUnauthorized(c.w)
	case errForbidden:
		writePlain(c.w, c.r, http.StatusForbidden, "the credential does not have the scope of this operation")
	default:
		apierr.WriteError(c.w, c.r, c.mode, h.log, err)
	}
}

// auditFailure writes the audit row of a refused or failed operation (Spec
// 8.3): denied for a 403, failed with the code of the answer for an error
// of an action that started; none for a 401 and for an authorization that
// did not decide (errUndecided). fail and the service layer share it, so
// the UI writes the rows of the REST operation (Spec 8.1, M4 Q-1).
func (h *Handler) auditFailure(c *call, err error) {
	if _, ok := err.(errUnauthenticated); ok {
		return
	}
	if _, ok := err.(errForbidden); ok {
		h.auditOutside(c, auditDenied, "")
		return
	}
	if _, ok := errors.AsType[errUndecided](err); ok {
		return
	}
	code := apierr.CodeInternal
	if e, ok := asAPIError(err); ok {
		code = e.Code
	}
	h.auditOutside(c, auditFailed, code)
}

// writeJSON writes v as the JSON body of an answer with status. A value
// that json.Marshal refuses (for example a float64 that is not finite) is
// an internal fault: 500 internal, and the error and the request ID go to
// the log (Spec 7.2, Spec 10.6 rule 6; M3 round 4 R4-FP-02). apierr.WriteJSON
// alone would answer 500 without a log line.
func (h *Handler) writeJSON(c *call, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		apierr.WriteInternal(c.w, c.r, h.log, fmt.Errorf("encode the answer of %s: %w", c.op(), err))
		return
	}
	// json.Marshal of a RawMessage only checks and compacts the bytes, with
	// the same HTML escape as the first encode.
	apierr.WriteJSON(c.w, status, json.RawMessage(body))
}

// writePlain writes an ErrorResponse without a machine code: the 403 of
// Spec 7.2 and the answers to a path or a method that no operation has.
//
// Design choice: Spec 7.2 has no code for 403, an unknown path or a method
// that a path does not take (405); these bodies have no plumblineCode.
func writePlain(w http.ResponseWriter, r *http.Request, status int, msg string) {
	apierr.WriteJSON(w, status, apierr.ErrorResponse{Reason: http.StatusText(status), Message: msg, URL: apierr.RequestURL(r)})
}

// writeHTML404 is the answer of GET /metrics with the switch off: 404 with
// text/html, as OA states (Spec 7.1, OA:L77-L84).
func writeHTML404(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte("<!DOCTYPE html><html><body><p>Not Found</p></body></html>\n"))
}

// observe writes plumbline_http_requests_total and the duration histogram.
func (h *Handler) observe(listener, route, method string, code int, start time.Time) {
	if h.metrics.Common == nil {
		return
	}
	h.metrics.Common.HTTPRequests.WithLabelValues(listener, route, method, strconv.Itoa(code)).Inc()
	h.metrics.Common.HTTPRequestDuration.WithLabelValues(listener, route, method).Observe(h.now().Sub(start).Seconds())
}

// countAuth writes plumbline_auth_requests_total for a credential that the
// authentication refused. A request without an Authorization header counts
// nothing. A valid credential counts ok or denied in the authorization step.
func (h *Handler) countAuth(r *http.Request, result string) {
	v := r.Header.Get("Authorization")
	if v == "" {
		return
	}
	h.countAuthResult(credentialScheme(auth.Credential(v)), result)
}

// gitHubTokenPrefixes are the prefixes of the GitHub token forms.
var gitHubTokenPrefixes = []string{"ghp_", "github_pat_", "gho_", "ghu_", auth.ServerToServerPrefix, "ghr_"}

// credentialScheme is the scheme label of a refused credential by its
// form: plb_ is api-key, a GitHub token prefix is platform-token, any
// other value is server-secret.
//
// Design choice: a refused value has no principal, so its form is the only
// hint of the scheme; a value without a known prefix counts as a server
// secret, the scheme of M1.
func credentialScheme(v string) string {
	if strings.HasPrefix(v, auth.KeyPrefix) {
		return auth.KindAPIKey
	}
	for _, p := range gitHubTokenPrefixes {
		if strings.HasPrefix(v, p) {
			return auth.KindPlatformToken
		}
	}
	return auth.KindServerSecret
}

// countCall writes plumbline_auth_requests_total for the authorization
// step of c: ok or denied with the kind of the principal, invalid for a
// token that the platform refused at a scope refresh (with the scheme of
// the Authorization header). A service call counts nothing.
//
// Design choice: M4 Q-1: the uiauth middleware counts each UI request once
// with scheme ui-session (Spec 10.4.2); a count here would add a second
// result for one UI request.
func (h *Handler) countCall(c *call, result string) {
	switch {
	case c.svc:
	case result == "invalid":
		h.countAuth(c.r, result)
	case c.p != nil:
		h.countAuthResult(c.p.Kind, result)
	}
}

func (h *Handler) countAuthResult(scheme, result string) {
	if h.metrics.API != nil {
		h.metrics.API.AuthRequests.WithLabelValues(scheme, result).Inc()
	}
}

// statusWriter records the status for the metrics. Unwrap keeps
// http.ResponseController working on the underlying writer.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusWriter) code() int {
	if s.status == 0 {
		return http.StatusOK
	}
	return s.status
}

// inTx runs fn in one read-write transaction of the pool.
func (h *Handler) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, h.pool, fn)
}

// readTx runs fn in one read-only REPEATABLE READ transaction, so that the
// reads of one answer see one snapshot.
func (h *Handler) readTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, h.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}
