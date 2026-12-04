package httpcache

import (
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"
)

// TestUpstreamInflightUntilBodyClosed is Spec 10.4.6
// (plumbline_depot_http_upstream_inflight is "Upstream requests in flight")
// and Spec 6.10 ("Upstream time and load"): an upstream request is in flight
// until its body is closed, not only until its headers arrive (review
// finding m2r5-obs-OBS-R5-01). A second Close does not take the gauge below
// 0.
func TestUpstreamInflightUntilBodyClosed(t *testing.T) {
	sent := make(chan struct{})
	finish := make(chan struct{})
	up := newUpstreamServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(w, "part")
		w.(http.Flusher).Flush()
		close(sent)
		<-finish
		_, _ = io.WriteString(w, "rest")
	})
	var finishOnce sync.Once
	unfinish := func() { finishOnce.Do(func() { close(finish) }) }
	t.Cleanup(unfinish)
	u := NewUpstream(up.options())
	var mu sync.Mutex
	gauge := 0.0
	value := func() float64 {
		mu.Lock()
		defer mu.Unlock()
		return gauge
	}
	resp, err := u.do(context.Background(), upstreamRequest{
		method: http.MethodGet, url: "https://nodejs.org/dist/v20.1.0/node-v20.1.0.tar.xz", ua: "plumbline/test",
		inflight: func(d float64) {
			mu.Lock()
			gauge += d
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	<-sent
	// The headers are in; the body is still open.
	if g := value(); g != 1 {
		t.Errorf("in flight while the body is open: %v, want 1", g)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		t.Fatal(err)
	}
	if g := value(); g != 1 {
		t.Errorf("in flight during the body transfer: %v, want 1", g)
	}
	unfinish()
	if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "rest" {
		t.Fatalf("body %q %v", b, err)
	}
	_ = resp.Body.Close()
	if g := value(); g != 0 {
		t.Errorf("in flight after Close: %v, want 0", g)
	}
	_ = resp.Body.Close()
	if g := value(); g != 0 {
		t.Errorf("in flight after a second Close: %v, want 0", g)
	}
}

// TestHandlerUpstreamInflight is Spec 10.4.6 and Spec 6.10 through the
// mirror handler: while a miss copies a body that stalls, the gauge of the
// host is 1; after each kind of request (a miss, a pass, a HEAD, a redirect
// chain and an upstream error answer) it is 0 again, never below.
func TestHandlerUpstreamInflight(t *testing.T) {
	stall := make(chan struct{})
	sent := make(chan struct{}, 1)
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/v20.1.0/node-v20.1.0.tar.xz":
			w.Header().Set("Content-Type", "application/x-xz")
			_, _ = io.WriteString(w, "part")
			w.(http.Flusher).Flush()
			sent <- struct{}{}
			<-stall
			_, _ = io.WriteString(w, "rest")
		case "/o/r/releases/download/v1/a.zip":
			http.Redirect(w, r, "https://release-assets.githubusercontent.com/a.zip?sig=1", http.StatusFound)
		case "/download/release/x":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = io.WriteString(w, "ok")
		}
	})
	var stallOnce sync.Once
	unstall := func() { stallOnce.Do(func() { close(stall) }) }
	// Runs before the servers close, also after a failed check.
	t.Cleanup(unstall)
	gauge := func(host string) float64 { return counterValue(f.m.UpstreamInflight.WithLabelValues(host)) }
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, body := f.get(nodeTar)
		if resp.StatusCode != 200 || body != "partrest" {
			t.Errorf("miss: %d %q", resp.StatusCode, body)
		}
	}()
	<-sent
	// The headers came; Do returned long before the body ends.
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if g := gauge("nodejs.org"); g != 1 {
			t.Fatalf("in flight while the miss body stalls: %v, want 1", g)
		}
		time.Sleep(20 * time.Millisecond)
	}
	unstall()
	<-done
	for _, req := range []struct{ method, path, host string }{
		{http.MethodGet, nodeTar, "nodejs.org"},
		{http.MethodGet, "/m/nodejs.org/about", "nodejs.org"},
		{http.MethodHead, "/m/nodejs.org/about/head", "nodejs.org"},
		{http.MethodGet, "/m/github.com/o/r/releases/download/v1/a.zip", "github.com"},
		{http.MethodGet, "/m/nodejs.org/download/release/x", "nodejs.org"},
	} {
		f.do(req.method, req.path)
		// The handler ends after the client got the answer.
		end := time.Now().Add(5 * time.Second)
		for gauge(req.host) != 0 && time.Now().Before(end) {
			time.Sleep(10 * time.Millisecond)
		}
		if g := gauge(req.host); g != 0 {
			t.Errorf("%s %s: in flight %v after the end, want 0", req.method, req.path, g)
		}
	}
	time.Sleep(50 * time.Millisecond)
	for _, h := range []string{"nodejs.org", "github.com"} {
		if g := gauge(h); g != 0 {
			t.Errorf("%s: in flight %v, want 0", h, g)
		}
	}
}
