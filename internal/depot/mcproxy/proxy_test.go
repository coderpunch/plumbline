package mcproxy

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/common/expfmt"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/httpcache"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/testfake/mend"
)

// testKey is the Mend key of the tests. No log line, no metric and no
// answer may contain it (Spec 6.12 "Authentication swap", UT-17).
const testKey = "mend-key-UT17-0123456789abcdef"

var allDatasources = []string{"go", "maven", "npm", "nuget", "packagist", "pypi", "rubygems"}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// fixture is one proxy in front of one fake Mend server. The upstream name
// is example.com (a name of the httptest certificate); the dial seam sends
// it to the fake on the loopback address.
type fixture struct {
	t     *testing.T
	fake  *mend.Server
	proxy *Proxy
	reg   *prometheus.Registry
	m     *metrics.DepotHTTP
	log   *syncBuf
	now   time.Time
	mu    sync.Mutex
}

type fixtureOpt func(*Options)

func newFixture(t *testing.T, base string, opts ...fixtureOpt) *fixture {
	t.Helper()
	return newFixtureOn(t, mend.Start(t, base), opts...)
}

// newFixtureOn is newFixture in front of the fake fake.
func newFixtureOn(t *testing.T, fake *mend.Server, opts ...fixtureOpt) *fixture {
	t.Helper()
	f := &fixture{t: t, fake: fake, reg: prometheus.NewRegistry(), log: &syncBuf{},
		now: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)}
	m, err := metrics.NewDepotHTTP(f.reg)
	if err != nil {
		t.Fatal(err)
	}
	f.m = m
	addr := f.fake.HTTP.Listener.Addr().String()
	roots := x509.NewCertPool()
	roots.AddCert(f.fake.HTTP.Certificate())
	up, _ := url.Parse("https://example.com" + f.fake.Base())
	o := Options{
		Upstream: up, Key: config.NewSecret(testKey), Datasources: allDatasources,
		UpstreamTimeout: 5 * time.Second, MaxQueueWait: 5 * time.Second,
		Budget: config.Budget{Concurrency: 4}, Version: "1.2.3-test", Metrics: m,
		Log: slog.New(slog.NewJSONHandler(f.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Transport: NewTransport(TransportOptions{
			ConnectTimeout: 5 * time.Second, RootCAs: roots,
			Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, addr)
			},
		}),
		Now: f.clock,
	}
	for _, opt := range opts {
		opt(&o)
	}
	p, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	f.proxy = p
	return f
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

// serve sends one request with the raw request target to the proxy.
func (f *fixture) serve(ctx context.Context, method, target string, header ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequestWithContext(ctx, method, "https://depot-http.plumbline.svc:8443/", nil)
	r.RequestURI = target
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	f.proxy.ServeHTTP(w, r)
	return w
}

func (f *fixture) get(target string, header ...string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.serve(context.Background(), http.MethodGet, target, header...)
}

// count returns plumbline_mc_proxy_requests_total{path,code}.
func (f *fixture) count(path, code string) float64 {
	f.t.Helper()
	return counterValue(f.t, f.reg, "plumbline_mc_proxy_requests_total", map[string]string{"path": path, "code": code})
}

func (f *fixture) coalesced() float64 {
	f.t.Helper()
	return counterValue(f.t, f.reg, "plumbline_mc_proxy_coalesced_total", nil)
}

func counterValue(t *testing.T, reg *prometheus.Registry, name string, labels map[string]string) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
	next:
		for _, m := range mf.GetMetric() {
			n := 0
			for _, l := range m.GetLabel() {
				v, ok := labels[l.GetName()]
				if !ok {
					continue
				}
				if v != l.GetValue() {
					continue next
				}
				n++
			}
			if n == len(labels) {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// upstreamSamples is the sample count of the histogram
// plumbline_mc_proxy_upstream_duration_seconds (Spec 6.12 "Metrics", Spec
// 10.4: the time of the Mend requests, one sample per upstream request).
func upstreamSamples(t *testing.T, reg *prometheus.Registry) uint64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "plumbline_mc_proxy_upstream_duration_seconds" {
			continue
		}
		var n uint64
		for _, m := range mf.GetMetric() {
			n += m.GetHistogram().GetSampleCount()
		}
		return n
	}
	t.Fatal("plumbline_mc_proxy_upstream_duration_seconds is not registered")
	return 0
}

