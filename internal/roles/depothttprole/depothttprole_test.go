package depothttprole_test

import (
	"bytes"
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
	stdlog "log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/depot/httpcache"
	"github.com/coderpunch/plumbline/internal/roles/depothttprole"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/server"
)

var (
	token1 = strings.Repeat("d", 40)
	token2 = strings.Repeat("e", 40)
)

// testCA is a throwaway CA: it signs the certificate of the depot-http
// listeners and the certificate of the test upstream.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "plumbline test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool}
}

// leaf returns a server certificate for names and 127.0.0.1, its PEM forms
// and its expiry.
func (ca *testCA) leaf(t *testing.T, notAfter time.Time, names ...string) (tls.Certificate, []byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		DNSNames: names, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
}

// upstream is one TLS test server for every upstream host: the dial seam
// sends each host:443 to it, and the handler reads r.Host.
type upstream struct {
	srv   *httptest.Server
	count atomic.Int64
}

func newUpstream(t *testing.T, ca *testCA, h http.HandlerFunc) *upstream {
	t.Helper()
	u := &upstream{}
	u.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.count.Add(1)
		h(w, r)
	}))
	c, _, _ := ca.leaf(t, time.Now().Add(24*time.Hour), "github.com", "release-assets.githubusercontent.com",
		"objects.githubusercontent.com", "containerbase.github.io", "nodejs.org", "osv-vulnerabilities.storage.googleapis.com")
	u.srv.TLS = &tls.Config{Certificates: []tls.Certificate{c}}
	// The handshake errors that TestUpstreamCAReload causes on purpose.
	u.srv.Config.ErrorLog = stdlog.New(io.Discard, "", 0)
	u.srv.StartTLS()
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) seams(ca *testCA) depothttprole.Options {
	addr := u.srv.Listener.Addr().String()
	return depothttprole.Options{Upstream: httpcache.UpstreamOptions{
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		RootCAs: ca.pool,
	}}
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

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}

// replica is one running depot-http process.
type replica struct {
	t        *testing.T
	cacheDir string
	reg      *prometheus.Registry
	client   *http.Client
	log      *syncBuffer
	stop     context.CancelFunc
	done     chan error
	mu       sync.Mutex
	addrs    map[string]string
}

type replicaOpt func(env map[string]string)

// startReplica loads the depot-http configuration of Spec 9.8 from files and
// variables and runs the role with the listeners on 127.0.0.1.
func startReplica(t *testing.T, ca *testCA, up *upstream, opts ...replicaOpt) *replica {
	t.Helper()
	return startReplicaSeams(t, ca, up.seams(ca), opts...)
}

// startReplicaSeams is startReplica with the given test seams of the
// upstream client.
func startReplicaSeams(t *testing.T, ca *testCA, seams depothttprole.Options, opts ...replicaOpt) *replica {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	_, certPEM, keyPEM := ca.leaf(t, time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), "depot-http.plumbline.svc")
	r := &replica{t: t, cacheDir: filepath.Join(dir, "cache"), reg: prometheus.NewRegistry(), log: &syncBuffer{},
		done: make(chan error, 1), addrs: map[string]string{}}
	env := map[string]string{
		"PLUMBLINE_CONFIG_FILE":                 write("config.yaml", []byte("schemaVersion: 1\ngithub:\n  appId: 12345\n")),
		"PLUMBLINE_DEPOT_HTTP_ADMIN_TOKEN_FILE": write("admin-token", []byte(token1+"\n"+token2+"\n")),
		"PLUMBLINE_DEPOT_HTTP_TLS_CERT_FILE":    write("tls.crt", certPEM),
		"PLUMBLINE_DEPOT_HTTP_TLS_KEY_FILE":     write("tls.key", keyPEM),
		"PLUMBLINE_DEPOT_HTTP_CACHE_DIR":        r.cacheDir,
		"PLUMBLINE_SERVER_SHUTDOWN_GRACE":       "4s",
	}
	for _, o := range opts {
		o(env)
	}
	environ := make([]string, 0, len(env))
	for k, v := range env {
		environ = append(environ, k+"="+v)
	}
	cfg, problems := config.LoadWith(env["PLUMBLINE_CONFIG_FILE"], config.Options{
		Role: config.RoleDepotHTTP, Getenv: func(k string) string { return env[k] }, Environ: environ,
	})
	if cfg == nil {
		t.Fatalf("config load: %v", problems)
	}
	r.client = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool}}}
	t.Cleanup(r.client.CloseIdleConnections)
	bound := make(chan struct{}, 8)
	d := rolebase.Deps{
		Config: cfg, Log: slog.New(slog.NewJSONHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Version: "1.2.3-test", Registry: r.reg,
		Addr: func(string, int) string { return "127.0.0.1:0" },
		OnListen: func(name string, a net.Addr) {
			r.mu.Lock()
			r.addrs[name] = a.String()
			r.mu.Unlock()
			bound <- struct{}{}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.stop = cancel
	go func() { r.done <- depothttprole.RunWith(ctx, d, seams) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(20 * time.Second):
			t.Error("depot-http did not stop")
		}
	})
	for n := 0; n < 3; n++ {
		select {
		case <-bound:
		case err := <-r.done:
			t.Fatalf("depot-http stopped at the start: %v\n%s", err, r.log.String())
		case <-time.After(20 * time.Second):
			t.Fatal("the listeners did not start")
		}
	}
	return r
}

