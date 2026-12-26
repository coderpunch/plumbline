package publisher

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/events/sinks/kafkasink"
)

// rawChunk returns a chunk of job with n lines of about size bytes; the
// member n of each line is "<id>-<line>".
func rawChunk(t *testing.T, id int64, job uuid.UUID, seq, n, size int) Chunk {
	t.Helper()
	lines := make([]string, n)
	for i := range lines {
		l := fmt.Sprintf(`{"level":30,"n":"%d-%d"`, id, i)
		if pad := size - len(l) - 8; pad > 0 {
			l += `,"p":"` + strings.Repeat("x", pad) + `"`
		}
		lines[i] = l + "}"
	}
	return Chunk{ID: id, JobID: job, Seq: seq, Org: "acme", Repository: "acme/a", Data: frame(t, lines...)}
}

// lineIDs returns the member n of each line of the calls, in order.
func lineIDs(calls [][]events.RawLine) []string {
	var out []string
	for _, call := range calls {
		for _, l := range call {
			n := string(l.Line)
			n = n[strings.Index(n, `"n":"`)+5:]
			out = append(out, n[:strings.IndexByte(n, '"')])
		}
	}
	return out
}

// Spec 7.9 "Raw batches", Spec 10.2.3 (ADR-039): the lines of one read go to
// the sink in calls of at most 5000 lines, and a call ends with the line that
// reaches 1 MiB. Each line goes out one time, in (job_id, seq) order. A chunk
// loses raw_pending after the call with its last line.
func TestRawCallsAreBounded(t *testing.T) {
	st := newStore()
	job := uuid.New()
	st.chunks[1] = rawChunk(t, 1, job, 0, 12000, 0)   // short lines: the line bound
	st.chunks[2] = rawChunk(t, 2, job, 1, 7, 400<<10) // long lines: the byte bound
	st.chunks[3] = rawChunk(t, 3, job, 2, 3, 0)
	st.chunks[4] = Chunk{ID: 4, JobID: job, Seq: 3, Org: "acme", Data: frame(t, "no json")}
	kafka := &fakeSink{name: "kafka"}
	m := newMetrics(t, nil, true)
	p := newPublisher(t, st, config.Events{Sinks: []string{"kafka"}, RawStream: true}, m, kafka)
	lead(t, p, func() bool { st.mu.Lock(); defer st.mu.Unlock(); return len(st.chunks) == 0 })
	for i, call := range kafka.raw {
		size := 0
		for _, l := range call {
			size += len(l.Line)
		}
		if last := len(call[len(call)-1].Line); len(call) > 5000 || size-last >= 1<<20 {
			t.Errorf("call %d: %d lines and %d bytes before its last line, want at most 5000 lines and less than 1 MiB", i, len(call), size-last)
		}
	}
	var want []string
	for _, c := range [][2]int{{1, 12000}, {2, 7}, {3, 3}} {
		for i := range c[1] {
			want = append(want, fmt.Sprintf("%d-%d", c[0], i))
		}
	}
	if got := lineIDs(kafka.raw); !slices.Equal(got, want) {
		t.Errorf("%d lines in %d calls, want %d in the order of the chunks", len(got), len(kafka.raw), len(want))
	}
	if v := testutil.ToFloat64(m.EventsPublished.WithLabelValues("raw", "kafka")); int(v) != len(want) {
		t.Errorf("published{raw,kafka} = %v, want %d", v, len(want))
	}
	// Chunk 1 ends in the third call: 5000, 5000, then its last 2000 lines
	// with the three long lines of chunk 2 that reach 1 MiB. The other
	// chunks end in the last call.
	if fmt.Sprint(st.rawAcks) != "[[1] [2 3 4]]" {
		t.Errorf("acks %v, want [[1] [2 3 4]]", st.rawAcks)
	}
}

