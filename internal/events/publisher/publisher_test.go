package publisher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/events/sinks/logsink"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// fakeStore is an in-memory Store: the rows of event_outbox and the
// chunks with raw_pending.
type fakeStore struct {
	mu       sync.Mutex
	rows     map[int64]*fakeRow
	chunks   map[int64]Chunk
	acks     map[string][][]int64 // sink -> the id lists of AckTyped
	fails    []string             // "sink:code:ids"
	rawAcks  [][]int64
	cleanups []string
	rawReads int
	notLead  bool // each fenced write fails the fence
	dropped  Dropped

	bounds        Bounds   // the result of Bounds
	boundsErrs    int      // the next calls of Bounds that fail
	boundsReads   int      // the calls of Bounds
	cleanupBounds []Bounds // the bounds of each Cleanup
	cleanupErrs   []error  // the errors of the next calls of Cleanup
	calls         []string // the order of the Bounds and Cleanup calls
}

type fakeRow struct {
	sinks    []string
	attempts int
	lastErr  string
}

func newStore() *fakeStore {
	return &fakeStore{rows: map[int64]*fakeRow{}, chunks: map[int64]Chunk{}, acks: map[string][][]int64{}}
}

func (s *fakeStore) addRows(n int, sinks ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := 0; i < n; i++ {
		s.rows[int64(len(s.rows)+1)] = &fakeRow{sinks: slices.Clone(sinks)}
	}
}

func (s *fakeStore) ReadTyped(_ context.Context, sink string, limit int) ([]Row, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []int64
	for id, r := range s.rows {
		if slices.Contains(r.sinks, sink) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var out []Row
	for _, id := range ids[:min(limit, len(ids))] {
		out = append(out, Row{ID: id, Event: events.TypedEvent{ID: strconv.FormatInt(id, 10), Type: events.TypeJobQueued,
			SchemaVersion: 1, Data: json.RawMessage(`{}`), Key: "acme/one"}})
	}
	return out, nil
}

func (s *fakeStore) AckTyped(_ context.Context, _ leader.Fence, sink string, ids []int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notLead {
		return leader.ErrNotLeader
	}
	s.acks[sink] = append(s.acks[sink], slices.Clone(ids))
	for _, id := range ids {
		r := s.rows[id]
		r.sinks = slices.DeleteFunc(r.sinks, func(x string) bool { return x == sink })
		r.attempts++
	}
	return nil
}

func (s *fakeStore) FailTyped(_ context.Context, _ leader.Fence, sink string, ids []int64, code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notLead {
		return leader.ErrNotLeader
	}
	s.fails = append(s.fails, fmt.Sprintf("%s:%s:%v", sink, code, ids))
	for _, id := range ids {
		s.rows[id].attempts++
		s.rows[id].lastErr = code
	}
	return nil
}

func (s *fakeStore) DropTyped(_ context.Context, _ leader.Fence, sink string, ids []int64, code string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		r := s.rows[id]
		r.sinks = slices.DeleteFunc(r.sinks, func(x string) bool { return x == sink })
		r.lastErr = code
	}
	return int64(len(ids)), nil
}

func (s *fakeStore) ReadRaw(_ context.Context, limit int, _ time.Duration) ([]Chunk, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rawReads++
	var ids []int64
	for id := range s.chunks {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var out []Chunk
	for _, id := range ids[:min(limit, len(ids))] {
		out = append(out, s.chunks[id])
		if rawSize(out) >= rawReadBytes { // as PGStore.ReadRaw
			break
		}
	}
	return out, nil
}

func (s *fakeStore) AckRaw(_ context.Context, _ leader.Fence, ids []int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notLead {
		return 0, leader.ErrNotLeader
	}
	s.rawAcks = append(s.rawAcks, slices.Clone(ids))
	var n int64
	for _, id := range ids {
		if _, ok := s.chunks[id]; ok {
			delete(s.chunks, id)
			n++
		}
	}
	return n, nil
}

var errBounds = errors.New("injected bounds failure")

func (s *fakeStore) Bounds(context.Context) (Bounds, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.boundsReads++
	if s.boundsErrs > 0 {
		s.boundsErrs--
		s.calls = append(s.calls, "bounds failed")
		return Bounds{}, errBounds
	}
	s.calls = append(s.calls, "bounds")
	return s.bounds, nil
}

func (s *fakeStore) Cleanup(_ context.Context, _ leader.Fence, b Bounds, typed []string, rawOn bool) (Dropped, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notLead {
		return Dropped{}, leader.ErrNotLeader
	}
	s.cleanups = append(s.cleanups, fmt.Sprintf("%v raw=%v", typed, rawOn))
	s.cleanupBounds = append(s.cleanupBounds, b)
	s.calls = append(s.calls, "cleanup")
	if len(s.cleanupErrs) > 0 {
		err := s.cleanupErrs[0]
		s.cleanupErrs = s.cleanupErrs[1:]
		return Dropped{}, err
	}
	return s.dropped, nil
}

func (s *fakeStore) pending(sink string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.rows {
		if slices.Contains(r.sinks, sink) {
			n++
		}
	}
	return n
}

// fakeSink records the calls; errFor gives the error of call n (0-based).
type fakeSink struct {
	name   string
	mu     sync.Mutex
	typed  [][]events.TypedEvent
	raw    [][]events.RawLine
	errFor func(n int) error
	closed bool
}

func (f *fakeSink) Name() string { return f.name }
func (f *fakeSink) PublishTyped(_ context.Context, evs []events.TypedEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(f.typed) + len(f.raw)
	f.typed = append(f.typed, evs)
	if f.errFor != nil {
		return f.errFor(n)
	}
	return nil
}
func (f *fakeSink) PublishRaw(_ context.Context, lines []events.RawLine) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := len(f.typed) + len(f.raw)
	f.raw = append(f.raw, lines)
	if f.errFor != nil {
		return f.errFor(n)
	}
	return nil
}
func (f *fakeSink) Close(context.Context) error { f.closed = true; return nil }
func (f *fakeSink) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.typed) + len(f.raw)
}

