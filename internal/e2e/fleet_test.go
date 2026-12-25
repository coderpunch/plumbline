package e2e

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
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/roles"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/store"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// Fixture values. The secret values are long and distinct, so the leak scan
// of IT-10 finds each one by its bytes.
const (
	testImage = "ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	org       = "coderpunch"
	instID    = 1001
	repoApp   = "coderpunch/app"
	repoAppID = 555
	repoLib   = "coderpunch/lib"
	repoLibID = 556
	apiHost   = "plumbline-api.plumbline.svc"

	webhookSecret   = "whsec-e2e-0123456789abcdefghijklmnopqrstuvwxyz"
	serverSecret    = "srvsec-e2e-0123456789abcdefghijklmnopqrstuvwxyz"
	valkeyPassword  = "valkey-e2e-0123456789abcdefghijklmnopqrstuvwxyz"
	depotToken      = "depot-e2e-0123456789abcdefghijklmnopqrstuvwxyz"
	npmrcSecret     = "npmtoken-e2e-0123456789abcdefghijklmnopqrstu"
	privateKeyText  = "-----BEGIN PGP PRIVATE KEY BLOCK-----\nprivkey-e2e-0123456789abcdefghijklmnopqrst\n-----END PGP PRIVATE KEY BLOCK-----"
	privateKeyLine  = "privkey-e2e-0123456789abcdefghijklmnopqrst"
	hostRuleToken   = "hostrule-e2e-0123456789abcdefghijklmnopqrs"
	renovateSecret  = "rensec-e2e-0123456789abcdefghijklmnopqrstuv"
	defaultPoolName = "default"
)

// fleetOptions set up one fleet.
type fleetOptions struct {
	// YAML is added at the end of the configuration file (top-level keys).
	YAML string
	// Tenant is added to the tenant entry (indented keys of the tenant).
	Tenant string
	// Sync is the section sync; default: no job at the start-up.
	Sync string
	// Server is added to the section server.
	Server string
	// Limits is added to the section limits.
	Limits string
	// Pool is added to the pool entry (indented keys of the pool).
	Pool string
	// Installations of the fake GitHub; default: coderpunch with app and lib.
	Installations []ghfake.Installation
	// Depot is the section depot; default: m1Depot (depot-kv and
	// depot-http off, the run path of M1).
	Depot string
	// ExtraCA is added to the internal CA file (server.internalCaFile):
	// the CAs of the test depot-kv and depot-http.
	ExtraCA []byte
	// Kube is called with the fake clientset before the kubelet simulator
	// starts: a test adds its reactors there, while no goroutine reads the
	// reactor chain yet (ST-18).
	Kube func(*fake.Clientset)
}

// m1Depot turns off the depot parts that need a server (depot-kv,
// depot-http): the M1 tests run without them (Spec 13.4.3).
const m1Depot = "depot:\n  kv:\n    enabled: false\n  http:\n    enabled: false\n"

// fleet is one Plumbline installation in the test process: a scratch
// database, the fake GitHub, the fake clientset with the kubelet simulator,
// and the roles that the test starts.
type fleet struct {
	t      *testing.T
	db     string // superuser URL of the scratch database
	admin  *pgxpool.Pool
	gh     *ghfake.Server
	env    map[string]string
	kube   *fake.Clientset
	sim    *kubelet
	caPEM  []byte
	client *http.Client // the outbound client of the controllers

	mu    sync.Mutex
	roles map[string]*running
}

func defaultInstallations() []ghfake.Installation {
	return []ghfake.Installation{{ID: instID, Account: org, Repos: []ghfake.Repo{
		{ID: repoAppID, FullName: repoApp, DefaultBranch: "main", Private: true},
		{ID: repoLibID, FullName: repoLib, DefaultBranch: "main", Private: true},
	}}}
}

