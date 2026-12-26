package logstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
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
	// MaxBytes is the limit of the text that the writer takes for the attempt,
	// limits.uploads.logMaxBytes (Spec 5.11.1); 0: no limit. StoredBytes is
	// the text of the attempt that is stored already (Resume).
	MaxBytes    int64
	StoredBytes int64
	// RawPending marks the rows for the EE raw event stream (Spec 7.9): true
	// when a sink of the raw stream is configured.
	RawPending bool
	// Encoder is shared by the writers of a process; nil: one of its own.
	Encoder *ChunkEncoder
	// MaxChunkBytes, MaxChunkAge and MaxLineBytes: 0 gives the initial values.
	MaxChunkBytes int
	MaxChunkAge   time.Duration
	MaxLineBytes  int
}

// chunkWindow is the zstd window of a chunk (Spec 5.11.1). A chunk is seldom
// larger than DefaultChunkBytes, so the larger window of the library makes
// the encoder 10 times larger and the chunks not smaller.
const chunkWindow = DefaultChunkBytes

// ChunkEncoder is the part of the ChunkWriters that needs much memory: the
// zstd encoder, the text of the line in work and the chunk that it
// compresses. The writers of a process share one, and one writer uses it at
// a time, so this memory exists once and not once for each job (Spec 5.11.1).
type ChunkEncoder struct {
	mu   sync.Mutex
	zstd *zstd.Encoder
	line []byte
	data []byte
}

// NewChunkEncoder returns an encoder for the writers of a process.
func NewChunkEncoder() (*ChunkEncoder, error) {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(chunkWindow),
		zstd.WithLowerEncoderMem(true))
	if err != nil {
		return nil, err
	}
	return &ChunkEncoder{zstd: enc}, nil
}

// ChunkWriter cuts the stdout of one job into the job_log_chunk rows of
// Spec 5.11.1: whole lines, at most MaxChunkBytes or MaxChunkAge for each
// chunk, each chunk one zstd frame. The controller feeds it the lines of
// pods/log (without the kubelet time stamp) and stores each flush with
// queue.Queue.StoreChunk (Spec 3.3.6). It is not safe for concurrent use.
//
// Between two flushes it holds the open chunk (at most MaxChunkBytes of
// text) and the rows that wait, each with exactly its compressed bytes.
type ChunkWriter struct {
	cfg     ChunkWriterConfig
	enc     *ChunkEncoder
	tail    int // the length of the longest secret minus one, see WritePart
	seq     int
	open    []byte
	lines   int
	first   time.Time
	last    time.Time
	waiting []queue.ChunkRow
	taken   int64 // the text of the lines of the attempt, also of the stored ones
	dropped int64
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
	if cfg.Encoder == nil {
		enc, err := NewChunkEncoder()
		if err != nil {
			return nil, err
		}
		cfg.Encoder = enc
	}
	w := &ChunkWriter{cfg: cfg, enc: cfg.Encoder, seq: cfg.NextSeq, taken: cfg.StoredBytes}
	for _, s := range cfg.Secrets {
		w.tail = max(w.tail, len(s)-1)
	}
	return w, nil
}

// LineLimit is the number of bytes of a line that the writer needs. A reader
// that drops the rest of a longer line gives the line to WritePart. The
// limit is above MaxLineBytes, so a secret that starts below that mark is
// complete, and its replace matches (Spec 11.3.2 rule 10).
func (w *ChunkWriter) LineLimit() int { return w.cfg.MaxLineBytes + w.tail }

// WriteLine adds one line of stdout with its time. line has no line end.
// The writer redacts the secrets, cuts a line above MaxLineBytes, and closes
// the open chunk first if the line does not fit.
func (w *ChunkWriter) WriteLine(t time.Time, line []byte) { w.write(t, line, false) }

// WritePart adds a line whose end is missing: the reader dropped it, or the
// stream broke. Such a line can end with a part of a secret, which the exact
// replace does not find. Only the last bytes of the redacted text, one less
// than the longest secret, can hold it, also when replacements before it
// moved the text: the writer drops them. A line that is empty after this is
// not added.
func (w *ChunkWriter) WritePart(t time.Time, line []byte) { w.write(t, line, true) }

// full reports that the attempt has reached MaxBytes. Its marker line is then
// in the chunks.
func (w *ChunkWriter) full() bool { return w.cfg.MaxBytes > 0 && w.taken >= w.cfg.MaxBytes }