// metricsText is the text exposition of the registry.
func metricsText(t *testing.T, reg *prometheus.Registry) string {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	for _, mf := range mfs {
		if err := expfmt.NewEncoder(&b, expfmt.NewFormat(expfmt.TypeTextPlain)).Encode(mf); err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

func errorOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	dec := json.NewDecoder(w.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		t.Fatalf("error body %q: %v", w.Body.String(), err)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("error Content-Type %q", ct)
	}
	return e.Error
}

// TestTwoPaths is UT-17 (Spec 6.12 "Paths", Spec 7.8 "Path form"): the two
// read paths of the CLI reach the upstream below its base path with the
// escaped path byte for byte (%2f and %3A unchanged).
func TestTwoPaths(t *testing.T) {
	for _, base := range []string{"/", "/mend/base/"} {
		f := newFixture(t, base)
		cases := []struct{ target, upstream, path string }{
			{"/mc/api/mc/availability", base + "api/mc/availability", PathAvailability},
			{"/mc/api/mc/json/npm/@sp10%2fpkg/1.0.0/1.1.0", base + "api/mc/json/npm/@sp10%2fpkg/1.0.0/1.1.0", PathJSON},
			{"/mc/api/mc/json/maven/org.example%3Aartifact/1.0/2.0", base + "api/mc/json/maven/org.example%3Aartifact/1.0/2.0", PathJSON},
			{"/mc/api/mc/json/pypi/My_Pkg/1.0.0+local/2.0.0", base + "api/mc/json/pypi/My_Pkg/1.0.0+local/2.0.0", PathJSON},
		}
		for i, c := range cases {
			w := f.get(c.target)
			if w.Code != 200 {
				t.Fatalf("%s %s: %d %s", base, c.target, w.Code, w.Body)
			}
			reqs := f.fake.Requests()
			if len(reqs) != i+1 || reqs[i].RequestURI != c.upstream || reqs[i].Method != http.MethodGet {
				t.Errorf("%s %s: upstream %+v, want %s", base, c.target, reqs[len(reqs)-1], c.upstream)
			}
			if reqs[i].Host != "example.com" {
				t.Errorf("Host %q", reqs[i].Host)
			}
		}
		if f.count(PathAvailability, "200") != 1 || f.count(PathJSON, "200") != 3 {
			t.Errorf("%s: requests_total %v %v", base, f.count(PathAvailability, "200"), f.count(PathJSON, "200"))
		}
		// Spec 6.12 "Metrics" / 10.4: one duration sample per Mend request.
		if got := upstreamSamples(t, f.reg); got != uint64(f.fake.Count()) || got != 4 {
			t.Errorf("%s: upstream_duration_seconds count %d, upstream requests %d", base, got, f.fake.Count())
		}
	}
}

// TestRefusedPaths is UT-17 (Spec 6.12 "Paths" and the refusal rules, M5
// Q-92): each other path under /mc/ gets 404 with the plain body and sends
// no upstream request; the refusal counts path="refused".
func TestRefusedPaths(t *testing.T) {
	f := newFixture(t, "/", func(o *Options) { o.Datasources = []string{"npm", "maven"} })
	// Spec 6.12 "Paths": each segment has at most 512 bytes (initial). The
	// lengths are literals so that a changed MaxSegmentBytes fails here.
	if MaxSegmentBytes != 512 {
		t.Errorf("MaxSegmentBytes = %d, want 512 (Spec 6.12 \"Paths\")", MaxSegmentBytes)
	}
	long := strings.Repeat("a", 513)
	targets := []string{
		"/mc",
		"/mc/",
		"/mc/api/mc/availability?x=1",
		"/mc/api/mc/availability?",
		"/mc/api/mc/availability/",
		"/mc//api/mc/availability",
		"/mc/api//mc/availability",
		"/mc/api/mc/json/npm/a/1/2/",
		"/mc/api/mc/json/npm/a/1",
		"/mc/api/mc/json/npm/a/1/2/3",
		"/mc/api/mc/json/npm//1/2",
		"/mc/api/mc/json/go/a/1/2",  // not in datasources
		"/mc/api/mc/json/NPM/a/1/2", // case-sensitive
		"/mc/api/mc/json/np%6d/a/1/2",
		"/mc/api/mc/json/npm/" + long + "/1/2",
		"/mc/api/mc/json/npm/./1/2",
		"/mc/api/mc/json/npm/../1/2",
		"/mc/api/mc/json/npm/%2e/1/2",
		"/mc/api/mc/json/npm/%2E%2e/1/2",
		"/mc/api/mc/json/npm/.%2e/1/2",
		"/mc/api/mc/json/npm/%2e./1/2",
		"/mc/api/mc/json/npm/%2e%2e/%2e%2e/%2e%2e/x",
		"/mc/api/mc/json/npm/a%5cb/1/2",
		"/mc/api/mc/json/npm/a%5Cb/1/2",
		"/mc/api/mc/json/npm/a\\b/1/2",
		"/mc/api/mc/json/npm/a\x01b/1/2",
		"/mc/api/mc/json/npm/a\x7fb/1/2",
		"/mc/api/mc/json/npm/a b/1/2",         // Go would escape the space
		"/mc/api/mc/json/npm/caf\xc3\xa9/1/2", // Go would escape the raw bytes
		"/mc/api/mc/badges/npm/a/1/2",
		"/mc/api/mc",
		"/mc/api/mc/AVAILABILITY",
		"/mc/x/../api/mc/availability",
		"https://depot-http.plumbline.svc:8443/mc/api/mc/availability", // absolute form
		"*",
	}
	for _, target := range targets {
		w := f.get(target)
		if w.Code != 404 || w.Body.String() != "404 page not found\n" {
			t.Errorf("%q: %d %q", target, w.Code, w.Body)
		}
	}
	if n := f.fake.Count(); n != 0 {
		t.Errorf("%d upstream requests", n)
	}
	if got := f.count(PathRefused, "404"); got != float64(len(targets)) {
		t.Errorf("refused 404 = %v, want %d", got, len(targets))
	}
	// The limit counts escaped bytes: 512 escaped bytes pass.
	seg := strings.Repeat("%41", 170) + "aa"
	if len(seg) != 512 {
		t.Fatalf("segment of %d bytes", len(seg))
	}
	if w := f.get("/mc/api/mc/json/npm/" + seg + "/1/2"); w.Code != 200 {
		t.Errorf("512-byte segment: %d", w.Code)
	}
	// 513 escaped bytes (a %41 more than 512 - 2) are refused too.
	if w := f.get("/mc/api/mc/json/npm/" + strings.Repeat("%41", 171) + "/1/2"); w.Code != 404 {
		t.Errorf("513-byte escaped segment: %d", w.Code)
	}
}

// TestMethodFirst is UT-17 (Spec 6.12 refusal rules, M5 Q-90): while the
// proxy is on, each method other than GET gets 405 with Allow: GET and the
// JSON body, also HEAD and also on a path that gets 404 with GET.
func TestMethodFirst(t *testing.T) {
	f := newFixture(t, "/")
	for _, c := range []struct{ method, target string }{
		{http.MethodHead, "/mc/api/mc/availability"},
		{http.MethodPost, "/mc/api/mc/json/npm/a/1/2"},
		{http.MethodPut, "/mc/unknown"},
		{http.MethodDelete, "/mc"},
		{http.MethodOptions, "/mc/api/mc/availability?x"},
	} {
		w := f.serve(context.Background(), c.method, c.target)
		if w.Code != 405 || w.Header().Get("Allow") != "GET" || errorOf(t, w) != CodeMethodNotAllowed {
			t.Errorf("%s %s: %d %v", c.method, c.target, w.Code, w.Header())
		}
	}
	if f.fake.Count() != 0 || f.count(PathRefused, "405") != 5 {
		t.Errorf("upstream %d, refused 405 %v", f.fake.Count(), f.count(PathRefused, "405"))
	}
}

// TestUpstreamHeaders is UT-17 (Spec 6.12 "Authentication swap", M5 Q-100):
// the proxy drops every header of the job, also the placeholder
// Authorization and a Cookie, and sends exactly Authorization: Bearer
// <Mend key>, Accept: application/json and User-Agent:
// plumbline/<version> (and Host). No Accept-Encoding reaches Mend.
func TestUpstreamHeaders(t *testing.T) {
	f := newFixture(t, "/")
	w := f.get("/mc/api/mc/json/npm/lodash/4.17.20/4.17.21",
		"Authorization", "Bearer plumbline-mc-placeholder", "Cookie", "s=1", "X-Forwarded-For", "10.0.0.1",
		"Accept-Encoding", "gzip", "Private-Token", "p", "Accept", "text/html")
	if w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	reqs := f.fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	h := reqs[0].Header
	var names []string
	for k := range h {
		names = append(names, k)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "Accept,Authorization,User-Agent" {
		t.Errorf("upstream header names %v", names)
	}
	want := map[string]string{"Authorization": "Bearer " + testKey, "Accept": "application/json", "User-Agent": "plumbline/1.2.3-test"}
	for k, v := range want {
		if got := h.Values(k); len(got) != 1 || got[0] != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

// TestKeyNeverExposed is UT-17 (Spec 6.12 "Authentication swap", Spec 7.8
// "Log"): the key is in no log line, no metric text and no answer, also on
// the error paths.
func TestKeyNeverExposed(t *testing.T) {
	f := newFixture(t, "/", func(o *Options) { o.UpstreamTimeout = 300 * time.Millisecond })
	f.fake.Set("api/mc/json/npm/e403/1/2", mend.Answer{Status: 403, Body: `{"error":"denied"}`})
	f.fake.Set("api/mc/json/npm/hang/1/2", mend.Answer{Hang: true})
	f.fake.Set("api/mc/json/npm/drop/1/2", mend.Answer{Drop: true})
	var bodies strings.Builder
	for _, target := range []string{
		"/mc/api/mc/availability", "/mc/api/mc/json/npm/e403/1/2", "/mc/api/mc/json/npm/hang/1/2",
		"/mc/api/mc/json/npm/drop/1/2", "/mc/other",
	} {
		w := f.get(target)
		bodies.WriteString(w.Body.String())
		for k, v := range w.Header() {
			bodies.WriteString(k + ": " + strings.Join(v, ",") + "\n")
		}
	}
	for name, text := range map[string]string{"log": f.log.String(), "metrics": metricsText(t, f.reg), "answers": bodies.String()} {
		if strings.Contains(text, testKey) {
			t.Errorf("the Mend key is in the %s", name)
		}
	}
	if !strings.Contains(f.log.String(), `"path":"/api/mc/json/npm/e403/1/2"`) || !strings.Contains(f.log.String(), `"status":403`) {
		t.Errorf("log line without path or status: %s", f.log.String())
	}
	if strings.Contains(f.log.String(), "Authorization") || strings.Contains(f.log.String(), "Bearer") {
		t.Error("the log names a header")
	}
}

// TestSingleFlight is UT-17 (Spec 6.12 "Single flight and the response
// store"): N identical concurrent requests send one upstream request; the
// N-1 joiners count in plumbline_mc_proxy_coalesced_total and each gets a
// copy of the status, the Content-Type, the Retry-After and the body.
func TestSingleFlight(t *testing.T) {
	f := newFixture(t, "/")
	f.fake.Set("api/mc/json/npm/sf/1/2", mend.Answer{Status: 429, Body: `{"x":1}`, ContentType: "application/json; charset=utf-8", RetryAfter: "3"})
	f.fake.Hold()
	const n = 6
	var wg sync.WaitGroup
	res := make([]*httptest.ResponseRecorder, n)
	start := func(i int) { wg.Go(func() { res[i] = f.get("/mc/api/mc/json/npm/sf/1/2") }) }
	start(0)
	waitFor(t, func() bool { return f.fake.InFlight() == 1 })
	for i := 1; i < n; i++ {
		start(i)
	}
	waitFor(t, func() bool { return f.coalesced() == n-1 })
	f.fake.Release()
	wg.Wait()
	for i, w := range res {
		if w.Code != 429 || w.Body.String() != `{"x":1}` || w.Header().Get("Retry-After") != "3" ||
			w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
			t.Errorf("answer %d: %d %q %v", i, w.Code, w.Body, w.Header())
		}
	}
	if f.fake.Count() != 1 || f.fake.MaxInFlight() != 1 {
		t.Errorf("upstream requests %d, max in flight %d", f.fake.Count(), f.fake.MaxInFlight())
	}
	if f.count(PathJSON, "429") != n {
		t.Errorf("requests_total{json,429} = %v", f.count(PathJSON, "429"))
	}
	// Spec 6.12 "Metrics": the coalesced answers add no duration sample.
	if got := upstreamSamples(t, f.reg); got != 1 {
		t.Errorf("upstream_duration_seconds count %d, want 1", got)
	}
}

// TestLeaderLeaves is Spec 6.12 "Single flight" (M5 Q-99): the upstream
// request does not end with the client of the first request, so a waiter
// still gets the answer; the leaving client counts nothing.
func TestLeaderLeaves(t *testing.T) {
	f := newFixture(t, "/")
	f.fake.Hold()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.serve(ctx, http.MethodGet, "/mc/api/mc/json/npm/lead/1/2")
	}()
	waitFor(t, func() bool { return f.fake.InFlight() == 1 })
	waiter := make(chan *httptest.ResponseRecorder, 1)
	go func() { waiter <- f.get("/mc/api/mc/json/npm/lead/1/2") }()
	waitFor(t, func() bool { return f.coalesced() == 1 })
	cancel()
	<-done
	f.fake.Release()
	w := <-waiter
	if w.Code != 200 || w.Body.String() != mend.DefaultJSON {
		t.Errorf("waiter: %d %q", w.Code, w.Body)
	}
	if f.fake.Count() != 1 || f.count(PathJSON, "200") != 1 {
		t.Errorf("upstream %d, requests_total %v", f.fake.Count(), f.count(PathJSON, "200"))
	}
}

// inFlight returns the number of calls of the single flight.
func (f *fixture) inFlight() int {
	f.proxy.mu.Lock()
	defer f.proxy.mu.Unlock()
	return len(f.proxy.calls)
}

// upstreamPaths counts the recorded upstream requests by request target.
func (f *fixture) upstreamPaths() map[string]int {
	n := map[string]int{}
	for _, r := range f.fake.Requests() {
		n[r.RequestURI]++
	}
	return n
}

// TestAbandonedCalls is Spec 6.12 "Single flight and the response store"
// (Spec 11 TM-20; M5 decision "Merge Confidence calls", ADR-039): a call
// that waits for the budget ends with its last client. It leaves the queue
// of the budget and sends no request, so clients that leave hold no call,
// no goroutine and no place in the queue for maxQueueWait. A call that
// still has a waiter goes on, also when its first client leaves during the
// wait for the budget (M5 Q-99: only the first request takes the slot, and
// the waiters get the answer). A new request for the key of an abandoned
// call starts a call of its own, which later requests join.
func TestAbandonedCalls(t *testing.T) {
	f := newFixture(t, "/", func(o *Options) {
		o.Budget = config.Budget{Concurrency: 1}
		o.MaxQueueWait = 10 * time.Minute
	})
	f.fake.Hold()
	var wg sync.WaitGroup
	get := func(pkg string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		wg.Go(func() { *w = *f.get("/mc/api/mc/json/npm/" + pkg + "/1/2") })
		return w
	}
	upstream := func(pkg string) int { return f.upstreamPaths()["/api/mc/json/npm/"+pkg+"/1/2"] }
	// The call "slot" takes the one slot of the budget and stays at Mend.
	slot := get("slot")
	waitFor(t, func() bool { return f.fake.InFlight() == 1 })
	goroutines := runtime.NumGoroutine()

	// 50 clients leave while their calls wait for the budget. The first
	// client of the call "shared" leaves too, but a second request waits for
	// that call.
	ctx, cancel := context.WithCancel(context.Background())
	const n = 50
	var gone sync.WaitGroup
	for i := range n {
		gone.Go(func() { f.serve(ctx, http.MethodGet, fmt.Sprintf("/mc/api/mc/json/npm/gone%d/1/2", i)) })
	}
	gone.Go(func() { f.serve(ctx, http.MethodGet, "/mc/api/mc/json/npm/shared/1/2") })
	waitFor(t, func() bool { return f.inFlight() == n+2 })
	shared := get("shared")
	waitFor(t, func() bool { return f.coalesced() == 1 })
	cancel()
	gone.Wait()
	if got := f.inFlight(); got != 2 {
		t.Errorf("%d calls after the clients left, want 2 (slot, shared)", got)
	}
	// Two goroutines more than with "slot" alone: the call "shared" and the
	// request that waits for it.
	waitFor(t, func() bool { return runtime.NumGoroutine() <= goroutines+2 })

	// The call "shared" sends its request when it gets the slot, and its
	// waiter gets the answer of Mend. No abandoned call sends a request.
	f.fake.Release()
	wg.Wait()
	for name, w := range map[string]*httptest.ResponseRecorder{"slot": slot, "shared": shared} {
		if w.Code != http.StatusOK || w.Body.String() != mend.DefaultJSON {
			t.Errorf("%s: %d %q, want 200 with the answer of Mend", name, w.Code, w.Body)
		}
	}
	if f.fake.Count() != 2 || upstream("slot") != 1 || upstream("shared") != 1 {
		t.Errorf("upstream requests %v, want one for slot and one for shared", f.upstreamPaths())
	}
	// The clients that left count nothing: requests_total has only the
	// answers that went out, and the abandoned calls add no duration sample.
	if got := f.count(PathJSON, "200"); got != 2 {
		t.Errorf("requests_total{json,200} = %v, want 2", got)
	}
	if got := f.count(PathJSON, "429"); got != 0 {
		t.Errorf("requests_total{json,429} = %v, want 0", got)
	}
	if got := upstreamSamples(t, f.reg); got != 2 {
		t.Errorf("upstream_duration_seconds count %d, want 2", got)
	}
	waitFor(t, func() bool { return f.inFlight() == 0 })

	// The keys of the abandoned calls again: one new call and one joiner
	// each, and one upstream request each.
	f.fake.Hold()
	slot = get("slot2")
	waitFor(t, func() bool { return f.fake.InFlight() == 1 })
	again := make([]*httptest.ResponseRecorder, 0, 2*n)
	for i := range n {
		again = append(again, get(fmt.Sprintf("gone%d", i)))
	}
	waitFor(t, func() bool { return f.inFlight() == n+1 })
	for i := range n {
		again = append(again, get(fmt.Sprintf("gone%d", i)))
	}
	waitFor(t, func() bool { return f.coalesced() == n+1 })
	f.fake.Release()
	wg.Wait()
	for i, w := range append(again, slot) {
		if w.Code != http.StatusOK || w.Body.String() != mend.DefaultJSON {
			t.Errorf("answer %d: %d %q", i, w.Code, w.Body)
		}
	}
	if got := f.fake.Count(); got != n+3 {
		t.Errorf("%d upstream requests, want %d", got, n+3)
	}
	for i := range n {
		if got := upstream(fmt.Sprintf("gone%d", i)); got != 1 {
			t.Errorf("gone%d: %d upstream requests, want 1", i, got)
		}
	}
	waitFor(t, func() bool { return f.inFlight() == 0 })

	// An abandoned call can end after a successor took its key. Its end
	// removes only its own call, so a later request joins the successor:
	// one upstream request for the key.
	f.fake.Hold()
	slot = get("slot3")
	waitFor(t, func() bool { return f.fake.InFlight() == 1 })
	successor := get("succ")
	waitFor(t, func() bool { return f.inFlight() == 2 })
	up, err := url.Parse(f.proxy.base + "api/mc/json/npm/succ/1/2")
	if err != nil {
		t.Fatal(err)
	}
	old := newCall(context.Background(), "mc:GET:"+up.EscapedPath(), up)
	f.proxy.leave(old) // its last client leaves while it waits for the budget
	f.proxy.run(old)   // its wait ends at once, and nobody reads the answer
	if old.ans.code != CodeBudgetExceeded {
		t.Errorf("the abandoned call ended with %+v", old.ans)
	}
	joiner := get("succ")
	waitFor(t, func() bool { return f.coalesced() == n+2 })
	f.fake.Release()
	wg.Wait()
	for name, w := range map[string]*httptest.ResponseRecorder{"slot3": slot, "successor": successor, "joiner": joiner} {
		if w.Code != http.StatusOK {
			t.Errorf("%s: %d", name, w.Code)
		}
	}
	if got := upstream("succ"); got != 1 {
		t.Errorf("succ: %d upstream requests, want 1", got)
	}

	// A call whose last client left just before it got a free slot sends
	// nothing either, and gives the slot back.
	sent := f.fake.Count()
	late := newCall(context.Background(), "mc:GET:"+up.EscapedPath(), up)
	f.proxy.leave(late)
	f.proxy.run(late)
	if late.ans.code != CodeBudgetExceeded || f.fake.Count() != sent {
		t.Errorf("a call without a client: %+v, %d upstream requests, want %d", late.ans, f.fake.Count(), sent)
	}
	if w := f.get("/mc/api/mc/json/npm/after/1/2"); w.Code != http.StatusOK {
		t.Errorf("after a call without a client: %d", w.Code)
	}
}

// TestSentCallGoesOn is Spec 6.12 "Single flight and the response store"
// (M5 Q-99, decision "Merge Confidence calls"): a call whose request is
// under way goes on when its last client leaves, and a new request for its
// key joins it.
func TestSentCallGoesOn(t *testing.T) {
	f := newFixture(t, "/")
	f.fake.Hold()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.serve(ctx, http.MethodGet, "/mc/api/mc/json/npm/sent/1/2")
	}()
	waitFor(t, func() bool { return f.fake.InFlight() == 1 })
	cancel()
	<-done
	if got := f.inFlight(); got != 1 {
		t.Errorf("%d calls after the last client left, want 1", got)
	}
	joiner := make(chan *httptest.ResponseRecorder, 1)
	go func() { joiner <- f.get("/mc/api/mc/json/npm/sent/1/2") }()
	waitFor(t, func() bool { return f.coalesced() == 1 })
	f.fake.Release()
	if w := <-joiner; w.Code != http.StatusOK || w.Body.String() != mend.DefaultJSON {
		t.Errorf("joiner: %d %q", w.Code, w.Body)
	}
	if f.fake.Count() != 1 || f.count(PathJSON, "200") != 1 {
		t.Errorf("upstream requests %d, requests_total{json,200} %v; want 1 and 1", f.fake.Count(), f.count(PathJSON, "200"))
	}
}

// TestNoStoreByDefault is UT-17 (Spec 6.12, OD-4): with
// responseCacheTTL 0s the proxy stores no answer.
func TestNoStoreByDefault(t *testing.T) {
	f := newFixture(t, "/")
	if f.proxy.store != nil {
		t.Fatal("a store with TTL 0")
	}
	for range 3 {
		if w := f.get("/mc/api/mc/json/npm/a/1/2"); w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if f.fake.Count() != 3 {
		t.Errorf("upstream requests %d, want 3", f.fake.Count())
	}
}

// TestStoreWithTTL is Spec 6.12 "Single flight and the response store"
// (M5 Q-94, C-11): with a TTL the proxy stores only 200 answers until the
// TTL ends; a hit counts in requests_total, not in coalesced_total; no
// negative entry.
func TestStoreWithTTL(t *testing.T) {
	f := newFixture(t, "/", func(o *Options) { o.ResponseCacheTTL = 10 * time.Minute })
	f.fake.Set("api/mc/json/npm/missing/1/2", mend.Answer{Status: 404, Body: "{}"})
	for range 3 {
		if w := f.get("/mc/api/mc/json/npm/a/1/2"); w.Code != 200 || w.Body.String() != mend.DefaultJSON {
			t.Fatalf("%d %q", w.Code, w.Body)
		}
		if w := f.get("/mc/api/mc/json/npm/missing/1/2"); w.Code != 404 {
			t.Fatalf("%d", w.Code)
		}
	}
	if f.fake.Count() != 4 { // one 200, three 404
		t.Errorf("upstream requests %d, want 4", f.fake.Count())
	}
	if f.coalesced() != 0 || f.count(PathJSON, "200") != 3 {
		t.Errorf("coalesced %v, requests_total{json,200} %v", f.coalesced(), f.count(PathJSON, "200"))
	}
	// Spec 6.12 "Metrics": a store hit adds no duration sample.
	if got := upstreamSamples(t, f.reg); got != 4 {
		t.Errorf("upstream_duration_seconds count %d, want 4", got)
	}
	f.advance(10 * time.Minute)
	f.get("/mc/api/mc/json/npm/a/1/2")
	if f.fake.Count() != 5 {
		t.Errorf("after the TTL: upstream requests %d, want 5", f.fake.Count())
	}
	if got := upstreamSamples(t, f.reg); got != 5 {
		t.Errorf("after the TTL: upstream_duration_seconds count %d, want 5", got)
	}
}

// TestStoreBounds is Spec 6.12 (the LRU of at most 4096 entries and 32
// MiB, initial): the least recently used entry leaves first.
func TestStoreBounds(t *testing.T) {
	now := time.Now()
	s := newStore(time.Hour, func() time.Time { return now })
	s.maxEntries, s.maxBytes = 2, 1000
	ok := func(body string) answer { return answer{status: 200, body: []byte(body)} }
	s.put("a", ok("1"))
	s.put("b", ok("2"))
	s.get("a")
	s.put("c", ok("3"))
	if _, hit := s.get("b"); hit || s.len() != 2 {
		t.Errorf("b kept, %d entries", s.len())
	}
	s.put("d", ok(strings.Repeat("x", 990)))
	if _, hit := s.get("a"); hit {
		t.Error("the byte bound kept a")
	}
	s.put("e", ok(strings.Repeat("x", 2000)))
	if _, hit := s.get("e"); hit {
		t.Error("an entry above the byte bound is stored")
	}
	s.put("f", answer{status: 404})
	s.put("g", answer{code: CodeUpstreamError})
	if _, hit := s.get("f"); hit {
		t.Error("a negative entry is stored")
	}
	if _, hit := s.get("g"); hit {
		t.Error("an error is stored")
	}
	if StoreMaxEntries != 4096 || StoreMaxBytes != 32<<20 {
		t.Error("the bounds of Spec 6.12 changed")
	}
}

// TestStoreKeepsNoRetryAfter is Spec 6.12 "Single flight and the response
// store" (M5 decision "Merge Confidence store"): the store keeps the
// status, the Content-Type and the body of a 200 answer, but no
// Retry-After, and the size of an entry counts its key, its body and its
// Content-Type. The requests of the call itself get the Retry-After of
// Mend ("Status pass-through").
func TestStoreKeepsNoRetryAfter(t *testing.T) {
	f := newFixture(t, "/", func(o *Options) { o.ResponseCacheTTL = 10 * time.Minute })
	const body, ctype = `{"confidence":"high"}`, "application/json; charset=utf-8"
	f.fake.Set("api/mc/json/npm/ra/1/2", mend.Answer{Body: body, ContentType: ctype, RetryAfter: "7"})
	first := f.get("/mc/api/mc/json/npm/ra/1/2")
	if first.Code != 200 || first.Body.String() != body || first.Header().Get("Retry-After") != "7" {
		t.Errorf("answer of Mend: %d %q %v", first.Code, first.Body, first.Header())
	}
	hit := f.get("/mc/api/mc/json/npm/ra/1/2")
	if hit.Code != 200 || hit.Body.String() != body || hit.Header().Get("Content-Type") != ctype {
		t.Errorf("store hit: %d %q %v", hit.Code, hit.Body, hit.Header())
	}
	if v, ok := hit.Header()["Retry-After"]; ok {
		t.Errorf("store hit with Retry-After %q", v)
	}
	if f.fake.Count() != 1 {
		t.Errorf("upstream requests %d, want 1 (the second answer is a store hit)", f.fake.Count())
	}
	key := "mc:GET:/api/mc/json/npm/ra/1/2"
	f.proxy.store.mu.Lock()
	stored, n := f.proxy.store.items[key].Value.(*storeEntry).ans, f.proxy.store.bytes
	f.proxy.store.mu.Unlock()
	if stored.retryAfter != "" || n != len(key)+len(body)+len(ctype) {
		t.Errorf("stored Retry-After %q, counted %d bytes, want none and %d", stored.retryAfter, n, len(key)+len(body)+len(ctype))
	}

	// The store itself: a long Retry-After is not kept, and the answer of
	// the caller (the copy for the waiters) keeps it.
	s := newStore(time.Hour, time.Now)
	a := answer{status: 200, contentType: "application/json", retryAfter: strings.Repeat("9", 60<<10), body: []byte("{}")}
	s.put("k", a)
	got, ok := s.get("k")
	if !ok || got.retryAfter != "" || string(got.body) != "{}" || got.contentType != "application/json" {
		t.Errorf("stored: hit %v, Retry-After of %d bytes, body %q, Content-Type %q", ok, len(got.retryAfter), got.body, got.contentType)
	}
	if s.bytes != len("k")+len("{}")+len("application/json") || len(a.retryAfter) != 60<<10 {
		t.Errorf("counted %d bytes; the caller's Retry-After has %d bytes", s.bytes, len(a.retryAfter))
	}
}

// TestHeaderBlockCap is Spec 6.12 "Status pass-through" (M5 decision
// "Merge Confidence store"): the client of the proxy reads at most 64 KiB
// (initial) of the header block of Mend, as internal/depot/replicas does.
// A larger header block is an upstream error: 502 upstream-error, over
// HTTP/1.1 and over HTTP/2. This bounds the Content-Type and the
// Retry-After that the proxy keeps for the waiters of a call and in the
// store. A header block below the cap passes.
func TestHeaderBlockCap(t *testing.T) {
	for proto, start := range map[string]func(testing.TB, string) *mend.Server{"HTTP/1.1": mend.Start, "HTTP/2.0": mend.StartHTTP2} {
		t.Run(proto, func(t *testing.T) {
			f := newFixtureOn(t, start(t, "/"), func(o *Options) { o.ResponseCacheTTL = 10 * time.Minute })
			kib := func(n int) string { return strings.Repeat("x", n<<10) }
			// Over HTTP/2 net/http counts the header list size of RFC 9113
			// (32 bytes more for each field) against the cap plus 320 bytes,
			// so the values above the cap have 1 KiB of margin.
			cases := []struct {
				name   string
				ans    mend.Answer
				status int
			}{
				{"one-value", mend.Answer{RetryAfter: kib(65)}, 502},
				{"sum", mend.Answer{ContentType: "application/json; x=" + kib(22), RetryAfter: kib(22), Location: kib(22)}, 502},
				{"error-status", mend.Answer{Status: 429, RetryAfter: kib(65)}, 502},
				{"below", mend.Answer{RetryAfter: kib(60)}, 200},
			}
			for _, c := range cases {
				f.fake.Set("api/mc/json/npm/"+c.name+"/1/2", c.ans)
				w := f.get("/mc/api/mc/json/npm/" + c.name + "/1/2")
				if w.Code != c.status {
					t.Errorf("%s: %d, want %d", c.name, w.Code, c.status)
					continue
				}
				if c.status == 502 {
					if code := errorOf(t, w); code != CodeUpstreamError {
						t.Errorf("%s: code %q, want %q", c.name, code, CodeUpstreamError)
					}
				} else if w.Header().Get("Retry-After") != c.ans.RetryAfter {
					t.Errorf("%s: Retry-After of %d bytes, want %d", c.name, len(w.Header().Get("Retry-After")), len(c.ans.RetryAfter))
				}
			}
			for _, r := range f.fake.Requests() {
				if r.Proto != proto {
					t.Errorf("%s: upstream proto %q", r.RequestURI, r.Proto)
				}
			}
			if f.fake.Count() != len(cases) || f.count(PathJSON, "502") != 3 {
				t.Errorf("upstream requests %d, requests_total{json,502} %v", f.fake.Count(), f.count(PathJSON, "502"))
			}
		})
	}
}

// TestStatusPassThrough is UT-17 (Spec 6.12 "Status pass-through", M5
// Q-89, Q-91, Q-93, C-10): each row of the table. "No answer after
// upstreamTimeout" is 504 both before the headers (hang, slow-headers) and
// after them, while the body stalls (slow-body): upstreamTimeout bounds the
// request with its body (Spec 6.12 "Single flight"). A connection that ends
// in the body (drop-mid-body) is a connection error: 502.
func TestStatusPassThrough(t *testing.T) {
	f := newFixture(t, "/", func(o *Options) { o.UpstreamTimeout = 300 * time.Millisecond })
	// Spec 6.12 "Status pass-through": a 200 body of at most 64 KiB
	// (initial) passes; the proxy reads at most 64 KiB + 1 byte. The sizes
	// are literals so that a changed MaxBodyBytes fails here.
	if MaxBodyBytes != 65536 {
		t.Errorf("MaxBodyBytes = %d, want 65536 (Spec 6.12 \"Status pass-through\")", MaxBodyBytes)
	}
	big := 65537
	cases := []struct {
		name   string
		ans    mend.Answer
		status int
		body   string // "" with code: the JSON error
		code   string
		ctype  string
		retry  string
		empty  bool
	}{
		{name: "ok", ans: mend.Answer{Body: `{"confidence":"high"}`}, status: 200, body: `{"confidence":"high"}`, ctype: "application/json"},
		{name: "ok-at-cap", ans: mend.Answer{Body: "{}", Size: 65536}, status: 200, ctype: "application/json"},
		{name: "ok-big", ans: mend.Answer{Size: big}, status: 502, code: CodeUpstreamError},
		{name: "401-big", ans: mend.Answer{Status: 401, Size: big}, status: 401, empty: true, ctype: "application/json"},
		{name: "404-big", ans: mend.Answer{Status: 404, Size: big}, status: 404, empty: true, ctype: "application/json"},
		{name: "401", ans: mend.Answer{Status: 401, Body: `{"e":1}`}, status: 401, body: `{"e":1}`, ctype: "application/json"},
		{name: "403", ans: mend.Answer{Status: 403, Body: "forbidden", ContentType: "text/plain"}, status: 403, body: "forbidden", ctype: "text/plain"},
		{name: "404", ans: mend.Answer{Status: 404, Body: "{}"}, status: 404, body: "{}", ctype: "application/json"},
		{name: "429", ans: mend.Answer{Status: 429, Body: "{}", RetryAfter: "12"}, status: 429, body: "{}", ctype: "application/json", retry: "12"},
		{name: "500", ans: mend.Answer{Status: 500, Body: "x", ContentType: "text/plain"}, status: 500, body: "x", ctype: "text/plain"},
		{name: "503", ans: mend.Answer{Status: 503, RetryAfter: "5"}, status: 503, retry: "5", empty: true},
		{name: "400", ans: mend.Answer{Status: 400, Body: "{}"}, status: 400, body: "{}", ctype: "application/json"},
		{name: "410", ans: mend.Answer{Status: 410, Body: "{}"}, status: 410, body: "{}", ctype: "application/json"},
		{name: "302", ans: mend.Answer{Status: 302, Location: "https://developer.mend.io/x"}, status: 502, code: CodeUpstreamError},
		{name: "301", ans: mend.Answer{Status: 301, Location: "/x"}, status: 502, code: CodeUpstreamError},
		{name: "304", ans: mend.Answer{Status: 304}, status: 502, code: CodeUpstreamError},
		{name: "hang", ans: mend.Answer{Hang: true}, status: 504, code: CodeUpstreamTimeout},
		{name: "slow-headers", ans: mend.Answer{Delay: time.Second}, status: 504, code: CodeUpstreamTimeout},
		{name: "slow-body", ans: mend.Answer{BodyDelay: time.Second}, status: 504, code: CodeUpstreamTimeout},
		{name: "drop", ans: mend.Answer{Drop: true}, status: 502, code: CodeUpstreamError},
		{name: "drop-mid-body", ans: mend.Answer{Body: `{"confidence":"high"}`, DropMidBody: true}, status: 502, code: CodeUpstreamError},
	}
	for _, c := range cases {
		f.fake.Set("api/mc/json/npm/"+c.name+"/1/2", c.ans)
		w := f.get("/mc/api/mc/json/npm/" + c.name + "/1/2")
		if w.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.name, w.Code, c.status)
			continue
		}
		switch {
		case c.code != "":
			if got := errorOf(t, w); got != c.code {
				t.Errorf("%s: code %q, want %q", c.name, got, c.code)
			}
			continue
		case c.empty:
			if w.Body.Len() != 0 || w.Header().Get("Content-Length") != "0" {
				t.Errorf("%s: body %d bytes, Content-Length %q", c.name, w.Body.Len(), w.Header().Get("Content-Length"))
			}
		case c.body != "" && w.Body.String() != c.body:
			t.Errorf("%s: body %q", c.name, w.Body)
		}
		if got := w.Header().Get("Content-Type"); got != c.ctype {
			t.Errorf("%s: Content-Type %q, want %q", c.name, got, c.ctype)
		}
		if got := w.Header().Get("Retry-After"); got != c.retry {
			t.Errorf("%s: Retry-After %q, want %q", c.name, got, c.retry)
		}
	}
	if f.count(PathJSON, "502") != 6 || f.count(PathJSON, "504") != 3 {
		t.Errorf("requests_total 502 %v 504 %v", f.count(PathJSON, "502"), f.count(PathJSON, "504"))
	}
}

