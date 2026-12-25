package gauges_test

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/gauges"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// Spec 7.9 "Backlog gauges", Spec 10.4.4 (M5 Q-54): the backlog of each
// valid pair of stream and sink, read as the role plumbline_api: typed is
// the count and the oldest created_at of the open rows of each configured
// sink; raw is the sum of line_count and the oldest first_time of the
// chunks with raw_pending; 0 without items; a pair that the configuration
// no longer has loses its series.
func TestEventsBacklog(t *testing.T) {
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	e.Exec(`INSERT INTO plumbline.event_outbox (type, schema_version, event_key, payload, pending_sinks, created_at) VALUES
  ('job.queued', 1, 'a/b', '{}', '{log,http}', now() - interval '100 seconds'),
  ('job.queued', 1, 'a/b', '{}', '{http}', now() - interval '10 seconds'),
  ('job.queued', 1, 'a/b', '{}', '{kafka}', now() - interval '5000 seconds'),
  ('job.queued', 1, 'a/b', '{}', '{}', now() - interval '9000 seconds')`)
	e.Exec(`INSERT INTO plumbline.job_log_chunk (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time, raw_pending) VALUES
  (gen_random_uuid(), 1, 0, '\x00', 1, 7, now() - interval '60 seconds', now(), true),
  (gen_random_uuid(), 1, 0, '\x00', 1, 5, now() - interval '30 seconds', now(), true),
  (gen_random_uuid(), 1, 0, '\x00', 1, 99, now() - interval '9000 seconds', now(), false)`)

	reg := prometheus.NewPedanticRegistry()
	m, err := metrics.NewAPI(reg, metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	g := gauges.NewAPIGauges(m)
	cfg := config.Events{Sinks: []string{"log", "http"}, Typed: true, RawStream: true}
	b, err := gauges.ReadEvents(ctx, api, cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.ApplyEvents(b)
	lbl := func(stream, sink string) map[string]string { return map[string]string{"stream": stream, "sink": sink} }
	check(t, reg, []gaugeCase{
		{"plumbline_events_backlog", lbl("typed", "log"), 1},
		{"plumbline_events_backlog", lbl("typed", "http"), 2},
	})
	within := func(stream, sink string, lo, hi float64) {
		t.Helper()
		v, ok := value(t, reg, "plumbline_events_oldest_undelivered_seconds", lbl(stream, sink))
		if !ok || v < lo || v > hi {
			t.Errorf("oldest{%s,%s} = %v (%v), want %v..%v", stream, sink, v, ok, lo, hi)
		}
	}
	within("typed", "log", 99, 130)
	within("typed", "http", 99, 130)
	if n := count(t, reg, "plumbline_events_backlog"); n != 2 {
		t.Errorf("%d backlog series: the raw stream needs the kafka sink, and kafka is not configured", n)
	}

	// kafka with the raw stream: typed and raw series; raw counts lines.
	cfg = config.Events{Sinks: []string{"kafka"}, Typed: true, RawStream: true}
	if b, err = gauges.ReadEvents(ctx, api, cfg); err != nil {
		t.Fatal(err)
	}
	g.ApplyEvents(b)
	check(t, reg, []gaugeCase{
		{"plumbline_events_backlog", lbl("typed", "kafka"), 1},
		{"plumbline_events_backlog", lbl("raw", "kafka"), 12},
	})
	within("typed", "kafka", 4999, 5030)
	within("raw", "kafka", 59, 90)
	if _, ok := value(t, reg, "plumbline_events_backlog", lbl("typed", "log")); ok {
		t.Error("the series of the removed sink log stays")
	}

	// typed off, raw off: no series; an empty outbox gives 0.
	g.ApplyEvents(mustRead(t, api, config.Events{Sinks: []string{"kafka"}}))
	if n := count(t, reg, "plumbline_events_backlog"); n != 0 {
		t.Errorf("%d series with both streams off", n)
	}
	e.Exec(`UPDATE plumbline.event_outbox SET pending_sinks = '{}'`)
	e.Exec(`UPDATE plumbline.job_log_chunk SET raw_pending = false`)
	g.ApplyEvents(mustRead(t, api, config.Events{Sinks: []string{"kafka"}, Typed: true, RawStream: true}))
	check(t, reg, []gaugeCase{
		{"plumbline_events_backlog", lbl("typed", "kafka"), 0},
		{"plumbline_events_oldest_undelivered_seconds", lbl("typed", "kafka"), 0},
		{"plumbline_events_backlog", lbl("raw", "kafka"), 0},
		{"plumbline_events_oldest_undelivered_seconds", lbl("raw", "kafka"), 0},
	})
}

func mustRead(t *testing.T, q gauges.Querier, c config.Events) []gauges.EventsBacklog {
	t.Helper()
	b, err := gauges.ReadEvents(ctx, q, c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
