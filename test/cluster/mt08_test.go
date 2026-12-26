//go:build cluster

package cluster

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// mt08Requests is the SQL of Spec 6.10 "Requests for each host and cycle",
// verbatim.
const mt08Requests = `-- $1, $2: start and end of one cycle. Add r.full_name to the GROUP BY for each repository.
SELECT h.key                AS host,
       sum(h.value::bigint) AS requests
  FROM job_history jh
  JOIN job_result jr ON jr.job_id = jh.id AND jr.attempt = jh.attempts
 CROSS JOIN LATERAL jsonb_each_text(jr.http_requests) AS h
 WHERE jh.started_at >= $1 AND jh.started_at < $2
 GROUP BY h.key
 ORDER BY requests DESC;`

// mt08RequestsByRepo is the same SQL with r.full_name in the GROUP BY, as its
// comment says, for the rule of each repository.
const mt08RequestsByRepo = `SELECT r.full_name,
       h.key                AS host,
       sum(h.value::bigint) AS requests
  FROM job_history jh
  JOIN repo r ON r.id = jh.repo_id
  JOIN job_result jr ON jr.job_id = jh.id AND jr.attempt = jh.attempts
 CROSS JOIN LATERAL jsonb_each_text(jr.http_requests) AS h
 WHERE jh.started_at >= $1 AND jh.started_at < $2
 GROUP BY r.full_name, h.key
 ORDER BY r.full_name, requests DESC`

// mt08Cycle is one cycle of the measurement plan (Spec 6.10).
type mt08Cycle struct {
	start, end time.Time
	hosts      map[string]float64            // host -> requests
	repos      map[string]map[string]float64 // repository -> host -> requests
}

func (c mt08Cycle) total() float64 {
	s := 0.0
	for _, v := range c.hosts {
		s += v
	}
	return s
}

// mt08Cycles parses H3X_MT08_CYCLES: Z=<start>/<end>,A=<start>/<end>,B=<start>/<end>.
func mt08Cycles(t *testing.T, v string) map[string]*mt08Cycle {
	t.Helper()
	out := map[string]*mt08Cycle{}
	for _, item := range list(v) {
		name, w, ok := strings.Cut(item, "=")
		if !ok {
			t.Fatalf("%s: %q is not <cycle>=<start>/<end>", envMT08Cycles, item)
		}
		s, e := window(t, w)
		out[name] = &mt08Cycle{start: s, end: e}
	}
	for _, n := range []string{"Z", "A", "B"} {
		if out[n] == nil {
			t.Fatalf("%s has no cycle %s", envMT08Cycles, n)
		}
	}
	return out
}

func parseCount(t *testing.T, s string) float64 {
	t.Helper()
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatalf("psql value %q", s)
	}
	return f
}

