package appsync

import (
	"log/slog"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/metrics"
)

// TestUnassignedGaugeAfterTake: Spec 10.4.5: plumbline_appsync_unassigned_installations
// is the count of the last App Sync; Spec 10.1.1 rule 8: a new leader after
// a failover runs no start-up sync. A take of the lease (by a new leader,
// or again by a replica that lost it) exports no series of the gauge until
// the first App Sync of the term, never a 0 or the value of an earlier term
// (runbook Section 10.10.4 step 4). The first App Sync of the term sets it.
func TestUnassignedGaugeAfterTake(t *testing.T) {
	const name = "plumbline_appsync_unassigned_installations"
	ev := newEnv(t)
	reg := prometheus.NewRegistry()
	m, err := metrics.NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	cfg := baseConfig()
	s, err := New(Options{Config: cfg, Discoverer: ev.disc, Redeliverer: ev.redel, Fencer: ev.fencer, Queue: ev.q,
		Tasks: ev.tq, Metrics: m, Log: slog.New(slog.DiscardHandler),
		Jitter: func(time.Duration) time.Duration { return 0 }})
	if err != nil {
		t.Fatal(err)
	}
	// read returns the exported series of the gauge: its values.
	read := func() []float64 {
		t.Helper()
		mfs, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		var out []float64
		for _, mf := range mfs {
			if mf.GetName() == name {
				for _, mm := range mf.GetMetric() {
					out = append(out, mm.GetGauge().GetValue())
				}
			}
		}
		return out
	}
	ev.disc.set(10, "acme", false, repo(1, "acme/app"))
	ev.disc.set(11, "stranger", false, repo(20, "stranger/repo"))
	ev.disc.set(12, "other", false, repo(21, "other/repo"))

	// Term 1: the take exports no series before the first App Sync.
	m.TakeLease(1, metrics.LeaderSets{})
	if got := read(); len(got) != 0 {
		t.Errorf("take before an App Sync: series %v, want none", got)
	}
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 1 || got[0] != 2 {
		t.Errorf("after the App Sync of term 1: %v, want [2]", got)
	}
	// Term 2 on the same replica, without a sync: no value of term 1.
	m.LoseLease()
	m.TakeLease(2, metrics.LeaderSets{})
	if got := read(); len(got) != 0 {
		t.Errorf("take again without an App Sync: series %v, want none (not the value of term 1, not 0)", got)
	}
	// The first App Sync of term 2 sets it again.
	ev.disc.set(12, "beta", false, repo(21, "beta/repo"))
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 1 || got[0] != 1 {
		t.Errorf("after the App Sync of term 2: %v, want [1]", got)
	}
}
