//go:build cluster

package cluster

import "testing"

// TestSP06SecondaryLimits records the secondary-limit answers during cycle B
// of the measurement plan (SP-06, NFR-RATE-002). No source gives a limit
// value (r2 §10 question 10), so the record is the result: the jobs of the
// window H3X_SP06_WINDOW (the start and the end of cycle B), each job with
// the CLI result rate-limit-exceeded (Spec 6.7 "Secondary limits"), the
// secondary-limit lines and the Retry-After answers of its debug log. With
// H3X_PROM_URL, the test also logs the hold time of plumbline_rate_hold_active
// in the window. The test fails only if the window has no job.
func TestSP06SecondaryLimits(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	start, end := window(t, need(t, envSP06Window)[envSP06Window])
	jobs, rl, sec, ra := limitRecord(t, k, a, start, end)
	if jobs == 0 {
		t.Fatalf("no job started in cycle B (%s to %s)", start, end)
	}
	if prom := getenvDefault(envPromURL, ""); prom != "" {
		q := `sum by (org) (sum_over_time(plumbline_rate_hold_active[` + promRange(start, end) + `:30s])) * 30`
		for _, s := range promQueryAt(t, prom, q, end) {
			t.Logf("org %s: rate hold for about %.0f s in cycle B", s.Metric["org"], s.Value)
		}
	}
	t.Logf("SP-06 record: %d jobs in cycle B, rate-limit-exceeded %d, secondary-limit lines %d, Retry-After %v",
		jobs, rl, sec, ra)
}