// TestNoContentTypeAdded is UT-17 (Spec 6.12 "Status pass-through": "A
// status of Mend passes with its status, its Content-Type, its Retry-After
// and its body"): a body of Mend without a Content-Type reaches the job
// without a Content-Type. The HTTP server of the proxy must not add one that
// it sniffed from the body. The proxy runs behind a real net/http server
// here, because httptest.ResponseRecorder never sniffs after an explicit
// WriteHeader.
func TestNoContentTypeAdded(t *testing.T) {
	f := newFixture(t, "/")
	srv := httptest.NewServer(f.proxy)
	t.Cleanup(srv.Close)
	cases := []struct {
		name   string
		ans    mend.Answer
		status int
		ctype  string // "": no Content-Type key
	}{
		{name: "json-200", ans: mend.Answer{Body: `{"confidence":"high"}`, NoContentType: true}, status: 200},
		{name: "json-401", ans: mend.Answer{Status: 401, Body: `{"error":"bad key"}`, NoContentType: true}, status: 401},
		{name: "html-404", ans: mend.Answer{Status: 404, Body: "<html>not found</html>", NoContentType: true}, status: 404},
		{name: "typed-200", ans: mend.Answer{Body: `{"confidence":"low"}`, ContentType: "application/json; charset=utf-8"},
			status: 200, ctype: "application/json; charset=utf-8"},
	}
	for _, c := range cases {
		f.fake.Set("api/mc/json/npm/"+c.name+"/1/2", c.ans)
		resp, err := srv.Client().Get(srv.URL + "/mc/api/mc/json/npm/" + c.name + "/1/2")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != c.status || string(body) != c.ans.Body {
			t.Errorf("%s: %d %q %v", c.name, resp.StatusCode, body, err)
		}
		v, ok := resp.Header["Content-Type"]
		switch {
		case c.ctype == "" && ok:
			t.Errorf("%s: Content-Type %q, but Mend sent none", c.name, v)
		case c.ctype != "" && resp.Header.Get("Content-Type") != c.ctype:
			t.Errorf("%s: Content-Type %q, want %q", c.name, v, c.ctype)
		}
	}
	if f.fake.Count() != len(cases) {
		t.Errorf("upstream requests %d, want %d", f.fake.Count(), len(cases))
	}
}

