package apirole

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/gauges"
	"github.com/coderpunch/plumbline/internal/metrics"
)

// failQuerier fails each query, like a database read that times out.
type failQuerier struct{ calls []string }

func (f *failQuerier) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	f.calls = append(f.calls, sql)
	return nil, errors.New("canceling statement due to statement timeout")
}

// eventSeries counts the series of the two backlog gauges.
func eventSeries(t *testing.T, reg *prometheus.Registry) int {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, mf := range mfs {
		switch mf.GetName() {
		case "plumbline_events_backlog", "plumbline_events_oldest_undelivered_seconds":
			n += len(mf.GetMetric())
		}
	}
	return n
}

// TestReadGaugesDropsStaleEventBacklog: Spec 7.9 "Backlog gauges" and
// Spec 10.4.7 (M5 Q-54): each api replica computes the event backlog from
// the database, so no old value stays exported. A failed read of the event
// backlog deletes the series instead of keeping the last values (an old
// oldest_undelivered above 3600 would keep PlumblineEventsBacklog firing),
// and the event read runs also when the queue gauge read fails.
func TestReadGaugesDropsStaleEventBacklog(t *testing.T) {
	reg := prometheus.NewPedanticRegistry()
	am, err := metrics.NewAPI(reg, metrics.APISets{Sinks: []string{"http"}})
	if err != nil {
		t.Fatal(err)
	}
	g := gauges.NewAPIGauges(am)
	g.ApplyEvents([]gauges.EventsBacklog{{Stream: "typed", Sink: "http", Count: 5, OldestSeconds: 4000}})
	if n := eventSeries(t, reg); n != 2 {
		t.Fatalf("%d backlog series before the failed read, want 2", n)
	}
	q := &failQuerier{}
	ev := config.Events{Sinks: []string{"http"}, Typed: true}
	readGauges(context.Background(), q, g, nil, ev, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if n := eventSeries(t, reg); n != 0 {
		var m dto.Metric
		_ = am.EventsOldestUndelivered.WithLabelValues("typed", "http").Write(&m)
		t.Errorf("%d backlog series after a failed read (oldest %v), want 0: no old value (Spec 7.9)", n, m.GetGauge().GetValue())
	}
	if len(q.calls) < 2 {
		t.Errorf("%d queries, want the queue read and the event read (independent reads)", len(q.calls))
	}
}
