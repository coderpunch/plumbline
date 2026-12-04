package server

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/webhook"
)

// TestHeadersEveryResponse: Spec 7.2 "Headers": Plumbline-Version is on every
// response of every listener and Plumbline-Request-Id (a UUID) is on every
// response. The probes, the metrics mux and a plain 503 get both; an inner
// handler that reads the header reuses the same request ID.
func TestHeadersEveryResponse(t *testing.T) {
	probes := NewProbes(webhook.NewHealth(nil, 1, nil))
	var inner string
	cases := []struct {
		name string
		h    http.Handler
		path string
	}{
		{"metrics", MetricsMux(prometheus.NewRegistry(), probes), "/metrics"},
		{"livez", probes.Route(true, http.NotFoundHandler()), "/livez"},
		{"health", probes.Route(true, http.NotFoundHandler()), "/health"},
		{"plain 503", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			inner = w.Header().Get("Plumbline-Request-Id")
			http.Error(w, "starting", http.StatusServiceUnavailable)
		}), "/system/v1/sync"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			Headers("1.2.3", c.h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
			if got := rec.Header().Get("Plumbline-Version"); got != "1.2.3" {
				t.Errorf("Plumbline-Version = %q", got)
			}
			id := rec.Header().Get("Plumbline-Request-Id")
			if len(id) != 36 {
				t.Errorf("Plumbline-Request-Id = %q, want a UUID", id)
			}
			if c.name == "plain 503" && inner != id {
				t.Errorf("the inner handler saw the request ID %q, the response has %q", inner, id)
			}
		})
	}
}

// TestProbesRouteNoPathCleaning: Spec 7.2 "Paths and the orgRepo parameter"
// rule 1 and rule 5: port 8080 hands each path that is not a probe to the
// API router unchanged; no redirect cleans an empty segment, "." or "..".
func TestProbesRouteNoPathCleaning(t *testing.T) {
	probes := NewProbes(webhook.NewHealth(nil, 1, nil))
	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.EscapedPath()
		w.WriteHeader(http.StatusTeapot)
	})
	h := probes.Route(true, next)
	for _, c := range []struct {
		method, path string
		code         int
		pattern      string
	}{
		{"POST", "/api/v1/repos/org//repo/-/jobs/run", http.StatusTeapot, ""},
		{"POST", "/api/v1/repos/org/./x/-/jobs/run", http.StatusTeapot, ""},
		{"GET", "/api/v1/repos/org/../x/-/jobs", http.StatusTeapot, ""},
		{"GET", "//livez", http.StatusTeapot, ""},
		{"POST", "/livez", http.StatusTeapot, ""},
		{"GET", "/livez", http.StatusOK, "GET /livez"},
		{"HEAD", "/livez", http.StatusOK, "GET /livez"},
		{"GET", "/readyz", http.StatusServiceUnavailable, "GET /readyz"},
		{"GET", "/health", http.StatusServiceUnavailable, "GET /health"},
	} {
		seen = ""
		req := httptest.NewRequest(c.method, "http://x"+c.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.code {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.code)
		}
		if c.code == http.StatusTeapot && seen != c.path {
			t.Errorf("%s %s: the API saw %q", c.method, c.path, seen)
		}
		if req.Pattern != c.pattern {
			t.Errorf("%s %s: pattern %q, want %q", c.method, c.path, req.Pattern, c.pattern)
		}
	}
	// Without /health (withHealth false) the path goes to next.
	rec := httptest.NewRecorder()
	probes.Route(false, next).ServeHTTP(rec, httptest.NewRequest("GET", "/health", nil))
	if rec.Code != http.StatusTeapot {
		t.Errorf("GET /health without health: %d", rec.Code)
	}
}

// TestMetricsWriteDeadline: Spec 7.1 "HTTP server limits": a plumbline-api
// handler sets a write deadline of 30 s for the full response, and the
// values of a role apply to each listener. GET /metrics and the probes have
// no server WriteTimeout on plumbline-api, so they set the deadline
// themselves: a client that never reads loses the connection at the
// deadline and the handler returns.
func TestMetricsWriteDeadline(t *testing.T) {
	old := handlerWriteDeadline
	handlerWriteDeadline = 200 * time.Millisecond
	t.Cleanup(func() { handlerWriteDeadline = old })

	reg := prometheus.NewRegistry()
	// One series with a 32 MiB label: the body is larger than the socket
	// buffers, so the handler blocks while the client does not read.
	reg.MustRegister(prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "big", Help: "h", ConstLabels: prometheus.Labels{"v": strings.Repeat("a", 32<<20)},
	}))
	srv := httptest.NewServer(MetricsMux(reg, nil)) // no server WriteTimeout, as on plumbline-api
	t.Cleanup(srv.Close)

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET /metrics HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second) // the client does not read
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return // the server closed the connection: the deadline worked
	}
	_, err = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if err == nil {
		t.Fatal("the full metrics body arrived after the write deadline; want a closed connection (Spec 7.1)")
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("the read timed out: the server kept the connection open: %v", err)
	}
}
