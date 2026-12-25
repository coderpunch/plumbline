package restapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/cursor"
)

// UT-10, Spec 7.2 "Paths and the orgRepo parameter": the split at the first
// /-/, the rest of the path without /-/, one decode of each segment and
// rule 5.
func TestSplitOrgRepo(t *testing.T) {
	const pre = "/api/v1/repos/"
	tests := []struct {
		path     string
		orgRepo  string
		rest     []string
		wantCode apierr.Code
	}{
		{pre + "coderpunch/h3xinfra/-/jobs/run", "coderpunch/h3xinfra", []string{"jobs", "run"}, ""},
		{pre + "coderpunch/h3xinfra", "coderpunch/h3xinfra", nil, ""},
		{pre + "infrastructure/renovate/runner/-/jobs", "infrastructure/renovate/runner", []string{"jobs"}, ""},
		{pre + "infrastructure%2Frenovate/runner/-/jobs", "infrastructure/renovate/runner", []string{"jobs"}, ""},
		{pre + "a/b/-/jobs/%40x%2Fy", "a/b", []string{"jobs", "@x/y"}, ""},
		{pre + "a/b/-/x/-/y", "a/b", []string{"x", "-", "y"}, ""},
		{pre + "a%2520b/c", "a%20b/c", nil, ""},
		{pre + "coderpunch/-/jobs/run", "", nil, apierr.CodeInvalidOrgRepo},
		{pre + "coderpunch", "", nil, apierr.CodeInvalidOrgRepo},
		{pre + "a//b/-/jobs", "", nil, apierr.CodeInvalidOrgRepo},
		{pre + "a/-", "", nil, apierr.CodeInvalidOrgRepo},
		{pre + "a/b/", "", nil, apierr.CodeInvalidOrgRepo},
		{pre + "a/%zz/-/jobs", "", nil, apierr.CodeInvalidOrgRepo},
		// Spec 7.2 rule 5 and Spec 7.2 "Errors" (M3 round 3 RPT-02,
		// SEC-02): a segment that is not UTF-8 text, or that has U+0000,
		// is not a name; 400, not a database error.
		{pre + "coderpunch/a%00b", "", nil, apierr.CodeInvalidOrgRepo},
		{pre + "coderpunch/a%FF/-/jobs", "", nil, apierr.CodeInvalidOrgRepo},
		{pre + "a%00/b/-/libyears", "", nil, apierr.CodeInvalidOrgRepo},
		{"/api/v1/orgs/a/b", "", nil, apierr.CodeInvalidOrgRepo},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			got, rest, err := SplitOrgRepo(tc.path, pre)
			if tc.wantCode != "" {
				e, ok := asAPIError(err)
				if !ok || e.Code != tc.wantCode {
					t.Fatalf("err %v, want %s", err, tc.wantCode)
				}
				if e.Code.Status(apierr.ModeStrict) != http.StatusBadRequest {
					t.Fatalf("status %d", e.Code.Status(apierr.ModeStrict))
				}
				return
			}
			if err != nil || got != tc.orgRepo || strings.Join(rest, "|") != strings.Join(tc.rest, "|") {
				t.Fatalf("got %q %q %v, want %q %q", got, rest, err, tc.orgRepo, tc.rest)
			}
		})
	}
}

