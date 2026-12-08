package logstore

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"

	"github.com/coderpunch/plumbline/internal/queue"
)

// Initial values of the live capture (Spec 5.11.1).
const (
	DefaultChunkBytes = 256 << 10 // a chunk holds at most 256 KiB of lines
	DefaultChunkAge   = time.Second
	DefaultLineBytes  = 1 << 20 // a longer line is cut
)

// Redacted is the replace text of a secret, the text of the CLI
// (renovate/lib/util/sanitize.ts:L30-L45; Spec 5.11.1).
const Redacted = "**redacted**"

// ChunkWriterConfig configures the ChunkWriter of one attempt.
type ChunkWriterConfig struct {
	JobID   uuid.UUID
	Attempt int
	// Secrets are the exact values that the writer replaces with **redacted**
	// before it stores a line: the job token, the preset token, the Valkey
	// password, the job API token and the tenant secrets of the job (Spec
	// 5.11.1, ADR-023). It is a byte replace, not a parse. Empty values are
	// ignored.
	Secrets [][]byte
	// NextSeq is the seq of the first new chunk; Resume gives it after a
	// leader change.
	NextSeq int
	// After drops each line whose time is not later than it: the last stored
	// line before a leader change (Spec 5.11.1). Zero keeps all lines.
	After time.Time
	// RawPending marks the rows for the EE raw event stream (Spec 7.9): true
	// when a sink of the raw stream is configured.
	RawPending bool
	// MaxChunkBytes, MaxChunkAge and MaxLineBytes: 0 gives the initial values.
	MaxChunkBytes int
	MaxChunkAge   time.Duration
	MaxLineBytes  int
}

// ChunkWriter cuts the stdout of one job into the job_log_chunk rows of
// Spec 5.11.1: whole lines, at most MaxChunkBytes or MaxChunkAge for each
// chunk, each chunk one zstd frame. The controller feeds it the lines of
// pods/log (without the kubelet time stamp) and stores each flush with
// queue.Queue.StoreChunk in one fenced transaction (Spec 3.3.6). It is not
// safe for concurrent use.
type ChunkWriter struct {
	cfg     ChunkWriterConfig
	enc     *zstd.Encoder
	seq     int
	open    bytes.Buffer
	lines   int
	first   time.Time
	last    time.Time
	waiting []queue.ChunkRow
}

