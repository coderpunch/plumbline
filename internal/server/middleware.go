package server

import (
	"bufio"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// The values of the label listener (Spec 10.4.7).
const (
	ListenerAPI     = "api"     // port 8080 (both plumbline-api and plumbline-webhook)
	ListenerJobAPI  = "job-api" // port 8444
	ListenerHTTPS   = "https"   // the EE-206 listener
	ListenerMetrics = "metrics" // port 9090
	ListenerMirror  = "mirror"  // port 8443 of depot-http
	ListenerAdmin   = "admin"   // port 8445 of depot-http
)

// RouteOther is the route label of a request that no route matched.
const RouteOther = "other"

// RouteSkip is the route of a request that the handler counts and logs
// itself, for example the REST API of plumbline-api: Instrument then counts
// nothing and writes no request line.
const RouteSkip = ""

// RouteFunc gives the route template of a request after the handler ran
// (Spec 10.4.2: "route is the route template, not the path"), or RouteSkip.
type RouteFunc func(r *http.Request) string

// PatternRoute is the RouteFunc of a handler that is an http.ServeMux: the
// mux sets Request.Pattern of the request that it routes. The label is the
// path template of the pattern, without the method and the host (Spec
// 10.4.2: "route is the route template"; Spec 10.3 measures the webhook with
// route="/webhook"): "POST /webhook" gives "/webhook". A pattern has the form
// "[METHOD ][HOST]/[PATH]", and neither a method nor a host contains a
// slash, so the template starts at the first slash. A request without a
// pattern gets RouteOther.
func PatternRoute(r *http.Request) string {
	i := strings.IndexByte(r.Pattern, '/')
	if i < 0 {
		return RouteOther
	}
	return r.Pattern[i:]
}

// Instrument counts each request of a listener in plumbline_http_requests_total
// and plumbline_http_request_duration_seconds (Spec 10.4.2). With requestLog
// (server.requestLogger, PLUMBLINE_REQUEST_LOGGER_ENABLED) it also writes one
// debug line for each request: method, route template, status, duration and
// the kind of caller (Spec 10.6 rule 3). It never logs header values, query
// values or bodies. m and log may be nil.
//
// Design choice: the kind of caller of the request line is the listener,
// because the authentication runs inside the handler of the listener.
func Instrument(listener string, m *metrics.Common, log *slog.Logger, requestLog bool, route RouteFunc, h http.Handler) http.Handler {
	if route == nil {
		route = PatternRoute
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		h.ServeHTTP(sw, r)
		code := sw.status
		if code == 0 {
			code = http.StatusOK
		}
		rt := route(r)
		d := time.Since(start)
		if m != nil && rt != RouteSkip {
			method := metrics.MethodLabel(r.Method)
			m.HTTPRequests.WithLabelValues(listener, rt, method, strconv.Itoa(code)).Inc()
			m.HTTPRequestDuration.WithLabelValues(listener, rt, method).Observe(d.Seconds())
		}
		// A RouteSkip handler writes its own request line (Spec 10.6 rule 3:
		// one line for each request). The line has the request ID of the
		// response (Spec 7.2 "Headers": "The log line of the request has
		// the same value"), as the restapi line has.
		if requestLog && log != nil && rt != RouteSkip {
			log.Debug("http request", "request_id", sw.Header().Get(apierr.HeaderRequestID),
				"method", metrics.MethodLabel(r.Method), "route", rt, "status", code,
				"duration_ms", d.Milliseconds(), "caller", listener)
		}
	})
}

// statusWriter records the status code. Unwrap keeps
// http.ResponseController working: the handlers set their deadlines through
// it (Spec 7.1).
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := s.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("server: the response writer cannot hijack")
}

// MetricsHandler is GET /metrics of the registry (Spec 10.4.1): always on,
// without authentication; a network policy lets only Prometheus reach port
// 9090.
func MetricsHandler(g prometheus.Gatherer) http.Handler {
	return promhttp.HandlerFor(g, promhttp.HandlerOpts{})
}

// MetricsMux is the mux of port 9090 (Spec 7.1): GET /metrics, and with
// probes /livez and /readyz (plumbline-webhook and plumbline-controller; the
// probes of plumbline-api are on port 8080).
func MetricsMux(g prometheus.Gatherer, probes *Probes) *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", WithWriteDeadline(MetricsHandler(g)))
	if probes != nil {
		probes.Register(mux, false)
	}
	return mux
}
