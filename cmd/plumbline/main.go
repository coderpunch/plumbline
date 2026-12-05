// Command plumbline is the one binary of the Plumbline control plane
// (Spec 2.2, Spec 10.9.1). PLUMBLINE_ROLE selects the role: webhook, api,
// controller or depot-http. The commands:
//
//	plumbline                           run the role of PLUMBLINE_ROLE
//	plumbline config check --file PATH  check a configuration file without its secret files (Spec 9.8)
//	plumbline migrate                   run the migration step by hand (Spec 3.7.2)
//	plumbline depot kv-keys --domain ID count the depot-kv keys of a trust domain (Spec 6.10 step 9)
//	plumbline version                   print the version
//
// Exit codes: 0 after a clean stop (SIGTERM or SIGINT), 1 when the start or
// the role fails (the configuration report of Spec 9.8 included), 2 for a
// wrong command line.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/kvadmin"
	"github.com/coderpunch/plumbline/internal/memlimit"
	"github.com/coderpunch/plumbline/internal/roles"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/store"
)

// version and revision are set by the build: -X main.version=<version>
// -X main.revision=<git sha> (Dockerfile, Spec 10.4.2 plumbline_build_info).
var version, revision string

// Exit codes of the process.
const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
)

const usage = `Usage:
  plumbline                            run the role of PLUMBLINE_ROLE (webhook, api, controller)
  plumbline config check --file PATH   check a configuration file without its secret files
  plumbline migrate                    run the database migrations as the current PGUSER
  plumbline depot kv-keys --domain ID  count the depot-kv keys of a trust domain by namespace
  plumbline version                    print the version
`

// startRetry is how long a role retries its first database connection
// (Spec 3.1.1: 45 s). The tests shorten it.
var startRetry = store.DefaultStartRetry

// kubeClient is the clientset of plumbline-controller; nil gives the
// in-cluster clientset (I-09). The tests set a fake one, so the controller
// starts through run() without a cluster (IT-03).
var kubeClient kubernetes.Interface

func main() {
	os.Exit(run(context.Background(), os.Args[1:], processEnv(), os.Stdout, os.Stderr))
}

// env is the environment of the process: the lookup and the names.
type env struct {
	getenv  func(string) string
	environ []string
}

func processEnv() env { return env{getenv: os.Getenv, environ: os.Environ()} }

func buildVersion() string {
	if version == "" {
		return "dev"
	}
	return version
}

func buildRevision() string {
	if revision == "" {
		return "unknown"
	}
	return revision
}

// run is main without the process exit, for the tests.
func run(ctx context.Context, args []string, e env, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return serve(ctx, e, stdout, stderr)
	}
	switch args[0] {
	case "serve":
		if len(args) != 1 {
			break
		}
		return serve(ctx, e, stdout, stderr)
	case "config":
		if len(args) == 4 && args[1] == "check" && args[2] == "--file" {
			return configCheck(args[3], stdout, stderr)
		}
	case "migrate":
		if len(args) == 1 {
			return migrateCmd(ctx, e, stdout, stderr)
		}
	case "depot":
		if len(args) >= 2 && args[1] == "kv-keys" {
			return kvadmin.RunKVKeys(ctx, args[2:], e.getenv, stdout, stderr)
		}
	case "version":
		if len(args) == 1 {
			_, _ = fmt.Fprintf(stdout, "plumbline %s (%s)\n", buildVersion(), buildRevision())
			return exitOK
		}
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(stdout, usage)
		return exitOK
	}
	_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n%s", strings.Join(args, " "), usage)
	return exitUsage
}

// configCheck is `plumbline config check --file <path>`: all checks without
// the secret files and without the environment (Spec 9.8).
func configCheck(path string, stdout, stderr io.Writer) int {
	problems := config.CheckFile(path)
	for _, p := range config.Warnings(problems) {
		_, _ = fmt.Fprintln(stdout, p.String())
	}
	if err := config.Err(problems); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFail
	}
	_, _ = fmt.Fprintf(stdout, "%s: ok\n", path)
	return exitOK
}

