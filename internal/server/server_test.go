package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/jobapi"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/store"
	"github.com/coderpunch/plumbline/internal/webhook"
)

// TestLimitsFor: the tables of Spec 7.1 "HTTP server limits" and
// "Connection limits", for each listener of each role.
func TestLimitsFor(t *testing.T) {
	s := time.Second
	cases := []struct {
		role                      config.Role
		header, read, write, idle time.Duration
	}{
		{config.RoleWebhook, 10 * s, 60 * s, 30 * s, 90 * s},
		{config.RoleController, 10 * s, 60 * s, 30 * s, 90 * s},
		{config.RoleAPI, 10 * s, 60 * s, 0, 90 * s},
		{config.RoleDepotHTTP, 10 * s, 0, 0, 90 * s},
	}
	for _, c := range cases {
		if len(listenerLimits[c.role]) == 0 {
			t.Errorf("%s: no listeners", c.role)
		}
		for listener, l := range listenerLimits[c.role] {
			srv, err := New(c.role, listener, ":0", http.NotFoundHandler(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if srv.ReadHeaderTimeout != c.header || srv.ReadTimeout != c.read || srv.WriteTimeout != c.write ||
				srv.IdleTimeout != c.idle || srv.MaxHeaderBytes != l.MaxHeaderBytes || l.MaxHeaderBytes <= 0 || l.Conns.Total <= 0 {
				t.Errorf("%s %s: %v %v %v %v %d, %+v", c.role, listener, srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout, srv.MaxHeaderBytes, l)
			}
		}
	}
	if _, err := LimitsFor("worker"); err == nil {
		t.Error("an unknown role has limits")
	}
	for _, c := range []struct {
		role     config.Role
		listener string
	}{{"worker", ListenerMetrics}, {config.RoleController, ListenerAPI}} {
		if _, err := New(c.role, c.listener, ":0", http.NotFoundHandler(), nil); err == nil {
			t.Errorf("%s %s: a server without a row in the table of the limits", c.role, c.listener)
		}
	}
	// The server constructors of the role packages agree with the table.
	wl, _ := LimitsFor(config.RoleWebhook)
	al, _ := LimitsFor(config.RoleAPI)
	for _, c := range []struct {
		name string
		srv  *http.Server
		l    Limits
	}{
		{"webhook.NewServer", webhook.NewServer(":0", nil, nil), wl},
		{"restapi.NewServer", restapi.NewServer(":0", nil, nil), al},
		{"jobapi.NewServer", jobapi.NewServer(":0", nil), al},
	} {
		if c.srv.ReadHeaderTimeout != c.l.ReadHeaderTimeout || c.srv.ReadTimeout != c.l.ReadTimeout ||
			c.srv.WriteTimeout != c.l.WriteTimeout || c.srv.IdleTimeout != c.l.IdleTimeout {
			t.Errorf("%s differs from the table of Spec 7.1", c.name)
		}
	}
}

// downDB is a database that does not answer.
type downDB struct{}

func (downDB) Begin(context.Context) (pgx.Tx, error) { return nil, errors.New("connection refused") }
func (downDB) Ping(context.Context) error            { return errors.New("connection refused") }
func (downDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return nil
}

func newTestLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// TestProbes: Spec 7.10 and the stop order: readiness off at the stop, the
// gates of a role, and /livez without the database (UT-19).
func TestProbes(t *testing.T) {
	h := webhook.NewHealth(downDB{}, store.RequiredSchemaAPI, nil)
	p := NewProbes(h)
	mux := http.NewServeMux()
	p.Register(mux, true)
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	if c, b := get("/livez"); c != 200 || b != webhook.BodyOK {
		t.Errorf("/livez with the database down: %d %q", c, b)
	}
	h.SetStarted()
	if c, b := get("/health"); c != 503 || b != webhook.BodyDatabaseUnavailable {
		t.Errorf("/health with the database down: %d %q", c, b)
	}
	var gateErr error = errors.New("no certificate")
	p.AddGate(func() error { return gateErr })
	if c, b := get("/readyz"); c != 503 || b != webhook.BodyNotReady {
		t.Errorf("/readyz with a failed gate: %d %q", c, b)
	}
	p.SetStopping()
	if c, b := get("/readyz"); c != 503 || b != webhook.BodyNotReady {
		t.Errorf("/readyz while stopping: %d %q", c, b)
	}
	if c, _ := get("/livez"); c != 200 {
		t.Errorf("/livez while stopping: %d", c)
	}
}

// TestProbesFunc: Spec 7.10 for depot-http, a role without a database: the
// check of the role decides /readyz; the stop and the gates still turn
// readiness off; /livez answers.
func TestProbesFunc(t *testing.T) {
	status, body := http.StatusServiceUnavailable, "store unavailable"
	p := NewProbesFunc(func(context.Context) (int, string) { return status, body })
	if p.Health() != nil {
		t.Error("a health check without a database")
	}
	mux := http.NewServeMux()
	p.Register(mux, false)
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code, rec.Body.String()
	}
	if c, b := get("/readyz"); c != 503 || b != "store unavailable" {
		t.Errorf("/readyz: %d %q", c, b)
	}
	status, body = http.StatusOK, webhook.BodyReady
	if c, b := get("/readyz"); c != 200 || b != webhook.BodyReady {
		t.Errorf("/readyz: %d %q", c, b)
	}
	p.SetStopping()
	if c, b := get("/readyz"); c != 503 || b != webhook.BodyNotReady {
		t.Errorf("/readyz while stopping: %d %q", c, b)
	}
	if c, _ := get("/livez"); c != 200 {
		t.Errorf("/livez: %d", c)
	}
}

// TestShutdownOrder: Spec 9.2 server.shutdownGrace: readiness goes off
// first, then the listeners drain the open requests, and a request that
// does not end within the grace is closed.
func TestShutdownOrder(t *testing.T) {
	h := webhook.NewHealth(downDB{}, store.RequiredSchemaAPI, nil)
	p := NewProbes(h)
	g := NewGroup(nil)
	g.WithProbes(p)

	release := make(chan struct{})
	entered := make(chan struct{})
	mux := http.NewServeMux()
	p.Register(mux, false)
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		_, _ = io.WriteString(w, "done")
	})
	srv, _ := New(config.RoleController, ListenerMetrics, "127.0.0.1:0", mux, nil)
	addr, err := g.Listen("metrics", srv)
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + addr.String()
	type result struct {
		body string
		err  error
	}
	res := make(chan result, 1)
	go func() {
		resp, err := http.Get(base + "/slow")
		if err != nil {
			res <- result{err: err}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		res <- result{body: string(b)}
	}()
	<-entered
	done := make(chan error, 1)
	go func() { done <- g.Shutdown(5 * time.Second) }()
	// Readiness is off while the open request drains.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if c, _ := p.Check(context.Background()); c == http.StatusServiceUnavailable {
			if body := probeBody(p); body == webhook.BodyNotReady {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("readiness did not go off at the stop")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	if r := <-res; r.err != nil || r.body != "done" {
		t.Errorf("the open request did not drain: %q %v", r.body, r.err)
	}
	if err := <-done; err != nil {
		t.Errorf("shutdown: %v", err)
	}
	if _, err := http.Get(base + "/livez"); err == nil {
		t.Error("the listener accepts requests after the shutdown")
	}

	// A request that outlives the grace is closed.
	g2 := NewGroup(nil)
	block := make(chan struct{})
	defer close(block)
	started := make(chan struct{})
	srv2, _ := New(config.RoleAPI, ListenerAPI, "127.0.0.1:0", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-block
	}), nil)
	addr2, err := g2.Listen("api", srv2)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = http.Get("http://" + addr2.String() + "/") }()
	<-started
	if err := g2.Shutdown(50 * time.Millisecond); err == nil {
		t.Error("no error for a request that outlived the grace")
	}
}

