package gauges

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
)

// EventsBacklog is one series pair of plumbline_events_backlog and
// plumbline_events_oldest_undelivered_seconds (Spec 10.4.4, Spec 7.9
// "Backlog gauges").
type EventsBacklog struct {
	Stream, Sink  string
	Count         float64 // events that wait for the sink
	OldestSeconds float64 // age of the oldest one; 0 without items
}

// eventsTypedSQL counts the open rows of each configured sink and the age
// of the oldest one (the partial index event_outbox_open).
const eventsTypedSQL = `SELECT s, count(*)::float8, coalesce(extract(epoch FROM now() - min(e.created_at)), 0)::float8
  FROM plumbline.event_outbox e, unnest(e.pending_sinks) AS s
 WHERE e.pending_sinks <> '{}' AND s = ANY ($1::text[])
 GROUP BY s`

// eventsRawSQL gives the lines and the oldest first line of the chunks with
// raw_pending (the partial index job_log_chunk_raw). The line count is an
// upper bound: it includes the lines below level 30 (Spec 7.9).
const eventsRawSQL = `SELECT coalesce(sum(line_count), 0)::float8, coalesce(extract(epoch FROM now() - min(first_time)), 0)::float8
  FROM plumbline.job_log_chunk
 WHERE raw_pending`

// ReadEvents reads the backlog of the events from the database (Spec 7.9
// "Backlog gauges"; Design choice: M5 Q-54): each plumbline-api replica
// computes it, so a standby replica shows no old value. The result has one
// entry for each valid pair of stream and sink of the configuration c, with
// 0 without items: typed with each sink that takes typed events, and raw
// with kafka while the raw stream is on.
func ReadEvents(ctx context.Context, q Querier, c config.Events) ([]EventsBacklog, error) {
	var out []EventsBacklog
	if sinks := events.TypedSinks(c); len(sinks) > 0 {
		got := map[string]EventsBacklog{}
		if err := scan(ctx, q, eventsTypedSQL, func(r pgx.Rows) error {
			var b EventsBacklog
			if err := r.Scan(&b.Sink, &b.Count, &b.OldestSeconds); err != nil {
				return err
			}
			got[b.Sink] = b
			return nil
		}, sinks); err != nil {
			return nil, err
		}
		for _, s := range sinks {
			b := got[s]
			b.Stream, b.Sink = events.StreamTyped, s
			out = append(out, b)
		}
	}
	if events.RawStreamOn(c) {
		b := EventsBacklog{Stream: events.StreamRaw, Sink: events.SinkKafka}
		if err := scan(ctx, q, eventsRawSQL, func(r pgx.Rows) error {
			return r.Scan(&b.Count, &b.OldestSeconds)
		}); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// ApplyEvents sets plumbline_events_backlog and
// plumbline_events_oldest_undelivered_seconds to the values of a read and
// deletes the series of pairs that the read no longer has.
func (g *APIGauges) ApplyEvents(backlog []EventsBacklog) {
	count := make(map[string]labeled, len(backlog))
	oldest := make(map[string]labeled, len(backlog))
	for _, b := range backlog {
		k := b.Stream + "\x00" + b.Sink
		count[k] = labeled{values: []string{b.Stream, b.Sink}, v: b.Count}
		oldest[k] = labeled{values: []string{b.Stream, b.Sink}, v: b.OldestSeconds}
	}
	g.set(g.m.EventsBacklog, count)
	g.set(g.m.EventsOldestUndelivered, oldest)
}
