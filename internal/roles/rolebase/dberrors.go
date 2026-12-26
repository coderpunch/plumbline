package rolebase

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// dbErrorTracer counts the database errors of the pool of a role in
// plumbline_db_errors_total{kind} (Spec 10.4.2: "Database errors (connect,
// query, serialization)"). It is the pgx tracer of each pool connection, so
// every work path counts: the queue claims and finalizes, the inbox worker,
// the job API, the tasks runner, App Sync and the gauge reads.
//
// Design choice: one error counts once. A statement counts at its end
// (TraceQueryEnd, which also covers an error of its implicit prepare), a
// batch once at its end with its first error (also when pgx traces the end
// twice), a COPY at its end, and a dial
// at the end of the connect. pgx also calls Prepare inside Query, so an
// explicit prepare is not traced on its own.
type dbErrorTracer struct {
	errors *prometheus.CounterVec // kind
}

func newDBErrorTracer(errors *prometheus.CounterVec) *dbErrorTracer {
	return &dbErrorTracer{errors: errors}
}

var (
	_ pgx.QueryTracer    = (*dbErrorTracer)(nil)
	_ pgx.BatchTracer    = (*dbErrorTracer)(nil)
	_ pgx.CopyFromTracer = (*dbErrorTracer)(nil)
	_ pgx.ConnectTracer  = (*dbErrorTracer)(nil)
)

func (t *dbErrorTracer) count(ctx context.Context, err error) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return // the caller gave up; not a database error
	}
	if kind := dbErrorKind(err); kind != "" {
		t.errors.WithLabelValues(kind).Inc()
	}
}

func (t *dbErrorTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (t *dbErrorTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if pkgindex.CanceledOnPurpose(ctx, d.Err) {
		return // a page of usages that ends early (Spec 7.7 "Pagination"), not a database error
	}
	t.count(ctx, d.Err)
}

// batchEnded marks a batch whose end is traced: pgx can call TraceBatchEnd
// twice for a batch with an early error (in SendBatch and in Close).
type batchEnded struct{}

func (t *dbErrorTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, batchEnded{}, new(atomic.Bool))
}

func (t *dbErrorTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (t *dbErrorTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceBatchEndData) {
	if ended, ok := ctx.Value(batchEnded{}).(*atomic.Bool); ok && ended.Swap(true) {
		return
	}
	t.count(ctx, d.Err)
}

func (t *dbErrorTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return ctx
}

func (t *dbErrorTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceCopyFromEndData) {
	t.count(ctx, d.Err)
}

func (t *dbErrorTracer) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	return ctx
}

func (t *dbErrorTracer) TraceConnectEnd(ctx context.Context, d pgx.TraceConnectEndData) {
	if d.Err != nil && !errors.Is(ctx.Err(), context.Canceled) && !errors.Is(d.Err, context.Canceled) {
		t.errors.WithLabelValues("connect").Inc()
	}
}

// dbErrorKind classifies one error of a statement, or returns "" for an
// error that is not counted.
//
// Design choice: SQLSTATE 40001 (serialization_failure) and 40P01
// (deadlock_detected) are serialization; class 08 (connection exception),
// 57P01 to 57P03 (shutdown, cannot connect now) and a network error without
// a server answer are connect; every other error is query, also a
// statement that ran past the deadline of its caller (a database that does
// not answer). Not counted: a cancelled context (the caller gave up, for
// example at the stop), pgx.ErrNoRows, and class 23 (integrity
// constraint), which the queue uses as a normal outcome (the unique indexes
// job_one_pending and task_dedup, Spec 3.3).
func dbErrorKind(err error) string {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "query" // checked before net.Error, which it implements
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch c := pgErr.Code; {
		case c == "40001" || c == "40P01":
			return "serialization"
		case strings.HasPrefix(c, "23"):
			return ""
		case strings.HasPrefix(c, "08") || c == "57P01" || c == "57P02" || c == "57P03":
			return "connect"
		}
		return "query"
	}
	var netErr net.Error
	var connectErr *pgconn.ConnectError
	if errors.As(err, &netErr) || errors.As(err, &connectErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "connect"
	}
	return "query"
}