func (r *replica) url(listener, path string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	scheme := "https"
	if listener == server.ListenerMetrics {
		scheme = "http"
	}
	return scheme + "://" + r.addrs[listener] + path
}

func (r *replica) do(method, url, auth, body string, header ...string) (*http.Response, string) {
	r.t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (r *replica) get(path string) (*http.Response, string) {
	r.t.Helper()
	return r.do("GET", r.url(server.ListenerMirror, path), "", "")
}

func (r *replica) admin(path, auth, body string) (int, string) {
	r.t.Helper()
	method := "GET"
	if body != "" {
		method = "POST"
	}
	resp, b := r.do(method, r.url(server.ListenerAdmin, path), auth, body)
	return resp.StatusCode, b
}

// readyz returns the /readyz answer of the listener.
func (r *replica) readyz(listener string) (int, string) {
	r.t.Helper()
	resp, b := r.do("GET", r.url(listener, "/readyz"), "", "")
	return resp.StatusCode, b
}

// waitReady waits until /readyz of the listener gives status and body.
func (r *replica) waitReady(listener string, status int, body string) {
	r.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, b := r.readyz(listener)
		if code == status && b == body {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%s /readyz: %d %q, want %d %q", listener, code, b, status, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// metric returns the value of the series name with the labels, or -1.
func (r *replica) metric(name string, labels map[string]string) float64 {
	r.t.Helper()
	mfs, err := r.reg.Gather()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			if matches(m, labels) {
				switch {
				case m.Counter != nil:
					return m.Counter.GetValue()
				case m.Gauge != nil:
					return m.Gauge.GetValue()
				}
			}
		}
	}
	return -1
}

func matches(m *dto.Metric, labels map[string]string) bool {
	n := 0
	for _, l := range m.GetLabel() {
		if v, ok := labels[l.GetName()]; ok {
			if v != l.GetValue() {
				return false
			}
			n++
		}
	}
	return n == len(labels)
}

func (r *replica) names() map[string]bool {
	r.t.Helper()
	mfs, err := r.reg.Gather()
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]bool{}
	for _, mf := range mfs {
		out[mf.GetName()] = true
	}
	return out
}

