package logstore

import (
	"bytes"
	"fmt"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// chunkWriters returns n writers that share an encoder, as the captures of
// the controller do.
func chunkWriters(t *testing.T, n int, secrets ...string) []*ChunkWriter {
	t.Helper()
	enc, err := NewChunkEncoder()
	if err != nil {
		t.Fatal(err)
	}
	cfg := ChunkWriterConfig{JobID: uuid.New(), Attempt: 1, Encoder: enc}
	for _, s := range secrets {
		cfg.Secrets = append(cfg.Secrets, []byte(s))
	}
	out := make([]*ChunkWriter, n)
	for i := range out {
		if out[i], err = NewChunkWriter(cfg); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// TestChunkEncoderShared (Spec 5.11.1 "Memory"): the writers of 50 jobs work
// at the same time with one encoder. Each chunk has the lines of its own job.
// After a flush, a writer holds no buffer, and the encoder has its small
// window (the default of the library needs 10 MiB).
func TestChunkEncoderShared(t *testing.T) {
	heap := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := heap()
	writers := chunkWriters(t, 50, "s3cret-x")
	var wg sync.WaitGroup
	for i, w := range writers {
		wg.Go(func() {
			const lines = 8000 // a chunk of about 200 KiB
			want := strings.Repeat(fmt.Sprintf("job %d has **redacted**\n", i), lines)
			for range 5 {
				for range lines {
					w.WriteLine(time.Now(), fmt.Appendf(nil, "job %d has s3cret-x", i))
				}
				c, _ := w.Flush()
				if got := decodeRows(t, c.Rows[0].Data); got != want {
					t.Errorf("job %d: a chunk of %d bytes is not its text of %d bytes", i, len(got), len(want))
					return
				}
			}
		})
	}
	wg.Wait()
	if used := heap() - before; used > 5<<19 {
		t.Errorf("50 writers hold %d bytes between two flushes, want at most 2.5 MiB", used)
	}
	runtime.KeepAlive(writers)
}

// TestChunkRowsHoldTheirBytes (Spec 5.11.1 "Memory"): a chunk that waits for
// the database holds its compressed bytes and not a buffer of the size of
// its text.
func TestChunkRowsHoldTheirBytes(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for _, random := range []bool{false, true} {
		w := chunkWriters(t, 1)[0]
		for range 1000 {
			line := bytes.Repeat([]byte("x"), 4000)
			for i := 0; random && i < len(line); i++ {
				line[i] = byte(32 + rng.IntN(224))
			}
			w.WriteLine(time.Now(), line)
		}
		c, _ := w.Flush()
		if len(c.Rows) < 15 {
			t.Fatalf("%d rows, want a row for each 256 KiB", len(c.Rows))
		}
		for _, r := range c.Rows {
			// The allocator of Go rounds a large size up to a page of 8 KiB.
			if n := len(r.Data); cap(r.Data) > n+min(n, 8<<10)+64 {
				t.Errorf("random %t, chunk %d: a buffer of %d bytes for %d bytes", random, r.Seq, cap(r.Data), n)
			}
		}
	}
}

// TestRedactMemory (Spec 5.11.1 "Memory"): a line of 1 MiB can have a secret
// in each place. The writer keeps no list of these places.
func TestRedactMemory(t *testing.T) {
	w := chunkWriters(t, 1, "s3cret-x", "token-ab")[0]
	line := bytes.Repeat([]byte("s3cret-xtoken-ab"), DefaultLineBytes/16)
	write := func() uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		w.WriteLine(time.Now(), line)
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	write() // the buffers of the encoder
	if n := write(); n > 512<<10 {
		t.Errorf("a line with %d secrets allocates %d bytes", len(line)/8, n)
	}
	c, _ := w.Flush()
	if got := decodeRows(t, c.Rows[1].Data); got != strings.Repeat(Redacted, DefaultLineBytes/len(Redacted)+1)[:DefaultLineBytes]+"\n" {
		t.Error("the line is not redacted and cut at 1 MiB")
	}
}

// TestRedactRuns compares appendRedacted with the rule of Spec 5.11.1 in its
// direct form: all places of all values, each run of overlapping places is
// one **redacted**.
func TestRedactRuns(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	word := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = "ab"[rng.IntN(2)]
		}
		return b
	}
	for range 20000 {
		text := word(rng.IntN(40))
		secrets := make([][]byte, rng.IntN(4))
		for i := range secrets {
			secrets[i] = word(rng.IntN(7))
		}
		type place struct{ start, end int }
		var places []place
		for _, s := range secrets {
			for i := 0; len(s) > 0 && i+len(s) <= len(text); i++ {
				if bytes.HasPrefix(text[i:], s) {
					places = append(places, place{i, i + len(s)})
				}
			}
		}
		slices.SortFunc(places, func(x, y place) int { return x.start - y.start })
		var want []byte
		done := 0
		for i := 0; i < len(places); {
			run := places[i]
			for i++; i < len(places) && places[i].start < run.end; i++ {
				run.end = max(run.end, places[i].end)
			}
			want = append(append(want, text[done:run.start]...), Redacted...)
			done = run.end
		}
		want = append(want, text[done:]...)
		if got := appendRedacted(nil, text, secrets, math.MaxInt); !bytes.Equal(got, want) {
			t.Fatalf("text %q, secrets %q: %q, want %q", text, secrets, got, want)
		}
		limit := rng.IntN(60)
		if got := appendRedacted(nil, text, secrets, limit); !bytes.Equal(got, want[:min(limit, len(want))]) {
			t.Fatalf("text %q, secrets %q, limit %d: %q, want the start of %q", text, secrets, limit, got, want)
		}
	}
}

// TestWritePart (Spec 5.11.1, Spec 11.3.2 rule 10): the end of a line whose
// rest is missing can be a part of a secret; it is not stored.
func TestWritePart(t *testing.T) {
	const secret = "0123456789abcdef"
	for _, tc := range []struct{ in, want string }{
		{"the value is 0123456789abcde", "the value is \n"},
		{"the value is 0123456789abcdef and some more text", "the value is **redacted** and\n"},
		{"0123456", ""},
		{strings.Repeat("x", DefaultLineBytes) + secret[:15], strings.Repeat("x", DefaultLineBytes) + "\n"},
		{strings.Repeat("x", DefaultLineBytes) + secret, strings.Repeat("x", DefaultLineBytes-3) + "\n"},
	} {
		w := chunkWriters(t, 1, secret)[0]
		if w.LineLimit() != DefaultLineBytes+15 {
			t.Fatalf("LineLimit = %d", w.LineLimit())
		}
		w.WritePart(time.Now(), []byte(tc.in))
		got := ""
		if c, ok := w.Flush(); ok {
			got = decodeRows(t, c.Rows[0].Data)
		}
		if got != tc.want {
			t.Errorf("a part of %d bytes gives %d bytes, want %d", len(tc.in), len(got), len(tc.want))
		}
	}
}
