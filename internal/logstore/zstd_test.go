package logstore

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/klauspost/compress/zstd"

	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// parts gives b in parts of n bytes to ReadParts.
func parts(b []byte, n int) func() ([]byte, error) {
	return func() ([]byte, error) {
		if len(b) == 0 {
			return nil, pgx.ErrNoRows
		}
		p := b[:min(n, len(b))]
		b = b[len(p):]
		return p, nil
	}
}

// TestReadPartsWindow checks Spec 3.5.5: a reader takes stored data with a
// window of up to 8 MiB, the window of the default encoder, and refuses a
// larger window before it reserves the memory for it.
func TestReadPartsWindow(t *testing.T) {
	want := noise(3 << 20)
	for _, c := range []struct {
		window int
		ok     bool
	}{{1 << 20, true}, {8 << 20, true}, {16 << 20, false}} {
		var b bytes.Buffer
		// The writer does not know the size, so the frame names the window.
		w, err := zstd.NewWriter(&b, zstd.WithWindowSize(c.window))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, struct{ io.Reader }{bytes.NewReader(want)}); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		rc, err := ReadParts(parts(b.Bytes(), 1000))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		if c.ok && (err != nil || !bytes.Equal(got, want)) {
			t.Errorf("window %d: %d bytes, %v", c.window, len(got), err)
		}
		if !c.ok && !errors.Is(err, zstd.ErrWindowSizeExceeded) {
			t.Errorf("window %d: %d bytes, %v; want %v", c.window, len(got), err, zstd.ErrWindowSizeExceeded)
		}
		_ = rc.Close()
	}
}

// TestReadPartsMemory checks Spec 3.5.5: a reader holds one window and less
// than 1.5 MiB more, also with the largest window that it takes. The text
// compresses to the half: its blocks need more memory than random bytes.
func TestReadPartsMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	for _, window := range []int{ZstdWindow, maxZstdWindow} {
		stored := func() []byte {
			var b bytes.Buffer
			w, err := zstd.NewWriter(&b, zstd.WithWindowSize(window))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(w, struct{ io.Reader }{bytes.NewReader(text(12 << 20))}); err != nil {
				t.Fatal(err)
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			return b.Bytes()
		}()
		base := logstoretest.LiveHeap()
		rc, err := ReadParts(parts(stored, PartSize))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.CopyN(io.Discard, rc, 10<<20); err != nil {
			t.Fatal(err)
		}
		held := logstoretest.LiveHeap() - base
		t.Logf("window %s: held %s", mib(int64(window)), mib(held))
		if held > int64(window)+3<<19 {
			t.Errorf("the reader of a window of %s holds %s", mib(int64(window)), mib(held))
		}
		if n, err := io.Copy(io.Discard, rc); n != 2<<20 || err != nil {
			t.Errorf("the rest: %d bytes, %v", n, err)
		}
		_ = rc.Close()
	}
}

// TestReadPartsErrors: the end of the parts is the end of the data only at
// the end of a frame, and an error of the source is the error of the read.
func TestReadPartsErrors(t *testing.T) {
	enc, err := NewZstdWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	frame := enc.EncodeAll(noise(100), nil)
	read := func(next func() ([]byte, error)) (int, error) {
		rc, err := ReadParts(next)
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		return len(b), err
	}
	if n, err := read(parts(nil, 1)); n != 0 || err != nil {
		t.Errorf("no part: %d bytes, %v", n, err)
	}
	if n, err := read(parts(append(bytes.Clone(frame), frame...), 7)); n != 200 || err != nil {
		t.Errorf("two frames: %d bytes, %v", n, err)
	}
	if _, err := read(parts(frame[:len(frame)-1], 7)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a missing part: %v", err)
	}
	broken := errors.New("the database is gone")
	first := true
	if _, err := read(func() ([]byte, error) {
		if first {
			first = false
			return frame, nil
		}
		return nil, broken
	}); !errors.Is(err, broken) {
		t.Errorf("an error of the source: %v", err)
	}
}
