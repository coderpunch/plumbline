package jobapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/klauspost/compress/gzip"
)

// uploadBody is the decoded body of a PUT (Spec 7.5). It checks
// Content-Encoding at the first read, so the refusals of the upload rules
// keep their order: the 409 checks come before 415 (repository cache checks
// 1 to 4). It counts and hashes the decoded bytes, and it fails with
// ErrTooLarge as soon as the decoded size passes max: the limit applies to
// the decoded size, also as a guard against a compression bomb.
type uploadBody struct {
	raw      io.Reader
	encoding string
	max      int64 // < 0: no limit (the debug log: the store cuts it)
	dec      io.Reader
	gz       *gzip.Reader
	started  bool
	err      error
	n        int64
	sum      hash.Hash
}

func newUploadBody(raw io.Reader, contentEncoding string, max int64) *uploadBody {
	return &uploadBody{raw: raw, encoding: contentEncoding, max: max, sum: sha256.New()}
}

// encodingOK reports whether a Content-Encoding value is accepted: absent,
// identity or gzip (Spec 7.5, Spec 6.2).
func encodingOK(v string) (gzip bool, ok bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "identity":
		return false, true
	case "gzip", "x-gzip":
		return true, true
	default:
		return false, false
	}
}

func (b *uploadBody) start() error {
	b.started = true
	gz, ok := encodingOK(b.encoding)
	if !ok {
		return ErrUnsupportedEncoding
	}
	if !gz {
		b.dec = b.raw
		return nil
	}
	r, err := gzip.NewReader(b.raw)
	if err != nil {
		if errors.Is(err, io.EOF) {
			// An empty gzip body: an empty upload.
			b.dec = bytes.NewReader(nil)
			return nil
		}
		return invalidBody{msg: "the gzip stream does not decode"}
	}
	b.gz = r
	b.dec = r
	return nil
}

func (b *uploadBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if !b.started {
		if err := b.start(); err != nil {
			b.err = err
			return 0, err
		}
	}
	if b.max >= 0 && int64(len(p)) > b.max-b.n+1 {
		p = p[:b.max-b.n+1]
	}
	n, err := b.dec.Read(p)
	b.n += int64(n)
	b.sum.Write(p[:n])
	if b.max >= 0 && b.n > b.max {
		b.err = ErrTooLarge
		return n, b.err
	}
	if err != nil && !errors.Is(err, io.EOF) {
		if b.gz != nil {
			b.err = invalidBody{msg: "the gzip stream does not decode"}
		} else {
			b.err = fmt.Errorf("jobapi: read the request body: %w", err)
		}
		return n, b.err
	}
	return n, err
}

// readBody reads all of r, at most max bytes; more give ErrTooLarge. The
// buffer has its full size from the start: a buffer that grows holds the
// bytes two times during each copy, above the reservation of the upload
// (Spec 7.5).
func readBody(r io.Reader, max int64) ([]byte, error) {
	buf := make([]byte, max+1)
	n := 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if int64(n) > max {
		return nil, ErrTooLarge
	}
	return buf[:n], nil
}

// hashMatches compares the header Plumbline-Content-SHA256 with the
// SHA-256 of the decoded body (Spec 7.5 "Content hash"). The header is
// lowercase hex; the compare ignores case and space.
func hashMatches(header string, sum []byte) bool {
	h := strings.ToLower(strings.TrimSpace(header))
	return h != "" && h == hex.EncodeToString(sum)
}
