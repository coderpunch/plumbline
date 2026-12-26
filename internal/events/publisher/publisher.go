// Package publisher is the event publisher of plumbline-api (Spec 7.9
// "Publisher", Spec 3.4.7): under the lease events, one loop for each
// configured sink sends the typed rows of event_outbox, and one loop sends
// the raw stream of the job_log_chunk rows with raw_pending to the kafka
// sink. Each event arrives one or more times (U-25).
package publisher

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"slices"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// Initial values of the run rules (Spec 7.9 "Publisher", "Run rules of the
// publisher").
const (
	DefaultTypedBatch = 500             // typed rows of one read
	DefaultRawBatch   = 20              // chunks of one raw read; a chunk has at most 256 KiB of lines, or one line of at most 1 MiB
	DefaultIdle       = time.Second     // poll interval without work
	DefaultBackoffMin = 5 * time.Second // first wait after a failed send
	DefaultBackoffMax = 5 * time.Minute // longest wait
	DefaultRawMaxAge  = 7 * 24 * time.Hour
	// DefaultPublishTimeout bounds one Publish call of a sink, so that a
	// hanging destination does not hold a loop: "For the other sinks it is
	// 2 minutes (initial)" (Spec 7.9 "Call bound"). A sink that implements
	// events.PublishBounder gives its own bound from its configuration
	// instead (the http sink: its 3 attempts and the Retry-After waits).
	// The kafka sink also ends each call at its own 30 s.
	DefaultPublishTimeout = 2 * time.Minute
	// DefaultCloseTimeout bounds the Close of each sink at the stop.
	DefaultCloseTimeout = 10 * time.Second
	// maxDecodedChunk bounds the zstd decoder of a raw chunk; the value of
	// the log store decoder (internal/logstore, 64 MiB).
	maxDecodedChunk = 64 << 20
)

// Options configure the publisher.
type Options struct {
	Store Store
	// Sinks are the sinks that the api role built for events.sinks. Only
	// the sinks that take a stream that is on get a loop.
	Sinks  []events.Sink
	Events config.Events
	// Lease, Holder and Timings run the elector of the lease events (Spec
	// 3.4.1, Spec 3.4.7).
	Lease   leader.Store
	Holder  string
	Timings leader.Timings
	// Metrics are the metrics of plumbline-api; nil counts nothing.
	Metrics *metrics.API
	// SetLeader sets plumbline_leader{lease="events"}; nil sets nothing.
	SetLeader func(held bool)
	Log       *slog.Logger

	// The run rules; zero gives the initial value.
	TypedBatch, RawBatch         int
	Idle, BackoffMin, BackoffMax time.Duration
	RawMaxAge, PublishTimeout    time.Duration
	CloseTimeout                 time.Duration
	jitter                       func(time.Duration) time.Duration // tests
}

// Publisher runs the loops of the sinks under the lease events.
type Publisher struct {
	o     Options
	log   *slog.Logger
	typed []events.Sink // the sinks of the typed loops
	raw   events.Sink   // the kafka sink when the raw stream is on, else nil
	all   []events.Sink
	dec   *zstd.Decoder
	// bounds limit the cleanup of each take of this process; Run reads
	// them before it starts the elector, so a take never sees them change.
	bounds Bounds
}

// New checks the options and returns the publisher.
func New(o Options) (*Publisher, error) {
	if o.Store == nil || o.Lease == nil {
		return nil, errors.New("publisher: a store and a lease store are required")
	}
	if o.TypedBatch <= 0 {
		o.TypedBatch = DefaultTypedBatch
	}
	if o.RawBatch <= 0 {
		o.RawBatch = DefaultRawBatch
	}
	if o.Idle <= 0 {
		o.Idle = DefaultIdle
	}
	if o.BackoffMin <= 0 {
		o.BackoffMin = DefaultBackoffMin
	}
	if o.BackoffMax <= 0 {
		o.BackoffMax = DefaultBackoffMax
	}
	if o.RawMaxAge <= 0 {
		o.RawMaxAge = DefaultRawMaxAge
	}
	if o.PublishTimeout <= 0 {
		o.PublishTimeout = DefaultPublishTimeout
	}
	if o.CloseTimeout <= 0 {
		o.CloseTimeout = DefaultCloseTimeout
	}
	if o.jitter == nil {
		o.jitter = jitter
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(maxDecodedChunk))
	if err != nil {
		return nil, err
	}
	p := &Publisher{o: o, log: log.With("lease", leader.LeaseEvents), all: o.Sinks, dec: dec}
	typed := events.TypedSinks(o.Events)
	for _, s := range o.Sinks {
		if slices.Contains(typed, s.Name()) {
			p.typed = append(p.typed, s)
		}
		if s.Name() == events.SinkKafka && events.RawStreamOn(o.Events) {
			p.raw = s
		}
	}
	return p, nil
}

