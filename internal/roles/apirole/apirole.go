// Package apirole runs the role plumbline-api (Spec 2.2.3): the EE REST API,
// the extension API and the probes on port 8080 (Spec 7.1 to 7.4, Spec 7.10),
// the job API on port 8444 with the internal CA (Spec 7.5), the metrics on
// port 9090, the inbox-map workers (Spec 4.5) and the api task runner (Spec
// 4.10).
package apirole

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/replicas"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/gauges"
	"github.com/coderpunch/plumbline/internal/inbox"
	"github.com/coderpunch/plumbline/internal/ingest"
	"github.com/coderpunch/plumbline/internal/jobapi"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/retention"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/server"
	"github.com/coderpunch/plumbline/internal/store"
	"github.com/coderpunch/plumbline/internal/tasks"
	"github.com/coderpunch/plumbline/internal/ui"
	"github.com/coderpunch/plumbline/internal/ui/websec"
)

// GaugeEvery is the refresh of the gauges that plumbline-api computes from
// the database (Spec 10.4.4: "at each scrape, with a 15 s cache").
//
// Design choice: a refresh each 15 s in the background gives the same
// values without a database read in the scrape.
const GaugeEvery = 15 * time.Second

// checkLogStoreDir stops the start when the type filesystem has no
// writable directory (Spec 3.5, Spec 9.2 logStore.filesystem.dir): it makes
// the directory and writes and removes one file. The chart checks the
// replica rule and mounts the volume only for the configuration it can
// read; an environment value or config.existingConfigMap hides the store
// from it (Spec 9.1, Spec 12.2.6), so the role checks the directory itself.
//
// Design choice: the check runs at the start only; a later write error is
// an error of the store.
func checkLogStoreDir(ls config.LogStore) error {
	if ls.Type != logstore.TypeFilesystem {
		return nil
	}
	dir := string(ls.Filesystem.Dir)
	if dir == "" {
		dir = logstore.DefaultFilesystemDir
	}
	fail := func(err error) error {
		return fmt.Errorf("logStore.filesystem.dir %s is not a writable directory: %w; mount a volume there, for example with the chart value api.logStoreClaim (Spec 3.5)", dir, err)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fail(err)
	}
	f, err := os.CreateTemp(dir, ".plumbline-write-check-*")
	if err != nil {
		return fail(err)
	}
	name := f.Name()
	cerr := f.Close()
	if err := errors.Join(cerr, os.Remove(name)); err != nil {
		return fail(err)
	}
	return nil
}

