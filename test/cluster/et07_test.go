//go:build cluster

package cluster

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// osvHost is the host of the osv-offline file of the job env (Spec 6.8,
// OSV_OFFLINE_DATABASE_URL): the label host of its requests in depot-http.
const osvHost = "github.com"

// depotHitResults are the results of plumbline_depot_http_requests_total
// that count as a hit, as the hit ratio of Spec 6.10.
var depotHitResults = []string{"hit", "revalidated", "coalesced", "negative", "stale"}

// TestET07DepotPathOfLiveJob runs two jobs of the first sandbox repository,
// one after the other (ET-07, FR-DEPOT-001, FR-DEPOT-004, NFR-RATE-004). The
// second job must hit the three depot layers, with one hit of each of the
// three clients in the metrics. The job image has no CA of the deployment,
// so each hit also shows the TLS handshake with the run-time CA (Spec 11.8,
// ADR-027):
//   - depot-kv (L1, the CLI): plumbline_depot_kv_keyspace_hits_total rises
//     in Prometheus during the second job (Spec 6.10).
//   - depot-http (L2), a tool install of Containerbase and the osv-offline
//     download, each on its own: the test reads /metrics of each replica
//     before and after the second job and takes the two clients apart by
//     host (et07HTTPHits). The debug log of the second job shows that it
//     ran install-tool commands and that the osv-offline download ran
//     without a failure (osvDownload). The deployed configuration shows that
//     depot.http is on: the job env then has OSV_OFFLINE_DATABASE_URL and
//     the URL_REPLACE pairs of the mirror base URL depot.http.url (Spec 6.8).
//   - depot-state (L3): plumbline_repo_cache_requests_total{result="hit"}
//     rises in Prometheus (the restore of the cache that the first job
//     uploaded).
//
// One repository is used two times, because L3 is per repository (Spec
// 6.2); L1 is per tenant. No other job may run during the test, because
// other jobs change the counters.
func TestET07DepotPathOfLiveJob(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	repo := sandboxRepos(t, 1)[0]
	prom := need(t, envPromURL)[envPromURL]
	_, cfg := k.deployedConfig(t, systemNS)
	if !cfg.Depot.HTTP.Enabled {
		t.Fatalf("depot.http.enabled is false: the jobs get no URL_REPLACE pairs and no OSV_OFFLINE_DATABASE_URL (Spec 6.8)")
	}
	var replace []string
	for _, h := range cfg.Depot.HTTP.Hosts {
		if h.Replace {
			replace = append(replace, h.Host)
		}
	}
	t.Logf("depot-http: mirror base %s, URL_REPLACE hosts %v", cfg.Depot.HTTP.URL, replace)

	first := a.runJob(t, repo, 60*time.Minute)
	if first.outcome() != "success" {
		t.Fatalf("first job %s: outcome %q, want success", first.JobID, first.outcome())
	}
	if first.Result == nil || !first.Result.RepoCacheStored {
		t.Fatalf("first job %s stored no repository cache: depot-state has nothing to restore", first.JobID)
	}
	before := depotHTTPRequests(t, k.depotHTTPReplicas(t))
	start := time.Now()
	second := a.runJob(t, repo, 60*time.Minute)
	if second.outcome() != "success" {
		t.Fatalf("second job %s: outcome %q, want success", second.JobID, second.outcome())
	}
	// New port-forwards: the first ones may idle out during the job.
	delta := depotHTTPRequests(t, k.depotHTTPReplicas(t))
	for host, byResult := range delta {
		for result, n := range byResult {
			byResult[result] = n - before[host][result]
			if byResult[result] < 0 {
				t.Fatalf("depot-http: %s %s fell during the second job: a replica restarted; run the test again", host, result)
			}
		}
	}
	for _, host := range sortedKeys(delta) {
		t.Logf("depot-http: host %s during the second job: %s", host, resultsString(delta[host]))
	}

	// The controller reads INFO each depot.kv.infoInterval and Prometheus
	// scrapes each 30 s: wait for both before the queries.
	time.Sleep(90 * time.Second)
	rng := promRange(start, time.Now())

	kv, _ := promValue(t, prom, `sum(increase(plumbline_depot_kv_keyspace_hits_total[`+rng+`]))`)
	t.Logf("depot-kv: %.0f keyspace hits during the second job", kv)
	if kv <= 0 {
		t.Errorf("depot-kv: no keyspace hit during the second job (the CLI did not reach depot-kv)")
	}

	log := a.debugLog(t, second.JobID)
	if n := len(installTimes(log)); n == 0 {
		t.Errorf("the second job %s has no install-tool command: the sandbox repository must need a Containerbase tool (README.md)", second.JobID)
	}
	switch ran, failed := osvDownload(log); {
	case !ran:
		t.Errorf("the second job %s did not create the osv-offline client: the sandbox repository must set osvVulnerabilityAlerts (README.md)", second.JobID)
	case failed:
		t.Errorf("the second job %s logged \"Unable to read vulnerability information\": the osv-offline download through depot-http failed", second.JobID)
	}
	tool, osv, why := et07HTTPHits(delta, replace)
	for _, w := range why {
		t.Errorf("depot-http: %s", w)
	}
	t.Logf("depot-http: tool install hit %v, osv-offline hit %v", tool, osv)

	state, _ := promValue(t, prom, `sum(increase(plumbline_repo_cache_requests_total{result="hit"}[`+rng+`]))`)
	t.Logf("depot-state: %.0f restores with a hit during the second job", state)
	if state <= 0 {
		t.Errorf("depot-state: no restore hit during the second job")
	}
}

