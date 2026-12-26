package queue_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/queue"
)

// stmtTracer records the SQL text of each statement that a connection sends:
// Exec, Query and QueryRow, each query of a batch, and each COPY.
type stmtTracer struct {
	mu  sync.Mutex
	sql []string
}

func (s *stmtTracer) add(sql string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sql = append(s.sql, sql)
}

func (s *stmtTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	s.add(d.SQL)
	return ctx
}

func (*stmtTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*stmtTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *stmtTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, d pgx.TraceBatchQueryData) {
	s.add(d.SQL)
}

func (*stmtTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *stmtTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceCopyFromStartData) context.Context {
	s.add("COPY " + d.TableName.Sanitize())
	return ctx
}

func (*stmtTracer) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

// take returns the number of the recorded statements and of those that
// name event_outbox, and clears the record.
func (s *stmtTracer) take() (all, outbox int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.sql {
		if strings.Contains(q, "event_outbox") {
			outbox++
		}
	}
	all = len(s.sql)
	s.sql = nil
	return all, outbox
}

// tracedPool returns a pool of one connection that logs in as role, with
// the tracer tr.
func tracedPool(t *testing.T, url, role string, tr *stmtTracer) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dbtest.URLAs(t, url, role))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = tr
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// TestHistoryEventsBatched: Spec 7.9, job.finished: the role that writes the
// job_history rows of Spec 3.3.9 writes one event for each moved row, in
// the transaction of the history insert. A move of n rows writes its events
// with one INSERT for each queue.HistoryEventBatch rows, not one for each
// row: the purge of many rows takes a constant number of statements, as
// without an outbox, and stays inside WriteTimeout (review finding
// history-outbox-per-row).
func TestHistoryEventsBatched(t *testing.T) {
	s := setupEvents(t)
	tr := &stmtTracer{}
	aq := queue.New(tracedPool(t, s.URL, dbtest.RoleAPI, tr), nil).WithOutbox(events.NewOutbox(typedSinks))

	// pending adds n disabled repositories named acme/<prefix><i> with one
	// pending job each. The rows are fixtures: the enqueue would write n
	// job.queued events.
	pending := func(prefix string, n int) {
		t.Helper()
		s.Exec(`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name, enabled, disabled_reason)
SELECT $1, 'repo:acme/' || $2::text || g, 'acme/' || $2::text || g, $2::text || g, false, 'filter'
  FROM generate_series(1, $3::int) AS g`, s.org, prefix, n)
		s.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority)
SELECT gen_random_uuid(), r.id, 'schedule-cold', 1
  FROM plumbline.repo r
 WHERE r.name LIKE $1::text || '%'`, prefix)
	}
	purge := func(want int) (all, outbox int) {
		t.Helper()
		tr.take()
		start := time.Now()
		n, err := aq.PurgePending(ctx, "user:admin")
		if err != nil || n != want {
			t.Fatalf("PurgePending = %d, %v; want %d", n, err, want)
		}
		all, outbox = tr.take()
		t.Logf("purge of %d rows: %d statements, %d of them into event_outbox, %s", n, all, outbox, time.Since(start))
		return all, outbox
	}

	pending("one", 1)
	one, outbox := purge(1)
	if outbox != 1 {
		t.Fatalf("purge of one row: %d statements into event_outbox, want 1", outbox)
	}
	n := 2*queue.HistoryEventBatch + 7
	pending("many", n)
	batches := (n + queue.HistoryEventBatch - 1) / queue.HistoryEventBatch
	if all, outbox := purge(n); outbox != batches || all != one-1+batches {
		t.Errorf("purge of %d rows: %d statements, %d of them into event_outbox; want %d into event_outbox (one for each %d rows) and %d in all",
			n, all, outbox, batches, queue.HistoryEventBatch, one-1+batches)
	}

	// Each history row has its job.finished event in the row layout of the
	// outbox (Design choice: M5 Q-43), and there is no other event.
	var total, match int64
	s.Scan(`SELECT (SELECT count(*) FROM plumbline.event_outbox),
       (SELECT count(*)
          FROM plumbline.job_history h
          JOIN plumbline.repo r ON r.id = h.repo_id
          JOIN plumbline.event_outbox e ON e.payload->>'jobId' = h.id::text
         WHERE e.type = 'job.finished' AND e.schema_version = 1 AND e.event_key = r.full_name
           AND e.pending_sinks = '{log,kafka}'
           AND e.payload = jsonb_build_object('org', 'acme', 'repository', r.full_name, 'jobId', h.id::text,
                 'data', '{"status":"purged","plumblineOutcome":"purged","reason":"schedule-cold","durationMs":null,"repositoryStatus":"unknown"}'::jsonb))`,
		nil, &total, &match)
	if total != int64(n+1) || match != int64(n+1) {
		t.Errorf("%d event rows, %d of them the job.finished event of a history row; want %d of %d", total, match, n+1, n+1)
	}
}

// TestHistoryEventEnvelope: the job.finished event of a history insert has
// the row that events.Outbox.WriteForRepo writes for the same event (Spec
// 7.9 row layout; Design choice: M5 Q-43): type, schema_version,
// event_key, payload and pending_sinks are equal. A repository row that
// does not exist writes no row and fails with events.ErrNoRow, as in
// WriteForRepo.
func TestHistoryEventEnvelope(t *testing.T) {
	s := setupEvents(t)
	repo := s.repo("a")
	id := uuid.New()
	dur := int64(192034)
	for _, d := range []events.JobFinished{
		{Status: "purged", PlumblineOutcome: "purged", Reason: "main-commit", RepositoryStatus: "unknown"},
		{Status: "cli-error", PlumblineOutcome: "kernel-out-of-memory", Reason: "web-ui", DurationMs: &dur,
			RepositoryStatus: "resource-limit"},
	} {
		s.Exec(`DELETE FROM plumbline.event_outbox`)
		if err := queue.TxCall(ctx, s.api, time.Minute, func(ctx context.Context, tx pgx.Tx) error {
			if err := s.aq.Outbox().WriteForRepo(ctx, tx, events.TypeJobFinished, repo, &id, d); err != nil {
				return err
			}
			return s.aq.WriteFinishedEvent(ctx, tx, repo, id, d)
		}); err != nil {
			t.Fatal(err)
		}
		var rows, distinct int64
		s.Scan(`SELECT count(*), count(DISTINCT (type, schema_version, event_key, payload, pending_sinks))
  FROM plumbline.event_outbox`, nil, &rows, &distinct)
		if rows != 2 || distinct != 1 {
			t.Errorf("data %+v: %d rows, %d distinct rows; want 2 equal rows", d, rows, distinct)
		}
	}

	s.Exec(`DELETE FROM plumbline.event_outbox`)
	err := queue.TxCall(ctx, s.api, time.Minute, func(ctx context.Context, tx pgx.Tx) error {
		return s.aq.WriteFinishedEvent(ctx, tx, repo+1000, id, events.JobFinished{Status: "purged"})
	})
	if !errors.Is(err, events.ErrNoRow) {
		t.Errorf("event of a repository that does not exist: %v, want events.ErrNoRow", err)
	}
	if n := s.Int(`SELECT count(*) FROM plumbline.event_outbox`); n != 0 {
		t.Errorf("%d event rows after the failed write, want 0", n)
	}
}
