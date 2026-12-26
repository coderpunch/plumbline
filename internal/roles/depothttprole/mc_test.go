package depothttprole_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/depot/mcproxy"
	"github.com/coderpunch/plumbline/internal/server"
	"github.com/coderpunch/plumbline/internal/testfake/mend"
)

// mcKey is the Mend key of the role tests. It must not reach a log line,
// a metric or an answer (Spec 6.12, Spec 7.8 "Log", Spec 11.12).
const mcKey = "mend-role-key-0f1e2d3c4b5a69788796a5b4"

// startMend serves the fake Mend server over TLS with a certificate of the
// test CA for mend.test.
func startMend(t *testing.T, ca *testCA) (*mend.Server, string) {
	t.Helper()
	fake := mend.New("/")
	srv := httptest.NewUnstartedServer(fake)
	c, _, _ := ca.leaf(t, time.Now().Add(24*time.Hour), "mend.test")
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{c}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return fake, srv.Listener.Addr().String()
}

// mcReplica starts depot-http with the Merge Confidence proxy on and its
// Mend client pointed at the fake through the dial seam. A nil roots takes
// the production path: the client HTTPS options of Spec 11.8 with reload.
func mcReplica(t *testing.T, ca *testCA, addr string, roots *x509.CertPool, opts ...replicaOpt) *replica {
	t.Helper()
	up := newUpstream(t, ca, func(w http.ResponseWriter, r *http.Request) {})
	seams := up.seams(ca)
	seams.MergeConfidence = mcproxy.TransportOptions{
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		RootCAs: roots,
	}
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte(mcKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return startReplicaSeams(t, ca, seams, append([]replicaOpt{func(env map[string]string) {
		env["PLUMBLINE_DEPOT_MERGE_CONFIDENCE_ENABLED"] = "true"
		env["PLUMBLINE_MC_KEY_FILE"] = keyFile
		env["PLUMBLINE_MERGE_CONFIDENCE_ENDPOINT"] = "https://mend.test/"
	}}, opts...)...)
}

// TestMergeConfidenceOverTLS is Spec 6.12 and Spec 6.6 at the role level
// (UT-17 support, IT-25 and ST-18 parts): with
// depot.mergeConfidence.enabled the mirror listener of depot-http serves
// the two read paths through TLS, swaps the placeholder for the Mend key
// from PLUMBLINE_MC_KEY_FILE, refuses other paths and methods, counts
// plumbline_mc_proxy_requests_total, and never writes the key to a log
// line or to /metrics.
func TestMergeConfidenceOverTLS(t *testing.T) {
	ca := newTestCA(t)
	fake, addr := startMend(t, ca)
	fake.Set("api/mc/json/npm/@scope%2fpkg/1.0.0/1.1.0", mend.Answer{Body: `{"confidence":"high"}`})
	r := mcReplica(t, ca, addr, ca.pool)
	r.waitReady(server.ListenerMirror, 200, "ready")

	resp, body := r.do("GET", r.url(server.ListenerMirror, "/mc/api/mc/json/npm/@scope%2fpkg/1.0.0/1.1.0"),
		"Bearer plumbline-mc-placeholder", "", "Cookie", "c=1")
	if resp.StatusCode != 200 || body != `{"confidence":"high"}` {
		t.Fatalf("lookup: %d %q", resp.StatusCode, body)
	}
	if resp, _ := r.get("/mc/api/mc/availability"); resp.StatusCode != 200 {
		t.Errorf("availability: %d", resp.StatusCode)
	}
	reqs := fake.Requests()
	if len(reqs) != 2 {
		t.Fatalf("%d upstream requests", len(reqs))
	}
	if reqs[0].RequestURI != "/api/mc/json/npm/@scope%2fpkg/1.0.0/1.1.0" || reqs[0].Host != "mend.test" {
		t.Errorf("upstream %q %q", reqs[0].RequestURI, reqs[0].Host)
	}
	if got := reqs[0].Header.Get("Authorization"); got != "Bearer "+mcKey {
		t.Error("the upstream Authorization is not the Mend key")
	}
	if reqs[0].Header.Get("Cookie") != "" || reqs[0].Header.Get("Accept-Encoding") != "" ||
		reqs[0].Header.Get("User-Agent") != "plumbline/1.2.3-test" {
		t.Errorf("upstream headers %v", reqs[0].Header)
	}

	if resp, body := r.get("/mc/api/mc/json/npm/a/1"); resp.StatusCode != 404 || body != "404 page not found\n" {
		t.Errorf("other path: %d %q", resp.StatusCode, body)
	}
	if resp, body := r.do("HEAD", r.url(server.ListenerMirror, "/mc/api/mc/availability"), "", ""); resp.StatusCode != 405 ||
		resp.Header.Get("Allow") != "GET" || body != "" {
		t.Errorf("HEAD: %d %v", resp.StatusCode, resp.Header)
	}
	if fake.Count() != 2 {
		t.Errorf("a refusal reached Mend: %d requests", fake.Count())
	}
	if got := r.metric("plumbline_mc_proxy_requests_total", map[string]string{"path": "json", "code": "200"}); got != 1 {
		t.Errorf("requests_total{json,200} = %v", got)
	}
	if got := r.metric("plumbline_mc_proxy_requests_total", map[string]string{"path": "refused", "code": "404"}); got != 1 {
		t.Errorf("requests_total{refused,404} = %v", got)
	}
	_, metricsText := r.do("GET", r.url(server.ListenerMetrics, "/metrics"), "", "")
	if !strings.Contains(metricsText, `route="/mc/{path...}"`) {
		t.Error("no server request metric with the route /mc/{path...}")
	}
	for name, text := range map[string]string{"log": r.log.String(), "metrics": metricsText} {
		if strings.Contains(text, mcKey) {
			t.Errorf("the Mend key is in the %s", name)
		}
	}
	if !strings.Contains(r.log.String(), `"upstream_host":"mend.test"`) {
		t.Error("no start line with the upstream host")
	}
}

// TestMergeConfidenceOffRole is Spec 6.6 and Spec 6.12 "Metrics": with the
// switch off (the release default) each /mc/ path gets the plain 404, no
// request reaches Mend, and the proxy counts nothing.
func TestMergeConfidenceOffRole(t *testing.T) {
	ca := newTestCA(t)
	up := newUpstream(t, ca, func(w http.ResponseWriter, r *http.Request) {})
	r := startReplica(t, ca, up)
	r.waitReady(server.ListenerMirror, 200, "ready")
	for _, p := range []string{"/mc/api/mc/availability", "/mc/api/mc/json/npm/a/1/2", "/mc"} {
		if resp, body := r.get(p); resp.StatusCode != 404 || body != "404 page not found\n" {
			t.Errorf("%s: %d %q", p, resp.StatusCode, body)
		}
	}
	if resp, _ := r.do("POST", r.url(server.ListenerMirror, "/mc/api/mc/availability"), "", ""); resp.StatusCode != 404 {
		t.Errorf("POST while off: %d", resp.StatusCode)
	}
	if up.count.Load() != 0 {
		t.Error("upstream request")
	}
	if got := r.metric("plumbline_mc_proxy_requests_total", map[string]string{"path": "refused"}); got != -1 {
		t.Errorf("the proxy counted while off: %v", got)
	}
	if strings.Contains(r.log.String(), "merge confidence proxy on") {
		t.Error("start line while off")
	}
}

// TestMergeConfidenceCAReload is Spec 6.12 "Authentication swap" and Spec
// 11.8.5 rule 3 (ET-14 support, M5 Q-87): without a test seam for the roots,
// the Mend client verifies the certificate of Mend with the client HTTPS
// options of the role (here only the configured ca, replaceSystemCAs), so a
// Mend certificate of another CA gets 502 upstream-error, and a change of the
// ca file to the CA of Mend takes effect without a restart.
func TestMergeConfidenceCAReload(t *testing.T) {
	ca := newTestCA(t)
	other := newTestCA(t)
	fake, addr := startMend(t, ca)
	pemOf := func(c *testCA) []byte {
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.cert.Raw})
	}
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, pemOf(other), 0o600); err != nil {
		t.Fatal(err)
	}
	r := mcReplica(t, ca, addr, nil, func(env map[string]string) {
		env["PLUMBLINE_CLIENT_HTTPS_CONFIG"] = `{"ca":"file://` + caFile + `","replaceSystemCAs":true}`
	})
	r.waitReady(server.ListenerMirror, 200, "ready")

	// The Mend certificate is of a CA that the ca file does not hold: 502
	// upstream-error, and no request reaches Mend.
	if resp, body := r.get("/mc/api/mc/availability"); resp.StatusCode != http.StatusBadGateway ||
		!strings.Contains(body, mcproxy.CodeUpstreamError) {
		t.Fatalf("a Mend certificate of an unknown CA: %d %q, want 502 %s (verification is off)",
			resp.StatusCode, body, mcproxy.CodeUpstreamError)
	}
	if fake.Count() != 0 {
		t.Fatalf("%d requests reached Mend through a failed verification", fake.Count())
	}
	// The ca file now holds the CA of Mend: no restart needed.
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
		resp, body := r.get("/mc/api/mc/availability")
		if resp.StatusCode == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the change of the ca file (try %d): %d %q, want 200 without a restart", n, resp.StatusCode, body)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if got := fake.Requests(); len(got) == 0 || got[len(got)-1].Header.Get("Authorization") != "Bearer "+mcKey {
		t.Error("the request after the reload has not the Mend key")
	}
}