// Run runs plumbline-api until ctx ends, then runs the stop order. The role
// never migrates (Spec 3.7.2).
func Run(ctx context.Context, d rolebase.Deps) error {
	p, err := rolebase.Start(&d, config.RoleAPI, store.RequiredSchemaAPI)
	if err != nil {
		return err
	}
	defer p.Close()
	defer p.Shutdown()
	cfg := d.Config
	boot := d.Now()
	if err := checkLogStoreDir(cfg.LogStore); err != nil {
		return err
	}

	am, err := metrics.NewAPI(d.Registry, apiSets(cfg.Events))
	if err != nil {
		return err
	}
	// The event sinks of Spec 7.9: a sink that does not build (for example
	// a bad Kafka key) stops the start before the listeners open.
	sinkClient, err := eventsClient(cfg, d.HTTPClient, d.Log)
	if err != nil {
		return err
	}
	sinks, err := buildSinks(&d, cfg, sinkClient)
	if err != nil {
		return err
	}
	// One event writer for the role (Spec 7.9 "Writers of the outbox").
	outbox := events.NewOutbox(cfg.Events)

	// Port 8080 starts before the database with the probes only; the API
	// handler replaces the placeholder when the pool is open (Spec 10.1.4).
	public := &swap{}
	starting, err := placeholder(p.Probes, cfg, d.Version, d.Log)
	if err != nil {
		return err
	}
	public.set(starting)
	if err := p.ListenPublic(public, publicRouteFunc(uiOn(cfg))); err != nil {
		return err
	}
	if err := p.ListenMetrics(false); err != nil {
		return err
	}

	// Port 8444: the certificate of the internal CA (Q14). The role is not
	// ready while it did not load (Spec 7.10); the source loads it again when
	// cert-manager renews it (Spec 11.8.5).
	cert := server.NewCertFiles(string(cfg.Server.JobAPICertFile), string(cfg.Server.JobAPIKeyFile))
	if err := cert.Err(); err != nil {
		d.Log.Error("the job API certificate did not load; the role is not ready", "error", err.Error())
	}
	p.Probes.AddGate(cert.Err)
	p.WatchCert(server.ListenerJobAPI, cert)

	pool, err := p.OpenPool(ctx)
	if err != nil {
		return rolebase.StartErr(ctx, err)
	}
	if err := p.WaitSchema(ctx, pool, store.RequiredSchemaAPI); err != nil {
		return nil // ctx ended before the schema was ready
	}

	// Port 8080: the REST API of Spec 7.3 and 7.4 beside the probes, with
	// the authentication chain of Spec 8.2 and the log stores.
	depot, err := depotAdmin(cfg, d.ReadFile, d.DepotDial)
	if err != nil {
		return err
	}
	api, err := BuildAPI(APIOptions{
		Config: cfg, Pool: pool, Metrics: &restapi.Metrics{Common: p.Common, API: am, Gatherer: d.Registry},
		GitHubRequests: p.Common.GitHubRequests, HTTPClient: d.HTTPClient, Depot: depot, Outbox: outbox,
		Log: d.Log, Version: d.Version, Revision: d.Revision, BootTime: boot, Now: d.Now,
	})
	if err != nil {
		return err
	}
	if err := CheckS3(ctx, cfg.LogStore, api.Stores, d.Log.With("component", "logstore")); err != nil {
		return err
	}
	stores, reader := api.Stores, api.Reader
	artifacts := logstore.NewArtifacts(stores, cfg.Retention.JobLogDays, d.Log.With("component", "logstore"))
	jobs := queue.New(pool, nil).WithOutbox(outbox)
	taskQueue := queue.NewTasks(pool, nil)
	links, err := github.NewLinkBuilder(string(cfg.Platform.Endpoint))
	if err != nil {
		return err
	}
	// No http.ServeMux in front of restapi and the UI: a mux redirects a
	// path that is not clean before the router of Spec 7.2 and the path
	// check of Spec 8.7 see it (Probes.Route).
	public.set(p.Probes.Route(true, api.Handler))
	// Spec 10.1: at the start of the drain the open live log streams end
	// without end, so the clients connect again to another replica.
	p.Group.OnDrain(api.LiveLog.Stop)
	// Spec 8.5: the discovery of the issuers runs in the background; it
	// never changes readiness (Spec 7.10).
	api.WarmUI(ctx)

	// Port 8444: the job API (Spec 7.5).
	svc, err := jobapi.NewService(jobapi.Options{
		Pool: pool, Artifacts: artifacts, Tasks: taskQueue, Limits: jobapi.LimitsFrom(cfg),
		Metrics: am, Log: d.Log.With("component", "jobapi"),
	})
	if err != nil {
		return err
	}
	if err := p.Listen(server.ListenerJobAPI, cfg.Server.JobAPIPort,
		jobapi.NewHandler(svc, d.Version, am, d.Log.With("component", "jobapi")), jobAPIRoute, server.JobAPITLS(cert)); err != nil {
		return err
	}

	// The inbox-map workers (Spec 4.5.2).
	priority, err := inbox.PriorityFrom(cfg)
	if err != nil {
		return err
	}
	worker, err := inbox.New(inbox.Options{
		Pool: pool, Mapper: d.Platform.NewEventMapper(), Jobs: jobs, Tasks: taskQueue,
		Settings: inbox.SettingsFrom(cfg), Priority: priority,
		SuspectPush: am.SuspectPush, JobsEnqueued: p.Common.JobsEnqueued, Log: d.Log.With("component", "inbox"),
		CleanupDone: inboxDone(recorder(am, d.Now)), Links: links, Outbox: outbox,
	})
	if err != nil {
		return err
	}

	// The api task runner (Spec 4.10.2, I-07).
	runner, err := newTaskRunner(&d, runnerParts{pool: pool, stores: stores, reader: reader, links: links, am: am,
		jobsEnqueued: p.Common.JobsEnqueued, outbox: outbox, packages: api.Packages})
	if err != nil {
		return err
	}

	// The publisher of the lease events (Spec 3.4.7, Spec 7.9).
	pub, err := newPublisher(&d, cfg, pool, sinks, am, p.Common)
	if err != nil {
		return err
	}

	// The stop order of the role (Spec 10.1; M5 review m5s4
	// api-drain-sink-close): readiness off first; then the drain of the
	// listeners starts with its deadline taken one time, at the stop
	// (p.StartShutdown), while the workers stop. So the lease release and
	// the close of the event sinks at the end of pub.Run delay neither the
	// drain delay, nor the end of the live log streams (OnDrain), nor the
	// drain. The pool closes last (the deferred p.Close), after both have
	// ended; the deferred p.Shutdown then only waits.
	work, stopWork := context.WithCancel(ctx)
	errc := make(chan error, 4)
	var wg sync.WaitGroup
	defer func() {
		p.Probes.SetStopping()
		drained := p.StartShutdown()
		stopWork()
		wg.Wait()
		<-drained
	}()
	wg.Go(func() { errc <- named("inbox", worker.Run(work)) })
	wg.Go(func() { errc <- named("tasks", runner.Run(work, taskQueue)) })
	wg.Go(func() { rolebase.ListenTasks(work, pool, model.ExecutorAPI, runner.Wake, d.Log) })
	wg.Go(func() { inboxGauges(work, pool, am, cfg.Platform.Type, &d) })
	wg.Go(func() { queueGauges(work, pool, am, cfg, &d) })
	// The publisher stops before the pool closes. With CleanupOnly it ends
	// after its one cleanup: that end is not an error of the role.
	wg.Go(func() {
		if err := pub.Run(work); err != nil && work.Err() == nil {
			errc <- named("events", err)
		}
	})

	p.Health.SetStarted()
	d.Log.Info("plumbline-api started")
	select {
	case <-ctx.Done():
		return nil
	case err := <-p.Group.Err():
		return err
	case err := <-errc:
		if err == nil || ctx.Err() != nil {
			return nil
		}
		return err
	}
}