func newMetrics(t *testing.T, sinks []string, raw bool) *metrics.API {
	t.Helper()
	m, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{Sinks: sinks, RawStream: raw})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

var fence = leader.Fence{Lease: leader.LeaseEvents, Holder: "api-0/0123456789abcdef", Epoch: 3}

func newPublisher(t *testing.T, st Store, ev config.Events, m *metrics.API, sinks ...events.Sink) *Publisher {
	t.Helper()
	p, err := New(Options{Store: st, Lease: &fakeLease{}, Sinks: sinks, Events: ev, Metrics: m,
		Idle: 5 * time.Millisecond, BackoffMin: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
		jitter: func(d time.Duration) time.Duration { return d }})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// lead runs p.Lead until cond holds (or 5 s pass) and stops the term.
func lead(t *testing.T, p *Publisher, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.Lead(ctx, leader.Term{Take: leader.Take{Fence: fence}}) }()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatal("condition not reached")
		}
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	<-done
}

// Spec 7.9 "Publisher" steps 1 to 3: each configured sink reads up to 500
// rows by id; the http sink gets one call per slice of batchMaxEvents rows,
// the other sinks one call for the 500 rows; an accepted call removes the
// sink from pending_sinks of its rows. A full batch loops at once.
func TestTypedLoops(t *testing.T) {
	st := newStore()
	st.addRows(1203, "log", "http")
	logS, httpS := &fakeSink{name: "log"}, &fakeSink{name: "http"}
	ev := config.Events{Sinks: []string{"log", "http"}, Typed: true, HTTP: config.EventsHTTP{BatchMaxEvents: 100}}
	m := newMetrics(t, []string{"log", "http"}, false)
	p := newPublisher(t, st, ev, m, logS, httpS)
	lead(t, p, func() bool { return st.pending("log") == 0 && st.pending("http") == 0 })
	if st.cleanups[0] != "[log http] raw=false" {
		t.Errorf("cleanup %v", st.cleanups)
	}
	logCalls := len(logS.typed)
	if logCalls != 3 || len(logS.typed[0]) != 500 || len(logS.typed[2]) != 203 {
		t.Errorf("log calls %d", logCalls)
	}
	if len(httpS.typed) != 13 || len(httpS.typed[0]) != 100 || len(httpS.typed[12]) != 3 {
		t.Errorf("http calls %d", len(httpS.typed))
	}
	if first := st.acks["log"][0]; first[0] != 1 || first[499] != 500 {
		t.Errorf("log acks not by id: %v..", first[:3])
	}
	for _, s := range []string{"log", "http"} {
		if v := testutil.ToFloat64(m.EventsPublished.WithLabelValues("typed", s)); v != 1203 {
			t.Errorf("published{typed,%s} = %v", s, v)
		}
	}
}

// Spec 7.9 "Pacing" and "Failure records": a failed call records attempts
// and last_error (the code) for its rows, counts the code, waits with the
// backoff, and sends the rows again.
func TestTypedFailureAndRetry(t *testing.T) {
	st := newStore()
	st.addRows(3, "http")
	s := &fakeSink{name: "http", errFor: func(n int) error {
		if n < 2 {
			return &events.SinkError{Code: "503", Err: errors.New("busy")}
		}
		return nil
	}}
	m := newMetrics(t, []string{"http"}, false)
	p := newPublisher(t, st, config.Events{Sinks: []string{"http"}, Typed: true, HTTP: config.EventsHTTP{BatchMaxEvents: 10}}, m, s)
	lead(t, p, func() bool { return st.pending("http") == 0 })
	if len(st.fails) != 2 || st.fails[0] != "http:503:[1 2 3]" {
		t.Errorf("failure records %v", st.fails)
	}
	if st.rows[1].attempts != 3 || st.rows[1].lastErr != "503" {
		t.Errorf("row 1 attempts %d last_error %q", st.rows[1].attempts, st.rows[1].lastErr)
	}
	if v := testutil.ToFloat64(m.EventsSinkErrors.WithLabelValues("http", "503")); v != 2 {
		t.Errorf("sink_errors{http,503} = %v", v)
	}
}

// stallWriter blocks its first Write for a fixed time (a stdout pipe that
// the log reader of the container runtime does not drain); the other writes
// pass at once.
type stallWriter struct {
	mu     sync.Mutex
	stall  time.Duration
	writes int
}

func (w *stallWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	first := w.writes == 1
	w.mu.Unlock()
	if first {
		time.Sleep(w.stall)
	}
	return len(p), nil
}

// Spec 7.9 Call bound (2 minutes for the log sink, here shortened) and Spec
// 10.4.7 (the code of the log sink is write): when stdout blocks past the
// deadline of the call, the failure counts in
// plumbline_events_sink_errors_total{sink="log",code="write"} and the
// failure record holds write, never timeout (M5 review m5s3
// logsink-ctx-error). The next call writes the rows again (U-25).
func TestLogSinkDeadlineIsWriteError(t *testing.T) {
	st := newStore()
	st.addRows(3, "log")
	m := newMetrics(t, []string{"log"}, false)
	w := &stallWriter{stall: 150 * time.Millisecond}
	p, err := New(Options{Store: st, Lease: &fakeLease{}, Sinks: []events.Sink{logsink.New(logsink.Options{Out: w})},
		Events: config.Events{Sinks: []string{"log"}, Typed: true}, Metrics: m,
		Idle: 5 * time.Millisecond, BackoffMin: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
		PublishTimeout: 30 * time.Millisecond, jitter: func(d time.Duration) time.Duration { return d }})
	if err != nil {
		t.Fatal(err)
	}
	lead(t, p, func() bool { return st.pending("log") == 0 })
	if len(st.fails) != 1 || st.fails[0] != "log:write:[1 2 3]" {
		t.Errorf("failure records %v, want [log:write:[1 2 3]]", st.fails)
	}
	if v := testutil.ToFloat64(m.EventsSinkErrors.WithLabelValues("log", "write")); v != 1 {
		t.Errorf("sink_errors{log,write} = %v, want 1", v)
	}
	if n := testutil.CollectAndCount(m.EventsSinkErrors); n != 1 {
		t.Errorf("%d series of plumbline_events_sink_errors_total, want only {log,write}", n)
	}
}

