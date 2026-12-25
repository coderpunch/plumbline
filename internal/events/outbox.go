package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/config"
)

// Execer runs one statement; pgx.Tx, *pgx.Conn and *pgxpool.Pool satisfy
// it. A writer passes the transaction of its state change (ADR-015).
type Execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ErrNoRow is the error of WriteForRepo and WriteForOrg when the
// repository or organization row does not exist: no event row is written.
var ErrNoRow = errors.New("events: the repository or organization row does not exist")

// Outbox writes event_outbox rows (Spec 7.9 "Writers of the outbox"). A nil
// *Outbox writes nothing: NewOutbox returns nil when no sink takes typed
// events, and each writer seam accepts nil.
type Outbox struct {
	sinks []string // pending_sinks of each new row
}

// NewOutbox returns the writer for the configuration c, or nil when no sink
// takes typed events (events.sinks is [] or events.typed is false): then
// the writers insert no row (Spec 7.9, Spec 3.2).
func NewOutbox(c config.Events) *Outbox {
	s := TypedSinks(c)
	if len(s) == 0 {
		return nil
	}
	return &Outbox{sinks: s}
}

// Enabled reports whether o writes rows; it is false for a nil *Outbox.
func (o *Outbox) Enabled() bool { return o != nil && len(o.sinks) > 0 }

// Sinks returns pending_sinks of a new row (a copy), or nil.
func (o *Outbox) Sinks() []string {
	if !o.Enabled() {
		return nil
	}
	return slices.Clone(o.sinks)
}

