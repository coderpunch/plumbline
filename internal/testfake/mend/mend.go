// Package mend is a fake Mend Merge Confidence API for the tests of the
// Merge Confidence proxy of depot-http (Spec 6.12, Spec 7.8; Spec 13.2
// UT-17, IT-25, ST-18 and, through test/kind/fakes, ET-14 with a stub Mend
// server).
//
// The fake serves any base path (for example "/" as developer.mend.io, or
// "/mend/"). It records each request with its raw request target
// (RequestURI) and all its headers, and answers each path as a test
// programs it: status, body, Content-Type or none, Retry-After, Location, a
// delay before the headers or before the body, a hang until the client
// leaves, a body above 64 KiB, a connection that drops before the headers
// or in the body, or a hold until the test releases it. It counts the
// requests in flight for the single-flight checks.
//
// Test only. Start serves it on an httptest TLS server for one Go test; New
// returns the handler for a command (test/kind/fakes, mode mend, M5 Q-102)
// that serves it on its own TLS listener.
package mend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The two request paths of the CLI below the base (Spec 6.12 "CLI facts").
const (
	PathAvailability = "api/mc/availability"
	PathJSONPrefix   = "api/mc/json/"
)

// Answer is a programmed answer of the fake. The zero value is 200 with the
// default body of the path.
type Answer struct {
	// Status is the HTTP status; 0 is 200.
	Status int `json:"status,omitempty"`
	// Body is the body. With an empty Body and no Size, a 200 answer gets
	// the default body of the path (DefaultJSON or DefaultAvailability).
	Body string `json:"body,omitempty"`
	// Size pads the body with spaces to this many bytes (a body above the
	// 64 KiB cap of Spec 6.12).
	Size int `json:"size,omitempty"`
	// ContentType is the Content-Type; "" is application/json when the
	// answer has a body.
	ContentType string `json:"contentType,omitempty"`
	// NoContentType sends no Content-Type, also with a body; it wins over
	// ContentType. The HTTP server of the fake then sniffs none either.
	NoContentType bool `json:"noContentType,omitempty"`
	// RetryAfter is the Retry-After header value.
	RetryAfter string `json:"retryAfter,omitempty"`
	// Location is the Location header value (a 3xx answer).
	Location string `json:"location,omitempty"`
	// Delay waits before the headers (in JSON: nanoseconds).
	Delay time.Duration `json:"delay,omitempty"`
	// BodyDelay sends the headers at once and waits before the body (in
	// JSON: nanoseconds): a body that stalls after the headers.
	BodyDelay time.Duration `json:"bodyDelay,omitempty"`
	// Hang never answers: the handler waits until the client leaves or the
	// server closes, then drops the connection.
	Hang bool `json:"hang,omitempty"`
	// Drop closes the connection without an answer.
	Drop bool `json:"drop,omitempty"`
	// DropMidBody sends the headers with the Content-Length of the whole
	// body and the first half of the body, then closes the connection. The
	// answer needs a body.
	DropMidBody bool `json:"dropMidBody,omitempty"`
}

// DefaultJSON is the default body of a lookup (Spec 7.8 "Response").
const DefaultJSON = `{"confidence":"neutral"}`

// DefaultAvailability is the default body of api/mc/availability.
//
// Design choice: the CLI reads only the status of the start-up call
// (renovate/lib/util/merge-confidence/index.ts:L238-L243); the body is an
// empty object.
const DefaultAvailability = `{}`

// Request is one recorded request.
type Request struct {
	Method string `json:"method"`
	// RequestURI is the raw request target as the client sent it.
	RequestURI string      `json:"requestUri"`
	Host       string      `json:"host"`
	Proto      string      `json:"proto"`
	Header     http.Header `json:"header"`
}

// Server is the fake. Its methods are safe for concurrent use.
type Server struct {
	// URL is the base URL with the base path and a final "/" (Start only).
	URL string
	// HTTP is the httptest server (Start only).
	HTTP *httptest.Server

	base string

	mu      sync.Mutex
	answers map[string]Answer // key: the path below the base; a final "*" matches a prefix
	reqs    []Request
	hold    chan struct{} // non-nil: each request waits until it closes

	inflight    atomic.Int64
	maxInflight atomic.Int64
	closing     chan struct{}
	closeOnce   sync.Once
}