// CleanupOnly reports whether no loop runs (events.sinks is [], or no
// stream reaches a configured sink): the publisher then takes the lease one
// time, runs the cleanup and releases the lease (Spec 3.4.7).
//
// Design choice: a configuration in which no stream reaches a sink (the
// load warning of Spec 7.9) is treated as sinks [].
func (p *Publisher) CleanupOnly() bool { return len(p.typed) == 0 && p.raw == nil }

// Run blocks until ctx ends. It first reads the bounds of the cleanup
// (readBounds), then runs the elector of the lease events with the
// publisher as its handler; at the end the elector releases the lease and
// Run closes the sinks. With CleanupOnly it returns after the first cleanup
// that passed; plumbline_leader{lease="events"} then stays 0 (Spec 3.4.7,
// Spec 7.9 "Configuration changes").
func (p *Publisher) Run(ctx context.Context) error {
	defer p.dec.Close()
	defer p.closeSinks(ctx)
	p.setLeader(false)
	if !p.readBounds(ctx) {
		return nil // ctx ended before the bounds were read; no take happened
	}
	ec := leader.ElectorConfig{Store: p.o.Lease, Lease: leader.LeaseEvents, Holder: p.o.Holder, Timings: p.o.Timings, Log: p.o.Log}
	if p.CleanupOnly() {
		rctx, cancel := context.WithCancel(ctx)
		defer cancel()
		el, err := leader.NewElector(ec)
		if err != nil {
			return err
		}
		return el.Run(rctx, handlerFunc(func(tctx context.Context, term leader.Term) {
			if err := p.cleanup(tctx, term.Fence); err == nil {
				cancel() // done: the elector releases the lease and Run returns
			}
		}))
	}
	ec.OnTake = func(leader.Term) { p.setLeader(true) }
	ec.OnEnd = func(leader.Fence) { p.setLeader(false) }
	el, err := leader.NewElector(ec)
	if err != nil {
		return err
	}
	return el.Run(ctx, p)
}

// readBounds reads the bounds of the cleanup one time, when the process
// starts and before its first take (Spec 7.9 "Configuration changes", Spec
// 3.4.7; M5 review m5s3 events-cleanup-rollout): the cleanup of each take of
// this process changes only the rows and chunks that existed then. A
// replica that still runs the old configuration during a rollout started
// before each writer of the new configuration, so it never removes a new
// sink from their rows or clears raw_pending of their chunks. A failed read
// waits as a failed send does (Spec 7.9 "Pacing") and reads again; the
// process takes no lease before the read passed. It returns false when ctx
// ends first.
//
// Design choice: the bounds are read when the publisher starts, after the
// pool opened and the schema wait passed (Spec 3.7.2); the configuration of
// the process was read a moment before. Spec 7.9 names the start of the
// replica, not a time measured on the clock of the Pod.
func (p *Publisher) readBounds(ctx context.Context) bool {
	for n := 1; ; n++ {
		b, err := p.o.Store.Bounds(ctx)
		if err == nil {
			p.bounds = b
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		p.log.Warn("reading the start bounds of the event cleanup failed; the publisher reads them again", "error", err.Error())
		sleep(ctx, p.backoff(n))
		if ctx.Err() != nil {
			return false
		}
	}
}

type handlerFunc func(context.Context, leader.Term)

func (h handlerFunc) Lead(ctx context.Context, t leader.Term) { h(ctx, t) }

func (p *Publisher) closeSinks(ctx context.Context) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.o.CloseTimeout)
	defer cancel()
	for _, s := range p.all {
		if err := s.Close(cctx); err != nil {
			p.log.Warn("closing an event sink failed", "sink", s.Name(), "error", err.Error())
		}
	}
}

