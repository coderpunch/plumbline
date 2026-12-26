package mend

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The self tests of the fake (M5 plan MC-0): the fake must behave as the
// Mend API that the tests of Spec 6.12 assume.

func get(t *testing.T, s *Server, path string, header ...string) (*http.Response, string, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.HTTP.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	c := &http.Client{Transport: s.HTTP.Client().Transport, Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// TestDefaultsAndRecording: the two CLI paths answer 200 below any base
// path; other paths answer 404; each request is recorded with its raw
// request target and its headers.
func TestDefaultsAndRecording(t *testing.T) {
	s := Start(t, "/mend")
	if s.Base() != "/mend/" || !strings.HasSuffix(s.URL, "/mend/") {
		t.Fatalf("base %q url %q", s.Base(), s.URL)
	}
	cases := []struct {
		path, body string
		status     int
	}{
		{"/mend/api/mc/availability", DefaultAvailability, 200},
		{"/mend/api/mc/json/npm/@sp10%2fpkg/1.0.0/1.1.0", DefaultJSON, 200},
		{"/mend/api/other", "404 page not found\n", 404},
		{"/api/mc/availability", "404 page not found\n", 404},
	}
	for _, c := range cases {
		resp, body, err := get(t, s, c.path, "Authorization", "Bearer k", "X-Extra", "1")
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.status || body != c.body {
			t.Errorf("%s: %d %q, want %d %q", c.path, resp.StatusCode, body, c.status, c.body)
		}
	}
	reqs := s.Requests()
	if len(reqs) != len(cases) || s.Count() != len(cases) {
		t.Fatalf("%d requests", len(reqs))
	}
	if reqs[1].RequestURI != "/mend/api/mc/json/npm/@sp10%2fpkg/1.0.0/1.1.0" {
		t.Errorf("raw target %q", reqs[1].RequestURI)
	}
	if reqs[1].Header.Get("Authorization") != "Bearer k" || reqs[1].Header.Get("X-Extra") != "1" {
		t.Errorf("headers %v", reqs[1].Header)
	}
	s.Reset()
	if s.Count() != 0 {
		t.Error("Reset kept requests")
	}
}

// TestHTTP2: StartHTTP2 serves the same fake over HTTP/2, with the same
// answers and the same records, also for an answer with large headers (the
// header block cap of the proxy, Spec 6.12, is tested over both
// protocols).
func TestHTTP2(t *testing.T) {
	s := StartHTTP2(t, "/")
	big := strings.Repeat("7", 70<<10)
	s.Set("api/mc/json/npm/big/1/2", Answer{RetryAfter: big})
	for path, retry := range map[string]string{"/api/mc/availability": "", "/api/mc/json/npm/big/1/2": big} {
		resp, body, err := get(t, s, path)
		if err != nil {
			t.Fatal(err)
		}
		if resp.ProtoMajor != 2 || resp.StatusCode != 200 || resp.Header.Get("Retry-After") != retry {
			t.Errorf("%s: %s %d, Retry-After of %d bytes", path, resp.Proto, resp.StatusCode, len(resp.Header.Get("Retry-After")))
		}
		if path == "/api/mc/availability" && body != DefaultAvailability {
			t.Errorf("%s: body %q", path, body)
		}
	}
	for _, r := range s.Requests() {
		if r.Proto != "HTTP/2.0" {
			t.Errorf("%s: recorded proto %q", r.RequestURI, r.Proto)
		}
	}
	if s.Count() != 2 {
		t.Errorf("%d requests", s.Count())
	}
}

// TestProgrammedAnswers: status, body, headers, padding, prefix match, and
// a body without a Content-Type (the HTTP server of the fake must not sniff
// one, so a test can check that the proxy adds none; Spec 6.12 "Status
// pass-through").
func TestProgrammedAnswers(t *testing.T) {
	s := Start(t, "/")
	s.Set("api/mc/json/npm/a/1/2", Answer{Status: 429, Body: "slow", ContentType: "text/plain", RetryAfter: "7"})
	s.Set("api/mc/json/npm/*", Answer{Body: `{"confidence":"high"}`})
	s.Set("api/mc/json/*", Answer{Body: `{"confidence":"low"}`})
	s.Set("api/mc/json/go/big/1/2", Answer{Status: 401, Size: 70 << 10})
	s.Set("api/mc/json/go/redir/1/2", Answer{Status: 302, Location: "https://example.com/x"})
	s.Set("api/mc/json/go/untyped/1/2", Answer{Body: `{"confidence":"high"}`, NoContentType: true})
	s.Set("api/mc/json/go/untyped-html/1/2", Answer{Status: 404, Body: "<html>gone</html>", NoContentType: true})
	cases := []struct {
		path, body, ctype, retry, loc string
		status, size                  int
	}{
		{path: "/api/mc/json/npm/a/1/2", status: 429, body: "slow", ctype: "text/plain", retry: "7"},
		{path: "/api/mc/json/npm/b/1/2", status: 200, body: `{"confidence":"high"}`, ctype: "application/json"},
		{path: "/api/mc/json/maven/b/1/2", status: 200, body: `{"confidence":"low"}`, ctype: "application/json"},
		{path: "/api/mc/json/go/big/1/2", status: 401, size: 70 << 10, ctype: "application/json"},
		{path: "/api/mc/json/go/redir/1/2", status: 302, loc: "https://example.com/x"},
		{path: "/api/mc/json/go/untyped/1/2", status: 200, body: `{"confidence":"high"}`},
		{path: "/api/mc/json/go/untyped-html/1/2", status: 404, body: "<html>gone</html>"},
	}
	for _, c := range cases {
		resp, body, err := get(t, s, c.path)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.status || resp.Header.Get("Content-Type") != c.ctype ||
			resp.Header.Get("Retry-After") != c.retry || resp.Header.Get("Location") != c.loc {
			t.Errorf("%s: %d %v", c.path, resp.StatusCode, resp.Header)
		}
		if v, ok := resp.Header["Content-Type"]; ok && c.ctype == "" {
			t.Errorf("%s: Content-Type %q, want none", c.path, v)
		}
		if c.size > 0 && len(body) != c.size || c.size == 0 && body != c.body {
			t.Errorf("%s: body %d bytes %q", c.path, len(body), body[:min(len(body), 40)])
		}
	}
}

// TestDelayHangDrop: a delay, a hang until the client leaves and a dropped
// connection.
func TestDelayHangDrop(t *testing.T) {
	s := Start(t, "/")
	s.Set("api/mc/json/npm/delay/1/2", Answer{Delay: 50 * time.Millisecond})
	s.Set("api/mc/json/npm/hang/1/2", Answer{Hang: true})
	s.Set("api/mc/json/npm/drop/1/2", Answer{Drop: true})
	start := time.Now()
	if resp, _, err := get(t, s, "/api/mc/json/npm/delay/1/2"); err != nil || resp.StatusCode != 200 || time.Since(start) < 50*time.Millisecond {
		t.Errorf("delay: %v %v", err, time.Since(start))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.HTTP.URL+"/api/mc/json/npm/hang/1/2", nil)
	if _, err := s.HTTP.Client().Do(req); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("hang: %v", err)
	}
	if _, _, err := get(t, s, "/api/mc/json/npm/drop/1/2"); err == nil {
		t.Error("drop: no error")
	}
}

// TestNoAnswerWhenClientLeaves: when the client leaves during a hang, a
// delay or a hold, the fake drops the connection and writes no answer. A
// plain return of the handler would make net/http send a 200 with an empty
// body, and net/http Transport takes a response that races with the end of
// its request context: a hang would then look like a 200 to the proxy of
// Spec 6.12 instead of "no answer after upstreamTimeout". This client sends
// its TLS close_notify (the start of a close) and keeps reading, so it sees
// each byte that the fake writes after it left.
func TestNoAnswerWhenClientLeaves(t *testing.T) {
	s := Start(t, "/")
	s.Set("api/mc/json/npm/hang/1/2", Answer{Hang: true})
	s.Set("api/mc/json/npm/delay/1/2", Answer{Delay: time.Hour})
	s.Set("api/mc/json/npm/stall/1/2", Answer{BodyDelay: time.Hour})
	roots := x509.NewCertPool()
	roots.AddCert(s.HTTP.Certificate())
	leave := func(path string) string {
		t.Helper()
		conn, err := tls.Dial("tcp", s.HTTP.Listener.Addr().String(), &tls.Config{RootCAs: roots})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.Write([]byte("GET " + path + " HTTP/1.1\r\nHost: example.com\r\n\r\n")); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for s.InFlight() != 1 {
			if time.Now().After(deadline) {
				t.Fatalf("%s: in flight %d", path, s.InFlight())
			}
			time.Sleep(2 * time.Millisecond)
		}
		if err := conn.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		b, err := io.ReadAll(conn)
		if err != nil {
			t.Errorf("%s: read: %v (want the end of the connection)", path, err)
		}
		for s.InFlight() != 0 {
			if time.Now().After(deadline) {
				t.Fatalf("%s: in flight %d after the client left", path, s.InFlight())
			}
			time.Sleep(2 * time.Millisecond)
		}
		return string(b)
	}
	for _, path := range []string{"/api/mc/json/npm/hang/1/2", "/api/mc/json/npm/delay/1/2"} {
		if got := leave(path); got != "" {
			t.Errorf("%s: the fake answered %q after the client left", path, got)
		}
	}
	// BodyDelay: the headers went out before the client left; no body.
	if got := leave("/api/mc/json/npm/stall/1/2"); !strings.HasPrefix(got, "HTTP/1.1 200 OK\r\n") || !strings.HasSuffix(got, "\r\n\r\n") {
		t.Errorf("stall: %q, want the headers and no body", got)
	}
	s.Hold()
	if got := leave("/api/mc/availability"); got != "" {
		t.Errorf("held: the fake answered %q after the client left", got)
	}
}

// TestBodyDelayAndMidBodyDrop: BodyDelay sends the headers at once and the
// body after the delay; DropMidBody sends the headers with the Content-Length
// of the whole body, then half of the body, then drops the connection. The
// tests of Spec 6.12 "Status pass-through" use them for a body that stalls
// past upstreamTimeout (504) and a connection that ends in the body (502).
func TestBodyDelayAndMidBodyDrop(t *testing.T) {
	s := Start(t, "/")
	s.Set("api/mc/json/npm/stall/1/2", Answer{BodyDelay: time.Hour})
	s.Set("api/mc/json/npm/slow/1/2", Answer{BodyDelay: 50 * time.Millisecond})
	const full = `{"confidence":"high"}`
	s.Set("api/mc/json/npm/cut/1/2", Answer{Body: full, DropMidBody: true})

	// The headers come before the body: the client has them although the
	// body waits an hour; then the client leaves.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.HTTP.URL+"/api/mc/json/npm/stall/1/2", nil)
	resp, err := s.HTTP.Client().Do(req)
	if err != nil {
		t.Fatalf("stall: %v", err)
	}
	if resp.StatusCode != 200 || resp.ContentLength != int64(len(DefaultJSON)) || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("stall: %d, Content-Length %d, %v", resp.StatusCode, resp.ContentLength, resp.Header)
	}
	cancel()
	if b, err := io.ReadAll(resp.Body); err == nil || len(b) != 0 {
		t.Errorf("stall: body %q, error %v", b, err)
	}
	_ = resp.Body.Close()

	start := time.Now()
	if resp, body, err := get(t, s, "/api/mc/json/npm/slow/1/2"); err != nil || resp.StatusCode != 200 || body != DefaultJSON ||
		time.Since(start) < 50*time.Millisecond {
		t.Errorf("slow: %v %q after %v", err, body, time.Since(start))
	}

	req, _ = http.NewRequest(http.MethodGet, s.HTTP.URL+"/api/mc/json/npm/cut/1/2", nil)
	resp, err = s.HTTP.Client().Do(req)
	if err != nil {
		t.Fatalf("cut: %v", err)
	}
	b, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || resp.ContentLength != int64(len(full)) {
		t.Errorf("cut: %d, Content-Length %d", resp.StatusCode, resp.ContentLength)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) || string(b) != full[:len(full)/2] {
		t.Errorf("cut: body %q, error %v; want %q and an unexpected EOF", b, err, full[:len(full)/2])
	}
}