// Spec 7.9 "Raw batches" (U-25): a chunk
// loses raw_pending after the call with its last line; after a failed call
// the publisher sends only the chunks again that are not complete.
func TestRawFailureKeepsCompleteChunks(t *testing.T) {
	for _, c := range []struct {
		name         string
		one, two     int // the lines of chunk 1 and chunk 2
		failCall     int
		calls, acks  string
		resentFirst  string // the first line of the call after the failed one
		resentChunks string
	}{
		{"a chunk across calls", 5000, 6000, 2,
			// 5000 (chunk 1), 5000 and the failed 1000 of chunk 2, then chunk 2 again.
			"[5000 5000 1000 5000 1000]", "[[1] [2]]", "2-0", "chunk 2"},
		{"a chunk that ends with its call", 5000, 10, 1,
			// The last line of chunk 1 ends the first call: chunk 1 is
			// complete after it, and only chunk 2 is sent again.
			"[5000 10 10]", "[[1] [2]]", "2-0", "chunk 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := newStore()
			job := uuid.New()
			st.chunks[1] = rawChunk(t, 1, job, 0, c.one, 0)
			st.chunks[2] = rawChunk(t, 2, job, 1, c.two, 0)
			kafka := &fakeSink{name: "kafka", errFor: func(n int) error {
				if n == c.failCall {
					return &events.SinkError{Code: events.CodeTimeout, Err: errors.New("down")}
				}
				return nil
			}}
			p := newPublisher(t, st, config.Events{Sinks: []string{"kafka"}, RawStream: true}, newMetrics(t, nil, true), kafka)
			lead(t, p, func() bool { st.mu.Lock(); defer st.mu.Unlock(); return len(st.chunks) == 0 })
			var lens []int
			for _, call := range kafka.raw {
				lens = append(lens, len(call))
			}
			if fmt.Sprint(lens) != c.calls {
				t.Errorf("lines of the calls %v, want %s", lens, c.calls)
			}
			if fmt.Sprint(st.rawAcks) != c.acks {
				t.Errorf("acks %v, want %s", st.rawAcks, c.acks)
			}
			if len(kafka.raw) <= c.failCall+1 {
				t.Fatalf("%d calls, want a call after the failed call %d", len(kafka.raw), c.failCall)
			}
			if got := lineIDs(kafka.raw[c.failCall+1 : c.failCall+2]); len(got) == 0 || got[0] != c.resentFirst {
				t.Errorf("the call after the failure starts with line %v, want %s (only %s again)", got[:min(1, len(got))], c.resentFirst, c.resentChunks)
			}
		})
	}
}

// Spec 7.9 "Raw batches", "Pacing": a read that ends at the byte bound has
// fewer chunks than a full batch, but more can wait; it is a full read, so
// the loop reads again without the idle wait (here one hour).
func TestRawReadAtByteBoundGoesOn(t *testing.T) {
	st := newStore()
	job := uuid.New()
	for i := range 12 {
		c := rawChunk(t, int64(i+1), job, i, 1, 0)
		// A skippable frame of zstd makes the stored data 1 MiB long.
		c.Data = append(c.Data, 0x50, 0x2a, 0x4d, 0x18, 0, 0, 0x10, 0)
		c.Data = append(c.Data, make([]byte, 1<<20)...)
		st.chunks[c.ID] = c
	}
	kafka := &fakeSink{name: "kafka"}
	p := newPublisher(t, st, config.Events{Sinks: []string{"kafka"}, RawStream: true}, nil, kafka)
	p.o.Idle = time.Hour
	lead(t, p, func() bool { st.mu.Lock(); defer st.mu.Unlock(); return len(st.chunks) == 0 })
	if st.rawReads < 2 {
		t.Errorf("%d reads, want one for each 8 MiB", st.rawReads)
	}
	if got := lineIDs(kafka.raw); len(got) != 12 {
		t.Errorf("%d lines, want 12", len(got))
	}
}

// heapProducer accepts each record and measures the live heap at each call
// of the sink, above the base.
type heapProducer struct {
	mu         sync.Mutex
	base, peak uint64
	records    int
}

func (h *heapProducer) ProduceSync(_ context.Context, rs ...*kgo.Record) kgo.ProduceResults {
	h.mu.Lock()
	defer h.mu.Unlock()
	var m runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m)
	h.peak = max(h.peak, m.HeapAlloc-min(m.HeapAlloc, h.base))
	h.records += len(rs)
	out := make(kgo.ProduceResults, len(rs))
	for i, r := range rs {
		out[i].Record = r
	}
	return out
}
func (*heapProducer) Flush(context.Context) error { return nil }
func (*heapProducer) Close()                      {}

