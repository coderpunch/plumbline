// Package runner spawns the renovate CLI with a computed environment:
//
//   - a fresh GitHub App installation token (RENOVATE_TOKEN)
//   - registry credentials injected as RENOVATE_HOST_RULES: statically
//     configured registries (REGISTRY_<N>_*, basic credentials) plus fresh
//     ACR workload-identity tokens
//   - a per-worker-slot RENOVATE_BASE_DIR so concurrent runs don't collide,
//     with a shared RENOVATE_CACHE_DIR for package cache reuse
//
// Inherited RENOVATE_* environment variables pass through;
// RENOVATE_HOST_RULES is merged rather than replaced.
package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coderpunch/plumbline/internal/acr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/ghapp"
	"github.com/coderpunch/plumbline/internal/registry"
)

// MergeHostRules appends extra rules to a user-provided JSON array of
// hostRules (which config.Load has already validated).
func MergeHostRules(existingJSON string, extra []registry.HostRule, log *slog.Logger) string {
	var rules []json.RawMessage
	if existingJSON != "" {
		if err := json.Unmarshal([]byte(existingJSON), &rules); err != nil {
			log.Warn("RENOVATE_HOST_RULES from environment is not a JSON array; ignoring it")
			rules = nil
		}
	}
	for _, rule := range extra {
		raw, _ := json.Marshal(rule)
		rules = append(rules, raw)
	}
	merged, _ := json.Marshal(rules)
	return string(merged)
}

type Runner struct {
	cfg     *config.Config
	gh      *ghapp.Client
	acr     *acr.Auth
	log     *slog.Logger
	baseEnv []string // os.Environ() in production; injectable for tests

	mu      sync.Mutex
	active  map[*exec.Cmd]struct{}
	stopped bool
}

type RunOpts struct {
	InstallationID int64
	Repositories   []string // nil => autodiscover
	Slot           int
	Reason         string
}

func New(cfg *config.Config, gh *ghapp.Client, acrAuth *acr.Auth, baseEnv []string, log *slog.Logger) *Runner {
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	return &Runner{
		cfg:     cfg,
		gh:      gh,
		acr:     acrAuth,
		log:     log,
		baseEnv: baseEnv,
		active:  map[*exec.Cmd]struct{}{},
	}
}

