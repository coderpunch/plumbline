// Package controllerrole runs the role plumbline-controller (Spec 2.2.4): the
// migrations at start (Spec 3.7.2), the leader lease (Spec 3.4) and, in each
// leader term, the work of Spec 4.2.7 and Spec 10.1.3: the declared objects,
// App Sync with the start-up tasks, the schedulers, the dispatcher, the job
// lifecycle, the configuration checks and the controller tasks. Port 9090
// serves /metrics, /livez and /readyz (Spec 7.1).
//
// The controller never parses job uploads, report JSON or webhook payloads
// (ADR-013, NFR-SEC-001): this package must not import the ingest or the
// webhook decoders (ST-15, TestImportBoundary).
package controllerrole

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/coderpunch/plumbline/internal/appsync"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/declared"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/gauges"
	"github.com/coderpunch/plumbline/internal/governance"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/lifecycle"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/poolcheck"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/report/aggregate/repair"
	"github.com/coderpunch/plumbline/internal/retention"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/scheduler"
	"github.com/coderpunch/plumbline/internal/store"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// MigrateUser is the database role of the migration step (Spec 3.2.2,
// Spec 3.7.2).
const MigrateUser = "plumbline_migrate"

// StartCheckTimeout bounds the GitHub start checks of Spec 4.1.2.
//
// Design choice: Spec 4.1.2 gives no bound; 60 s covers the retries of the
// adapter (Spec 6.13).
const StartCheckTimeout = 60 * time.Second

// The request rate of each Kubernetes client (Spec 10.2.3). The default of
// client-go is 5 each second with a burst of 10. The list calls of one resync
// with 50 jobs would use it up, and a job start would wait behind them.
const (
	kubeQPS   = 20
	kubeBurst = 30
)

// Run runs plumbline-controller until ctx ends, then runs the stop order:
// the leader stops its work, releases the lease (Spec 3.4.2), and the
// listener stops. It returns an error when a start step fails: the
// migrations, or a configuration error of the GitHub start checks of the
// first lease take (Spec 4.1.2: "the process stops with a clear error"). An
// outage of GitHub or of the database during the start checks does not stop
// the process (initRetry).
func Run(ctx context.Context, d rolebase.Deps) error {
	p, err := rolebase.Start(&d, config.RoleController, store.RequiredSchemaController)
	if err != nil {
		return err
	}
	defer p.Close()
	defer p.Shutdown()

	// The listener starts before the migrations: /livez answers during
	// them, /readyz fails until they end (Spec 10.1.4).
	if err := p.ListenMetrics(true); err != nil {
		return err
	}
	pool, err := p.OpenPool(ctx)
	if err != nil {
		return rolebase.StartErr(ctx, err)
	}
	if err := migrate(ctx, &d); err != nil {
		return rolebase.StartErr(ctx, err)
	}
	p.ReadSchemaVersion(ctx, pool)
	// Spec 10.1.4: a standby is ready too; readiness needs the database only.
	p.Health.SetStarted()

	c, err := newController(ctx, p, pool)
	if err != nil {
		return rolebase.StartErr(ctx, err)
	}
	d.Log.Info("plumbline-controller started", "holder", c.holder)
	return c.run(ctx)
}

// migrate runs the migration step of Spec 3.7.2 before the replica competes
// for the lease. A checksum difference or an incompatible schema stops the
// start.
func migrate(ctx context.Context, d *rolebase.Deps) error {
	conn := d.MigrateConnString
	if conn == "" {
		conn = "user=" + MigrateUser
	}
	res, err := store.Migrate(ctx, conn, d.Version)
	if err != nil {
		return fmt.Errorf("migrations: %w", err)
	}
	d.Log.Info("migrations done", "applied", res.Applied, "schema_version", res.State.Version,
		"database_ahead", res.DatabaseAhead)
	return nil
}

// controller holds the parts of the controller. The parts that need the bot
// identity (the configuration check runner, and the dispatcher that takes its
// checksums) are made at the first lease take, after the GitHub start checks.
type controller struct {
	p      *rolebase.Process
	d      *rolebase.Deps
	cfg    *config.Config
	log    *slog.Logger
	pool   *pgxpool.Pool
	m      *metrics.Controller
	holder string
	// started is the process start of the replica: the reset of the error
	// rows at the first lease take compares with it (Spec 5.16.6).
	started time.Time

	fencer    leader.PoolFencer
	outbox    *events.Outbox
	queue     *queue.PG
	tasks     *queue.PGTasks
	elector   *leader.LeaseElector
	disc      platform.Discoverer
	issuer    platform.CredentialIssuer
	builder   *jobconfig.Builder
	images    dispatch.Images
	gate      *dispatch.KubeAPIGate
	kube      kubernetes.Interface
	cluster   *dispatch.InformerCluster
	syncer    *appsync.Syncer
	scheduler *scheduler.Scheduler
	lifecycle *lifecycle.Controller
	runner    *tasks.Runner
	limiter   platform.RateLimiter
	gauges    *gauges.Controller
	// depot holds the depot parts (Spec 6.7); gov the governor of the
	// running term (Spec 6.7, termGovernor).
	depot depotParts
	gov   termGovernor

	// Made at the first lease take (init).
	checks     *poolcheck.Runner
	dispatcher *dispatch.Dispatcher

	stop  context.CancelCauseFunc // stops the process after a failed start check
	fatal error
}

