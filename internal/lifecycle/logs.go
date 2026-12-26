package lifecycle

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/queue"
)

// capture is the live capture of the stdout of one attempt (Spec 5.11.1).
type capture struct {
	cancel context.CancelFunc
	done   chan struct{}
	ended  atomic.Bool // the container ended: the end of the stream is the end of the log
}

// Bounds of the memory of the captures (Spec 5.11.1 "Memory"). The log
// stays on the node until a capture reads it. So a capture that has no room,
// or that cannot store its lines, reads no more, and it drops none.
const (
	// itemBytes bounds the lines that the reader of a stream gives to the
	// writer together. One longer line goes alone.
	itemBytes = 64 << 10
	// flushBytes is the text that makes a capture store its chunks before
	// LogFlush has passed.
	flushBytes = 1 << 20
	// captureBytes bounds the text that all captures of the process hold
	// together, from the stream to the commit in PostgreSQL.
	captureBytes = 64 << 20
	// lineCost is the memory of one line beside its text.
	lineCost = 192
	// captureStores bounds the captures that store chunks at the same time.
	// Each store holds the lease row, so stores that overlap without an end
	// keep the renewal of the lease out (Spec 3.4.3, RISK-24).
	captureStores = 2
)

type logLine struct {
	t    time.Time
	body []byte
	part bool // the end of the line is missing (logstore.ChunkWriter.WritePart)
}

// logItem is what the reader of a stream gives to the writer at a time. room
// is its share of Controller.logRoom; the writer gives it back.
type logItem struct {
	lines []logLine
	room  int64
}

