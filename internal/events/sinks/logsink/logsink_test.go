package logsink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/events"
)

type countWriter struct {
	bytes.Buffer
	writes int
	fail   bool
}

func (w *countWriter) Write(p []byte) (int, error) {
	if w.fail {
		return 0, errors.New("disk full")
	}
	w.writes++
	return w.Buffer.Write(p)
}

func event(id string) events.TypedEvent {
	return events.TypedEvent{ID: id, Type: events.TypeJobFinished, SchemaVersion: 1,
		Time: time.Date(2026, 11, 28, 10, 21, 44, 310e6, time.UTC), Org: "coderpunch", Repository: "coderpunch/h3xinfra",
		JobID: "fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", Data: json.RawMessage(`{"status":"success","durationMs":null}`), Key: "coderpunch/h3xinfra"}
}

// UT-15 (Spec 7.9 "Sinks" table and "Log sink"; M5 Q-60): one line per
// event with one Write call, the common fields of Spec 10.6 in the order
// time, level, msg, role, version, replica, then event; level info.
func TestLine(t *testing.T) {
	w := &countWriter{}
	now := time.Date(2026, 12, 1, 8, 0, 0, 5e6, time.FixedZone("x", 3600))
	s := New(Options{Out: w, Role: "api", Version: "1.5.0", Replica: "plumbline-api-0", Now: func() time.Time { return now }})
	if err := s.PublishTyped(context.Background(), []events.TypedEvent{event("981"), event("982")}); err != nil {
		t.Fatal(err)
	}
	if w.writes != 2 {
		t.Fatalf("%d writes, want one per event", w.writes)
	}
	lines := strings.Split(strings.TrimSuffix(w.String(), "\n"), "\n")
	want := `{"time":"2026-12-01T07:00:00.005Z","level":"info","msg":"plumbline event","role":"api","version":"1.5.0","replica":"plumbline-api-0",` +
		`"event":{"id":"981","type":"job.finished","schemaVersion":1,"time":"2026-11-28T10:21:44.310Z","org":"coderpunch",` +
		`"repository":"coderpunch/h3xinfra","jobId":"fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb","data":{"status":"success","durationMs":null}}}`
	if lines[0] != want {
		t.Errorf("line\n got %s\nwant %s", lines[0], want)
	}
	if s.Name() != events.SinkLog {
		t.Errorf("name %q", s.Name())
	}
}

// Spec 7.9 "Sinks": the log sink takes no raw lines; a failed write is the
// code write (Spec 10.4.7).
func TestRawAndWriteError(t *testing.T) {
	s := New(Options{Out: &countWriter{fail: true}})
	if err := s.PublishRaw(context.Background(), []events.RawLine{{Line: []byte("{}")}}); !errors.Is(err, events.ErrStreamOff) {
		t.Errorf("raw: %v", err)
	}
	err := s.PublishTyped(context.Background(), []events.TypedEvent{event("1")})
	if events.ErrorCode(err) != events.CodeWrite {
		t.Errorf("write error %v", err)
	}
	if err := s.Close(context.Background()); err != nil {
		t.Error(err)
	}
}

// slowWriter blocks each Write for a fixed time, as a stdout pipe that the
// log reader of the container runtime does not drain.
type slowWriter struct {
	countWriter
	delay time.Duration
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(w.delay)
	return w.countWriter.Write(p)
}

// Spec 10.4.7 (code of plumbline_events_sink_errors_total: "`log`:
// `write`") and Spec 7.9 Call bound (each call of a sink has a deadline;
// 2 minutes for the log sink): a call whose deadline ends, before the first
// line or between two lines, fails with the code write, never with a code
// outside the value set of the log sink such as timeout (M5 review m5s3
// logsink-ctx-error). The lines before the end were written; the retry
// writes them again (U-25).
func TestContextEndIsWriteError(t *testing.T) {
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	canceled, cancel2 := context.WithCancel(context.Background())
	cancel2()
	for _, c := range []struct {
		name  string
		ctx   func() (context.Context, context.CancelFunc)
		out   *slowWriter
		lines int // lines written before the end
		cause error
	}{
		{"deadline before the first line", func() (context.Context, context.CancelFunc) { return expired, func() {} },
			&slowWriter{}, 0, context.DeadlineExceeded},
		{"canceled before the first line", func() (context.Context, context.CancelFunc) { return canceled, func() {} },
			&slowWriter{}, 0, context.Canceled},
		{"deadline between two lines", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 20*time.Millisecond)
		}, &slowWriter{delay: 100 * time.Millisecond}, 1, context.DeadlineExceeded},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := c.ctx()
			defer cancel()
			s := New(Options{Out: c.out})
			err := s.PublishTyped(ctx, []events.TypedEvent{event("1"), event("2"), event("3")})
			if got := events.ErrorCode(err); got != events.CodeWrite {
				t.Errorf("code %q (error %v), want %q", got, err, events.CodeWrite)
			}
			var se *events.SinkError
			if !errors.As(err, &se) {
				t.Errorf("error %T, want *events.SinkError", err)
			}
			if !errors.Is(err, c.cause) {
				t.Errorf("error %v does not wrap %v", err, c.cause)
			}
			if c.out.writes != c.lines {
				t.Errorf("%d lines written, want %d", c.out.writes, c.lines)
			}
		})
	}
}
