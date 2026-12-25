package mend

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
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

// TestProgrammedAnswers: status, body, headers, padding, prefix match.
func TestProgrammedAnswers(t *testing.T) {
	s := Start(t, "/")
	s.Set("api/mc/json/npm/a/1/2", Answer{Status: 429, Body: "slow", ContentType: "text/plain", RetryAfter: "7"})
	s.Set("api/mc/json/npm/*", Answer{Body: `{"confidence":"high"}`})
	s.Set("api/mc/json/*", Answer{Body: `{"confidence":"low"}`})
	s.Set("api/mc/json/go/big/1/2", Answer{Status: 401, Size: 70 << 10})
	s.Set("api/mc/json/go/redir/1/2", Answer{Status: 302, Location: "https://example.com/x"})
	cases := []struct {
		path, body, ctype, retry, loc string
		status, size                  int
	}{
		{path: "/api/mc/json/npm/a/1/2", status: 429, body: "slow", ctype: "text/plain", retry: "7"},
		{path: "/api/mc/json/npm/b/1/2", status: 200, body: `{"confidence":"high"}`, ctype: "application/json"},
		{path: "/api/mc/json/maven/b/1/2", status: 200, body: `{"confidence":"low"}`, ctype: "application/json"},
		{path: "/api/mc/json/go/big/1/2", status: 401, size: 70 << 10, ctype: "application/json"},
		{path: "/api/mc/json/go/redir/1/2", status: 302, loc: "https://example.com/x"},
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
}

func httptestTLS(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return srv
}
