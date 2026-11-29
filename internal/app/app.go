// Package app wires all components together.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"renovate-orchestrator/internal/acr"
	"renovate-orchestrator/internal/config"
	"renovate-orchestrator/internal/ghapp"
	"renovate-orchestrator/internal/hook"
	"renovate-orchestrator/internal/pgqueue"
	"renovate-orchestrator/internal/queue"
	"renovate-orchestrator/internal/runner"
	"renovate-orchestrator/internal/store"
)

// JobQueue is what the app needs from a queue. Implemented by the in-memory
// queue (never errors) and by pgqueue (errors surface DB outages so the HTTP
// layer can answer 500/503 instead of losing work silently).
type JobQueue interface {
	Enqueue(job queue.Job) (string, error)
	Stop()
	OnIdle() <-chan struct{}
	Snapshot() (queue.Snapshot, error)
}

// memQueue adapts the in-memory queue to JobQueue.
type memQueue struct{ q *queue.Queue }

func (m memQueue) Enqueue(j queue.Job) (string, error) { return m.q.Enqueue(j), nil }
func (m memQueue) Stop()                               { m.q.Stop() }
func (m memQueue) OnIdle() <-chan struct{}             { return m.q.OnIdle() }
func (m memQueue) Snapshot() (queue.Snapshot, error)   { return m.q.Snapshot(), nil }

type App struct {
	Cfg    *config.Config
	Log    *slog.Logger
	GH     *ghapp.Client
	ACR    *acr.Auth
	Runner *runner.Runner
	// Queue is set by New — except with a database configured, where it is
	// set by Init (the pgqueue needs a live store).
	Queue JobQueue
	// Store is nil unless job persistence is configured (Init connects it).
	Store *store.Store

	hostname string
	pgqOpts  pgqueue.Options
	ready    atomic.Bool
	stopping atomic.Bool
	killed   atomic.Bool
}

// Options carry test seams; zero value is production behaviour.
type Options struct {
	HTTPClient *http.Client
	Logger     *slog.Logger
	BaseEnv    []string        // runner child env; defaults to os.Environ()
	PGQueue    pgqueue.Options // timer overrides for tests
}