// NewChunkWriter returns the writer of one attempt.
func NewChunkWriter(cfg ChunkWriterConfig) (*ChunkWriter, error) {
	if cfg.MaxChunkBytes <= 0 {
		cfg.MaxChunkBytes = DefaultChunkBytes
	}
	if cfg.MaxChunkAge <= 0 {
		cfg.MaxChunkAge = DefaultChunkAge
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = DefaultLineBytes
	}
	if cfg.Attempt < 1 || cfg.NextSeq < 0 {
		return nil, fmt.Errorf("logstore: chunk writer needs attempt >= 1 and seq >= 0")
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	return &ChunkWriter{cfg: cfg, enc: enc, seq: cfg.NextSeq}, nil
}

// WriteLine adds one line of stdout with its time. line has no line end.
// The writer redacts the secrets, cuts a line above MaxLineBytes, and closes
// the open chunk first if the line does not fit.
func (w *ChunkWriter) WriteLine(t time.Time, line []byte) {
	if !w.cfg.After.IsZero() && !t.After(w.cfg.After) {
		return
	}
	line = Redact(line, w.cfg.Secrets)
	if len(line) > w.cfg.MaxLineBytes {
		line = line[:w.cfg.MaxLineBytes]
	}
	if w.lines > 0 && w.open.Len()+len(line)+1 > w.cfg.MaxChunkBytes {
		w.cut()
	}
	if w.lines == 0 {
		w.first = t
	}
	w.open.Write(line)
	w.open.WriteByte('\n')
	w.lines++
	w.last = t
	if w.open.Len() >= w.cfg.MaxChunkBytes {
		w.cut()
	}
}

// Due reports whether a chunk waits, or the open chunk is older than
// MaxChunkAge at now: the controller then flushes (at most once each second).
func (w *ChunkWriter) Due(now time.Time) bool {
	return len(w.waiting) > 0 || (w.lines > 0 && now.Sub(w.first) >= w.cfg.MaxChunkAge)
}

// Flush closes the open chunk and returns all chunks that wait as one
// queue.Chunk (one fenced transaction, Spec 3.3.6). ok is false if no chunk
// waits. The chunk leaves the writer: after a failed store the caller keeps
// it for its own retry.
func (w *ChunkWriter) Flush() (c queue.Chunk, ok bool) {
	if w.lines > 0 {
		w.cut()
	}
	if len(w.waiting) == 0 {
		return queue.Chunk{}, false
	}
	c = queue.Chunk{JobID: w.cfg.JobID, Attempt: w.cfg.Attempt, Rows: w.waiting}
	w.waiting = nil
	return c, true
}

// cut closes the open chunk into a row.
func (w *ChunkWriter) cut() {
	raw := w.open.Bytes()
	w.waiting = append(w.waiting, queue.ChunkRow{
		Seq:        w.seq,
		Data:       w.enc.EncodeAll(raw, nil),
		RawBytes:   len(raw),
		LineCount:  w.lines,
		FirstTime:  w.first,
		LastTime:   w.last,
		RawPending: w.cfg.RawPending,
	})
	w.seq++
	w.open.Reset()
	w.lines = 0
}

// Redact replaces each exact secret value in b with **redacted** (Spec
// 5.11.1, Spec 11.3.2 rule 10). It returns b when no value occurs.
//
// It finds the places of all values in b first and replaces each run of
// overlapping places with one **redacted**. So the order of secrets does
// not matter: a value that is a part of a longer value, or that overlaps
// another value, leaves no part of the other value in clear text. A
// replace in the order of the list would replace the shorter value first,
// and the rest of the longer value would no longer match.
func Redact(b []byte, secrets [][]byte) []byte {
	var spans []span
	for _, s := range secrets {
		if len(s) == 0 {
			continue
		}
		for i := 0; i+len(s) <= len(b); {
			j := bytes.Index(b[i:], s)
			if j < 0 {
				break
			}
			spans = append(spans, span{i + j, i + j + len(s)})
			i += j + 1
		}
	}
	if len(spans) == 0 {
		return b
	}
	slices.SortFunc(spans, func(x, y span) int { return cmp.Compare(x.start, y.start) })
	out := make([]byte, 0, len(b))
	done := 0 // b[:done] is in out or replaced
	cur := spans[0]
	for _, sp := range spans[1:] {
		if sp.start < cur.end {
			cur.end = max(cur.end, sp.end)
			continue
		}
		out = append(append(out, b[done:cur.start]...), Redacted...)
		done, cur = cur.end, sp
	}
	out = append(append(out, b[done:cur.start]...), Redacted...)
	return append(out, b[cur.end:]...)
}

// span is the place b[start:end] of a secret value in a line.
type span struct{ start, end int }

// Resume returns the seq of the next chunk of the job and the time of the
// last stored line of the attempt, for the writer of a new leader or of a
// retry (Spec 5.11.1). The seq counts across the attempts of the job: the
// next value after the largest stored seq of the job, 0 without chunks
// (Spec 3.2.9, Spec 7.4). The time is that of the attempt itself, the
// zero time when the attempt has no chunk, because the sinceTime drop
// applies to the log of its own Pod.
func Resume(ctx context.Context, db DB, jobID uuid.UUID, attempt int) (nextSeq int, last time.Time, err error) {
	var t *time.Time
	err = db.QueryRow(ctx, `
SELECT coalesce(max(seq) + 1, 0), max(last_time) FILTER (WHERE attempt = $2)
  FROM plumbline.job_log_chunk WHERE job_id = $1`, jobID, attempt).Scan(&nextSeq, &t)
	if t != nil {
		last = *t
	}
	return nextSeq, last, err
}

// Querier reads rows: a *pgxpool.Pool, a pgx.Tx or the DB of the live log.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// StoredChunk is one job_log_chunk row with its lines: whole lines, each
// with its line feed (Spec 5.11.1).
type StoredChunk struct {
	Seq     int64
	Attempt int
	Lines   []byte
}

// ChunksAfter returns at most limit chunks of the job with a seq larger
// than afterSeq (-1: from the first chunk), of all attempts, in seq order
// (Spec 3.2.9, Spec 7.4: the seq counts across the attempts). It is the
// read of the live log stream.
//
// Design choice: the rows of one seq are ordered by attempt, so the read
// is the same each time also for the chunks of a job that a release before
// M4 numbered from 0 at each attempt.
func ChunksAfter(ctx context.Context, db Querier, jobID uuid.UUID, afterSeq int64, limit int) ([]StoredChunk, error) {
	rows, err := db.Query(ctx, `
SELECT seq, attempt, data FROM plumbline.job_log_chunk
 WHERE job_id = $1 AND seq > $2
 ORDER BY seq, attempt LIMIT $3`, jobID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var (
		out  []StoredChunk
		dec  *zstd.Decoder
		data []byte
	)
	for rows.Next() {
		var c StoredChunk
		if err := rows.Scan(&c.Seq, &c.Attempt, &data); err != nil {
			return nil, err
		}
		if dec == nil {
			if dec, err = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(maxDecoderMemory)); err != nil {
				return nil, err
			}
			defer dec.Close()
		}
		if c.Lines, err = dec.DecodeAll(data, nil); err != nil {
			return nil, fmt.Errorf("logstore: chunk does not decode: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// HasChunks reports whether an attempt has stdout chunks.
func HasChunks(ctx context.Context, db DB, jobID uuid.UUID, attempt int) (bool, error) {
	var ok bool
	err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM plumbline.job_log_chunk WHERE job_id = $1 AND attempt = $2)`,
		jobID, attempt).Scan(&ok)
	return ok, err
}

// chunkPage is the number of chunk rows that one read of ChunkReader takes.
const chunkPage = 16

// OpenChunks returns the stdout of an attempt: the lines of its chunks in
// seq order (Spec 3.5.5 rule 2). It reads the rows in pages, so it never
// holds all chunks in memory.
func OpenChunks(ctx context.Context, db DB, jobID uuid.UUID, attempt int) (io.ReadCloser, error) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(maxDecoderMemory))
	if err != nil {
		return nil, err
	}
	return &chunkReader{ctx: ctx, db: db, job: jobID, attempt: attempt, after: -1, dec: dec}, nil
}

type chunkReader struct {
	ctx     context.Context
	db      DB
	job     uuid.UUID
	attempt int
	after   int
	dec     *zstd.Decoder
	frames  [][]byte
	cur     []byte
	done    bool
}

func (r *chunkReader) Read(b []byte) (int, error) {
	for len(r.cur) == 0 {
		if len(r.frames) > 0 {
			raw, err := r.dec.DecodeAll(r.frames[0], nil)
			if err != nil {
				return 0, fmt.Errorf("logstore: chunk does not decode: %w", err)
			}
			r.frames = r.frames[1:]
			r.cur = raw
			continue
		}
		if r.done {
			return 0, io.EOF
		}
		if err := r.page(); err != nil {
			return 0, err
		}
	}
	n := copy(b, r.cur)
	r.cur = r.cur[n:]
	return n, nil
}

func (r *chunkReader) page() error {
	rows, err := r.db.Query(r.ctx, `
SELECT seq, data FROM plumbline.job_log_chunk
 WHERE job_id = $1 AND attempt = $2 AND seq > $3
 ORDER BY seq LIMIT $4`, r.job, r.attempt, r.after, chunkPage)
	if err != nil {
		return err
	}
	n := 0
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&r.after, &data); err != nil {
			rows.Close()
			return err
		}
		r.frames = append(r.frames, data)
		n++
	}
	rows.Close()
	if err := rows.Err(); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if n < chunkPage {
		r.done = true
	}
	return nil
}

func (r *chunkReader) Close() error {
	r.dec.Close()
	return nil
}
