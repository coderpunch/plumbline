package dispatch

import "testing"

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
