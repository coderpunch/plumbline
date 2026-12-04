package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/store"
)

var testSecret = []byte("0123456789abcdef0123456789abcdef-test")

func sign(body []byte) string {
	mac := hmac.New(sha256.New, testSecret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// The test headers. The package uses only the platform contract; the
// GitHub verifier has its own tests in internal/platform/github.
const (
	headerSignature = "X-Test-Signature"
	headerEvent     = "X-Test-Event"
	headerDelivery  = "X-Test-Delivery"
)

// testVerifier is a WebhookVerifier and DeliveryPeeker over the test
// headers: the HMAC-SHA256 of the body with testSecret, then the headers. It
// returns the platform errors, as each adapter wraps them (Spec 4.5.1).
type testVerifier struct{}

func (testVerifier) Peek(h http.Header) platform.Delivery {
	return platform.Delivery{ID: h.Get(headerDelivery), Event: h.Get(headerEvent)}
}

func (v testVerifier) Verify(h http.Header, body []byte) (platform.Delivery, error) {
	if !hmac.Equal([]byte(h.Get(headerSignature)), []byte(sign(body))) {
		return platform.Delivery{}, fmt.Errorf("test: %w", platform.ErrBadSignature)
	}
	d := v.Peek(h)
	if d.ID == "" || d.Event == "" {
		return platform.Delivery{}, fmt.Errorf("test: %w", platform.ErrMissingHeader)
	}
	return d, nil
}

type env struct {
	url     string
	admin   *pgx.Conn
	handler http.Handler
	metrics *metrics.Webhook
}

// newEnv returns the intake on a migrated scratch database. The handler
// logs in as plumbline_webhook, so a missing grant fails the test.
func newEnv(t *testing.T) *env {
	t.Helper()
	u := dbtest.New(t)
	pool := rolePool(t, u, dbtest.RoleWebhook)
	m, err := metrics.NewWebhook(prometheus.NewRegistry(), []string{"github"}, MetricEvents)
	if err != nil {
		t.Fatal(err)
	}
	v := testVerifier{}
	h, err := New(Options{Verifier: v, DB: pool, Platform: "github", Deliveries: m.Deliveries})
	if err != nil {
		t.Fatal(err)
	}
	health := NewHealth(pool, store.RequiredSchemaAPI, nil)
	health.SetStarted()
	return &env{url: u, admin: dbtest.Conn(t, u), handler: Mux(h, health), metrics: m}
}

func rolePool(t *testing.T, u, role string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dbtest.URLAs(t, u, role))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

type delivery struct {
	id, event, signature string
	body                 []byte
	noSignature          bool
}

func (e *env) post(t *testing.T, d delivery) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(d.body))
	if d.id != "" {
		req.Header.Set(headerDelivery, d.id)
	}
	if d.event != "" {
		req.Header.Set(headerEvent, d.event)
	}
	switch {
	case d.signature != "":
		req.Header.Set(headerSignature, d.signature)
	case !d.noSignature:
		req.Header.Set(headerSignature, sign(d.body))
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

type inboxRow struct {
	platform, event string
	action          *string
	body            []byte
	attempts        int
	processed       bool
}

func (e *env) row(t *testing.T, id string) *inboxRow {
	t.Helper()
	var r inboxRow
	err := e.admin.QueryRow(context.Background(),
		`SELECT platform, event, action, body, attempts, processed_at IS NOT NULL
		   FROM plumbline.webhook_inbox WHERE delivery_id = $1`, id).
		Scan(&r.platform, &r.event, &r.action, &r.body, &r.attempts, &r.processed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return &r
}

func (e *env) rows(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.admin.QueryRow(context.Background(), `SELECT count(*) FROM plumbline.webhook_inbox`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestIntake covers the steps of Spec 4.5.1 (FR-HOOK-002, ADR-029): 202 and
// one row with the exact bytes, 202 for a repeated delivery ID, 401 for a
// bad signature, 413 above 25 MiB, 400 for an absent header. Each refusal
// writes no row. The counter of Spec 10.4.3 counts each request.
func TestIntake(t *testing.T) {
	e := newEnv(t)
	push := []byte(`{"action":null,"ref":"refs/heads/main","repository":{"id":1}}`)
	// The boundary bodies come from the spec value, not from MaxBodyBytes,
	// so that a wrong constant or a reader without the constant fails.
	const specCap = 25 << 20 // 25 MiB, Spec 4.5.1 step 1

	cases := []struct {
		name       string
		d          delivery
		wantStatus int
		wantResult string
		wantRow    bool
	}{
		{"good delivery", delivery{id: "guid-1", event: "push", body: push}, 202, ResultAccepted, true},
		{"repeated delivery ID", delivery{id: "guid-1", event: "push", body: []byte(`{"other":true}`)}, 202, ResultDuplicate, true},
		{"bad signature", delivery{id: "guid-2", event: "push", body: push, signature: "sha256=" + strings.Repeat("0", 64)}, 401, ResultBadSignature, false},
		{"absent signature", delivery{id: "guid-3", event: "push", body: push, noSignature: true}, 401, ResultBadSignature, false},
		{"sha1 signature", delivery{id: "guid-4", event: "push", body: push, signature: "sha1=abcdef"}, 401, ResultBadSignature, false},
		{"absent event header", delivery{id: "guid-5", body: push}, 400, ResultBadRequest, false},
		{"absent delivery header", delivery{event: "push", body: push}, 400, ResultBadRequest, false},
		{"delivery header above 128 characters", delivery{id: strings.Repeat("a", 129), event: "push", body: push}, 400, ResultBadRequest, false},
		{"body above 25 MiB", delivery{id: "guid-6", event: "push", body: bytes.Repeat([]byte("a"), specCap+1)}, 413, ResultTooLarge, false},
		// ADR-029: the role does not parse the body; a NUL byte and the JSON
		// escape \u0000 are stored as they came (a jsonb column refuses \u0000).
		{"body with a NUL byte", delivery{id: "guid-7", event: "issues", body: []byte("{\"a\":\"x\x00y\"}")}, 202, ResultAccepted, true},
		{`body with \u0000`, delivery{id: "guid-8", event: "issues", body: []byte(`{"title":"a\u0000b"}`)}, 202, ResultAccepted, true},
		{"body that is not JSON", delivery{id: "guid-9", event: "push", body: []byte("not json")}, 202, ResultAccepted, true},
		{"unknown event", delivery{id: "guid-10", event: "fancy_new_event", body: []byte(`{}`)}, 202, ResultAccepted, true},
		{"body of exactly 25 MiB", delivery{id: "guid-11", event: "push", body: bytes.Repeat([]byte(" "), specCap)}, 202, ResultAccepted, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ev := eventLabel(c.d.event)
			before := counterValue(t, e.metrics.Deliveries.WithLabelValues("github", ev, c.wantResult))
			rec := e.post(t, c.d)
			if rec.Code != c.wantStatus {
				t.Fatalf("status %d, want %d (body %q)", rec.Code, c.wantStatus, rec.Body.String())
			}
			if got := counterValue(t, e.metrics.Deliveries.WithLabelValues("github", ev, c.wantResult)); got != before+1 {
				t.Errorf("deliveries{%s,%s} = %v, want %v", ev, c.wantResult, got, before+1)
			}
			if c.wantStatus == 202 && strings.TrimSpace(rec.Body.String()) != "{}" {
				t.Errorf("202 body %q, want {}", rec.Body.String())
			}
			if c.d.id == "" || len(c.d.id) > 128 {
				return
			}
			r := e.row(t, c.d.id)
			if (r != nil) != c.wantRow {
				t.Fatalf("row present %v, want %v", r != nil, c.wantRow)
			}
		})
	}

	// The exact bytes of the first delivery; the duplicate changed nothing.
	r := e.row(t, "guid-1")
	if !bytes.Equal(r.body, push) || r.event != "push" || r.platform != "github" || r.action != nil || r.attempts != 0 || r.processed {
		t.Errorf("row guid-1 = %+v, want the first body, event push, platform github, action NULL, open", r)
	}
	for id, want := range map[string][]byte{"guid-7": []byte("{\"a\":\"x\x00y\"}"), "guid-8": []byte(`{"title":"a\u0000b"}`)} {
		if got := e.row(t, id).body; !bytes.Equal(got, want) {
			t.Errorf("row %s body %q, want %q", id, got, want)
		}
	}
	if n := e.rows(t); n != 6 {
		t.Errorf("%d inbox rows, want 6", n)
	}
	if got := counterValue(t, e.metrics.Deliveries.WithLabelValues("github", EventOther, ResultAccepted)); got != 1 {
		t.Errorf("unknown event counted %v times as other, want 1", got)
	}
}

// TestIntakeNotify: the insert sends NOTIFY plumbline_inbox in its
// transaction (Spec 4.5.1 step 4, I-06).
func TestIntakeNotify(t *testing.T) {
	e := newEnv(t)
	listener := dbtest.Conn(t, e.url)
	ctx := context.Background()
	if _, err := listener.Exec(ctx, "LISTEN plumbline_inbox"); err != nil {
		t.Fatal(err)
	}
	if rec := e.post(t, delivery{id: "n-1", event: "ping", body: []byte(`{}`)}); rec.Code != 202 {
		t.Fatalf("status %d", rec.Code)
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	n, err := listener.WaitForNotification(wctx)
	if err != nil {
		t.Fatalf("no notification: %v", err)
	}
	if n.Channel != "plumbline_inbox" || n.Payload != "" {
		t.Errorf("notification %q %q", n.Channel, n.Payload)
	}
}

// TestWebhookRoleGrants: the role plumbline_webhook can run the insert of
// Spec 4.5.1 step 4 and nothing else (Spec 4.5.1, NFR-SEC-005, ADR-013).
func TestWebhookRoleGrants(t *testing.T) {
	u := dbtest.New(t)
	conn := dbtest.ConnAs(t, u, dbtest.RoleWebhook)
	ctx := context.Background()

	tag, err := conn.Exec(ctx, insertSQL, "g-1", "github", "push", []byte(`{}`))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("insert: %v %v", tag, err)
	}
	tag, err = conn.Exec(ctx, insertSQL, "g-1", "github", "push", []byte(`{}`))
	if err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("repeated insert: %v %v, want INSERT 0 0", tag, err)
	}
	if _, err := conn.Exec(ctx, notifySQL); err != nil {
		t.Fatalf("notify: %v", err)
	}
	var id string
	if err := conn.QueryRow(ctx, `SELECT delivery_id FROM plumbline.webhook_inbox`).Scan(&id); err != nil {
		t.Fatalf("select delivery_id: %v", err)
	}
	if _, err := store.ReadSchemaState(ctx, conn); err != nil {
		t.Fatalf("schema state: %v", err)
	}

	denied := []string{
		`SELECT body FROM plumbline.webhook_inbox`,
		`SELECT event FROM plumbline.webhook_inbox`,
		`SELECT * FROM plumbline.webhook_inbox`,
		`UPDATE plumbline.webhook_inbox SET attempts = 1`,
		`DELETE FROM plumbline.webhook_inbox WHERE delivery_id = 'g-1'`,
		`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body, action) VALUES ('g-2', 'push', '\x7b7d', 'opened')`,
		`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body, received_at) VALUES ('g-3', 'push', '\x7b7d', now())`,
		`SELECT 1 FROM plumbline.repo`,
		`SELECT 1 FROM plumbline.platform`,
		`SELECT 1 FROM plumbline.job`,
		`INSERT INTO plumbline.task (executor, type, action, reason) VALUES ('api', 'internal', 'purge', 'webhook')`,
	}
	for _, sql := range denied {
		_, err := conn.Exec(ctx, sql)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("%s: err %v, want insufficient_privilege", sql, err)
		}
	}
}

// fakeDB fails each call; it serves the tests without a database.
type fakeDB struct{ err error }

func (f fakeDB) Begin(context.Context) (pgx.Tx, error) { return nil, f.err }
func (f fakeDB) Ping(context.Context) error            { return f.err }
func (f fakeDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return errRow{f.err}
}

type errRow struct{ err error }

func (r errRow) Scan(...any) error { return r.err }

// TestIntakeInsertFails: a failed insert gets 503 without the database
// error text (Spec 4.5.1 step 6, Spec 2.8.3).
func TestIntakeInsertFails(t *testing.T) {
	v := testVerifier{}
	m, _ := metrics.NewWebhook(prometheus.NewRegistry(), []string{"github"}, MetricEvents)
	secretText := "password authentication failed for user plumbline_webhook at db.internal"
	h, err := New(Options{Verifier: v, DB: fakeDB{errors.New(secretText)}, Platform: "github", Deliveries: m.Deliveries})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{handler: Mux(h, nil)}
	rec := e.post(t, delivery{id: "x", event: "push", body: []byte(`{}`)})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "password") || strings.Contains(rec.Body.String(), "db.internal") {
		t.Errorf("answer leaks the database error: %q", rec.Body.String())
	}
	if got := counterValue(t, m.Deliveries.WithLabelValues("github", "push", ResultUnavailable)); got != 1 {
		t.Errorf("unavailable counted %v, want 1", got)
	}
}

// TestHealth covers the probes of Spec 7.10 (U-44): /livez never touches the
// database; /readyz and /health need the start-up, a ping and the schema.
func TestHealth(t *testing.T) {
	get := func(h *Health, path string) (int, string) {
		mux := http.NewServeMux()
		h.Register(mux, true)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Errorf("%s: content type %q", path, ct)
		}
		return rec.Code, rec.Body.String()
	}
	down := NewHealth(fakeDB{errors.New("connection refused to 10.0.0.1")}, store.RequiredSchemaAPI, nil)

	if code, body := get(down, "/livez"); code != 200 || body != BodyOK {
		t.Errorf("/livez with the database down: %d %q, want 200 ok", code, body)
	}
	for _, path := range []string{"/readyz", "/health"} {
		if code, body := get(down, path); code != 503 || body != BodyNotReady {
			t.Errorf("%s before the start-up: %d %q", path, code, body)
		}
	}
	down.SetStarted()
	for _, path := range []string{"/readyz", "/health"} {
		if code, body := get(down, path); code != 503 || body != BodyDatabaseUnavailable {
			t.Errorf("%s with the database down: %d %q", path, code, body)
		}
	}

	t.Run("database", func(t *testing.T) {
		empty := NewHealth(rolePool(t, dbtest.NewEmpty(t), dbtest.RoleWebhook), store.RequiredSchemaAPI, nil)
		empty.SetStarted()
		if code, body := get(empty, "/readyz"); code != 503 || body != BodySchemaBehind {
			t.Errorf("/readyz on an empty database: %d %q, want 503 schema behind", code, body)
		}
		ok := NewHealth(rolePool(t, dbtest.New(t), dbtest.RoleWebhook), store.RequiredSchemaAPI, nil)
		ok.SetStarted()
		for _, path := range []string{"/readyz", "/health"} {
			if code, body := get(ok, path); code != 200 || body != BodyReady {
				t.Errorf("%s: %d %q, want 200 ready", path, code, body)
			}
		}
	})
}

