package jobapi

import (
	"bytes"
	"errors"
	"io"

	"github.com/klauspost/compress/zstd"
)

// spool is an upload body that was read before the write of the upload
// (Spec 7.5): the first max bytes, zstd-compressed in memory, and whether
// the body had more. The write then reads a local copy, so no connection
// and no transaction waits for the client (Spec 3.1.1, Spec 7.1).
//
// Design choice: the copy is in memory, compressed, and not in a file: the
// /tmp of the Plumbline Pods is an emptyDir of 64 MiB (chart), below the
// initial limits.uploads.logMaxBytes of 128 MiB. A JSON Lines debug log
// compresses well.
type spool struct {
	data      []byte
	truncated bool
}

// spoolWindow bounds the memory of the encoder and the decoder of a spool.
const spoolWindow = 1 << 20

// spoolBody reads the first max bytes of r and probes one more byte, as the
// log store does (the store keeps the first part up to the limit and
// records the cut, Spec 3.5.4).
func spoolBody(r io.Reader, max int64) (*spool, error) {
	var buf bytes.Buffer
	enc, err := zstd.NewWriter(&buf, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedFastest),
		zstd.WithWindowSize(spoolWindow))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(enc, io.LimitReader(r, max)); err != nil {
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
	return &spool{data: buf.Bytes(), truncated: m > 0}, nil
}

// reader returns the spooled bytes.
func (s *spool) reader() (io.ReadCloser, error) {
	dec, err := zstd.NewReader(bytes.NewReader(s.data), zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(spoolWindow))
	if err != nil {
		return nil, err
	}
	return dec.IOReadCloser(), nil
}