// UT-10, Spec 7.2 "Pagination": the cursor format, and the refusal of a
// cursor that does not decode, of another op, of other filters, of another
// version, of another length and above 1024 bytes.
func TestCursor(t *testing.T) {
	c := EncodeCursor("getJobQueue", "", []string{"1", "-130", "2026-11-28T10:15:30.123456Z", "x"})
	if strings.ContainsAny(c, "+/=") {
		t.Fatalf("not base64url without padding: %s", c)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(c)
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil || body["v"] != 1.0 || body["op"] != "getJobQueue" ||
		!regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(body["f"].(string)) {
		t.Fatalf("cursor JSON %s: %v", raw, err)
	}
	k, err := DecodeCursor(c, "getJobQueue", "", 4)
	if err != nil || k[1] != "-130" {
		t.Fatalf("round trip: %v %v", k, err)
	}
	other := base64.RawURLEncoding.EncodeToString([]byte(`{"v":2,"op":"getJobQueue","k":["1","2","3","4"],"f":"` + cursor.Hash("") + `"}`))
	extra := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"op":"getJobQueue","k":["1","2","3","4"],"f":"` + cursor.Hash("") + `","x":1}`))
	upper := base64.RawURLEncoding.EncodeToString([]byte(`{"V":1,"OP":"getJobQueue","K":["1","2","3","4"],"F":"` + cursor.Hash("") + `"}`))
	variant := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"op":"getJobQueue","k":["1","2","3","4"],"f":"` + cursor.Hash("") + `","K":["5","6","7","8"]}`))
	bad := []struct{ name, cur, op, filter string }{
		{"garbage", "!!!", "getJobQueue", ""},
		{"not JSON", base64.RawURLEncoding.EncodeToString([]byte("nope")), "getJobQueue", ""},
		{"other op", c, "getTaskQueue", ""},
		{"other filter", c, "getJobQueue", "state=installed"},
		{"other version", other, "getJobQueue", ""},
		{"unknown key", extra, "getJobQueue", ""},
		// Spec 7.2: the member names of the cursor JSON are exact.
		{"upper-case keys", upper, "getJobQueue", ""},
		{"case variant of k", variant, "getJobQueue", ""},
		{"too long", strings.Repeat("A", 1025), "getJobQueue", ""},
		{"padding", c + "==", "getJobQueue", ""},
		// M3 round 3 RPT-02, SEC-02: a keyset value with U+0000 (the
		// cursor is not signed) gets 400 invalid-cursor, not a database
		// error.
		{"NUL in k", EncodeCursor("getJobQueue", "", []string{"1", "a\x00", "3", "4"}), "getJobQueue", ""},
	}
	for _, tc := range bad {
		_, err := DecodeCursor(tc.cur, tc.op, tc.filter, 4)
		e, ok := asAPIError(err)
		if !ok || e.Code != apierr.CodeInvalidCursor || e.Message != "Invalid cursor" {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if _, err := DecodeCursor(c, "getJobQueue", "", 3); err == nil {
		t.Error("a cursor with 4 keys passed for 3")
	}
}

// UT-10, Spec 7.2: the Link URL is relative, keeps all query parameters and
// changes only cursor; x-next-cursor has the cursor.
func TestSetNextPage(t *testing.T) {
	r := httptest.NewRequest("GET", "/api/v1/orgs?limit=100&state=installed&cursor=old", nil)
	h := http.Header{}
	SetNextPage(h, r, "NEW")
	if got := h.Get("Link"); got != `</api/v1/orgs?cursor=NEW&limit=100&state=installed>; rel="next"` {
		t.Fatalf("Link %q", got)
	}
	if h.Get(HeaderNextCursor) != "NEW" {
		t.Fatalf("x-next-cursor %q", h.Get(HeaderNextCursor))
	}
}

// UT-10, Spec 7.2 "Timestamps": RFC 3339 in UTC, suffix Z, milliseconds.
func TestTimeFormat(t *testing.T) {
	loc := time.FixedZone("CET", 3600)
	ts := time.Date(2026, 11, 28, 11, 15, 30, 123456789, loc)
	b, err := json.Marshal(struct {
		T Time  `json:"t"`
		N *Time `json:"n"`
	}{T: Time(ts)})
	if err != nil || string(b) != `{"t":"2026-11-28T10:15:30.123Z","n":null}` {
		t.Fatalf("got %s %v", b, err)
	}
	if FormatTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) != "2026-01-02T03:04:05.000Z" {
		t.Fatal("whole seconds lose the milliseconds")
	}
}

// noDBHandler is a handler without a database: the steps before the
// handler (route, switch, authentication) need none.
func noDBHandler(t *testing.T, cfg *config.Config) http.Handler {
	t.Helper()
	return New(testOptions(nil, cfg))
}