func probeBody(p *Probes) string {
	_, b := p.Check(context.Background())
	return b
}

// TestListenRefusesPortInUse: a port in use stops the start.
func TestListenRefusesPortInUse(t *testing.T) {
	g := NewGroup(nil)
	srv, _ := New(config.RoleWebhook, ListenerAPI, "127.0.0.1:0", http.NotFoundHandler(), nil)
	addr, err := g.Listen("a", srv)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g.Shutdown(time.Second) }()
	srv2, _ := New(config.RoleWebhook, ListenerAPI, addr.String(), http.NotFoundHandler(), nil)
	if _, err := g.Listen("b", srv2); err == nil {
		t.Error("a second listener on the same port started")
	}
}

// TestInstrument: plumbline_http_requests_total and the duration carry the
// route template, not the path (Spec 10.4.2); RouteSkip leaves a request to
// a handler that counts it; the request logger never writes the query
// (Spec 10.6 rule 3); http.ResponseController still reaches the connection
// (Spec 7.1: the handlers set their deadlines).
func TestInstrument(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := metrics.NewCommon(reg, metrics.Info{Role: "webhook", Version: "1", Revision: "r"})
	if err != nil {
		t.Fatal(err)
	}
	var logBuf strings.Builder
	log := newTestLogger(&logBuf)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Errorf("SetWriteDeadline through the middleware: %v", err)
		}
		w.WriteHeader(http.StatusTeapot)
	})
	mux.HandleFunc("GET /self", func(http.ResponseWriter, *http.Request) {})
	route := func(r *http.Request) string {
		if r.Pattern == "GET /self" {
			return RouteSkip
		}
		return PatternRoute(r)
	}
	srv := httptest.NewServer(Instrument(ListenerAPI, m, log, true, route, mux))
	defer srv.Close()
	for _, p := range []string{"/items/1?token=secret-value", "/items/2", "/nothing", "/self"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	if v := counterValue(t, m.HTTPRequests.WithLabelValues(ListenerAPI, "/items/{id}", "GET", "418")); v != 2 {
		t.Errorf("route template count %v, want 2", v)
	}
	if v := counterValue(t, m.HTTPRequests.WithLabelValues(ListenerAPI, RouteOther, "GET", "404")); v != 1 {
		t.Errorf("unmatched count %v, want 1", v)
	}
	if n := seriesCount(t, reg, "plumbline_http_requests_total"); n != 2 {
		t.Errorf("%d series, want 2 (the skipped route has none)", n)
	}
	if strings.Contains(logBuf.String(), "secret-value") || strings.Contains(logBuf.String(), "/items/1") {
		t.Errorf("the request log has the path or a query value: %s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), `"route":"/items/{id}"`) {
		t.Errorf("the request log has no route template: %s", logBuf.String())
	}
	// Spec 10.6 rule 3: one line for each request; a RouteSkip handler
	// writes its own line.
	if n := strings.Count(logBuf.String(), `"msg":"http request"`); n != 3 {
		t.Errorf("%d request lines, want 3 (none for the skipped route): %s", n, logBuf.String())
	}
}

// TestInstrumentMethodLabel: the label method has a fixed set (Spec 10.4.1:
// a client, for example a job, cannot add label values). net/http accepts
// any token as a method; each method outside the standard set counts as
// other.
// TestPatternRoute: Spec 10.4.2 "route is the route template, not the
// path"; Spec 10.3 measures the webhook target with route="/webhook". The
// label is thus the path template of the mux pattern, without the method
// and the host, the same form as the job API and the REST API write.
func TestPatternRoute(t *testing.T) {
	for _, c := range []struct{ pattern, want string }{
		{"", RouteOther},
		{"POST /webhook", "/webhook"},
		{"GET /metrics", "/metrics"},
		{"GET /livez", "/livez"},
		{"GET /items/{id}", "/items/{id}"},
		{"/webhook", "/webhook"},
		{"example.com/x/{y...}", "/x/{y...}"},
		{"GET example.com/x", "/x"},
		{"GET /", "/"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Pattern = c.pattern
		if got := PatternRoute(r); got != c.want {
			t.Errorf("PatternRoute(%q) = %q, want %q", c.pattern, got, c.want)
		}
	}
	// Through a mux: the label of a POST to /webhook is "/webhook".
	reg := prometheus.NewRegistry()
	m, err := metrics.NewCommon(reg, metrics.Info{Role: "webhook", Version: "1", Revision: "r"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /webhook", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) })
	Instrument(ListenerAPI, m, nil, false, nil, mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/webhook", nil))
	if v := counterValue(t, m.HTTPRequests.WithLabelValues(ListenerAPI, "/webhook", "POST", "202")); v != 1 {
		t.Errorf("route=\"/webhook\" count %v, want 1 (Spec 10.3)", v)
	}
}

func TestInstrumentMethodLabel(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := metrics.NewCommon(reg, metrics.Info{Role: "api", Version: "1", Revision: "r"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /job/v1/stats", func(http.ResponseWriter, *http.Request) {})
	srv := httptest.NewServer(Instrument(ListenerJobAPI, m, nil, false, nil, mux))
	defer srv.Close()
	for _, method := range []string{"M123", "M124", "X0", "get", "GET", "PATCH"} {
		rq, err := http.NewRequest(method, srv.URL+"/job/v1/stats", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(rq)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	methods := map[string]bool{}
	for _, mf := range mfs {
		if mf.GetName() != "plumbline_http_requests_total" && mf.GetName() != "plumbline_http_request_duration_seconds" {
			continue
		}
		for _, mt := range mf.GetMetric() {
			for _, l := range mt.GetLabel() {
				if l.GetName() == "method" {
					methods[l.GetValue()] = true
				}
			}
		}
	}
	for _, bad := range []string{"M123", "M124", "X0", "get"} {
		if methods[bad] {
			t.Errorf("a series has method=%q", bad)
		}
	}
	for _, want := range []string{"other", "GET", "PATCH"} {
		if !methods[want] {
			t.Errorf("no series with method=%q: %v", want, methods)
		}
	}
	if v := counterValue(t, m.HTTPRequests.WithLabelValues(ListenerJobAPI, RouteOther, "other", "405")); v != 4 {
		t.Errorf("other count %v, want 4", v)
	}
}

// TestMethodLabel: the fixed set of the label method (Spec 10.4.1); the
// helper lives in the package metrics, so that restapi uses it as well.
func TestMethodLabel(t *testing.T) {
	for in, want := range map[string]string{
		"GET": "GET", "HEAD": "HEAD", "POST": "POST", "PUT": "PUT", "DELETE": "DELETE",
		"PATCH": "PATCH", "OPTIONS": "OPTIONS", "CONNECT": "other", "TRACE": "other",
		"get": "other", "M123": "other", "": "other",
	} {
		if got := metrics.MethodLabel(in); got != want {
			t.Errorf("metrics.MethodLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestMetricsMux: port 9090 serves /metrics, and the probes only when asked
// (Spec 7.1).
func TestMetricsMux(t *testing.T) {
	reg := prometheus.NewRegistry()
	if _, err := metrics.NewCommon(reg, metrics.Info{Role: "api"}); err != nil {
		t.Fatal(err)
	}
	p := NewProbes(webhook.NewHealth(downDB{}, 1, nil))
	for _, c := range []struct {
		probes *Probes
		livez  int
	}{{nil, 404}, {p, 200}} {
		srv := httptest.NewServer(MetricsMux(reg, c.probes))
		resp, err := http.Get(srv.URL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(b), "plumbline_build_info") {
			t.Errorf("/metrics: %d", resp.StatusCode)
		}
		resp, err = http.Get(srv.URL + "/livez")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != c.livez {
			t.Errorf("/livez: %d, want %d", resp.StatusCode, c.livez)
		}
		srv.Close()
	}
}

// writeCert writes a self-signed certificate for dns with the given expiry.
func writeCert(t *testing.T, dir, name, dns string, notAfter time.Time) (certFile, keyFile string, certPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: dns},
		DNSNames: []string{dns}, NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	if ip := net.ParseIP(dns); ip != nil {
		tpl.IPAddresses = []net.IP{ip}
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
	certFile, keyFile = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile, certPEM
}

// TestCertSourceReload: Spec 11.8.5 rule 3: the role reads a certificate
// file again when it changes, without a restart; a missing file is not
// ready (Spec 7.10) and loads when it appears.
func TestCertSourceReload(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	src := NewCertFiles(certFile, keyFile)
	if src.Err() == nil {
		t.Fatal("a missing certificate is loaded")
	}
	first := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	c1, k1, _ := writeCert(t, dir, "a", "job-api", first)
	mustRename(t, c1, certFile)
	mustRename(t, k1, keyFile)
	waitFor(t, func() bool { return src.Err() == nil })
	if !src.NotAfter().Equal(first) {
		t.Errorf("NotAfter %v, want %v", src.NotAfter(), first)
	}
	second := first.Add(48 * time.Hour)
	c2, k2, _ := writeCert(t, dir, "b", "job-api", second)
	mustRename(t, c2, certFile)
	mustRename(t, k2, keyFile)
	waitFor(t, func() bool {
		_, _ = src.Certificate(nil)
		return src.NotAfter().Equal(second)
	})

	// The job API listener serves the renewed certificate.
	ts := httptest.NewUnstartedServer(http.NotFoundHandler())
	ts.TLS = JobAPITLS(src)
	ts.StartTLS()
	defer ts.Close()
	// A server name, because httptest adds its own certificate for clients without one.
	conn, err := tls.Dial("tcp", ts.Listener.Addr().String(), &tls.Config{ServerName: "job-api", InsecureSkipVerify: true}) //nolint:gosec // test reads the served certificate
	if err != nil {
		t.Fatal(err)
	}
	if got := conn.ConnectionState().PeerCertificates[0].NotAfter; !got.Equal(second) {
		t.Errorf("served certificate expires %v, want %v", got, second)
	}
	_ = conn.Close()
}

func mustRename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestServerHTTPS: the subset of ServerHttpsConfig (Spec 11.8.2): SNI by
// name, the base for clients without SNI (and for all names without
// SNIConfig), an unknown name with SNIConfig fails, a
// client certificate is required with requestCert and rejectUnauthorized,
// and the minimum version is TLS 1.2.
func TestServerHTTPS(t *testing.T) {
	dir := t.TempDir()
	baseCert, baseKey, _ := writeCert(t, dir, "base", "base.test", time.Now().Add(time.Hour))
	sniCert, sniKey, _ := writeCert(t, dir, "sni", "sni.test", time.Now().Add(time.Hour))
	caCert, caKey, caPEM := writeCert(t, dir, "client", "client", time.Now().Add(time.Hour))

	serve := func(c *config.ServerHTTPSConfig) (*httptest.Server, *HTTPS) {
		h, err := ServerHTTPS(c)
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
		ts.TLS = h.Config
		ts.StartTLS()
		t.Cleanup(ts.Close)
		return ts, h
	}
	dial := func(ts *httptest.Server, name string, certs ...tls.Certificate) (*x509.Certificate, error) {
		conn, err := tls.Dial("tcp", ts.Listener.Addr().String(), &tls.Config{
			ServerName: name, InsecureSkipVerify: true, Certificates: certs, //nolint:gosec // test reads the served certificate
		})
		if err != nil {
			return nil, err
		}
		defer func() { _ = conn.Close() }()
		if err := conn.Handshake(); err != nil {
			return nil, err
		}
		// A refused client certificate shows at the first read.
		_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		if _, err := conn.Read(make([]byte, 1)); err != nil && !isTimeout(err) {
			return nil, err
		}
		return conn.ConnectionState().PeerCertificates[0], nil
	}

	ts, h := serve(&config.ServerHTTPSConfig{
		BaseConfig: &config.TLSServerOptions{Cert: "file://" + baseCert, Key: "file://" + baseKey},
		SNIConfig:  map[string]config.TLSServerOptions{"sni.test": {Cert: "file://" + sniCert, Key: "file://" + sniKey}},
	})
	if len(h.Sources) != 2 {
		t.Errorf("%d sources", len(h.Sources))
	}
	if c, err := dial(ts, "sni.test"); err != nil || c.Subject.CommonName != "sni.test" {
		t.Errorf("SNI name: %v %v", c, err)
	}
	// Spec 11.8.2: with SNIConfig, baseConfig serves only the clients
	// without SNI, and an unknown name is refused, as in EE.
	if c, err := dial(ts, "other.test"); err == nil {
		t.Errorf("an unknown name with baseConfig and SNIConfig passed with %s", c.Subject.CommonName)
	}
	if c, err := dial(ts, ""); err != nil || c.Subject.CommonName != "base.test" {
		t.Errorf("a client without SNI: %v %v", c, err)
	}
	onlyBase, _ := serve(&config.ServerHTTPSConfig{
		BaseConfig: &config.TLSServerOptions{Cert: "file://" + baseCert, Key: "file://" + baseKey},
	})
	if c, err := dial(onlyBase, "any.test"); err != nil || c.Subject.CommonName != "base.test" {
		t.Errorf("any name without SNIConfig: %v %v", c, err)
	}

	onlySNI, _ := serve(&config.ServerHTTPSConfig{
		SNIConfig: map[string]config.TLSServerOptions{"sni.test": {Cert: "file://" + sniCert, Key: "file://" + sniKey}},
	})
	if _, err := dial(onlySNI, "unknown.test"); err == nil {
		t.Error("an unknown name passed without baseConfig")
	}
	if _, err := dial(onlySNI, ""); err == nil {
		t.Error("a client without SNI passed without baseConfig")
	}

	data, _ := os.ReadFile(baseCert)
	mtls, _ := serve(&config.ServerHTTPSConfig{BaseConfig: &config.TLSServerOptions{
		Cert: string(data), Key: "file://" + baseKey, CA: []string{string(caPEM)}, RequestCert: true, RejectUnauthorized: true,
	}})
	if _, err := dial(mtls, "base.test"); err == nil {
		t.Error("a client without a certificate passed requestCert and rejectUnauthorized")
	}
	client, err := tls.LoadX509KeyPair(caCert, caKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dial(mtls, "base.test", client); err != nil {
		t.Errorf("a client with a certificate of the CA: %v", err)
	}
	if h.Config.MinVersion != tls.VersionTLS12 {
		t.Error("the minimum version is not TLS 1.2")
	}
	if _, err := ServerHTTPS(&config.ServerHTTPSConfig{}); err == nil {
		t.Error("an empty configuration passed")
	}
}

func isTimeout(err error) bool {
	var ne interface{ Timeout() bool }
	return errors.As(err, &ne) && ne.Timeout()
}

// TestClientTLS: Spec 11.8.3: ca adds to the system roots, replaceSystemCAs
// keeps only ca, verification stays on (EE-235).
func TestClientTLS(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, certPEM := writeCert(t, dir, "srv", "127.0.0.1", time.Now().Add(time.Hour))
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	ts.StartTLS()
	defer ts.Close()

	plain, err := HTTPClient(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Get(ts.URL); err == nil {
		t.Error("a certificate of an unknown CA passed")
	}
	for _, replace := range []bool{false, true} {
		c, err := HTTPClient(&config.ClientHTTPSConfig{CA: []string{string(certPEM)}, ReplaceSystemCAs: replace}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.Transport.(*http.Transport).TLSClientConfig.InsecureSkipVerify {
			t.Fatal("verification is off")
		}
		resp, err := c.Get(ts.URL)
		if err != nil {
			t.Errorf("replace=%v: %v", replace, err)
			continue
		}
		_ = resp.Body.Close()
	}
	if _, err := ClientTLS(&config.ClientHTTPSConfig{CA: []string{"not a pem value"}}); err == nil {
		t.Error("a bad ca value passed")
	}
}

// counterValue reads one counter series.
func counterValue(t *testing.T, c prometheus.Counter) float64 {
	t.Helper()
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

// seriesCount counts the series of one metric family of reg.
func seriesCount(t *testing.T, reg prometheus.Gatherer, name string) int {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == name {
			return len(mf.GetMetric())
		}
	}
	return 0
}
