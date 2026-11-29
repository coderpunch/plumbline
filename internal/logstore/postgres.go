package logstore

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"
)

// Postgres is the store postgres of Spec 3.5.2: a zstd stream in parts of
// 1 MiB in job_artifact_part. It is the default store of debug logs and
// the only store of reports (Spec 3.2.9).
type Postgres struct {
	db DB
}

var _ Store = (*Postgres)(nil)

// NewPostgres returns the postgres store on db.
func NewPostgres(db DB) *Postgres { return &Postgres{db: db} }

// Type implements Store.
func (p *Postgres) Type() string { return TypePostgres }

// Location implements Store: the key is the logical name (Spec 3.5.3).
func (p *Postgres) Location(key string) string { return key }

// Put implements Store in its own transaction. Artifacts uses PutTx, so the
// parts and the final row state commit together (Spec 3.5.4).
func (p *Postgres) Put(ctx context.Context, artifactID int64, _ string, r io.Reader, max int64) (PutResult, error) {
	tx, err := p.db.Begin(ctx)
	if err != nil {
		return PutResult{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	res, err := p.PutTx(ctx, tx, artifactID, r, max)
	if err != nil {
		return PutResult{}, err
	}
	return res, tx.Commit(ctx)
}

// PutTx writes r as the parts of artifactID in tx. It first deletes the
// parts of an earlier upload of the same artifact, so a failed transaction
// keeps the earlier parts and a committed one has only the new parts
// (Spec 3.5.4: "A failed upload leaves no parts").
func (p *Postgres) PutTx(ctx context.Context, tx pgx.Tx, artifactID int64, r io.Reader, max int64) (PutResult, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM plumbline.job_artifact_part WHERE artifact_id = $1`, artifactID); err != nil {
		return PutResult{}, err
	}
	pw := &partWriter{ctx: ctx, tx: tx, id: artifactID}
	enc, err := zstd.NewWriter(pw, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return PutResult{}, err
	}
	n, truncated, sum, err := copyLimited(enc, r, max)
	if err != nil {
		enc.Close()
		return PutResult{}, err
	}
	if err := enc.Close(); err != nil {
		return PutResult{}, err
	}
	if err := pw.flush(true); err != nil {
		return PutResult{}, err
	}
	return PutResult{RawBytes: n, StoredBytes: pw.stored, SHA256: sum, Truncated: truncated}, nil
}

// Open implements Store. It streams the parts in part_no order through a
// zstd decoder; it never holds the full log in memory.
func (p *Postgres) Open(ctx context.Context, artifactID int64, _ string) (io.ReadCloser, error) {
	var exists bool
	if err := p.db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM plumbline.job_artifact_part WHERE artifact_id = $1)`, artifactID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}
	dec, err := zstd.NewReader(&partReader{ctx: ctx, db: p.db, id: artifactID},
		zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(maxDecoderMemory))
	if err != nil {
		return nil, err
	}
	return dec.IOReadCloser(), nil
}

// Delete implements Store.
func (p *Postgres) Delete(ctx context.Context, artifactID int64, _ string) error {
	_, err := p.db.Exec(ctx, `DELETE FROM plumbline.job_artifact_part WHERE artifact_id = $1`, artifactID)
	return err
}

// maxDecoderMemory bounds the window of a zstd frame that a decoder accepts.
// The writers of this package use the default window (8 MiB at most).
const maxDecoderMemory = 64 << 20

// partWriter cuts the compressed stream into rows of PartSize bytes.
type partWriter struct {
	ctx    context.Context
	tx     pgx.Tx
	id     int64
	buf    []byte
	next   int
	stored int64
}

func (w *partWriter) Write(b []byte) (int, error) {
	w.buf = append(w.buf, b...)
	if err := w.flush(false); err != nil {
		return 0, err
	}
	return len(b), nil
}

// flush inserts each full part; with last, also the rest.
func (w *partWriter) flush(last bool) error {
	for len(w.buf) >= PartSize || (last && len(w.buf) > 0) {
		n := min(len(w.buf), PartSize)
		if _, err := w.tx.Exec(w.ctx,
			`INSERT INTO plumbline.job_artifact_part (artifact_id, part_no, data) VALUES ($1, $2, $3)`,
			w.id, w.next, w.buf[:n]); err != nil {
			return fmt.Errorf("logstore: insert part %d: %w", w.next, err)
		}
		w.next++
		w.stored += int64(n)
		w.buf = append(w.buf[:0], w.buf[n:]...)
	}
	return nil
}

// partReader reads the parts of one artifact in part_no order, one row at a
// time.
type partReader struct {
	ctx  context.Context
	db   DB
	id   int64
	next int
	cur  []byte
	done bool
}

func (r *partReader) Read(b []byte) (int, error) {
	for len(r.cur) == 0 {
		if r.done {
			return 0, io.EOF
		}
		var data []byte
		err := r.db.QueryRow(r.ctx,
			`SELECT data FROM plumbline.job_artifact_part WHERE artifact_id = $1 AND part_no = $2`,
			r.id, r.next).Scan(&data)
		if errors.Is(err, pgx.ErrNoRows) {
			r.done = true
			continue
		}
		if err != nil {
			return 0, err
		}
		r.next++
		r.cur = data
	}
	n := copy(b, r.cur)
	r.cur = r.cur[n:]
	return n, nil
}
