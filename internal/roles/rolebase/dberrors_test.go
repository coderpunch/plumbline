package rolebase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/pkgindex"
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

// purposeTracer is the error tracer of a role that also counts the
// statements that ended on purpose.
type purposeTracer struct {
	*dbErrorTracer
	purposeful atomic.Int64
}

func (p *purposeTracer) TraceQueryEnd(ctx context.Context, c *pgx.Conn, d pgx.TraceQueryEndData) {
	if pkgindex.CanceledOnPurpose(ctx, d.Err) {
		p.purposeful.Add(1)
	}
	p.dbErrorTracer.TraceQueryEnd(ctx, c, d)
}

// TestDBErrorTracerCutPage: a page of searchUsages that MaxPageBytes cuts
// ends its statement with a cancel request (Spec 7.7 "Pagination"). This end
// is no database error: plumbline_db_errors_total{kind="query"} stays the
// same (Spec 10.4.2). A statement that the server cancels for another
// reason, here statement_timeout, still counts as query.
func TestDBErrorTracerCutPage(t *testing.T) {
	db := dbtest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	// 40 usages, each with 250 update targets of 4096 bytes: 40 MiB of rows,
	// and a page of 7 usages. The rest is still under way at the cut.
	if _, err := dbtest.Conn(t, db).Exec(ctx, `
SET search_path TO plumbline;
INSERT INTO tenant (id) VALUES ('default');
INSERT INTO org (tenant_id, platform_key, name, installation_id) VALUES ('default', '1', 'acme', 10);
INSERT INTO repo (org_id, platform_key, full_name, name, state)
SELECT id, '11', 'acme/alpha', 'alpha', 'installed' FROM org WHERE name = 'acme';
WITH u AS (
  INSERT INTO package_usage (repo_id, job_id, base_branch, package_file, manager, dep_type, package_name, datasource, registry_url)
  SELECT r.id, gen_random_uuid(), 'main', 'package.json', 'npm', '', 'p' || i, 'npm', '__unknown__'
    FROM generate_series(1, 40) i, repo r WHERE r.full_name = 'acme/alpha'
  RETURNING id)
INSERT INTO package_update_target (usage_id, ordinal, to_value, branch_name, branch_state, indexed_at)
SELECT u.id, t, repeat('v', 4096), 'renovate/t', 'unknown', now() FROM u, generate_series(0, 249) t`); err != nil {
		t.Fatal(err)
	}
	vec := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "plumbline_db_errors_total"}, []string{"kind"})
	tr := &purposeTracer{dbErrorTracer: newDBErrorTracer(vec)}
	pool, err := store.Open(store.WithTracer(ctx, tr), store.Options{ConnString: dbtest.URLAs(t, db, dbtest.RoleAPI), MaxConns: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	query := func() float64 {
		var m dto.Metric
		if err := vec.WithLabelValues("query").Write(&m); err != nil {
			t.Fatal(err)
		}
		return m.GetCounter().GetValue()
	}
	var orgID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM plumbline.org WHERE name = 'acme'`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	scope := pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: orgID}
	var after *pkgindex.UsageKey
	for i := range 2 {
		page, err := pkgindex.New().SearchUsages(ctx, pool, scope, pkgindex.UsageFilter{}, after, pkgindex.MaxFirst, true)
		if err != nil || len(page.Items) != 7 || !page.HasNext {
			t.Fatalf("page %d: %d usages, HasNext %v, %v", i+1, len(page.Items), page.HasNext, err)
		}
		last := page.Items[len(page.Items)-1]
		after = &pkgindex.UsageKey{FullName: last.Repository, ID: last.ID}
	}
	if p := tr.purposeful.Load(); p != 2 {
		t.Fatalf("%d statements ended on purpose, want 2 (one for each cut page)", p)
	}
	if q := query(); q != 0 {
		t.Errorf("query errors after 2 cut pages: %v, want 0", q)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SET LOCAL statement_timeout = '100ms'"); err != nil {
		t.Fatal(err)
	}
	var pe *pgconn.PgError
	if _, err := tx.Exec(ctx, "SELECT pg_sleep(5)"); !errors.As(err, &pe) || pe.Code != "57014" {
		t.Fatalf("statement_timeout: %v, want SQLSTATE 57014", err)
	}
	if q := query(); q != 1 {
		t.Errorf("query errors after a statement_timeout: %v, want 1", q)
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
