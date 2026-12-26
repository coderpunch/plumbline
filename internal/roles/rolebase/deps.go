// Package rolebase holds what the three role packages share: the
// dependencies of a role (Deps), the component logger (Spec 10.6) and the
// start and stop steps of a process (Process): the metrics of all roles, the
// probes, the listeners, the database pool and the stop order.
//
// The role packages are internal/roles/webhookrole, apirole and
// controllerrole. Each is its own package, so that the import boundary of
// the controller (ST-15) is a property of one package.
package rolebase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/client-go/kubernetes"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/server"
)

// Deps are the inputs of one role. cmd/plumbline fills them from the
// process; the tests put in a scratch database, the fake GitHub API and the
// fake clientset.
type Deps struct {
	// Config is the loaded configuration of the role (config.Load); the
	// start checks of Spec 9.8 passed. Required.
	Config *config.Config
	// Log is the component logger (NewLogger). Required.
	Log *slog.Logger
	// Version and Revision are the build values of plumbline_build_info
	// (Spec 10.4.2) and of the Plumbline-Version header.
	Version, Revision string
	// ConfigSHA256 is the SHA-256 of the configuration file that the role
	// read (plumbline_config_info, Spec 10.4.2, Spec 10.6 rule 4).
	ConfigSHA256 string
	// Replica is the Pod name: the log field replica and the first part of
	// the lease holder (Spec 3.4.1). Default: the host name.
	Replica string
	// Registry is the metrics registry of port 9090; nil gives a new one.
	Registry *prometheus.Registry
	// OpenPool opens the database pool of the role (store.Open with the PG*
	// variables, Spec 3.1.1). Required for the roles with a database.
	OpenPool func(ctx context.Context) (*pgxpool.Pool, error)
	// MigrateConnString is the connection of the migration step of the
	// controller as plumbline_migrate (Spec 3.7.2). "" gives
	// "user=plumbline_migrate" over the PG* variables: the pgpass file of
	// the controller has both lines (Spec 12.2).
	MigrateConnString string
	// Platform is the platform adapter (Spec 4.1.1); nil gives the GitHub
	// factory of the configuration, made by Start after the metrics of all
	// roles, so that it counts plumbline_github_requests_total.
	Platform platform.Factory
	// Kube is the clientset of the controller (I-09); nil gives the
	// in-cluster clientset.
	Kube kubernetes.Interface
	// HTTPClient is the outbound client of the controller (GitHub and the
	// registry); nil gives server.HTTPClient of the client HTTPS options
	// (Spec 11.8.3).
	HTTPClient *http.Client
	// Images is the image check of the controller (Spec 5.3.2); nil gives
	// the registry check of controllerrole.
	Images dispatch.Images
	// ReadFile reads the tenant files and the CA file; default os.ReadFile.
	ReadFile func(string) ([]byte, error)
	// Now is the clock of the status and the boot time; default time.Now.
	Now func() time.Time
	// Addr gives the listen address of a listener with its configured
	// port; default ":<port>". Tests pass "127.0.0.1:0".
	Addr func(listener string, port int) string
	// OnListen is called with the bound address of each listener; optional.
	OnListen func(listener string, addr net.Addr)
	// DepotDial is the test seam of the connections of plumbline-api and
	// the controller to the depot-http replicas (Spec 7.4 admin calls,
	// Spec 6.7 probe): the tests send the Pod names to their in-process
	// replicas. nil dials the address. No configuration key sets it.
	DepotDial func(ctx context.Context, network, addr string) (net.Conn, error)
	// RemediateSpoolDir is the test seam of the spool directory of the OSV
	// export in the remediate-scan task of plumbline-api (Spec 4.11.3: the
	// emptyDir at /var/lib/plumbline/remediate-spool). "" gives that path.
	// No configuration key sets it.
	RemediateSpoolDir string
	// Redactor is the redacting writer under Log (NewRedactWriter). The
	// controller adds to it each token that it mints for a job and each job
	// API token (Spec 10.6 rule 5, D-8). Optional: nil adds nothing.
	Redactor *RedactWriter
	// WrapSink is the test seam of the event sinks of plumbline-api (Spec
	// 7.9): each sink of events.sinks goes through it once it is built, so
	// a test can hold the Close of a sink at the stop (Spec 10.1). The
	// publisher sorts the sinks by Name. nil keeps the sinks. No
	// configuration key sets it.
	WrapSink func(events.Sink) events.Sink
}

