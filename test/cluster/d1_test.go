//go:build cluster

package cluster

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestD1RedirectsOriginalURL checks the redirect rules of depot-http with two
// jobs that install the same tool from a GitHub release (D1, FR-DEPOT-006,
// FR-DEPOT-007, NFR-RATE-004). H3X_D1_URL is the original release URL of the
// tool; GitHub answers it with a redirect to release-assets
// (Spec 6.6 "Redirects"). The test deletes the entry, runs the two jobs of
// H3X_D1_REPO one after the other, and then checks:
//   - The first job stored the entry: after it, a HEAD of the original URL
//     is a hit on at least one replica (a HEAD miss goes upstream and is not
//     stored, Spec 6.6, so this HEAD changes no entry).
//   - The second request is a hit (d1SecondRequest): the test reads
//     plumbline_depot_http_requests_total and the upstream final answers of
//     the host of H3X_D1_URL on each replica before and after the second
//     job. A replica that held the entry must count a hit result. Else the
//     second job reached only replicas without the entry, and such a
//     replica fetched the object and then holds it.
//   - The stored entry serves the request: after the second job, a HEAD to
//     each replica gives 200, and no replica answers with a redirect
//     (Spec 6.6: depot-http follows the redirects and stores the body of the
//     last target).
//   - The store key is the original URL (Spec 6.4, Spec 6.6): the purge of
//     the original URL deletes the entries, and afterwards no replica has a
//     hit for it.
//
// Design choice: with two replicas, the second job can reach the other
// replica, which then fetches the object a second time ("two times at most",
// Spec 6.6). The metric has only the labels host and result (Spec 6.10), so
// the counts of the host stand for the request of H3X_D1_URL; no other job
// may run during the test (README.md).
func TestD1RedirectsOriginalURL(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	v := need(t, envD1Repo, envD1URL)
	host, path := mirrorPath(t, v[envD1URL])

	t.Logf("purge before the test: %d entries", a.purgeDepotHTTP(t, "url", v[envD1URL]))
	first := a.runJob(t, v[envD1Repo], 60*time.Minute)
	if first.outcome() != "success" {
		t.Fatalf("job 1 (%s): outcome %q, want success", first.JobID, first.outcome())
	}

	rs := map[string]d1Replica{}
	before := map[string]d1Counts{}
	for _, r := range k.depotHTTPReplicas(t) {
		_, result, _, err := r.fetch(http.MethodHead, path)
		if err != nil {
			t.Fatalf("%s: HEAD %s: %v", r.pod, path, err)
		}
		t.Logf("%s: HEAD %s after job 1: %s", r.pod, path, result)
		rs[r.pod] = d1Replica{had: result == "hit"}
		before[r.pod] = d1Read(t, r, host)
	}

	second := a.runJob(t, v[envD1Repo], 60*time.Minute)
	if second.outcome() != "success" {
		t.Fatalf("job 2 (%s): outcome %q, want success", second.JobID, second.outcome())
	}

	// New port-forwards: the first ones may idle out during the job.
	replicas := k.depotHTTPReplicas(t)
	hits := 0
	for _, r := range replicas {
		after := d1Read(t, r, host)
		rep := rs[r.pod]
		rep.results = map[string]float64{}
		for result, n := range after.results {
			if d := n - before[r.pod].results[result]; d != 0 {
				rep.results[result] = d
			}
		}
		rep.finals = after.finals - before[r.pod].finals
		for _, d := range rep.results {
			if d < 0 || rep.finals < 0 {
				t.Fatalf("%s: a counter of %s fell during job 2: the replica restarted; run the test again", r.pod, host)
			}
		}

		status, result, _, err := r.fetch(http.MethodHead, path)
		if err != nil {
			t.Fatalf("%s: HEAD %s: %v", r.pod, path, err)
		}
		t.Logf("%s: job 2 gave %s on %s (upstream final answers %.0f); HEAD %s: %d %s",
			r.pod, resultsString(rep.results), host, rep.finals, path, status, result)
		if status != http.StatusOK {
			t.Errorf("%s: HEAD of the original URL: %d, want 200 (the body of the last redirect target)", r.pod, status)
		}
		rep.hitAfter = result == "hit"
		if rep.hitAfter {
			hits++
		}
		rs[r.pod] = rep
	}
	how, why := d1SecondRequest(rs)
	for _, w := range why {
		t.Errorf("the second request of %s: %s", v[envD1URL], w)
	}

	deleted := a.purgeDepotHTTP(t, "url", v[envD1URL])
	if deleted < hits {
		t.Errorf("the purge of the original URL deleted %d entries, want %d or more: the store key is not the original URL (Spec 6.4)", deleted, hits)
	}
	for _, r := range replicas {
		_, result, _, err := r.fetch(http.MethodHead, path)
		if err != nil {
			t.Fatalf("%s: HEAD %s: %v", r.pod, path, err)
		}
		if result == "hit" {
			t.Errorf("%s: a hit after the purge of the original URL: the entry has another key", r.pod)
		}
	}
	t.Logf("D1 record: jobs %s and %s; the second request: %s; %d of %d replicas had a hit after the two jobs; the purge of the original URL deleted %d entries",
		first.JobID, second.JobID, how, hits, len(replicas), deleted)
}

