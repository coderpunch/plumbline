package queuetest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Event is one event_outbox row in the form that the writer tests compare
// (Spec 7.9 row layout): the type, event_key, the members of payload and
// pending_sinks.
type Event struct {
	Type       string
	Key        string
	Org        string
	Repository string
	JobID      string
	Data       map[string]any
	Sinks      []string
}

// Querier is a connection, a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Events reads the event_outbox rows in the order of their IDs. Each test
// of a writer reads them as the superuser, so the read needs no grant.
func Events(t testing.TB, q Querier) []Event {
	t.Helper()
	rows, err := q.Query(context.Background(),
		`SELECT type, event_key, payload, pending_sinks FROM plumbline.event_outbox ORDER BY id`)
	if err != nil {
		t.Fatalf("reading event_outbox: %v", err)
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var (
			e       Event
			payload []byte
		)
		if err := rows.Scan(&e.Type, &e.Key, &payload, &e.Sinks); err != nil {
			t.Fatalf("reading event_outbox: %v", err)
		}
		var p struct {
			Org        string         `json:"org"`
			Repository string         `json:"repository"`
			JobID      string         `json:"jobId"`
			Data       map[string]any `json:"data"`
		}
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Fatalf("event payload %s: %v", payload, err)
		}
		e.Org, e.Repository, e.JobID, e.Data = p.Org, p.Repository, p.JobID, p.Data
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading event_outbox: %v", err)
	}
	return out
}

// Events reads the event_outbox rows of e as the superuser.
func (e *Env) Events() []Event {
	e.T.Helper()
	return Events(e.T, e.Admin)
}

// EventTypes returns the types of the events, in order.
func EventTypes(ev []Event) []string {
	out := make([]string, len(ev))
	for i, x := range ev {
		out[i] = x.Type
	}
	return out
}
