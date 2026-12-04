package rolebase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/store"
)

// TestDBErrorKind: Spec 10.4.2 plumbline_db_errors_total{kind}: "Database
// errors (connect, query, serialization)". SQLSTATE 40001 and 40P01 are
// serialization, a connection failure is connect, another server error is
// query; a statement past its deadline is query. A cancelled context, no
// rows and an integrity outcome that the code handles are not counted.
func TestDBErrorKind(t *testing.T) {
	pg := func(code string) error { return fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: code}) }
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"serialization_failure", pg("40001"), "serialization"},
		{"deadlock_detected", pg("40P01"), "serialization"},
		{"syntax error", pg("42601"), "query"},
		{"lock timeout", pg("55P03"), "query"},
		{"undefined table", pg("42P01"), "query"},
		{"connection exception", pg("08006"), "connect"},
		{"admin shutdown", pg("57P01"), "connect"},
		{"cannot connect now", pg("57P03"), "connect"},
		{"unique violation", pg("23505"), ""},
		{"no rows", pgx.ErrNoRows, ""},
		{"cancelled", fmt.Errorf("x: %w", context.Canceled), ""},
		{"deadline", fmt.Errorf("x: %w", context.DeadlineExceeded), "query"},
		{"network", &net.OpError{Op: "read", Err: errors.New("connection reset")}, "connect"},
		{"unexpected EOF", fmt.Errorf("x: %w", io.ErrUnexpectedEOF), "connect"},
		{"client error", errors.New("can't scan into dest[0]"), "query"},
		{"nil", nil, ""},
	} {
		if got := dbErrorKind(c.err); got != c.want {
			t.Errorf("%s: kind %q, want %q", c.name, got, c.want)
		}
	}
}

// TestDBErrorTracer: every database error of the pool counts once, not only
// the pool open and the schema read (Spec 10.4.2): a query error, a
// serialization failure, a batch with a failed statement, and a failed
// connect. A cancelled query does not count.
func TestDBErrorTracer(t *testing.T) {
	u := dbtest.BaseURL(t)
	vec := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "plumbline_db_errors_total"}, []string{"kind"})
	tr := newDBErrorTracer(vec)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool, err := store.Open(store.WithTracer(ctx, tr), store.Options{ConnString: u, MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	count := func(kind string) float64 {
		var m dto.Metric
		if err := vec.WithLabelValues(kind).Write(&m); err != nil {
			t.Fatal(err)
		}
		return m.GetCounter().GetValue()
	}
	want := func(step string, connect, query, serialization float64) {
		t.Helper()
		if c, q, s := count("connect"), count("query"), count("serialization"); c != connect || q != query || s != serialization {
			t.Errorf("%s: connect %v, query %v, serialization %v; want %v, %v, %v", step, c, q, s, connect, query, serialization)
		}
	}
	want("open", 0, 0, 0)
	if _, err := pool.Exec(ctx, "SELEC 1"); err == nil {
		t.Fatal("bad SQL passed")
	}
	want("syntax error", 0, 1, 0)
	var n int
	if err := pool.QueryRow(ctx, "SELECT * FROM no_such_table_x").Scan(&n); err == nil {
		t.Fatal("query of a missing table passed")
	}
	want("missing table", 0, 2, 0)
	for _, code := range []string{"40001", "40P01"} {
		if _, err := pool.Exec(ctx, "DO $$ BEGIN RAISE EXCEPTION 'probe' USING ERRCODE = '"+code+"'; END $$"); err == nil {
			t.Fatal("raise passed")
		}
	}
	want("serialization", 0, 2, 2)
	b := &pgx.Batch{}
	b.Queue("SELECT 1")
	b.Queue("SELEC 2")
	b.Queue("SELECT 3")
	if err := pool.SendBatch(ctx, b).Close(); err == nil {
		t.Fatal("bad batch passed")
	}
	want("batch", 0, 3, 2)
	if err := pool.QueryRow(ctx, "SELECT 1 WHERE false").Scan(&n); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("no rows: %v", err)
	}
	cctx, ccancel := context.WithCancel(ctx)
	go func() { time.Sleep(100 * time.Millisecond); ccancel() }()
	if _, err := pool.Exec(cctx, "SELECT pg_sleep(5)"); err == nil {
		t.Fatal("cancelled query passed")
	}
	want("no rows and cancel", 0, 3, 2)
	// A failed dial: a port with no server (Spec 3.1.1 start retry).
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if _, err := store.Open(store.WithTracer(ctx, tr), store.Options{
		ConnString: fmt.Sprintf("postgres://x:y@127.0.0.1:%d/x?sslmode=disable&connect_timeout=2", port), MaxConns: 1, StartRetry: time.Millisecond,
	}); err == nil {
		t.Fatal("open of a closed port passed")
	}
	if c := count("connect"); c < 1 {
		t.Errorf("failed connect: connect %v, want 1 or more", c)
	}
}

// TestOpenPoolCountsConnect: Process.OpenPool gives the tracer to the pool
// of Deps.OpenPool, so each failed connect of the start retry counts in
// plumbline_db_errors_total{kind="connect"} of the role (Spec 10.4.2,
// Spec 3.1.1). No database is needed: the port has no server.
func TestOpenPoolCountsConnect(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cfg := config.Defaults()
	cfg.Process.Role = config.RoleWebhook
	d := &Deps{Config: cfg, Log: slog.New(slog.DiscardHandler), OpenPool: func(ctx context.Context) (*pgxpool.Pool, error) {
		return store.Open(ctx, store.Options{
			ConnString: fmt.Sprintf("postgres://x:y@127.0.0.1:%d/x?sslmode=disable&connect_timeout=2", port), MaxConns: 1, StartRetry: time.Millisecond,
		})
	}}
	p, err := Start(d, config.RoleWebhook, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := p.OpenPool(context.Background()); err == nil {
		t.Fatal("open of a closed port passed")
	}
	var m dto.Metric
	if err := p.Common.DBErrors.WithLabelValues("connect").Write(&m); err != nil {
		t.Fatal(err)
	}
	if got := m.GetCounter().GetValue(); got < 1 {
		t.Errorf("connect errors %v, want 1 or more", got)
	}
}