// ErrMissingDeps is the error of a role without Config, Log or OpenPool.
var ErrMissingDeps = errors.New("roles: Config, Log and OpenPool are required")

// Defaults checks the required fields and fills the defaults that need no
// network.
func (d *Deps) Defaults() error {
	if d.Config == nil || d.Log == nil || (d.Config.Process.Role.HasDatabase() && d.OpenPool == nil) {
		return ErrMissingDeps
	}
	if d.Replica == "" {
		h, err := os.Hostname()
		if err != nil || h == "" {
			h = "plumbline"
		}
		d.Replica = h
	}
	if d.Registry == nil {
		d.Registry = prometheus.NewRegistry()
	}
	if d.ReadFile == nil {
		d.ReadFile = os.ReadFile
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Addr == nil {
		d.Addr = func(_ string, port int) string { return ":" + strconv.Itoa(port) }
	}
	if d.HTTPClient == nil {
		c, err := server.HTTPClient(d.Config.Process.ClientHTTPS, d.Log)
		if err != nil {
			return err
		}
		d.HTTPClient = c
	}
	return nil
}

// NewPlatform returns the platform factory of the configuration (Spec
// 4.1.1): GitHub before M7 (CHK-02). MinJobTokenLife is check 4 of Spec
// 5.5.2: activeDeadlineSeconds of the longest job timeout of the
// configuration plus limits.maxPending. requests, if not nil, counts each
// call of the controller client: plumbline_github_requests_total{endpoint,
// code}, curried with the role (Spec 10.4.2, D-7).
func NewPlatform(cfg *config.Config, version string, client *http.Client, log *slog.Logger,
	requests *prometheus.CounterVec) (platform.Factory, error) {
	if cfg.Platform.Type != "" {
		if err := platform.CheckAvailable(platform.Kind(cfg.Platform.Type)); err != nil {
			return nil, fmt.Errorf("roles: %w (CHK-02)", err) // Spec 4.1.1
		}
	}
	deadline, err := jobpod.ActiveDeadlineSeconds(MaxJobTimeoutMinutes(cfg))
	if err != nil {
		return nil, err
	}
	return github.NewFactory(github.Options{
		Endpoint:              string(cfg.Platform.Endpoint),
		Version:               version,
		RebasePaginationLinks: cfg.GitHub.RebasePaginationLinks,
		MinJobTokenLife:       time.Duration(deadline)*time.Second + cfg.Limits.MaxPending,
		HTTPClient:            client,
		Logger:                log.With("component", "github"),
		Observe:               observeRequests(requests),
	})
}

// observeRequests is the github.Options.Observe hook of the counter, or nil.
func observeRequests(requests *prometheus.CounterVec) func(endpoint, code string) {
	if requests == nil {
		return nil
	}
	return func(endpoint, code string) { requests.WithLabelValues(endpoint, code).Inc() }
}

// MaxJobTimeoutMinutes is the largest effective jobTimeoutMinutes of the
// configuration: limits, each pool and each repository rule (Spec 5.6.3).
func MaxJobTimeoutMinutes(cfg *config.Config) int {
	m := cfg.Limits.JobTimeoutMinutes
	for _, p := range cfg.Pools {
		m = max(m, p.JobTimeoutMinutes)
	}
	for _, r := range cfg.RepositoryRules {
		if r.JobTimeoutMinutes != nil {
			m = max(m, *r.JobTimeoutMinutes)
		}
	}
	return m
}

// ControllerCredentials returns the App credentials of the configuration
// (Spec 4.1.2).
func ControllerCredentials(cfg *config.Config) platform.ControllerCredentials {
	return platform.ControllerCredentials{
		GitHubAppID:        int64(cfg.GitHub.AppID),
		GitHubAppKeyFile:   string(cfg.GitHub.AppKeyFile),
		GitHubBotUserID:    int64(cfg.GitHub.BotUserID),
		GitHubComTokenFile: string(cfg.GitHub.GitHubComTokenFile),
	}
}
