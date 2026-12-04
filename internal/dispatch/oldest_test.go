package dispatch

import (
	"context"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
)

// TestJobsOldestActiveMetric: plumbline_jobs_oldest_active_seconds ("Age of
// the oldest active job", Spec 10.4.5) follows the state read of each pass,
// so PlumblineJobStuck (max(...) > 3900, Spec 10.5.2) can fire; 0 without
// an active entry.
func TestJobsOldestActiveMetric(t *testing.T) {
	h := newHarness(t, nil)
	h.st.state.OldestActive = 4000
	h.pass()
	if got := metricValue(t, h.m.JobsOldestActive); got != 4000 {
		t.Errorf("oldest active = %v, want 4000", got)
	}
	h.st.state.OldestActive = 0
	h.pass()
	if got := metricValue(t, h.m.JobsOldestActive); got != 0 {
		t.Errorf("oldest active = %v without an active entry, want 0", got)
	}
}

// TestActiveGaugesWhileHeld (Spec 10.4.5, Spec 10.5.1 PlumblineJobStuck,
// Spec 4.9.2 "Active jobs continue"): a gate of the scope "all" holds the
// claim, but the pass still sets plumbline_jobs_oldest_active_seconds,
// plumbline_jobs_active, plumbline_job_capacity and plumbline_kata_nodes, so
// a stuck job stays visible during a pause or an API outage. The end of the
// term sets the age to 0.
func TestActiveGaugesWhileHeld(t *testing.T) {
	cases := []struct {
		gate  string
		close func(h *harness)
	}{
		{GatePaused, func(h *harness) { h.cfg.Process.DispatchEnabled = false }},
		{GateDepotHTTP, func(h *harness) { h.depot.httpDown = true }},
		{GateKubeAPI, func(h *harness) {
			for range KubeAPIFailuresToClose {
				h.d.KubeAPI().Failed()
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.gate, func(t *testing.T) {
			h := newHarness(t, nil)
			tc.close(h)
			h.st.state.OldestActive = 4000
			h.st.state.Active = map[PoolState]int{{"default", model.JobRunning}: 1}
			h.q.add("t1", 1, "main")
			h.pass()
			if !h.held(tc.gate) || h.q.activeCount() != 0 {
				t.Fatalf("gate %s: held %v, active %d; want the claim held", tc.gate, h.heldGates(), h.q.activeCount())
			}
			if got := metricValue(t, h.m.JobsOldestActive); got != 4000 {
				t.Errorf("oldest active = %v, want 4000", got)
			}
			if got := metricValue(t, h.m.JobsActive.WithLabelValues("default", "running")); got != 1 {
				t.Errorf("jobs_active{default,running} = %v, want 1", got)
			}
			if got := metricValue(t, h.m.JobCapacity); got != 6 {
				t.Errorf("job_capacity = %v, want 6", got)
			}
			if got := metricValue(t, h.m.KataNodes.WithLabelValues("schedulable")); got != 3 {
				t.Errorf("kata_nodes{schedulable} = %v, want 3", got)
			}
		})
	}
	t.Run("term end", func(t *testing.T) {
		h := newHarness(t, nil)
		h.st.state.OldestActive = 4000
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- h.d.Run(ctx, testFence) }()
		deadline := time.Now().Add(5 * time.Second)
		for metricValue(t, h.m.JobsOldestActive) != 4000 {
			if time.Now().After(deadline) {
				t.Fatal("no first pass")
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got := metricValue(t, h.m.JobsOldestActive); got != 0 {
			t.Errorf("oldest active = %v after the term end, want 0", got)
		}
	})
}