// Spec 7.9 "Poison items": the rows that a sink refuses for good lose the
// sink from pending_sinks and count as dropped and as sink errors; the
// other rows of the call count as published.
func TestTypedPoison(t *testing.T) {
	st := newStore()
	st.addRows(4, "kafka")
	s := &fakeSink{name: "kafka", errFor: func(n int) error {
		if n == 0 {
			return &events.PoisonError{Code: "message_too_large", Index: []int{1, 3}}
		}
		return nil
	}}
	m := newMetrics(t, []string{"kafka"}, false)
	p := newPublisher(t, st, config.Events{Sinks: []string{"kafka"}, Typed: true}, m, s)
	lead(t, p, func() bool { return st.pending("kafka") == 0 })
	if fmt.Sprint(st.acks["kafka"]) != "[[1 3]]" || st.rows[2].lastErr != "message_too_large" {
		t.Errorf("acks %v row2 %+v", st.acks["kafka"], st.rows[2])
	}
	for _, c := range []struct {
		vec    *prometheus.CounterVec
		labels []string
		want   float64
	}{
		{m.EventsPublished, []string{"typed", "kafka"}, 2},
		{m.EventsDropped, []string{"typed", "kafka"}, 2},
		{m.EventsSinkErrors, []string{"kafka", "message_too_large"}, 2},
	} {
		if v := testutil.ToFloat64(c.vec.WithLabelValues(c.labels...)); v != c.want {
			t.Errorf("%v = %v, want %v", c.labels, v, c.want)
		}
	}
}

// Spec 7.9 "Poison items" and "Failure records", Spec 10.4.7 (M5 review
// kafka-poison-code): each poison item counts in
// plumbline_events_sink_errors_total with its own code, and each dropped
// row gets its own code as last_error.
func TestPoisonCodesPerItem(t *testing.T) {
	poison := &events.PoisonError{Code: "invalid_record", Index: []int{0, 2, 3},
		Codes: []string{"invalid_record", "message_too_large", "invalid_record"}}
	t.Run("typed", func(t *testing.T) {
		st := newStore()
		st.addRows(4, "kafka")
		s := &fakeSink{name: "kafka", errFor: func(n int) error {
			if n == 0 {
				return poison
			}
			return nil
		}}
		m := newMetrics(t, []string{"kafka"}, false)
		p := newPublisher(t, st, config.Events{Sinks: []string{"kafka"}, Typed: true}, m, s)
		lead(t, p, func() bool { return st.pending("kafka") == 0 })
		for id, want := range map[int64]string{1: "invalid_record", 2: "", 3: "message_too_large", 4: "invalid_record"} {
			if got := st.rows[id].lastErr; got != want {
				t.Errorf("row %d last_error %q, want %q", id, got, want)
			}
		}
		for _, c := range []struct {
			vec    *prometheus.CounterVec
			labels []string
			want   float64
		}{
			{m.EventsPublished, []string{"typed", "kafka"}, 1},
			{m.EventsDropped, []string{"typed", "kafka"}, 3},
			{m.EventsSinkErrors, []string{"kafka", "invalid_record"}, 2},
			{m.EventsSinkErrors, []string{"kafka", "message_too_large"}, 1},
		} {
			if v := testutil.ToFloat64(c.vec.WithLabelValues(c.labels...)); v != c.want {
				t.Errorf("%v = %v, want %v", c.labels, v, c.want)
			}
		}
	})
	t.Run("raw", func(t *testing.T) {
		st := newStore()
		st.chunks[1] = Chunk{ID: 1, JobID: uuid.New(), Org: "acme",
			Data: frame(t, `{"level":30,"a":1}`, `{"level":30,"a":2}`, `{"level":30,"a":3}`, `{"level":30,"a":4}`)}
		kafka := &fakeSink{name: "kafka", errFor: func(int) error { return poison }}
		m := newMetrics(t, nil, true)
		p := newPublisher(t, st, config.Events{Sinks: []string{"kafka"}, RawStream: true}, m, kafka)
		lead(t, p, func() bool { st.mu.Lock(); defer st.mu.Unlock(); return len(st.chunks) == 0 })
		for _, c := range []struct {
			vec    *prometheus.CounterVec
			labels []string
			want   float64
		}{
			{m.EventsPublished, []string{"raw", "kafka"}, 1},
			{m.EventsDropped, []string{"raw", "kafka"}, 3},
			{m.EventsSinkErrors, []string{"kafka", "invalid_record"}, 2},
			{m.EventsSinkErrors, []string{"kafka", "message_too_large"}, 1},
		} {
			if v := testutil.ToFloat64(c.vec.WithLabelValues(c.labels...)); v != c.want {
				t.Errorf("%v = %v, want %v", c.labels, v, c.want)
			}
		}
	})
}

func frame(t *testing.T, lines ...string) []byte {
	t.Helper()
	enc, _ := zstd.NewWriter(nil)
	defer enc.Close()
	var b []byte
	for _, l := range lines {
		b = append(b, l...)
		b = append(b, '\n')
	}
	return enc.EncodeAll(b, nil)
}