// startCapture starts the capture of the job once.
func (c *Controller) startCapture(t *term, js *jobState) {
	js.mu.Lock()
	if js.capture != nil {
		js.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(t.ctx)
	cp := &capture{cancel: cancel, done: make(chan struct{})}
	js.capture = cp
	js.mu.Unlock()
	t.wg.Go(func() {
		defer close(cp.done)
		defer cancel()
		c.runCapture(ctx, t, js, cp)
	})
}

// stopCapture ends the capture at the end of the term; the next leader
// follows the log again (Spec 5.11.1).
func (c *Controller) stopCapture(js *jobState) {
	js.mu.Lock()
	cp := js.capture
	js.mu.Unlock()
	if cp != nil {
		cp.cancel()
	}
}

// drainCapture waits for the last lines after the container end, at most
// CaptureDrain, then ends the capture.
func (c *Controller) drainCapture(js *jobState, wait bool) {
	js.mu.Lock()
	cp := js.capture
	js.mu.Unlock()
	if cp == nil {
		return
	}
	cp.ended.Store(true)
	if wait {
		t := time.NewTimer(c.t.CaptureDrain)
		select {
		case <-cp.done:
		case <-t.C:
			c.o.Log.Warn("lifecycle: the log stream did not end after the container end", "job_id", js.job.ID)
		}
		t.Stop()
	}
	cp.cancel()
	<-cp.done
}

// runCapture follows the Pod log and stores the chunks: whole lines, one
// flush each LogFlush or each flushBytes, so a line is stored within about
// 1 s (Spec 5.11.1, KT-04). Each line is redacted with the exact secret
// bytes of the job before it is stored.
//
// While a store fails, the chunks wait for the next flush and the capture
// reads no more lines, so an outage of the database loses no line and needs
// no more memory. After limits.uploads.logMaxBytes of text the capture reads
// on, but it stores no more lines.
func (c *Controller) runCapture(ctx context.Context, t *term, js *jobState, cp *capture) {
	log := c.o.Log.With("job_id", js.job.ID, "attempt", js.job.Attempt)
	next, last, stored, ok := c.resume(ctx, js, log)
	if !ok {
		return
	}
	js.mu.Lock()
	secrets := js.secrets
	js.mu.Unlock()
	w, err := logstore.NewChunkWriter(logstore.ChunkWriterConfig{
		JobID: js.id, Attempt: js.job.Attempt, Secrets: secrets, NextSeq: next, After: last,
		MaxBytes: c.o.Config.Limits.Uploads.LogMaxBytes.Bytes(), StoredBytes: stored,
		// Spec 7.9 "Streams": the rows wait for the raw event stream only
		// when the sink kafka and events.rawStream are configured.
		RawPending: events.RawStreamOn(c.o.Config.Events),
		Encoder:    c.chunkEnc,
	})
	if err != nil {
		log.Warn("lifecycle: chunk writer", "error", err.Error())
		return
	}
	defer func() {
		if n := w.Dropped(); n > 0 {
			log.Warn("lifecycle: the stdout is larger than limits.uploads.logMaxBytes; its last lines are not stored", "lines", n)
		}
	}()
	items := make(chan logItem)
	go c.follow(ctx, js, cp, last, w.LineLimit()+stampRoom, items)

	var (
		pending []queue.ChunkRow // the rows whose store failed
		held    int64            // the room of the text in w and in pending
		warned  bool             // the warning of this outage was logged
		// Only a capture from the first line observes the start time; a
		// resumed capture does not see the first CLI line. The seq counts
		// across the attempts of the job (Spec 5.11.1), so the attempt
		// starts from its first line when it has no stored line (zero time).
		first = last.IsZero()
	)
	defer func() { c.logRoom.Release(held) }()
	timer := time.NewTimer(0) // the first lines do not wait
	defer timer.Stop()
	flush := func() {
		// The time counts from the end of a flush: a slow database gets the
		// lines of LogFlush in one store, and not each item in its own store.
		defer timer.Reset(c.t.LogFlush)
		if len(pending) > 0 {
			// A store that failed can have committed with its answer lost.
			// The stored rows have a seq below the next seq; a retry with
			// them would fail on UNIQUE (job_id, attempt, seq) forever.
			next, _, _, err := c.o.Resume(ctx, js.id, js.job.Attempt)
			if err != nil {
				c.o.Metrics.LogCaptureErrors.WithLabelValues("store").Inc()
				return
			}
			for len(pending) > 0 && pending[0].Seq < next {
				pending = pending[1:]
			}
		} else if ch, ok := w.Flush(); ok {
			pending = ch.Rows
		}
		if len(pending) > 0 {
			if c.logStores.Acquire(ctx, 1) != nil {
				return // ctx ended
			}
			err := c.o.Queue.StoreChunk(ctx, t.f, queue.Chunk{JobID: js.id, Attempt: js.job.Attempt, Rows: pending})
			c.logStores.Release(1)
			if err != nil {
				c.o.Metrics.LogCaptureErrors.WithLabelValues("store").Inc()
				t.fail(err)
				// Spec 5.11.1, Spec 10.1.2: the rows wait for the next flush,
				// so an outage of the database loses no line. Each row keeps
				// its seq and its bytes.
				if !warned {
					warned = true
					log.Warn("lifecycle: store of log chunks failed; the chunks wait for the next flush", "error", err.Error())
				}
				return
			}
			raw := 0
			for _, r := range pending {
				raw += r.RawBytes
			}
			c.o.Metrics.LogCaptureBytes.Add(float64(raw))
		}
		c.logRoom.Release(held)
		pending, held, warned = nil, 0, false
	}
	for {
		in, due := items, timer.C
		switch {
		case len(pending) > 0:
			in = nil
		case w.Held() == 0:
			due = nil
		}
		select {
		case <-ctx.Done():
			return
		case it, ok := <-in:
			if !ok {
				// The end of the log: store the rest until it is stored or the
				// capture ends (the drain of drainCapture, the term end).
				for flush(); len(pending) > 0; flush() {
					if !sleep(ctx, c.t.LogFlush) {
						return
					}
				}
				return
			}
			if first {
				first = false
				c.observeStartup(js, it.lines[0].t)
			}
			before := w.Held()
			for _, l := range it.lines {
				if l.part {
					w.WritePart(l.t, l.body)
				} else {
					w.WriteLine(l.t, l.body)
				}
			}
			// The rest of the room is for the memory beside the text, and for
			// the lines that w did not take.
			text := min(int64(w.Held()-before), it.room)
			c.logRoom.Release(it.room - text)
			held += text
			if w.Held() >= flushBytes {
				flush()
			}
		case <-due:
			flush()
		}
	}
}

// resume reads the seq of the next chunk, the time of the last stored line
// and the stored bytes (Spec 5.11.1, Spec 5.10.6). A failed read is tried
// again each LogFlush until it works or the capture ends (ctx), so one short
// database error at the container start does not turn off the live capture
// and the fallback log of Spec 5.11.2 for the whole attempt. Each failure
// counts in plumbline_log_capture_errors_total{kind="store"}; the warning
// comes once. A read that works after the container end still follows the log
// while the Pod exists. ok is false when ctx ended.
func (c *Controller) resume(ctx context.Context, js *jobState, log logger) (next int, last time.Time, stored int64, ok bool) {
	warned := false
	for {
		next, last, stored, err := c.o.Resume(ctx, js.id, js.job.Attempt)
		if err == nil {
			return next, last, stored, true
		}
		if ctx.Err() != nil {
			return 0, time.Time{}, 0, false
		}
		c.o.Metrics.LogCaptureErrors.WithLabelValues("store").Inc()
		if !warned {
			warned = true
			log.Warn("lifecycle: read of the stored chunks failed; the capture tries again", "error", err.Error())
		}
		if !sleep(ctx, c.t.LogFlush) {
			return 0, time.Time{}, 0, false
		}
	}
}

// observeStartup observes plumbline_job_startup_seconds: Pod create to the
// first CLI log line (Spec 10.4.5).
func (c *Controller) observeStartup(js *jobState, at time.Time) {
	js.mu.Lock()
	created, seen := js.createdAt, !js.firstLine.IsZero()
	if !seen {
		js.firstLine = at
	}
	js.mu.Unlock()
	if !seen && !created.IsZero() && at.After(created) {
		c.o.Metrics.JobStartup.WithLabelValues(js.job.Pool).Observe(at.Sub(created).Seconds())
	}
}

// follow reads the log stream and gives the lines to the writer. It follows
// again after a cut of the stream while the container runs, with sinceTime
// at the last line; it drops the lines of the new stream that are not later
// than that line (Spec 5.11.1). It closes out at the end. limit is the
// number of bytes of a line that it keeps.
//
// A stream can end in the middle of a line (an API server restart, a reset
// connection). The part of the line can end inside a secret, and the exact
// replace of Spec 5.11.1 cannot match a secret whose end is missing. So the
// part is neither sent nor the new sinceTime: after a reconnect the stream
// sends the full line again (sinceTime is inclusive). Only at the end of the
// log is the part sent, see lastPart.
func (c *Controller) follow(ctx context.Context, js *jobState, cp *capture, since time.Time, limit int, out chan<- logItem) {
	defer close(out)
	s := lineSender{ctx: ctx, all: c.logRoom, out: out}
	defer s.release()
	for ctx.Err() == nil {
		rc, err := c.o.Logs.Follow(ctx, c.o.Namespace, js.podName, since)
		if err != nil {
			c.o.Metrics.LogCaptureErrors.WithLabelValues("follow").Inc()
			if cp.ended.Load() || !sleep(ctx, c.t.LogFlush) {
				return
			}
			continue
		}
		r := bufio.NewReaderSize(rc, itemBytes)
		filter := !since.IsZero()
		var part []byte // the last line of the stream without its end
		partCut := false
		for {
			// A line does not wait here for the next line.
			if buf, _ := r.Peek(r.Buffered()); bytes.IndexByte(buf, '\n') < 0 && !s.send() {
				break // ctx ended
			}
			line, truncated, rerr := readLine(r, limit, func() error { return s.take(int64(limit) + lineCost) })
			if rerr != nil {
				// ReadSlice gives an error only before a '\n'.
				part, partCut, err = line, truncated, rerr
				break
			}
			ts, body := splitTimestamp(line)
			if filter && !ts.After(since) {
				s.release()
				continue
			}
			filter = false
			since = ts
			if !s.add(logLine{t: ts, body: body, part: truncated}) {
				break // ctx ended
			}
		}
		_ = rc.Close()
		if !errors.Is(err, io.EOF) && ctx.Err() == nil {
			c.o.Metrics.LogCaptureErrors.WithLabelValues("follow").Inc()
		}
		if cp.ended.Load() || c.containerEnded(js) {
			if l, ok := lastPart(part, partCut, err, filter, since); ok && s.add(l) {
				s.send()
			}
			return
		}
		s.release() // the part comes again
		if !sleep(ctx, c.t.LogFlush) {
			return
		}
	}
}

// lineSender gives the lines of one stream to the writer in items. The text
// of an item has its share of the room of all captures. The sender waits for
// a share only while it has none, so two captures never wait for each other.
type lineSender struct {
	ctx  context.Context
	all  *semaphore.Weighted // Controller.logRoom
	out  chan<- logItem
	item logItem // room: the text that waits for send
	room int64   // the share that the sender has
}

// take waits for a share of n bytes. The error is that of the ended ctx.
func (s *lineSender) take(n int64) error {
	if err := s.all.Acquire(s.ctx, n); err != nil {
		return err
	}
	s.room = n
	return nil
}

// release gives back the share of a line that is not sent.
func (s *lineSender) release() {
	s.all.Release(s.room)
	s.room = 0
}

// add adds a line to the item and sends an item that is full. It is false
// when ctx ended.
func (s *lineSender) add(l logLine) bool {
	n := int64(cap(l.body)) + lineCost
	if s.item.room+n > itemBytes && !s.send() {
		return false
	}
	s.item.lines = append(s.item.lines, l)
	s.item.room += n
	return s.item.room < itemBytes || s.send()
}

// send gives the item to the writer. It is false when ctx ended.
func (s *lineSender) send() bool {
	if len(s.item.lines) == 0 {
		return true
	}
	// A line longer than the buffer of the reader has its share already.
	if s.room == 0 && s.take(s.item.room) != nil {
		return false
	}
	s.item.room = s.room
	select {
	case s.out <- s.item:
		s.item, s.room = logItem{}, 0
		return true
	case <-s.ctx.Done():
		return false
	}
}

// lastPart is the last line of the log when it has no end: a whole line when
// the stream ended with io.EOF (a last CLI line without a newline is
// complete), else a part of a line, whose end can be a part of a secret. A
// line that the filter of sinceTime drops, or that is empty, is not sent.
func lastPart(part []byte, cut bool, err error, filter bool, since time.Time) (logLine, bool) {
	if len(part) == 0 {
		return logLine{}, false
	}
	ts, body := splitTimestamp(part)
	if filter && !ts.After(since) || len(body) == 0 {
		return logLine{}, false
	}
	return logLine{t: ts, body: body, part: cut || !errors.Is(err, io.EOF)}, true
}

func (c *Controller) containerEnded(js *jobState) bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.gone || (js.pod != nil && viewOf(js.pod).ended)
}

