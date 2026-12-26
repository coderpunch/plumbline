package logstore

import (
	"errors"
	"fmt"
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
	return decodeParts(&partReader{next: next})
}

func decodeParts(r *partReader) (io.ReadCloser, error) {
	dec, err := newZstdReader(r)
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
			// No error of the database may look like the end of the data. For a
			// lost connection pgx gives io.ErrUnexpectedEOF, which the decoder
			// takes as the end when a frame starts. For a new connection that
			// ends before its TLS handshake pgx wraps io.EOF, and the callers
			// find the end with errors.Is.
			if errors.Is(err, io.EOF) {
				err = errors.New(err.Error())
			}
			return 0, fmt.Errorf("logstore: read a part: %w", err)
		}
		if len(r.cur) == 0 {
			return 0, io.EOF
		}
	}
	n := copy(b, r.cur)
	r.cur = r.cur[n:]
	return n, nil
}

// readFrames is ReadParts for data with more than one zstd frame. first is
// true for the first part of a frame. Each frame has a decoder of its own: a
// decoder that comes to a frame with a larger window keeps the old window
// until it has the new one.
func readFrames(next func() (part []byte, first bool, err error)) (io.ReadCloser, error) {
	r := &frameReader{next: next}
	return r, r.open()
}

type frameReader struct {
	next  func() (part []byte, first bool, err error)
	frame io.ReadCloser
	start []byte // the first part of the next frame; nil: frame is the last one
}

func (r *frameReader) Read(b []byte) (int, error) {
	for {
		n, err := r.frame.Read(b)
		if !errors.Is(err, io.EOF) || r.start == nil {
			return n, err
		}
		_ = r.frame.Close()
		if err = r.open(); n > 0 || err != nil {
			return n, err
		}
	}
}

// open makes the decoder of the frame that starts with start.
func (r *frameReader) open() error {
	frame, err := decodeParts(&partReader{next: r.part, cur: r.start})
	if err == nil {
		r.frame, r.start = frame, nil
	}
	return err
}

// part returns the next part of the frame, and no part when the next frame
// starts.
func (r *frameReader) part() ([]byte, error) {
	if r.start == nil {
		part, first, err := r.next()
		if err != nil || !first {
			return part, err
		}
		r.start = part
	}
	return nil, nil
}

func (r *frameReader) Close() error { return r.frame.Close() }