// Spec 7.9 "Publisher" step 4, "Raw batches", "Raw drops", "Poison items":
// the chunks are sorted again by (job_id, seq); only JSON lines with level
// 30 or higher go out, with the field org; a chunk older than the 7-day
// bound and a chunk that does not decode are dropped and counted; the
// others lose raw_pending after the kafka sink accepted the lines.
func TestRaw(t *testing.T) {
	st := newStore()
	jobA := uuid.MustParse("00000000-0000-0000-0000-00000000000a")
	jobB := uuid.MustParse("00000000-0000-0000-0000-00000000000b")
	st.chunks[1] = Chunk{ID: 1, JobID: jobB, Seq: 0, Org: "acme", Repository: "acme/b", Data: frame(t, `{"level":30,"msg":"b0"}`)}
	st.chunks[2] = Chunk{ID: 2, JobID: jobA, Seq: 1, Org: "acme", Repository: "acme/a", Data: frame(t, `{"level":40,"msg":"a1"}`, `{"level":20,"msg":"debug"}`, `not json`)}
	st.chunks[3] = Chunk{ID: 3, JobID: jobA, Seq: 0, Org: "acme", Repository: "acme/a", Data: frame(t, `{"level":30,"msg":"a0","org":"x"}`)}
	st.chunks[4] = Chunk{ID: 4, JobID: jobA, Seq: 2, Expired: true, Data: frame(t, `{"level":30}`)}
	st.chunks[5] = Chunk{ID: 5, JobID: jobA, Seq: 3, Data: []byte("not zstd")}
	kafka := &fakeSink{name: "kafka"}
	m := newMetrics(t, nil, true)
	p := newPublisher(t, st, config.Events{Sinks: []string{"kafka"}, RawStream: true}, m, kafka)
	lead(t, p, func() bool { st.mu.Lock(); defer st.mu.Unlock(); return len(st.chunks) == 0 })
	if len(kafka.raw) != 1 {
		t.Fatalf("raw calls %d", len(kafka.raw))
	}
	var got []string
	for _, l := range kafka.raw[0] {
		got = append(got, l.Repository+" "+string(l.Line))
	}
	want := []string{
		`acme/a {"level":30,"msg":"a0","org":"acme"}`,
		`acme/a {"level":40,"msg":"a1","org":"acme"}`,
		`acme/b {"level":30,"msg":"b0","org":"acme"}`,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("lines\n got %v\nwant %v", got, want)
	}
	if kafka.raw[0][0].JobID != jobA.String() || kafka.raw[0][0].Org != "acme" {
		t.Errorf("line meta %+v", kafka.raw[0][0])
	}
	if v := testutil.ToFloat64(m.EventsPublished.WithLabelValues("raw", "kafka")); v != 3 {
		t.Errorf("published{raw,kafka} = %v", v)
	}
	if v := testutil.ToFloat64(m.EventsDropped.WithLabelValues("raw", "kafka")); v != 2 {
		t.Errorf("dropped{raw,kafka} = %v (expired + decode)", v)
	}
	if v := testutil.ToFloat64(m.EventsSinkErrors.WithLabelValues("kafka", "decode")); v != 1 {
		t.Errorf("sink_errors{kafka,decode} = %v", v)
	}
	if len(st.cleanups) != 1 || st.cleanups[0] != "[] raw=true" {
		t.Errorf("cleanup %v", st.cleanups)
	}
}

// Spec 7.9: a failed raw send keeps raw_pending and backs off; poison
// lines are dropped and the chunk is done.
func TestRawFailureAndPoison(t *testing.T) {
	st := newStore()
	st.chunks[1] = Chunk{ID: 1, JobID: uuid.New(), Org: "acme", Data: frame(t, `{"level":30,"a":1}`, `{"level":30,"a":2}`)}
	kafka := &fakeSink{name: "kafka", errFor: func(n int) error {
		switch n {
		case 0:
			return &events.SinkError{Code: "unknown_topic_or_partition", Err: errors.New("no topic")}
		case 1:
			return &events.PoisonError{Code: "message_too_large", Index: []int{0}}
		}
		return nil
	}}
	m := newMetrics(t, nil, true)
	p := newPublisher(t, st, config.Events{Sinks: []string{"kafka"}, RawStream: true}, m, kafka)
	lead(t, p, func() bool { st.mu.Lock(); defer st.mu.Unlock(); return len(st.chunks) == 0 })
	if kafka.calls() != 2 {
		t.Errorf("calls %d", kafka.calls())
	}
	if v := testutil.ToFloat64(m.EventsSinkErrors.WithLabelValues("kafka", "unknown_topic_or_partition")); v != 1 {
		t.Errorf("topic errors %v", v)
	}
	if v := testutil.ToFloat64(m.EventsPublished.WithLabelValues("raw", "kafka")); v != 1 {
		t.Errorf("published %v", v)
	}
	if v := testutil.ToFloat64(m.EventsDropped.WithLabelValues("raw", "kafka")); v != 1 {
		t.Errorf("dropped %v", v)
	}
}

// Spec 7.9 "Configuration changes" (M5 Q-56): the cleanup at the take
// counts the removed items as dropped, with the series of each sink it saw.
func TestCleanupCounts(t *testing.T) {
	st := newStore()
	st.dropped = Dropped{Typed: map[string]int64{"http": 7, "kafka": 2}, Raw: 4}
	m := newMetrics(t, []string{"log"}, false)
	p := newPublisher(t, st, config.Events{Sinks: []string{"log"}, Typed: true}, m, &fakeSink{name: "log"})
	lead(t, p, func() bool { st.mu.Lock(); defer st.mu.Unlock(); return len(st.cleanups) == 1 })
	for _, c := range []struct {
		labels []string
		want   float64
	}{{[]string{"typed", "http"}, 7}, {[]string{"typed", "kafka"}, 2}, {[]string{"raw", "kafka"}, 4}} {
		if v := testutil.ToFloat64(m.EventsDropped.WithLabelValues(c.labels...)); v != c.want {
			t.Errorf("dropped%v = %v, want %v", c.labels, v, c.want)
		}
	}
	if st.cleanups[0] != "[log] raw=false" {
		t.Errorf("cleanup %v", st.cleanups)
	}
}

