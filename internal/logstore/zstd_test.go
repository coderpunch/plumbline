package logstore

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"testing/iotest"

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

// frames gives each frame in parts of n bytes to readFrames.
func frames(all [][]byte, n int) func() ([]byte, bool, error) {
	next := parts(nil, n)
	return func() (part []byte, first bool, err error) {
		if part, err = next(); err != nil && len(all) > 0 {
			next, all, first = parts(all[0], n), all[1:], true
			part, err = next()
		}
		return bytes.Clone(part), first, err
	}
}

// TestReadFramesMemory checks Spec 3.5.5: the reader of the stdout holds one
// window, also when each chunk needs a larger one than the chunk before.
// With one processor and this limit of the garbage, each new window starts a
// collection, which also counts the old window if it still lives.
func TestReadFramesMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer debug.SetGCPercent(debug.SetGCPercent(1))
	const n = 10
	var smaller, larger [][]byte
	func() {
		enc, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatal(err)
		}
		for i := range n { // the window is as large as the text
			smaller = append(smaller, enc.EncodeAll(text(ZstdWindow-i), nil))
			larger = append(larger, enc.EncodeAll(text(ZstdWindow-n+i), nil))
		}
	}()
	for _, c := range []struct {
		name string
		all  [][]byte
	}{{"smaller", smaller}, {"larger", larger}} {
		base := logstoretest.LiveHeap()
		rc, err := readFrames(frames(c.all, PartSize))
		if err != nil {
			t.Fatal(err)
		}
		var peak int64
		size, buf := 0, make([]byte, 32<<10)
		for err == nil {
			var k int
			k, err = rc.Read(buf)
			size += k
			peak = max(peak, logstoretest.LastHeap()-base)
		}
		if err != io.EOF || size < n*(ZstdWindow-n) {
			t.Fatalf("%s frames: %d bytes, %v", c.name, size, err)
		}
		t.Logf("%s frames: peak %s", c.name, mib(peak))
		if peak > ZstdWindow+3<<19 {
			t.Errorf("%s frames: the reader holds %s", c.name, mib(peak))
		}
		_ = rc.Close()
	}
}

// TestReadFramesEnd: the last bytes of a frame can come together with its
// end (the contract of io.Reader).
func TestReadFramesEnd(t *testing.T) {
	enc, err := NewZstdWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &frameReader{
		next:  func() ([]byte, bool, error) { return nil, false, pgx.ErrNoRows },
		frame: io.NopCloser(iotest.DataErrReader(strings.NewReader("first "))),
		start: enc.EncodeAll([]byte("second"), nil),
	}
	if b, err := io.ReadAll(r); string(b) != "first second" || err != nil {
		t.Errorf("read %q, %v", b, err)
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
	// io.ErrUnexpectedEOF is the error of pgx for a lost connection. The
	// zstd decoder takes this value at the start of a frame as the end.
	for _, broken := range []error{errors.New("the database is gone"), io.ErrUnexpectedEOF} {
		for _, c := range []struct {
			name   string
			before []byte
		}{
			{"before the first part", nil},
			{"inside a frame", frame[:50]},
			{"between two frames", frame},
		} {
			before := c.before
			if _, err := read(func() (part []byte, err error) {
				if part, before = before, nil; part == nil {
					err = broken
				}
				return part, err
			}); !errors.Is(err, broken) {
				t.Errorf("the error %q %s: %v", broken, c.name, err)
			}
		}
		// pgx can have the values of a row and then lose the connection.
		rc, err := readFrames(func() ([]byte, bool, error) { return frame, true, broken })
		if err != nil {
			t.Fatal(err)
		}
		if n, err := rc.Read(nil); n != 0 || err != nil {
			t.Errorf("a read of no bytes: %d bytes, %v", n, err)
		}
		if n, err := io.Copy(io.Discard, rc); n != 0 || !errors.Is(err, broken) {
			t.Errorf("the error %q with the first part of a frame: %d bytes, %v", broken, n, err)
		}
		_ = rc.Close()
	}
}