// TypedSinks returns the configured sinks that take typed events: each of
// log, http and kafka when events.typed is true, else none (Spec 7.9
// "Sinks"). The order is the order of events.sinks, without duplicates.
func TypedSinks(c config.Events) []string {
	if !c.Typed {
		return nil
	}
	var out []string
	for _, s := range c.Sinks {
		switch s {
		case SinkLog, SinkHTTP, SinkKafka:
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

// RawStreamOn reports whether the raw stream reaches a sink: the kafka sink
// is configured and events.rawStream is true (Spec 7.9 "Streams"). The
// controller then sets job_log_chunk.raw_pending.
func RawStreamOn(c config.Events) bool {
	return c.RawStream && slices.Contains(c.Sinks, SinkKafka)
}

// The INSERT statements read the organization login and the repository
// full name in the same statement, so the event carries the names of the
// rows in the transaction of the change (Design choice: M5 Q-43). payload
// is {"org","repository","jobId","data"} without the absent members.
const (
	insertForRepoSQL = `INSERT INTO plumbline.event_outbox (type, schema_version, event_key, payload, pending_sinks)
SELECT $1, $2, r.full_name,
       jsonb_build_object('org', o.name, 'repository', r.full_name, 'data', $4::jsonb)
         || CASE WHEN $5::text IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('jobId', $5::text) END,
       $6::text[]
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.id = $3`
	insertForOrgSQL = `INSERT INTO plumbline.event_outbox (type, schema_version, event_key, payload, pending_sinks)
SELECT $1, $2, o.name, jsonb_build_object('org', o.name, 'data', $4::jsonb), $5::text[]
  FROM plumbline.org o
 WHERE o.id = $3`
	insertKeyedSQL = `INSERT INTO plumbline.event_outbox (type, schema_version, event_key, payload, pending_sinks)
VALUES ($1, $2, $3, jsonb_build_object('data', $4::jsonb), $5::text[])`
)

// WriteForRepo writes one event of the repository repoID in tx: event_key
// <org>/<repo>, the members org and repository, and jobId if jobID is not
// nil. It writes nothing for a nil or disabled o.
func (o *Outbox) WriteForRepo(ctx context.Context, tx Execer, typ string, repoID int64, jobID *uuid.UUID, data any) error {
	if !o.Enabled() {
		return nil
	}
	b, err := encodeData(data)
	if err != nil {
		return err
	}
	var job *string
	if jobID != nil {
		s := jobID.String()
		job = &s
	}
	tag, err := tx.Exec(ctx, insertForRepoSQL, typ, SchemaVersion, repoID, b, job, o.sinks)
	if err != nil {
		return fmt.Errorf("writing the %s event: %w", typ, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("writing the %s event of repository %d: %w", typ, repoID, ErrNoRow)
	}
	return nil
}

// WriteForOrg writes one event of the organization orgID in tx: event_key
// <org> and the member org. It writes nothing for a nil or disabled o.
func (o *Outbox) WriteForOrg(ctx context.Context, tx Execer, typ string, orgID int64, data any) error {
	if !o.Enabled() {
		return nil
	}
	b, err := encodeData(data)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, insertForOrgSQL, typ, SchemaVersion, orgID, b, o.sinks)
	if err != nil {
		return fmt.Errorf("writing the %s event: %w", typ, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("writing the %s event of organization %d: %w", typ, orgID, ErrNoRow)
	}
	return nil
}

// WriteKeyed writes one event without organization and repository, with
// the event_key key: queue.changed without a target has the queue name as
// key (Spec 7.9 row layout; Design choice: M5 Q-42). It writes nothing for
// a nil or disabled o.
func (o *Outbox) WriteKeyed(ctx context.Context, tx Execer, typ, key string, data any) error {
	if !o.Enabled() {
		return nil
	}
	b, err := encodeData(data)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, insertKeyedSQL, typ, SchemaVersion, key, b, o.sinks); err != nil {
		return fmt.Errorf("writing the %s event: %w", typ, err)
	}
	return nil
}

// encodeData returns the JSON text of data as a string for the jsonb
// parameter. Design choice: PostgreSQL refuses U+0000 in jsonb, and an
// event must never fail the transaction of its state change; an escaped
// U+0000 in a string becomes U+FFFD.
func encodeData(data any) (string, error) {
	var b []byte
	switch v := data.(type) {
	case json.RawMessage:
		b = v
	case []byte:
		b = v
	default:
		var err error
		if b, err = json.Marshal(data); err != nil {
			return "", fmt.Errorf("encoding the event data: %w", err)
		}
	}
	if len(b) == 0 || !json.Valid(b) {
		return "", errors.New("events: the event data is not JSON")
	}
	return string(replaceNUL(b)), nil
}

// replaceNUL replaces each JSON escape \u0000 by \ufffd. It walks the
// escapes, so an escaped backslash followed by u0000 stays.
func replaceNUL(b []byte) []byte {
	if !bytes.Contains(b, []byte(`\u0000`)) {
		return b
	}
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); i++ {
		if b[i] != '\\' || i+1 >= len(b) {
			out = append(out, b[i])
			continue
		}
		if b[i+1] == 'u' && i+6 <= len(b) && string(b[i+2:i+6]) == "0000" {
			out = append(out, `\ufffd`...)
			i += 5
			continue
		}
		out = append(out, b[i], b[i+1])
		i++
	}
	return out
}

// FromRow returns the envelope of an event_outbox row (Spec 7.9 row
// layout): id, type and schemaVersion from the columns, time from
// created_at, org, repository, jobId and data from payload, Key from
// event_key.
func FromRow(id int64, typ string, schemaVersion int, key string, payload []byte, createdAt time.Time) (TypedEvent, error) {
	var p struct {
		Org        string          `json:"org"`
		Repository string          `json:"repository"`
		JobID      string          `json:"jobId"`
		Data       json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return TypedEvent{}, fmt.Errorf("event %d: the payload does not decode: %w", id, err)
	}
	if len(p.Data) == 0 {
		p.Data = json.RawMessage("null")
	}
	return TypedEvent{
		ID:            strconv.FormatInt(id, 10),
		Type:          typ,
		SchemaVersion: schemaVersion,
		Time:          createdAt.UTC(),
		Org:           p.Org,
		Repository:    p.Repository,
		JobID:         p.JobID,
		Data:          p.Data,
		Key:           key,
	}, nil
}