// stampRoom is the room for the time stamp of timestamps=true and its
// space ("<RFC3339Nano> ", at most 36 bytes) before the line.
const stampRoom = 64

// readLine reads one line without its end. A line longer than max is cut at
// max; the rest of it is read and dropped, and truncated is true. A line
// that is longer than the buffer of r gets a buffer of max bytes; long takes
// the room for it, and its error ends the read.
func readLine(r *bufio.Reader, max int, long func() error) (line []byte, truncated bool, err error) {
	for {
		frag, err := r.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if full && line == nil {
			if err := long(); err != nil {
				return nil, false, err
			}
			line = make([]byte, 0, max)
		}
		room := max - len(line)
		if room > 0 {
			line = append(line, frag[:min(len(frag), room)]...)
		}
		if len(bytes.TrimSuffix(frag, []byte("\n"))) > room {
			truncated = true
		}
		if full {
			continue
		}
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		return line, truncated, err
	}
}

// splitTimestamp splits a line of timestamps=true: "<RFC3339Nano> <line>".
// A line without a valid time stamp gets the time of now.
func splitTimestamp(line []byte) (time.Time, []byte) {
	if i := bytes.IndexByte(line[:min(len(line), stampRoom)], ' '); i > 0 {
		if ts, err := time.Parse(time.RFC3339Nano, string(line[:i])); err == nil {
			return ts, line[i+1:]
		}
	}
	return time.Now(), line
}