// mcConfig writes a configuration file with the given keys below
// depot.mergeConfidence and points PLUMBLINE_CONFIG_FILE at it: these keys
// have no variables (Spec 9.2).
func mcConfig(t *testing.T, keys ...string) replicaOpt {
	t.Helper()
	body := "schemaVersion: 1\ngithub:\n  appId: 12345\ndepot:\n  mergeConfidence:\n"
	for _, k := range keys {
		body += "    " + k + "\n"
	}
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return func(env map[string]string) { env["PLUMBLINE_CONFIG_FILE"] = p }
}

// mcResult is the answer to one lookup.
type mcResult struct {
	status  int
	body    string
	header  http.Header
	elapsed time.Duration
	err     error
}

// lookup sends GET path to the mirror listener with a deadline. It never
// calls t.Fatal, so a goroutine of the test may call it.
func (r *replica) lookup(path string, timeout time.Duration) mcResult {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.url(server.ListenerMirror, path), nil)
	if err != nil {
		return mcResult{err: err}
	}
	start := time.Now()
	resp, err := r.client.Do(req)
	if err != nil {
		return mcResult{err: err, elapsed: time.Since(start)}
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return mcResult{status: resp.StatusCode, body: string(b), header: resp.Header, elapsed: time.Since(start), err: err}
}