func (p *Publisher) setLeader(held bool) {
	if p.o.SetLeader != nil {
		p.o.SetLeader(held)
	}
}

// Lead implements leader.Handler: the cleanup of the configuration changes,
// then the loops until the term ends. A failed cleanup is tried again
// beside the loops (retryCleanup). A failed fence ends all loops and the
// term.
func (p *Publisher) Lead(ctx context.Context, term leader.Term) {
	cleanupErr := p.cleanup(ctx, term.Fence)
	if isNotLeader(cleanupErr) {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	run := func(loop func(context.Context, leader.Fence) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := loop(ctx, term.Fence); isNotLeader(err) {
				p.log.Warn("the fence of the lease failed; the publisher stops", "lease_epoch", term.Fence.Epoch)
				cancel()
			}
		}()
	}
	for _, s := range p.typed {
		run(func(ctx context.Context, f leader.Fence) error { return p.typedLoop(ctx, f, s) })
	}
	if p.raw != nil {
		run(p.rawLoop)
	}
	if cleanupErr != nil && ctx.Err() == nil {
		run(p.retryCleanup)
	}
	wg.Wait()
}

// retryCleanup runs the cleanup again after a failure, with the waits of a
// failed send (Spec 7.9 "Pacing"), until it passes, the fence fails or the
// term ends (Spec 7.9 "Configuration changes"). The loops do not wait for
// it. It keeps the bounds of the start of the process. A failed fence is
// returned, which ends the term.
func (p *Publisher) retryCleanup(ctx context.Context, f leader.Fence) error {
	for n := 1; ; n++ {
		sleep(ctx, p.backoff(n))
		if ctx.Err() != nil {
			return nil
		}
		if err := p.cleanup(ctx, f); err == nil || isNotLeader(err) {
			return err
		}
	}
}

// cleanup removes the sinks that are not configured from pending_sinks and
// clears raw_pending when the raw stream is off, in the rows and chunks
// inside the bounds of this process (readBounds); it counts these items as
// dropped (Spec 7.9 "Configuration changes"; Design choice: M5 Q-56). Each
// take of the process runs it again with the same bounds, so a row of a
// writer of the old configuration that committed after the last take is
// still removed. An item that such a writer adds after the start of every
// replica stays until the retention deletes it; the retention does not
// count it (Spec 3.6.2). The series of a sink that is no longer configured
// has no 0 sample before, so it first appears with the count; the alert
// PlumblineEventsDropped uses the first-event form (Spec 10.5.2). A failure
// other than the fence is logged; Lead runs the cleanup again inside the
// term (retryCleanup), and each later take runs it again too.
func (p *Publisher) cleanup(ctx context.Context, f leader.Fence) error {
	typed := make([]string, 0, len(p.typed))
	for _, s := range p.typed {
		typed = append(typed, s.Name())
	}
	d, err := p.o.Store.Cleanup(ctx, f, p.bounds, typed, p.raw != nil)
	for sink, n := range d.Typed {
		p.dropped(events.StreamTyped, sink, n)
	}
	if d.Raw > 0 {
		p.dropped(events.StreamRaw, events.SinkKafka, d.Raw)
	}
	if n := sum(d.Typed) + d.Raw; n > 0 {
		p.log.Warn("events of sinks or streams that are no longer configured are dropped",
			"typed_rows", sum(d.Typed), "raw_chunks", d.Raw)
	}
	if err != nil && !isNotLeader(err) && ctx.Err() == nil {
		p.log.Warn("the cleanup of the event sinks failed", "error", err.Error())
	}
	return err
}

func sum(m map[string]int64) int64 {
	var n int64
	for _, v := range m {
		n += v
	}
	return n
}