// TestMT08DepotCycles computes the tables of the measurement plan of Spec
// 6.10 for the cycles Z, A and B (MT-08, NFR-RATE-001, NFR-RATE-004,
// NFR-RATE-005, FR-DEPOT-013, NFR-OBS-004). Run it after cycle B (step 12):
//   - requests of each host and repository from job_result.http_requests
//     (the SQL of Spec 6.10, psql on the primary instance);
//   - the request ratio ρ(h) of each host and the total ratio ρ of cycle B
//     against cycle Z. ρ must not be above the acceptance value
//     H3X_MT08_RHO (initial 0.5, ADR-031), and each repository must need
//     fewer requests in cycle B than in cycle Z (target G7 of P1 §8.3);
//   - the GitHub core and GraphQL budget ratios from the controller lines
//     "rate-limit delta" (Loki; measurePerJob is true, step 2);
//   - the L2 effect of cycle B: upstream requests of depot-http divided by
//     its client requests (Prometheus);
//   - the L1 memory plumbline_depot_kv_used_memory_bytes at the end of
//     cycles A and B.
//
// The key counts (steps 9 and 11) come from TestMT08KVKeyCounts and the
// Docker Hub pulls (step 3) from TestMT08DockerHubRemaining.
func TestMT08DepotCycles(t *testing.T) {
	k := newKube(t)
	v := need(t, envMT08Cycles, envLokiURL, envPromURL)
	cycles := mt08Cycles(t, v[envMT08Cycles])
	rho := 0.5
	if s := getenvDefault(envMT08Rho, ""); s != "" {
		var err error
		if rho, err = strconv.ParseFloat(s, 64); err != nil {
			t.Fatalf("%s: %v", envMT08Rho, err)
		}
	}

	for _, name := range []string{"Z", "A", "B"} {
		c := cycles[name]
		args := []string{c.start.Format(time.RFC3339), c.end.Format(time.RFC3339)}
		c.hosts = map[string]float64{}
		for _, row := range k.psql(t, mt08Requests, args...) {
			c.hosts[row[0]] = parseCount(t, row[1])
		}
		c.repos = map[string]map[string]float64{}
		for _, row := range k.psql(t, mt08RequestsByRepo, args...) {
			if c.repos[row[0]] == nil {
				c.repos[row[0]] = map[string]float64{}
			}
			c.repos[row[0]][row[1]] = parseCount(t, row[2])
		}
		if len(c.hosts) == 0 {
			t.Errorf("cycle %s: no job_result.http_requests between %s and %s", name, args[0], args[1])
		}
	}
	z, a, b := cycles["Z"], cycles["A"], cycles["B"]

	hosts := map[string]bool{}
	for h := range z.hosts {
		hosts[h] = true
	}
	for h := range b.hosts {
		hosts[h] = true
	}
	names := make([]string, 0, len(hosts))
	for h := range hosts {
		names = append(names, h)
	}
	sort.Strings(names)
	t.Logf("%-45s %12s %12s %12s %10s", "host", "Z", "A", "B", "ρ(h)")
	for _, h := range names {
		r := "-"
		if z.hosts[h] > 0 {
			r = fmt.Sprintf("%.3f", b.hosts[h]/z.hosts[h])
		}
		t.Logf("%-45s %12.0f %12.0f %12.0f %10s", h, z.hosts[h], a.hosts[h], b.hosts[h], r)
	}
	if z.total() > 0 {
		total := b.total() / z.total()
		t.Logf("total request ratio ρ = %.3f (acceptance value %.2f)", total, rho)
		if total > rho {
			t.Errorf("ρ = %.3f is above the acceptance value %.2f (Spec 6.10, ADR-031)", total, rho)
		}
	}
	for repo, zh := range z.repos {
		zs, bs := 0.0, 0.0
		for _, n := range zh {
			zs += n
		}
		for _, n := range b.repos[repo] {
			bs += n
		}
		t.Logf("repository %-35s Z %10.0f B %10.0f", repo, zs, bs)
		if _, ok := b.repos[repo]; !ok {
			t.Errorf("repository %s has no run in cycle B", repo)
		} else if bs >= zs {
			t.Errorf("repository %s: %.0f requests in cycle B, not fewer than %.0f in cycle Z", repo, bs, zs)
		}
	}

	// Budget ratios: the sums of coreUsed and graphqlUsed (Spec 6.10 step 2).
	sums := map[string][2]float64{}
	for _, name := range []string{"Z", "B"} {
		c := cycles[name]
		ids := map[string]bool{}
		for _, row := range k.psql(t, `SELECT id FROM job_history WHERE started_at >= $1 AND started_at < $2`,
			c.start.Format(time.RFC3339), c.end.Format(time.RFC3339)) {
			ids[row[0]] = true
		}
		deltas := rateDeltas(t, v[envLokiURL], c.start, c.end.Add(15*time.Minute))
		var s [2]float64
		missing := 0
		for id := range ids {
			d, ok := deltas[id]
			if !ok {
				missing++
				continue
			}
			s[0] += d[0]
			s[1] += d[1]
		}
		if missing > 0 {
			t.Errorf("cycle %s: %d of %d jobs have no line rate-limit delta with values", name, missing, len(ids))
		}
		sums[name] = s
	}
	if sums["Z"][0] > 0 && sums["Z"][1] > 0 {
		t.Logf("GitHub core budget ratio %.3f (B %.0f / Z %.0f); GraphQL budget ratio %.3f (B %.0f / Z %.0f)",
			sums["B"][0]/sums["Z"][0], sums["B"][0], sums["Z"][0], sums["B"][1]/sums["Z"][1], sums["B"][1], sums["Z"][1])
	}

	rng := promRange(b.start, b.end)
	upstream, ok1 := promValueAt(t, v[envPromURL], `sum(increase(plumbline_depot_http_upstream_requests_total[`+rng+`]))`, b.end)
	clients, ok2 := promValueAt(t, v[envPromURL], `sum(increase(plumbline_depot_http_requests_total[`+rng+`]))`, b.end)
	if !ok1 || !ok2 || clients == 0 {
		t.Errorf("cycle B: no depot-http request series in Prometheus")
	} else {
		t.Logf("L2 effect, cycle B: %.0f upstream / %.0f client requests = %.3f", upstream, clients, upstream/clients)
	}
	for _, name := range []string{"A", "B"} {
		m, ok := promValueAt(t, v[envPromURL], `max(plumbline_depot_kv_used_memory_bytes)`, cycles[name].end)
		if !ok {
			t.Errorf("cycle %s: no plumbline_depot_kv_used_memory_bytes at the end", name)
			continue
		}
		t.Logf("L1 memory at the end of cycle %s: %.1f MiB", name, m/(1<<20))
	}
}

