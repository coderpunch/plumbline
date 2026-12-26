package roles_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/roles"
	"github.com/coderpunch/plumbline/internal/store"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

const testImage = "ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var webhookSecret = strings.Repeat("w", 40)

// fixture holds the files and the environment of one test fleet: the
// configuration file, the secret files of each role and the job API
// certificate.
// rbacToken is the classic token of the platform user of the api metrics
// test (Spec 8.4).
const rbacToken = "ghp_rolesRBAC000000000000000000000000000"

type fixture struct {
	dir  string
	gh   *ghfake.Server
	env  map[string]string
	yaml string
}

func newFixture(t *testing.T, extraYAML string) *fixture {
	t.Helper()
	dir := t.TempDir()
	gh := ghfake.New(t, ghfake.Config{})
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	certFile, keyFile, caPEM := selfSigned(t, dir)
	f := &fixture{dir: dir, gh: gh, env: map[string]string{
		"PLUMBLINE_DEV_MODE":                    "true",
		"PGSSLMODE":                             "disable",
		"PLUMBLINE_GITHUB_APP_KEY_FILE":         gh.WriteKeyFile(t, dir),
		"PLUMBLINE_WEBHOOK_SECRET_FILE":         write("webhook-secret", webhookSecret+"\n"),
		"PLUMBLINE_API_SERVER_SECRET_FILE":      write("server-secret", strings.Repeat("a", 40)+"\n"),
		"PLUMBLINE_VALKEY_ADMIN_PASSWORD_FILE":  write("valkey", strings.Repeat("v", 40)+"\n"),
		"PLUMBLINE_DEPOT_HTTP_ADMIN_TOKEN_FILE": write("depot-token", strings.Repeat("d", 40)+"\n"),
		"PLUMBLINE_SERVER_JOB_API_CERT_FILE":    certFile,
		"PLUMBLINE_SERVER_JOB_API_KEY_FILE":     keyFile,
		"PLUMBLINE_SERVER_INTERNAL_CA_FILE":     write("ca.crt", string(caPEM)),
	}}
	f.yaml = fmt.Sprintf(`schemaVersion: 1
platform:
  type: github
  endpoint: %s
github:
  appId: %d
tenants:
  - id: coderpunch
    orgs: [coderpunch]
pools:
  - name: default
    image: %s
%s`, gh.Endpoint(), gh.AppID(), testImage, extraYAML)
	f.env["PLUMBLINE_CONFIG_FILE"] = write("config.yaml", f.yaml)
	return f
}

// load runs the configuration load of the role with the fixture environment
// (Spec 9.8).
func (f *fixture) load(t *testing.T, role config.Role) *config.Config {
	t.Helper()
	environ := make([]string, 0, len(f.env))
	for k, v := range f.env {
		environ = append(environ, k+"="+v)
	}
	cfg, problems := config.LoadWith(f.env["PLUMBLINE_CONFIG_FILE"], config.Options{
		Role: role, Getenv: func(k string) string { return f.env[k] }, Environ: environ,
	})
	if cfg == nil {
		t.Fatalf("config load of %s: %v", role, problems)
	}
	return cfg
}

// running is one role started by start.
type running struct {
	// mu guards addrs: OnListen writes it from the goroutine of the role,
	// also after start returns (the api role binds job-api only after the
	// schema wait), while the test reads it through url.
	mu    sync.Mutex
	addrs map[string]string
	done  chan error
	stop  context.CancelFunc
	log   *bytes.Buffer
}

type syncBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