func newController(ctx context.Context, p *rolebase.Process, pool *pgxpool.Pool) (*controller, error) {
	d := p.Deps
	cfg := d.Config
	c := &controller{p: p, d: d, cfg: cfg, log: d.Log, pool: pool, started: time.Now()}
	m, err := metrics.NewController(d.Registry)
	if err != nil {
		return nil, err
	}
	c.m = m
	if c.holder, err = leader.NewHolder(d.Replica); err != nil {
		return nil, err
	}
	c.fencer = leader.PoolFencer{Pool: pool, LockTimeout: leader.DefaultLockTimeout}
	// One event writer for the role (Spec 7.9 "Writers of the outbox"): the
	// queue writes the job events, App Sync the org events.
	c.outbox = events.NewOutbox(cfg.Events)
	c.queue = queue.New(pool, c.fencer).WithOutbox(c.outbox)
	c.tasks = queue.NewTasks(pool, c.fencer)

	creds := rolebase.ControllerCredentials(cfg)
	if c.disc, err = d.Platform.NewDiscoverer(creds); err != nil {
		return nil, fmt.Errorf("the platform adapter: %w", err)
	}
	if c.issuer, err = d.Platform.NewCredentialIssuer(creds); err != nil {
		return nil, fmt.Errorf("the platform adapter: %w", err)
	}
	if c.limiter, err = d.Platform.NewRateLimiter(creds); err != nil {
		return nil, fmt.Errorf("the platform adapter: %w", err)
	}
	c.gauges = gauges.NewController(m)

	var logs lifecycle.LogSource // nil: the Pod logs of c.kube
	if c.kube = d.Kube; c.kube == nil {
		rc, err := rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("the Kubernetes client: %w", err)
		}
		rc.QPS, rc.Burst = kubeQPS, kubeBurst
		if c.kube, err = kubernetes.NewForConfig(rc); err != nil {
			return nil, fmt.Errorf("the Kubernetes client: %w", err)
		}
		if logs, err = lifecycle.NewPodLogs(rc); err != nil {
			return nil, fmt.Errorf("the Kubernetes client: %w", err)
		}
	}
	if c.builder, err = jobconfig.New(cfg, d.ReadFile); err != nil {
		return nil, err
	}
	// Spec 10.4.5 plumbline_host_rule_value: the allowed host labels (M2 Q-52).
	m.SetHostRuleHosts(metrics.HostRuleHosts(cfg))
	if c.depot, err = newDepotParts(cfg, d.ReadFile, d.DepotDial, c.queue, secretUsers(c),
		reachableDomains(pool, c.builder), c, p.Common.TLSCertExpiry); err != nil {
		return nil, fmt.Errorf("the depot: %w", err)
	}
	if c.images = d.Images; c.images == nil {
		ri := NewRegistryImages(cfg, d.HTTPClient, "https", d.Log.With("component", "images"))
		p.Go(ri.Run)
		c.images = ri
	}
	c.gate = dispatch.NewKubeAPIGate(nil)
	c.cluster = dispatch.NewInformerCluster(c.kube, "", "", 0)
	// Process.Close waits for this: no informer goroutine outlives Run.
	p.Go(func(bg context.Context) { <-bg.Done(); c.cluster.Stop() })
	if !c.cluster.Start(ctx) {
		return nil, errors.New("the Kubernetes watches of the dispatcher did not sync")
	}

	timings := leader.Timings{
		TTL: cfg.Server.LeaderLease.TTL, RenewEvery: cfg.Server.LeaderLease.RenewEvery,
		TakeEvery: leader.DefaultTakeEvery, LockTimeout: leader.DefaultLockTimeout,
	}
	c.elector, err = leader.NewElector(leader.ElectorConfig{
		Store: leader.NewStore(pool), Lease: leader.LeaseController, Holder: c.holder, Timings: timings,
		Log: d.Log.With("component", "leader"), OnTake: c.onTake, OnEnd: c.onEnd,
	})
	if err != nil {
		return nil, err
	}

	redeliverer, _ := c.disc.(github.Redeliverer)
	c.syncer, err = appsync.New(appsync.Options{
		Config: cfg, Discoverer: c.disc, Redeliverer: redeliverer, Fencer: c.fencer,
		Queue: c.queue, Tasks: c.tasks, Metrics: m, JobsEnqueued: p.Common.JobsEnqueued, Log: d.Log, OnBot: c.onBot,
		Outbox: c.outbox,
	})
	if err != nil {
		return nil, err
	}
	entries, err := schedulerEntries(cfg)
	if err != nil {
		return nil, err
	}
	c.scheduler, err = scheduler.New(scheduler.Options{
		Config: cfg, Entries: entries, Fires: leader.NewFireStore(pool, c.fencer), Fencer: c.fencer, Queue: c.queue,
		RenewEvery: timings.RenewEvery, Metrics: m, JobsEnqueued: p.Common.JobsEnqueued,
		Log: d.Log.With("component", "scheduler"),
	})
	if err != nil {
		return nil, err
	}
	redact, err := redactHook(cfg, d.Redactor)
	if err != nil {
		return nil, err
	}
	c.lifecycle, err = lifecycle.New(lifecycle.Options{
		Config: cfg, Builder: c.builder, Queue: c.queue, Facts: c.queue, Kube: c.kube, Logs: logs,
		Issuer: c.issuer, Bot: c.disc, ReadFile: d.ReadFile,
		Resume: lifecycle.PoolResume(pool), Listen: dispatch.PoolListener(pool),
		Scheduler: c.scheduler, KubeAPI: c.gate, LeaseValid: c.elector.ValidFor,
		Metrics: m, Log: d.Log.With("component", "lifecycle"), Redact: redact,
		KV: c.depot.kvUsers(), Governance: &c.gov,
	})
	if err != nil {
		return nil, err
	}
	if c.runner, err = c.newTaskRunner(); err != nil {
		return nil, err
	}
	return c, nil
}