// TestMuxRoutes: port 8080 serves POST /webhook only for this path; the
// metrics listener serves /livez and /readyz without /health (Spec 7.1).
func TestMuxRoutes(t *testing.T) {
	v := testVerifier{}
	h, _ := New(Options{Verifier: v, DB: fakeDB{errors.New("down")}, Platform: "github"})
	mux := Mux(h, NewHealth(fakeDB{errors.New("down")}, 1, nil))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/webhook", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /webhook: %d, want 405", rec.Code)
	}

	metricsMux := http.NewServeMux()
	NewHealth(fakeDB{errors.New("down")}, 1, nil).Register(metricsMux, false)
	rec = httptest.NewRecorder()
	metricsMux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("/health on the metrics listener: %d, want 404", rec.Code)
	}
}

// TestNewServerTimeouts: the listener limits of plumbline-webhook (Spec 7.1).
func TestNewServerTimeouts(t *testing.T) {
	s := NewServer(":8080", http.NotFoundHandler(), nil)
	got := []time.Duration{s.ReadHeaderTimeout, s.ReadTimeout, s.WriteTimeout, s.IdleTimeout}
	want := []time.Duration{10 * time.Second, 60 * time.Second, 30 * time.Second, 90 * time.Second}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("timeouts %v, want %v", got, want)
			break
		}
	}
}