func newFleet(t *testing.T, o fleetOptions) *fleet {
	t.Helper()
	u := dbtest.New(t)
	dir := t.TempDir()
	if o.Installations == nil {
		o.Installations = defaultInstallations()
	}
	gh := ghfake.New(t, ghfake.Config{Installations: o.Installations})
	f := &fleet{t: t, db: u, gh: gh, roles: map[string]*running{}}
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	certFile, keyFile, caPEM := jobAPICert(t, dir)
	caPEM = append(caPEM, o.ExtraCA...)
	f.caPEM = caPEM
	f.env = map[string]string{
		"PLUMBLINE_DEV_MODE":                    "true",
		"PGSSLMODE":                             "disable",
		"PLUMBLINE_GITHUB_APP_KEY_FILE":         gh.WriteKeyFile(t, dir),
		"PLUMBLINE_WEBHOOK_SECRET_FILE":         write("webhook-secret", webhookSecret+"\n"),
		"PLUMBLINE_API_SERVER_SECRET_FILE":      write("server-secret", serverSecret+"\n"),
		"PLUMBLINE_VALKEY_ADMIN_PASSWORD_FILE":  write("valkey", valkeyPassword+"\n"),
		"PLUMBLINE_DEPOT_HTTP_ADMIN_TOKEN_FILE": write("depot-token", depotToken+"\n"),
		"PLUMBLINE_SERVER_JOB_API_CERT_FILE":    certFile,
		"PLUMBLINE_SERVER_JOB_API_KEY_FILE":     keyFile,
		"PLUMBLINE_SERVER_INTERNAL_CA_FILE":     write("ca.crt", string(caPEM)),
	}
	npmrc := write("npmrc", "//registry.npmjs.org/:_authToken="+npmrcSecret+"\n")
	privKey := write("private-key", privateKeyText+"\n")
	hostRules := write("host-rules.json", fmt.Sprintf(`[{"matchHost":"npm.pkg.github.com","hostType":"npm","token":%q}]`, hostRuleToken))
	renSecrets := write("renovate-secrets.json", fmt.Sprintf(`{"NPM_TOKEN":%q}`, renovateSecret))
	if o.Depot == "" {
		o.Depot = m1Depot
	}
	sync := o.Sync
	if sync == "" {
		sync = "sync:\n  enqueueOnStartup: disabled\n"
	}
	yaml := fmt.Sprintf(`schemaVersion: 1
platform:
  type: github
  endpoint: %s
github:
  appId: %d
server:
  shutdownGrace: 2s
  leaderLease:
    ttl: 8s
    renewEvery: 1s
%s%s
webhook:
  debounce: 1s
limits:
  tenantStartsPerMinute: 60
  ingestTimeout: 20s
%stenants:
  - id: %s
    orgs: [%s]
    npmrcFile: %s
    privateKeyFile: %s
    hostRulesFile: %s
    renovateSecretsFile: %s
%s
pools:
  - name: %s
    image: %s
%s%s%s`, gh.Endpoint(), gh.AppID(), indent(o.Server, "  "), sync, indent(o.Limits, "  "), org, org, npmrc, privKey, hostRules, renSecrets,
		indent(o.Tenant, "    "), defaultPoolName, testImage, indent(o.Pool, "    "), o.Depot, o.YAML)
	f.env["PLUMBLINE_CONFIG_FILE"] = write("config.yaml", yaml)

	ctx := context.Background()
	admin, err := pgxpool.New(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	f.admin = admin

	f.kube = fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: jobpod.Namespace}},
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "kata-1", Labels: map[string]string{dispatch.KataLabel: "true"}},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
				Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.Now(),
			}}},
		},
	)
	// The API server gives each new object a UID and a creation time; the
	// fake clientset does not (the owner patch of Spec 5.2.6 needs the UID).
	f.kube.PrependReactor("create", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if ca, ok := a.(k8stesting.CreateAction); ok {
			if m, err := meta.Accessor(ca.GetObject()); err == nil {
				if m.GetUID() == "" {
					m.SetUID(types.UID(uuid.NewString()))
				}
				m.SetCreationTimestamp(metav1.Now())
			}
		}
		return false, nil, nil
	})
	if o.Kube != nil {
		o.Kube(f.kube)
	}
	f.sim = newKubelet(t, f)
	t.Cleanup(func() {
		if t.Failed() || os.Getenv("E2E_LOGS") != "" {
			for n, l := range f.componentLogs() {
				t.Logf("=== component log of %s (tail)\n%s", n, tail(l, 20000))
			}
		}
	})
	f.client = &http.Client{Timeout: 30 * time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()}
	return f
}

func tail(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

func indent(s, pre string) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = pre + l
	}
	return strings.Join(lines, "\n") + "\n"
}

// load runs the configuration load of the role with the fleet environment
// (Spec 9.8).
func (f *fleet) load(role config.Role) *config.Config {
	f.t.Helper()
	return f.loadWith(role, nil)
}