// start runs role on the scratch database u with the listeners on
// 127.0.0.1 and waits until each listener of want is bound.
func start(t *testing.T, role config.Role, d roles.Deps, want ...string) *running {
	t.Helper()
	r := &running{addrs: map[string]string{}, done: make(chan error, 1), log: &bytes.Buffer{}}
	bound := make(chan struct{}, 8)
	d.Addr = func(string, int) string { return "127.0.0.1:0" }
	d.OnListen = func(name string, a net.Addr) {
		r.mu.Lock()
		r.addrs[name] = a.String()
		r.mu.Unlock()
		bound <- struct{}{}
	}
	sb := &syncBuffer{}
	if d.Log == nil {
		d.Log = slog.New(slog.NewJSONHandler(sb, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	if d.Version == "" {
		d.Version = "1.0.0-test"
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.stop = cancel
	go func() { r.done <- roles.Run(ctx, role, d) }()
	deadline := time.After(20 * time.Second)
	for {
		r.mu.Lock()
		all := true
		for _, w := range want {
			if _, ok := r.addrs[w]; !ok {
				all = false
			}
		}
		r.mu.Unlock()
		if all {
			break
		}
		select {
		case <-bound:
		case err := <-r.done:
			t.Fatalf("%s stopped at the start: %v\n%s", role, err, sb.String())
		case <-deadline:
			t.Fatalf("%s: the listeners %v did not start", role, want)
		}
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-r.done:
			if err != nil {
				t.Errorf("%s stopped with an error: %v\n%s", role, err, sb.String())
			}
		case <-time.After(30 * time.Second):
			t.Errorf("%s did not stop", role)
		}
	})
	return r
}

func (r *running) url(listener, path string) string {
	scheme := "http"
	if listener == "job-api" || listener == "https" {
		scheme = "https"
	}
	r.mu.Lock()
	addr := r.addrs[listener]
	r.mu.Unlock()
	return scheme + "://" + addr + path
}

var insecure = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
	TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the test certificate is self-signed
}}

func get(t *testing.T, url string) (int, string, string) {
	t.Helper()
	resp, err := insecure.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header.Get("Content-Type")
}

