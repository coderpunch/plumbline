package restapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/queue"
)

const (
	testSecret  = "0123456789abcdef0123456789abcdef-test" // 38 bytes
	testVersion = "0.3.0"
	testDigest  = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	testImage   = "ghcr.io/coderpunch/plumbline-job:45.3.2@" + testDigest
)

// testConfig is the configuration of the role api with every API switch on
// (the coderpunch values of Spec 12.10 plus the metrics switch), in mode.
func testConfig(mode string) *config.Config {
	cfg := config.Defaults()
	cfg.API.Enabled = true
	cfg.API.EnableSystem = true
	cfg.API.EnableJobs = true
	cfg.API.EnableReporting = true
	cfg.API.EnableExtension = true
	cfg.API.EnablePrometheusMetrics = true
	// Spec 7.1: the Packages switch of the M5 package operations (Spec 7.7).
	cfg.API.BetaPackagesEnabled = true
	cfg.API.CompatMode = mode
	cfg.Secrets.APIServerSecret = config.NewSecret(testSecret)
	cfg.Pools = []config.Pool{
		{Name: "canary", Image: "ghcr.io/coderpunch/plumbline-job:45.4.0@sha256:" + strings.Repeat("f", 64)},
		{Name: "default", Image: testImage},
	}
	return cfg
}

// testOptions are the options of a handler on pool with cfg.
func testOptions(pool *pgxpool.Pool, cfg *config.Config) Options {
	reg := prometheus.NewRegistry()
	common, err := metrics.NewCommon(reg, metrics.Info{Role: "api", Version: testVersion})
	if err != nil {
		panic(err)
	}
	api, err := metrics.NewAPI(reg, metrics.APISets{})
	if err != nil {
		panic(err)
	}
	o := Options{
		Pool: pool, Config: cfg, Version: testVersion, Revision: "0123abc",
		Metrics: &Metrics{Common: common, API: api, Gatherer: reg},
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if pool != nil {
		o.Queue = queue.New(pool, nil)
		o.Tasks = queue.NewTasks(pool, nil)
		stores, err := logstore.NewStores(cfg.LogStore, pool)
		if err != nil {
			panic(err)
		}
		o.Logs = logstore.NewReader(pool, stores, cfg.Retention.JobLogDays)
	}
	return o
}

// env is one scratch database (as plumbline_api) and the handlers of both
// compatibility modes.
type env struct {
	*logstoretest.Env
	strict, ee http.Handler
	boot       time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{Env: logstoretest.New(t), boot: time.Now().Add(-time.Hour)}
	for _, m := range []struct {
		mode string
		h    *http.Handler
	}{{"strict", &e.strict}, {"ee", &e.ee}} {
		o := testOptions(e.API, testConfig(m.mode))
		o.BootTime = e.boot
		*m.h = New(o)
	}
	return e
}

// handlers returns the handlers of both modes by name.
func (e *env) handlers() map[string]http.Handler {
	return map[string]http.Handler{"strict": e.strict, "ee": e.ee}
}

// authBearer and authPlain are the two header forms of the secret (Spec 8.2).
const (
	authBearer = "Bearer " + testSecret
	authPlain  = testSecret
	authBad    = "Bearer 0123456789abcdef0123456789abcdef-nope"
)

// do sends one request to h.
func do(h http.Handler, method, target, body, authz string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r := httptest.NewRequest(method, target, rd)
	r.Host = "plumbline.lan.example"
	if authz != "" {
		r.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(context.Background()))
	return w
}

// errBody decodes an ErrorResponse with the extension field.
type errBody struct {
	Reason        string `json:"reason"`
	Message       string `json:"message"`
	URL           string `json:"url"`
	PlumblineCode string `json:"plumblineCode"`
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return v
}

// wantError checks status, the ErrorResponse fields and the machine code.
func wantError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) errBody {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d; body %s", w.Code, status, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type %q", ct)
	}
	b := decode[errBody](t, w)
	if b.PlumblineCode != code || b.Message == "" || !strings.HasPrefix(b.URL, "http://plumbline.lan.example/") {
		t.Fatalf("error body %+v, want code %q", b, code)
	}
	if strings.Contains(b.URL, "?") {
		t.Fatalf("url has the query: %s", b.URL)
	}
	return b
}
