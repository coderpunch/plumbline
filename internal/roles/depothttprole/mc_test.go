package depothttprole_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