// waitBody polls url until it answers code with a body that contains want.
func waitBody(t *testing.T, url string, code int, want string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		c, body, _ := get(t, url)
		if c == code && strings.Contains(body, want) {
			return body
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s: %d %q, want %d with %q", url, c, truncate(body), code, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// seriesOf gives the lines of the metrics text m that have the metric name
// of the series want, for a failure message.
func seriesOf(m, want string) string {
	name, _, _ := strings.Cut(want, "{")
	var out []string
	for _, l := range strings.Split(m, "\n") {
		if strings.HasPrefix(l, name+"{") || strings.HasPrefix(l, name+" ") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func truncate(s string) string {
	if len(s) > 400 {
		return s[:400] + "..."
	}
	return s
}

func openAs(u, role string, t *testing.T) func(context.Context) (*pgxpool.Pool, error) {
	conn := dbtest.URLAs(t, u, role)
	return func(ctx context.Context) (*pgxpool.Pool, error) {
		return store.Open(ctx, store.Options{ConnString: conn, MaxConns: 4, StartRetry: time.Second})
	}
}

// alwaysRefused is an image check that refuses each pool: no job and no
// check Pod starts in the test.
type alwaysRefused struct{}

func (alwaysRefused) Supported(string) bool { return false }

// TestRoleMetricsAndProbes is IT-15 (Spec 10.4.1, Spec 7.10, Spec 7.3.7):
// port 9090 of each role serves its metrics; the probes answer on the paths
// of Spec 7.1; the EE path GET /metrics on port 8080 of plumbline-api
// follows its switch (404 text/html when off); each role stops cleanly.
func TestRoleMetricsAndProbes(t *testing.T) {
	u := dbtest.New(t)

	t.Run("webhook", func(t *testing.T) {
		f := newFixture(t, "")
		r := start(t, config.RoleWebhook, roles.Deps{Config: f.load(t, config.RoleWebhook), OpenPool: openAs(u, dbtest.RoleWebhook, t),
			ConfigSHA256: "abc"}, "api", "metrics")
		waitBody(t, r.url("metrics", "/readyz"), 200, "ready")
		waitBody(t, r.url("api", "/health"), 200, "ready")
		if c, b, _ := get(t, r.url("api", "/livez")); c != 200 || b != "ok" {
			t.Errorf("/livez on 8080: %d %q", c, b)
		}
		body := []byte(`{"zen":"ok","hook_id":1}`)
		req := ghfake.SignedWebhook(t, r.url("api", "/webhook"), []byte(webhookSecret), "ping", "d-1", body)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
			t.Errorf("POST /webhook: %d", resp.StatusCode)
		}
		m := waitBody(t, r.url("metrics", "/metrics"), 200, `plumbline_webhook_deliveries_total{event="ping",platform="github",result="accepted"} 1`)
		for _, want := range []string{
			`plumbline_build_info{go_version=`, `role="webhook",version="1.0.0-test"`,
			`plumbline_config_info{config_sha256="abc",role="webhook"} 1`,
			`plumbline_http_requests_total{code="202",listener="api",method="POST",role="webhook",route="/webhook"} 1`,
			fmt.Sprintf(`plumbline_schema_version{role="webhook"} %d`, store.SchemaVersion), "go_goroutines", "process_cpu_seconds_total",
			// The zero series of each open listener (Spec 7.1 "Connection limits").
			`plumbline_http_connections_refused_total{listener="api",reason="total",role="webhook"} 0`,
			`plumbline_http_connections_refused_total{listener="metrics",reason="address",role="webhook"} 0`,
		} {
			if !strings.Contains(m, want) {
				t.Errorf("metrics of plumbline-webhook have no %s", want)
			}
		}
		if c, _, _ := get(t, r.url("metrics", "/health")); c != 404 {
			t.Errorf("/health on 9090: %d, want 404 (Spec 7.1)", c)
		}
	})

	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("api metrics switch %v", on), func(t *testing.T) {
			f := newFixture(t, fmt.Sprintf("api:\n  enabled: true\n  enableReporting: true\n  enablePrometheusMetrics: %v\nrbac:\n  enabled: true\n", on))
			f.gh.AddUser(ghfake.User{ID: 4242, Login: "rbac-user", Token: rbacToken, Orgs: map[string]string{"coderpunch": "member"}})
			r := start(t, config.RoleAPI, roles.Deps{Config: f.load(t, config.RoleAPI), OpenPool: openAs(u, dbtest.RoleAPI, t)},
				"api", "metrics", "job-api")
			waitBody(t, r.url("api", "/readyz"), 200, "ready")
			// The queue gauges of Spec 10.4.4 from the database (D-7). The
			// wait is on the gauge that Apply sets last. A scrape that runs
			// during the first Apply can show that gauge without the ones
			// that it collected before the set, so the checks read a second
			// scrape, which starts after the whole first refresh.
			waitBody(t, r.url("metrics", "/metrics"), 200, `plumbline_task_queue_size{executor="api",type="internal"}`)
			m := waitBody(t, r.url("metrics", "/metrics"), 200, `plumbline_task_queue_size{executor="api",type="internal"}`)
			for _, want := range []string{`role="api"`, `plumbline_queue_size{queue_type="requested"} 0`, "plumbline_tasks_total", "plumbline_auth_requests_total", "plumbline_webhook_inbox_backlog ",
				`plumbline_tls_certificate_expiry_timestamp_seconds{endpoint="job-api",role="api"}`,
				`plumbline_http_connections_refused_total{listener="job-api",reason="address",role="api"} 0`,
				`plumbline_queue_max_wait{queue_type="schedule-hot"} 0`,
				`plumbline_worker_queue_size{queue="main",schedule="requested",status="pending"} 0`,
				`plumbline_worker_queue_max_wait{queue="main",schedule="schedule-all"} 0`,
				`plumbline_worker_queue_pools{queue="main"} 1`, `plumbline_repositories{status="new"} 0`,
				`plumbline_task_queue_size{executor="api",type="internal"}`,
				// Spec 10.4.1 fixed label sets (M3, C-16): the RBAC cache and
				// the authentication schemes exist with 0 from the start.
				`plumbline_rbac_cache_requests_total{cache="identity",result="hit"} 0`,
				`plumbline_rbac_cache_requests_total{cache="identity",result="miss"} 0`,
				`plumbline_rbac_cache_requests_total{cache="scope",result="hit"} 0`,
				`plumbline_rbac_cache_requests_total{cache="scope",result="miss"} 0`,
				`plumbline_auth_requests_total{result="ok",scheme="api-key"} 0`,
				`plumbline_auth_requests_total{result="denied",scheme="platform-token"} 0`} {
				if !strings.Contains(m, want) {
					t.Errorf("metrics of plumbline-api have no %s; series of the metric:\n%s", want, seriesOf(m, want))
				}
			}
			// plumbline_github_requests_total has the open label code, so it
			// has no series before the first RBAC call (Spec 10.4.1).
			if strings.Contains(m, `plumbline_github_requests_total{`) {
				t.Errorf("plumbline-api has GitHub request series before any call:\n%s", seriesOf(m, "plumbline_github_requests_total"))
			}
			// Spec 8.4, Spec 10.4.2 (C-16): a platform token resolves the user
			// with GET /user, counted under its route template; the identity
			// cache counts a miss, then a hit.
			for range 2 {
				req, err := http.NewRequest(http.MethodGet, r.url("api", "/api/v1/orgs"), nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+rbacToken)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("GET /api/v1/orgs with a platform token: %d", resp.StatusCode)
				}
			}
			m = waitBody(t, r.url("metrics", "/metrics"), 200, `plumbline_github_requests_total{code="200",endpoint="/user",role="api"} 1`)
			for _, want := range []string{`plumbline_rbac_cache_requests_total{cache="identity",result="miss"} 1`,
				`plumbline_rbac_cache_requests_total{cache="identity",result="hit"} 1`,
				`plumbline_auth_requests_total{result="ok",scheme="platform-token"}`} {
				if !strings.Contains(m, want) {
					t.Errorf("metrics of plumbline-api have no %s; series of the metric:\n%s", want, seriesOf(m, want))
				}
			}
			if strings.Contains(m, rbacToken) || strings.Contains(m, "rbac-user") {
				t.Error("a metric label holds the token or the user name (Spec 10.4.2)")
			}
			c, b, ct := get(t, r.url("api", "/metrics"))
			switch {
			case on && (c != 200 || !strings.Contains(b, "plumbline_build_info")):
				t.Errorf("GET /metrics on 8080 with the switch on: %d", c)
			case !on && (c != 404 || !strings.HasPrefix(ct, "text/html")):
				t.Errorf("GET /metrics on 8080 with the switch off: %d %s, want 404 text/html", c, ct)
			}
			if c, _, _ := get(t, r.url("metrics", "/livez")); c != 404 {
				t.Errorf("/livez on 9090 of plumbline-api: %d, want 404 (Spec 7.1: /metrics only)", c)
			}
			// Port 8444 answers with TLS; a request without the job token gets 401.
			if c, _, _ := get(t, r.url("job-api", "/job/v1/repo-cache")); c != http.StatusUnauthorized {
				t.Errorf("job API without a token: %d, want 401", c)
			}
		})
	}

	t.Run("controller", func(t *testing.T) {
		f := newFixture(t, "")
		r := start(t, config.RoleController, roles.Deps{
			Config: f.load(t, config.RoleController), OpenPool: openAs(u, dbtest.RoleController, t),
			MigrateConnString: dbtest.URLAs(t, u, dbtest.RoleMigrate), Kube: fake.NewClientset(), Images: alwaysRefused{},
		}, "metrics")
		waitBody(t, r.url("metrics", "/readyz"), 200, "ready")
		m := waitBody(t, r.url("metrics", "/metrics"), 200, `plumbline_db_table_bytes{table="job"}`)
		for _, want := range []string{`plumbline_build_info{`, `role="controller"`, `plumbline_leader_epoch{lease="controller"}`,
			`plumbline_http_connections_refused_total{listener="metrics",reason="total",role="controller"} 0`,
			`plumbline_leader{lease="controller"} 1`,
			`plumbline_dispatch_total{pool="default",result="claimed"} 0`, `plumbline_scheduler_fires_total`,
			// D-2, D-3, D-7 and D-12 (Spec 10.4.2, Spec 10.4.5).
			`plumbline_tasks_total{action="retention",result="retried",type="internal"} 0`,
			// M3 (Spec 3.4.4, Spec 4.10.2): the task and the scheduler
			// rollup-repair of the controller.
			`plumbline_tasks_total{action="rollup-repair",result="retried",type="internal"} 0`,
			`plumbline_scheduler_fires_total{result="fired",scheduler="rollup-repair"} 0`,
			// M5 (Spec 4.11.3): the controller registers the scheduler
			// remediate-scan also while the remediate scheduler is off, as
			// here; the take zero-inits the series of each name of the
			// scheduler (Spec 10.4.5).
			`plumbline_scheduler_fires_total{result="fired",scheduler="remediate-scan"} 0`,
			`plumbline_job_wrapper_input_refused_total{pool="default"} 0`,
			`plumbline_github_requests_total{code="200",endpoint="/app",role="controller"} 1`} {
			if !strings.Contains(m, want) {
				t.Errorf("metrics of the controller leader have no %s", want)
			}
		}
		// D-2 and D-12: a controller task counts in plumbline_tasks_total and
		// plumbline_task_duration_seconds of the controller with its type and
		// its action (Spec 10.4.5).
		admin := dbtest.Conn(t, u)
		if _, err := admin.Exec(context.Background(), `INSERT INTO plumbline.task (executor, type, action, reason)
VALUES ('controller', 'internal', 'retention', 'test')`); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(context.Background(), `NOTIFY plumbline_tasks, 'controller'`); err != nil {
			t.Fatal(err)
		}
		m = waitBody(t, r.url("metrics", "/metrics"), 200, `plumbline_tasks_total{action="retention",result="success",type="internal"} 1`)
		if !strings.Contains(m, `plumbline_task_duration_seconds_count{action="retention",type="internal"} 1`) {
			t.Error("metrics of the controller leader have no plumbline_task_duration_seconds_count{action=\"retention\",type=\"internal\"} 1")
		}
	})
}