// waitFor waits up to 5 s until cond is true.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestMergeConfidenceResponseStoreRole is Spec 6.12 "Single flight and the
// response store" and Spec 11.12.2 rule 8 at the role level (OD-4,
// FR-SUB-011; m5s3 mc-role-wiring-test): the role passes
// depot.mergeConfidence.responseCacheTTL to the proxy. With the default 0s
// the proxy stores no answer, so the same lookup twice in a row reaches Mend
// twice. With 10m the second lookup is an answer of the store: it counts in
// plumbline_mc_proxy_requests_total and not as coalesced (Spec 6.12,
// ADR-039).
func TestMergeConfidenceResponseStoreRole(t *testing.T) {
	const path = "/mc/api/mc/json/npm/lodash/4.17.20/4.17.21"
	for _, c := range []struct {
		name     string
		keys     []string // nil: the release defaults
		upstream int
	}{
		{"default 0s stores nothing", nil, 2},
		{"responseCacheTTL 10m", []string{"responseCacheTTL: 10m"}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			ca := newTestCA(t)
			fake, addr := startMend(t, ca)
			fake.Set(strings.TrimPrefix(path, "/mc/"), mend.Answer{Body: `{"confidence":"high"}`})
			var opts []replicaOpt
			if c.keys != nil {
				opts = append(opts, mcConfig(t, c.keys...))
			}
			r := mcReplica(t, ca, addr, ca.pool, opts...)
			r.waitReady(server.ListenerMirror, 200, "ready")
			for i := 1; i <= 2; i++ {
				if resp, body := r.get(path); resp.StatusCode != 200 || body != `{"confidence":"high"}` {
					t.Fatalf("lookup %d: %d %q", i, resp.StatusCode, body)
				}
			}
			if got := fake.Count(); got != c.upstream {
				t.Errorf("%d requests reached Mend for two lookups in a row, want %d", got, c.upstream)
			}
			if got := r.metric("plumbline_mc_proxy_requests_total", map[string]string{"path": "json", "code": "200"}); got != 2 {
				t.Errorf("requests_total{json,200} = %v, want 2", got)
			}
			if got := r.metric("plumbline_mc_proxy_coalesced_total", nil); got != 0 {
				t.Errorf("coalesced_total = %v, want 0: no lookup joined one in flight", got)
			}
		})
	}
}

