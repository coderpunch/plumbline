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
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/lifecycle"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/poolcheck"
	"github.com/coderpunch/plumbline/internal/queue"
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

// Run runs plumbline-controller until ctx ends, then runs the stop order:
// the leader stops its work, releases the lease (Spec 3.4.2), and the
// listener stops. It returns an error when a start step fails: the
// migrations, or the GitHub start checks of the first lease take (Spec
// 4.1.2: "the process stops with a clear error").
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

	fencer    leader.PoolFencer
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

	// Made at the first lease take (init).
	checks     *poolcheck.Runner
	dispatcher *dispatch.Dispatcher

	stop  context.CancelCauseFunc // stops the process after a failed start check
	fatal error
}

func newController(ctx context.Context, p *rolebase.Process, pool *pgxpool.Pool) (*controller, error) {
	d := p.Deps
	cfg := d.Config
	c := &controller{p: p, d: d, cfg: cfg, log: d.Log, pool: pool}
	m, err := metrics.NewController(d.Registry)
	if err != nil {
		return nil, err
	}
	c.m = m
	if c.holder, err = leader.NewHolder(d.Replica); err != nil {
		return nil, err
	}
	c.fencer = leader.PoolFencer{Pool: pool, LockTimeout: leader.DefaultLockTimeout}
	c.queue = queue.New(pool, c.fencer)
	c.tasks = queue.NewTasks(pool, c.fencer)

	creds := rolebase.ControllerCredentials(cfg)
	if c.disc, err = d.Platform.NewDiscoverer(creds); err != nil {
		return nil, fmt.Errorf("the platform adapter: %w", err)
	}
	if c.issuer, err = d.Platform.NewCredentialIssuer(creds); err != nil {
		return nil, fmt.Errorf("the platform adapter: %w", err)
	}

	if c.kube = d.Kube; c.kube == nil {
		rc, err := rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("the Kubernetes client: %w", err)
		}
		if c.kube, err = kubernetes.NewForConfig(rc); err != nil {
			return nil, fmt.Errorf("the Kubernetes client: %w", err)
		}
	}
	if c.builder, err = jobconfig.New(cfg, d.ReadFile); err != nil {
		return nil, err
	}
	if c.images = d.Images; c.images == nil {
		ri := NewRegistryImages(cfg, d.HTTPClient, "https", d.Log.With("component", "images"))
		p.Go(ri.Run)
		c.images = ri
	}
	c.gate = dispatch.NewKubeAPIGate(nil)
	c.cluster = dispatch.NewInformerCluster(c.kube, "", "", 0)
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
		Queue: c.queue, Tasks: c.tasks, Metrics: m, Log: d.Log,
	})
	if err != nil {
		return nil, err
	}
	c.scheduler, err = scheduler.New(scheduler.Options{
		Config: cfg, Fires: leader.NewFireStore(pool, c.fencer), Fencer: c.fencer, Queue: c.queue,
		RenewEvery: timings.RenewEvery, Metrics: m, Log: d.Log.With("component", "scheduler"),
	})
	if err != nil {
		return nil, err
	}
	c.lifecycle, err = lifecycle.New(lifecycle.Options{
		Config: cfg, Builder: c.builder, Queue: c.queue, Facts: c.queue, Kube: c.kube,
		Issuer: c.issuer, Bot: c.disc, ReadFile: d.ReadFile,
		Resume: lifecycle.PoolResume(pool), Listen: dispatch.PoolListener(pool),
		Scheduler: c.scheduler, KubeAPI: c.gate, LeaseValid: c.elector.ValidFor,
		Metrics: m, Log: d.Log.With("component", "lifecycle"),
	})
	if err != nil {
		return nil, err
	}
	if c.runner, err = c.newTaskRunner(); err != nil {
		return nil, err
	}
	return c, nil
}

