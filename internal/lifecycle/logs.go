package lifecycle

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"sync/atomic"
	"time"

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

type logLine struct {
	t    time.Time
	body []byte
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

// pendingChunkBytes bounds the stored bytes (zstd) of the chunk rows of one
// job that wait for a store that failed. Past it, the capture drops the
// oldest rows.
//
// Design choice: 4 MiB. Spec 5.11.1 keeps each line and gives no bound. A
// short outage of the database (a CNPG switchover, a restart, Spec 10.1.2)
// keeps all lines; only a long one with a large output loses the oldest
// ones, so the memory of the controller stays bounded for each job.
const pendingChunkBytes = 4 << 20

// runCapture follows the Pod log and stores the chunks: whole lines, at most
// one flush each LogFlush, so a line is stored within about 1 s (Spec 5.11.1,
// KT-04). Each line is redacted with the exact secret bytes of the job
// before it is stored.
func (c *Controller) runCapture(ctx context.Context, t *term, js *jobState, cp *capture) {
	log := c.o.Log.With("job_id", js.job.ID, "attempt", js.job.Attempt)
	next, last, ok := c.resume(ctx, js, log)
	if !ok {
		return
	}
	js.mu.Lock()
	secrets := js.secrets
	js.mu.Unlock()
	w, err := logstore.NewChunkWriter(logstore.ChunkWriterConfig{
		JobID: js.id, Attempt: js.job.Attempt, Secrets: secrets, NextSeq: next, After: last,
		// Spec 7.9 "Streams": the rows wait for the raw event stream only
		// when the sink kafka and events.rawStream are configured.
		RawPending: events.RawStreamOn(c.o.Config.Events),
	})
	if err != nil {
		log.Warn("lifecycle: chunk writer", "error", err.Error())
		return
	}
	lines := make(chan logLine, 256)
	go c.follow(ctx, js, cp, last, newLineCut(secrets), lines)

	var (
		pending   []queue.ChunkRow
		failed    bool // the last store of pending failed
		warned    bool // the warning of this outage was logged
		lastFlush time.Time
		armed     bool
		// Only a capture from the first line observes the start time; a
		// resumed capture does not see the first CLI line. The seq counts
		// across the attempts of the job (Spec 5.11.1), so the attempt
		// starts from its first line when it has no stored line (zero time).
		first = last.IsZero()
	)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	flush := func() {
		lastFlush = time.Now()
		if ch, ok := w.Flush(); ok {
			pending = append(pending, ch.Rows...)
		}
		if len(pending) == 0 {
			return
		}
		if failed {
			// A store that failed can have committed with its answer lost.
			// The stored rows have a seq below the next seq; a retry with
			// them would fail on UNIQUE (job_id, attempt, seq) forever.
			next, _, err := c.o.Resume(ctx, js.id, js.job.Attempt)
			if err != nil {
				c.o.Metrics.LogCaptureErrors.WithLabelValues("store").Inc()
				pending = c.capPending(pending, log)
				return
			}
			pending = slices.DeleteFunc(pending, func(r queue.ChunkRow) bool { return r.Seq < next })
			failed = false
			if len(pending) == 0 {
				return
			}
		}
		err := c.o.Queue.StoreChunk(ctx, t.f, queue.Chunk{JobID: js.id, Attempt: js.job.Attempt, Rows: pending})
		if err != nil {
			c.o.Metrics.LogCaptureErrors.WithLabelValues("store").Inc()
			t.fail(err)
			// Spec 5.11.1, Spec 10.1.2: the rows wait for the next flush, so a
			// short outage of the database loses no line. Each row keeps its
			// seq and its bytes.
			if !warned {
				warned = true
				log.Warn("lifecycle: store of log chunks failed; the chunks wait for the next flush", "error", err.Error())
			}
			failed = true
			pending = c.capPending(pending, log)
			return
		}
		raw := 0
		for _, r := range pending {
			raw += r.RawBytes
		}
		c.o.Metrics.LogCaptureBytes.Add(float64(raw))
		pending, warned = nil, false
	}
	arm := func() {
		if armed {
			return
		}
		armed = true
		timer.Reset(max(time.Until(lastFlush.Add(c.t.LogFlush)), time.Millisecond))
	}
	for {
		select {
		case <-ctx.Done():
			return
		case l, ok := <-lines:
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
				c.observeStartup(js, l.t)
			}
			w.WriteLine(l.t, l.body)
			if time.Since(lastFlush) >= c.t.LogFlush {
				flush()
			}
			arm() // the open chunk or a failed store waits for the next flush
		case <-timer.C:
			armed = false
			flush()
			if len(pending) > 0 {
				arm()
			}
		}
	}
}