// et07HTTPHits decides from the increase of plumbline_depot_http_requests_total
// during the second job, by host and result, whether a tool install of
// Containerbase and the osv-offline download each got a hit (ET-07). The
// metric has only the labels host and result (Spec 6.10), and no line of
// the debug log names the download URL of either client (osvDownload;
// Renovate gives LOG_LEVEL not to Containerbase, which logs its URLs only at
// debug). Thus the two clients are taken apart by host:
//   - Containerbase reaches depot-http only through the URL_REPLACE pairs,
//     one for each host entry with replace: true (Spec 6.8). A hit on a
//     replace host other than github.com is a hit of a tool install.
//   - osv-offline sends one request for its file on github.com: depot-http
//     follows the redirects (Spec 6.6 "Redirects"), and the job downloads
//     the file one time (Spec 6.8, TC-15). If no github.com request of the
//     window had a result other than a hit, that request was a hit. Each
//     further github.com hit is then a hit of a tool install.
//
// why gives the reason for each missing hit.
func et07HTTPHits(delta map[string]map[string]float64, replaceHosts []string) (tool, osv bool, why []string) {
	hits := func(host string) (hit, other float64) {
		for result, n := range delta[host] {
			if slices.Contains(depotHitResults, result) {
				hit += n
			} else {
				other += n
			}
		}
		return hit, other
	}
	for _, h := range replaceHosts {
		if hit, _ := hits(h); h != osvHost && hit > 0 {
			tool = true
		}
	}
	gHit, gOther := hits(osvHost)
	switch {
	case gOther > 0:
		why = append(why, fmt.Sprintf("github.com had requests without a hit during the second job (%s): the osv-offline request cannot be told apart from the others",
			resultsString(delta[osvHost])))
	case gHit == 0:
		why = append(why, "no github.com hit during the second job: the osv-offline download got no hit")
	default:
		osv = true
		if slices.Contains(replaceHosts, osvHost) && gHit >= 2 {
			tool = true
		}
	}
	if !tool {
		why = append(why, fmt.Sprintf("no hit of a tool install of Containerbase: no hit on a URL_REPLACE host %v besides the one osv-offline request on github.com", replaceHosts))
	}
	return tool, osv, why
}

// osvDownload reads the debug log of a job. Renovate logs
// "fetchVulnerabilities() - osvVulnerabilityAlerts=true" before it creates
// the osv-offline client, which downloads the file, and "Unable to read
// vulnerability information" if the download or the read fails
// (renovate/lib/workers/repository/process/extract-update.ts). The
// osv-offline package logs no line with its URL in the debug log.
func osvDownload(lines []map[string]any) (ran, failed bool) {
	ran = len(msgLines(lines, "fetchVulnerabilities() - osvVulnerabilityAlerts=true")) > 0
	failed = len(msgLines(lines, "Unable to read vulnerability information")) > 0
	return ran, failed
}

// depotHTTPRequests sums plumbline_depot_http_requests_total of all
// replicas by host and result.
func depotHTTPRequests(t *testing.T, replicas []depotReplica) map[string]map[string]float64 {
	t.Helper()
	out := map[string]map[string]float64{}
	for _, r := range replicas {
		for _, s := range r.series(t, "plumbline_depot_http_requests_total") {
			host, result := s.labels["host"], s.labels["result"]
			if out[host] == nil {
				out[host] = map[string]float64{}
			}
			out[host][result] += s.value
		}
	}
	return out
}

// resultsString formats counts by result in a stable order.
func resultsString(m map[string]float64) string {
	var parts []string
	for _, k := range sortedKeys(m) {
		parts = append(parts, fmt.Sprintf("%s=%.0f", k, m[k]))
	}
	return strings.Join(parts, " ")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
