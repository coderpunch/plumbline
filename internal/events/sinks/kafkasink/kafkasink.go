// Package kafkasink is the event sink kafka (Spec 7.9 "Kafka sink"): one
// record for each typed event and for each line of the raw stream, with
// the franz-go client (ADR-002).
package kafkasink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"golang.org/x/sync/semaphore"

	"github.com/coderpunch/plumbline/internal/events"
)

// The record headers of Spec 7.9 "Kafka sink".
const (
	HeaderStream     = "plumbline-stream"
	HeaderEventType  = "plumbline-event-type"
	HeaderJobID      = "plumbline-job-id"
	HeaderOrg        = "plumbline-org"
	HeaderRepository = "plumbline-repository"
)

// Initial bounds of the calls.
const (
	// DefaultPublishTimeout bounds each Publish call, also with
	// message.timeout.ms 0, so the publisher backs off (Spec 7.9 option
	// rules). Design choice: 30 s, the call bound of the other outbound
	// clients of the role.
	DefaultPublishTimeout = 30 * time.Second
	// DefaultCloseTimeout bounds the flush at Close. Design choice: 10 s,
	// within the drain of a graceful stop.
	DefaultCloseTimeout = 10 * time.Second
)

// Producer is the part of *kgo.Client that the sink uses; tests give a
// fake (M5 Q-3: no kfake).
type Producer interface {
	ProduceSync(ctx context.Context, rs ...*kgo.Record) kgo.ProduceResults
	Flush(ctx context.Context) error
	Close()
}

// Options configure the sink.
type Options struct {
	// Opts are the franz-go options of kafkacfg.Build. New builds the
	// client; the client contacts no broker before the first record.
	Opts []kgo.Opt
	// Producer replaces the client built from Opts (tests).
	Producer Producer
	// KeyCandidates is events.kafka.partitionKeyCandidates.
	KeyCandidates  []string
	PublishTimeout time.Duration // <= 0: DefaultPublishTimeout
	CloseTimeout   time.Duration // <= 0: DefaultCloseTimeout
}

// Sink produces the records of both streams to the topic of the options
// (kgo.DefaultProduceTopic). It never creates a topic (Spec 7.9).
type Sink struct {
	p          Producer
	candidates []string
	publish    time.Duration
	close      time.Duration
	// sem orders the calls of the two loops: a call holds a weight of 1
	// while it produces, isolate holds semAll (M5 review
	// kafka-poison-batch).
	sem *semaphore.Weighted
}

var _ events.Sink = (*Sink)(nil)

// New returns the sink. A bad option combination (for example acks other
// than all with idempotent writes) is a start error.
func New(o Options) (*Sink, error) {
	p := o.Producer
	if p == nil {
		cl, err := kgo.NewClient(o.Opts...)
		if err != nil {
			return nil, err
		}
		p = cl
	}
	s := &Sink{p: p, candidates: events.SplitCandidates(o.KeyCandidates), publish: o.PublishTimeout, close: o.CloseTimeout,
		sem: semaphore.NewWeighted(semAll)}
	if s.publish <= 0 {
		s.publish = DefaultPublishTimeout
	}
	if s.close <= 0 {
		s.close = DefaultCloseTimeout
	}
	return s, nil
}

// Name implements events.Sink.
func (s *Sink) Name() string { return events.SinkKafka }

func headers(stream, typ, jobID, org, repo string) []kgo.RecordHeader {
	h := []kgo.RecordHeader{{Key: HeaderStream, Value: []byte(stream)}}
	add := func(k, v string) {
		if v != "" {
			h = append(h, kgo.RecordHeader{Key: k, Value: []byte(v)})
		}
	}
	add(HeaderEventType, typ)
	add(HeaderJobID, jobID)
	add(HeaderOrg, org)
	add(HeaderRepository, repo)
	return h
}