// typedLoop sends the typed rows of one sink (Spec 7.9 "Publisher" steps 1
// to 3 and the run rules).
func (p *Publisher) typedLoop(ctx context.Context, f leader.Fence, s events.Sink) error {
	slice := p.o.TypedBatch
	if s.Name() == events.SinkHTTP && p.o.Events.HTTP.BatchMaxEvents > 0 {
		slice = p.o.Events.HTTP.BatchMaxEvents // step 2: one call per slice of batchMaxEvents rows
	}
	var fails int
	for ctx.Err() == nil {
		rows, err := p.o.Store.ReadTyped(ctx, s.Name(), p.o.TypedBatch)
		if err != nil {
			if ctx.Err() == nil {
				p.log.Warn("reading the event outbox failed", "sink", s.Name(), "error", err.Error())
			}
			sleep(ctx, p.o.Idle)
			continue
		}
		failed := false
		for start := 0; start < len(rows) && !failed; start += slice {
			batch := rows[start:min(start+slice, len(rows))]
			ok, err := p.sendTyped(ctx, f, s, batch)
			if err != nil {
				return err
			}
			failed = !ok
		}
		switch {
		case failed:
			fails++
			sleep(ctx, p.backoff(fails))
		case len(rows) < p.o.TypedBatch:
			fails = 0
			sleep(ctx, p.o.Idle)
		default:
			fails = 0 // a full batch: loop at once
		}
	}
	return nil
}

// sendTyped sends one call and writes its result behind the fence. ok is
// false after a failed call. err is the error of a fenced write.
func (p *Publisher) sendTyped(ctx context.Context, f leader.Fence, s events.Sink, batch []Row) (ok bool, err error) {
	evs := make([]events.TypedEvent, len(batch))
	ids := make([]int64, len(batch))
	for i, r := range batch {
		evs[i], ids[i] = r.Event, r.ID
	}
	pctx, cancel := context.WithTimeout(ctx, p.publishTimeout(s))
	sendErr := s.PublishTyped(pctx, evs)
	cancel()
	var poison *events.PoisonError
	switch {
	case sendErr == nil:
		if err := p.o.Store.AckTyped(ctx, f, s.Name(), ids); err != nil {
			return false, p.writeErr(ctx, err)
		}
		p.published(events.StreamTyped, s.Name(), int64(len(ids)))
		return true, nil
	case errors.As(sendErr, &poison):
		good := make([]int64, 0, len(ids))
		for i, id := range ids {
			if !slices.Contains(poison.Index, i) {
				good = append(good, id)
			}
		}
		if len(good) > 0 {
			if err := p.o.Store.AckTyped(ctx, f, s.Name(), good); err != nil {
				return false, p.writeErr(ctx, err)
			}
			p.published(events.StreamTyped, s.Name(), int64(len(good)))
		}
		// Each item counts, and records last_error, with its own code
		// (Spec 7.9 "Failure records"; M5 review kafka-poison-code).
		codes, items := poison.ByCode()
		for _, code := range codes {
			bad := make([]int64, len(items[code]))
			for j, i := range items[code] {
				bad[j] = ids[i]
			}
			n, err := p.o.Store.DropTyped(ctx, f, s.Name(), bad, code)
			if err != nil {
				return false, p.writeErr(ctx, err)
			}
			p.sinkErrors(s.Name(), code, int64(len(bad)))
			p.dropped(events.StreamTyped, s.Name(), n)
			p.log.Warn("the sink refused events for good; they are dropped", "sink", s.Name(), "code", code, "events", len(bad))
		}
		return true, nil
	case ctx.Err() != nil:
		return false, nil // the term ends; no failure record
	default:
		code := events.ErrorCode(sendErr)
		p.sinkErrors(s.Name(), code, 1)
		p.log.Warn("sending events failed", "sink", s.Name(), "code", code, "events", len(ids), "error", sendErr.Error())
		if err := p.o.Store.FailTyped(ctx, f, s.Name(), ids, code); err != nil {
			return false, p.writeErr(ctx, err)
		}
		return false, nil
	}
}

// publishTimeout is the bound of one Publish call of s: the bound of the
// sink (events.PublishBounder), else PublishTimeout.
func (p *Publisher) publishTimeout(s events.Sink) time.Duration {
	if b, ok := s.(events.PublishBounder); ok {
		if d := b.PublishBound(); d > 0 {
			return d
		}
	}
	return p.o.PublishTimeout
}

// writeErr returns the error of a fenced write that ends the loop: the
// fence failed. Another error is logged; the rows stay pending, and the
// next read sends them again (U-25).
func (p *Publisher) writeErr(ctx context.Context, err error) error {
	if isNotLeader(err) {
		return err
	}
	if ctx.Err() == nil {
		p.log.Warn("a fenced write of the publisher failed", "error", err.Error())
	}
	return nil
}

