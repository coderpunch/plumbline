//go:build cluster

package cluster

import (
	"strings"
	"testing"
	"time"
)

// TestMT13EffectOfL3 computes the two L3 ratios of Spec 6.10 for each moved
// repository (MT-13, FR-DEPOT-004, FR-DEPOT-005, NFR-RATE-001).
// H3X_MT13_RUNS names the first normal run after the move (no stored cache)
// and the second normal run (stored cache) of each repository, as
// repo=firstJobID:secondJobID. The ratios are:
//   - the 304 answers of api.github.com divided by its requests in the second
//     run, both from the debug log of the run: "HTTP cache statistics" and
//     "HTTP statistics" (M2 Q-41: the test parses the log);
//   - coreUsed of the second run divided by coreUsed of the first run, from
//     the controller lines "rate-limit delta" in Loki
//     (rateLimits.github.measurePerJob stays true during the move window,
//     Spec 12.9).
//
// MT-13 is a measurement: the test fails only if a value is absent. The
// owner records the logged table (Section 13.3.2).
func TestMT13EffectOfL3(t *testing.T) {
	a := newAPI(t)
	v := need(t, envMT13Runs, envLokiURL)
	const host = "api.github.com"
	t.Logf("%-30s %-36s %-36s %10s %10s %12s %10s %10s %12s", "repository", "first run", "second run",
		"requests", "304", "304 ratio", "core 1", "core 2", "core ratio")
	for _, item := range list(v[envMT13Runs]) {
		repo, jobs, ok1 := strings.Cut(item, "=")
		first, second, ok2 := strings.Cut(jobs, ":")
		if !ok1 || !ok2 {
			t.Fatalf("%s: %q is not repo=firstJobID:secondJobID", envMT13Runs, item)
		}
		d1, d2 := a.job(t, first), a.job(t, second)
		if d1.Repository != repo || d2.Repository != repo {
			t.Fatalf("%s: the jobs belong to %s and %s", repo, d1.Repository, d2.Repository)
		}
		if d1.Result == nil || !d1.Result.RepoCacheStored {
			t.Errorf("%s: the first run %s stored no repository cache: the second run had no L3 copy", repo, first)
		}
		requests, revalidated, ok := httpStats(a.debugLog(t, second), host)
		if !ok || requests == 0 {
			t.Errorf("%s: the debug log of the second run %s has no requests of %s in HTTP statistics", repo, second, host)
		}

		core := map[string]float64{}
		for _, d := range []jobDetail{d1, d2} {
			from, to := jobWindow(t, d)
			if c, found := rateDeltas(t, v[envLokiURL], from, to)[d.JobID]; found {
				core[d.JobID] = c[0]
			} else {
				t.Errorf("%s: Loki has no line rate-limit delta with coreUsed for job %s (measurePerJob must be true)", repo, d.JobID)
			}
		}
		ratio304, coreRatio := 0.0, 0.0
		if requests > 0 {
			ratio304 = revalidated / requests
		}
		if core[first] > 0 {
			coreRatio = core[second] / core[first]
		}
		t.Logf("%-30s %-36s %-36s %10.0f %10.0f %12.3f %10.0f %10.0f %12.3f", repo, first, second,
			requests, revalidated, ratio304, core[first], core[second], coreRatio)
	}
}

// jobWindow is the time of a finished job for a Loki query: from the
// enqueue to 15 minutes after the end (the controller logs the delta after
// the Pod end).
func jobWindow(t *testing.T, d jobDetail) (time.Time, time.Time) {
	t.Helper()
	if d.CompletedAt == nil {
		t.Fatalf("job %s is not finished", d.JobID)
	}
	return d.AddedAt.Add(-time.Minute), d.CompletedAt.Add(15 * time.Minute)
}
