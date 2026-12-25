package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/valkey-io/valkey-go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/httpcache"
	"github.com/coderpunch/plumbline/internal/depot/kvadmin"
	"github.com/coderpunch/plumbline/internal/depot/kvtest"
	"github.com/coderpunch/plumbline/internal/depot/mcproxy"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/roles"
	"github.com/coderpunch/plumbline/internal/roles/depothttprole"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/testfake/mend"
)

// depotReplicas is the count of the test depot-http replicas
// (depot.http.replicas default 2).
const depotReplicas = 2

// depotService is the host of the depot-http Service of the default
// depot.http.url and depot.http.adminUrl.
const depotService = "depot-http.plumbline.svc"

// testCA is a throwaway CA of the depot servers of a fleet.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
	pool *x509.CertPool
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(10), Subject: pkix.Name{CommonName: "plumbline-depot-test-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	ca := &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pool: x509.NewCertPool()}
	ca.pool.AddCert(cert)
	return ca
}

// leaf returns a server certificate for the names as PEM files content.
func (ca *testCA) leaf(t *testing.T, names ...string) (certPEM, keyPEM []byte, c tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
	c, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return certPEM, keyPEM, c
}

// podHost is the name of replica i under the headless Service (Spec 7.4).
func podHost(i int) string {
	return fmt.Sprintf("depot-http-%d.depot-http-headless.plumbline.svc", i)
}

// depotFleet is a fleet with a real depot-kv (kvtest, the pinned Valkey
// image) and, with http, two in-process depot-http replicas behind the Pod
// names of Spec 7.4 and one TLS test upstream for every allowlist host.
type depotFleet struct {
	*fleet
	kv      *kvtest.Server
	kvAdmin *kvadmin.Client
	ca      *testCA
	up      *httptest.Server
	reps    []*running
	mirror  *http.Client // a client of port 8443 that trusts the depot CA
	// mendAddr is the listener of the fake Mend server ("" without Mend).
	mendAddr string
}

// mendHost is the host of depot.mergeConfidence.upstream in the tests.
const mendHost = "mend.test"

// depotOptions set up a depotFleet.
type depotOptions struct {
	fleetOptions
	// HTTP turns depot.http on and starts the replicas.
	HTTP bool
	// KV is added to the section depot.kv (indented keys of depot.kv).
	KV string
	// Upstream answers the requests of the replicas to their upstreams.
	Upstream http.HandlerFunc
	// Mend, when set, turns depot.mergeConfidence on: the Mend client of
	// each replica reaches this fake through the dial seam (Spec 6.12),
	// with the key MCKey.
	Mend  *mend.Server
	MCKey string
}

func newDepotFleet(t *testing.T, o depotOptions) *depotFleet {
	t.Helper()
	kv := kvtest.Start(t)
	ca := newTestCA(t)
	o.ExtraCA = append(append([]byte(nil), ca.pem...), kv.CA...)
	o.Depot = fmt.Sprintf("depot:\n  kv:\n    address: %s\n    infoInterval: 1s\n%s  http:\n    enabled: %v\n",
		kv.Address, indent(o.KV, "    "), o.HTTP)
	f := newFleet(t, o.fleetOptions)
	pw := filepath.Join(t.TempDir(), "valkey-admin")
	if err := os.WriteFile(pw, []byte(kv.AdminPassword+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["PLUMBLINE_VALKEY_ADMIN_PASSWORD_FILE"] = pw
	d := &depotFleet{fleet: f, kv: kv, ca: ca}
	if o.Mend != nil {
		srv := httptest.NewUnstartedServer(o.Mend)
		_, _, c := ca.leaf(t, mendHost)
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{c}}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		d.mendAddr = srv.Listener.Addr().String()
		key := filepath.Join(t.TempDir(), "mc-key")
		if err := os.WriteFile(key, []byte(o.MCKey+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		f.env["PLUMBLINE_DEPOT_MERGE_CONFIDENCE_ENABLED"] = "true"
		f.env["PLUMBLINE_MC_KEY_FILE"] = key
		f.env["PLUMBLINE_MERGE_CONFIDENCE_ENDPOINT"] = "https://" + mendHost + "/"
	}
	d.kvAdmin = kvadmin.New(kvadmin.Options{Address: kv.Address, User: kvtest.AdminUser, Password: kv.AdminPassword, RootCAs: kv.Pool})
	t.Cleanup(d.kvAdmin.Close)
	d.mirror = &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: ca.pool, ServerName: depotService, MinVersion: tls.VersionTLS12},
	}}
	t.Cleanup(d.mirror.CloseIdleConnections)
	if o.HTTP {
		h := o.Upstream
		if h == nil {
			h = http.NotFound
		}
		d.up = httptest.NewUnstartedServer(h)
		_, _, c := ca.leaf(t, "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com",
			"containerbase.github.io", "nodejs.org", "osv-vulnerabilities.storage.googleapis.com")
		d.up.TLS = &tls.Config{Certificates: []tls.Certificate{c}}
		d.up.StartTLS()
		t.Cleanup(d.up.Close)
		for i := range depotReplicas {
			d.reps = append(d.reps, d.startReplica(i))
		}
	}
	return d
}

