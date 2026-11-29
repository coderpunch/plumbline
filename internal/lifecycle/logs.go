package lifecycle

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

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
			c.o.Log.Warn("lifecycle: the log stream did not end after the container end", "job", js.job.ID)
		}
		t.Stop()
	}
	cp.cancel()
	<-cp.done
}

// storeTries is the number of failed stores of the same rows before the
// capture drops them. Design choice: a store whose commit answer was lost
// would else fail forever on the primary key.
const storeTries = 3

// runCapture follows the Pod log and stores the chunks: whole lines, at most
// one flush each LogFlush, so a line is stored within about 1 s (Spec 5.11.1,
// KT-04). Each line is redacted with the exact secret bytes of the job
// before it is stored.
func (c *Controller) runCapture(ctx context.Context, t *term, js *jobState, cp *capture) {
	log := c.o.Log.With("job", js.job.ID, "attempt", js.job.Attempt)
	next, last, err := c.o.Resume(ctx, js.id, js.job.Attempt)
	if err != nil {
		c.o.Metrics.LogCaptureErrors.WithLabelValues("store").Inc()
		log.Warn("lifecycle: read of the stored chunks failed; no live capture", "error", err.Error())
		return
	}
	js.mu.Lock()
	secrets := js.secrets
	js.mu.Unlock()
	w, err := logstore.NewChunkWriter(logstore.ChunkWriterConfig{
		JobID: js.id, Attempt: js.job.Attempt, Secrets: secrets, NextSeq: next, After: last,
	})
	if err != nil {
		log.Warn("lifecycle: chunk writer", "error", err.Error())
		return
	}
	lines := make(chan logLine, 256)
	go c.follow(ctx, js, cp, last, lines)

	var (
		pending   []queue.ChunkRow
		failures  int
		lastFlush time.Time
		armed     bool
		// Only a capture from the first line observes the start time; a
		// resumed capture does not see the first CLI line.
		first = next == 0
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
		err := c.o.Queue.StoreChunk(ctx, t.f, queue.Chunk{JobID: js.id, Attempt: js.job.Attempt, Rows: pending})
		if err != nil {
			c.o.Metrics.LogCaptureErrors.WithLabelValues("store").Inc()
			t.fail(err)
			if failures++; failures >= storeTries {
				log.Warn("lifecycle: store of log chunks failed; the chunks are dropped", "error", err.Error())
				pending, failures = nil, 0
			}
			return
		}
		raw := 0
		for _, r := range pending {
			raw += r.RawBytes
		}
		c.o.Metrics.LogCaptureBytes.Add(float64(raw))
		pending, failures = nil, 0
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
				for range storeTries {
					flush()
					if len(pending) == 0 || ctx.Err() != nil {
						break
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
func (c *Controller) follow(ctx context.Context, js *jobState, cp *capture, since time.Time, out chan<- logLine) {
	defer close(out)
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
		for {
			line, rerr := readLine(r, logstore.DefaultLineBytes+64)
			if len(line) > 0 || rerr == nil {
				ts, body := splitTimestamp(line)
				if filter && !ts.After(since) {
					if rerr != nil {
						err = rerr
						break
					}
					continue
				}
				filter = false
				since = ts
				select {
				case out <- logLine{t: ts, body: body}:
				case <-ctx.Done():
					_ = rc.Close()
					return
				}
			}
			if rerr != nil {
				err = rerr
				break
			}
		}
		_ = rc.Close()
		if !errors.Is(err, io.EOF) && ctx.Err() == nil {
			c.o.Metrics.LogCaptureErrors.WithLabelValues("follow").Inc()
		}
		if cp.ended.Load() || c.containerEnded(js) {
			return
		}
		if !sleep(ctx, c.t.LogFlush) {
			return
		}
	}
}

func (c *Controller) containerEnded(js *jobState) bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.gone || (js.pod != nil && viewOf(js.pod).ended)
}

// readLine reads one line without its end. A line longer than max is cut at
// max; the rest of it is read and dropped (Spec 5.11.1: the controller cuts
// a line longer than 1 MiB).
func readLine(r *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		if room := max - len(line); room > 0 {
			line = append(line, frag[:min(len(frag), room)]...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		line = bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		return line, err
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