// TestBudget is Spec 6.12 "Status pass-through" (over the budget after
// maxQueueWait: 429 budget-exceeded with Retry-After): only the leader of
// a flight takes a slot.
func TestBudget(t *testing.T) {
	f := newFixture(t, "/", func(o *Options) {
		o.Budget = config.Budget{Concurrency: 1}
		o.MaxQueueWait = 100 * time.Millisecond
	})
	f.fake.Hold()
	done := make(chan *httptest.ResponseRecorder, 2)
	go func() { done <- f.get("/mc/api/mc/json/npm/one/1/2") }()
	waitFor(t, func() bool { return f.fake.InFlight() == 1 })
	// A joiner of the same flight takes no slot.
	go func() { done <- f.get("/mc/api/mc/json/npm/one/1/2") }()
	waitFor(t, func() bool { return f.coalesced() == 1 })
	w := f.get("/mc/api/mc/json/npm/two/1/2")
	if w.Code != 429 || w.Header().Get("Retry-After") != "1" || errorOf(t, w) != CodeBudgetExceeded {
		t.Errorf("over the budget: %d %v", w.Code, w.Header())
	}
	f.fake.Release()
	for range 2 {
		if w := <-done; w.Code != 200 {
			t.Errorf("held request: %d", w.Code)
		}
	}
	if w := f.get("/mc/api/mc/json/npm/two/1/2"); w.Code != 200 {
		t.Errorf("after the release: %d", w.Code)
	}
}