// osReadFile is the file read of the configuration load (a variable for
// the recording wrappers of ST-18).
var osReadFile = os.ReadFile

// loadWith is load with the file read seam of config.Options (nil:
// os.ReadFile).
func (f *fleet) loadWith(role config.Role, readFile func(string) ([]byte, error)) *config.Config {
	f.t.Helper()
	environ := make([]string, 0, len(f.env))
	for k, v := range f.env {
		environ = append(environ, k+"="+v)
	}
	cfg, problems := config.LoadWith(f.env["PLUMBLINE_CONFIG_FILE"], config.Options{
		Role: role, Getenv: func(k string) string { return f.env[k] }, Environ: environ, ReadFile: readFile,
	})
	if cfg == nil || len(problems) > 0 {
		f.t.Fatalf("config load of %s: %v", role, problems)
	}
	return cfg
}

// running is one started role.
type running struct {
	name     string
	role     config.Role
	addrs    map[string]string
	done     chan error
	stop     context.CancelFunc
	log      *syncBuffer
	registry *prometheus.Registry
	stopped  bool
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

var dbRole = map[config.Role]string{
	config.RoleWebhook: dbtest.RoleWebhook, config.RoleAPI: dbtest.RoleAPI, config.RoleController: dbtest.RoleController,
}

// start runs a role under the name and waits until its listeners are bound
// and it is ready (GET /readyz on its probe listener).
func (f *fleet) start(name string, role config.Role, mod func(*roles.Deps)) *running {
	f.t.Helper()
	cfg := f.load(role)
	r := &running{name: name, role: role, addrs: map[string]string{}, done: make(chan error, 1), log: &syncBuffer{},
		registry: prometheus.NewRegistry()}
	// The component logger of cmd/plumbline: the redacting writer over the
	// output with the secret values of the role (Spec 10.6 rule 5).
	out := rolebase.NewRedactWriter(r.log, rolebase.SecretValues(cfg.Secrets)...)
	log := rolebase.NewLogger(out, rolebase.LogOptions{Role: role, Version: "1.0.0-e2e", Replica: name, Level: "debug"})
	conn := dbtest.URLAs(f.t, f.db, dbRole[role])
	var mu sync.Mutex
	d := roles.Deps{
		Config: cfg, Log: log, Redactor: out, Version: "1.0.0-e2e", Replica: name, Registry: r.registry, ConfigSHA256: "e2e",
		OpenPool: func(ctx context.Context) (*pgxpool.Pool, error) {
			return store.Open(ctx, store.Options{ConnString: conn, MaxConns: 8, StartRetry: time.Second})
		},
		Addr: func(string, int) string { return "127.0.0.1:0" },
		OnListen: func(l string, a net.Addr) {
			mu.Lock()
			r.addrs[l] = a.String()
			mu.Unlock()
		},
	}
	if role == config.RoleAPI {
		d.RemediateSpoolDir = f.t.TempDir()
	}
	if role == config.RoleController {
		d.MigrateConnString = dbtest.URLAs(f.t, f.db, dbtest.RoleMigrate)
		d.Kube = kubeClient{Clientset: f.kube, k: f.sim}
		d.Images = allImages{}
		d.HTTPClient = f.client
	}
	if mod != nil {
		mod(&d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.stop = cancel
	go func() { r.done <- roles.Run(ctx, role, d) }()
	f.mu.Lock()
	f.roles[name] = r
	f.mu.Unlock()
	f.t.Cleanup(func() { f.stopRole(r) })

	probe := "metrics"
	if role == config.RoleAPI {
		probe = "api"
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		mu.Lock()
		addr := r.addrs[probe]
		mu.Unlock()
		if addr != "" {
			if c, _ := httpGet("http://" + addr + "/readyz"); c == http.StatusOK {
				return r
			}
		}
		select {
		case err := <-r.done:
			r.stopped = true
			f.t.Fatalf("%s stopped at the start: %v\n%s", name, err, r.log.String())
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("%s did not get ready\n%s", name, r.log.String())
		}
	}
}

// stopRole stops a role and checks the clean stop.
func (f *fleet) stopRole(r *running) {
	f.t.Helper()
	if r.stopped {
		return
	}
	r.stopped = true
	r.stop()
	select {
	case err := <-r.done:
		if err != nil {
			f.t.Errorf("%s stopped with an error: %v", r.name, err)
		}
	case <-time.After(60 * time.Second):
		f.t.Errorf("%s did not stop", r.name)
	}
}

// addr returns the bound address of a listener of a role.
func (r *running) addr(listener string) string { return r.addrs[listener] }

// startAll starts the controller, the api role and the webhook role.
func (f *fleet) startAll() (ctrl, api, hook *running) {
	ctrl = f.start("controller-0", config.RoleController, nil)
	api = f.start("api-0", config.RoleAPI, nil)
	hook = f.start("webhook-0", config.RoleWebhook, nil)
	f.sim.setJobAPI(api.addr("job-api"))
	return ctrl, api, hook
}

// componentLogs returns the component logs of all started roles.
func (f *fleet) componentLogs() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for n, r := range f.roles {
		out[n] = r.log.String()
	}
	return out
}

// allImages passes the image check of Spec 5.3.2 for every pool: the tests
// have no registry.
type allImages struct{}

func (allImages) Supported(string) bool { return true }

func httpGet(url string) (int, string) {
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return 0, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// metrics returns the text of port 9090 of a role.
func (r *running) metrics(t *testing.T) string {
	t.Helper()
	c, body := httpGet("http://" + r.addr("metrics") + "/metrics")
	if c != http.StatusOK {
		t.Fatalf("metrics of %s: %d", r.name, c)
	}
	return body
}

// --- webhooks ---------------------------------------------------------

// deliver sends a signed delivery to the webhook role and returns the status.
func (f *fleet) deliver(hook *running, event, id string, body []byte) int {
	f.t.Helper()
	req := ghfake.SignedWebhook(f.t, "http://"+hook.addr("api")+"/webhook", []byte(webhookSecret), event, id, body)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func repoObj(id int64, full string) map[string]any {
	return map[string]any{"id": id, "full_name": full, "name": strings.Split(full, "/")[1], "default_branch": "main",
		"owner": map[string]any{"login": org}, "private": true}
}

func instObj() map[string]any {
	return map[string]any{"id": instID, "account": map[string]any{"login": org, "id": instID * 10}}
}

// pushBody is a push to branch with one changed package file.
func pushBody(t *testing.T, repoID int64, full, branch, after string, sender map[string]any, files ...string) []byte {
	return mustJSON(t, map[string]any{
		"ref": "refs/heads/" + branch, "before": "0000000000000000000000000000000000000001", "after": after, "deleted": false,
		"commits":      []any{map[string]any{"id": after, "added": []string{}, "modified": files, "removed": []string{}}},
		"head_commit":  map[string]any{"id": after, "added": []string{}, "modified": files, "removed": []string{}},
		"repository":   repoObj(repoID, full),
		"installation": instObj(),
		"sender":       sender,
	})
}

var human = map[string]any{"login": "alice", "id": 7, "type": "User"}

func (f *fleet) botSender() map[string]any {
	return map[string]any{"login": f.gh.BotLogin(), "id": f.gh.BotUserID(), "type": "Bot"}
}

// --- database ---------------------------------------------------------

func (f *fleet) scalar(sql string, args ...any) any {
	f.t.Helper()
	var v any
	if err := f.admin.QueryRow(context.Background(), sql, args...).Scan(&v); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return v
}

func (f *fleet) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.admin.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (f *fleet) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.admin.Exec(context.Background(), sql, args...); err != nil {
		f.t.Fatalf("%s: %v", sql, err)
	}
}

// eventually polls cond until it is true, at most limit.
func eventually(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout after %v: %s", limit, what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// --- TLS --------------------------------------------------------------

// jobAPICert makes an internal CA and the certificate of the job API for
// the host of server.jobApiUrl, and returns the files and the CA PEM. The
// wrapper simulator verifies the job API with the ca.crt key of the job
// Secret (Spec 5.2.5, ADR-027).
func jobAPICert(t *testing.T, dir string) (certFile, keyFile string, caPEM []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "plumbline-internal-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: apiHost},
		DNSNames: []string{apiHost}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile, caPEM
}

// jobAPIClient is the HTTP client of the wrapper: TLS verified with the CA
// of the job Secret for the host of the job API URL; the dial goes to the
// bound address of the api role.
func jobAPIClient(caPEM []byte, addr string) (*http.Client, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("ca.crt of the job Secret has no certificate")
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, addr)
		},
		DisableCompression: true,
	}}, nil
}
