// Package logsink is the event sink log (Spec 7.9 "Sinks", "Log sink"):
// one JSON line for each typed event on the stdout of plumbline-api.
package logsink

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/events"
)

// Msg is the msg field of each event line (Spec 7.9 "Sinks" table).
const Msg = "plumbline event"

// Options configure the sink.
type Options struct {
	// Out is the stdout of the role through the redaction writer of Spec
	// 10.6 (rolebase.RedactWriter). Each line is one Write call.
	Out io.Writer
	// Role, Version and Replica are the common fields of Spec 10.6 rule 2.
	Role, Version, Replica string
	// Now gives the time field; nil: time.Now.
	Now func() time.Time
}

// Sink writes the typed events as log lines. It takes no raw lines.
type Sink struct {
	o  Options
	mu sync.Mutex // one line after the other
}

var _ events.Sink = (*Sink)(nil)

// New returns the sink.
func New(o Options) *Sink {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Sink{o: o}
}

// Name implements events.Sink.
func (s *Sink) Name() string { return events.SinkLog }

// line is the event line in the field order of Spec 7.9: the common
// fields of Spec 10.6 (time, level, msg, role, version, replica), then
// event. Design choice: M5 Q-60.
type line struct {
	Time    string            `json:"time"`
	Level   string            `json:"level"`
	Msg     string            `json:"msg"`
	Role    string            `json:"role"`
	Version string            `json:"version"`
	Replica string            `json:"replica"`
	Event   events.TypedEvent `json:"event"`
}

// PublishTyped writes one line for each event, with one Write call each.
// The line is always JSON at level info, whatever PLUMBLINE_LOG_LEVEL and
// PLUMBLINE_LOG_FORMAT say (Spec 7.9 "Log sink"). A failed write returns
// a SinkError with the code write; the lines before it were written.
//
// The deadline of the call (Spec 7.9 Call bound) is checked between two
// lines, not during a Write: a Write that blocks is not abandoned, because
// the stdout writer is shared with every log line of the role. A call that
// ends at its deadline also returns a SinkError with the code write, the
// only code of the log sink (Spec 10.4.7); the publisher counts nothing
// when its own term ends (M5 review m5s3 logsink-ctx-error).
func (s *Sink) PublishTyped(ctx context.Context, evs []events.TypedEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range evs {
		if err := ctx.Err(); err != nil {
			return &events.SinkError{Code: events.CodeWrite, Err: err}
		}
		b, err := json.Marshal(line{
			Time: s.o.Now().UTC().Format(events.TimeFormat), Level: "info", Msg: Msg,
			Role: s.o.Role, Version: s.o.Version, Replica: s.o.Replica, Event: e,
		})
		if err != nil {
			return &events.SinkError{Code: events.CodeWrite, Err: err}
		}
		b = append(b, '\n')
		if _, err := s.o.Out.Write(b); err != nil {
			return &events.SinkError{Code: events.CodeWrite, Err: err}
		}
	}
	return nil
}

// PublishRaw implements events.Sink: the log sink takes no raw lines
// (Spec 7.9: Loki has the job stdout already).
func (s *Sink) PublishRaw(context.Context, []events.RawLine) error { return events.ErrStreamOff }

// Close implements events.Sink.
func (s *Sink) Close(context.Context) error { return nil }