// rawLoop sends the raw stream to the kafka sink (Spec 7.9 "Publisher"
// step 4, "Raw batches", "Raw drops", "Poison items").
func (p *Publisher) rawLoop(ctx context.Context, f leader.Fence) error {
	var fails int
	for ctx.Err() == nil {
		chunks, err := p.o.Store.ReadRaw(ctx, p.o.RawBatch, p.o.RawMaxAge)
		if err != nil {
			if ctx.Err() == nil {
				p.log.Warn("reading the raw chunks failed", "error", err.Error())
			}
			sleep(ctx, p.o.Idle)
			continue
		}
		// A read that ends at the byte bound is full too: more chunks wait.
		// sendRaw drops the stored data of the chunks, so the size counts
		// before it.
		full := len(chunks) >= p.o.RawBatch || rawSize(chunks) >= rawReadBytes
		ok, err := p.sendRaw(ctx, f, chunks)
		if err != nil {
			return err
		}
		switch {
		case !ok:
			fails++
			sleep(ctx, p.backoff(fails))
		case !full:
			fails = 0
			sleep(ctx, p.o.Idle)
		default:
			fails = 0
		}
	}
	return nil
}

// The bounds of the raw stream (Spec 7.9 "Raw batches", Spec 10.2.3;
// ADR-039; M5 review m5s4 raw-batch-oom). The code of a job writes the
// lines, so no bound depends on the text of a line. The memory of a call
// grows with its lines: the kafka sink holds a record with its headers for
// each line, about 700 bytes besides the text, and a chunk of 256 KiB can
// hold about 20,000 short lines. A call ends with the line that reaches
// rawCallLines lines or rawCallBytes bytes of text. A read ends with the
// chunk that reaches rawReadBytes of stored data, because a chunk can hold
// one line of 1 MiB that does not compress.
const (
	rawCallLines = 5000
	rawCallBytes = 1 << 20
	rawReadBytes = 8 << 20
)

// rawSize is the stored data of the chunks of one read.
func rawSize(chunks []Chunk) (n int) {
	for _, c := range chunks {
		n += len(c.Data)
	}
	return n
}

// rawCall collects the lines of one PublishRaw call, and the chunks whose
// last line is in this call (or that have no line to send).
type rawCall struct {
	lines []events.RawLine
	bytes int
	done  []int64
}

// full reports a call that has reached a bound: a call ends with the line
// that reaches rawCallLines lines or rawCallBytes bytes of text.
func (c *rawCall) full() bool {
	return len(c.lines) >= rawCallLines || c.bytes >= rawCallBytes
}

// sendRaw handles one read of chunks: the expired chunks are skipped and
// counted, the chunks that do not decode are poison items, and the lines
// of the others go to the sink in (job_id, seq) order, in calls within the
// bounds of rawCall. The chunks are decoded one at a time, when their lines
// are due. A chunk is acknowledged after the call with its last line, so
// after a failed call the next read sends only the chunks again that are
// not complete (U-25).
func (p *Publisher) sendRaw(ctx context.Context, f leader.Fence, chunks []Chunk) (ok bool, err error) {
	slices.SortFunc(chunks, func(a, b Chunk) int {
		return cmp.Or(bytes.Compare(a.JobID[:], b.JobID[:]), cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.Attempt, b.Attempt))
	})
	var expired []int64
	for _, c := range chunks {
		if c.Expired {
			expired = append(expired, c.ID)
		}
	}
	if len(expired) > 0 {
		n, err := p.o.Store.AckRaw(ctx, f, expired)
		if err != nil {
			return false, p.writeErr(ctx, err)
		}
		p.dropped(events.StreamRaw, events.SinkKafka, n)
		p.log.Warn("raw chunks older than the 7-day bound are dropped", "chunks", n)
	}
	var call rawCall
	for i, c := range chunks {
		chunks[i].Data = nil // the decoded lines replace the stored data
		if c.Expired {
			continue
		}
		data, err := p.dec.DecodeAll(c.Data, nil)
		if err != nil {
			n, err := p.o.Store.AckRaw(ctx, f, []int64{c.ID})
			if err != nil {
				return false, p.writeErr(ctx, err)
			}
			p.sinkErrors(events.SinkKafka, events.CodeDecode, n)
			p.dropped(events.StreamRaw, events.SinkKafka, n)
			p.log.Warn("a raw chunk that does not decode is dropped", "chunks", n)
			continue
		}
		job := c.JobID.String()
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			out, ok := events.PrepareRawLine(line, c.Org)
			if !ok {
				continue
			}
			// A full call goes out when the next line is due, so a chunk
			// whose last line ends a call is complete with that call.
			// Design choice: M5 review m5s4 raw-batch-oom.
			if call.full() {
				if ok, err := p.publishRaw(ctx, f, &call); !ok {
					return false, err
				}
			}
			call.lines = append(call.lines, events.RawLine{JobID: job, Org: c.Org, Repository: c.Repository, Line: out})
			call.bytes += len(out)
		}
		call.done = append(call.done, c.ID)
	}
	return p.publishRaw(ctx, f, &call)
}