// TestRoleDepotWiring is DA-4 and DA-8 of the M2 plan (Spec 7.4, Spec 6.7,
// Spec 10.4.5): the controller with the depot on reads depot-kv INFO (here
// unreachable: plumbline_depot_kv_up 0 after 2 failed reads) and holds
// dispatch on the gate depot-http while no replica answers; with both depot
// switches off it opens no connection, exports no plumbline_depot_kv_*
// series and keeps the gate open. plumbline-api starts with an unreachable
// depot-http, and GET /plumbline/v1/depot/stats answers 502 depot-partial
// with both replicas unreachable.
func TestRoleDepotWiring(t *testing.T) {
	u := dbtest.New(t)
	controller := func(t *testing.T, yaml string) string {
		f := newFixture(t, yaml)
		r := start(t, config.RoleController, roles.Deps{
			Config: f.load(t, config.RoleController), OpenPool: openAs(u, dbtest.RoleController, t),
			MigrateConnString: dbtest.URLAs(t, u, dbtest.RoleMigrate), Kube: fake.NewClientset(), Images: alwaysRefused{},
		}, "metrics")
		return r.url("metrics", "/metrics")
	}

	t.Run("controller depot on", func(t *testing.T) {
		url := controller(t, "depot:\n  kv:\n    infoInterval: 1s\n")
		waitBody(t, url, 200, `plumbline_depot_kv_up 0`)
		m := waitBody(t, url, 200, `plumbline_dispatch_held{gate="depot-http"} 1`)
		for _, want := range []string{
			`plumbline_depot_kv_acl_operations_total{op="create",result="ok"} 0`,
			`plumbline_depot_kv_restarts_total 0`,
			`plumbline_tasks_total{action="depot-kv-purge",result="success",type="internal"} 0`,
		} {
			if !strings.Contains(m, want) {
				t.Errorf("metrics of the controller have no %s; series of the metric:\n%s", want, seriesOf(m, want))
			}
		}
	})

	t.Run("controller depot off", func(t *testing.T) {
		url := controller(t, "depot:\n  kv:\n    enabled: false\n  http:\n    enabled: false\n")
		m := waitBody(t, url, 200, `plumbline_dispatch_held{gate="depot-http"} 0`)
		if strings.Contains(m, "plumbline_depot_kv_") {
			t.Errorf("the controller exports depot-kv series with depot.kv.enabled false:\n%s", seriesOf(m, "plumbline_depot_kv_up"))
		}
	})

	t.Run("api depot-http unreachable", func(t *testing.T) {
		f := newFixture(t, "api:\n  enabled: true\n  enableExtension: true\n")
		r := start(t, config.RoleAPI, roles.Deps{Config: f.load(t, config.RoleAPI), OpenPool: openAs(u, dbtest.RoleAPI, t)},
			"api", "metrics", "job-api")
		waitBody(t, r.url("api", "/readyz"), 200, "ready")
		req, err := http.NewRequest(http.MethodGet, r.url("api", "/plumbline/v1/depot/stats"), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.Repeat("a", 40))
		client := &http.Client{Timeout: 30 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var body struct {
			Code     string `json:"plumblineCode"`
			Replicas []struct {
				Replica string `json:"replica"`
				Error   string `json:"error"`
			} `json:"replicas"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusBadGateway || body.Code != "depot-partial" || len(body.Replicas) != 2 {
			t.Fatalf("depot stats: %d %+v, want 502 depot-partial with 2 replicas", resp.StatusCode, body)
		}
		for _, rr := range body.Replicas {
			if rr.Error != "unreachable" {
				t.Errorf("replica %s: error %q, want unreachable", rr.Replica, rr.Error)
			}
		}
	})
}

// TestControllerStartCheckOutage: Spec 4.1.2 (only a configuration error
// stops the process), Spec 10.1.2 (GitHub API errors: "Recovery:
// Automatic") and Spec 10.1.1 (failover target). GET /app answers 503 at the
// first lease take, also after the retries of the adapter: the process does
// not stop, it keeps the lease and runs the start checks again after a
// wait; then the leader work starts.
func TestControllerStartCheckOutage(t *testing.T) {
	u := dbtest.New(t)
	f := newFixture(t, "")
	f.gh.FailNext("GET /app", 503, 503, 503)
	r := start(t, config.RoleController, roles.Deps{
		Config: f.load(t, config.RoleController), OpenPool: openAs(u, dbtest.RoleController, t),
		MigrateConnString: dbtest.URLAs(t, u, dbtest.RoleMigrate), Kube: fake.NewClientset(), Images: alwaysRefused{},
	}, "metrics")
	m := waitBody(t, r.url("metrics", "/metrics"), 200, `plumbline_github_requests_total{code="200",endpoint="/app",role="controller"} 1`)
	for _, want := range []string{
		`plumbline_github_requests_total{code="503",endpoint="/app",role="controller"} 3`,
		`plumbline_leader{lease="controller"} 1`,
	} {
		if !strings.Contains(m, want) {
			t.Errorf("metrics have no %s; series of the metric:\n%s", want, seriesOf(m, want))
		}
	}
	select {
	case err := <-r.done:
		t.Fatalf("the controller stopped after a GitHub outage: %v", err)
		r.done <- err
	default:
	}
	// The start checks passed after the wait: the platform row has the App.
	admin := dbtest.Conn(t, u)
	deadline := time.Now().Add(30 * time.Second)
	for {
		var slug *string
		err := admin.QueryRow(context.Background(), `SELECT app_slug FROM plumbline.platform WHERE id = 1`).Scan(&slug)
		if err == nil && slug != nil && *slug != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no platform row after the outage: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestControllerStartCheck: Spec 4.1.2: a failed GET /app at the first lease
// take stops the process with a clear error when the error is a
// configuration error (the answer 401 or 404).
func TestControllerStartCheck(t *testing.T) {
	for _, status := range []int{401, 404} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			u := dbtest.New(t)
			f := newFixture(t, "")
			f.gh.FailNext("GET /app", status, status, status, status, status, status)
			d := roles.Deps{
				Config: f.load(t, config.RoleController), OpenPool: openAs(u, dbtest.RoleController, t),
				MigrateConnString: dbtest.URLAs(t, u, dbtest.RoleMigrate), Kube: fake.NewClientset(), Images: alwaysRefused{},
				Log: slog.New(slog.DiscardHandler), Addr: func(string, int) string { return "127.0.0.1:0" },
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			err := roles.Run(ctx, config.RoleController, d)
			if err == nil || !strings.Contains(err.Error(), "GET /app") {
				t.Fatalf("Run: %v, want the start check error", err)
			}
		})
	}
}

// TestDepotHTTPRuns is Spec 2.2 and Spec 6.6 (milestone M2):
// PLUMBLINE_ROLE=depot-http runs the depot-http role without a database
// (Spec 9.1): the listeners mirror, admin and metrics start, /readyz of
// port 9090 becomes 200, and the role stops at the end of ctx.
func TestDepotHTTPRuns(t *testing.T) {
	f := newFixture(t, "")
	dir := t.TempDir()
	certFile, keyFile, _ := selfSigned(t, dir)
	f.env["PLUMBLINE_DEPOT_HTTP_TLS_CERT_FILE"] = certFile
	f.env["PLUMBLINE_DEPOT_HTTP_TLS_KEY_FILE"] = keyFile
	f.env["PLUMBLINE_DEPOT_HTTP_CACHE_DIR"] = filepath.Join(dir, "cache")
	f.env["PLUMBLINE_SERVER_SHUTDOWN_GRACE"] = "2s"
	r := start(t, config.RoleDepotHTTP, roles.Deps{Config: f.load(t, config.RoleDepotHTTP)}, "mirror", "admin", "metrics")
	mirror := strings.Replace(r.url("mirror", "/readyz"), "http://", "https://", 1)
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, body, _ := get(t, r.url("metrics", "/readyz"))
		mcode, mbody, _ := get(t, mirror)
		if code == 200 && body == "ready" && mcode == 200 && mbody == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/readyz: metrics %d %q, mirror %d %q", code, body, mcode, mbody)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// DA-8 of the M2 plan (Spec 10.4.2, Spec 10.4.6): the role exports its
	// depot-http series and no database series (Q-33).
	_, m, _ := get(t, r.url("metrics", "/metrics"))
	if !strings.Contains(m, `plumbline_build_info{`) || !strings.Contains(m, `role="depot-http"`) ||
		!strings.Contains(m, "plumbline_depot_http_") {
		t.Errorf("metrics of depot-http have no build info or no plumbline_depot_http_* series")
	}
	// M5 (Spec 10.4.6): the Merge Confidence proxy series exist from the
	// start, also with depot.mergeConfidence off.
	if !strings.Contains(m, "plumbline_mc_proxy_coalesced_total 0") {
		t.Errorf("metrics of depot-http have no plumbline_mc_proxy_coalesced_total 0:\n%s", seriesOf(m, "plumbline_mc_proxy_coalesced_total"))
	}
	for _, name := range []string{"plumbline_db_pool_connections", "plumbline_db_errors_total", "plumbline_schema_version",
		"plumbline_jobs_enqueued_total", "plumbline_leader"} {
		if strings.Contains(m, name+"{") || strings.Contains(m, name+" ") {
			t.Errorf("depot-http exports %s (Spec 10.4.2: no database connection)", name)
		}
	}
	// The cleanup of start stops the role and checks that Run returns nil.
}

// selfSigned writes a certificate and key for the job API and returns the
// CA PEM (the same certificate).
func selfSigned(t *testing.T, dir string) (certFile, keyFile string, certPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "plumbline-api"},
		DNSNames: []string{"plumbline-api"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile, certPEM
}