func named(what string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", what, err)
}

// ingestOptions are the options of the ingest handler. The datasource label
// values are the datasource names of the pinned CLI (Spec 10.4.1), from the
// embedded name extract of the job base image (D-11). The report writer
// runs the ingest steps 5 to 7 of Spec 7.6 (pull requests, dashboard,
// LibYears and aggregates) with the pull request links of the platform.
//
// The package index writer of step 8 (Spec 7.7 "Index writes") and the
// event writer of step 9 (Spec 7.9) are set before NewReporter, so the
// report writer gets them.
func ingestOptions(d *rolebase.Deps, pool *pgxpool.Pool, reader *logstore.Reader, links platform.LinkBuilder,
	am *metrics.API, outbox *events.Outbox) (ingest.Options, error) {
	sources, err := config.RenovateDatasources()
	if err != nil {
		return ingest.Options{}, err
	}
	o := ingest.Options{
		DB: pool, Logs: reader, ReportMaxBytes: d.Config.Limits.Uploads.ReportMaxBytes.Bytes(),
		Metrics: am, Log: d.Log.With("component", "ingest"), DepotHosts: d.Config.Depot.HTTP.Hosts,
		Datasources: sources, Config: d.Config, Links: links,
		Packages: pkgindex.NewIndexer(pkgindex.Options{Config: d.Config, Log: d.Log.With("component", "pkgindex")}),
		Events:   outbox,
	}
	rw, err := ingest.NewReporter(o)
	if err != nil {
		return ingest.Options{}, err
	}
	o.Reporter = rw
	return o, nil
}

// apiTaskWorkers is the number of task workers in each plumbline-api
// replica: Spec 10.2.3, "Task workers in each API replica | 4 (initial)".
const apiTaskWorkers = 4

