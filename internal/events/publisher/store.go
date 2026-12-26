package publisher

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/leader"
)

// Row is one event_outbox row that names a sink in pending_sinks.
type Row struct {
	ID    int64
	Event events.TypedEvent
}

// Chunk is one job_log_chunk row with raw_pending (Spec 3.2.9, Spec 7.9).
type Chunk struct {
	ID         int64 // chunk_id
	JobID      uuid.UUID
	Attempt    int
	Seq        int
	Data       []byte // one zstd frame of whole lines
	Expired    bool   // last_time is older than the 7-day bound of the raw stream
	Org        string // organization login of the job; "" if the rows are gone
	Repository string // repository full name of the job; "" if the rows are gone
}

// Dropped counts the items that a cleanup removed (Spec 7.9 "Configuration
// changes"): the outbox rows by removed sink, and the raw chunks.
type Dropped struct {
	Typed map[string]int64
	Raw   int64
}

// Bounds limit the cleanup of the configuration changes to the items that
// existed when the replica started (Spec 7.9 "Configuration changes", Spec
// 3.4.7; M5 review m5s3 events-cleanup-rollout). A writer that runs a newer
// configuration starts after each replica that still runs the old one, so
// its rows and chunks are outside the bounds of such a replica, and the
// cleanup of that replica never removes a new sink or clears a new
// raw_pending. The zero value removes nothing.
type Bounds struct {
	// Start is the clock of the database when the replica started. The
	// cleanup changes the event_outbox rows with created_at before it
	// (created_at is the now() of the writing transaction).
	Start time.Time
	// Chunk is the highest job_log_chunk.chunk_id when the replica started.
	// The cleanup changes the chunks up to it: a chunk_id comes from an
	// identity with CACHE 1, so it grows in the order of the inserts.
	// (first_time and last_time are the times of the log lines, not of the
	// insert.)
	Chunk int64
}

// Store is the SQL of the publisher. The reads run in short transactions
// without the fence; each write runs in a short transaction behind the
// fence of the lease events (Spec 7.9 "Publisher", Spec 3.4.7). A fenced
// write returns leader.ErrNotLeader when the fence fails.
type Store interface {
	// ReadTyped returns up to limit rows that name sink in pending_sinks,
	// ordered by id (the SELECT of Spec 7.9 in a short read transaction).
	ReadTyped(ctx context.Context, sink string, limit int) ([]Row, error)
	// AckTyped removes sink from pending_sinks of the rows (the UPDATE of
	// Spec 7.9).
	AckTyped(ctx context.Context, f leader.Fence, sink string, ids []int64) error
	// FailTyped records a failed call for the rows that still name sink:
	// attempts + 1, last_attempt_at, last_error = code (Spec 7.9 "Failure
	// records").
	FailTyped(ctx context.Context, f leader.Fence, sink string, ids []int64, code string) error
	// DropTyped removes sink from pending_sinks of poison rows and records
	// the code; it returns the number of rows that still named sink.
	DropTyped(ctx context.Context, f leader.Fence, sink string, ids []int64, code string) (int64, error)
	// ReadRaw returns up to limit chunks with raw_pending by chunk_id, with
	// the organization and repository of the job (job, else job_history).
	// The read ends with the chunk that reaches rawReadBytes of stored data
	// (Spec 7.9 "Raw batches").
	ReadRaw(ctx context.Context, limit int, maxAge time.Duration) ([]Chunk, error)
	// AckRaw sets raw_pending to false; it returns the number of chunks
	// that still had it.
	AckRaw(ctx context.Context, f leader.Fence, ids []int64) (int64, error)
	// Bounds reads the bounds of the cleanup: the clock of the database and
	// the highest chunk_id, in one read (Spec 7.9 "Configuration changes").
	Bounds(ctx context.Context) (Bounds, error)
	// Cleanup removes the sinks that are not in typedSinks from
	// pending_sinks, and clears raw_pending when rawOn is false (Spec 7.9
	// "Configuration changes"), only in the rows and chunks inside b.
	Cleanup(ctx context.Context, f leader.Fence, b Bounds, typedSinks []string, rawOn bool) (Dropped, error)
}