// redactHook returns the lifecycle.Options.Redact hook of the component log
// (D-8, Spec 10.6 rule 5), or nil without a redactor. A job token lives at
// most one hour (Spec 5.5.1); the job API token lives maxPending +
// activeDeadlineSeconds + jobTokenGrace (Spec 3.3.6). The writer forgets a
// token after the longer of the two, counted from the call.
func redactHook(cfg *config.Config, w *rolebase.RedactWriter) (func([]byte), error) {
	if w == nil {
		return nil, nil
	}
	deadline, err := jobpod.ActiveDeadlineSeconds(rolebase.MaxJobTimeoutMinutes(cfg))
	if err != nil {
		return nil, err
	}
	ttl := max(time.Hour, cfg.Limits.MaxPending+time.Duration(deadline)*time.Second+cfg.Limits.JobTokenGrace)
	return func(b []byte) { w.AddFor(ttl, string(b)) }, nil
}

// schedulerEntries are the schedulers of the controller: the M1 entries
// (scheduler.Entries) and rollup-repair of M3 (Spec 3.4.4, Spec 7.6
// "LibYears"), whose task handler newTaskRunner registers.
func schedulerEntries(cfg *config.Config) ([]scheduler.Entry, error) {
	entries, err := scheduler.Entries(cfg)
	if err != nil {
		return nil, err
	}
	repair, err := scheduler.RollupRepairEntry(cfg)
	if err != nil {
		return nil, err
	}
	// Spec 4.11.3: the cron of the remediate scan, off while the remediate
	// scheduler is off for all tenants (the handler runs in plumbline-api).
	remediate, err := scheduler.RemediateScanEntry(cfg)
	if err != nil {
		return nil, err
	}
	return append(entries, repair, remediate), nil
}

// newTaskRunner registers the controller actions of M3 (Spec 4.10.2):
// app-sync, schedule-fire, retention, depot-kv-purge and rollup-repair. A
// missing handler stops the start.
// The runner counts plumbline_tasks_total{type, action, result} and
// plumbline_task_duration_seconds{type, action} of the controller (Spec
// 10.4.5, D-2, D-12).
func (c *controller) newTaskRunner() (*tasks.Runner, error) {
	r, err := tasks.New(tasks.Config{
		Executor: model.ExecutorController, Holder: c.holder, Log: c.log.With("component", "tasks"),
		Results: c.m.Tasks, Duration: c.m.TaskDuration, Required: tasks.M3Actions,
	})
	if err != nil {
		return nil, err
	}
	for a, h := range map[model.TaskAction]tasks.Handler{
		model.TaskAppSync:      c.syncer,
		model.TaskScheduleFire: c.scheduler,
		model.TaskRetention:    tasks.HandlerFunc(c.retention),
		model.TaskDepotKVPurge: c.purgeHandler(),
		model.TaskRollupRepair: repair.Handler{Pool: c.pool, Fence: c.fencer},
	} {
		if err := r.Register(a, h); err != nil {
			return nil, err
		}
	}
	if m := r.Missing(); len(m) > 0 {
		return nil, fmt.Errorf("the controller task runner has no handler for %v", m)
	}
	return r, nil
}