// New returns the fake for the base path base ("" is "/"). The base path
// always ends with "/".
func New(base string) *Server {
	if !strings.HasPrefix(base, "/") {
		base = "/" + base
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return &Server{base: base, answers: map[string]Answer{}, closing: make(chan struct{})}
}

// Start serves a new fake for the base path on an httptest TLS server
// (the certificate of httptest, for 127.0.0.1 and example.com) until the
// test ends.
func Start(t testing.TB, base string) *Server {
	t.Helper()
	return start(t, base, false)
}

// StartHTTP2 is Start with HTTP/2: the TLS server offers only h2, so a
// client that tries HTTP/2 (as the client of the proxy does) speaks it.
func StartHTTP2(t testing.TB, base string) *Server {
	t.Helper()
	return start(t, base, true)
}

func start(t testing.TB, base string, h2 bool) *Server {
	s := New(base)
	s.HTTP = httptest.NewUnstartedServer(s)
	s.HTTP.EnableHTTP2 = h2
	s.HTTP.StartTLS()
	s.URL = s.HTTP.URL + s.base
	t.Cleanup(s.Close)
	return s
}

// Close ends each hanging or held request and closes the httptest server.
func (s *Server) Close() {
	s.closeOnce.Do(func() { close(s.closing) })
	s.Release()
	if s.HTTP != nil {
		s.HTTP.CloseClientConnections()
		s.HTTP.Close()
	}
}

// Base returns the base path with its final "/".
func (s *Server) Base() string { return s.base }

// Set programs the answer of a path below the base, for example
// "api/mc/json/npm/lodash/1.0.0/1.1.0". A path with a final "*" matches
// each path with that prefix; the exact path wins, then the longest prefix.
func (s *Server) Set(path string, a Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[path] = a
}

// SetAll replaces all programmed answers.
func (s *Server) SetAll(m map[string]Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers = make(map[string]Answer, len(m))
	for k, v := range m {
		s.answers[k] = v
	}
}

// Hold makes each new request wait until Release.
func (s *Server) Hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hold == nil {
		s.hold = make(chan struct{})
	}
}

// Release lets the held requests go on.
func (s *Server) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hold != nil {
		close(s.hold)
		s.hold = nil
	}
}

// Requests returns a copy of the recorded requests in arrival order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Request, len(s.reqs))
	for i, r := range s.reqs {
		r.Header = r.Header.Clone()
		out[i] = r
	}
	return out
}

// Count returns the number of recorded requests.
func (s *Server) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

// Reset drops the recorded requests and the maximum of InFlight.
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqs = nil
	s.maxInflight.Store(s.inflight.Load())
}

// InFlight returns the number of requests that have no answer yet.
func (s *Server) InFlight() int { return int(s.inflight.Load()) }

// MaxInFlight returns the largest InFlight since the start or Reset.
func (s *Server) MaxInFlight() int { return int(s.maxInflight.Load()) }

// answer returns the answer of path and whether one is programmed.
func (s *Server) answer(path string) (Answer, bool, chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a, ok := s.answers[path]; ok {
		return a, true, s.hold
	}
	best, found := "", false
	for k := range s.answers {
		p, ok := strings.CutSuffix(k, "*")
		if ok && strings.HasPrefix(path, p) && (!found || len(p) > len(best)) {
			best, found = p, true
		}
	}
	if found {
		return s.answers[best+"*"], true, s.hold
	}
	return Answer{}, false, s.hold
}