// The SQL of Spec 7.9 "Publisher" (schema-qualified; the limit is a
// parameter, initial 500).
//
// The read takes no row lock: the lease events already limits the sending
// to one holder, and a lock with SKIP LOCKED would skip the rows that the
// read or the ack of the loop of another sink holds, so a sink would send
// later ids first. The predicate pending_sinks <> '{}' changes no result (a
// row that names the sink is never empty), but it lets the planner use the
// partial index event_outbox_open of Spec 3.2 instead of a walk over the
// delivered rows of the 7-day retention. (Design choice: M5 review
// m5s1 publisher-skip-locked-order and publisher-partial-index; the spec
// text of 7.9 changes with it, ADR-039.)
const (
	readTypedSQL = `SELECT id, type, schema_version, event_key, payload, created_at
  FROM plumbline.event_outbox
 WHERE $1 = ANY (pending_sinks) AND pending_sinks <> '{}'
 ORDER BY id
 LIMIT $2`

	ackTypedSQL = `UPDATE plumbline.event_outbox
   SET pending_sinks = array_remove(pending_sinks, $1),
       attempts = attempts + 1, last_attempt_at = now(), last_error = NULL
 WHERE id = ANY ($2)`

	// Spec 7.9 "Failure records" (Design choice: M5 Q-57).
	failTypedSQL = `UPDATE plumbline.event_outbox
   SET attempts = attempts + 1, last_attempt_at = now(), last_error = $3
 WHERE id = ANY ($2) AND $1 = ANY (pending_sinks)`

	// Spec 7.9 "Poison items" (Design choice: M5 Q-52).
	dropTypedSQL = `UPDATE plumbline.event_outbox
   SET pending_sinks = array_remove(pending_sinks, $1),
       attempts = attempts + 1, last_attempt_at = now(), last_error = $3
 WHERE id = ANY ($2) AND $1 = ANY (pending_sinks)`

	// Spec 7.9 "Raw batches": the chunks by chunk_id; the organization and
	// the repository come from the job, or from job_history after the
	// finalize (Design choice: M5 Q-57).
	readRawSQL = `SELECT k.chunk_id, k.job_id, k.attempt, k.seq, k.data,
       k.last_time < now() - make_interval(secs => $2),
       coalesce(o.name, ''), coalesce(r.full_name, '')
  FROM plumbline.job_log_chunk k
  LEFT JOIN plumbline.job j ON j.id = k.job_id
  LEFT JOIN plumbline.job_history h ON h.id = k.job_id
  LEFT JOIN plumbline.repo r ON r.id = coalesce(j.repo_id, h.repo_id)
  LEFT JOIN plumbline.org o ON o.id = r.org_id
 WHERE k.raw_pending
 ORDER BY k.chunk_id
 LIMIT $1
   FOR UPDATE OF k SKIP LOCKED`

	ackRawSQL = `UPDATE plumbline.job_log_chunk SET raw_pending = false
 WHERE chunk_id = ANY ($1) AND raw_pending`

	// Spec 7.9 "Configuration changes": the bounds of the replica, read one
	// time before its first take.
	boundsSQL = `SELECT now(), coalesce((SELECT max(chunk_id) FROM plumbline.job_log_chunk), 0)`

	// Spec 7.9 "Configuration changes" (Design choice: M5 Q-56): one batch
	// of rows that name a sink that is not configured and that existed at
	// the start of the replica ($3, Bounds.Start); the result counts the
	// removed entries by sink.
	cleanupTypedSQL = `WITH o AS (
    SELECT id, pending_sinks FROM plumbline.event_outbox
     WHERE pending_sinks <> '{}' AND NOT (pending_sinks <@ $1::text[]) AND created_at < $3
     ORDER BY id
     LIMIT $2
       FOR UPDATE
), u AS (
    UPDATE plumbline.event_outbox e
       SET pending_sinks = ARRAY(SELECT s FROM unnest(e.pending_sinks) AS s WHERE s = ANY ($1::text[]))
      FROM o
     WHERE e.id = o.id
    RETURNING o.pending_sinks AS before
)
SELECT s, count(*) FROM u, unnest(u.before) AS s WHERE NOT (s = ANY ($1::text[])) GROUP BY s`

	// Spec 7.9 "Configuration changes": one batch of the chunks with
	// raw_pending up to the highest chunk_id at the start of the replica
	// ($2, Bounds.Chunk).
	cleanupRawSQL = `WITH c AS (
    SELECT chunk_id FROM plumbline.job_log_chunk
     WHERE raw_pending AND chunk_id <= $2
     ORDER BY chunk_id
     LIMIT $1
       FOR UPDATE
)
UPDATE plumbline.job_log_chunk k SET raw_pending = false FROM c WHERE k.chunk_id = c.chunk_id`
)

// cleanupBatch is the number of rows of one fenced cleanup transaction, so
// that each fenced transaction stays short (Spec 3.4.3).
const cleanupBatch = 1000

// PGStore is the Store on the pool of plumbline-api.
type PGStore struct {
	Pool   *pgxpool.Pool
	Fencer leader.Fencer // nil: leader.PoolFencer on Pool
}

var _ Store = (*PGStore)(nil)

func (s *PGStore) fencer() leader.Fencer {
	if s.Fencer != nil {
		return s.Fencer
	}
	return leader.PoolFencer{Pool: s.Pool}
}