// Spec 7.9 "Configuration changes" and "Pacing" (M5 review m5s4
// evt-cleanup-retry): a cleanup that fails with an error other than the
// fence is tried again inside the term, after the wait of a failed send,
// beside the loops, which do not wait for it; the retry has the same
// bounds and counts the dropped items. A failed fence in the retry ends
// the term.
func TestCleanupRetriedInTerm(t *testing.T) {
	t.Run("a transient failure", func(t *testing.T) {
		st := newStore()
		st.cleanupErrs = []error{errors.New("connection reset")}
		st.dropped = Dropped{Typed: map[string]int64{"http": 5}}
		st.bounds = Bounds{Chunk: 42}
		st.addRows(3, "log")
		m := newMetrics(t, []string{"log"}, false)
		p := newPublisher(t, st, config.Events{Sinks: []string{"log"}, Typed: true}, m, &fakeSink{name: "log"})
		p.bounds = st.bounds
		p.o.BackoffMin, p.o.BackoffMax = 250*time.Millisecond, 250*time.Millisecond
		cleanups := func() int { st.mu.Lock(); defer st.mu.Unlock(); return len(st.cleanups) }
		var sentFirst bool
		lead(t, p, func() bool {
			if st.pending("log") == 0 && cleanups() == 1 {
				sentFirst = true // the loops ran before the retry
			}
			return cleanups() == 2
		})
		if !sentFirst || st.pending("log") != 0 {
			t.Errorf("the rows were not sent before the retry of the cleanup (pending %d)", st.pending("log"))
		}
		if v := testutil.ToFloat64(m.EventsDropped.WithLabelValues("typed", "http")); v != 5 {
			t.Errorf("dropped{typed,http} = %v, want 5 (the retry counts)", v)
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if len(st.cleanups) != 2 || st.cleanupBounds[1] != st.cleanupBounds[0] || st.cleanupBounds[1] != st.bounds {
			t.Errorf("cleanups %v with bounds %v, want 2 with the bounds of the start", st.cleanups, st.cleanupBounds)
		}
	})
	t.Run("the fence fails in the retry", func(t *testing.T) {
		st := newStore()
		st.cleanupErrs = []error{errors.New("connection reset"), leader.ErrNotLeader}
		p := newPublisher(t, st, config.Events{Sinks: []string{"log"}, Typed: true}, nil, &fakeSink{name: "log"})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); p.Lead(ctx, leader.Term{Take: leader.Take{Fence: fence}}) }()
		defer func() { cancel(); <-done }()
		select {
		case <-done: // the term ended without the cancel of ctx
		case <-time.After(5 * time.Second):
			t.Fatal("the term did not end after the fence failed in the retry of the cleanup")
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if len(st.cleanups) != 2 {
			t.Errorf("cleanups %v, want 2", st.cleanups)
		}
	})
}

// Spec 7.9 ("events.rawStream and events.typed turn each stream on or
// off"; "Configuration changes": the take clears raw_pending if the raw
// stream is off): with the sink kafka and rawStream false, no raw loop
// runs, the cleanup clears raw_pending, and the typed loop still sends.
func TestRawStreamOff(t *testing.T) {
	st := newStore()
	st.addRows(1, "kafka")
	st.chunks[1] = Chunk{ID: 1, JobID: uuid.New(), Org: "acme", Data: frame(t, `{"level":30,"msg":"cli"}`)}
	kafka := &fakeSink{name: "kafka"}
	p := newPublisher(t, st, config.Events{Sinks: []string{"kafka"}, Typed: true, RawStream: false}, nil, kafka)
	if p.CleanupOnly() {
		t.Fatal("the typed stream reaches kafka: not cleanup only")
	}
	lead(t, p, func() bool { return st.pending("kafka") == 0 })
	time.Sleep(20 * time.Millisecond) // a few idle polls of each loop
	st.mu.Lock()
	cleanups, rawReads := slices.Clone(st.cleanups), st.rawReads
	st.mu.Unlock()
	kafka.mu.Lock()
	rawCalls, typedCalls := len(kafka.raw), len(kafka.typed)
	kafka.mu.Unlock()
	if len(cleanups) == 0 || cleanups[0] != "[kafka] raw=false" {
		t.Errorf("cleanup %v, want [kafka] raw=false", cleanups)
	}
	if rawCalls != 0 || rawReads != 0 {
		t.Errorf("raw stream off: %d PublishRaw calls, %d raw reads", rawCalls, rawReads)
	}
	if typedCalls != 1 {
		t.Errorf("typed calls %d", typedCalls)
	}
	// Both streams off: the sink takes no stream, cleanup only.
	p2 := newPublisher(t, newStore(), config.Events{Sinks: []string{"kafka"}, Typed: false, RawStream: false}, nil, &fakeSink{name: "kafka"})
	if !p2.CleanupOnly() {
		t.Error("kafka without a stream must be cleanup only")
	}
}