// TestStartAndReadiness is Spec 6.6 "Readiness" and Spec 7.10: /readyz on
// port 8443 and on port 9090 is 200 when the store directory is writable,
// the index is loaded and the certificate is loaded; a store directory that
// is not writable gives 503 "store unavailable". The listeners are mirror,
// admin and metrics (Spec 10.4.2); the TLS expiry metric has the endpoints
// mirror and admin; depot-http has no database series (Spec 10.4.2).
func TestStartAndReadiness(t *testing.T) {
	ca := newTestCA(t)
	up := newUpstream(t, ca, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "[]") })
	r := startReplica(t, ca, up)
	r.waitReady(server.ListenerMirror, 200, "ready")
	r.waitReady(server.ListenerMetrics, 200, "ready")
	if resp, _ := r.do("GET", r.url(server.ListenerMetrics, "/livez"), "", ""); resp.StatusCode != 200 {
		t.Errorf("/livez: %d", resp.StatusCode)
	}
	// The mirror answers through TLS with the depot-http certificate.
	resp, body := r.get("/m/nodejs.org/dist/index.json")
	if resp.StatusCode != 200 || body != "[]" || resp.Header.Get(httpcache.HeaderDepot) != httpcache.ResultMiss {
		t.Fatalf("mirror: %d %q %q", resp.StatusCode, body, resp.Header.Get(httpcache.HeaderDepot))
	}
	if resp.Header.Get("Plumbline-Version") != "1.2.3-test" {
		t.Errorf("Plumbline-Version %q", resp.Header.Get("Plumbline-Version"))
	}
	if code, _ := r.admin(depotwire.PathStats, "Bearer "+token2, ""); code != 200 {
		t.Errorf("admin stats with the second token line: %d", code)
	}
	if code, b := r.admin(depotwire.PathStats, "", ""); code != 401 || b != `{"error":"unauthorized"}`+"\n" {
		t.Errorf("admin stats without a token: %d %q", code, b)
	}

	for _, l := range []string{server.ListenerMirror, server.ListenerAdmin, server.ListenerMetrics} {
		if l == server.ListenerMetrics {
			// One scrape, so that the series of the metrics listener exists.
			r.do("GET", r.url(l, "/metrics"), "", "")
		}
		found := false
		mfs, _ := r.reg.Gather()
		for _, mf := range mfs {
			if mf.GetName() != "plumbline_http_requests_total" {
				continue
			}
			for _, m := range mf.GetMetric() {
				if matches(m, map[string]string{"role": "depot-http", "listener": l}) {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("no plumbline_http_requests_total with listener=%s", l)
		}
	}
	want := float64(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC).Unix())
	for _, e := range []string{"mirror", "admin"} {
		if got := r.metric("plumbline_tls_certificate_expiry_timestamp_seconds", map[string]string{"role": "depot-http", "endpoint": e}); got != want {
			t.Errorf("TLS expiry of %s: %v, want %v", e, got, want)
		}
	}
	if got := r.metric("plumbline_depot_http_cache_limit_bytes", nil); got != 16<<30 {
		t.Errorf("cache limit bytes %v", got)
	}
	for name := range r.names() {
		if strings.HasPrefix(name, "plumbline_db_") {
			t.Errorf("depot-http has the database series %s", name)
		}
	}

	// The store directory is not writable: 503 "store unavailable" on both
	// ports. It comes back without a restart.
	tmp := filepath.Join(r.cacheDir, "tmp")
	if err := os.RemoveAll(tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.waitReady(server.ListenerMirror, 503, depothttprole.BodyStoreUnavailable)
	r.waitReady(server.ListenerMetrics, 503, depothttprole.BodyStoreUnavailable)
	if err := os.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(tmp, 0o750); err != nil {
		t.Fatal(err)
	}
	r.waitReady(server.ListenerMirror, 200, "ready")
}

// TestUpstreamCAReload is Spec 11.8.5 rule 3 ("The Go roles read a
// certificate file again when it changes. They need no restart.") for the
// upstream client of depot-http, which uses the client HTTPS options of
// Spec 11.8.3 (Spec 6.6): after a change of the ca file, depot-http trusts
// the new CA without a restart, and verification stays on (EE-235). The
// test seam gives only the dialer, so the roots come from the options.
func TestUpstreamCAReload(t *testing.T) {
	ca := newTestCA(t)
	other := newTestCA(t)
	up := newUpstream(t, ca, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "[]") })
	pemOf := func(c *testCA) []byte {
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.cert.Raw})
	}
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, pemOf(other), 0o600); err != nil {
		t.Fatal(err)
	}
	seams := up.seams(ca)
	seams.Upstream.RootCAs = nil
	r := startReplicaSeams(t, ca, seams, func(env map[string]string) {
		env["PLUMBLINE_CLIENT_HTTPS_CONFIG"] = `{"ca":"file://` + caFile + `","replaceSystemCAs":true}`
	})
	r.waitReady(server.ListenerMirror, 200, "ready")

	// The upstream certificate is of a CA that the ca file does not hold:
	// 502 without a response of the upstream.
	if resp, body := r.get("/m/nodejs.org/dist/index.json?try=0"); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("an upstream of an unknown CA: %d %q, want 502 (verification is off)", resp.StatusCode, body)
	}
	// The ca file now holds the CA of the upstream: no restart needed.
	tmp := caFile + ".new"
	if err := os.WriteFile(tmp, pemOf(ca), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(tmp, later, later); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, caFile); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for n := 1; ; n++ {
		resp, body := r.get(fmt.Sprintf("/m/nodejs.org/dist/index.json?try=%d", n))
		if resp.StatusCode == 200 && body == "[]" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the change of the ca file: %d %q, want 200 without a restart", resp.StatusCode, body)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestCertificateNotLoaded is Spec 6.6 "Readiness": without a loaded
// certificate depot-http is not ready; /readyz on port 9090 says so.
func TestCertificateNotLoaded(t *testing.T) {
	ca := newTestCA(t)
	up := newUpstream(t, ca, func(w http.ResponseWriter, r *http.Request) {})
	r := startReplica(t, ca, up, func(env map[string]string) {
		env["PLUMBLINE_DEPOT_HTTP_TLS_CERT_FILE"] = filepath.Join(t.TempDir(), "missing.crt")
	})
	time.Sleep(200 * time.Millisecond)
	r.waitReady(server.ListenerMetrics, 503, "not ready")
}

// TestIndexLoadedAtStart is Spec 6.6 "Storage and eviction": at start,
// depot-http loads the index from the metadata files, so an entry of an
// earlier process is a hit without an upstream request.
func TestIndexLoadedAtStart(t *testing.T) {
	ca := newTestCA(t)
	up := newUpstream(t, ca, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "[1]") })
	dir := filepath.Join(t.TempDir(), "cache")
	keep := func(env map[string]string) { env["PLUMBLINE_DEPOT_HTTP_CACHE_DIR"] = dir }
	r1 := startReplica(t, ca, up, keep)
	r1.waitReady(server.ListenerMirror, 200, "ready")
	if resp, _ := r1.get("/m/nodejs.org/dist/index.json"); resp.Header.Get(httpcache.HeaderDepot) != httpcache.ResultMiss {
		t.Fatalf("first: %q", resp.Header.Get(httpcache.HeaderDepot))
	}
	r1.stop()
	if err := <-r1.done; err != nil {
		t.Fatal(err)
	}
	r1.done <- nil // for the cleanup of r1
	r2 := startReplica(t, ca, up, keep)
	r2.waitReady(server.ListenerMirror, 200, "ready")
	resp, body := r2.get("/m/nodejs.org/dist/index.json")
	if resp.Header.Get(httpcache.HeaderDepot) != httpcache.ResultHit || body != "[1]" {
		t.Errorf("after the restart: %q %q", resp.Header.Get(httpcache.HeaderDepot), body)
	}
	if up.count.Load() != 1 {
		t.Errorf("upstream requests %d", up.count.Load())
	}
}