// readTx runs fn in a short transaction that commits before the send
// (Spec 7.9: the SELECT runs in a short read transaction).
func (s *PGStore) readTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReadTyped implements Store.
func (s *PGStore) ReadTyped(ctx context.Context, sink string, limit int) ([]Row, error) {
	var out []Row
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, readTypedSQL, sink, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				id      int64
				typ     string
				version int
				key     string
				payload []byte
				created time.Time
			)
			if err := rows.Scan(&id, &typ, &version, &key, &payload, &created); err != nil {
				return err
			}
			e, err := events.FromRow(id, typ, version, key, payload, created)
			if err != nil {
				return err
			}
			out = append(out, Row{ID: id, Event: e})
		}
		return rows.Err()
	})
	return out, err
}

func (s *PGStore) fencedExec(ctx context.Context, f leader.Fence, sql string, args ...any) (int64, error) {
	var n int64
	err := s.fencer().WithFence(ctx, f, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, args...)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// AckTyped implements Store.
func (s *PGStore) AckTyped(ctx context.Context, f leader.Fence, sink string, ids []int64) error {
	_, err := s.fencedExec(ctx, f, ackTypedSQL, sink, ids)
	return err
}

// FailTyped implements Store.
func (s *PGStore) FailTyped(ctx context.Context, f leader.Fence, sink string, ids []int64, code string) error {
	_, err := s.fencedExec(ctx, f, failTypedSQL, sink, ids, code)
	return err
}

// DropTyped implements Store.
func (s *PGStore) DropTyped(ctx context.Context, f leader.Fence, sink string, ids []int64, code string) (int64, error) {
	return s.fencedExec(ctx, f, dropTypedSQL, sink, ids, code)
}

// ReadRaw implements Store.
func (s *PGStore) ReadRaw(ctx context.Context, limit int, maxAge time.Duration) ([]Chunk, error) {
	var out []Chunk
	err := s.readTx(ctx, func(tx pgx.Tx) error {
		size := 0
		rows, err := tx.Query(ctx, readRawSQL, limit, maxAge.Seconds())
		if err != nil {
			return err
		}
		defer rows.Close()
		// The byte bound is cut here: PostgreSQL has no window function
		// with FOR UPDATE ... SKIP LOCKED. The rows after the cut are not
		// scanned; the server can send some of them before rows.Close.
		for size < rawReadBytes && rows.Next() {
			var c Chunk
			if err := rows.Scan(&c.ID, &c.JobID, &c.Attempt, &c.Seq, &c.Data, &c.Expired, &c.Org, &c.Repository); err != nil {
				return err
			}
			out = append(out, c)
			size += len(c.Data)
		}
		rows.Close()
		return rows.Err()
	})
	return out, err
}

// AckRaw implements Store.
func (s *PGStore) AckRaw(ctx context.Context, f leader.Fence, ids []int64) (int64, error) {
	return s.fencedExec(ctx, f, ackRawSQL, ids)
}

// Bounds implements Store.
func (s *PGStore) Bounds(ctx context.Context) (Bounds, error) {
	var b Bounds
	err := s.Pool.QueryRow(ctx, boundsSQL).Scan(&b.Start, &b.Chunk)
	return b, err
}

// Cleanup implements Store. It runs in fenced batches of cleanupBatch rows
// until no row inside b is left.
func (s *PGStore) Cleanup(ctx context.Context, f leader.Fence, b Bounds, typedSinks []string, rawOn bool) (Dropped, error) {
	d := Dropped{Typed: map[string]int64{}}
	if typedSinks == nil {
		typedSinks = []string{}
	}
	for {
		// The counts of one batch join d only after its commit: a batch
		// that rolls back removed nothing, and the next take counts its
		// rows (Spec 7.9 "Configuration changes": each item counts one
		// time).
		var batch map[string]int64
		err := s.fencer().WithFence(ctx, f, func(tx pgx.Tx) error {
			batch = map[string]int64{}
			rows, err := tx.Query(ctx, cleanupTypedSQL, typedSinks, cleanupBatch, b.Start)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var (
					sink string
					n    int64
				)
				if err := rows.Scan(&sink, &n); err != nil {
					return err
				}
				batch[sink] += n
			}
			return rows.Err()
		})
		if err != nil {
			return d, fmt.Errorf("removing the sinks that are not configured: %w", err)
		}
		for sink, n := range batch {
			d.Typed[sink] += n
		}
		if len(batch) == 0 {
			break
		}
	}
	for !rawOn {
		n, err := s.fencedExec(ctx, f, cleanupRawSQL, cleanupBatch, b.Chunk)
		if err != nil {
			return d, fmt.Errorf("clearing raw_pending: %w", err)
		}
		d.Raw += n
		if n == 0 {
			break
		}
	}
	return d, nil
}

// isNotLeader reports the error of a failed fence.
func isNotLeader(err error) bool { return errors.Is(err, leader.ErrNotLeader) }