// TestMergeConfidenceDatasourcesRole is Spec 7.8 "Proxy contract"
// ("Datasources | depot.mergeConfidence.datasources ... The proxy refuses
// another datasource with 404") and Spec 6.12 "Paths" at the role level
// (FR-SUB-008; m5s4 mc-datasources-wiring-test): the role passes the
// configured list to the proxy, not the release default. With [npm] an npm
// lookup reaches Mend; a pypi and a maven lookup, both in the release
// default, get the plain 404 and count as refused, and the Mend key does
// not go out for them.
func TestMergeConfidenceDatasourcesRole(t *testing.T) {
	ca := newTestCA(t)
	fake, addr := startMend(t, ca)
	fake.Set("api/mc/json/npm/a/1/2", mend.Answer{Body: `{"confidence":"high"}`})
	r := mcReplica(t, ca, addr, ca.pool, mcConfig(t, "datasources: [npm]"))
	r.waitReady(server.ListenerMirror, 200, "ready")
	if resp, body := r.get("/mc/api/mc/json/npm/a/1/2"); resp.StatusCode != 200 || body != `{"confidence":"high"}` {
		t.Fatalf("npm lookup: %d %q", resp.StatusCode, body)
	}
	for _, path := range []string{"/mc/api/mc/json/pypi/a/1/2", "/mc/api/mc/json/maven/org.example%3Aa/1.0/2.0"} {
		if resp, body := r.get(path); resp.StatusCode != 404 || body != "404 page not found\n" {
			t.Errorf("%s with datasources [npm]: %d %q, want the plain 404", path, resp.StatusCode, body)
		}
	}
	if got := fake.Count(); got != 1 {
		t.Errorf("%d requests reached Mend, want 1 (the npm lookup)", got)
	}
	if got := r.metric("plumbline_mc_proxy_requests_total", map[string]string{"path": "refused", "code": "404"}); got != 2 {
		t.Errorf("requests_total{refused,404} = %v, want 2", got)
	}
	if got := r.metric("plumbline_mc_proxy_requests_total", map[string]string{"path": "json", "code": "200"}); got != 1 {
		t.Errorf("requests_total{json,200} = %v, want 1", got)
	}
}

// TestMergeConfidenceBudgetRole is Spec 6.12 "Configuration" and Spec
// 11.12.2 rule 11 at the role level (m5s3 mc-role-wiring-test): the role
// passes depot.mergeConfidence.budget and maxQueueWait to the proxy. With
// concurrency 1 a second lookup does not reach Mend while the first one is
// in flight. It waits up to maxQueueWait for the slot: with 2s it gets its
// answer when the first lookup ends; with 100ms it gets 429
// budget-exceeded with Retry-After, not before maxQueueWait.
func TestMergeConfidenceBudgetRole(t *testing.T) {
	const (
		first  = "/mc/api/mc/json/npm/a/1.0.0/1.0.1"
		second = "/mc/api/mc/json/npm/b/2.0.0/2.0.1"
	)
	// start runs a replica with the keys, holds Mend and sends the first
	// lookup; it returns when that lookup is in flight at Mend.
	start := func(t *testing.T, keys ...string) (*mend.Server, *replica, chan mcResult) {
		t.Helper()
		ca := newTestCA(t)
		fake, addr := startMend(t, ca)
		r := mcReplica(t, ca, addr, ca.pool, mcConfig(t, keys...))
		r.waitReady(server.ListenerMirror, 200, "ready")
		fake.Hold()
		t.Cleanup(fake.Release)
		a := make(chan mcResult, 1)
		go func() { a <- r.lookup(first, 10*time.Second) }()
		waitFor(t, "the first lookup in flight at Mend", func() bool { return fake.InFlight() == 1 })
		return fake, r, a
	}

	t.Run("maxQueueWait 2s waits for the slot", func(t *testing.T) {
		fake, r, a := start(t, "budget: {concurrency: 1}", "maxQueueWait: 2s")
		b := make(chan mcResult, 1)
		go func() { b <- r.lookup(second, 10*time.Second) }()
		time.Sleep(300 * time.Millisecond)
		if n, most := fake.Count(), fake.MaxInFlight(); n != 1 || most != 1 {
			t.Errorf("while the first lookup is in flight: %d requests reached Mend, %d at once; want 1 (budget concurrency 1)", n, most)
		}
		fake.Release()
		for _, res := range []mcResult{<-a, <-b} {
			if res.err != nil || res.status != 200 {
				t.Errorf("lookup: %d %q %v, want 200 (the second one waits up to maxQueueWait 2s)", res.status, res.body, res.err)
			}
		}
		if n := fake.Count(); n != 2 {
			t.Errorf("%d requests reached Mend, want 2", n)
		}
	})

	t.Run("maxQueueWait 100ms ends the wait", func(t *testing.T) {
		fake, r, a := start(t, "budget: {concurrency: 1}", "maxQueueWait: 100ms")
		res := r.lookup(second, 5*time.Second)
		fake.Release()
		if res.err != nil || res.status != http.StatusTooManyRequests || !strings.Contains(res.body, mcproxy.CodeBudgetExceeded) {
			t.Fatalf("second lookup over the budget: %d %q %v, want 429 %s", res.status, res.body, res.err, mcproxy.CodeBudgetExceeded)
		}
		if s, err := strconv.Atoi(res.header.Get("Retry-After")); err != nil || s < 1 {
			t.Errorf("Retry-After %q, want whole seconds, at least 1", res.header.Get("Retry-After"))
		}
		if res.elapsed < 80*time.Millisecond {
			t.Errorf("429 after %s, before maxQueueWait 100ms", res.elapsed)
		}
		if res := <-a; res.err != nil || res.status != 200 {
			t.Errorf("first lookup: %d %q %v, want 200", res.status, res.body, res.err)
		}
		if n := fake.Count(); n != 1 {
			t.Errorf("%d requests reached Mend, want 1: the refused lookup must not reach it", n)
		}
	})
}

