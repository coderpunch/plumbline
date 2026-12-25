package kafkasink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/coderpunch/plumbline/internal/events"
)

// fakeProducer records the records and answers each record with
// errOf(record) (nil: accepted), as a client that fails single records.
// order gives the input indexes in the order of the results of a call with
// len(order) records (the completion order of kgo.Client.ProduceSync); nil:
// the input order.
type fakeProducer struct {
	got      []*kgo.Record
	errOf    func(*kgo.Record) error
	order    []int
	deadline bool
	flushed  bool
	closed   bool
}

func (f *fakeProducer) ProduceSync(ctx context.Context, rs ...*kgo.Record) kgo.ProduceResults {
	_, f.deadline = ctx.Deadline()
	f.got = append(f.got, rs...)
	order := f.order
	if len(order) != len(rs) {
		order = nil
		for i := range rs {
			order = append(order, i)
		}
	}
	out := make(kgo.ProduceResults, 0, len(rs))
	for _, i := range order {
		var err error
		if f.errOf != nil {
			err = f.errOf(rs[i])
		}
		out = append(out, kgo.ProduceResult{Record: rs[i], Err: err})
	}
	return out
}
func (f *fakeProducer) Flush(context.Context) error { f.flushed = true; return nil }
func (f *fakeProducer) Close()                      { f.closed = true }

func header(r *kgo.Record, k string) (string, bool) {
	for _, h := range r.Headers {
		if h.Key == k {
			return string(h.Value), true
		}
	}
	return "", false
}