// apiIngests is the number of ingest tasks that run at the same time in each
// plumbline-api replica (initial). An ingest is the task that holds the most
// memory, so 2 of the 4 workers can run one (Spec 4.10.3, Spec 7.6 step 2,
// ADR-040).
const apiIngests = 2

// runnerParts are the inputs of newTaskRunner that Run has built.
type runnerParts struct {
	pool         *pgxpool.Pool
	stores       *logstore.Stores
	reader       *logstore.Reader
	links        platform.LinkBuilder
	am           *metrics.API
	jobsEnqueued *prometheus.CounterVec // plumbline_jobs_enqueued_total of the role
	outbox       *events.Outbox
	packages     pkgindex.Store
}

// newTaskRunner registers the handlers of the api actions (Spec 4.10.2,
// tasks.APIActionsM5): ingest, purge, log-expire, session-expire,
// package-fanout (Spec 7.7) and remediate-scan (Spec 4.11.3). The purge deletes and writes
// its audit row jobs.purge in one transaction (Spec 8.3 "Written at"); the
// failed row comes only at the last failure. A missing handler stops the
// start. At most apiIngests of the workers run an ingest at the same time.
// Each of the apiTaskWorkers workers claims with its own claimed_by
// value (holder/w<n>, tasks.Runner), so the claimed_by guard of Spec 3.3.10
// also tells apart two workers of this replica.
func newTaskRunner(d *rolebase.Deps, rp runnerParts) (*tasks.Runner, error) {
	holder, err := leader.NewHolder(d.Replica)
	if err != nil {
		return nil, err
	}
	am, pool := rp.am, rp.pool
	r, err := tasks.New(tasks.Config{
		Executor: model.ExecutorAPI, Holder: holder, Workers: apiTaskWorkers,
		AtOnce:  map[model.TaskAction]int{model.TaskIngest: apiIngests},
		Results: am.Tasks, Duration: am.TaskDuration, Log: d.Log.With("component", "tasks"),
		Required: tasks.APIActionsM5,
	})
	if err != nil {
		return nil, err
	}
	opts, err := ingestOptions(d, pool, rp.reader, rp.links, am, rp.outbox)
	if err != nil {
		return nil, err
	}
	packages := rp.packages
	if packages == nil {
		packages = pkgindex.New()
	}
	jobs := queue.New(pool, nil).WithOutbox(rp.outbox)
	var del retention.DeleteFunc
	if rp.stores != nil {
		del = rp.stores.Delete
	}
	handlers := cleanupHandlers(pool, del, recorder(am, d.Now))
	handlers[model.TaskIngest] = ingest.New(opts)
	handlers[model.TaskPurge] = tasks.PurgeHandler{Queue: jobs, DB: pool,
		Done: tasks.AuditPurgeDone, Failed: tasks.AuditPurgeFailed}
	handlers[model.TaskPackageFanout] = tasks.PackageFanoutHandler{DB: pool, Queue: jobs, Config: d.Config,
		JobsEnqueued: rp.jobsEnqueued, Log: d.Log.With("component", "tasks")}
	scanH, err := remediateHandler(d.Config, remediateParts{pool: pool, queue: jobs, store: packages, am: am,
		jobsEnqueued: rp.jobsEnqueued, readFile: d.ReadFile, dial: d.DepotDial, spoolDir: d.RemediateSpoolDir, log: d.Log})
	if err != nil {
		return nil, err
	}
	handlers[model.TaskRemediateScan] = scanH
	for a, h := range handlers {
		if err := r.Register(a, h); err != nil {
			return nil, err
		}
	}
	if m := r.Missing(); len(m) > 0 {
		return nil, fmt.Errorf("the api task runner has no handler for %v", m)
	}
	return r, nil
}

// apiSets are the fixed label sets of the metrics of plumbline-api: the
// configured event sinks and the targets of the api cleanups (Spec 10.4.4).
func apiSets(c config.Events) metrics.APISets {
	return metrics.APISets{Sinks: events.TypedSinks(c), RawStream: events.RawStreamOn(c), RetentionTargets: retention.APITargets}
}