// UT-10, Spec 7.2 "Headers": Plumbline-Version and Plumbline-Request-Id on
// every response, Cache-Control no-store on /api/, /system/ and
// /plumbline/, and Renovate-EE-Version only in ee mode on /api/ and
// /system/.
func TestHeaders(t *testing.T) {
	uuidRe := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	for _, mode := range []string{"strict", "ee"} {
		h := noDBHandler(t, testConfig(mode))
		for _, tc := range []struct {
			method, path string
			status       int
			noStore      bool
			eeHeader     bool
		}{
			{"GET", "/system/v1/status", http.StatusUnauthorized, true, true},
			{"GET", "/api/v1/nothing", http.StatusNotFound, true, true},
			{"GET", "/plumbline/v1/openapi.yaml", http.StatusOK, true, false},
			{"GET", "/plumbline/v1/jobs/x", http.StatusUnauthorized, true, false},
			{"GET", "/metrics", http.StatusOK, false, false}, // Spec 7.2: only /api/ and /system/
			{"DELETE", "/system/v1/sync", http.StatusMethodNotAllowed, true, true},
		} {
			w := do(h, tc.method, tc.path, "", "")
			if w.Code != tc.status {
				t.Fatalf("%s %s %s: status %d, want %d", mode, tc.method, tc.path, w.Code, tc.status)
			}
			hd := w.Header()
			if hd.Get("Plumbline-Version") != testVersion || !uuidRe.MatchString(hd.Get("Plumbline-Request-Id")) {
				t.Fatalf("%s %s: headers %v", mode, tc.path, hd)
			}
			if (hd.Get("Cache-Control") == "no-store") != tc.noStore {
				t.Fatalf("%s %s: Cache-Control %q", mode, tc.path, hd.Get("Cache-Control"))
			}
			wantEE := mode == "ee" && tc.eeHeader
			if (hd.Get("Renovate-EE-Version") == testVersion) != wantEE || (!wantEE && hd.Get("Renovate-EE-Version") != "") {
				t.Fatalf("%s %s: Renovate-EE-Version %q", mode, tc.path, hd.Get("Renovate-EE-Version"))
			}
		}
	}
}

// Spec 7.2: a 401 has no body (OA:L2175-L2176, EE-106); a method that the
// path does not take gets 405 with Allow; an unknown path 404.
func TestRouteAndAuthAnswers(t *testing.T) {
	h := noDBHandler(t, testConfig("strict"))
	for _, a := range []string{"", authBad, "Bearer ", "Bearer abc123", "renovate-api-secret"} {
		w := do(h, "POST", "/system/v1/sync", "", a)
		if w.Code != http.StatusUnauthorized || w.Body.Len() != 0 {
			t.Fatalf("auth %q: %d %q", a, w.Code, w.Body.String())
		}
	}
	w := do(h, "PUT", "/system/v1/jobs/add", "", authBearer)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "POST" {
		t.Fatalf("405: %d %v", w.Code, w.Header())
	}
	b := decode[errBody](t, w)
	if b.Reason != "Method Not Allowed" {
		t.Fatalf("405 body %+v", b)
	}
	w = do(h, "GET", "/system/v1/nothing?x=1", "", authBearer)
	b = decode[errBody](t, w)
	if w.Code != http.StatusNotFound || b.Reason != "Not Found" || b.URL != "http://plumbline.lan.example/system/v1/nothing" {
		t.Fatalf("404: %d %+v", w.Code, b)
	}
}

// Spec 7.1 "API switches": an operation runs only if the master switch and
// the switch of each gate are on; else 404 api-disabled with an
// ErrorResponse, before the authentication (Spec 8.1 order). GET /metrics
// with its switch off gets 404 with text/html. The OpenAPI file needs no
// switch.
func TestAPISwitches(t *testing.T) {
	ops := []struct {
		method, path string
		gate         gate
	}{
		{"POST", "/system/v1/sync", gateSystem},
		{"POST", "/system/v1/jobs/add", gateSystem},
		{"GET", "/system/v1/status", gateSystem},
		{"GET", "/system/v1/tasks/queue", gateSystem},
		{"GET", "/system/v1/jobs/queue", gateSystem},
		{"GET", "/system/v1/jobs/logs/latest", gateSystem},
		{"POST", "/api/v1/repos/a/b/-/jobs/run", gateJobs},
		{"GET", "/plumbline/v1/jobs/fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", gateExtension},
		{"POST", "/plumbline/v1/jobs/fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb/cancel", gateExtension},
		{"GET", "/plumbline/v1/openapi.yaml", gateNone},
		{"GET", "/metrics", gateMetrics},
	}
	switches := []struct {
		name string
		set  func(*config.API)
		open map[gate]bool
	}{
		{"product defaults", func(a *config.API) { *a = config.API{} },
			map[gate]bool{gateNone: true}},
		{"master only", func(a *config.API) { *a = config.API{Enabled: true} },
			map[gate]bool{gateNone: true}},
		{"system without master", func(a *config.API) { *a = config.API{EnableSystem: true, EnableJobs: true, EnableExtension: true} },
			map[gate]bool{gateNone: true}},
		{"master and system", func(a *config.API) { *a = config.API{Enabled: true, EnableSystem: true} },
			map[gate]bool{gateNone: true, gateSystem: true}},
		{"master and jobs", func(a *config.API) { *a = config.API{Enabled: true, EnableJobs: true} },
			map[gate]bool{gateNone: true, gateJobs: true}},
		{"master and extension", func(a *config.API) { *a = config.API{Enabled: true, EnableExtension: true} },
			map[gate]bool{gateNone: true, gateExtension: true}},
		{"metrics only", func(a *config.API) { *a = config.API{EnablePrometheusMetrics: true} },
			map[gate]bool{gateNone: true, gateMetrics: true}},
	}
	for _, sw := range switches {
		cfg := testConfig("strict")
		sw.set(&cfg.API)
		h := noDBHandler(t, cfg)
		for _, op := range ops {
			w := do(h, op.method, op.path, "", "")
			open := sw.open[op.gate]
			switch {
			case open && (op.gate == gateNone || op.gate == gateMetrics):
				if w.Code != http.StatusOK {
					t.Errorf("%s: %s %s: %d", sw.name, op.method, op.path, w.Code)
				}
			case open:
				if w.Code != http.StatusUnauthorized {
					t.Errorf("%s: %s %s: %d, want 401", sw.name, op.method, op.path, w.Code)
				}
			case op.gate == gateMetrics:
				if w.Code != http.StatusNotFound || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
					t.Errorf("%s: /metrics off: %d %q", sw.name, w.Code, w.Header().Get("Content-Type"))
				}
			default:
				wantError(t, w, http.StatusNotFound, "api-disabled")
			}
		}
	}
}

