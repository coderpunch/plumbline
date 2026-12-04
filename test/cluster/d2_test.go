//go:build cluster

package cluster

import (
	"net/http"
	"testing"
	"time"
)

// upstreamMetric counts the upstream requests of depot-http, each redirect
// hop on its own (Spec 6.6, Spec 6.10).
const upstreamMetric = "plumbline_depot_http_upstream_requests_total"

// TestD2SingleFlightDownloadTime times the largest tool download through
// depot-http and checks single flight (D2, FR-DEPOT-006). H3X_D2_URL is the
// original URL of the largest tool. The test deletes its entries, then sends
// ten parallel GET requests to each replica (kubectl port-forward). The ten
// clients must cause one upstream request of the host of the URL in each
// replica (Spec 6.6 "Single flight": each replica has one flight for each
// key; waiters read the stored file after the commit). One flight is one
// final upstream answer: depot-http follows the redirects of a stored class,
// and each redirect hop is a separate upstream request that counts under the
// entry host (Spec 6.6 "Redirects"). Thus a GitHub release URL counts 302
// and 200 for one flight, and the test counts the codes that are not a
// redirect (upstreamFlights). Each client must get the whole body with 200. The test
// logs the download time, so that the owner can check that the clients of
// Containerbase and osv-offline wait long enough (Spec 6.6). No job may run
// during the test, because jobs add upstream requests of the same host.
func TestD2SingleFlightDownloadTime(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	raw := need(t, envD2URL)[envD2URL]
	host, path := mirrorPath(t, raw)
	const clients = 10

	t.Logf("purge before the test: %d entries", a.purgeDepotHTTP(t, "url", raw))
	for _, r := range k.depotHTTPReplicas(t) {
		up := map[string]string{"host": host}
		before := sumBy(r.series(t, upstreamMetric), up, "code")
		type answer struct {
			status int
			result string
			size   int64
			took   time.Duration
			err    error
		}
		answers := make([]answer, clients)
		start := time.Now()
		parallel(clients, func(i int) {
			s := time.Now()
			status, result, size, err := r.fetch(http.MethodGet, path)
			answers[i] = answer{status, result, size, time.Since(s), err}
		})
		total := time.Since(start)
		byCode := sumBy(r.series(t, upstreamMetric), up, "code")
		for code, n := range before {
			byCode[code] -= n
		}
		flights, hops := upstreamFlights(byCode)

		results := map[string]int{}
		var size int64
		for i, ans := range answers {
			if ans.err != nil {
				t.Errorf("%s: client %d: %v", r.pod, i, ans.err)
				continue
			}
			if ans.status != http.StatusOK {
				t.Errorf("%s: client %d: %d, want 200", r.pod, i, ans.status)
			}
			if size != 0 && ans.size != size {
				t.Errorf("%s: client %d got %d bytes, another client %d", r.pod, i, ans.size, size)
			}
			size = ans.size
			results[ans.result]++
		}
		if flights != 1 {
			t.Errorf("%s: %d clients caused %.0f upstream flights to %s (codes %v), want 1 (single flight)", r.pod, clients, flights, host, byCode)
		}
		if results["miss"] != 1 {
			t.Errorf("%s: results %v, want one miss (the leader) and only coalesced or hit for the others", r.pod, results)
		}
		t.Logf("D2 record: %s: %d bytes in %s (all %d clients), upstream flights %.0f (redirect hops %.0f), results %v",
			r.pod, size, total.Round(time.Millisecond), clients, flights, hops, results)
	}
}