// TestTLSVerification is Spec 6.12 "Authentication swap": the client
// verifies the certificate of Mend; an unknown CA gives 502
// upstream-error.
func TestTLSVerification(t *testing.T) {
	f := newFixture(t, "/")
	addr := f.fake.HTTP.Listener.Addr().String()
	o := f.proxy.o
	o.Transport = NewTransport(TransportOptions{ConnectTimeout: 5 * time.Second, RootCAs: x509.NewCertPool(),
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		}})
	p, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	f.proxy = p
	w := f.get("/mc/api/mc/availability")
	if w.Code != 502 || errorOf(t, w) != CodeUpstreamError {
		t.Errorf("unknown CA: %d", w.Code)
	}
}

// dialTimeoutErr is a dial error whose Timeout() is true, as the net
// package returns when the dialer timeout (upstreamConnectTimeout) ends.
type dialTimeoutErr struct{}

func (dialTimeoutErr) Error() string   { return "dial tcp: i/o timeout" }
func (dialTimeoutErr) Timeout() bool   { return true }
func (dialTimeoutErr) Temporary() bool { return true }

// TestConnectTimeoutIsUpstreamError is UT-17 (Spec 6.12 "Status
// pass-through": "Connection or TLS error -> 502 upstream-error"; only "No
// answer after upstreamTimeout -> 504 upstream-timeout"; M5 Q-91): a dial
// timeout or a stalled TLS handshake, both bounded by
// depot.http.upstreamConnectTimeout, is a connection error, not the
// upstreamTimeout.
func TestConnectTimeoutIsUpstreamError(t *testing.T) {
	// A TCP listener that accepts and never completes the TLS handshake.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var held sync.WaitGroup
	conns := make(chan net.Conn, 8)
	held.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns <- c
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		held.Wait()
		close(conns)
		for c := range conns {
			_ = c.Close()
		}
	})
	stalled := ln.Addr().String()

	cases := map[string]func(ctx context.Context, network, addr string) (net.Conn, error){
		// (a) The dialer gives up after the connect timeout.
		"dial-timeout": func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: dialTimeoutErr{}}
		},
		// (a) A dial deadline that ends (os.ErrDeadlineExceeded).
		"dial-deadline": func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
		},
		// (b) TCP opens, the TLS handshake never ends.
		"tls-stall": func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, stalled)
		},
	}
	for name, dial := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "/", func(o *Options) {
				o.UpstreamTimeout = 5 * time.Second
				o.Transport = NewTransport(TransportOptions{ConnectTimeout: 200 * time.Millisecond, Dial: dial})
			})
			start := time.Now()
			w := f.get("/mc/api/mc/availability")
			if d := time.Since(start); d >= 5*time.Second {
				t.Errorf("answered after %v, not within the connect timeout", d)
			}
			if w.Code != 502 {
				t.Fatalf("status %d, want 502", w.Code)
			}
			if code := errorOf(t, w); code != CodeUpstreamError {
				t.Errorf("code %q, want %q", code, CodeUpstreamError)
			}
			if f.count(PathAvailability, "502") != 1 || f.count(PathAvailability, "504") != 0 {
				t.Errorf("requests_total 502 %v 504 %v", f.count(PathAvailability, "502"), f.count(PathAvailability, "504"))
			}
		})
	}
	// (c) The hang and slow-headers rows of TestStatusPassThrough (no
	// headers) and its slow-body row (headers, then a body that stalls) keep
	// 504 upstream-timeout; a dial that is still open when upstreamTimeout
	// ends is "no answer after upstreamTimeout" too.
	t.Run("dial-past-upstream-timeout", func(t *testing.T) {
		f := newFixture(t, "/", func(o *Options) {
			o.UpstreamTimeout = 200 * time.Millisecond
			o.Transport = NewTransport(TransportOptions{ConnectTimeout: 5 * time.Second,
				Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
					<-ctx.Done()
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: dialTimeoutErr{}}
				}})
		})
		w := f.get("/mc/api/mc/availability")
		if w.Code != 504 || errorOf(t, w) != CodeUpstreamTimeout {
			t.Errorf("status %d, want 504 upstream-timeout", w.Code)
		}
	})
}