// publishRaw sends the lines of call, acknowledges its complete chunks
// behind the fence and empties it. ok is false after a failed call; err is
// the error of a fenced write that ends the term.
func (p *Publisher) publishRaw(ctx context.Context, f leader.Fence, call *rawCall) (ok bool, err error) {
	published := int64(len(call.lines))
	if len(call.lines) > 0 {
		pctx, cancel := context.WithTimeout(ctx, p.publishTimeout(p.raw))
		sendErr := p.raw.PublishRaw(pctx, call.lines)
		cancel()
		var poison *events.PoisonError
		switch {
		case sendErr == nil:
		case errors.As(sendErr, &poison):
			codes, items := poison.ByCode()
			for _, code := range codes {
				n := int64(len(items[code]))
				published -= n
				p.sinkErrors(events.SinkKafka, code, n)
				p.dropped(events.StreamRaw, events.SinkKafka, n)
				p.log.Warn("the sink refused raw lines for good; they are dropped", "code", code, "lines", n)
			}
		case ctx.Err() != nil:
			return false, nil
		default:
			code := events.ErrorCode(sendErr)
			p.sinkErrors(events.SinkKafka, code, 1)
			p.log.Warn("sending raw lines failed", "sink", events.SinkKafka, "code", code, "lines", len(call.lines), "error", sendErr.Error())
			return false, nil
		}
	}
	if len(call.done) > 0 {
		if _, err := p.o.Store.AckRaw(ctx, f, call.done); err != nil {
			return false, p.writeErr(ctx, err)
		}
	}
	p.published(events.StreamRaw, events.SinkKafka, published)
	// New slices: a sink whose call ended at its deadline can still hold
	// the old ones.
	*call = rawCall{}
	return true, nil
}

// backoff is the wait after the n-th failed send in a row: 5 s, 10 s, ...
// up to 5 minutes, with jitter (Spec 7.9 "Pacing").
func (p *Publisher) backoff(n int) time.Duration {
	d := p.o.BackoffMin
	for i := 1; i < n && d < p.o.BackoffMax; i++ {
		d *= 2
	}
	return min(p.o.jitter(min(d, p.o.BackoffMax)), p.o.BackoffMax)
}

// jitter returns a wait in [0.8 d, 1.2 d].
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	return d*4/5 + time.Duration(rand.Int64N(int64(d*2/5)+1))
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (p *Publisher) published(stream, sink string, n int64) {
	if p.o.Metrics != nil && n > 0 {
		p.o.Metrics.EventsPublished.WithLabelValues(stream, sink).Add(float64(n))
	}
}

// dropped adds n to plumbline_events_dropped_total; the series exists
// with 0 also for n = 0 once the publisher saw the pair (Spec 7.9).
func (p *Publisher) dropped(stream, sink string, n int64) {
	if p.o.Metrics != nil {
		p.o.Metrics.EventsDropped.WithLabelValues(stream, sink).Add(float64(n))
	}
}

func (p *Publisher) sinkErrors(sink, code string, n int64) {
	if p.o.Metrics != nil && n > 0 {
		p.o.Metrics.EventsSinkErrors.WithLabelValues(sink, code).Add(float64(n))
	}
}