// platformRowSQL writes the one platform row (Spec 3.2, table platform)
// at the first lease take. A NULL bot (no installation yet) keeps a stored
// bot; App Sync fills it later (Spec 4.2).
const platformRowSQL = `INSERT INTO plumbline.platform (id, type, endpoint, app_id, app_slug, bot_user_id, bot_login)
VALUES (1, $1, $2, NULLIF($3::bigint, 0), NULLIF($4, ''), NULLIF($5::bigint, 0), NULLIF($6, ''))
ON CONFLICT (id) DO UPDATE SET type = EXCLUDED.type, endpoint = EXCLUDED.endpoint,
  app_id = coalesce(EXCLUDED.app_id, platform.app_id), app_slug = coalesce(EXCLUDED.app_slug, platform.app_slug),
  bot_user_id = coalesce(EXCLUDED.bot_user_id, platform.bot_user_id),
  bot_login = coalesce(EXCLUDED.bot_login, platform.bot_login), updated_at = now()`

// retentionTask is the task label of plumbline_retention_last_success_timestamp_seconds.
const retentionTask = "retention"

// retention runs the controller cleanups of Spec 3.6.3 behind the fence of
// the term (task retention of the scheduler history-cleanup). The fire
// payload is not used. The pool_check rows of the current checksums stay.
func (c *controller) retention(ctx context.Context, r tasks.Run) error {
	if r.Fence == nil {
		return tasks.Permanent(errors.New("retention: a controller task without a fence"))
	}
	s := retention.FromConfig(c.cfg.Retention)
	if c.checks != nil {
		for _, p := range c.cfg.Pools {
			if sum, ok := c.checks.Checksums().Checksum(p.Name); ok {
				s.PoolChecksums = append(s.PoolChecksums, sum)
			}
		}
	}
	res, err := retention.RunController(ctx, c.fencer, *r.Fence, c.tasks, s)
	for target, n := range res.Deleted {
		c.m.RetentionDeleted.WithLabelValues(target).Add(float64(n))
	}
	for k, n := range lostEvents(c.cfg.Events, res) {
		c.m.EventsDropped.WithLabelValues(k[0], k[1]).Add(float64(n))
	}
	if err == nil {
		c.m.RetentionLastSuccess.WithLabelValues(retentionTask).Set(float64(c.d.Now().Unix()))
	}
	return err
}

// lostEvents returns the lost events of a retention run by stream and sink
// for plumbline_events_dropped_total (Spec 3.6.2, Spec 10.4.5; M5 Q-40,
// C-16): the deleted outbox entries of the sinks that take typed events in
// the configuration, and the deleted chunks with raw_pending that the
// publisher never reached, while the raw stream is on. An entry of a sink
// or stream that the configuration no longer has is an item that a writer
// of the old configuration wrote after the start of each plumbline-api
// replica, which the bounded cleanup of Spec 7.9 "Configuration changes"
// does not reach; it is not counted (M5 review m5s3 events-cleanup-rollout).
func lostEvents(ev config.Events, res retention.Result) map[[2]string]int64 {
	out := map[[2]string]int64{}
	typed := events.TypedSinks(ev)
	for sink, n := range res.LostTyped {
		if slices.Contains(typed, sink) {
			out[[2]string{events.StreamTyped, sink}] += n
		}
	}
	if res.LostRaw > 0 && events.RawStreamOn(ev) {
		out[[2]string{events.StreamRaw, events.SinkKafka}] += res.LostRaw
	}
	return out
}

// onTake sets plumbline_leader and starts the export of the leader metrics
// with the series of the fixed label sets (Spec 10.4.1, Spec 10.4.5).
func (c *controller) onTake(t leader.Term) {
	c.p.Common.SetLeader(leader.LeaseController, true)
	c.seedAppSyncSuccess()
	pools := make([]string, 0, len(c.cfg.Pools))
	for _, p := range c.cfg.Pools {
		pools = append(pools, p.Name)
	}
	c.m.TakeLease(t.Fence.Epoch, metrics.LeaderSets{
		Pools: pools, Schedulers: c.scheduler.Names(), Sinks: events.TypedSinks(c.cfg.Events),
		RawStream: events.RawStreamOn(c.cfg.Events), RetentionTargets: retention.ControllerTargets,
	})
}

// seedTimeout bounds the read of seedAppSyncSuccess at a take.
//
// Design choice: 2 s, the database bound of the readiness check (Spec
// 10.1.4); the take does not wait longer for a metric.
const seedTimeout = 2 * time.Second

// seedAppSyncSuccess sets plumbline_app_sync_last_success_timestamp_seconds
// from the database before the export starts (Spec 10.4.5): a new leader
// after a failover or a rolling update runs no start-up sync (Spec 10.1.1
// rule 8), so the value of this process alone would be 0 and
// PlumblineAppSyncStale would fire (Spec 10.5.1). Without a row the gauge
// keeps its value; a failed read is logged and the next App Sync sets it.
func (c *controller) seedAppSyncSuccess() {
	ctx, cancel := context.WithTimeout(context.Background(), seedTimeout)
	defer cancel()
	last, ok, err := appsync.LastSuccess(ctx, c.pool)
	switch {
	case err != nil:
		c.log.Warn("reading the last App Sync failed", "error", err.Error())
	case ok:
		c.m.AppSyncLastSuccess.Set(float64(last.Unix()))
	}
}