// TestAddressGuard is Spec 6.6 "Upstream address guard" (the reduced guard
// of the Merge Confidence upstream, M5 Q-88): the default dial step of the
// transport is the one of the mirror guard with the reduced list, and its
// refusal is the error of the mirror guard.
func TestAddressGuard(t *testing.T) {
	refused := []string{"127.0.0.1", "127.1.2.3", "::1", "0.0.0.0", "0.1.2.3", "::", "169.254.169.254",
		"169.254.170.2", "169.254.170.23", "169.254.1.1", "fe80::1", "fe80::1%eth0", "224.0.0.1", "239.1.1.1",
		"ff02::1", "100.100.100.200", "fd00:ec2::254", "::ffff:127.0.0.1", "::ffff:169.254.169.254"}
	allowed := []string{"10.0.0.1", "172.16.0.1", "172.31.255.254", "192.168.1.1", "100.64.0.1",
		"100.100.100.199", "fd00::1", "fc00::1", "fd00:ec2::253", "8.8.8.8", "2606:4700::1111"}
	for _, s := range refused {
		if !RefusedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s allowed", s)
		}
	}
	for _, s := range allowed {
		if RefusedAddr(netip.MustParseAddr(s)) {
			t.Errorf("%s refused", s)
		}
	}
	// The default transport dials through the dial step of the mirror guard
	// with the reduced list (Spec 6.6: "The same dial step applies it"; M5
	// Q-88), so a refusal is the error of that step. localhost is a name:
	// the checks before the lookup pass it, and only the Control step
	// refuses its DNS answer (Spec 6.6: "after the DNS answer"; the tests of
	// the default guarded dialer use the default dialer). The net package
	// wraps a Control error in *net.OpError.
	tr, ok := NewTransport(TransportOptions{ConnectTimeout: time.Second}).(*http.Transport)
	if !ok {
		t.Fatal("not an *http.Transport")
	}
	dial := func(addr string, timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		c, err := tr.DialContext(ctx, "tcp", addr)
		if c != nil {
			_ = c.Close()
		}
		return err
	}
	for _, addr := range []string{"127.0.0.1:443", "[::1]:443", "169.254.169.254:80", "100.100.100.200:80",
		"[fd00:ec2::254]:80", "metadata.google.internal:80", "METADATA.packet.net.:443", "bad", "localhost:1"} {
		if err := dial(addr, time.Second); !errors.Is(err, httpcache.ErrAddressRefused) || !errors.Is(err, ErrAddressRefused) {
			t.Errorf("%s: %v, want the refusal of the dial step of Spec 6.6", addr, err)
		}
	}
	// A private address passes both checks of the step, which the mirror
	// list would refuse: the dial then fails or connects, without a refusal.
	if err := dial("10.255.255.1:9", 200*time.Millisecond); errors.Is(err, ErrAddressRefused) {
		t.Errorf("10.255.255.1 refused: %v", err)
	}
	// Through the proxy with the default transport and dialer (no Dial
	// option): 502 upstream-address-refused, for a refused literal and for
	// a name whose DNS answer is refused (Spec 6.6, M5 Q-88).
	for _, upstream := range []string{"https://127.0.0.1:1/", "https://localhost:1/"} {
		up, _ := url.Parse(upstream)
		p, err := New(Options{Upstream: up, Key: config.NewSecret(testKey), Datasources: allDatasources,
			UpstreamTimeout: time.Second, MaxQueueWait: time.Second, Budget: config.Budget{Concurrency: 1}})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodGet, "https://depot-http/", nil)
		r.RequestURI = "/mc/api/mc/availability"
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		if w.Code != 502 {
			t.Errorf("guard through the proxy, %s: %d", upstream, w.Code)
		} else if code := errorOf(t, w); code != CodeUpstreamAddressRefused {
			t.Errorf("guard through the proxy, %s: %q", upstream, code)
		}
	}
}

