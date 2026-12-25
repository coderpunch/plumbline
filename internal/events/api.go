// Package events is the event model of Spec 7.9: the typed event envelope,
// the data of the nine types, the Sink interface of the publisher and the
// writer of the event_outbox rows (Outbox).
//
// The role that writes a state change writes its event_outbox row in the
// same transaction (ADR-015); the publisher of plumbline-api reads the rows
// under the lease events and sends them to the sinks log, http and kafka.
// The sinks and the publisher are in subpackages (milestone M5, group G4).
package events

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// SchemaVersion is the schemaVersion of the typed events of this release
// (Spec 7.9 "Typed event schema": it starts at 1).
const SchemaVersion = 1

// The nine typed event types (Spec 7.9 "Writers of the outbox").
const (
	TypeJobQueued         = "job.queued"
	TypeJobStarted        = "job.started"
	TypeJobFinished       = "job.finished"
	TypeRepoStatusChanged = "repo.status_changed"
	TypePRCreated         = "pr.created"
	TypePRMerged          = "pr.merged"
	TypeQueueChanged      = "queue.changed"
	TypeOrgInstalled      = "org.installed"
	TypeOrgUninstalled    = "org.uninstalled"
)

// Types lists the nine types in the order of Spec 7.9.
var Types = []string{TypeJobQueued, TypeJobStarted, TypeJobFinished, TypeRepoStatusChanged, TypePRCreated,
	TypePRMerged, TypeQueueChanged, TypeOrgInstalled, TypeOrgUninstalled}

// The streams and sinks (Spec 7.9 "Streams", "Sinks"); the same values as
// the label constants of package metrics (Spec 10.4).
const (
	StreamRaw   = "raw"
	StreamTyped = "typed"
	SinkLog     = "log"
	SinkHTTP    = "http"
	SinkKafka   = "kafka"
)

// ErrStreamOff is the error of PublishRaw of a sink that takes no raw lines
// (the log and http sinks, Spec 7.9 "Sinks").
var ErrStreamOff = errors.New("events: the sink takes no lines of this stream")

// Sink sends events to one destination. A call returns nil only after
// the destination accepted every item of the batch.
//
// Spec 7.9 "Interface" (verbatim).
type Sink interface {
	Name() string // "log", "http" or "kafka"
	PublishTyped(ctx context.Context, events []TypedEvent) error
	PublishRaw(ctx context.Context, lines []RawLine) error // ErrStreamOff if the sink takes no raw lines
	Close(ctx context.Context) error
}

// PublishBounder is an optional interface of a Sink: PublishBound is the
// longest time that one Publish call of the publisher may take, from the
// configuration of the sink. The publisher uses it in place of its fixed
// call bound, so that the retry rule of the sink fits in one call (Spec
// 7.9 "HTTP sink": 3 attempts, each with events.http.timeout, and waits of
// up to 60 s for a Retry-After). A value <= 0 keeps the fixed bound.
//
// Design choice: M5 review http-sink-publish-timeout; Spec 7.9 gives the
// Sink interface verbatim, so the bound is a separate interface.
type PublishBounder interface {
	PublishBound() time.Duration
}

// TypedEvent is the envelope of a typed event (Spec 7.9 "Typed event
// schema"). Key is the record key (event_key), not a JSON member.
type TypedEvent struct {
	ID            string          `json:"id"`
	Type          string          `json:"type"`
	SchemaVersion int             `json:"schemaVersion"`
	Time          time.Time       `json:"time"`
	Org           string          `json:"org,omitempty"`
	Repository    string          `json:"repository,omitempty"`
	JobID         string          `json:"jobId,omitempty"`
	Data          json.RawMessage `json:"data"`
	Key           string          `json:"-"`
}

// TimeFormat is the form of time and of each time value in data: RFC 3339
// in UTC with milliseconds and Z (Spec 7.9 field rules; Design choice: M5
// Q-43).
const TimeFormat = "2006-01-02T15:04:05.000Z"

// MarshalJSON renders the envelope with Time in TimeFormat and Data null if
// it is empty.
func (e TypedEvent) MarshalJSON() ([]byte, error) {
	data := e.Data
	if len(data) == 0 {
		data = json.RawMessage("null")
	}
	return json.Marshal(struct {
		ID            string          `json:"id"`
		Type          string          `json:"type"`
		SchemaVersion int             `json:"schemaVersion"`
		Time          string          `json:"time"`
		Org           string          `json:"org,omitempty"`
		Repository    string          `json:"repository,omitempty"`
		JobID         string          `json:"jobId,omitempty"`
		Data          json.RawMessage `json:"data"`
	}{e.ID, e.Type, e.SchemaVersion, e.Time.UTC().Format(TimeFormat), e.Org, e.Repository, e.JobID, data})
}

// RawLine is one line of the EE raw stream (Spec 7.9 "Interface").
type RawLine struct {
	JobID      string
	Org        string
	Repository string
	Line       []byte // one CLI JSON log line with the added field "org"
}
