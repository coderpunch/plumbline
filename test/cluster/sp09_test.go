//go:build cluster

package cluster

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestSP09ClientsOn429 records the behavior of Containerbase and osv-offline
// when depot-http answers 429 with Retry-After (SP-09, FR-DEPOT-009). The
// owner sets a test budget for the host entry H3X_SP09_HOST that the job
// exceeds: for example concurrency 1, requestsPerSecond 0.05 and a short
// depot.http.maxQueueWait (Spec 6.6 "Per-host budgets": after the wait,
// depot-http answers 429 budget-exceeded with Retry-After). The test deletes
// the stored entries of the host, so that each request needs a token, runs
// one job of H3X_SP09_REPO, and logs the 429 count of each replica, the
// outcome and the debug log lines of the tool installs and of osv-offline.
// SP-09 is a record: the test fails only if no 429 came, because then the
// test budget did not work. The owner records the client behavior.
func TestSP09ClientsOn429(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	v := need(t, envSP09Repo, envSP09Host)
	host := v[envSP09Host]
	_, cfg := k.deployedConfig(t, appsNS)
	var budget string
	for _, h := range cfg.Depot.HTTP.Hosts {
		if h.Host == host && h.Budget != nil {
			budget = fmt.Sprintf("concurrency %d, requestsPerSecond %g", h.Budget.Concurrency, h.Budget.RequestsPerSecond)
		}
	}
	if budget == "" {
		t.Fatalf("depot.http.hosts has no entry %s with a budget: set the test budget (README.md, SP-09)", host)
	}
	t.Logf("host %s: budget %s, maxQueueWait %s", host, budget, cfg.Depot.HTTP.MaxQueueWait)

	replicas := k.depotHTTPReplicas(t)
	tooMany := map[string]string{"role": "depot-http", "listener": "mirror", "code": "429"}
	before := map[string]float64{}
	for _, r := range replicas {
		before[r.pod] = r.counter(t, "plumbline_http_requests_total", tooMany)
	}
	t.Logf("purge of host %s: %d entries", host, a.purgeDepotHTTP(t, "host", host))

	d := a.runJob(t, v[envSP09Repo], 90*time.Minute)
	total := 0.0
	for _, r := range replicas {
		n := r.counter(t, "plumbline_http_requests_total", tooMany) - before[r.pod]
		total += n
		t.Logf("%s: %.0f answers 429 on the mirror listener during the job", r.pod, n)
	}
	t.Logf("job %s: outcome %q, flags %v", d.JobID, d.outcome(), d.Flags)
	if total == 0 {
		t.Errorf("depot-http gave no 429 during the job: the test budget of %s did not apply", host)
	}

	lines := a.debugLog(t, d.JobID)
	pending := false
	for _, l := range lines {
		msg, _ := l["msg"].(string)
		switch {
		case msg == "Executing command":
			cmd, _ := l["command"].(string)
			pending = strings.HasPrefix(cmd, "install-tool ")
			if pending {
				t.Logf("install: %s", cmd)
			}
		case pending && (msg == "exec completed" || msg == "rawExec err"):
			t.Logf("  %s: durationMs %v exitCode %v stderr %s", msg, l["durationMs"], l["exitCode"], clip(fmt.Sprint(l["stderr"]), 400))
			pending = false
		case strings.Contains(strings.ToLower(msg), "osv"):
			t.Logf("osv-offline: %s", clip(msg, 400))
		}
	}
}

// clip shortens s to n bytes for a log line.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