// printable returns n bytes of random letters and digits: JSON text that
// zstd does not compress much.
func printable(n int) string {
	const set = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = set[rand.IntN(len(set))]
	}
	return string(b)
}

// Spec 10.2.3, Spec 7.9 "Raw batches" (ADR-039): the memory of the raw stream
// does not grow with the content of the lines, which the code of a job
// writes. Each case is one read of 20 chunks (the batch) with the kafka sink:
// chunks full of the shortest lines that pass, lines of 1 MiB with many
// members org, and lines of 1 MiB whose key candidate has bytes that are not
// UTF-8. A read of lines that do not compress ends at 8 MiB of stored data;
// the stored data of its chunks counts here too. The live heap at each call
// of the sink stays below 16 MiB above the base (before the bounds: 270 MiB
// for 20 chunks of short lines, about 690 bytes for each line).
func TestRawMemory(t *testing.T) {
	const (
		mib   = 1 << 20
		batch = 20 // DefaultRawBatch (TestDefaults)
	)
	short := slices.Repeat([]string{`{"level":30}`}, (256<<10)/13) // one chunk of 256 KiB
	for _, tc := range []struct {
		name      string
		lines     func() []string // the lines of one chunk
		byteBound bool            // the read ends at 8 MiB of stored data
		low       uint64          // the measurement sees at least this
	}{
		{"short lines", func() []string { return short }, false, mib},
		{"members org", func() []string {
			return []string{`{"level":30,"m":"` + strings.Repeat("x", mib/2) + `"` + strings.Repeat(`,"org":1`, mib/2/8) + `}`}
		}, false, mib / 2},
		// Each result is short, so one call takes all 20 lines: a result that
		// keeps the buffer of its input line holds 20 MiB.
		{"only members org", func() []string {
			return []string{`{"level":30` + strings.Repeat(`,"org":1`, mib/8-2) + `}`}
		}, false, 0},
		{"key", func() []string { return []string{`{"level":30,"repository":"` + strings.Repeat("\xff", mib-32) + `"}`} }, false, mib / 2},
		{"lines that do not compress", func() []string { return []string{`{"level":30,"m":"` + printable(mib-32) + `"}`} }, true, mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m runtime.MemStats
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&m)
			h := &heapProducer{base: m.HeapAlloc}
			sink, err := kafkasink.New(kafkasink.Options{Producer: h, KeyCandidates: []string{"repository"}})
			if err != nil {
				t.Fatal(err)
			}
			p := newPublisher(t, newStore(), config.Events{Sinks: []string{"kafka"}, RawStream: true}, nil, sink)
			// One read as the store returns it: up to 20 chunks, each with
			// its own stored data, up to the chunk that reaches 8 MiB. The
			// store gives the stored data in a buffer of its length; the
			// encoder of frame leaves a larger one.
			var chunks []Chunk
			lines := 0
			for i := 0; i < batch && rawSize(chunks) < rawReadBytes; i++ {
				l := tc.lines()
				lines += len(l)
				chunks = append(chunks, Chunk{ID: int64(i + 1), JobID: uuid.New(), Org: strings.Repeat("o", 39), Repository: "acme/a", Data: bytes.Clone(frame(t, l...))})
			}
			if tc.byteBound != (len(chunks) < batch) {
				t.Fatalf("%d chunks with %d bytes of stored data: the read does not end as the case wants", len(chunks), rawSize(chunks))
			}
			if ok, err := p.sendRaw(context.Background(), fence, chunks); !ok || err != nil {
				t.Fatal(ok, err)
			}
			if h.records != lines {
				t.Errorf("%d records, want %d", h.records, lines)
			}
			if h.peak < tc.low || h.peak > 16*mib {
				t.Errorf("live heap %d KiB above the base, want %d KiB to 16 MiB", h.peak>>10, tc.low>>10)
			}
			t.Logf("live heap at the peak: %d KiB for %d lines", h.peak>>10, h.records)
		})
	}
}
