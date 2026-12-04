// Package restapi is the HTTP API of port 8080 of plumbline-api for
// milestone M1 (Spec 7.1 to 7.4, Spec 13.4.3): the EE REST common contract,
// the server API secret, the minimal System API (status, sync, job add, the
// job and task queues, the job logs), the enqueue of one repository by path
// (row 19 of Spec 7.3.1, S in M1), GET /metrics, the extension
// operations of M1 (the OpenAPI file, the job detail and the cancel) and the
// five depot operations of M2 (Spec 7.4 "Depot administration", Spec
// 13.4.4).
//
// The handler serves only these paths. The role wiring mounts the health
// endpoints of Spec 7.10 and the UI paths next to it.
package restapi

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/api"
	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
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
	// Config.Secrets.APIServerSecret). It is the seam of the API keys and
	// the platform RBAC of M3.
	Authenticator auth.Authenticator
	// Authorizer overrides auth.StaticAuthorizer.
	Authorizer auth.Authorizer
	// Depot is the admin client of the depot-http replicas
	// (replicas.Client). The role wiring sets it when depot.http.enabled is
	// true (Spec 7.4).
	Depot DepotAdmin
	// KnownDomains is the set of the known trust domains of the depot-kv
	// purge (Spec 7.4). Nil: jobconfig.KnownDomainIDs(Config).
	KnownDomains map[string]struct{}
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
	// knownDomains are the trust domains of the depot-kv purge (Spec 7.4).
	knownDomains map[string]struct{}
}

// New returns the handler of port 8080. Options.Config must be the loaded
// configuration of the role api: the start checks (CHK-04, ST-04) already
// refused a weak server secret. New checks the secret again; a line that
// fails the rules of Spec 8.2 turns the scheme off and logs an error.
func New(o Options) http.Handler {
	h := &Handler{
		pool: o.Pool, queue: o.Queue, tasks: o.Tasks, logs: o.Logs, cfg: o.Config,
		authn: o.Authenticator, authz: o.Authorizer, log: o.Log,
		version: o.Version, revision: o.Revision, boot: o.BootTime, now: time.Now,
		depot: o.Depot, knownDomains: o.KnownDomains,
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
		return func(r model.Reason, _ string) int { return rules.Priority(cfg, r, 0, false) }
	}
	return func(r model.Reason, repo string) int {
		return rules.Priority(cfg, r, res.Resolve(repo).PriorityOffset, false)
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
)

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
	}
	return true
}

// call is one request after the route step.
type call struct {
	w      http.ResponseWriter
	r      *http.Request
	rt     *route
	params []string // the escaped path parameters of the route
	p      *auth.Principal
	mode   apierr.Mode
	// target is the audit target of the operation once the handler knows
	// it (Spec 8.3), for the rows denied and failed.
	target string
	// details are the catalogue keys of the action that the handler knows,
	// for the rows denied and failed (Spec 8.3; design choice M2 Q-68).
	details map[string]any
}

func (c *call) ctx() context.Context { return c.r.Context() }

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
)

// routes is the route table of M1 and M2. The order is the order of the
// match.
var routes = []*route{
	{op: "getPrometheusMetrics", method: http.MethodGet, template: "/metrics", gate: gateMetrics, public: true,
		match: exact("/metrics"), serve: (*Handler).getPrometheusMetrics},
	{op: "requestAppSync", method: http.MethodPost, template: "/system/v1/sync", gate: gateSystem, system: true,
		audit: "sync.request", match: exact("/system/v1/sync"), serve: (*Handler).requestAppSync},
	{op: "enqueueRepoJob", method: http.MethodPost, template: "/system/v1/jobs/add", gate: gateSystem, system: true,
		audit: "job.enqueue", body: true, match: exact("/system/v1/jobs/add"), serve: (*Handler).enqueueRepoJob},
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
	{op: opOpenAPI, method: http.MethodGet, template: "/plumbline/v1/openapi.yaml", gate: gateNone, public: true,
		ext: true, match: exact("/plumbline/v1/openapi.yaml"), serve: (*Handler).getOpenAPI},
	{op: opJobDetail, method: http.MethodGet, template: "/plumbline/v1/jobs/{jobId}", gate: gateExtension,
		ext: true, match: matchExtJob(""), serve: (*Handler).getJobDetail},
	{op: opCancelJob, method: http.MethodPost, template: "/plumbline/v1/jobs/{jobId}/cancel", gate: gateExtension,
		ext: true, match: matchExtJob("cancel"), serve: (*Handler).cancelJob},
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
	return func(p string) ([]string, bool) {
		rest, ok := strings.CutPrefix(p, repoPrefix)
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

// matchExtJob matches /plumbline/v1/jobs/{jobId} (tail "") and
// /plumbline/v1/jobs/{jobId}/<tail>.
func matchExtJob(tail string) func(string) ([]string, bool) {
	return func(p string) ([]string, bool) {
		rest, ok := strings.CutPrefix(p, "/plumbline/v1/jobs/")
		if !ok {
			return nil, false
		}
		segs := strings.Split(rest, "/")
		switch {
		case tail == "" && len(segs) == 1 && segs[0] != "":
			return segs, true
		case tail != "" && len(segs) == 2 && segs[0] != "" && segs[1] == tail:
			return segs[:1], true
		}
		return nil, false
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
		allow = append(allow, rt.method)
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
	if mode == apierr.ModeEE && h.version != "" {
		hd.Set(HeaderEEVersion, h.version)
	}
	label := "other"
	if rt != nil {
		label = rt.template
	}
	c := &call{w: sw, r: r, rt: rt, params: params, mode: mode}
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

	if !rt.public {
		p, err := h.authn.AuthenticateAPI(r.Context(), r)
		if err != nil || p == nil {
			h.countAuth(r, "invalid")
			apierr.WriteUnauthorized(sw)
			return
		}
		c.p = p
		if rt.system {
			if err := h.authorize(c, auth.Requirement{System: true}); err != nil {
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
func (h *Handler) authorize(c *call, req auth.Requirement) error {
	if err := h.authz.Check(c.ctx(), c.p, req); err != nil {
		h.countAuthResult(c.p.Kind, "denied")
		return errForbidden{}
	}
	h.countAuthResult(c.p.Kind, "ok")
	return nil
}

// fail writes the answer of a refused or failed operation and its audit
// row (Spec 8.3: denied for a 403 of a System operation of the catalogue,
// failed for an action that started and gave an error).
func (h *Handler) fail(c *call, err error) {
	if _, ok := err.(errForbidden); ok {
		h.auditOutside(c, auditDenied, "")
		writePlain(c.w, c.r, http.StatusForbidden, "the credential does not have the scope of this operation")
		return
	}
	var code apierr.Code
	if e, ok := asAPIError(err); ok {
		code = e.Code
	} else {
		code = apierr.CodeInternal
	}
	h.auditOutside(c, auditFailed, code)
	apierr.WriteError(c.w, c.r, c.mode, h.log, err)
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
//
// Design choice: in M1 the server secret is the only scheme, so each
// refused credential counts under server-secret.
func (h *Handler) countAuth(r *http.Request, result string) {
	if r.Header.Get("Authorization") == "" {
		return
	}
	h.countAuthResult(auth.KindServerSecret, result)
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
