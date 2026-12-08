package httpcache

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// testCA is a throwaway CA for the upstream test servers.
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

// leaf returns a server certificate for names.
func (ca *testCA) leaf(t *testing.T, names ...string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		DNSNames: names, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// upstream is a TLS test server that answers for any host name: the dial
// seam of UpstreamOptions sends each host:443 to it. It records each
// request.
type upstream struct {
	srv   *httptest.Server
	ca    *testCA
	mu    sync.Mutex
	reqs  []*http.Request
	count atomic.Int64
}

var upstreamNames = []string{"github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com",
	"containerbase.github.io", "nodejs.org", "osv-vulnerabilities.storage.googleapis.com", "example.org"}

func newUpstreamServer(t *testing.T, h http.HandlerFunc) *upstream {
	t.Helper()
	u := &upstream{ca: newTestCA(t)}
	u.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.count.Add(1)
		u.mu.Lock()
		u.reqs = append(u.reqs, r.Clone(context.Background()))
		u.mu.Unlock()
		h(w, r)
	}))
	u.srv.TLS = &tls.Config{Certificates: []tls.Certificate{u.ca.leaf(t, upstreamNames...)}}
	u.srv.StartTLS()
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) requests() []*http.Request {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]*http.Request(nil), u.reqs...)
}

// options returns the test seams of the upstream client: each dial goes to
// the test server, and the roots are the test CA.
func (u *upstream) options() UpstreamOptions {
	addr := u.srv.Listener.Addr().String()
	return UpstreamOptions{
		ConnectTimeout: 5 * time.Second, HeaderTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		RootCAs: u.ca.pool,
	}
}

// defaultHosts is the release list of Spec 6.6 "Allowlist".
func defaultHosts() []config.DepotHost {
	b := config.Budget{Concurrency: 8}
	return []config.DepotHost{
		{Host: "github.com", Replace: true, OtherPaths: "pass", Budget: &b,
			Rules: []config.DepotRule{
				{Path: "/renovatebot/osv-offline/releases/latest/download/osv-offline.zip", Class: "osv"},
				{Path: "/*/*/releases/download/**", Class: "immutable"},
			},
			RedirectTargets: []string{"release-assets.githubusercontent.com", "objects.githubusercontent.com"}},
		{Host: "containerbase.github.io", Replace: true, OtherPaths: "refuse",
			Rules: []config.DepotRule{{Path: "/**", Class: "index"}}},
		{Host: "nodejs.org", Replace: true, OtherPaths: "pass",
			Rules: []config.DepotRule{{Path: "/dist/index.json", Class: "index"}, {Path: "/dist/v*/**", Class: "immutable"}}},
		{Host: "osv-vulnerabilities.storage.googleapis.com", OtherPaths: "refuse",
			Rules: []config.DepotRule{{Path: "/*/all.zip", Class: "osv"}}},
	}
}

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fixture is one depot-http mirror handler over a test upstream.
type fixture struct {
	t     *testing.T
	up    *upstream
	h     *Handler
	store *DiskStore
	m     *metrics.DepotHTTP
	clock *clock
	srv   *httptest.Server
	log   *strings.Builder
}

type fixtureOpt func(*Options, *UpstreamOptions)

func newFixture(t *testing.T, up http.HandlerFunc, opts ...fixtureOpt) *fixture {
	t.Helper()
	f := &fixture{t: t, up: newUpstreamServer(t, up), clock: newClock(), log: &strings.Builder{}}
	allow, err := NewAllowlist(defaultHosts(), config.Budget{Concurrency: 16})
	if err != nil {
		t.Fatal(err)
	}
	f.store, err = OpenStore(t.TempDir(), 1<<30, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Load(); err != nil {
		t.Fatal(err)
	}
	f.m, err = metrics.NewDepotHTTP(prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	uo := f.up.options()
	o := Options{
		Allowlist: allow, Store: f.store, DefaultBudget: config.Budget{Concurrency: 16}, Metrics: f.m,
		MaxObjectBytes: 1 << 20, MaxQueueWait: 2 * time.Second, RedirectMaxHops: 5, Version: "1.2.3",
		Now: f.clock.Now, Log: slog.New(slog.NewTextHandler(&lockedWriter{b: f.log}, nil)),
	}
	for _, fn := range opts {
		fn(&o, &uo)
	}
	o.Upstream = NewUpstream(uo)
	f.h, err = NewHandler(o)
	if err != nil {
		t.Fatal(err)
	}
	f.srv = httptest.NewServer(PerWriteDeadline(WriteDeadline, f.h))
	t.Cleanup(f.srv.Close)
	return f
}

type lockedWriter struct {
	mu sync.Mutex
	b  *strings.Builder
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// get sends a mirror request and returns the status, the depot result and
// the body.
func (f *fixture) do(method, path string, hdr ...string) (*http.Response, string) {
	f.t.Helper()
	req, err := http.NewRequest(method, f.srv.URL+path, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp, string(b)
}

func (f *fixture) get(path string, hdr ...string) (*http.Response, string) {
	f.t.Helper()
	return f.do(http.MethodGet, path, hdr...)
}

// requests returns plumbline_depot_http_requests_total{host,result}.
func (f *fixture) requests(host, result string) float64 {
	return counterValue(f.m.Requests.WithLabelValues(host, result))
}

// counterValue reads a counter or a gauge. The module has no
// prometheus/testutil dependency, so the test reads the client model.
func counterValue(c prometheus.Metric) float64 {
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		return -1
	}
	if m.Counter != nil {
		return m.Counter.GetValue()
	}
	if m.Gauge != nil {
		return m.Gauge.GetValue()
	}
	if m.Histogram != nil {
		return float64(m.Histogram.GetSampleCount())
	}
	return -1
}

// expect checks the status and the X-Plumbline-Depot result of an answer.
func expect(t *testing.T, resp *http.Response, status int, result string) {
	t.Helper()
	if resp.StatusCode != status || resp.Header.Get(HeaderDepot) != result {
		t.Errorf("got %d %q, want %d %q", resp.StatusCode, resp.Header.Get(HeaderDepot), status, result)
	}
}
