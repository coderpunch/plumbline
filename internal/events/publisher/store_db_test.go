package publisher

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/leader"
)

// pgEnv is a migrated scratch database with one organization, two
// repositories, a pending job (repository one) and a finished job
// (repository two), and the pool of the role api.
type pgEnv struct {
	admin   *pgx.Conn
	pool    *pgxpool.Pool
	store   *PGStore
	fence   leader.Fence
	jobLive uuid.UUID
	jobDone uuid.UUID
	repoOne int64
}

const fixture = `
SET search_path TO plumbline;
INSERT INTO tenant (id) VALUES ('default');
INSERT INTO org (tenant_id, platform_key, name, installation_id) VALUES ('default', '1', 'acme', 10);
INSERT INTO repo (org_id, platform_key, full_name, name) SELECT id, '11', 'acme/one', 'one' FROM org;
INSERT INTO repo (org_id, platform_key, full_name, name) SELECT id, '12', 'acme/two', 'two' FROM org;
`

func newPG(t *testing.T) *pgEnv {
	t.Helper()
	ctx := context.Background()
	db := dbtest.New(t)
	e := &pgEnv{admin: dbtest.Conn(t, db), jobLive: uuid.New(), jobDone: uuid.New()}
	if _, err := e.admin.Exec(ctx, fixture); err != nil {
		t.Fatal(err)
	}
	if err := e.admin.QueryRow(ctx, `SELECT id FROM plumbline.repo WHERE full_name = 'acme/one'`).Scan(&e.repoOne); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority) VALUES ($1, $2, 'hourly', 10)`, e.jobLive, e.repoOne)
	e.exec(t, `INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, attempts, outcome, termination)
SELECT $1, id, 'hourly', 10, now(), 1, 'success', 'success' FROM plumbline.repo WHERE full_name = 'acme/two'`, e.jobDone)
	pool, err := pgxpool.New(ctx, dbtest.URLAs(t, db, dbtest.RoleAPI))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	e.pool = pool
	e.store = &PGStore{Pool: pool}
	tk, err := leader.NewStore(pool).Take(ctx, leader.LeaseEvents, "api-0/0123456789abcdef", time.Minute)
	if err != nil || tk == nil {
		t.Fatalf("take: %v %v", tk, err)
	}
	e.fence = tk.Fence
	return e
}

func (e *pgEnv) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.admin.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// outbox writes n typed rows for the sinks with the writer of package events.
func (e *pgEnv) outbox(t *testing.T, n int, sinks ...string) {
	t.Helper()
	o := events.NewOutbox(config.Events{Sinks: sinks, Typed: true})
	for i := 0; i < n; i++ {
		if err := o.WriteForRepo(context.Background(), e.pool, events.TypeJobQueued, e.repoOne, &e.jobLive,
			events.JobQueued{Reason: "hourly", Priority: 10, Change: events.ChangeInserted}); err != nil {
			t.Fatal(err)
		}
	}
}

func (e *pgEnv) pending(t *testing.T) map[int64][]string {
	t.Helper()
	rows, err := e.admin.Query(context.Background(), `SELECT id, pending_sinks FROM plumbline.event_outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var s []string
		if err := rows.Scan(&id, &s); err != nil {
			t.Fatal(err)
		}
		out[id] = s
	}
	return out
}