// Spec 7.3.7: GET /metrics returns the Plumbline and the Go runtime metrics
// in the Prometheus text format, without authentication.
func TestMetricsEndpoint(t *testing.T) {
	h := noDBHandler(t, testConfig("strict"))
	do(h, "GET", "/system/v1/status", "", authBad)
	w := do(h, "GET", "/metrics", "", "")
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") ||
		!strings.Contains(body, "go_goroutines") ||
		!strings.Contains(body, `plumbline_http_requests_total{code="401",listener="api",method="GET",role="api",route="/system/v1/status"} 1`) ||
		!strings.Contains(body, `plumbline_auth_requests_total{result="invalid",scheme="server-secret"} 1`) {
		t.Fatalf("metrics: %d\n%s", w.Code, body)
	}
}

// TestMetricsMethodLabel: Spec 10.4.1, the label method has a fixed set; a
// method outside it counts as other, so a client cannot add series.
func TestMetricsMethodLabel(t *testing.T) {
	h := noDBHandler(t, testConfig("strict"))
	do(h, "M123", "/system/v1/status", "", "")
	do(h, "M124", "/no/such/path", "", "")
	body := do(h, "GET", "/metrics", "", "").Body.String()
	if strings.Contains(body, `method="M123"`) || strings.Contains(body, `method="M124"`) {
		t.Fatalf("a series has the method of the client:\n%s", body)
	}
	if !strings.Contains(body, `method="other"`) {
		t.Fatalf("no series with method=\"other\":\n%s", body)
	}
}

// Spec 10.4.7, Spec 10.4.2: a request on the EE-206 HTTPS listener (the
// same handler on a TLS port, Spec 11.8.2) counts with listener="https".
func TestMetricsListenerHTTPS(t *testing.T) {
	h := noDBHandler(t, testConfig("strict"))
	srv := httptest.NewTLSServer(h)
	defer srv.Close()
	rq, err := http.NewRequest("GET", srv.URL+"/system/v1/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	rq.Header.Set("Authorization", authBad)
	resp, err := srv.Client().Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	body := do(h, "GET", "/metrics", "", "").Body.String()
	if resp.StatusCode != http.StatusUnauthorized ||
		!strings.Contains(body, `plumbline_http_requests_total{code="401",listener="https",method="GET",role="api",route="/system/v1/status"} 1`) ||
		strings.Contains(body, `plumbline_http_requests_total{code="401",listener="api"`) {
		t.Fatalf("metrics: %d\n%s", resp.StatusCode, body)
	}
}

// Spec 8.2: a weak line in the secret makes the scheme off; it can never
// authenticate, also if the start checks were skipped.
func TestWeakSecretNeverAuthenticates(t *testing.T) {
	for _, weak := range []string{"abc123", "renovate", "renovate-api-secret", "short-secret"} {
		cfg := testConfig("strict")
		cfg.Secrets.APIServerSecret = config.NewSecret(weak)
		h := noDBHandler(t, cfg)
		if w := do(h, "GET", "/system/v1/status", "", "Bearer "+weak); w.Code != http.StatusUnauthorized {
			t.Fatalf("%q: %d", weak, w.Code)
		}
	}
}

// Spec 7.2 "Errors": a database fault gets 500 with message "internal
// error" and plumblineCode internal; the response never has database or
// driver text.
func TestNoDatabaseTextInResponse(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://secretuser:pw@127.0.0.1:1/secretdb?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for _, mode := range []string{"strict", "ee"} {
		h := New(testOptions(pool, testConfig(mode)))
		for _, tc := range []struct{ method, path, body string }{
			{"GET", "/system/v1/status", ""},
			{"POST", "/system/v1/sync", ""},
			{"POST", "/system/v1/jobs/add", `{"repository":"a/b"}`},
			{"GET", "/system/v1/jobs/queue", ""},
			{"GET", "/system/v1/tasks/queue", ""},
			{"GET", "/system/v1/jobs/logs/fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", ""},
			{"GET", "/plumbline/v1/jobs/fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", ""},
			{"POST", "/plumbline/v1/jobs/fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb/cancel", ""},
		} {
			w := do(h, tc.method, tc.path, tc.body, authBearer)
			b := wantError(t, w, http.StatusInternalServerError, "internal")
			if b.Message != "internal error" || b.Reason != "Internal Server Error" {
				t.Fatalf("%s %s: %+v", mode, tc.path, b)
			}
			for _, leak := range []string{"secretuser", "secretdb", "127.0.0.1", "dial", "connect", "pgx", "SQLSTATE"} {
				if strings.Contains(w.Body.String(), leak) {
					t.Fatalf("%s %s: the body has %q: %s", mode, tc.path, leak, w.Body.String())
				}
			}
		}
	}
}