// PublishTyped produces one record for each event: the key is the
// event_key (<org>/<repo>, <org> or the queue name), the value the JSON
// envelope (Spec 7.9 "Streams").
func (s *Sink) PublishTyped(ctx context.Context, evs []events.TypedEvent) error {
	rs := make([]*kgo.Record, len(evs))
	for i, e := range evs {
		v, err := json.Marshal(e)
		if err != nil {
			return &events.SinkError{Code: events.CodeOther, Err: err}
		}
		rs[i] = &kgo.Record{Key: []byte(e.Key), Value: v,
			Headers: headers(events.StreamTyped, e.Type, e.JobID, e.Org, e.Repository)}
	}
	return s.produce(ctx, rs)
}

// PublishRaw produces one record for each line. The publisher has set the
// field org of each line (events.PrepareRawLine); the key is the value of
// the first key of partitionKeyCandidates that the line has, else null
// (Spec 7.9 "Streams", "Raw key").
func (s *Sink) PublishRaw(ctx context.Context, lines []events.RawLine) error {
	rs := make([]*kgo.Record, len(lines))
	for i, l := range lines {
		rs[i] = &kgo.Record{Key: events.RawKey(l.Line, s.candidates), Value: l.Line,
			Headers: headers(events.StreamRaw, "", l.JobID, l.Org, l.Repository)}
	}
	return s.produce(ctx, rs)
}

// produce sends the records and waits for each answer. A record that the
// broker refuses with an error that a retry cannot fix (MESSAGE_TOO_LARGE,
// INVALID_RECORD) is a poison item: when only such records fail, the result
// is a PoisonError with their indexes in rs, ascending, and the code of
// each. Each other failure fails the whole call with a SinkError; the
// publisher sends the batch again (U-25).
//
// The broker refuses a whole partition batch, and franz-go then fails each
// record of the batch with the same error (also each record of a request
// that is too large), so a valid record that only shared a batch with a bad
// one gets a poison code as well. The records with a poison code are thus
// sent again (isolate) before any of them counts as poison. Design choice:
// M5 review kafka-poison-batch.
//
// The call ends at the deadline of the call also when the client does not:
// franz-go does not fail a record whose request went out while it produces
// idempotently (enable.idempotence true), so ProduceSync can outlive ctx.
// The call then returns the code timeout, and the records can still arrive
// later, a duplicate that U-25 allows (Spec 7.9 "Defaults": each publish
// call keeps a context deadline, so the publisher backs off). The goroutine
// of the abandoned ProduceSync ends when the client finishes or fails the
// records, at the latest at Close. Design choice: M5 review
// kafka-idempotent-ctx.
func (s *Sink) produce(ctx context.Context, rs []*kgo.Record) error {
	if len(rs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.publish)
	defer cancel()
	all := make([]int, len(rs))
	for i := range rs {
		all[i] = i
	}
	if err := s.sem.Acquire(ctx, 1); err != nil {
		return timeoutErr(err)
	}
	failed, _, err := s.send(ctx, rs, all)
	s.sem.Release(1)
	if err != nil || len(failed) == 0 {
		return err
	}
	if err := s.sem.Acquire(ctx, semAll); err != nil {
		return timeoutErr(err)
	}
	defer s.sem.Release(semAll)
	codes, err := s.isolate(ctx, rs, failed)
	if err != nil {
		return err
	}
	if len(codes) == 0 {
		return nil
	}
	pe := &events.PoisonError{Index: slices.Sorted(maps.Keys(codes))}
	for _, i := range pe.Index {
		pe.Codes = append(pe.Codes, codes[i])
	}
	pe.Code = pe.Codes[0]
	return pe
}

// semAll is the weight of s.sem that isolate holds: all of it, so no other
// call of the sink is under way.
const semAll = 1 << 20