func NewLogger(cfg *config.Config) *slog.Logger {
	level := slog.LevelInfo
	switch cfg.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	opts := &slog.HandlerOptions{Level: level}
	if cfg.LogFormat == "pretty" {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}

func New(cfg *config.Config, opts Options) *App {
	log := opts.Logger
	if log == nil {
		log = NewLogger(cfg)
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}

	a := &App{Cfg: cfg, Log: log}
	a.hostname, _ = os.Hostname()
	a.pgqOpts = opts.PGQueue
	a.GH = ghapp.New(cfg.AppID, cfg.PrivateKey, cfg.GithubAPIURL, httpClient, log.With("component", "github"))
	a.ACR = acr.New(cfg.Azure.TenantID, cfg.Azure.ClientID, cfg.Azure.FederatedTokenFile,
		cfg.Azure.AuthorityHost, cfg.ACRTokenScope, cfg.ACRRegistries, cfg.ACRAuthStrict, httpClient, log.With("component", "acr"))
	a.Runner = runner.New(cfg, a.GH, a.ACR, opts.BaseEnv, log.With("component", "runner"))
	if !cfg.DB.Enabled {
		a.Queue = memQueue{queue.New(cfg.Concurrency, a.execute, log.With("component", "queue"))}
	}
	return a
}

func (a *App) execute(job queue.Job, slot int) error {
	switch job.Kind {
	case "repo":
		return a.Runner.Run(runner.RunOpts{
			InstallationID: job.InstallationID,
			Repositories:   []string{job.Repo},
			Slot:           slot,
			Reason:         job.Reason,
		})

	case "installation":
		return a.Runner.Run(runner.RunOpts{InstallationID: job.InstallationID, Slot: slot, Reason: job.Reason})

	// Full sweep: autodiscover across every installation of the app. With
	// persistence the sweep is exploded into one durable per-installation job
	// each — SKIP LOCKED then spreads them across replicas and worker slots,
	// and a pod death loses one installation, not the whole sweep. Without
	// persistence the sweep runs installations sequentially in this slot.
	case "full":
		installations, err := a.GH.ListInstallations()
		if err != nil {
			return err
		}
		if a.Store != nil {
			return a.expandFullSweep(job, installations)
		}
		a.Log.Info("starting full sweep", "installations", len(installations))
		var failures []int64
		for _, inst := range installations {
			if a.stopping.Load() {
				a.Log.Warn("shutdown in progress, aborting remaining sweep")
				break
			}
			if inst.SuspendedAt != nil {
				a.Log.Info("skipping suspended installation", "installationId", inst.ID)
				continue
			}
			if err := a.Runner.Run(runner.RunOpts{InstallationID: inst.ID, Slot: slot, Reason: job.Reason}); err != nil {
				failures = append(failures, inst.ID)
				a.Log.Error("sweep failed for installation", "installationId", inst.ID, "error", err.Error())
			}
		}
		if len(failures) > 0 {
			return fmt.Errorf("full sweep failed for installation(s): %v", failures)
		}
		return nil

	default:
		return fmt.Errorf("unknown job kind: %s", job.Kind)
	}
}

// expandFullSweep enqueues one durable installation job per (non-suspended)
// installation; the "full" job itself then completes immediately.
func (a *App) expandFullSweep(job queue.Job, installations []ghapp.Installation) error {
	var failed []int64
	enqueued := 0
	for _, inst := range installations {
		if inst.SuspendedAt != nil {
			a.Log.Info("skipping suspended installation", "installationId", inst.ID)
			continue
		}
		_, err := a.Queue.Enqueue(queue.Job{
			Key:            "installation:" + strconv.FormatInt(inst.ID, 10),
			Kind:           "installation",
			InstallationID: inst.ID,
			Reason:         job.Reason,
			Priority:       job.Priority, // sweeps stay batch; webhooks overtake them
		})
		if err != nil {
			failed = append(failed, inst.ID)
			continue
		}
		enqueued++
	}
	a.Log.Info("full sweep expanded into installation jobs", "enqueued", enqueued, "reason", job.Reason)
	if len(failed) > 0 {
		return fmt.Errorf("full sweep could not enqueue installation(s): %v", failed)
	}
	return nil
}

func (a *App) Ready() bool { return a.ready.Load() }

// DBReady pings the database when persistence is enabled (readiness probe:
// with the database down, enqueues would fail — shed webhook traffic
// visibly). Liveness (/healthz) must never depend on this.
func (a *App) DBReady() error {
	if a.Store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return a.Store.Ping(ctx)
}

// Init validates GitHub App credentials, (best-effort) ACR access, and — when
// configured — connects the database, applies the schema, and starts the queue.
func (a *App) Init() error {
	if _, err := a.GH.GetApp(); err != nil {
		return err
	}
	// Pre-warm the bot user id so webhook loop prevention is rename-proof
	// from the first delivery. Best effort: with zero installations it cannot
	// resolve yet, and login matching still covers loop prevention.
	if _, err := a.GH.BotUserID(); err != nil {
		a.Log.Warn("could not resolve bot user id; webhook loop prevention falls back to login matching", "error", err.Error())
	}
	if len(a.Cfg.ACRRegistries) > 0 {
		a.ACR.Validate()
	}
	if a.Cfg.DB.Enabled {
		if err := a.initStore(); err != nil {
			return fmt.Errorf("initializing job persistence: %w", err)
		}
	}
	a.ready.Store(true)
	return nil
}

func (a *App) initStore() error {
	pgq := a.pgqOpts
	if pgq.Retention == 0 {
		pgq.Retention = time.Duration(a.Cfg.DB.RetentionDays) * 24 * time.Hour
	}
	pgq = pgq.WithDefaults()
	log := a.Log.With("component", "store")

	// Retry briefly: CNPG failovers and fresh clusters make short connection
	// gaps normal. Beyond that, crash-looping is the idiomatic k8s answer.
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	var st *store.Store
	for {
		var err error
		st, err = store.Connect(ctx, a.Cfg.DB.URL, a.Cfg.Concurrency+4, log)
		if err == nil {
			break
		}
		log.Warn("database not reachable yet, retrying", "error", err.Error())
		select {
		case <-ctx.Done():
			return err
		case <-time.After(3 * time.Second):
		}
	}
	if err := st.EnsureSchema(ctx); err != nil {
		st.Close()
		return err
	}
	// Startup maintenance: repair rows orphaned by a previous crash and apply
	// retention before the periodic timers take over.
	if n, err := st.RecoverStale(ctx, pgq.StaleAfter); err != nil {
		log.Warn("startup stale job recovery failed", "error", err.Error())
	} else if n > 0 {
		log.Warn("recovered stale running jobs from a previous pod", "count", n)
	}
	if _, _, err := st.Prune(ctx, pgq.Retention); err != nil {
		log.Warn("startup history prune failed", "error", err.Error())
	}

	a.Store = st
	a.Queue = pgqueue.New(st, a.Cfg.Concurrency, a.execute, a.killed.Load, a.hostname,
		pgq, a.Log.With("component", "queue"))
	a.Log.Info("job persistence enabled", "retentionDays", a.Cfg.DB.RetentionDays)
	return nil
}

func (a *App) EnqueueFullSweep(reason string) (string, error) {
	return a.Queue.Enqueue(queue.Job{Key: "full", Kind: "full", Reason: reason})
}

type Queued struct {
	Key    string `json:"key"`
	Result string `json:"result"`
}

// ErrRepoResolve marks a failure to resolve a repository's installation (the
// App is most likely not installed on it), so the HTTP layer can distinguish
// it from an enqueue failure.
var ErrRepoResolve = errors.New("cannot resolve installation for repository")

// EnqueueRepo enqueues an interactive run for one repository — the
// /trigger/repo endpoint's analogue of a webhook repo job.
func (a *App) EnqueueRepo(repo, reason string) (Queued, error) {
	installationID, err := a.GH.FindInstallationForRepo(repo)
	if err != nil {
		return Queued{}, fmt.Errorf("%w %s: %v", ErrRepoResolve, repo, err)
	}
	job := queue.Job{
		Key:            hook.RepoKey(repo),
		Kind:           "repo",
		Repo:           repo,
		InstallationID: installationID,
		Reason:         reason,
		Priority:       queue.PriorityInteractive,
	}
	result, err := a.Queue.Enqueue(job)
	if err != nil {
		return Queued{}, fmt.Errorf("enqueue %s: %w", job.Key, err)
	}
	return Queued{Key: job.Key, Result: result}, nil
}

// HandleWebhook handles a verified webhook delivery. It resolves the
// installation via the API if the payload lacks one (defensive; App
// deliveries include it). A non-nil error means an enqueue failed (database
// unavailable): the caller should answer 500 so the delivery shows up as
// failed in GitHub — already-enqueued jobs from the same delivery are
// returned too and coalesce harmlessly on redelivery.
func (a *App) HandleWebhook(event string, payload *hook.Payload) ([]Queued, error) {
	var bot hook.Bot
	if login, err := a.GH.BotLogin(); err != nil {
		a.Log.Warn("could not determine bot login for sender filtering", "error", err.Error())
	} else {
		bot.Login = login
	}
	if id, err := a.GH.BotUserID(); err != nil {
		// Init already warned; the login match still applies.
		a.Log.Debug("bot user id unavailable, matching by login only", "error", err.Error())
	} else {
		bot.ID = id
	}
	jobs := hook.MapToJobs(event, payload, bot, hook.Config{
		Push:           hook.PushTrigger{Mode: a.Cfg.PushTrigger, ExtraPatterns: a.Cfg.PushTriggerPatterns},
		BranchPrefixes: a.Cfg.WebhookBranchPrefixes,
		CheckTrigger:   a.Cfg.CheckTrigger,
	})
	queued := make([]Queued, 0, len(jobs))
	for _, job := range jobs {
		if job.Kind == "repo" && job.InstallationID == 0 {
			id, err := a.GH.FindInstallationForRepo(job.Repo)
			if err != nil {
				a.Log.Error("cannot resolve installation for repository, dropping job", "repo", job.Repo, "error", err.Error())
				continue
			}
			job.InstallationID = id
		}
		result, err := a.Queue.Enqueue(job)
		if err != nil {
			return queued, fmt.Errorf("enqueue %s: %w", job.Key, err)
		}
		queued = append(queued, Queued{Key: job.Key, Result: result})
	}
	return queued, nil
}

// Stop stops starting new work (queue drains, sweep loops abort).
func (a *App) Stop() {
	a.stopping.Store(true)
	a.Queue.Stop()
}

// Shutdown SIGTERMs currently running renovate processes. Failures after this
// point are recorded as interrupted (the kill is ours, not the job's).
func (a *App) Shutdown() {
	a.stopping.Store(true)
	a.killed.Store(true)
	a.Runner.Shutdown()
}

// Close releases the database pool (call last, after the queue is idle).
func (a *App) Close() {
	if a.Store != nil {
		a.Store.Close()
	}
}