// migrateCmd is `plumbline migrate`: the steps of Spec 3.7.2 on the PG*
// variables. The operator sets PGUSER=plumbline_migrate. The connection
// rules of CHK-17 apply before it connects (Spec 3.1.1, Spec 9.3).
func migrateCmd(ctx context.Context, e env, stdout, stderr io.Writer) int {
	if err := config.Err(config.CheckDatabaseEnv(e.getenv, e.environ)); err != nil {
		_, _ = fmt.Fprintln(stderr, "migrate:", err)
		return exitFail
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	res, err := store.Migrate(ctx, appName(e, "plumbline-migrate"), buildVersion())
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "migrate:", err)
		return exitFail
	}
	_, _ = fmt.Fprintf(stdout, "migrations applied: %v; schema version %d\n", res.Applied, res.State.Version)
	return exitOK
}

// appName returns the connection settings that add application_name, unless
// PGAPPNAME sets it (Spec 3.1.1: PGAPPNAME plumbline-<role>). The other
// settings come from the PG* variables.
func appName(e env, name string, extra ...string) string {
	parts := append([]string(nil), extra...)
	if e.getenv("PGAPPNAME") == "" {
		parts = append(parts, "application_name="+name)
	}
	return strings.Join(parts, " ")
}

// serve runs the role of PLUMBLINE_ROLE until SIGTERM or SIGINT.
func serve(ctx context.Context, e env, stdout, stderr io.Writer) int {
	role, err := config.ParseRole(e.getenv(config.EnvRole))
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFail
	}
	// The start checks of Spec 9.8: all problems in one report.
	path := config.ConfigPath(e.getenv)
	cfg, problems := config.LoadWith(path, config.Options{Role: role, Getenv: e.getenv, Environ: e.environ,
		RenovateSchema: config.RenovateStructure}) // Spec 9.5 check 1
	if err := config.Err(problems); err != nil {
		for _, p := range config.Warnings(problems) {
			_, _ = fmt.Fprintln(stderr, p.String())
		}
		_, _ = fmt.Fprintln(stderr, err)
		return exitFail
	}

	replica, _ := os.Hostname()
	out, log := componentLog(stdout, role, cfg, replica)
	for _, p := range config.Warnings(problems) {
		log.Warn("configuration warning", "problem", p.String())
	}
	// Spec 10.2.3: the soft memory limit of the Go runtime, from the
	// memory limit of the container, unless GOMEMLIMIT sets it.
	if limit, container := memlimit.Set(e.getenv, os.ReadFile); limit > 0 {
		log.Info("soft memory limit set", "limit_bytes", limit, "container_limit_bytes", container)
	}
	sum, err := fileSHA256(path)
	if err != nil {
		log.Error("reading the configuration file for its checksum failed", "error", err.Error())
		return exitFail
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	name := "plumbline-" + string(role)
	d := roles.Deps{
		Config: cfg, Log: log, Redactor: out, Version: buildVersion(), Revision: buildRevision(),
		ConfigSHA256: sum, Replica: replica,
		OpenPool: func(ctx context.Context) (*pgxpool.Pool, error) {
			return store.Open(ctx, store.Options{
				ConnString: appName(e, name), MaxConns: int32(cfg.Database.MaxConnections),
				IAMAuth: cfg.Database.IAMAuth, StartRetry: startRetry, Log: log,
			})
		},
		MigrateConnString: appName(e, name, "user=plumbline_migrate"),
		Kube:              kubeClient,
	}
	start := time.Now()
	if err := roles.Run(ctx, role, d); err != nil {
		log.Error("the role stopped with an error", "error", err.Error())
		return exitFail
	}
	log.Info("stopped", "uptime_s", int(time.Since(start).Seconds()))
	return exitOK
}

// componentLog builds the component log of the role (Spec 10.6): JSON lines
// on stdout through log/slog (rule 1) with role, version and replica (rule
// 2); the values of the secret files of the role never reach it (rule 5).
// The client-go informers and reflectors of the controller log through klog,
// whose default output is text on stderr. klog thus goes through the same
// logger, with no output of its own. A klog warning has the slog level INFO,
// because klog gives a logr logger only info and error lines.
func componentLog(stdout io.Writer, role config.Role, cfg *config.Config, replica string) (*rolebase.RedactWriter, *slog.Logger) {
	out := rolebase.NewRedactWriter(stdout, rolebase.SecretValues(cfg.Secrets)...)
	log := rolebase.NewLogger(out, rolebase.LogOptions{
		Role: role, Version: buildVersion(), Replica: replica,
		Level: cfg.Process.LogLevel, Format: cfg.Process.LogFormat,
	})
	klog.SetSlogLogger(log)
	return out, log
}

// fileSHA256 is the SHA-256 of the configuration file (Spec 10.4.2
// plumbline_config_info, Spec 10.6 rule 4).
func fileSHA256(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}