func (w *ChunkWriter) write(t time.Time, line []byte, part bool) {
	if !w.cfg.After.IsZero() && !t.After(w.cfg.After) {
		return
	}
	if w.full() {
		w.dropped++
		return
	}
	e := w.enc
	e.mu.Lock()
	defer e.mu.Unlock()
	limit := w.cfg.MaxLineBytes
	if part {
		limit = w.LineLimit()
	}
	text := appendRedacted(e.line[:0], line, w.cfg.Secrets, limit)
	if part {
		if text = text[:max(len(text)-w.tail, 0)]; len(text) == 0 {
			return
		}
	}
	text = append(text, '\n')
	lines := 1
	w.taken += int64(len(text))
	if w.full() {
		// The marker is in the chunk of the line that reaches the limit. So a
		// new leader knows from StoredBytes alone that it is stored.
		text = w.appendMarker(text, t)
		lines++
	}
	e.line = text
	if w.lines > 0 && len(w.open)+len(text) > w.cfg.MaxChunkBytes {
		w.cut(w.open)
	}
	if w.lines == 0 {
		w.first = t
	}
	w.lines += lines
	w.last = t
	if len(text) > w.cfg.MaxChunkBytes {
		w.cut(text) // a chunk of one longer line
		return
	}
	w.open = append(w.open, text...)
	if len(w.open) >= w.cfg.MaxChunkBytes {
		w.cut(w.open)
	}
}

// appendMarker adds the line that tells the reader of the log that lines are
// missing after it (Spec 5.11.1). It has the form of a line of the CLI: the log
// viewer shows its text, and the raw event stream takes it.
func (w *ChunkWriter) appendMarker(b []byte, t time.Time) []byte {
	return fmt.Appendf(b, `{"name":"plumbline","level":40,"logContext":"%s","msg":"Plumbline stores no more of the stdout `+
		`of this attempt, because it has reached limits.uploads.logMaxBytes (%d bytes).","time":"%s"}`+"\n",
		w.cfg.JobID, w.cfg.MaxBytes, t.UTC().Format("2006-01-02T15:04:05.000Z"))
}

// Dropped is the number of lines that the writer did not take because the
// attempt had reached MaxBytes.
func (w *ChunkWriter) Dropped() int64 { return w.dropped }

// Held is the number of bytes of text that wait for Flush.
func (w *ChunkWriter) Held() int {
	n := len(w.open)
	for _, r := range w.waiting {
		n += r.RawBytes
	}
	return n
}

// Due reports whether a chunk waits, or the open chunk is older than
// MaxChunkAge at now: the controller then flushes.
func (w *ChunkWriter) Due(now time.Time) bool {
	return len(w.waiting) > 0 || (w.lines > 0 && now.Sub(w.first) >= w.cfg.MaxChunkAge)
}

// Flush closes the open chunk and returns all chunks that wait as one
// queue.Chunk (Spec 3.3.6). ok is false if no chunk waits. The chunk leaves
// the writer: after a failed store the caller keeps it for its own retry.
func (w *ChunkWriter) Flush() (c queue.Chunk, ok bool) {
	if w.lines > 0 {
		w.enc.mu.Lock()
		w.cut(w.open)
		w.enc.mu.Unlock()
	}
	w.open = nil // a job that writes nothing holds no buffer
	if len(w.waiting) == 0 {
		return queue.Chunk{}, false
	}
	c = queue.Chunk{JobID: w.cfg.JobID, Attempt: w.cfg.Attempt, Rows: w.waiting}
	w.waiting = nil
	return c, true
}

// cut closes the chunk raw into a row. The row can wait for the database,
// so it gets a copy of the compressed bytes: the buffer of an encoder has the
// size of the text. The caller holds the lock of the encoder.
func (w *ChunkWriter) cut(raw []byte) {
	w.enc.data = w.enc.zstd.EncodeAll(raw, w.enc.data[:0])
	w.waiting = append(w.waiting, queue.ChunkRow{
		Seq:        w.seq,
		Data:       bytes.Clone(w.enc.data),
		RawBytes:   len(raw),
		LineCount:  w.lines,
		FirstTime:  w.first,
		LastTime:   w.last,
		RawPending: w.cfg.RawPending,
	})
	w.seq++
	w.open = w.open[:0]
	w.lines = 0
}