// bounds reads the bounds of the cleanup now, as a replica that starts
// after the rows and chunks of the test does.
func (e *pgEnv) bounds(t *testing.T) Bounds {
	t.Helper()
	b, err := e.store.Bounds(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ids(rows []Row) []int64 {
	out := make([]int64, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

// Spec 7.9 "Publisher" (the SELECT and the UPDATE, as the role api): the
// read returns the rows of one sink by id with the envelope of the row
// layout; the ack removes only that sink, so the loop of the other sink
// still reads the rows (two loops).
func TestPGTypedReadAck(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	e.outbox(t, 3, "log", "http")
	rows, err := e.store.ReadTyped(ctx, "log", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID >= rows[1].ID {
		t.Fatalf("rows %v", ids(rows))
	}
	ev := rows[0].Event
	if ev.Org != "acme" || ev.Repository != "acme/one" || ev.JobID != e.jobLive.String() || ev.Key != "acme/one" || ev.Type != events.TypeJobQueued {
		t.Errorf("event %+v", ev)
	}
	if err := e.store.AckTyped(ctx, e.fence, "log", ids(rows)); err != nil {
		t.Fatal(err)
	}
	p := e.pending(t)
	if fmt.Sprint(p[rows[0].ID]) != "[http]" {
		t.Errorf("pending after ack %v", p)
	}
	left, _ := e.store.ReadTyped(ctx, "log", 500)
	httpRows, _ := e.store.ReadTyped(ctx, "http", 500)
	if len(left) != 1 || len(httpRows) != 3 {
		t.Errorf("log left %d, http %d", len(left), len(httpRows))
	}
	var attempts int
	var lastErr *string
	_ = e.admin.QueryRow(ctx, `SELECT attempts, last_error FROM plumbline.event_outbox WHERE id = $1`, rows[0].ID).Scan(&attempts, &lastErr)
	if attempts != 1 || lastErr != nil {
		t.Errorf("attempts %d last_error %v", attempts, lastErr)
	}
}

// Spec 7.9 "Failure records" and "Poison items": a failed call adds 1 to
// attempts and sets last_attempt_at and last_error (the code); a poison
// row loses the sink.
func TestPGFailAndDrop(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	e.outbox(t, 2, "http", "kafka")
	rows, _ := e.store.ReadTyped(ctx, "http", 10)
	if err := e.store.FailTyped(ctx, e.fence, "http", ids(rows), "503"); err != nil {
		t.Fatal(err)
	}
	n, err := e.store.DropTyped(ctx, e.fence, "kafka", ids(rows)[:1], "message_too_large")
	if err != nil || n != 1 {
		t.Fatalf("drop %d %v", n, err)
	}
	var attempts int
	var lastErr string
	var at *time.Time
	_ = e.admin.QueryRow(ctx, `SELECT attempts, last_error, last_attempt_at FROM plumbline.event_outbox WHERE id = $1`, rows[0].ID).Scan(&attempts, &lastErr, &at)
	if attempts != 2 || lastErr != "message_too_large" || at == nil {
		t.Errorf("attempts %d last_error %q at %v", attempts, lastErr, at)
	}
	if p := e.pending(t); fmt.Sprint(p[rows[0].ID]) != "[http]" || fmt.Sprint(p[rows[1].ID]) != "[http kafka]" {
		t.Errorf("pending %v", p)
	}
	if n, _ := e.store.DropTyped(ctx, e.fence, "kafka", ids(rows)[:1], "x"); n != 0 {
		t.Errorf("a second drop counts again: %d", n)
	}
}

// Spec 7.9 "Publisher" (the UPDATE after an accepted call): the ack of a
// row that failed before clears last_error, adds 1 to attempts, sets
// last_attempt_at and removes the sink.
func TestPGAckClearsLastError(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	e.outbox(t, 2, "http", "log")
	rows, _ := e.store.ReadTyped(ctx, "http", 10)
	if err := e.store.FailTyped(ctx, e.fence, "http", ids(rows), "503"); err != nil {
		t.Fatal(err)
	}
	if err := e.store.AckTyped(ctx, e.fence, "http", ids(rows)); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids(rows) {
		var attempts int
		var lastErr *string
		var at *time.Time
		var sinks []string
		if err := e.admin.QueryRow(ctx, `SELECT attempts, last_error, last_attempt_at, pending_sinks FROM plumbline.event_outbox WHERE id = $1`, id).
			Scan(&attempts, &lastErr, &at, &sinks); err != nil {
			t.Fatal(err)
		}
		if attempts != 2 || lastErr != nil || at == nil || fmt.Sprint(sinks) != "[log]" {
			t.Errorf("row %d: attempts %d last_error %v last_attempt_at %v pending %v", id, attempts, lastErr, at, sinks)
		}
	}
}

// failAfterFence is a Fencer that runs fn behind the real fence and then
// fails, as a failed COMMIT does: the transaction rolls back.
type failAfterFence struct{ inner leader.Fencer }

var errCommit = errors.New("injected commit failure")

func (f failAfterFence) WithFence(ctx context.Context, fe leader.Fence, fn func(pgx.Tx) error) error {
	return f.inner.WithFence(ctx, fe, func(tx pgx.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		return errCommit
	})
}

// Spec 7.9 "Configuration changes" and Spec 10.4 (each item counts one
// time in plumbline_events_dropped_total), M5 review
// cleanup-counts-before-commit: a cleanup batch that rolls back counts
// nothing; the next cleanup removes and counts the rows one time.
func TestPGCleanupRollbackCountsNothing(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	e.outbox(t, 3, "log", "http")
	bad := &PGStore{Pool: e.pool, Fencer: failAfterFence{inner: leader.PoolFencer{Pool: e.pool}}}
	b := e.bounds(t)
	d, err := bad.Cleanup(ctx, e.fence, b, []string{"log"}, true)
	if !errors.Is(err, errCommit) {
		t.Fatalf("cleanup error %v", err)
	}
	if n := sum(d.Typed); n != 0 || d.Raw != 0 {
		t.Errorf("a rolled-back batch counts %v raw %d", d.Typed, d.Raw)
	}
	for id, sinks := range e.pending(t) {
		if fmt.Sprint(sinks) != "[log http]" {
			t.Errorf("row %d changed by a rolled-back batch: %v", id, sinks)
		}
	}
	d, err = e.store.Cleanup(ctx, e.fence, b, []string{"log"}, true)
	if err != nil || fmt.Sprint(d.Typed) != "map[http:3]" {
		t.Errorf("the next cleanup: %v %v", d.Typed, err)
	}
}

// Spec 3.4.7, Spec 3.4.3: each write of the publisher runs behind the
// fence of the lease events; a fence of an old epoch or of another holder
// gets leader.ErrNotLeader and writes nothing.
func TestPGFence(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	e.outbox(t, 1, "log")
	rows, _ := e.store.ReadTyped(ctx, "log", 10)
	for _, f := range []leader.Fence{
		{Lease: leader.LeaseEvents, Holder: e.fence.Holder, Epoch: e.fence.Epoch - 1},
		{Lease: leader.LeaseEvents, Holder: "api-1/0123456789abcdef", Epoch: e.fence.Epoch},
	} {
		if err := e.store.AckTyped(ctx, f, "log", ids(rows)); !isNotLeader(err) {
			t.Errorf("ack with %+v: %v", f, err)
		}
		if _, err := e.store.AckRaw(ctx, f, []int64{1}); !isNotLeader(err) {
			t.Errorf("raw ack with %+v: %v", f, err)
		}
		if _, err := e.store.Cleanup(ctx, f, e.bounds(t), nil, false); !isNotLeader(err) {
			t.Errorf("cleanup with %+v: %v", f, err)
		}
	}
	if p := e.pending(t); fmt.Sprint(p[rows[0].ID]) != "[log]" {
		t.Errorf("a failed fence wrote: %v", p)
	}
}

// Spec 7.9 "Publisher" step 1 (ordered by id; the order is not strict only
// for a late commit), M5 review publisher-skip-locked-order: the read takes
// no row lock, so a row that the read or the ack of the loop of another
// sink holds is still read in id order; a row that commits late (lower id
// than a sent row) is still sent, because pending_sinks names the sink.
func TestPGReadNotSkippedAndLateCommit(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	// The late row: its id is taken first, its commit comes last.
	begin := func() pgx.Tx {
		tx, err := e.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) }) // before the pool closes
		return tx
	}
	late := begin()
	o := events.NewOutbox(config.Events{Sinks: []string{"log", "kafka"}, Typed: true})
	if err := o.WriteForRepo(ctx, late, events.TypeJobQueued, e.repoOne, nil, events.JobQueued{}); err != nil {
		t.Fatal(err)
	}
	e.outbox(t, 3, "log", "kafka")
	committed, err := e.store.ReadTyped(ctx, "log", 500)
	if err != nil || len(committed) != 3 {
		t.Fatalf("rows %v: %v", ids(committed), err)
	}
	// The ack of the sink log holds the rows (FOR NO KEY UPDATE) in an open
	// transaction, as the fenced ack of the log loop does.
	acker := begin()
	if _, err := acker.Exec(ctx, ackTypedSQL, "log", ids(committed)[:2]); err != nil {
		t.Fatal(err)
	}
	// A read with FOR UPDATE of the loop of the sink log holds the third row.
	reader := begin()
	if _, err := reader.Exec(ctx, `SELECT id FROM plumbline.event_outbox WHERE id = $1 FOR UPDATE`, committed[2].ID); err != nil {
		t.Fatal(err)
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	rows, err := e.store.ReadTyped(rctx, "kafka", 500)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(ids(rows)) != fmt.Sprint(ids(committed)) {
		t.Fatalf("kafka read %v while the other loop holds the rows, want %v from the lowest id", ids(rows), ids(committed))
	}
	_ = acker.Rollback(ctx)
	_ = reader.Rollback(ctx)
	if err := e.store.AckTyped(ctx, e.fence, "kafka", ids(rows)); err != nil {
		t.Fatal(err)
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rest, _ := e.store.ReadTyped(ctx, "kafka", 500)
	if len(rest) != 1 || rest[0].ID >= rows[0].ID {
		t.Errorf("after the late commit %v (sent %v)", ids(rest), ids(rows))
	}
}

// Spec 3.2 (event_outbox_open), Spec 7.9 "Publisher" and "Pacing" (a read
// each 1 s for each sink), Spec 3.6 (7 days of delivered rows), M5 review
// publisher-partial-index: the read of a sink uses the partial index of the
// open rows, not a walk over the delivered rows.
func TestPGReadUsesOpenIndex(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	e.exec(t, `INSERT INTO plumbline.event_outbox (type, schema_version, event_key, payload, pending_sinks)
SELECT 'job.queued', 1, 'acme/one', '{}', '{}' FROM generate_series(1, 50000)`)
	e.exec(t, `INSERT INTO plumbline.event_outbox (type, schema_version, event_key, payload, pending_sinks)
SELECT 'job.queued', 1, 'acme/one', '{}', '{http}' FROM generate_series(1, 20)`)
	e.exec(t, `ANALYZE plumbline.event_outbox`)
	for _, plan := range []string{"auto", "force_custom_plan", "force_generic_plan"} {
		tx, err := e.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = "+plan); err != nil {
			t.Fatal(err)
		}
		var out string
		if err := tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+readTypedSQL, "http", DefaultTypedBatch).Scan(&out); err != nil {
			t.Fatal(err)
		}
		_ = tx.Rollback(ctx)
		if !strings.Contains(out, `"Index Name": "event_outbox_open"`) {
			t.Errorf("plan_cache_mode %s: the read does not use event_outbox_open:\n%s", plan, out)
		}
	}
	rows, err := e.store.ReadTyped(ctx, "http", DefaultTypedBatch)
	if err != nil || len(rows) != 20 {
		t.Fatalf("rows %d: %v", len(rows), err)
	}
}

func zframe(t *testing.T, s string) []byte {
	t.Helper()
	enc, _ := zstd.NewWriter(nil)
	defer enc.Close()
	return enc.EncodeAll([]byte(s), nil)
}

func (e *pgEnv) chunk(t *testing.T, job uuid.UUID, seq int, data []byte, age time.Duration) int64 {
	t.Helper()
	var id int64
	if err := e.admin.QueryRow(context.Background(), `INSERT INTO plumbline.job_log_chunk
  (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time, raw_pending)
VALUES ($1, 1, $2, $3, 10, 1, now() - $4::interval, now() - $4::interval, true) RETURNING chunk_id`,
		job, seq, data, fmt.Sprintf("%d seconds", int(age.Seconds()))).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// Spec 7.9 "Raw batches" and "Raw drops", Spec 3.6.2: the raw read returns
// the chunks with raw_pending by chunk_id, with the organization and the
// repository of the job (job, else job_history), and marks the chunks
// older than 7 days; the ack clears raw_pending behind the fence and counts
// each chunk one time.
func TestPGRaw(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	a := e.chunk(t, e.jobLive, 0, zframe(t, `{"level":30}`+"\n"), time.Minute)
	b := e.chunk(t, e.jobDone, 0, zframe(t, `{"level":30}`+"\n"), 8*24*time.Hour)
	c := e.chunk(t, uuid.New(), 0, zframe(t, `{"level":30}`+"\n"), time.Minute) // no job row
	got, err := e.store.ReadRaw(ctx, 2, DefaultRawMaxAge)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != a || got[1].ID != b {
		t.Fatalf("chunks %+v", got)
	}
	if got[0].Org != "acme" || got[0].Repository != "acme/one" || got[0].Expired {
		t.Errorf("live chunk %+v", got[0])
	}
	if got[1].Repository != "acme/two" || !got[1].Expired {
		t.Errorf("finished job chunk %+v", got[1])
	}
	all, _ := e.store.ReadRaw(ctx, 100, DefaultRawMaxAge)
	if len(all) != 3 || all[2].ID != c || all[2].Org != "" {
		t.Errorf("all %+v", all)
	}
	n, err := e.store.AckRaw(ctx, e.fence, []int64{a, b})
	if err != nil || n != 2 {
		t.Fatalf("ack %d %v", n, err)
	}
	if n, _ := e.store.AckRaw(ctx, e.fence, []int64{a, b}); n != 0 {
		t.Errorf("a second ack counts again: %d", n)
	}
	left, _ := e.store.ReadRaw(ctx, 100, DefaultRawMaxAge)
	if len(left) != 1 || left[0].ID != c {
		t.Errorf("left %+v", left)
	}
}

// Spec 7.9 "Raw batches", Spec 10.2.3 (ADR-039; M5 review m5s4
// raw-batch-oom): a read ends with the chunk that reaches 8 MiB of stored
// data, because a chunk can hold one line of 1 MiB that does not compress.
// The next read starts after the acknowledged chunks.
func TestPGRawReadBytes(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	data := make([]byte, 1<<20) // random bytes: 1 MiB of stored data
	for i := range data {
		data[i] = byte(rand.Uint32())
	}
	var ids []int64
	for i := range 10 {
		ids = append(ids, e.chunk(t, e.jobLive, i, data, time.Minute))
	}
	for _, want := range [][]int64{ids[:8], ids[8:]} {
		got, err := e.store.ReadRaw(ctx, DefaultRawBatch, DefaultRawMaxAge)
		if err != nil {
			t.Fatal(err)
		}
		var read []int64
		for _, c := range got {
			read = append(read, c.ID)
		}
		if !slices.Equal(read, want) {
			t.Fatalf("chunks %v, want %v", read, want)
		}
		if _, err := e.store.AckRaw(ctx, e.fence, read); err != nil {
			t.Fatal(err)
		}
	}
}

// FR-EVT-004 (the backlog keeps 7 days), Spec 7.9 "Raw drops" (a chunk
// older than 7 days is skipped), Spec 3.6: the bound is exactly 7 days,
// in the constant and in the SQL of the read.
func TestPGRawSevenDayBound(t *testing.T) {
	if DefaultRawMaxAge != 7*24*time.Hour {
		t.Errorf("DefaultRawMaxAge = %v, want 7 days", DefaultRawMaxAge)
	}
	e := newPG(t)
	ctx := context.Background()
	young := e.chunk(t, e.jobLive, 0, zframe(t, `{"level":30}`+"\n"), 7*24*time.Hour-time.Hour)
	old := e.chunk(t, e.jobLive, 1, zframe(t, `{"level":30}`+"\n"), 7*24*time.Hour+time.Hour)
	for _, maxAge := range []time.Duration{DefaultRawMaxAge, 7 * 24 * time.Hour} {
		got, err := e.store.ReadRaw(ctx, 100, maxAge)
		if err != nil || len(got) != 2 {
			t.Fatalf("chunks %+v: %v", got, err)
		}
		for _, c := range got {
			if want := c.ID == old; c.Expired != want {
				t.Errorf("max age %v: chunk %d (young %d, old %d) expired %v, want %v", maxAge, c.ID, young, old, c.Expired, want)
			}
		}
	}
}

// Spec 7.9 "Configuration changes", Spec 3.4.7 (M5 Q-56, C-12): the
// cleanup removes the sinks that are not configured from pending_sinks
// (and keeps the others in order), counts the removed entries by sink, and
// clears raw_pending when the raw stream is off.
func TestPGCleanup(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	e.outbox(t, 3, "log", "http", "kafka")
	e.outbox(t, 2, "http")
	e.outbox(t, 1, "log")
	e.chunk(t, e.jobLive, 0, zframe(t, "{}\n"), time.Minute)
	e.chunk(t, e.jobLive, 1, zframe(t, "{}\n"), time.Minute)
	b := e.bounds(t)
	d, err := e.store.Cleanup(ctx, e.fence, b, []string{"log", "kafka"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(d.Typed) != "map[http:5]" || d.Raw != 0 {
		t.Errorf("dropped %+v", d)
	}
	p := e.pending(t)
	var lists []string
	for _, id := range slices.Sorted(maps.Keys(p)) {
		lists = append(lists, fmt.Sprint(p[id]))
	}
	if fmt.Sprint(lists) != "[[log kafka] [log kafka] [log kafka] [] [] [log]]" {
		t.Errorf("pending %v", lists)
	}
	// sinks [] with the raw stream off: everything goes.
	d, err = e.store.Cleanup(ctx, e.fence, b, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(d.Typed) != "map[kafka:3 log:4]" || d.Raw != 2 {
		t.Errorf("dropped %+v", d)
	}
	var open, raw int
	_ = e.admin.QueryRow(ctx, `SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`).Scan(&open)
	_ = e.admin.QueryRow(ctx, `SELECT count(*) FROM plumbline.job_log_chunk WHERE raw_pending`).Scan(&raw)
	if open != 0 || raw != 0 {
		t.Errorf("open %d raw %d", open, raw)
	}
}

// Spec 7.9 "Configuration changes", Spec 3.4.7 (M5 review m5s3
// events-cleanup-rollout): the cleanup changes only the rows with created_at
// before Bounds.Start and the chunks up to Bounds.Chunk; the zero bounds
// change nothing; Bounds reads the clock of the database and the highest
// chunk_id.
func TestPGCleanupBounds(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	e.outbox(t, 2, "log", "http")
	first := e.chunk(t, e.jobLive, 0, zframe(t, "{}\n"), time.Minute)
	b := e.bounds(t)
	var dbNow time.Time
	_ = e.admin.QueryRow(ctx, `SELECT now()`).Scan(&dbNow)
	if b.Chunk != first || b.Start.IsZero() || b.Start.After(dbNow) {
		t.Fatalf("bounds %+v, want chunk %d and a start of the database clock before %v", b, first, dbNow)
	}
	e.outbox(t, 3, "log", "http")
	later := e.chunk(t, e.jobLive, 1, zframe(t, "{}\n"), time.Minute)
	// The zero value changes nothing; each bound limits only its table.
	if d, err := e.store.Cleanup(ctx, e.fence, Bounds{}, nil, false); err != nil || len(d.Typed) != 0 || d.Raw != 0 {
		t.Errorf("the zero bounds changed items: %+v %v", d, err)
	}
	if d, err := e.store.Cleanup(ctx, e.fence, Bounds{Chunk: b.Chunk}, nil, true); err != nil || len(d.Typed) != 0 {
		t.Errorf("a zero start removed sinks: %+v %v", d, err)
	}
	if d, err := e.store.Cleanup(ctx, e.fence, Bounds{Start: b.Start}, []string{"log", "http"}, false); err != nil || d.Raw != 0 {
		t.Errorf("a zero chunk bound cleared raw_pending: %+v %v", d, err)
	}
	d, err := e.store.Cleanup(ctx, e.fence, b, []string{"log"}, false)
	if err != nil || fmt.Sprint(d.Typed) != "map[http:2]" || d.Raw != 1 {
		t.Errorf("cleanup inside the bounds: %+v %v, want http 2 and raw 1", d, err)
	}
	p := e.pending(t)
	var lists []string
	for _, id := range slices.Sorted(maps.Keys(p)) {
		lists = append(lists, fmt.Sprint(p[id]))
	}
	if fmt.Sprint(lists) != "[[log] [log] [log http] [log http] [log http]]" {
		t.Errorf("pending %v: the rows after the start must keep http", lists)
	}
	var raw []int64
	rows, err := e.admin.Query(ctx, `SELECT chunk_id FROM plumbline.job_log_chunk WHERE raw_pending ORDER BY chunk_id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		raw = append(raw, id)
	}
	if !slices.Equal(raw, []int64{later}) {
		t.Errorf("chunks with raw_pending %v, want only the chunk after the start %d", raw, later)
	}
}

// boundsSignal is the Store of a publisher; it sends the bounds that Run
// read.
type boundsSignal struct {
	*PGStore
	read chan Bounds
}

func (b boundsSignal) Bounds(ctx context.Context) (Bounds, error) {
	got, err := b.PGStore.Bounds(ctx)
	if err == nil {
		b.read <- got
	}
	return got, err
}

// Spec 7.9 "Configuration changes", Spec 3.4.7, FR-EVT-002 (M5 review m5s3
// events-cleanup-rollout): during a rollout, a replica that still runs the
// old configuration takes the lease after writers of the new configuration
// (the sink kafka added, with the raw stream) wrote rows and chunks. The
// cleanup of its take removes kafka and clears raw_pending only in the
// items that existed when the old replica started, and counts only those;
// the rows and chunks of the new writers keep kafka and raw_pending. The
// old configuration has the sink http (loops), or no sink (cleanup only).
func TestPGOldConfigurationTakeKeepsNewItems(t *testing.T) {
	for _, c := range []struct {
		name  string
		sinks []string
		// The pending lists of the 2 rows before and the 3 rows after the
		// start of the old replica, and its dropped counts.
		before, after string
		dropped       map[string]float64
	}{
		{name: "old sinks [http]", sinks: []string{"http"}, before: "[]", after: "[kafka]",
			dropped: map[string]float64{"typed/kafka": 2, "typed/http": 0, "raw/kafka": 1}},
		{name: "old sinks []", sinks: []string{}, before: "[]", after: "[http kafka]",
			dropped: map[string]float64{"typed/kafka": 2, "typed/http": 2, "raw/kafka": 1}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newPG(t)
			ctx := context.Background()
			// Before the start of the old replica: items of a configuration
			// with kafka and the raw stream.
			e.outbox(t, 2, "http", "kafka")
			oldChunk := e.chunk(t, e.jobLive, 0, zframe(t, "{}\n"), time.Minute)
			// A replica of the new configuration holds the lease (e.fence).
			var sinks []events.Sink
			var httpSink *recordSink
			for _, n := range c.sinks {
				httpSink = &recordSink{name: n}
				sinks = append(sinks, httpSink)
			}
			m := newMetrics(t, c.sinks, false)
			st := boundsSignal{PGStore: e.store, read: make(chan Bounds, 1)}
			p, err := New(Options{Store: st, Lease: leader.NewStore(e.pool), Holder: "api-old/0123456789abcdef",
				Timings: leader.Timings{TTL: 2 * time.Second, RenewEvery: 200 * time.Millisecond, TakeEvery: 50 * time.Millisecond, LockTimeout: time.Second},
				Sinks:   sinks, Events: config.Events{Sinks: c.sinks, Typed: true}, Metrics: m, Idle: 20 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- p.Run(runCtx) }()
			select {
			case <-st.read:
			case <-time.After(10 * time.Second):
				t.Fatal("the old replica did not read its bounds")
			}
			// After the start of the old replica: the writers of the new
			// configuration.
			e.outbox(t, 3, "http", "kafka")
			newChunk := e.chunk(t, e.jobLive, 1, zframe(t, "{}\n"), time.Minute)
			// The replica of the new configuration stops; the old replica
			// takes the lease.
			if err := leader.NewStore(e.pool).Release(ctx, e.fence); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(15 * time.Second)
			if httpSink != nil {
				// The loops start after the cleanup of the take. The stop
				// waits for the fenced writes after the sends too: a stop
				// between a send and its write leaves http pending (U-25).
				acked := func() bool {
					for _, sinks := range e.pending(t) {
						if slices.Contains(sinks, "http") {
							return false
						}
					}
					return true
				}
				for n, _ := httpSink.count(); n < 5 || !acked(); n, _ = httpSink.count() {
					if time.Now().After(deadline) {
						t.Fatalf("the old replica sent %d of 5 rows to http, acknowledged: %v", n, acked())
					}
					time.Sleep(20 * time.Millisecond)
				}
				cancel()
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Until(deadline)):
				t.Fatal("Run did not return")
			}
			pend := e.pending(t)
			var lists []string
			for _, id := range slices.Sorted(maps.Keys(pend)) {
				lists = append(lists, fmt.Sprint(pend[id]))
			}
			want := []string{c.before, c.before, c.after, c.after, c.after}
			if !slices.Equal(lists, want) {
				t.Errorf("pending %v, want %v: the old replica must keep the sinks of the rows written after its start", lists, want)
			}
			for id, wantRaw := range map[int64]bool{oldChunk: false, newChunk: true} {
				var raw bool
				_ = e.admin.QueryRow(ctx, `SELECT raw_pending FROM plumbline.job_log_chunk WHERE chunk_id = $1`, id).Scan(&raw)
				if raw != wantRaw {
					t.Errorf("chunk %d (before %d, after %d): raw_pending %v, want %v", id, oldChunk, newChunk, raw, wantRaw)
				}
			}
			for k, v := range c.dropped {
				stream, sink, _ := strings.Cut(k, "/")
				if got := testutil.ToFloat64(m.EventsDropped.WithLabelValues(stream, sink)); got != v {
					t.Errorf("dropped{%s} = %v, want %v (only the items before the start)", k, got, v)
				}
			}
		})
	}
}

// recordSink is a sink that keeps the events it got.
type recordSink struct {
	name string
	mu   sync.Mutex
	got  []events.TypedEvent
	raw  []events.RawLine
}

func (r *recordSink) Name() string { return r.name }
func (r *recordSink) PublishTyped(_ context.Context, evs []events.TypedEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, evs...)
	return nil
}
func (r *recordSink) PublishRaw(_ context.Context, l []events.RawLine) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.raw = append(r.raw, l...)
	return nil
}
func (r *recordSink) Close(context.Context) error { return nil }
func (r *recordSink) count() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.got), len(r.raw)
}

// Spec 7.9 "Publisher", Spec 3.4.7: the whole publisher on the database,
// under the lease events of two replicas: only the holder sends, the rows
// and chunks are delivered, and after the stop the lease is free.
func TestPGPublisherRun(t *testing.T) {
	e := newPG(t)
	ctx := context.Background()
	if err := leader.NewStore(e.pool).Release(ctx, e.fence); err != nil {
		t.Fatal(err)
	}
	e.outbox(t, 3, "log", "kafka")
	e.chunk(t, e.jobLive, 0, zframe(t, `{"level":30,"msg":"a"}`+"\n"+`{"level":10}`+"\n"), time.Minute)
	ev := config.Events{Sinks: []string{"log", "kafka"}, Typed: true, RawStream: true}
	var sinks [2][2]*recordSink
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for i := range 2 {
		sinks[i] = [2]*recordSink{{name: "log"}, {name: "kafka"}}
		m := newMetrics(t, []string{"log", "kafka"}, true)
		p, err := New(Options{Store: e.store, Lease: leader.NewStore(e.pool), Holder: fmt.Sprintf("api-%d/0123456789abcdef", i),
			Timings: leader.Timings{TTL: 2 * time.Second, RenewEvery: 200 * time.Millisecond, TakeEvery: 100 * time.Millisecond, LockTimeout: time.Second},
			Sinks:   []events.Sink{sinks[i][0], sinks[i][1]}, Events: ev, Metrics: m, Idle: 20 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() { defer wg.Done(); _ = p.Run(runCtx) }()
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		var open, raw int
		_ = e.admin.QueryRow(ctx, `SELECT count(*) FROM plumbline.event_outbox WHERE pending_sinks <> '{}'`).Scan(&open)
		_ = e.admin.QueryRow(ctx, `SELECT count(*) FROM plumbline.job_log_chunk WHERE raw_pending`).Scan(&raw)
		if open == 0 && raw == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not delivered: open %d raw %d", open, raw)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	wg.Wait()
	var logTotal, rawTotal int
	for i := range 2 {
		l, _ := sinks[i][0].count()
		k, r := sinks[i][1].count()
		logTotal += l
		rawTotal += r
		if l > 0 && k != 3 {
			t.Errorf("replica %d: log %d kafka %d", i, l, k)
		}
	}
	if logTotal != 3 || rawTotal != 1 {
		t.Errorf("log %d raw %d (one holder sends each row once here)", logTotal, rawTotal)
	}
	var expires time.Time
	_ = e.admin.QueryRow(ctx, `SELECT expires_at FROM plumbline.leader_lease WHERE name = 'events'`).Scan(&expires)
	if time.Until(expires) > time.Second {
		t.Errorf("the lease was not released: %v", expires)
	}
}