// Spec 7.9 "Publisher" and the run rules ("Pacing": a poll each 1 s
// without work, waits of 5 s up to 5 minutes; "Raw batches": at most 20
// chunks and 8 MiB of stored data, calls of at most 5000 lines that end
// with the line that reaches 1 MiB; "Call bound": 2 minutes for a sink
// without its own bound; step 1: up to 500 typed rows), FR-EVT-004 (7
// days): the initial values of the options and of the bounds (M5 review
// m5s4 raw-batch-oom and publish-timeout-default-test).
func TestDefaults(t *testing.T) {
	p, err := New(Options{Store: newStore(), Lease: &fakeLease{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name      string
		got, want any
	}{
		{"TypedBatch", p.o.TypedBatch, 500},
		{"RawBatch", p.o.RawBatch, 20},
		{"Idle", p.o.Idle, time.Second},
		{"BackoffMin", p.o.BackoffMin, 5 * time.Second},
		{"BackoffMax", p.o.BackoffMax, 5 * time.Minute},
		{"RawMaxAge", p.o.RawMaxAge, 7 * 24 * time.Hour},
		{"PublishTimeout", p.o.PublishTimeout, 2 * time.Minute},
		{"rawReadBytes", rawReadBytes, 8 << 20},
		{"rawCallLines", rawCallLines, 5000},
		{"rawCallBytes", rawCallBytes, 1 << 20},
	} {
		if c.got != c.want {
			t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
		}
	}
}

// recordJitter returns a jitter function that records each wait of the
// backoff and returns it unchanged.
func recordJitter() (func(time.Duration) time.Duration, func() []time.Duration) {
	var mu sync.Mutex
	var got []time.Duration
	return func(d time.Duration) time.Duration {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, d)
			return d
		}, func() []time.Duration {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(got)
		}
}

// failOkFail fails the calls 0 and 2 of a sink and accepts the others.
func failOkFail(n int) error {
	if n == 0 || n == 2 {
		return &events.SinkError{Code: "503", Err: errors.New("busy")}
	}
	return nil
}

// Spec 7.9 "Pacing": "A success resets the wait." After fail, success,
// fail, the second failure waits the first step again, for the typed loop
// after a full batch and for the raw loop after a partial batch.
func TestBackoffResetsAfterSuccess(t *testing.T) {
	t.Run("typed", func(t *testing.T) {
		st := newStore()
		st.addRows(3, "log")
		jit, waits := recordJitter()
		p, err := New(Options{Store: st, Lease: &fakeLease{}, Sinks: []events.Sink{&fakeSink{name: "log", errFor: failOkFail}},
			Events: config.Events{Sinks: []string{"log"}, Typed: true}, TypedBatch: 1,
			Idle: time.Millisecond, BackoffMin: time.Millisecond, BackoffMax: time.Second, jitter: jit})
		if err != nil {
			t.Fatal(err)
		}
		lead(t, p, func() bool { return st.pending("log") == 0 })
		if got := waits(); fmt.Sprint(got) != "[1ms 1ms]" {
			t.Errorf("backoff waits %v, want [1ms 1ms]", got)
		}
	})
	t.Run("raw", func(t *testing.T) {
		st := newStore()
		st.chunks[1] = Chunk{ID: 1, JobID: uuid.New(), Org: "acme", Data: frame(t, `{"level":30,"a":1}`)}
		sink := &fakeSink{name: "kafka", errFor: func(n int) error {
			if n == 1 { // the accepted call: a new chunk comes for the next read
				st.mu.Lock()
				st.chunks[2] = Chunk{ID: 2, JobID: uuid.New(), Org: "acme", Data: frame(t, `{"level":30,"a":2}`)}
				st.mu.Unlock()
			}
			return failOkFail(n)
		}}
		jit, waits := recordJitter()
		p, err := New(Options{Store: st, Lease: &fakeLease{}, Sinks: []events.Sink{sink},
			Events: config.Events{Sinks: []string{"kafka"}, RawStream: true}, Idle: time.Millisecond,
			BackoffMin: time.Millisecond, BackoffMax: time.Second, jitter: jit})
		if err != nil {
			t.Fatal(err)
		}
		lead(t, p, func() bool {
			if sink.calls() < 4 { // not under st.mu: errFor takes st.mu under the lock of the sink
				return false
			}
			st.mu.Lock()
			defer st.mu.Unlock()
			return len(st.chunks) == 0
		})
		if got := waits(); fmt.Sprint(got) != "[1ms 1ms]" {
			t.Errorf("backoff waits %v, want [1ms 1ms]", got)
		}
	})
}

// Spec 7.9 "Pacing": the publisher loops at once after a full batch; only
// a batch that is not full waits for the poll interval.
func TestFullBatchLoopsAtOnce(t *testing.T) {
	st := newStore()
	st.addRows(4, "log")
	for i := int64(1); i <= 4; i++ {
		st.chunks[i] = Chunk{ID: i, JobID: uuid.New(), Org: "acme", Data: frame(t, `{"level":30}`)}
	}
	p, err := New(Options{Store: st, Lease: &fakeLease{}, Sinks: []events.Sink{&fakeSink{name: "log"}, &fakeSink{name: "kafka"}},
		Events: config.Events{Sinks: []string{"log", "kafka"}, Typed: true, RawStream: true}, TypedBatch: 2, RawBatch: 2, Idle: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); p.Lead(ctx, leader.Term{Take: leader.Take{Fence: fence}}) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st.mu.Lock()
		chunks := len(st.chunks)
		st.mu.Unlock()
		if st.pending("log") == 0 && chunks == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("two full batches were not sent at once: %d rows and %d chunks left (Idle is 1 hour)", st.pending("log"), chunks)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// boundSink is a fakeSink with its own call bound (events.PublishBounder);
// it records the time left until the deadline of each call.
type boundSink struct {
	fakeSink
	bound time.Duration
	left  chan time.Duration
}

func (b *boundSink) PublishBound() time.Duration { return b.bound }
func (b *boundSink) PublishTyped(ctx context.Context, evs []events.TypedEvent) error {
	if d, ok := ctx.Deadline(); ok {
		b.left <- time.Until(d)
	} else {
		b.left <- -1
	}
	return b.fakeSink.PublishTyped(ctx, evs)
}

// Spec 7.9 "HTTP sink" (3 attempts, Retry-After waits of up to 60 s, each
// attempt with events.http.timeout), M5 review http-sink-publish-timeout:
// a sink with its own bound gets a call deadline of that bound, not the
// fixed PublishTimeout; another sink keeps PublishTimeout.
func TestPublishBoundOfSink(t *testing.T) {
	st := newStore()
	st.addRows(1, "http")
	st.addRows(1, "log")
	httpS := &boundSink{fakeSink: fakeSink{name: "http"}, bound: 7 * time.Minute, left: make(chan time.Duration, 4)}
	logS := &boundSink{fakeSink: fakeSink{name: "log"}, left: make(chan time.Duration, 4)} // bound 0: PublishTimeout
	p := newPublisher(t, st, config.Events{Sinks: []string{"http", "log"}, Typed: true, HTTP: config.EventsHTTP{BatchMaxEvents: 100}}, nil, httpS, logS)
	lead(t, p, func() bool { return st.pending("http") == 0 && st.pending("log") == 0 })
	if left := <-httpS.left; left > 7*time.Minute || left < 7*time.Minute-5*time.Second {
		t.Errorf("http call deadline in %v, want 7m (the bound of the sink)", left)
	}
	// Spec 7.9 "Call bound": "For the other sinks it is 2 minutes
	// (initial)" (the literal, not the constant: M5 review m5s4
	// publish-timeout-default-test).
	if left := <-logS.left; left > 2*time.Minute || left < 2*time.Minute-5*time.Second {
		t.Errorf("log call deadline in %v, want 2m", left)
	}
}

// Spec 3.4.3: a failed fence ends the loops and the term.
func TestNotLeaderEndsTerm(t *testing.T) {
	st := newStore()
	st.addRows(2, "log")
	p := newPublisher(t, st, config.Events{Sinks: []string{"log"}, Typed: true}, nil, &fakeSink{name: "log"})
	st.mu.Lock()
	st.notLead = true
	st.mu.Unlock()
	done := make(chan struct{})
	go func() { defer close(done); p.Lead(context.Background(), leader.Term{Take: leader.Take{Fence: fence}}) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Lead did not return after the fence failed")
	}
	// With the cleanup passing and the ack failing, the loop ends the term.
	st2 := newStore()
	st2.addRows(2, "log")
	s := &fakeSink{name: "log", errFor: func(int) error { st2.mu.Lock(); st2.notLead = true; st2.mu.Unlock(); return nil }}
	p2 := newPublisher(t, st2, config.Events{Sinks: []string{"log"}, Typed: true}, nil, s)
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		p2.Lead(context.Background(), leader.Term{Take: leader.Take{Fence: fence}})
	}()
	select {
	case <-done2:
	case <-time.After(5 * time.Second):
		t.Fatal("Lead did not return after the fenced ack failed")
	}
}

// Spec 7.9 "Pacing": 5 s, 10 s, ... up to 5 minutes, with jitter.
func TestBackoff(t *testing.T) {
	p, _ := New(Options{Store: newStore(), Lease: &fakeLease{}, jitter: func(d time.Duration) time.Duration { return d }})
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		if got := p.backoff(i + 1); got != w {
			t.Errorf("backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
	for range 100 {
		if d := jitter(10 * time.Second); d < 8*time.Second || d > 12*time.Second {
			t.Fatalf("jitter %v", d)
		}
	}
}

// fakeLease is a leader.Store with one lease row in memory.
type fakeLease struct {
	mu       sync.Mutex
	holder   string
	epoch    int64
	takes    int
	releases int
	blocked  bool // another replica holds the lease
}

func (l *fakeLease) Take(_ context.Context, name, holder string, _ time.Duration) (*leader.Take, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.blocked || l.holder != "" {
		return nil, nil
	}
	l.holder, l.epoch, l.takes = holder, l.epoch+1, l.takes+1
	return &leader.Take{Fence: leader.Fence{Lease: name, Holder: holder, Epoch: l.epoch}, TakenAt: time.Now()}, nil
}

func (l *fakeLease) Renew(_ context.Context, f leader.Fence, ttl time.Duration) (time.Time, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return time.Now().Add(ttl), l.holder == f.Holder && l.epoch == f.Epoch, nil
}

func (l *fakeLease) Release(_ context.Context, f leader.Fence) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holder == f.Holder {
		l.holder = ""
		l.releases++
	}
	return nil
}

func timings() leader.Timings {
	return leader.Timings{TTL: 300 * time.Millisecond, RenewEvery: 50 * time.Millisecond, TakeEvery: 20 * time.Millisecond, LockTimeout: time.Second}
}

// C-12, Spec 3.4.7: with events.sinks [] the api role takes the lease one
// time at the start, runs the cleanup of the sinks that the configuration
// no longer has, and releases the lease; plumbline_leader{lease="events"}
// stays 0.
func TestRunSinksEmpty(t *testing.T) {
	st := newStore()
	st.dropped = Dropped{Typed: map[string]int64{"kafka": 3}}
	lease := &fakeLease{}
	var leaderValues []bool
	m := newMetrics(t, nil, false)
	p, err := New(Options{Store: st, Lease: lease, Holder: "api-0/0123456789abcdef", Timings: timings(), Metrics: m,
		Events:    config.Events{Sinks: []string{}, Typed: true, RawStream: true},
		SetLeader: func(held bool) { leaderValues = append(leaderValues, held) }})
	if err != nil {
		t.Fatal(err)
	}
	if !p.CleanupOnly() {
		t.Fatal("sinks [] must be cleanup only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("Run did not return after the cleanup")
	}
	if lease.takes != 1 || lease.releases != 1 || lease.holder != "" {
		t.Errorf("takes %d releases %d holder %q", lease.takes, lease.releases, lease.holder)
	}
	if fmt.Sprint(st.cleanups) != "[[] raw=false]" {
		t.Errorf("cleanups %v", st.cleanups)
	}
	if slices.Contains(leaderValues, true) {
		t.Errorf("plumbline_leader set to 1: %v", leaderValues)
	}
	if v := testutil.ToFloat64(m.EventsDropped.WithLabelValues("typed", "kafka")); v != 3 {
		t.Errorf("dropped{typed,kafka} = %v", v)
	}
}

// Spec 3.4.7, Spec 7.9: with sinks [], a lease held by another replica
// delays the cleanup until the take passes; a failed cleanup takes again.
func TestRunSinksEmptyWaitsForTheLease(t *testing.T) {
	st := newStore()
	lease := &fakeLease{blocked: true}
	p, _ := New(Options{Store: st, Lease: lease, Holder: "api-0/0123456789abcdef", Timings: timings(), Events: config.Events{Sinks: []string{}}})
	done := make(chan error, 1)
	go func() { done <- p.Run(context.Background()) }()
	time.Sleep(100 * time.Millisecond)
	st.mu.Lock()
	early := len(st.cleanups)
	st.mu.Unlock()
	if early != 0 {
		t.Fatal("cleanup without the lease")
	}
	lease.mu.Lock()
	lease.blocked = false
	lease.mu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

// Spec 7.9 "Configuration changes", Spec 3.4.7 (M5 review m5s3
// events-cleanup-rollout): Run reads the bounds of the cleanup one time,
// before the first take. While the read fails, the process reads again
// after the wait of a failed send and takes no lease. The cleanup of each
// take of the process gets these bounds, also at a later take after the
// lease went to another replica; with sinks [] the one cleanup gets them.
func TestRunBoundsTheCleanup(t *testing.T) {
	want := Bounds{Start: time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), Chunk: 42}
	for _, c := range []struct {
		name  string
		sinks []string
	}{{"with sinks", []string{"log"}}, {"sinks []", []string{}}} {
		t.Run(c.name, func(t *testing.T) {
			st := newStore()
			st.bounds, st.boundsErrs = want, 1000
			lease := &fakeLease{}
			var sinks []events.Sink
			for _, n := range c.sinks {
				sinks = append(sinks, &fakeSink{name: n})
			}
			p, err := New(Options{Store: st, Lease: lease, Holder: "api-0/0123456789abcdef", Timings: timings(), Sinks: sinks,
				Events: config.Events{Sinks: c.sinks, Typed: true}, Idle: 5 * time.Millisecond,
				BackoffMin: 5 * time.Millisecond, BackoffMax: 10 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- p.Run(ctx) }()
			waitFor := func(what string, ok func() bool) {
				t.Helper()
				deadline := time.Now().Add(5 * time.Second)
				for !ok() {
					if time.Now().After(deadline) {
						t.Fatalf("%s: not reached in 5 s", what)
					}
					time.Sleep(2 * time.Millisecond)
				}
			}
			locked := func(f func() bool) func() bool {
				return func() bool { st.mu.Lock(); defer st.mu.Unlock(); return f() }
			}
			waitFor("3 failed reads of the bounds", locked(func() bool { return st.boundsReads >= 3 }))
			time.Sleep(50 * time.Millisecond) // more than 2 take periods of the elector
			lease.mu.Lock()
			takes := lease.takes
			lease.mu.Unlock()
			if takes != 0 {
				t.Fatalf("%d takes of the lease before the bounds were read", takes)
			}
			st.mu.Lock()
			st.boundsErrs = 0
			st.mu.Unlock()
			waitFor("the first cleanup", locked(func() bool { return len(st.cleanupBounds) == 1 }))
			if len(c.sinks) > 0 {
				// The lease goes to another replica and comes back: a
				// later take of the same process.
				lease.mu.Lock()
				lease.holder = "api-1/0123456789abcdef"
				lease.mu.Unlock()
				time.Sleep(150 * time.Millisecond) // the renew fails; the term ends
				lease.mu.Lock()
				lease.holder = ""
				lease.mu.Unlock()
				waitFor("the cleanup of the second take", locked(func() bool { return len(st.cleanupBounds) == 2 }))
				cancel()
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not return")
			}
			st.mu.Lock()
			defer st.mu.Unlock()
			for i, b := range st.cleanupBounds {
				if b != want {
					t.Errorf("cleanup %d: bounds %+v, want %+v (the read at the start)", i, b, want)
				}
			}
			var reads []string
			for _, call := range st.calls {
				if call == "bounds" || call == "cleanup" {
					reads = append(reads, call)
				}
			}
			wantCalls := []string{"bounds", "cleanup"}
			if len(c.sinks) > 0 {
				wantCalls = append(wantCalls, "cleanup")
			}
			if !slices.Equal(reads, wantCalls) {
				t.Errorf("calls %v, want %v: one read of the bounds before the first cleanup", reads, wantCalls)
			}
		})
	}
}

// Spec 3.4.7: with sinks, the holder exports plumbline_leader 1 during the
// term and 0 after it; at the stop the lease is released and the sinks are
// closed.
func TestRunWithSinks(t *testing.T) {
	st := newStore()
	lease := &fakeLease{}
	sink := &fakeSink{name: "log"}
	var mu sync.Mutex
	var values []bool
	p, _ := New(Options{Store: st, Lease: lease, Holder: "api-0/0123456789abcdef", Timings: timings(), Sinks: []events.Sink{sink},
		Events: config.Events{Sinks: []string{"log"}, Typed: true}, Idle: 5 * time.Millisecond,
		SetLeader: func(held bool) { mu.Lock(); values = append(values, held); mu.Unlock() }})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		held := slices.Contains(values, true)
		mu.Unlock()
		if held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no take")
		}
		time.Sleep(5 * time.Millisecond)
	}
	st.addRows(2, "log")
	for st.pending("log") != 0 {
		if time.Now().After(deadline) {
			t.Fatal("rows not sent")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(values) != "[false true false]" {
		t.Errorf("plumbline_leader values %v", values)
	}
	if lease.releases != 1 || !sink.closed {
		t.Errorf("releases %d closed %v", lease.releases, sink.closed)
	}
}