// ServeHTTP records the request and sends its answer.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := s.inflight.Add(1)
	defer s.inflight.Add(-1)
	for {
		m := s.maxInflight.Load()
		if n <= m || s.maxInflight.CompareAndSwap(m, n) {
			break
		}
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, Request{Method: r.Method, RequestURI: r.RequestURI, Host: r.Host, Proto: r.Proto, Header: r.Header.Clone()})
	s.mu.Unlock()

	target := r.RequestURI
	if i := strings.IndexByte(target, '?'); i >= 0 {
		target = target[:i]
	}
	path, inBase := strings.CutPrefix(target, s.base)
	a, programmed, hold := s.answer(path)
	if hold != nil && !await(s, w, r, hold) {
		return
	}
	if !programmed {
		switch {
		case inBase && path == PathAvailability, inBase && strings.HasPrefix(path, PathJSONPrefix):
		default:
			http.NotFound(w, r)
			return
		}
	}
	if a.Delay > 0 && !s.sleep(w, r, a.Delay) {
		return
	}
	switch {
	case a.Hang:
		// Never ready: no answer until the client leaves or the server
		// closes.
		await[struct{}](s, w, r, nil)
		return
	case a.Drop:
		drop(w)
		return
	}
	status := a.Status
	if status == 0 {
		status = http.StatusOK
	}
	body := a.Body
	if body == "" && a.Size == 0 && status == http.StatusOK {
		body = DefaultJSON
		if path == PathAvailability {
			body = DefaultAvailability
		}
	}
	if len(body) < a.Size {
		body += strings.Repeat(" ", a.Size-len(body))
	}
	h := w.Header()
	switch {
	case a.NoContentType:
		// A nil entry: net/http sends no Content-Type and sniffs none.
		h["Content-Type"] = nil
	case a.ContentType != "":
		h.Set("Content-Type", a.ContentType)
	case body != "":
		h.Set("Content-Type", "application/json")
	}
	if a.RetryAfter != "" {
		h.Set("Retry-After", a.RetryAfter)
	}
	if a.Location != "" {
		h.Set("Location", a.Location)
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if a.BodyDelay > 0 {
		// The headers go out now; the body waits.
		_ = http.NewResponseController(w).Flush()
		if !s.sleep(w, r, a.BodyDelay) {
			return
		}
	}
	if a.DropMidBody {
		_, _ = w.Write([]byte(body[:len(body)/2]))
		_ = http.NewResponseController(w).Flush()
		drop(w)
		return
	}
	_, _ = w.Write([]byte(body))
}

// await waits until ready has a value or is closed; a nil ready is never
// ready. When the client leaves or the server closes first, await drops the
// connection and reports false, so the fake sends no answer. A plain return
// of the handler would make net/http send a 200 with an empty body, and a
// client that still closes its side can read it: net/http Transport uses a
// response that races with the end of the request context. Then a hang
// would look like an answer.
func await[T any](s *Server, w http.ResponseWriter, r *http.Request, ready <-chan T) bool {
	select {
	case <-ready:
		return true
	case <-r.Context().Done():
	case <-s.closing:
	}
	drop(w)
	return false
}

// sleep waits d with the rules of await.
func (s *Server) sleep(w http.ResponseWriter, r *http.Request, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	return await(s, w, r, t.C)
}

// drop closes the connection of the request after what the handler flushed:
// HTTP/1 by a hijack; HTTP/2, which has no hijack, by a reset of the stream.
func drop(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if c, _, err := hj.Hijack(); err == nil {
			_ = c.Close()
			return
		}
	}
	panic(http.ErrAbortHandler)
}

// AdminHandler serves the control views of the fake for a command
// (test/kind/fakes mode mend): GET /_fake/requests (the recorded requests
// as JSON), POST /_fake/reset (drop them), PUT /_fake/answers (a JSON
// object path -> Answer that replaces all answers) and GET /_fake/answers.
func (s *Server) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_fake/requests", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.Requests()) })
	mux.HandleFunc("POST /_fake/reset", func(w http.ResponseWriter, _ *http.Request) {
		s.Reset()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /_fake/answers", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		writeJSON(w, s.answers)
	})
	mux.HandleFunc("PUT /_fake/answers", func(w http.ResponseWriter, r *http.Request) {
		var m map[string]Answer
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil {
			http.Error(w, "invalid answers: "+err.Error(), http.StatusBadRequest)
			return
		}
		s.SetAll(m)
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