// UT-15 (Spec 7.9 "Streams", "Kafka sink" headers): a typed record has the
// key event_key, the JSON envelope as value, and the headers of the table;
// a header without a value is absent.
func TestTypedRecords(t *testing.T) {
	p := &fakeProducer{}
	s, err := New(Options{Producer: p})
	if err != nil {
		t.Fatal(err)
	}
	evs := []events.TypedEvent{
		{ID: "981", Type: events.TypeJobFinished, SchemaVersion: 1, Time: time.Unix(0, 0), Org: "coderpunch",
			Repository: "coderpunch/h3xinfra", JobID: "fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", Data: json.RawMessage(`{}`), Key: "coderpunch/h3xinfra"},
		{ID: "982", Type: events.TypeQueueChanged, SchemaVersion: 1, Time: time.Unix(0, 0), Data: json.RawMessage(`{}`), Key: "nightly"},
	}
	if err := s.PublishTyped(context.Background(), evs); err != nil {
		t.Fatal(err)
	}
	if !p.deadline {
		t.Error("the call has no deadline")
	}
	r := p.got[0]
	if string(r.Key) != "coderpunch/h3xinfra" || r.Topic != "" {
		t.Errorf("key %q topic %q", r.Key, r.Topic)
	}
	var env map[string]any
	if err := json.Unmarshal(r.Value, &env); err != nil || env["id"] != "981" || env["type"] != "job.finished" {
		t.Errorf("value %s", r.Value)
	}
	for k, want := range map[string]string{HeaderStream: "typed", HeaderEventType: "job.finished",
		HeaderJobID: "fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", HeaderOrg: "coderpunch", HeaderRepository: "coderpunch/h3xinfra"} {
		if got, _ := header(r, k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	q := p.got[1]
	if string(q.Key) != "nightly" {
		t.Errorf("queue key %q", q.Key)
	}
	for _, k := range []string{HeaderJobID, HeaderOrg, HeaderRepository} {
		if _, ok := header(q, k); ok {
			t.Errorf("queue.changed without a target has header %s", k)
		}
	}
}

// UT-15 (Spec 7.9 "Raw key"): a raw record has the line as value, the key
// of the first candidate (EE example " no_such_key, repository"), else a
// null key, and the raw headers.
func TestRawRecords(t *testing.T) {
	p := &fakeProducer{}
	s, _ := New(Options{Producer: p, KeyCandidates: []string{" no_such_key, repository"}})
	lines := []events.RawLine{
		{JobID: "j1", Org: "coderpunch", Repository: "coderpunch/a", Line: []byte(`{"level":30,"repository":"coderpunch/a","org":"coderpunch"}`)},
		{JobID: "j1", Org: "coderpunch", Repository: "coderpunch/a", Line: []byte(`{"level":30,"org":"coderpunch"}`)},
	}
	if err := s.PublishRaw(context.Background(), lines); err != nil {
		t.Fatal(err)
	}
	if string(p.got[0].Key) != "coderpunch/a" || p.got[1].Key != nil {
		t.Errorf("keys %q %q", p.got[0].Key, p.got[1].Key)
	}
	if string(p.got[0].Value) != string(lines[0].Line) {
		t.Errorf("value %s", p.got[0].Value)
	}
	if v, _ := header(p.got[0], HeaderStream); v != "raw" {
		t.Errorf("stream header %q", v)
	}
	if _, ok := header(p.got[0], HeaderEventType); ok {
		t.Error("a raw record has an event type header")
	}
	// Spec 7.9 "Kafka sink" headers, "Streams" (a record header also
	// carries the organization): each raw record has plumbline-org and
	// plumbline-repository (M5 review kafka-raw-headers-untested).
	for i, r := range p.got {
		if v, _ := header(r, HeaderJobID); v != "j1" {
			t.Errorf("record %d: job header %q", i, v)
		}
		if v, _ := header(r, HeaderOrg); v != "coderpunch" {
			t.Errorf("record %d: org header %q", i, v)
		}
		if v, _ := header(r, HeaderRepository); v != "coderpunch/a" {
			t.Errorf("record %d: repository header %q", i, v)
		}
	}
	// A header without a value is absent, as for typed records.
	p.got = nil
	if err := s.PublishRaw(context.Background(), []events.RawLine{
		{JobID: "j2", Org: "coderpunch", Line: []byte(`{"level":30}`)},
		{JobID: "j3", Repository: "coderpunch/b", Line: []byte(`{"level":30}`)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := header(p.got[0], HeaderRepository); ok {
		t.Error("a raw line without a repository has plumbline-repository")
	}
	if v, _ := header(p.got[0], HeaderOrg); v != "coderpunch" {
		t.Errorf("org header %q", v)
	}
	if _, ok := header(p.got[1], HeaderOrg); ok {
		t.Error("a raw line without an organization has plumbline-org")
	}
	if v, _ := header(p.got[1], HeaderRepository); v != "coderpunch/b" {
		t.Errorf("repository header %q", v)
	}
}

// Spec 7.9 "Poison items": records refused with MESSAGE_TOO_LARGE or
// INVALID_RECORD, also when sent again alone, give a PoisonError with their
// indexes and the code of each; another error fails the call with its code
// (Spec 10.4.7).
func TestErrors(t *testing.T) {
	lines := make([]events.RawLine, 3)
	for i := range lines {
		lines[i] = events.RawLine{Line: []byte(fmt.Sprintf(`{"level":30,"n":%d}`, i))}
	}
	cases := []struct {
		name   string
		errs   map[int]error // by the index of the line
		code   string
		poison []int
		codes  []string
	}{
		{"ok", nil, "", nil, nil},
		{"too large", map[int]error{1: kerr.MessageTooLarge}, "message_too_large", []int{1}, []string{"message_too_large"}},
		{"invalid record", map[int]error{0: kerr.InvalidRecord, 2: kerr.MessageTooLarge}, "invalid_record", []int{0, 2},
			[]string{"invalid_record", "message_too_large"}},
		{"unknown topic fails all", map[int]error{0: kerr.MessageTooLarge, 1: kerr.UnknownTopicOrPartition}, "unknown_topic_or_partition", nil, nil},
		{"record timeout", map[int]error{0: kgo.ErrRecordTimeout}, "timeout", nil, nil},
		{"deadline", map[int]error{0: fmt.Errorf("x: %w", context.DeadlineExceeded)}, "timeout", nil, nil},
		{"network", map[int]error{0: &net.OpError{Op: "dial", Err: errors.New("refused")}}, "network", nil, nil},
		{"other", map[int]error{0: kgo.ErrRecordRetries}, "other", nil, nil},
	}
	for _, c := range cases {
		for _, order := range [][]int{nil, {1, 0, 2}, {2, 1, 0}} {
			t.Run(fmt.Sprintf("%s/order%v", c.name, order), func(t *testing.T) {
				errOf := func(r *kgo.Record) error {
					var v struct{ N int }
					_ = json.Unmarshal(r.Value, &v)
					return c.errs[v.N]
				}
				s, _ := New(Options{Producer: &fakeProducer{errOf: errOf, order: order}})
				err := s.PublishRaw(context.Background(), lines)
				if c.code == "" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if events.ErrorCode(err) != c.code {
					t.Fatalf("error %v, want code %s", err, c.code)
				}
				var pe *events.PoisonError
				isPoison := errors.As(err, &pe)
				if isPoison != (c.poison != nil) {
					t.Fatalf("poison %v, want %v", isPoison, c.poison)
				}
				if isPoison && (fmt.Sprint(pe.Index) != fmt.Sprint(c.poison) || fmt.Sprint(pe.Codes) != fmt.Sprint(c.codes)) {
					t.Errorf("indexes %v codes %v, want %v %v", pe.Index, pe.Codes, c.poison, c.codes)
				}
			})
		}
	}
}

// batchProducer is a broker that refuses whole calls, as Kafka refuses a
// partition batch and franz-go then fails each record of it with the same
// error (M5 review kafka-poison-batch): a call that holds a record with the
// value "too-large", or whose values exceed limit bytes, fails each record
// with MESSAGE_TOO_LARGE; else a call that holds a record with the value
// "nokey" fails each record with INVALID_RECORD (an unkeyed record on a
// compacted topic); else a call with a record of the value "flaky" after
// the first call fails each record with NOT_LEADER_FOR_PARTITION; else the
// call is accepted. hold makes each call after the first wait for the end
// of its context. isolating marks the calls that send poison-coded records
// again; overlap reports one that overlapped another call.
type batchProducer struct {
	mu        sync.Mutex
	limit     int
	hold      bool
	isolating func(vals []string) bool
	calls     [][]string // the values of each call
	delivered map[string]int
	inflight  int
	overlap   bool
}

func (b *batchProducer) ProduceSync(ctx context.Context, rs ...*kgo.Record) kgo.ProduceResults {
	b.mu.Lock()
	first := len(b.calls) == 0
	var vals []string
	size, large, invalid, flaky := 0, false, false, false
	for _, r := range rs {
		v := string(r.Value)
		vals = append(vals, v)
		size += len(v)
		large = large || v == "too-large"
		invalid = invalid || v == "nokey"
		flaky = flaky || v == "flaky"
	}
	again := b.isolating != nil && b.isolating(vals)
	b.calls = append(b.calls, vals)
	b.inflight++
	if b.inflight > 1 && again {
		b.overlap = true
	}
	b.mu.Unlock()
	time.Sleep(time.Millisecond) // widen the window of an overlap
	var err error
	switch {
	case b.hold && !first:
		<-ctx.Done()
		err = ctx.Err()
	case large || (b.limit > 0 && size > b.limit):
		err = kerr.MessageTooLarge
	case invalid:
		err = kerr.InvalidRecord
	case flaky && !first:
		err = kerr.NotLeaderForPartition
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inflight--
	if b.inflight > 0 && again {
		b.overlap = true
	}
	out := make(kgo.ProduceResults, len(rs))
	for i, r := range rs {
		out[i] = kgo.ProduceResult{Record: r, Err: err}
		if err == nil {
			if b.delivered == nil {
				b.delivered = map[string]int{}
			}
			b.delivered[string(r.Value)]++
		}
	}
	return out
}
func (b *batchProducer) Flush(context.Context) error { return nil }
func (b *batchProducer) Close()                      {}

// Spec 7.9 "Poison items" (only a record that the broker refuses is
// skipped), U-25 (at-least-once), M5 review kafka-poison-batch: when the
// broker refuses a batch, the records are sent again in smaller groups down
// to a single record; a record that is accepted counts as delivered, only a
// record refused alone is a poison item (with its own code), and a record
// that fails alone with another error, or a deadline, fails the whole call.
func TestPoisonBatchSentAgain(t *testing.T) {
	ev := func(v string) events.TypedEvent {
		return events.TypedEvent{ID: v, Type: events.TypeJobQueued, Data: json.RawMessage(`{}`), Key: "acme/one"}
	}
	evs := func(n, size int) []events.TypedEvent {
		var out []events.TypedEvent
		for i := range n {
			out = append(out, ev(fmt.Sprintf("v%02d-%s", i, strings.Repeat("x", size))))
		}
		return out
	}
	cases := []struct {
		name    string
		limit   int
		hold    bool
		evs     []events.TypedEvent
		code    string // "" no error
		poison  []int
		codes   []string
		dropped []string // values that must not be delivered
	}{
		{name: "batch above the topic limit, each record fits", limit: 4000, evs: evs(20, 700)},
		{name: "one oversized record", evs: append(evs(4, 10), ev("too-large")), code: "message_too_large",
			poison: []int{4}, codes: []string{"message_too_large"}, dropped: []string{"too-large"}},
		{name: "two codes", evs: []events.TypedEvent{ev("nokey"), ev("v1"), ev("too-large"), ev("v3")},
			code: "invalid_record", poison: []int{0, 2}, codes: []string{"invalid_record", "message_too_large"},
			dropped: []string{"nokey", "too-large"}},
		{name: "another error alone fails the call", evs: []events.TypedEvent{ev("flaky"), ev("too-large")},
			code: "not_leader_for_partition"},
		{name: "deadline while sending again", hold: true, evs: []events.TypedEvent{ev("v0"), ev("too-large")},
			code: "timeout"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The sink builds the record value from the envelope; the
			// fake checks the event id, so the value is the id here.
			b := &batchProducer{limit: c.limit, hold: c.hold}
			s, _ := New(Options{Producer: idValues{b}, PublishTimeout: 2 * time.Second})
			err := s.PublishTyped(context.Background(), c.evs)
			if c.code == "" {
				if err != nil {
					t.Fatalf("error %v, want each event delivered", err)
				}
			} else if events.ErrorCode(err) != c.code {
				t.Fatalf("error %v, want code %s", err, c.code)
			}
			var pe *events.PoisonError
			if errors.As(err, &pe) != (c.poison != nil) {
				t.Fatalf("error %v, want poison %v", err, c.poison)
			}
			if pe != nil && (fmt.Sprint(pe.Index) != fmt.Sprint(c.poison) || fmt.Sprint(pe.Codes) != fmt.Sprint(c.codes)) {
				t.Errorf("indexes %v codes %v, want %v %v", pe.Index, pe.Codes, c.poison, c.codes)
			}
			if err != nil && pe == nil {
				return // a SinkError: the publisher sends the whole batch again
			}
			for _, e := range c.evs {
				n := b.delivered[e.ID]
				if slices.Contains(c.dropped, e.ID) {
					if n != 0 {
						t.Errorf("%s delivered", e.ID)
					}
				} else if n == 0 {
					t.Errorf("%s not delivered, but the call reports it as published", e.ID[:3])
				}
			}
		})
	}
}

// idValues is a Producer that replaces each record value with the id of
// its envelope before batchProducer sees it, and restores it after.
type idValues struct{ b *batchProducer }

func (p idValues) ProduceSync(ctx context.Context, rs ...*kgo.Record) kgo.ProduceResults {
	orig := make(map[*kgo.Record][]byte, len(rs))
	for _, r := range rs {
		var env struct{ ID string }
		if err := json.Unmarshal(r.Value, &env); err == nil && env.ID != "" {
			orig[r] = r.Value
			r.Value = []byte(env.ID)
		}
	}
	res := p.b.ProduceSync(ctx, rs...)
	for _, r := range rs {
		if v, ok := orig[r]; ok {
			r.Value = v
		}
	}
	return res
}
func (p idValues) Flush(ctx context.Context) error { return p.b.Flush(ctx) }
func (p idValues) Close()                          { p.b.Close() }

// M5 review kafka-poison-batch: the typed and the raw loop share the sink
// and its client, so the records that the sink sends again to isolate a
// poison item share no batch with a call of the other loop (else a valid
// record could fail again with the batch of an oversized one).
func TestPoisonResendIsExclusive(t *testing.T) {
	// The calls of the isolation hold fewer than the 3 records of the
	// first call of the batch.
	b := &batchProducer{isolating: func(vals []string) bool {
		return len(vals) < 3 && slices.ContainsFunc(vals, func(v string) bool { return v == "too-large" || strings.HasPrefix(v, "a-") })
	}}
	s, _ := New(Options{Producer: b, PublishTimeout: 5 * time.Second})
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { // the other loop: calls with valid lines, one after the other
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := s.PublishRaw(context.Background(), []events.RawLine{{Line: []byte(fmt.Sprintf("r-%d", i))}}); err != nil {
				t.Errorf("raw call: %v", err)
				return
			}
		}
	}()
	for i := 0; i < 20; i++ {
		lines := []events.RawLine{{Line: []byte("a-ok")}, {Line: []byte("too-large")}, {Line: []byte("a-ok2")}}
		var pe *events.PoisonError
		if err := s.PublishRaw(context.Background(), lines); !errors.As(err, &pe) || fmt.Sprint(pe.Index) != "[1]" {
			t.Fatalf("error %v, want the poison item 1", err)
		}
	}
	close(stop)
	<-done
	if b.overlap {
		t.Error("a call that sends poison-coded records again overlapped a call of the other loop")
	}
}

// blockingProducer is a client whose ProduceSync ignores ctx until release
// is closed, as kgo.Client does for a record whose request went out while
// it produces idempotently.
type blockingProducer struct{ release chan struct{} }

func (b *blockingProducer) ProduceSync(_ context.Context, rs ...*kgo.Record) kgo.ProduceResults {
	<-b.release
	out := make(kgo.ProduceResults, len(rs))
	for i, r := range rs {
		out[i] = kgo.ProduceResult{Record: r}
	}
	return out
}
func (b *blockingProducer) Flush(context.Context) error { return nil }
func (b *blockingProducer) Close()                      {}

// Spec 7.9 "Defaults" ("each publish call keeps a context deadline, so the
// publisher backs off"; a broker fault does not stop the API), M5 review
// kafka-idempotent-ctx: a call ends with the code timeout at the call
// bound, and at once when the caller stops, also when the client ignores
// the context.
func TestCallEndsAtDeadline(t *testing.T) {
	b := &blockingProducer{release: make(chan struct{})}
	defer close(b.release)
	s, _ := New(Options{Producer: b, PublishTimeout: 200 * time.Millisecond})
	ev := []events.TypedEvent{{ID: "1", Type: events.TypeOrgInstalled, Data: json.RawMessage(`{}`), Key: "o"}}
	start := time.Now()
	err := s.PublishTyped(context.Background(), ev)
	if code := events.ErrorCode(err); code != events.CodeTimeout {
		t.Errorf("error %v, want the code timeout", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the call took %v with a bound of 200ms", d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	start = time.Now()
	s2, _ := New(Options{Producer: b, PublishTimeout: time.Hour})
	if err := s2.PublishRaw(ctx, []events.RawLine{{Line: []byte(`{"level":30}`)}}); err == nil {
		t.Error("a stopped call returned nil")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the stopped call took %v", d)
	}
}

// Spec 7.9: Close flushes and closes the client; New with the real client
// contacts no broker (the client is lazy).
func TestCloseAndLazyClient(t *testing.T) {
	p := &fakeProducer{}
	s, _ := New(Options{Producer: p})
	if err := s.Close(context.Background()); err != nil || !p.flushed || !p.closed {
		t.Errorf("close %v flushed %v closed %v", err, p.flushed, p.closed)
	}
	// 127.0.0.1:1 refuses connections; New must not fail.
	real, err := New(Options{Opts: []kgo.Opt{kgo.SeedBrokers("127.0.0.1:1"), kgo.DefaultProduceTopic("t")}, PublishTimeout: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	err = real.PublishTyped(context.Background(), []events.TypedEvent{{ID: "1", Type: events.TypeOrgInstalled, Data: json.RawMessage(`{}`), Key: "o"}})
	if code := events.ErrorCode(err); code != events.CodeTimeout && code != events.CodeNetwork {
		t.Errorf("unreachable broker: %v (code %s)", err, code)
	}
	if s.Name() != events.SinkKafka {
		t.Error("name")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = real.Close(ctx)
}
