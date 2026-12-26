package jobapi

import (
	"errors"
	"io"

	"github.com/klauspost/compress/zstd"

	"github.com/coderpunch/plumbline/internal/logstore"
)

// spool is an upload body that was read before the write of the upload
// (Spec 7.5): the first max bytes, zstd-compressed in memory, and whether
// the body had more. The write then reads a local copy, so no connection
// and no transaction waits for the client (Spec 3.1.1, Spec 7.1).
//
// Design choice: the copy is in memory, compressed, and not in a file: the
// /tmp of the Plumbline Pods is an emptyDir of 64 MiB (chart), below the
// initial limits.uploads.logMaxBytes of 128 MiB. A JSON Lines debug log
// compresses well; one that does not is still bounded: the spool holds at
// most about max bytes (zstd stores an incompressible block as it is), and
// the upload reserves them with the memory of the encoder for the read
// (Limits.logMemory); the write keeps only memBytes plus logWorkMemory.
type spool struct {
	data      chunks
	size      int64 // the raw bytes kept, at most max
	truncated bool
}

// memBytes is the memory that the spool holds: its chunks.
func (s *spool) memBytes() int64 { return int64(len(s.data.c)) * spoolChunk }

// spoolChunk is the size of one buffer of chunks.
const spoolChunk = 256 << 10

// chunks is a write buffer of spoolChunk-byte slices. It holds its data
// plus at most one part-filled chunk; a bytes.Buffer can hold up to two
// times its data while it grows.
type chunks struct {
	c [][]byte
}

func (w *chunks) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if len(w.c) == 0 || len(w.c[len(w.c)-1]) == spoolChunk {
			w.c = append(w.c, make([]byte, 0, spoolChunk))
		}
		last := &w.c[len(w.c)-1]
		k := min(len(p), spoolChunk-len(*last))
		*last = append(*last, p[:k]...)
		p = p[k:]
	}
	return n, nil
}

// spoolBody reads the first max bytes of r and probes one more byte, as the
// log store does (the store keeps the first part up to the limit and
// records the cut, Spec 3.5.4).
func spoolBody(r io.Reader, max int64) (*spool, error) {
	var buf chunks
	enc, err := logstore.NewZstdWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(enc, io.LimitReader(r, max))
	if err != nil {
		_ = enc.Close()
		return nil, err
	}
	var probe [1]byte
	m, perr := io.ReadFull(r, probe[:])
	if m == 0 && perr != nil && !errors.Is(perr, io.EOF) && !errors.Is(perr, io.ErrUnexpectedEOF) {
		_ = enc.Close()
		return nil, perr
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return &spool{data: buf, size: n, truncated: m > 0}, nil
}

// reader returns the spooled bytes. The reader also implements
// logstore.Rewinder: the s3 store reads the body two times (Spec 3.5.4),
// and each Rewind decodes the spool again from its first byte, without a
// second copy in memory. Close closes every decoder of the reader.
func (s *spool) reader() (io.ReadCloser, error) {
	r := &spoolReader{sp: s}
	first, err := r.Rewind()
	if err != nil {
		return nil, err
	}
	r.cur = first
	return r, nil
}

// spoolReader is the reader of a spool (see spool.reader).
type spoolReader struct {
	sp   *spool
	cur  io.Reader
	decs []io.Closer
}

var _ logstore.Rewinder = (*spoolReader)(nil)

func (r *spoolReader) Read(p []byte) (int, error) { return r.cur.Read(p) }

// Rewind implements logstore.Rewinder.
func (r *spoolReader) Rewind() (io.Reader, error) {
	rest := r.sp.data.c
	dec, err := logstore.ReadParts(func() (part []byte, err error) {
		if len(rest) > 0 {
			part, rest = rest[0], rest[1:]
		}
		return part, nil
	})
	if err != nil {
		return nil, err
	}
	r.decs = append(r.decs, dec)
	return dec, nil
}

// Close implements io.Closer.
func (r *spoolReader) Close() error {
	for _, d := range r.decs {
		_ = d.Close()
	}
	r.decs = nil
	return nil
}