// newTaskRunner registers the controller actions of M1 (Spec 4.10.2):
// app-sync, schedule-fire and retention. A missing handler stops the start.
func (c *controller) newTaskRunner() (*tasks.Runner, error) {
	r, err := tasks.New(tasks.Config{
		Executor: model.ExecutorController, Holder: c.holder, Log: c.log.With("component", "tasks"),
	})
	if err != nil {
		return nil, err
	}
	for a, h := range map[model.TaskAction]tasks.Handler{
		model.TaskAppSync:      c.syncer,
		model.TaskScheduleFire: c.scheduler,
		model.TaskRetention:    tasks.HandlerFunc(c.retention),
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
	for sink, n := range res.LostTyped {
		c.m.EventsDropped.WithLabelValues("typed", sink).Add(float64(n))
	}
	if err == nil {
		c.m.RetentionLastSuccess.WithLabelValues(retentionTask).Set(float64(c.d.Now().Unix()))
	}
	return err
}

// onTake sets plumbline_leader and starts the export of the leader metrics
// with the series of the fixed label sets (Spec 10.4.1, Spec 10.4.5).
func (c *controller) onTake(t leader.Term) {
	c.p.Common.SetLeader(leader.LeaseController, true)
	pools := make([]string, 0, len(c.cfg.Pools))
	for _, p := range c.cfg.Pools {
		pools = append(pools, p.Name)
	}
	c.m.TakeLease(t.Fence.Epoch, metrics.LeaderSets{
		Pools: pools, Schedulers: c.scheduler.Names(), Sinks: c.cfg.Events.Sinks,
		RetentionTargets: retention.ControllerTargets,
	})
}

// onEnd ends the export of the leader metrics.
func (c *controller) onEnd(leader.Fence) {
	c.p.Common.SetLeader(leader.LeaseController, false)
	c.m.LoseLease()
}

// run competes for the lease until ctx ends or a start check fails.
func (c *controller) run(ctx context.Context) error {
	c.p.Common.SetLeader(leader.LeaseController, false)
	rctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	c.stop = stop
	errc := make(chan error, 1)
	go func() { errc <- c.elector.Run(rctx, c) }()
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

// init runs the GitHub start checks of Spec 4.1.2 at the first lease take
// and makes the parts that need the bot identity. Step 1 (the App key) ran at
// the configuration load (CHK-03).
func (c *controller) init(ctx context.Context, f leader.Fence) error {
	cctx, cancel := context.WithTimeout(ctx, StartCheckTimeout)
	defer cancel()
	// Step 2: GET /app with the App JWT.
	app := github.AppInfo{ID: int64(c.cfg.GitHub.AppID)}
	if gh, ok := c.disc.(*github.Client); ok {
		a, err := gh.App(cctx)
		if err != nil {
			return fmt.Errorf("start check GET /app (Spec 4.1.2): %w", err)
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
		Platform: c.issuer.JobPlatformConfig(platform.Repository{FullName: jobconfig.CheckRepository}, bot,
			platform.JobToken{Value: jobconfig.Redacted}),
		Lease: c.elector, KubeAPI: c.gate, Metrics: c.m, Log: c.log,
	})
	if err != nil {
		return err
	}
	disp, err := dispatch.New(dispatch.Options{
		Config: c.cfg, Queue: c.queue, State: dispatch.PGState{Pool: c.pool}, Starter: c.lifecycle,
		Images: c.images, Checksums: checks.Checksums(), Cluster: c.cluster, Depot: dispatch.NoDepot{},
		KubeAPI: c.gate, Probe: dispatch.NamespaceProbe(c.kube, ""), Listen: dispatch.PoolListener(c.pool),
		Metrics: c.m, Log: c.log.With("component", "dispatch"),
	})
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

// Lead implements leader.Handler: the work of one term in the order of Spec
// 4.2.7 and m1-seams section 1. It returns when the term ends; a failed
// fence or another error of a part ends the term early, and the elector
// releases the lease.
func (c *controller) Lead(ctx context.Context, term leader.Term) {
	f := term.Fence
	log := c.log.With("lease_epoch", f.Epoch)
	if c.dispatcher == nil {
		if err := c.init(ctx, f); err != nil {
			if ctx.Err() == nil {
				c.fatal = err
				c.stop(err)
			}
			return
		}
	}
	// Step C: the declared queues and assignments (Spec 9.6).
	if _, err := declared.Reconcile(ctx, c.fencer, f, c.cfg, log); err != nil {
		c.endTerm(ctx, log, "declared objects", err)
		return
	}
	// Steps D and E: the start-up App Sync and enqueue (Spec 4.2.7).
	if err := c.syncer.Startup(ctx, f, term); err != nil {
		c.endTerm(ctx, log, "start-up tasks", err)
		return
	}
	// Step F: the schedulers, the dispatcher with the lifecycle controller,
	// the configuration checks and the controller tasks. The dispatcher
	// waits for the first adoption of the lifecycle controller (Spec 10.1.1
	// rule 7).
	tctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type part struct {
		name string
		run  func(context.Context) error
	}
	parts := []part{
		{"lifecycle", func(ctx context.Context) error { return c.lifecycle.Run(ctx, f) }},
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
	}
	errc := make(chan error, len(parts))
	var wg sync.WaitGroup
	for _, pt := range parts {
		wg.Go(func() {
			err := pt.run(tctx)
			if err != nil && tctx.Err() == nil {
				errc <- fmt.Errorf("%s: %w", pt.name, err)
				cancel()
			}
		})
	}
	wg.Wait()
	close(errc)
	if err, ok := <-errc; ok {
		c.endTerm(ctx, log, "leader work", err)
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