// capPending drops the oldest rows while the waiting rows hold more than
// chunkCap stored bytes; a drop logs a warning and counts in
// plumbline_log_capture_errors_total{kind="store"}. The newest row stays.
func (c *Controller) capPending(pending []queue.ChunkRow, log logger) []queue.ChunkRow {
	size := 0
	for _, r := range pending {
		size += len(r.Data)
	}
	drop := 0
	for drop < len(pending)-1 && size > c.chunkCap {
		size -= len(pending[drop].Data)
		drop++
	}
	if drop == 0 {
		return pending
	}
	c.o.Metrics.LogCaptureErrors.WithLabelValues("store").Inc()
	log.Warn("lifecycle: the log chunks that wait for a store are over the cap; the oldest are dropped",
		"dropped", drop, "cap_bytes", c.chunkCap)
	return slices.Delete(pending, 0, drop)
}

// resume reads the seq of the next chunk and the time of the last stored
// line (Spec 5.11.1, Spec 5.10.6). A failed read is tried again each
// LogFlush until it works or the capture ends (ctx), so one short database
// error at the container start does not turn off the live capture and the
// fallback log of Spec 5.11.2 for the whole attempt. Each failure counts in
// plumbline_log_capture_errors_total{kind="store"}; the warning comes once.
// A read that works after the container end still follows the log while
// the Pod exists. ok is false when ctx ended.
func (c *Controller) resume(ctx context.Context, js *jobState, log logger) (next int, last time.Time, ok bool) {
	warned := false
	for {
		next, last, err := c.o.Resume(ctx, js.id, js.job.Attempt)
		if err == nil {
			return next, last, true
		}
		if ctx.Err() != nil {
			return 0, time.Time{}, false
		}
		c.o.Metrics.LogCaptureErrors.WithLabelValues("store").Inc()
		if !warned {
			warned = true
			log.Warn("lifecycle: read of the stored chunks failed; the capture tries again", "error", err.Error())
		}
		if !sleep(ctx, c.t.LogFlush) {
			return 0, time.Time{}, false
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

// follow reads the log stream and sends each line. It follows again after a
// cut of the stream while the container runs, with sinceTime at the last
// line; it drops the lines of the new stream that are not later than that
// line (Spec 5.11.1). It closes out at the end.
//
// A stream can end in the middle of a line (an API server restart, a reset
// connection). The part of the line can end inside a secret, and the exact
// replace of Spec 5.11.1 cannot match a secret whose end is missing. So the
// part is neither sent nor the new sinceTime: after a reconnect the stream
// sends the full line again (sinceTime is inclusive). Only at the end of the
// log is the part sent, see lastPart.
func (c *Controller) follow(ctx context.Context, js *jobState, cp *capture, since time.Time, cut lineCut, out chan<- logLine) {
	defer close(out)
	send := func(l logLine) bool {
		select {
		case out <- l:
			return true
		case <-ctx.Done():
			return false
		}
	}
	for ctx.Err() == nil {
		rc, err := c.o.Logs.Follow(ctx, c.o.Namespace, js.podName, since)
		if err != nil {
			c.o.Metrics.LogCaptureErrors.WithLabelValues("follow").Inc()
			if cp.ended.Load() || !sleep(ctx, c.t.LogFlush) {
				return
			}
			continue
		}
		r := bufio.NewReaderSize(rc, 64<<10)
		filter := !since.IsZero()
		var part []byte // the last line of the stream without its end
		partCut := false
		for {
			line, truncated, rerr := readLine(r, cut.limit())
			if rerr != nil {
				// ReadSlice gives an error only before a '\n'.
				part, partCut, err = line, truncated, rerr
				break
			}
			ts, body := splitTimestamp(line)
			if filter && !ts.After(since) {
				continue
			}
			filter = false
			since = ts
			if !send(logLine{t: ts, body: cut.body(body, truncated)}) {
				_ = rc.Close()
				return
			}
		}
		_ = rc.Close()
		if !errors.Is(err, io.EOF) && ctx.Err() == nil {
			c.o.Metrics.LogCaptureErrors.WithLabelValues("follow").Inc()
		}
		if cp.ended.Load() || c.containerEnded(js) {
			if l, ok := lastPart(part, partCut, err, filter, since, cut); ok {
				send(l)
			}
			return
		}
		if !sleep(ctx, c.t.LogFlush) {
			return
		}
	}
}

// lastPart is the last line of the log when it has no end: unchanged when
// the stream ended with io.EOF (a last CLI line without a newline is
// complete), else without its last tail bytes, where a part of a secret can
// be (lineCut.body). A part that the filter of sinceTime drops, or that is
// empty after the cut, is not sent.
func lastPart(part []byte, cut bool, err error, filter bool, since time.Time, lc lineCut) (logLine, bool) {
	if len(part) == 0 {
		return logLine{}, false
	}
	ts, body := splitTimestamp(part)
	if filter && !ts.After(since) {
		return logLine{}, false
	}
	body = lc.body(body, cut || !errors.Is(err, io.EOF))
	if len(body) == 0 {
		return logLine{}, false
	}
	return logLine{t: ts, body: body}, true
}

func (c *Controller) containerEnded(js *jobState) bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.gone || (js.pod != nil && viewOf(js.pod).ended)
}

// stampRoom is the room for the time stamp of timestamps=true and its
// space ("<RFC3339Nano> ", at most 36 bytes) before the line.
const stampRoom = 64

// lineCut is the cut of a long stdout line (Spec 5.11.1: the controller
// redacts the exact secret bytes before it stores a chunk, and cuts a line
// longer than 1 MiB). The reader keeps the longest secret minus one byte
// more than 1 MiB, so a secret that starts below the mark is complete in
// the kept bytes and its replace matches (Spec 11.3.2 rule 10).
type lineCut struct {
	secrets [][]byte
	tail    int // the length of the longest secret minus one
}

func newLineCut(secrets [][]byte) lineCut {
	l := lineCut{secrets: secrets}
	for _, s := range secrets {
		l.tail = max(l.tail, len(s)-1)
	}
	return l
}

// limit is the number of bytes of a raw line that the reader keeps.
func (l lineCut) limit() int { return logstore.DefaultLineBytes + stampRoom + l.tail }

// body redacts a line whose rest the reader dropped and cuts it to 1 MiB.
// Only the last tail bytes of the redacted text can hold a part of a secret
// that crossed the read limit, also when replacements before it moved the
// text: they are dropped before the cut. A line that the reader kept whole
// goes to the chunk writer as it is; the writer redacts and cuts it.
func (l lineCut) body(body []byte, truncated bool) []byte {
	if !truncated {
		return body
	}
	body = logstore.Redact(body, l.secrets)
	body = body[:max(len(body)-l.tail, 0)]
	return body[:min(len(body), logstore.DefaultLineBytes)]
}

// readLine reads one line without its end. A line longer than max is cut at
// max; the rest of it is read and dropped, and truncated is true.
func readLine(r *bufio.Reader, max int) (line []byte, truncated bool, err error) {
	for {
		frag, err := r.ReadSlice('\n')
		room := max - len(line)
		if room > 0 {
			line = append(line, frag[:min(len(frag), room)]...)
		}
		if len(bytes.TrimSuffix(frag, []byte("\n"))) > room {
			truncated = true
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		return line, truncated, err
	}
}

// splitTimestamp splits a line of timestamps=true: "<RFC3339Nano> <line>".
// A line without a valid time stamp gets the time of now.
func splitTimestamp(line []byte) (time.Time, []byte) {
	if i := bytes.IndexByte(line, ' '); i > 0 {
		if ts, err := time.Parse(time.RFC3339Nano, string(line[:i])); err == nil {
			return ts, line[i+1:]
		}
	}
	return time.Now(), line
}