// onEnd ends the export of the leader metrics. The gauges forget the
// values of the term, so that a later term never exports them (Spec 6.7).
func (c *controller) onEnd(leader.Fence) {
	c.p.Common.SetLeader(leader.LeaseController, false)
	c.m.LoseLease()
	c.gauges.Reset()
}

// run competes for the lease until ctx ends or a start check fails.
func (c *controller) run(ctx context.Context) error {
	c.p.Common.SetLeader(leader.LeaseController, false)
	rctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	c.stop = stop
	errc := make(chan error, 1)
	go func() { errc <- c.elector.Run(rctx, c) }()
	// Each return below comes after the elector ended, so no term starts
	// a revoke any more.
	defer c.stopRevokes(ctx)
	select {
	case err := <-errc:
		if err != nil {
			return err
		}
	case err := <-c.p.Group.Err():
		stop(err)
		<-errc
		return err
	}
	if c.fatal != nil {
		return c.fatal
	}
	return nil
}

// stopRevokes ends the token revokes in back-off at the process stop
// (Spec 5.5.3, Spec 10.10.7): one last try each, then the controller logs
// each revoke that is still open with job_id and expires_at.
//
// Design choice: the grace is min(5 s, server.shutdownGrace/4), as the drain
// delay of Spec 10.1.4, so the stop of the HTTP listener that follows keeps
// its server.shutdownGrace within the terminationGracePeriodSeconds of the
// chart (server.shutdownGrace + 10 s).
func (c *controller) stopRevokes(ctx context.Context) {
	grace := min(5*time.Second, c.cfg.Server.ShutdownGrace/4)
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	c.lifecycle.StopRevokes(sctx)
}

// fatalError is a start check error that stops the process (Spec 4.1.2: a
// configuration error).
type fatalError struct{ err error }

func (e *fatalError) Error() string { return e.err.Error() }
func (e *fatalError) Unwrap() error { return e.err }

// configError reports whether a GET /app error is a configuration error:
// the answer 401 (the App ID or the App key is wrong) or 404 (no such App).
// A network error, 429, 5xx or another answer is an outage, not a
// configuration error (Spec 4.1.2, Spec 10.1.2: "Recovery: Automatic").
func configError(err error) bool {
	return errors.Is(err, platform.ErrUnauthorized) || errors.Is(err, platform.ErrNotFound)
}

// Bounds of the wait between two runs of init after an outage (Spec 4.1.2).
//
// Design choice: 5 s, doubled after each failure up to 60 s, the bounds
// of the review of the failover target of Spec 10.1.1.
const (
	initRetryMin = 5 * time.Second
	initRetryMax = 60 * time.Second
)

// initRetry runs init until it succeeds. A configuration error stops the
// process (c.fatal); a failed fence ends the term; another error (GitHub or
// database outage) is logged and init runs again after a back-off, while
// the term goes on: the lifecycle part (adoption, finalize, cancel, node
// loss) needs no bot identity and runs during the wait (Spec 10.1.1, Spec
// 10.1.2). It returns nil when ctx ends.
func (c *controller) initRetry(ctx context.Context, f leader.Fence, log *slog.Logger) error {
	wait := initRetryMin
	for {
		err := c.init(ctx, f)
		var fe *fatalError
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return nil
		case errors.As(err, &fe):
			c.fatal = err
			c.stop(err)
			return err
		case errors.Is(err, leader.ErrNotLeader):
			return err
		}
		log.Error("a start check failed; it runs again after the wait, the job lifecycle goes on",
			"error", err.Error(), "wait", wait.String())
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
		wait = min(2*wait, initRetryMax)
	}
}

// refreshChecks reads the bot identity from the source of the lifecycle
// (the Discoverer, read again in each term) and computes the pool checksums
// again when it differs from the identity of the last computation (Spec
// 5.16.2, D-5): App Sync of another replica can have stored the bot since
// the last term of this process. Without an installation, or after an
// error, the checksums stay; Rebuild does nothing when they are the same.
func (c *controller) refreshChecks(ctx context.Context, log *slog.Logger) {
	cctx, cancel := context.WithTimeout(ctx, StartCheckTimeout)
	defer cancel()
	bot, err := c.disc.Bot(cctx)
	switch {
	case errors.Is(err, github.ErrNoInstallation):
		return
	case err != nil:
		if ctx.Err() == nil {
			log.Warn("reading the bot identity failed; the pool checksums stay", "error", err.Error())
		}
		return
	}
	c.checks.Rebuild(c.checkPlatform(bot))
}