// TestTransport is Spec 6.12 "Authentication swap" and Spec 6.6: no proxy
// variables, no automatic compression, and the header block cap of the M5
// decision "Merge Confidence store" (MaxHeaderBytes).
func TestTransport(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid:3128")
	tr, ok := NewTransport(TransportOptions{ConnectTimeout: time.Second}).(*http.Transport)
	if !ok {
		t.Fatal("not an *http.Transport")
	}
	if tr.Proxy != nil || !tr.DisableCompression || tr.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("proxy %v, compression off %v", tr.Proxy != nil, tr.DisableCompression)
	}
	// M5 decision "Merge Confidence store": a header block of at most 64
	// KiB (initial), as internal/depot/replicas.
	if tr.MaxResponseHeaderBytes != 65536 {
		t.Errorf("MaxResponseHeaderBytes = %d, want 65536", tr.MaxResponseHeaderBytes)
	}
	wrapped := false
	NewTransport(TransportOptions{Wrap: func(t *http.Transport) http.RoundTripper {
		wrapped = t.DisableCompression && t.Proxy == nil && t.MaxResponseHeaderBytes == 65536
		return t
	}})
	if !wrapped {
		t.Error("Wrap got another transport")
	}
}

// TestNewRefuses: the options that New refuses.
func TestNewRefuses(t *testing.T) {
	https, _ := url.Parse("https://developer.mend.io/")
	http1, _ := url.Parse("http://developer.mend.io/")
	for name, o := range map[string]Options{
		"no upstream": {Key: config.NewSecret("k"), UpstreamTimeout: time.Second},
		"http":        {Upstream: http1, Key: config.NewSecret("k"), UpstreamTimeout: time.Second},
		"no key":      {Upstream: https, UpstreamTimeout: time.Second},
		"no timeout":  {Upstream: https, Key: config.NewSecret("k")},
	} {
		if _, err := New(o); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "k") && name != "no key" && strings.Contains(err.Error(), `"k"`) {
			t.Errorf("%s: the error names the key", name)
		}
	}
	p, err := New(Options{Upstream: https, Key: config.NewSecret("k"), UpstreamTimeout: time.Second})
	if err != nil || p.base != "https://developer.mend.io/" {
		t.Errorf("base %q %v", p.base, err)
	}
	noSlash, _ := url.Parse("https://user:pw@mend.example/base?x=1#f")
	p, err = New(Options{Upstream: noSlash, Key: config.NewSecret("k"), UpstreamTimeout: time.Second})
	if err != nil || p.base != "https://mend.example/base/" {
		t.Errorf("base %q %v", p.base, err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(2 * time.Millisecond)
	}
}