// recorder counts the api cleanups in the retention metrics of Spec 10.4.4
// (D-14).
func recorder(am *metrics.API, now func() time.Time) retention.Recorder {
	return retention.Recorder{Deleted: am.RetentionDeleted, LastSuccess: am.RetentionLastSuccess, Now: now}
}

// cleanupHandlers are the handlers of the api cleanup tasks log-expire and
// session-expire (Spec 3.6.3). Each run counts its deleted log objects
// (target log) or rows (targets ui_session, api_key) and, without errors,
// sets the last-success time of its task (Spec 10.4.4, D-14).
func cleanupHandlers(pool *pgxpool.Pool, del retention.DeleteFunc, rec retention.Recorder) map[model.TaskAction]tasks.Handler {
	return map[model.TaskAction]tasks.Handler{
		model.TaskLogExpire: tasks.HandlerFunc(func(ctx context.Context, _ tasks.Run) error {
			n, err := retention.LogExpire(ctx, pool, del)
			rec.Done(retention.TaskLogExpire, map[string]int64{retention.TargetLog: n}, err)
			return err
		}),
		model.TaskSessionExpire: tasks.HandlerFunc(func(ctx context.Context, _ tasks.Run) error {
			res, err := retention.SessionExpire(ctx, pool)
			rec.Done(retention.TaskSessionExpire, res.Deleted, err)
			return err
		}),
	}
}

// inboxDone counts the hourly inbox cleanup of the inbox worker (target
// webhook_inbox, task inbox-cleanup; Spec 10.4.4, D-14).
func inboxDone(rec retention.Recorder) func(int64, error) {
	return func(n int64, err error) {
		rec.Done(retention.TaskInboxCleanup, map[string]int64{retention.TargetWebhookInbox: n}, err)
	}
}