// init runs the GitHub start checks of Spec 4.1.2 at the first lease take
// and makes the parts that need the bot identity. Step 1 (the App key) ran at
// the configuration load (CHK-03). Only a GET /app answer 401 or 404 is a
// fatalError.
func (c *controller) init(ctx context.Context, f leader.Fence) error {
	cctx, cancel := context.WithTimeout(ctx, StartCheckTimeout)
	defer cancel()
	// Step 2: GET /app with the App JWT.
	app := github.AppInfo{ID: int64(c.cfg.GitHub.AppID)}
	if gh, ok := c.disc.(*github.Client); ok {
		a, err := gh.App(cctx)
		if err != nil {
			err = fmt.Errorf("start check GET /app (Spec 4.1.2): %w", err)
			if configError(err) {
				return &fatalError{err}
			}
			return err
		}
		app = a
	}
	// Step 3: the bot identity. Without an installation, App Sync repeats
	// it after the first installation; the controller starts.
	bot, err := c.disc.Bot(cctx)
	switch {
	case errors.Is(err, github.ErrNoInstallation):
		c.log.Warn("the App has no installation yet; App Sync reads the bot identity later", "login", bot.Login)
	case err != nil:
		return fmt.Errorf("start check of the bot identity (Spec 4.1.2): %w", err)
	}
	// Spec 4.1.2 step 3: "Write the result into the platform row"; the api
	// role reads the bot identity from it (Spec 4.5.2), and the webhook time
	// and the redelivery cursor are columns of it.
	if err := c.fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, platformRowSQL, c.cfg.Platform.Type, string(c.cfg.Platform.Endpoint),
			app.ID, app.Slug, bot.UserID, bot.Login)
		return err
	}); err != nil {
		return fmt.Errorf("write the platform row (Spec 4.1.2): %w", err)
	}

	checks, err := poolcheck.New(poolcheck.Options{
		Config: c.cfg, Builder: c.builder, Client: c.kube, Fencer: c.fencer, Images: c.images,
		Platform: c.checkPlatform(bot), Lease: c.elector, KubeAPI: c.gate, Metrics: c.m, Log: c.log,
		ProcessStart: c.started,
	})
	if err != nil {
		return err
	}
	disp, err := dispatch.New(c.dispatchOptions(checks.Checksums()))
	if err != nil {
		return err
	}
	// The dispatcher takes the lifecycle controller first, so the waker is
	// set afterwards (Spec 3.3.7: a job end wakes the dispatcher).
	c.lifecycle.SetWaker(disp)
	c.checks, c.dispatcher = checks, disp
	for _, w := range dispatch.QueueWarnings(c.cfg) {
		c.log.Warn(w)
	}
	return nil
}

// dispatchOptions returns the options of the dispatcher that init makes,
// with the pool checksums sums.
func (c *controller) dispatchOptions(sums dispatch.Checksums) dispatch.Options {
	state := dispatch.PGState{Pool: c.pool, StaleAfter: c.cfg.RateLimits.GitHub.StaleAfter}
	opts := dispatch.Options{
		Config: c.cfg, Queue: c.queue, State: state, Starter: c.lifecycle,
		Images: c.images, Checksums: sums, Cluster: c.cluster, Depot: c.depot.gates(),
		KubeAPI: c.gate, Probe: dispatch.NamespaceProbe(c.kube, ""), Listen: dispatch.PoolListener(c.pool),
		Metrics: c.m, Log: c.log.With("component", "dispatch"),
	}
	// Spec 6.7 "At dispatch": the refresh of the stale snapshots before a
	// claim needs rateLimits.github.monitoringEnabled (FR-GOV-003).
	if c.cfg.RateLimits.GitHub.MonitoringEnabled {
		opts.Governor, opts.StaleOrgs = &c.gov, state
	}
	return opts
}

// checkPlatform is the platform configuration of the configuration check
// for the bot identity bot (Spec 5.16.2): the repository
// plumbline/config-check and the token "redacted".
func (c *controller) checkPlatform(bot platform.Bot) platform.JobPlatformConfig {
	return c.issuer.JobPlatformConfig(platform.Repository{FullName: jobconfig.CheckRepository}, bot,
		platform.JobToken{Value: jobconfig.Redacted})
}

// onBot is appsync.Options.OnBot: App Sync stored a new bot identity, so the
// pool checksums are computed again in the same epoch (Spec 5.16.2, D-5).
// App Sync runs only in a term after init, so c.checks exists then.
func (c *controller) onBot(bot platform.Bot) {
	if c.checks != nil {
		c.checks.Rebuild(c.checkPlatform(bot))
	}
}