// TestMergeConfidenceUpstreamTimeoutRole is Spec 6.12 "Status
// pass-through" at the role level (m5s3 mc-role-wiring-test): the role
// passes depot.mergeConfidence.upstreamTimeout to the proxy, so a Mend
// server that sends no answer gives 504 upstream-timeout after that time
// (300ms here), well before the deadline of the test client.
func TestMergeConfidenceUpstreamTimeoutRole(t *testing.T) {
	ca := newTestCA(t)
	fake, addr := startMend(t, ca)
	fake.Set(mend.PathAvailability, mend.Answer{Hang: true})
	r := mcReplica(t, ca, addr, ca.pool, mcConfig(t, "upstreamTimeout: 300ms"))
	r.waitReady(server.ListenerMirror, 200, "ready")
	res := r.lookup("/mc/api/mc/availability", 5*time.Second)
	if res.err != nil || res.status != http.StatusGatewayTimeout || !strings.Contains(res.body, mcproxy.CodeUpstreamTimeout) {
		t.Fatalf("a Mend server that does not answer: %d %q %v after %s, want 504 %s (upstreamTimeout 300ms)",
			res.status, res.body, res.err, res.elapsed, mcproxy.CodeUpstreamTimeout)
	}
	if res.elapsed < 250*time.Millisecond || res.elapsed > 3*time.Second {
		t.Errorf("504 after %s, want about 300ms (upstreamTimeout)", res.elapsed)
	}
}

// TestMergeConfidenceConnectTimeoutRole pins the design choice of
// depothttprole (Spec 6.12 gives no connect timeout; m5s3
// mc-role-wiring-test): depot.http.upstreamConnectTimeout bounds the TCP
// connection and the TLS handshake to Mend. A Mend address that accepts the
// connection and never answers the handshake gives 502 upstream-error
// (Spec 6.12 "Status pass-through": connection or TLS error) after that
// time (200ms here), not 504 after upstreamTimeout (5s).
func TestMergeConfidenceConnectTimeoutRole(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	ca := newTestCA(t)
	r := mcReplica(t, ca, ln.Addr().String(), ca.pool, mcConfig(t, "upstreamTimeout: 5s"), func(env map[string]string) {
		env["PLUMBLINE_DEPOT_HTTP_UPSTREAM_CONNECT_TIMEOUT"] = "200ms"
	})
	r.waitReady(server.ListenerMirror, 200, "ready")
	res := r.lookup("/mc/api/mc/availability", 8*time.Second)
	if res.err != nil || res.status != http.StatusBadGateway || !strings.Contains(res.body, mcproxy.CodeUpstreamError) {
		t.Fatalf("a TLS handshake that never ends: %d %q %v after %s, want 502 %s (depot.http.upstreamConnectTimeout 200ms)",
			res.status, res.body, res.err, res.elapsed, mcproxy.CodeUpstreamError)
	}
	if res.elapsed > 3*time.Second {
		t.Errorf("502 after %s, want about 200ms (depot.http.upstreamConnectTimeout), well before upstreamTimeout 5s", res.elapsed)
	}
}