// promValueAt is promValue at the time at.
func promValueAt(t *testing.T, base, query string, at time.Time) (float64, bool) {
	t.Helper()
	r := promQueryAt(t, base, query, at)
	if len(r) == 0 {
		return 0, false
	}
	return r[0].Value, true
}

// TestMT08KVKeyCounts records the key count of each namespace of the
// measured domain (MT-08, Spec 6.10 steps 9 and 11). Run it after cycle A and
// after cycle B. It runs `plumbline depot kv-keys --domain <domainId>` in the
// controller Pod (kubectl exec): the command uses the admin connection of the
// controller, reads only key names and prints one JSON object.
func TestMT08KVKeyCounts(t *testing.T) {
	k := newKube(t)
	domain := getenvDefault(envMT08Domain, "coderpunch")
	out := k.must(t, "-n", systemNS, "exec", "deploy/"+controllerDeploy, "-c", "controller", "--",
		"/usr/local/bin/plumbline", "depot", "kv-keys", "--domain", domain)
	var res struct {
		Domain     string           `json:"domain"`
		Total      int64            `json:"total"`
		Namespaces map[string]int64 `json:"namespaces"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Domain != domain {
		t.Fatalf("plumbline depot kv-keys: output %.300q (%v)", out, err)
	}
	names := make([]string, 0, len(res.Namespaces))
	for n := range res.Namespaces {
		names = append(names, n)
	}
	sort.Strings(names)
	t.Logf("domain %s: %d keys", domain, res.Total)
	for _, n := range names {
		t.Logf("  %-40s %10d", n, res.Namespaces[n])
	}
}

// TestMT08DockerHubRemaining records the Docker Hub ratelimit-remaining of
// the egress address (MT-08, Spec 6.10 step 3). Run it before and after each
// cycle from a host that leaves through the same public address as the
// Kata nodes. It sends a HEAD manifest request, which does not count as a
// pull ("Using HEAD won't", https://docs.docker.com/docker-hub/usage/pulls/).
func TestMT08DockerHubRemaining(t *testing.T) {
	need(t, envContext) // an h3x run; the request itself needs no cluster
	const repo = "ratelimitpreview/test"
	status, body, err := doHTTP(http.MethodGet,
		"https://auth.docker.io/token?service=registry.docker.io&scope=repository:"+repo+":pull", nil, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("Docker Hub token: %d %v", status, err)
	}
	var tok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.Token == "" {
		t.Fatal("Docker Hub token: no token in the answer")
	}
	req, err := http.NewRequest(http.MethodHead, "https://registry-1.docker.io/v2/"+repo+"/manifests/latest", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	req.Header.Set("Accept", "application/vnd.docker.distribution.manifest.v2+json")
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("Docker Hub HEAD manifest: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Docker Hub HEAD manifest: %d", resp.StatusCode)
	}
	t.Logf("MT-08 Docker Hub at %s: ratelimit-limit %q, ratelimit-remaining %q",
		time.Now().UTC().Format(time.RFC3339), resp.Header.Get("ratelimit-limit"), resp.Header.Get("ratelimit-remaining"))
}