// TestNewRequiresParts: the handler has no default verifier, so no request
// passes without a signature check (FR-HOOK-003).
func TestNewRequiresParts(t *testing.T) {
	if _, err := New(Options{DB: fakeDB{}, Platform: "github"}); err == nil {
		t.Error("New without a verifier: no error")
	}
}

// counterValue reads one counter series.
func counterValue(t *testing.T, c prometheus.Counter) float64 {
	t.Helper()
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

// errVerifier returns err from Verify and has no Peek.
type errVerifier struct{ err error }

func (v errVerifier) Verify(http.Header, []byte) (platform.Delivery, error) {
	return platform.Delivery{}, v.err
}

// TestIntakeVerifierErrors: the intake maps only the platform errors
// (Spec 4.5.1 steps 2 and 3): a wrapped platform.ErrMissingHeader gets 400,
// platform.ErrBadSignature and every other error get 401 (fail closed). A
// verifier without DeliveryPeeker gives the event label other.
func TestIntakeVerifierErrors(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantResult string
	}{
		{"missing header", fmt.Errorf("x: %w", platform.ErrMissingHeader), 400, ResultBadRequest},
		{"bad signature", fmt.Errorf("x: %w", platform.ErrBadSignature), 401, ResultBadSignature},
		{"other error", errors.New("x: broken"), 401, ResultBadSignature},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, _ := metrics.NewWebhook(prometheus.NewRegistry(), []string{"github"}, MetricEvents)
			h, err := New(Options{Verifier: errVerifier{c.err}, DB: fakeDB{errors.New("down")}, Platform: "github", Deliveries: m.Deliveries})
			if err != nil {
				t.Fatal(err)
			}
			e := &env{handler: Mux(h, nil)}
			rec := e.post(t, delivery{id: "x", event: "push", body: []byte(`{}`)})
			if rec.Code != c.wantStatus {
				t.Fatalf("status %d, want %d", rec.Code, c.wantStatus)
			}
			if got := counterValue(t, m.Deliveries.WithLabelValues("github", EventOther, c.wantResult)); got != 1 {
				t.Errorf("deliveries{other,%s} = %v, want 1", c.wantResult, got)
			}
		})
	}
}