// isolate sends the records rs[i] (i in failed, which failed together with
// a poison code) again, while no other call of the sink is under way (the
// typed and the raw loop share the client, and a record of the other loop
// in the same batch could fail it again). It sends the halves of a group
// one after the other and the records of a half that fail with a poison
// code again as a new group, down to a single record; a record that is
// accepted is delivered. It returns the records that the broker refused
// alone, with their codes. A record that fails with another error, or the
// end of the deadline, fails the call with a SinkError.
//
// Design choice (M5 review kafka-poison-batch): halves instead of one call
// for each record, so that a topic whose max.message.bytes is below the
// batch size of the client needs about two calls for each batch the broker
// takes, not one for each record, and a large raw batch still ends within
// the deadline of the call.
func (s *Sink) isolate(ctx context.Context, rs []*kgo.Record, failed []int) (map[int]string, error) {
	type group struct {
		idx   []int
		alone bool // the single record failed alone in this phase
	}
	poison := map[int]string{}
	codes := map[int]string{}
	queue := []group{{idx: failed}}
	for len(queue) > 0 {
		g := queue[0]
		queue = queue[1:]
		if g.alone {
			poison[g.idx[0]] = codes[g.idx[0]]
			continue
		}
		parts := [][]int{g.idx}
		if len(g.idx) > 1 {
			parts = [][]int{g.idx[:len(g.idx)/2], g.idx[len(g.idx)/2:]}
		}
		for _, part := range parts {
			bad, c, err := s.send(ctx, rs, part)
			if err != nil {
				return nil, err
			}
			maps.Copy(codes, c)
			if len(bad) > 0 {
				queue = append(queue, group{idx: bad, alone: len(part) == 1})
			}
		}
	}
	return poison, nil
}

// send produces copies of the records rs[i], i in idx, and waits for each
// answer within the deadline of ctx. It returns the members of idx whose
// record failed with a poison code, ascending, and their codes; any other
// failure is a SinkError. A copy keeps the record of rs unchanged for a
// later call: franz-go writes fields of a record that it produces.
func (s *Sink) send(ctx context.Context, rs []*kgo.Record, idx []int) ([]int, map[int]string, error) {
	// ProduceSync returns the results in the order in which the records
	// complete, not in the order of the call; ProduceResult.Record is the
	// pointer of the call (M5 review kafka-result-order).
	recs := make([]*kgo.Record, len(idx))
	index := make(map[*kgo.Record]int, len(idx))
	for j, i := range idx {
		r := rs[i]
		recs[j] = &kgo.Record{Topic: r.Topic, Key: r.Key, Value: r.Value, Headers: r.Headers}
		index[recs[j]] = i
	}
	done := make(chan kgo.ProduceResults, 1)
	go func() { done <- s.p.ProduceSync(ctx, recs...) }()
	var res kgo.ProduceResults
	select {
	case res = <-done:
	case <-ctx.Done():
		return nil, nil, timeoutErr(ctx.Err())
	}
	codes := map[int]string{}
	for _, r := range res {
		if r.Err == nil {
			continue
		}
		if IsPoison(r.Err) {
			codes[index[r.Record]] = Code(r.Err)
			continue
		}
		return nil, nil, &events.SinkError{Code: Code(r.Err), Err: r.Err}
	}
	return slices.Sorted(maps.Keys(codes)), codes, nil
}

func timeoutErr(err error) error {
	return &events.SinkError{Code: events.CodeTimeout, Err: fmt.Errorf("the produce call did not end in time: %w", err)}
}

// IsPoison reports an error that a retry cannot fix (Spec 7.9 "Poison
// items").
func IsPoison(err error) bool {
	return errors.Is(err, kerr.MessageTooLarge) || errors.Is(err, kerr.InvalidRecord)
}

// Code maps a produce error to the code label of
// plumbline_events_sink_errors_total (Spec 10.4.7): the lower-case name of
// a known Kafka error code, timeout, network, else other.
func Code(err error) string {
	var ke *kerr.Error
	if errors.As(err, &ke) {
		return strings.ToLower(ke.Message)
	}
	if errors.Is(err, kgo.ErrRecordTimeout) || errors.Is(err, context.DeadlineExceeded) {
		return events.CodeTimeout
	}
	switch c := events.ErrorCode(err); c {
	case events.CodeTimeout, events.CodeNetwork:
		return c
	}
	return events.CodeOther
}

// Close flushes the buffered records within the close timeout and closes
// the client.
func (s *Sink) Close(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, s.close)
	defer cancel()
	err := s.p.Flush(ctx)
	s.p.Close()
	return err
}