// Redact replaces each exact secret value in b with **redacted** (Spec
// 5.11.1, Spec 11.3.2 rule 10).
//
// It replaces each run of overlapping places of the values with one
// **redacted**. So the order of secrets does not matter: a value that is a
// part of a longer value, or that overlaps another value, leaves no part of
// the other value in clear text. A replace in the order of the list would
// replace the shorter value first, and the rest of the longer value would no
// longer match.
func Redact(b []byte, secrets [][]byte) []byte {
	return appendRedacted(nil, b, secrets, math.MaxInt)
}

// appendRedacted writes b with the replacements of Redact into the empty
// slice dst, at most limit bytes. It keeps one place of each secret, not all
// places: a line of 1 MiB can have more than 100,000.
func appendRedacted(dst, b []byte, secrets [][]byte, limit int) []byte {
	add := func(p []byte) { dst = append(dst, p[:min(len(p), limit-len(dst))]...) }
	// next[i] is the first place of secrets[i] that is not replaced yet; len(b): none.
	next := make([]int, len(secrets))
	find := func(i, from int) {
		next[i] = len(b)
		if len(secrets[i]) > 0 && from < len(b) {
			if j := bytes.Index(b[from:], secrets[i]); j >= 0 {
				next[i] = from + j
			}
		}
	}
	for i := range secrets {
		find(i, 0)
	}
	done := 0 // b[:done] is in dst or replaced
	for len(dst) < limit {
		start := len(b)
		for _, n := range next {
			start = min(start, n)
		}
		if start == len(b) {
			break
		}
		// The run grows while a place starts inside it.
		end := start + 1
		for grown := true; grown; {
			grown = false
			for i, s := range secrets {
				for next[i] < end {
					end = max(end, next[i]+len(s))
					find(i, next[i]+1)
					grown = true
				}
			}
		}
		add(b[done:start])
		add([]byte(Redacted))
		done = end
	}
	add(b[done:])
	return dst
}

// Resume returns the seq of the next chunk of the job, the time of the last
// stored line of the attempt and the bytes of its stored text, for the writer
// of a new leader or of a retry (Spec 5.11.1). The seq counts across the
// attempts of the job: the next value after the largest stored seq of the job,
// 0 without chunks (Spec 3.2.9, Spec 7.4). The time is that of the attempt
// itself, the zero time when the attempt has no chunk, because the sinceTime
// drop applies to the log of its own Pod.
func Resume(ctx context.Context, db DB, jobID uuid.UUID, attempt int) (nextSeq int, last time.Time, stored int64, err error) {
	var t *time.Time
	err = db.QueryRow(ctx, `
SELECT coalesce(max(seq) + 1, 0), max(last_time) FILTER (WHERE attempt = $2),
       coalesce(sum(raw_bytes) FILTER (WHERE attempt = $2), 0)
  FROM plumbline.job_log_chunk WHERE job_id = $1`, jobID, attempt).Scan(&nextSeq, &t, &stored)
	if t != nil {
		last = *t
	}
	return nextSeq, last, stored, err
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
		out   []StoredChunk
		dec   *zstd.Decoder
		frame pgtype.DriverBytes // no copy: valid up to the next row
	)
	for rows.Next() {
		var c StoredChunk
		if err := rows.Scan(&c.Seq, &c.Attempt, &frame); err != nil {
			return nil, err
		}
		if dec == nil {
			if dec, err = newZstdReader(nil); err != nil {
				return nil, err
			}
			defer dec.Close()
		}
		if c.Lines, err = dec.DecodeAll(frame, nil); err != nil {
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

// chunkPartSQL reads the next part of the chunks of an attempt after the
// first $4 bytes of the chunk $3.
const chunkPartSQL = `
SELECT seq, substring(data FROM CASE seq WHEN $3 THEN $4 ELSE 0 END + 1 FOR $5)
  FROM plumbline.job_log_chunk
 WHERE job_id = $1 AND attempt = $2 AND seq >= $3 AND (seq > $3 OR length(data) > $4)
 ORDER BY seq LIMIT 1`

// OpenChunks returns the stdout of an attempt: the lines of its chunks in
// seq order (Spec 3.5.5 rule 2). The chunks are zstd frames, so together
// they are one zstd stream.
func OpenChunks(ctx context.Context, db DB, jobID uuid.UUID, attempt int) (io.ReadCloser, error) {
	seq, off := -1, 0
	return ReadParts(func() (part []byte, err error) {
		last := seq
		err = db.QueryRow(ctx, chunkPartSQL, jobID, attempt, last, off, PartSize).Scan(&seq, &part)
		if seq != last {
			off = 0
		}
		off += len(part)
		return part, err
	})
}