// TestHoldAndInFlight: held requests count in flight until Release.
func TestHoldAndInFlight(t *testing.T) {
	s := Start(t, "/")
	s.Hold()
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if resp, _, err := get(t, s, "/api/mc/availability"); err != nil || resp.StatusCode != 200 {
				t.Errorf("held request: %v", err)
			}
		})
	}
	deadline := time.Now().Add(5 * time.Second)
	for s.InFlight() != 3 {
		if time.Now().After(deadline) {
			t.Fatalf("in flight %d", s.InFlight())
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.Release()
	wg.Wait()
	if s.MaxInFlight() != 3 || s.InFlight() != 0 {
		t.Errorf("max %d now %d", s.MaxInFlight(), s.InFlight())
	}
}

// TestAdminHandler: the control views of the command mode.
func TestAdminHandler(t *testing.T) {
	s := New("/")
	mux := http.NewServeMux()
	mux.Handle("/_fake/", s.AdminHandler())
	mux.Handle("/", s)
	srv := httptestTLS(t, mux)
	c := srv.Client()
	do := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := do("PUT", "/_fake/answers", `{"api/mc/json/npm/x/1/2":{"body":"{\"confidence\":\"low\"}"}}`); code != 204 {
		t.Fatalf("put answers: %d", code)
	}
	if code, _ := do("PUT", "/_fake/answers", `{"p":{"unknown":1}}`); code != 400 {
		t.Errorf("unknown member: %d", code)
	}
	if code, body := do("GET", "/api/mc/json/npm/x/1/2", ""); code != 200 || body != `{"confidence":"low"}` {
		t.Errorf("programmed: %d %q", code, body)
	}
	if code, body := do("GET", "/_fake/requests", ""); code != 200 || !strings.Contains(body, `"requestUri":"/api/mc/json/npm/x/1/2"`) {
		t.Errorf("requests: %d %s", code, body)
	}
	if code, _ := do("POST", "/_fake/reset", ""); code != 204 || s.Count() != 0 {
		t.Errorf("reset: %d %d", code, s.Count())
	}
	// The JSON names of the options that test/kind/fakes sets through this
	// view (ET-14); a duration is in nanoseconds.
	const opts = `{"q":{"delay":1,"bodyDelay":2000000000,"dropMidBody":true,"noContentType":true}}`
	if code, _ := do("PUT", "/_fake/answers", opts); code != 204 {
		t.Fatalf("put the options: %d", code)
	}
	code, body := do("GET", "/_fake/answers", "")
	var got map[string]map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &got); code != 200 || err != nil {
		t.Fatalf("get answers: %d %s %v", code, body, err)
	}
	var names []string
	for k := range got["q"] {
		names = append(names, k)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "bodyDelay,delay,dropMidBody,noContentType" || string(got["q"]["bodyDelay"]) != "2000000000" {
		t.Errorf("the options came back as %s", body)
	}
}

func httptestTLS(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return srv
}