// Spec 7.1 "HTTP server limits": the values of the role plumbline-api.
func TestServerLimits(t *testing.T) {
	s := NewServer(":8080", http.NotFoundHandler(), nil)
	if s.ReadHeaderTimeout != 10*time.Second || s.ReadTimeout != 60*time.Second || s.WriteTimeout != 0 ||
		s.IdleTimeout != 90*time.Second {
		t.Fatalf("limits %+v", s)
	}
	if ResponseWriteDeadline != 30*time.Second || LogWriteDeadline != 30*time.Second || BodyLimit != 1<<20 {
		t.Fatal("handler limits")
	}
}

// Spec 10.6 rule 3, Spec 9.2 server.requestLogger (EE-101): with the request
// logger on, each request gives exactly one debug line with the method, the
// route template, the status, the duration and the kind of caller; no line
// at level info; no header value, query value or body.
func TestRequestLogger(t *testing.T) {
	for _, tc := range []struct {
		name, method, target, body, authz string
		route, caller                     string
		status                            int
	}{
		{"public", "GET", "/plumbline/v1/openapi.yaml?token=query-secret", "", "", "/plumbline/v1/openapi.yaml", "none", 200},
		{"bad credential", "GET", "/system/v1/status", "", authBad, "/system/v1/status", "none", 401},
		{"server secret", "POST", "/system/v1/jobs/add", "", authBearer, "/system/v1/jobs/add", "server-secret", 400},
		{"no route", "GET", "/system/v1/nothing", "", authBearer, "other", "none", 404},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo} {
				cfg := testConfig("ee")
				cfg.Server.RequestLogger = true
				o := testOptions(nil, cfg)
				var buf strings.Builder
				o.Log = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level}))
				w := do(New(o), tc.method, tc.target, tc.body, tc.authz)
				if w.Code != tc.status {
					t.Fatalf("status %d, want %d", w.Code, tc.status)
				}
				out := strings.TrimSpace(buf.String())
				if level == slog.LevelInfo {
					if out != "" {
						t.Fatalf("lines at level info: %s", out)
					}
					continue
				}
				lines := strings.Split(out, "\n")
				if len(lines) != 1 {
					t.Fatalf("%d lines, want 1: %s", len(lines), out)
				}
				var got map[string]any
				if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
					t.Fatal(err)
				}
				if got["level"] != "DEBUG" || got["method"] != tc.method || got["route"] != tc.route ||
					got["status"] != float64(tc.status) || got["caller"] != tc.caller {
					t.Fatalf("line %v", got)
				}
				if _, ok := got["duration_ms"].(float64); !ok {
					t.Fatalf("no duration_ms: %v", got)
				}
				for _, leak := range []string{testSecret, "query-secret", "nothing"} {
					if strings.Contains(lines[0], leak) {
						t.Fatalf("the line has %q: %s", leak, lines[0])
					}
				}
			}
		})
	}
}