// inboxGauges keeps the inbox gauges of Spec 10.4.4 up to date:
// plumbline_webhook_inbox_backlog, plumbline_webhook_inbox_oldest_seconds and
// plumbline_webhook_last_valid_timestamp_seconds (no series while the column
// is NULL).
func inboxGauges(ctx context.Context, pool *pgxpool.Pool, am *metrics.API, platform string, d *rolebase.Deps) {
	t := time.NewTicker(GaugeEvery)
	defer t.Stop()
	for {
		qctx, cancel := context.WithTimeout(ctx, GaugeEvery)
		s, err := inbox.ReadStats(qctx, pool)
		cancel()
		switch {
		case err != nil && ctx.Err() == nil:
			d.Log.Warn("reading the inbox gauges failed", "error", err.Error())
		case err == nil:
			am.WebhookInboxBacklog.Set(float64(s.Backlog))
			am.WebhookInboxOldest.Set(s.Oldest)
			if s.LastValid != nil {
				am.WebhookLastValid.WithLabelValues(platform).Set(float64(s.LastValid.Unix()))
			} else {
				am.WebhookLastValid.DeleteLabelValues(platform)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// queueGauges keeps the queue gauges of Spec 10.4.4 up to date (D-7):
// plumbline_queue_size, plumbline_queue_max_wait, plumbline_worker_queue_*,
// plumbline_repositories and plumbline_task_queue_size, and the event
// backlog gauges (Spec 7.9). A failed read of the queue gauges keeps their
// last values.
func queueGauges(ctx context.Context, pool *pgxpool.Pool, am *metrics.API, cfg *config.Config, d *rolebase.Deps) {
	poolQueues := make([][]string, 0, len(cfg.Pools))
	for _, p := range cfg.Pools {
		poolQueues = append(poolQueues, p.Queues)
	}
	g := gauges.NewAPIGauges(am)
	gauges.RunEvery(ctx, GaugeEvery, func(ctx context.Context) {
		readGauges(ctx, pool, g, poolQueues, cfg.Events, d.Log)
	})
}

// readGauges reads the queue gauges and the event backlog gauges once. The
// two reads are independent: each has its own timeout, and a failure of
// one does not skip the other.
//
// Spec 7.9 "Backlog gauges" and 10.4.4: each replica reads the event
// backlog itself, in the same cycle as the queue gauges (every GaugeEvery),
// so a standby replica shows no old value. A failed read removes the event
// series until a read succeeds, so no old backlog keeps
// PlumblineEventsBacklog firing.
func readGauges(ctx context.Context, q gauges.Querier, g *gauges.APIGauges, poolQueues [][]string, ev config.Events, log *slog.Logger) {
	qctx, cancel := context.WithTimeout(ctx, GaugeEvery)
	a, err := gauges.ReadAPI(qctx, q, poolQueues)
	cancel()
	switch {
	case err != nil && ctx.Err() == nil:
		log.Warn("reading the queue gauges failed", "error", err.Error())
	case err == nil:
		g.Apply(a)
	}
	ectx, cancel := context.WithTimeout(ctx, GaugeEvery)
	defer cancel()
	b, err := gauges.ReadEvents(ectx, q, ev)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("reading the event gauges failed; the event backlog series are removed until a read succeeds", "error", err.Error())
		}
		b = nil
	}
	g.ApplyEvents(b)
}

// jobAPIRoute gives the route label of port 8444: the four paths of Spec 7.5.
func jobAPIRoute(r *http.Request) string {
	switch r.URL.Path {
	case jobapi.PathRepoCache, jobapi.PathStats, jobapi.PathLog, jobapi.PathReport:
		return r.URL.Path
	}
	return server.RouteOther
}

// swap is an http.Handler that a later step replaces.
type swap struct{ h atomic.Pointer[http.Handler] }

func (s *swap) set(h http.Handler) { s.h.Store(&h) }

func (s *swap) ServeHTTP(w http.ResponseWriter, r *http.Request) { (*s.h.Load()).ServeHTTP(w, r) }

// errStarting is the answer of port 8080 before the API is ready.
var errStarting = errors.New("starting")

// startingRetryAfter is the Retry-After of the UI error page that the
// placeholder answers.
//
// Design choice: 10 s, the order of the start of the pool and the schema
// wait; the spec gives no value for this page.
const startingRetryAfter = "10"

// placeholder serves the probes before the database is open, and 503 for all
// other paths. /readyz then answers "not ready". With the UI on, a path
// under /ui or /oauth gets the 503 error page of the UI with the headers of
// Spec 8.7 ("The headers of this section and of the CSP are on each
// response under /ui and /oauth, also on ... the error pages"; "Order of the
// UI checks" step 2) and no extra form-action origin: the page has no form.
// The error page needs no database. The REST paths keep the plain 503.
func placeholder(probes *server.Probes, cfg *config.Config, version string, log *slog.Logger) (http.Handler, error) {
	var next http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, errStarting.Error(), http.StatusServiceUnavailable)
	})
	if uiOn(cfg) {
		page, err := ui.ErrorPage(cfg, version, log.With("component", "ui"))
		if err != nil {
			return nil, fmt.Errorf("the UI error page: %w", err)
		}
		uiH := websec.Headers(websec.Options{CSP: cfg.UI.CSP, PublicURL: string(cfg.UI.PublicURL)},
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", startingRetryAfter)
				page(w, r, http.StatusServiceUnavailable)
			}))
		next = dispatch(next, uiH)
	}
	return probes.Route(true, server.WithWriteDeadline(next)), nil
}

// depotAdmin returns the admin client of the depot-http replicas for the
// depot operations of Spec 7.4, or nil with depot.http.enabled false (the
// operations then answer 404 depot-disabled). The client does no I/O at the
// start: an unreachable depot-http is a 502 depot-partial answer of each
// call, not a start error.
func depotAdmin(cfg *config.Config, readFile func(string) ([]byte, error), dial replicas.DialFunc) (restapi.DepotAdmin, error) {
	if !cfg.Depot.HTTP.Enabled {
		return nil, nil
	}
	o, err := replicas.ConfigOptions(cfg, readFile)
	if err != nil {
		return nil, fmt.Errorf("the depot-http admin client: %w", err)
	}
	o.Dial = dial
	return replicas.NewClient(o), nil
}
