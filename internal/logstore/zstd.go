package logstore

import (
	"errors"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"
)

// ZstdWindow is the window of each zstd frame that plumbline-api stores: a
// debug log, a report and a repository cache (Spec 3.5.4). The writer and
// each reader hold one window for the time of the transfer, and the client
// of the transfer decides how long that is.
const ZstdWindow = 1 << 20

// maxZstdWindow is the largest window that a reader accepts (Spec 3.5.5).
const maxZstdWindow = 8 << 20

// NewZstdWriter returns an encoder with the settings of the stored data
// (Spec 3.5.4). opts can add a compression level.
func NewZstdWriter(w io.Writer, opts ...zstd.EOption) (*zstd.Encoder, error) {
	return zstd.NewWriter(w, append([]zstd.EOption{zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(ZstdWindow), zstd.WithLowerEncoderMem(true)}, opts...)...)
}

// newZstdReader returns a decoder of the stored data. A window or a result
// of DecodeAll above 8 MiB is an error.
func newZstdReader(r io.Reader) (*zstd.Decoder, error) {
	return zstd.NewReader(r, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxWindow(maxZstdWindow), zstd.WithDecoderMaxMemory(maxZstdWindow))
}

// ReadParts returns the decoded bytes of stored data that next reads in
// parts of at most PartSize bytes, in order. An empty part or pgx.ErrNoRows
// is the end. The reader holds one part and one window, for data of each
// size (Spec 3.5.5). A larger part would cost more than its size: the
// database client reads a row into a buffer of the next power of two, and
// the connection keeps this buffer until it reads another row.
func ReadParts(next func() ([]byte, error)) (io.ReadCloser, error) {
	dec, err := newZstdReader(&partReader{next: next})
	if err != nil {
		return nil, err
	}
	return dec.IOReadCloser(), nil
}

type partReader struct {
	next func() ([]byte, error)
	cur  []byte
}

func (r *partReader) Read(b []byte) (int, error) {
	if len(r.cur) == 0 {
		var err error
		r.cur = nil // the last part must go before the next one comes
		if r.cur, err = r.next(); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		if len(r.cur) == 0 {
			return 0, io.EOF
		}
	}
	n := copy(b, r.cur)
	r.cur = r.cur[n:]
	return n, nil
}