// TestDrain is Spec 6.6 "Readiness" and Spec 10.1.4: at SIGTERM readiness
// turns off first (503 on port 8443 while the listener still accepts), then
// a request that is open finishes within server.shutdownGrace, then Run
// returns nil.
func TestDrain(t *testing.T) {
	ca := newTestCA(t)
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	up := newUpstream(t, ca, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "slow.tgz") {
			started <- struct{}{}
			<-release
		}
		_, _ = io.WriteString(w, "body")
	})
	r := startReplica(t, ca, up)
	r.waitReady(server.ListenerMirror, 200, "ready")
	slow := make(chan string, 1)
	go func() {
		resp, b := r.get("/m/nodejs.org/dist/v1/slow.tgz")
		slow <- fmt.Sprintf("%d %s", resp.StatusCode, b)
	}()
	<-started
	r.stop()
	r.waitReady(server.ListenerMirror, 503, "not ready")
	close(release)
	if got := <-slow; got != "200 body" {
		t.Errorf("open request: %q", got)
	}
	select {
	case err := <-r.done:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
		r.done <- nil
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after the drain")
	}
}

// TestAdminBeforeIndexLoad is Spec 6.6 "Admin API and deletion" (the purge
// "Deletes the entries of the URL ... or the host"; "A replica of the
// expected set without a DNS record, or without an answer, counts as
// failed") and "Storage and eviction" ("At start, depot-http loads the index
// from the metadata files"); review finding m2r4-http-DH-R4-01. The admin
// listener starts before the index load. During the load each admin call
// with a valid token gets 503 not-ready: the purge cannot delete the entries
// that the index does not hold yet, and the stats would be too low. So the
// extension API counts the replica as failed and the caller sends the call
// again, instead of an answer 200 {"deleted":0} for an entry that serves
// again after the load. After the load the purge deletes the entry.
func TestAdminBeforeIndexLoad(t *testing.T) {
	ca := newTestCA(t)
	up := newUpstream(t, ca, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "[1]") })
	dir := filepath.Join(t.TempDir(), "cache")
	keep := func(env map[string]string) { env["PLUMBLINE_DEPOT_HTTP_CACHE_DIR"] = dir }
	r1 := startReplica(t, ca, up, keep)
	r1.waitReady(server.ListenerMirror, 200, "ready")
	if resp, _ := r1.get("/m/nodejs.org/dist/index.json"); resp.Header.Get(httpcache.HeaderDepot) != httpcache.ResultMiss {
		t.Fatalf("first: %q", resp.Header.Get(httpcache.HeaderDepot))
	}
	r1.stop()
	if err := <-r1.done; err != nil {
		t.Fatal(err)
	}
	r1.done <- nil // for the cleanup of r1

	// The restart: the index load waits until release.
	release := make(chan struct{})
	seams := up.seams(ca)
	seams.Load = func(load func() error) error {
		<-release
		return load()
	}
	r2 := startReplicaSeams(t, ca, seams, keep)
	var once sync.Once
	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(open) // runs before the stop of r2
	purge := `{"url":"https://nodejs.org/dist/index.json"}`
	if code, body := r2.admin(depotwire.PathPurge, "Bearer "+token1, purge); code != 503 || body != "{\"error\":\"not-ready\"}\n" {
		t.Errorf("purge during the index load: %d %q, want 503 not-ready", code, body)
	}
	if code, body := r2.admin(depotwire.PathStats, "Bearer "+token2, ""); code != 503 || body != "{\"error\":\"not-ready\"}\n" {
		t.Errorf("stats during the index load: %d %q, want 503 not-ready", code, body)
	}
	// The token check comes first (Spec 6.6: a call without a valid token
	// gets 401).
	if code, _ := r2.admin(depotwire.PathPurge, "Bearer wrong", purge); code != 401 {
		t.Errorf("purge with a wrong token during the index load: %d, want 401", code)
	}
	open()
	r2.waitReady(server.ListenerMirror, 200, "ready")
	if code, body := r2.admin(depotwire.PathPurge, "Bearer "+token1, purge); code != 200 || body != "{\"deleted\":1}\n" {
		t.Errorf("purge after the index load: %d %q, want 200 deleted 1", code, body)
	}
	if resp, _ := r2.get("/m/nodejs.org/dist/index.json"); resp.Header.Get(httpcache.HeaderDepot) != httpcache.ResultMiss {
		t.Errorf("after the purge: %q, want miss", resp.Header.Get(httpcache.HeaderDepot))
	}
}