// Lead implements leader.Handler: the work of one term in the order of Spec
// 4.2.7 and m1-seams section 1. It returns when the term ends; a failed
// fence or another error of a part ends the term early, and the elector
// releases the lease. An error of step C does not end the term
// (retryDeclared).
func (c *controller) Lead(ctx context.Context, term leader.Term) {
	f := term.Fence
	log := c.log.With("lease_epoch", f.Epoch)
	// Step C: the declared queues and assignments (Spec 9.6).
	stepC := declaredStep(c.fencer, f, c.cfg, log)
	// The lifecycle controller (the Pod watch, the adoption, the cancel scan
	// and the node watch) starts first and runs during the start-up tasks
	// (Spec 3.4.6, Spec 10.1.1 rule 7). Steps D and E: the start-up App Sync
	// and enqueue (Spec 4.2.7). Step F: the schedulers, the dispatcher, the
	// configuration checks and the controller tasks. The dispatcher waits
	// for the first adoption of the lifecycle controller (Spec 10.1.1 rule 7).
	parts := []termPart{
		{"scheduler", func(ctx context.Context) error { return c.scheduler.Run(ctx, f) }},
		{"dispatcher", func(ctx context.Context) error {
			// Spec 10.1.1 rule 7: the adoption of the job Pods comes first,
			// then dispatch.
			select {
			case <-c.lifecycle.Adopted(f.Epoch):
			case <-ctx.Done():
				return nil
			}
			return c.dispatcher.Run(ctx, f)
		}},
		{"poolcheck", func(ctx context.Context) error { return c.checks.Run(ctx, f) }},
		{"tasks", func(ctx context.Context) error { return c.runner.RunFenced(ctx, c.tasks, f) }},
		{"tasks-listen", func(ctx context.Context) error {
			rolebase.ListenTasks(ctx, c.pool, model.ExecutorController, c.runner.Wake, log)
			return nil
		}},
		{"table-bytes", func(ctx context.Context) error { return c.tableBytes(ctx, log) }},
	}
	parts = append(parts, c.depot.termParts()...)
	gov, err := c.startGovernor(ctx, f, log)
	if err != nil {
		c.endTerm(ctx, log, "rate governance", err)
		return
	}
	defer c.stopGovernor(gov)
	parts = append(parts, termPart{"rate-hold", gov.HoldLoop})
	life := termPart{"lifecycle", func(ctx context.Context) error { return c.lifecycle.Run(ctx, f) }}
	// The cold mark of the term (Spec 6.7 cold-L1 rule) is set when the
	// start-up tasks end, before step F (coldAfterStartup).
	startup := c.depot.coldAfterStartup(func(ctx context.Context, term leader.Term) error {
		if err := c.prepare(ctx, f, log); err != nil || ctx.Err() != nil {
			return err
		}
		return c.syncer.Startup(ctx, term.Fence, term)
	})
	// The depot-kv state of the term starts before the lifecycle part, so the
	// user deletes and the down state of the start-up phase belong to this
	// term (Spec 6.3 "ACL reconcile", Spec 6.7); the monitor itself starts
	// in step F.
	c.depot.resetTerm()
	wait := backoff{min: initRetryMin, max: initRetryMax}
	if err := leadTerm(ctx, term, log, wait, stepC, life, startup, parts); err != nil {
		c.endTerm(ctx, log, "leader work", err)
	}
}

// declaredStep is step C of Spec 4.2.7: the declared queues and
// assignments and the tenant rows (Spec 9.6, Spec 3.4.6) in one fenced
// transaction.
func declaredStep(fencer leader.Fencer, f leader.Fence, cfg *config.Config, log *slog.Logger) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := declared.Reconcile(ctx, fencer, f, cfg, log)
		return err
	}
}

// backoff gives the bounds of the wait between two runs of a step after an
// error: the wait starts at min and doubles after each failure up to max.
type backoff struct{ min, max time.Duration }

// leadTerm runs the work of one term: step C until it succeeds
// (retryDeclared), then the other steps with runTerm. The start-up tasks
// get term, so the start-up flag of the take (Spec 3.4.6) survives a failed
// step C. It returns the first error that ends the term, or nil when ctx
// ends during runTerm.
func leadTerm(ctx context.Context, term leader.Term, log *slog.Logger, wait backoff,
	stepC func(context.Context) error, life termPart,
	startup func(context.Context, leader.Term) error, parts []termPart) error {
	if err := retryDeclared(ctx, log, wait, stepC); err != nil {
		return fmt.Errorf("declared objects: %w", err)
	}
	return runTerm(ctx, life, func(ctx context.Context) error { return startup(ctx, term) }, parts)
}

// retryDeclared runs step C until it succeeds. A failed fence
// (leader.ErrNotLeader) ends the term; when ctx ends, it returns ctx.Err().
// Another error (a call timeout of the fence, a connection reset during a
// CNPG switchover, a failed commit) is logged and step C runs again after
// the wait, in the same term.
//
// Design choice (Spec 3.4.6, Spec 4.2.7, Spec 10.1.1 rule 8): the start-up
// tasks run only at the first lease take of the process. A term that ends
// before step E for an error other than a lost fence would lose them for
// the life of the process, because each later take is not the first take.
// The wait has the bounds of initRetry.
func retryDeclared(ctx context.Context, log *slog.Logger, wait backoff, stepC func(context.Context) error) error {
	w := wait.min
	for {
		err := stepC(ctx)
		switch {
		case err == nil:
			return nil
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, leader.ErrNotLeader):
			return err
		}
		log.Error("writing the declared objects failed; it runs again after the wait, the term goes on",
			"error", err.Error(), "wait", w.String())
		t := time.NewTimer(w)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
		w = min(2*w, wait.max)
	}
}

