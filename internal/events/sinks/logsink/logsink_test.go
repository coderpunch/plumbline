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