// startReplica runs the role depot-http with its own certificate (the Pod
// names and the Service name, Spec 6.6) and cache directory; the upstream
// seam sends each upstream host to the test upstream.
func (d *depotFleet) startReplica(i int) *running {
	t := d.t
	t.Helper()
	dir := t.TempDir()
	certPEM, keyPEM, _ := d.ca.leaf(t, podHost(i), podHost(0), podHost(1), depotService)
	env := map[string]string{}
	for k, v := range d.env {
		env[k] = v
	}
	for k, b := range map[string][]byte{"PLUMBLINE_DEPOT_HTTP_TLS_CERT_FILE": certPEM, "PLUMBLINE_DEPOT_HTTP_TLS_KEY_FILE": keyPEM} {
		p := filepath.Join(dir, k)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		env[k] = p
	}
	env["PLUMBLINE_DEPOT_HTTP_CACHE_DIR"] = filepath.Join(dir, "cache")
	environ := make([]string, 0, len(env))
	for k, v := range env {
		environ = append(environ, k+"="+v)
	}
	cfg, problems := config.LoadWith(env["PLUMBLINE_CONFIG_FILE"], config.Options{
		Role: config.RoleDepotHTTP, Getenv: func(k string) string { return env[k] }, Environ: environ,
	})
	if cfg == nil || config.Err(problems) != nil {
		t.Fatalf("config load of depot-http: %v", problems)
	}
	name := fmt.Sprintf("depot-http-%d", i)
	r := &running{name: name, role: config.RoleDepotHTTP, addrs: map[string]string{}, done: make(chan error, 1),
		log: &syncBuffer{}, registry: prometheus.NewRegistry()}
	out := rolebase.NewRedactWriter(r.log, rolebase.SecretValues(cfg.Secrets)...)
	var mu sync.Mutex
	deps := roles.Deps{
		Config: cfg, Log: rolebase.NewLogger(out, rolebase.LogOptions{Role: config.RoleDepotHTTP, Version: "1.0.0-e2e", Replica: name, Level: "debug"}),
		Version: "1.0.0-e2e", Replica: name, Registry: r.registry, ConfigSHA256: "e2e",
		Addr: func(string, int) string { return "127.0.0.1:0" },
		OnListen: func(l string, a net.Addr) {
			mu.Lock()
			r.addrs[l] = a.String()
			mu.Unlock()
		},
	}
	upAddr := d.up.Listener.Addr().String()
	seams := depothttprole.Options{Upstream: httpcache.UpstreamOptions{
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var dl net.Dialer
			return dl.DialContext(ctx, network, upAddr)
		},
		RootCAs: d.ca.pool,
	}}
	if d.mendAddr != "" {
		mendAddr := d.mendAddr
		seams.MergeConfidence = mcproxy.TransportOptions{
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var dl net.Dialer
				return dl.DialContext(ctx, network, mendAddr)
			},
			RootCAs: d.ca.pool,
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.stop = cancel
	go func() { r.done <- depothttprole.RunWith(ctx, deps, seams) }()
	d.mu.Lock()
	d.roles[name] = r
	d.mu.Unlock()
	t.Cleanup(func() { d.stopRole(r) })
	eventually(t, 30*time.Second, name+" ready", func() bool {
		mu.Lock()
		addr := r.addrs["metrics"]
		mu.Unlock()
		if addr == "" {
			return false
		}
		c, _ := httpGet("http://" + addr + "/readyz")
		return c == http.StatusOK
	})
	return r
}