// d1Counts are the counters of one host on one replica.
type d1Counts struct {
	results map[string]float64 // plumbline_depot_http_requests_total by result
	finals  float64            // the final upstream answers (upstreamFlights)
}

// d1Read reads the counters of host on one replica.
func d1Read(t *testing.T, r depotReplica, host string) d1Counts {
	t.Helper()
	want := map[string]string{"host": host}
	finals, _ := upstreamFlights(sumBy(r.series(t, upstreamMetric), want, "code"))
	return d1Counts{
		results: sumBy(r.series(t, "plumbline_depot_http_requests_total"), want, "result"),
		finals:  finals,
	}
}

// d1Replica is what one replica shows of the second D1 job.
type d1Replica struct {
	had      bool               // a HEAD of the original URL after job 1 was a hit
	results  map[string]float64 // the increase of plumbline_depot_http_requests_total of the host during job 2, by result
	finals   float64            // the increase of the final upstream answers of the host during job 2
	hitAfter bool               // a HEAD of the original URL after job 2 was a hit
}

// d1SecondRequest decides whether the request of the second job was a hit
// (D1, Spec 13.2.3). It returns how the second request was served, or the
// reasons why it was not a hit. The rules:
//   - The first job stored the entry on at least one replica.
//   - A replica that held the entry counts a hit result during job 2
//     (depotHitResults, the hit ratio of Spec 6.10). A hit on a replica
//     without the entry is not the request of the D1 URL.
//   - Else the second job reached only replicas without the entry (Spec 6.6:
//     the other replica fetches the object a second time). A replica that
//     held the entry and counts only other results answered the D1 request
//     without its entry (another key, or the entry was not served). A
//     replica without the entry must count a miss, an upstream final answer
//     and, after job 2, a hit of the original URL.
func d1SecondRequest(rs map[string]d1Replica) (how string, why []string) {
	pods := sortedKeys(rs)
	held := false
	for _, p := range pods {
		held = held || rs[p].had
	}
	if !held {
		return "", []string{"no replica held the entry after job 1: the first job did not store the original URL"}
	}
	split := func(r d1Replica) (hit, other float64) {
		for result, n := range r.results {
			if slices.Contains(depotHitResults, result) {
				hit += n
			} else {
				other += n
			}
		}
		return hit, other
	}
	for _, p := range pods {
		if hit, _ := split(rs[p]); rs[p].had && hit > 0 {
			return fmt.Sprintf("a hit on %s (%s)", p, resultsString(rs[p].results)), nil
		}
	}
	var fetched []string
	for _, p := range pods {
		r := rs[p]
		_, other := split(r)
		switch {
		case other == 0:
		case r.had:
			why = append(why, fmt.Sprintf("%s held the entry but answered job 2 with %s and no hit: the request used another key or the entry was not served",
				p, resultsString(r.results)))
		case r.results["miss"] == 0:
			why = append(why, fmt.Sprintf("%s held no entry and answered job 2 with %s, not a miss", p, resultsString(r.results)))
		case r.finals < 1:
			why = append(why, fmt.Sprintf("%s held no entry and counted a miss but no upstream answer", p))
		case !r.hitAfter:
			why = append(why, fmt.Sprintf("%s fetched for job 2 but holds no entry under the original URL", p))
		default:
			fetched = append(fetched, p)
		}
	}
	if len(why) == 0 && len(fetched) == 0 {
		why = append(why, "no replica that held the entry counted a hit, and no replica without the entry fetched it: job 2 sent no request of the host through depot-http")
	}
	if len(why) > 0 {
		return "", why
	}
	return fmt.Sprintf("a miss on %s, which held no entry, fetched the object and now holds it (Spec 6.6: two times at most)", strings.Join(fetched, ", ")), nil
}