func (r *Runner) Run(opts RunOpts) error {
	target := "<autodiscover>"
	if len(opts.Repositories) > 0 {
		target = strings.Join(opts.Repositories, ",")
	}
	log := r.log.With("installationId", opts.InstallationID, "target", target, "reason", opts.Reason, "slot", opts.Slot)

	// Cheap early exit during shutdown — skips the token mint and ACR exchanges.
	r.mu.Lock()
	stopped := r.stopped
	r.mu.Unlock()
	if stopped {
		return errors.New("runner is shutting down, refusing to start renovate")
	}

	// Fresh token: installation tokens live 1h and this run may take most of it.
	token, err := r.gh.InstallationToken(opts.InstallationID, true)
	if err != nil {
		return fmt.Errorf("minting installation token: %w", err)
	}
	// Static registries first, ACR second: for renovate, later rules win on
	// conflict, and config.Load already rejects a host in both sources.
	hostRules := staticHostRules(r.cfg.Registries)
	acrRules, err := r.acr.BuildHostRules()
	if err != nil {
		return err
	}
	hostRules = append(hostRules, acrRules...)

	env := envToMap(r.baseEnv)
	// Renovate only needs RENOVATE_TOKEN — don't leak orchestrator secrets
	// into a process that executes against tenant repositories.
	delete(env, "GITHUB_APP_PRIVATE_KEY")
	delete(env, "GITHUB_APP_PRIVATE_KEY_PATH")
	delete(env, "GITHUB_WEBHOOK_SECRET")
	delete(env, "TRIGGER_TOKEN")
	// Job-persistence credentials: the PG prefix sweep covers every libpq-style
	// variable pgx reads (PGPASSWORD, PGPASSFILE, PGSERVICE*, ...). Registry
	// credentials reach renovate only inside RENOVATE_HOST_RULES, never raw.
	delete(env, "DATABASE_URL")
	delete(env, "JOB_HISTORY_RETENTION_DAYS")
	for k := range env {
		if strings.HasPrefix(k, "PG") || strings.HasPrefix(k, "REGISTRY_") {
			delete(env, k)
		}
	}

	env["RENOVATE_PLATFORM"] = "github"
	env["RENOVATE_ENDPOINT"] = r.cfg.GithubAPIURL
	// Renovate detects ghs_ installation tokens and autodetects the bot's
	// username/gitAuthor (correct noreply domain incl. ghe.com since
	// 43.170.20) — don't compute gitAuthor here; RENOVATE_GIT_AUTHOR passes
	// through if set.
	env["RENOVATE_TOKEN"] = token
	if len(opts.Repositories) > 0 {
		repos, _ := json.Marshal(opts.Repositories)
		env["RENOVATE_AUTODISCOVER"] = "false"
		env["RENOVATE_REPOSITORIES"] = string(repos)
	} else {
		env["RENOVATE_AUTODISCOVER"] = "true"
		delete(env, "RENOVATE_REPOSITORIES")
	}
	if len(hostRules) > 0 {
		env["RENOVATE_HOST_RULES"] = MergeHostRules(env["RENOVATE_HOST_RULES"], hostRules, log)
	}
	env["RENOVATE_BASE_DIR"] = filepath.Join(r.cfg.BaseDir, "worker-"+strconv.Itoa(opts.Slot))
	if env["RENOVATE_CACHE_DIR"] == "" {
		env["RENOVATE_CACHE_DIR"] = filepath.Join(r.cfg.BaseDir, "cache")
	}
	if env["LOG_LEVEL"] == "" {
		env["LOG_LEVEL"] = r.cfg.LogLevel
	}

	for _, dir := range []string{env["RENOVATE_BASE_DIR"], env["RENOVATE_CACHE_DIR"]} {
		if err := os.MkdirAll(dir, 0o775); err != nil {
			return fmt.Errorf("creating %s: %w", dir, err)
		}
	}

	log.Info("starting renovate")
	started := time.Now()
	err = r.spawn(env, log)
	if err != nil {
		return fmt.Errorf("%w after %s", err, time.Since(started).Round(time.Second))
	}
	log.Info("renovate finished", "duration", time.Since(started).Round(time.Second))
	return nil
}

func (r *Runner) spawn(env map[string]string, log *slog.Logger) error {
	cmd := exec.Command(r.cfg.RenovateBinary)
	cmd.Env = mapToEnv(env)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	// Start under the mutex so Shutdown can never miss a process: either it
	// sets stopped before we get here (no spawn), or the cmd is in r.active.
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return errors.New("runner is shutting down, refusing to start renovate")
	}
	if err := cmd.Start(); err != nil {
		r.mu.Unlock()
		return fmt.Errorf("failed to spawn %s: %w", r.cfg.RenovateBinary, err)
	}
	r.active[cmd] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.active, cmd)
		r.mu.Unlock()
	}()

	var timer *time.Timer
	if r.cfg.JobTimeout > 0 {
		timer = time.AfterFunc(r.cfg.JobTimeout, func() {
			log.Error("renovate run timed out, sending SIGTERM", "timeout", r.cfg.JobTimeout)
			_ = cmd.Process.Signal(syscall.SIGTERM)
			time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
		})
		defer timer.Stop()
	}

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("renovate exited with %v", err)
	}
	return nil
}

// Shutdown forwards SIGTERM to running renovate processes and prevents new
// ones from starting (graceful pod shutdown). Sticky: a Run already past its
// stopping checks will fail at spawn time instead of launching an orphan.
func (r *Runner) Shutdown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	for cmd := range r.active {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
	}
}

// staticHostRules maps configured credentials to hostRules. With a username
// the credential is basic auth; without one it becomes a bearer token —
// renovate's docker auth ignores a password-only rule (it requires BOTH
// fields for basic auth), which would silently mean anonymous pulls.
func staticHostRules(creds []config.RegistryCredential) []registry.HostRule {
	rules := make([]registry.HostRule, 0, len(creds))
	for _, c := range creds {
		rule := registry.HostRule{HostType: c.HostType, MatchHost: c.Host}
		if c.Username != "" {
			rule.Username, rule.Password = c.Username, c.Password
		} else {
			rule.Token = c.Password
		}
		rules = append(rules, rule)
	}
	return rules
}

func envToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func mapToEnv(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}