// prepare makes the parts of the term that need the bot identity before the
// start-up tasks and step F. At the first take of the process it runs the
// start checks (initRetry); at a later take it computes the pool checksums
// again for the bot identity of this term (refreshChecks).
func (c *controller) prepare(ctx context.Context, f leader.Fence, log *slog.Logger) error {
	if c.dispatcher == nil {
		return c.initRetry(ctx, f, log)
	}
	c.refreshChecks(ctx, log)
	return nil
}

// termPart is one part of the leader work of a term.
type termPart struct {
	name string
	run  func(context.Context) error
}

// runTerm runs the leader work of one term after the declared objects
// (Spec 4.2.7 step C). First it starts the lifecycle part, then it runs the
// start-up tasks (steps D and E) while the lifecycle part runs, then it
// starts the other parts (step F). All of them run on one term context: the
// first error of a part or of the start-up tasks cancels it, so a lifecycle
// error (for example leader.ErrNotLeader) also stops the start-up tasks.
// runTerm waits for each part to return and returns the first error, or nil
// when ctx ends.
//
// Design choice (Spec 3.4.6: "At each lease take, the leader adopts the
// active rows"; Spec 10.1.1 rule 7): the flowchart of Spec 4.2.7 puts only
// the schedulers and the dispatcher after step E. The lifecycle part starts
// before the start-up App Sync, which has no time bound, so the jobs of the
// earlier leader keep their supervision (token revoke at the container end,
// cancel, node loss, maxPending) during it. Dispatch still waits for the
// first adoption.
func runTerm(ctx context.Context, life termPart, startup func(context.Context) error, parts []termPart) error {
	tctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, len(parts)+2)
	fail := func(name string, err error) {
		if err != nil && tctx.Err() == nil {
			errc <- fmt.Errorf("%s: %w", name, err)
			cancel()
		}
	}
	var wg sync.WaitGroup
	start := func(pt termPart) {
		wg.Go(func() { fail(pt.name, pt.run(tctx)) })
	}
	start(life)
	fail("start-up tasks", startup(tctx))
	if tctx.Err() == nil {
		for _, pt := range parts {
			start(pt)
		}
	}
	wg.Wait()
	close(errc)
	if err, ok := <-errc; ok {
		return err
	}
	return nil
}

// tableBytes reads plumbline_db_table_bytes each gauges.TableBytesEvery
// (Spec 10.1.3, Spec 3.9.2). A failed read keeps the last values.
func (c *controller) tableBytes(ctx context.Context, log *slog.Logger) error {
	gauges.RunEvery(ctx, gauges.TableBytesEvery, func(ctx context.Context) {
		sizes, err := gauges.ReadTableBytes(ctx, c.pool)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("reading the table sizes failed", "error", err.Error())
			}
			return
		}
		c.gauges.ApplyTableBytes(sizes)
	})
	return nil
}

// startGovernor makes the rate governor of the term (Spec 6.7) and hands
// it to the dispatcher and the lifecycle controller (termGovernor). Its
// hold timer wakes the dispatcher of the term (Spec 6.7: "A timer at the
// earliest rate_hold_until wakes the dispatcher"). The periodic refresh of
// M1 is gone: the snapshots are refreshed at dispatch, after each job and
// during a hold (M2 Q-47).
func (c *controller) startGovernor(ctx context.Context, f leader.Fence, log *slog.Logger) (*governance.Governor, error) {
	gov, err := governance.New(ctx, governance.Options{
		Config: c.cfg.RateLimits.GitHub, DB: c.pool, Fencer: c.fencer, Fence: f, Limiter: c.limiter,
		Gauges: c.gauges, Wake: c.wakeDispatcher, Now: c.d.Now, Log: log.With("component", "governance"),
	})
	if err != nil {
		return nil, err
	}
	c.gov.g.Store(gov)
	return gov, nil
}

// stopGovernor ends the governor of the term: later calls do nothing, and
// the work that AfterJob started has ended when it returns.
func (c *controller) stopGovernor(gov *governance.Governor) {
	c.gov.g.CompareAndSwap(gov, nil)
	gov.Wait()
}

// wakeDispatcher starts a dispatch pass (governance.Options.Wake). The hold
// loop runs in step F, after init made the dispatcher.
func (c *controller) wakeDispatcher() {
	if d := c.dispatcher; d != nil {
		d.Wake()
	}
}

// endTerm logs why the term ends before its lease.
func (c *controller) endTerm(ctx context.Context, log *slog.Logger, what string, err error) {
	if ctx.Err() != nil {
		return
	}
	if errors.Is(err, leader.ErrNotLeader) {
		log.Warn("the fence failed; the leader work stops", "step", what)
		return
	}
	log.Error("leader work failed; the term ends and the lease is released", "step", what, "error", err.Error())
}