// dial is roles.Deps.DepotDial: it sends the Pod names of the replicas
// (ports 8443 and 8445) to the in-process replicas.
func (d *depotFleet) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	listener := map[string]string{"8443": "mirror", "8445": "admin"}[port]
	// The Service name of depot.http.url (the scan of remediate-scan, Spec
	// 4.11.3) goes to replica 0.
	if host == depotService && listener == "mirror" && len(d.reps) > 0 {
		host = podHost(0)
	}
	for i, r := range d.reps {
		if host == podHost(i) && listener != "" {
			d.mu.Lock()
			a := r.addrs[listener]
			d.mu.Unlock()
			var dl net.Dialer
			return dl.DialContext(ctx, network, a)
		}
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

// startDepot starts the controller and the api role with the depot dial
// seam, and the webhook role.
func (d *depotFleet) startDepot() (ctrl, api, hook *running) {
	seam := func(dp *roles.Deps) { dp.DepotDial = d.dial }
	ctrl = d.start("controller-0", config.RoleController, seam)
	api = d.start("api-0", config.RoleAPI, seam)
	hook = d.start("webhook-0", config.RoleWebhook, nil)
	d.sim.setJobAPI(api.addr("job-api"))
	return ctrl, api, hook
}

// get sends GET path to port 8443 of replica i.
func (d *depotFleet) get(i int, path string) (int, string, string) {
	d.t.Helper()
	d.mu.Lock()
	addr := d.reps[i].addrs["mirror"]
	d.mu.Unlock()
	resp, err := d.mirror.Get("https://" + addr + path)
	if err != nil {
		d.t.Fatalf("GET %s on %s: %v", path, d.reps[i].name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header.Get(httpcache.HeaderDepot)
}

// seedKeys writes n keys plb:<domain>:<namespace>-<i> with a temporary
// read-and-write user (the admin user has no SET, Spec 6.2). The user name
// is outside plb-job-*, so the ACL reconcile of the controller leaves it.
func (d *depotFleet) seedKeys(domain string, n int) {
	t := d.t
	t.Helper()
	pw, err := jobconfig.NewKVPassword()
	if err != nil {
		t.Fatal(err)
	}
	rules, err := kvadmin.UserRules(domain, jobconfig.KVReadWrite, config.DefaultJobCommands(), kvadmin.PasswordHash(pw))
	if err != nil {
		t.Fatal(err)
	}
	user := "plb-seed-" + uuid.NewString()[:8]
	ctx := context.Background()
	if err := d.kvAdmin.SetUser(ctx, user, rules); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.kvAdmin.DelUser(ctx, user) }()
	host, _, _ := net.SplitHostPort(d.kv.Address)
	c, err := valkey.NewClient(valkey.ClientOption{
		InitAddress: []string{d.kv.Address}, Username: user, Password: pw,
		TLSConfig:         &tls.Config{RootCAs: d.kv.RootCAs, ServerName: host, MinVersion: tls.VersionTLS12},
		ForceSingleClient: true, DisableCache: true, AlwaysRESP2: true, DisableRetry: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cmds := make(valkey.Commands, 0, n)
	for i := range n {
		cmds = append(cmds, c.B().Set().Key(fmt.Sprintf("plb:%s:datasource-npm:k%04d", domain, i)).Value("v").ExSeconds(600).Build())
	}
	for _, r := range c.DoMulti(ctx, cmds...) {
		if err := r.Error(); err != nil {
			t.Fatal(err)
		}
	}
}

// keys counts the keys of the domain prefix plb:<domain>:.
func (d *depotFleet) keys(domain string) int64 {
	d.t.Helper()
	got, err := kvadmin.CountNamespaces(context.Background(), d.kvAdmin, domain)
	if err != nil {
		d.t.Fatal(err)
	}
	return got.Total
}

// users returns the ACL users of depot-kv.
func (d *depotFleet) users() []string {
	d.t.Helper()
	u, err := d.kvAdmin.Users(context.Background())
	if err != nil {
		d.t.Fatal(err)
	}
	return u
}
