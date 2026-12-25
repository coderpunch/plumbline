package e2e

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/coderpunch/plumbline/internal/testfake/mend"
)

// mcKeyE2E is the Mend key of the e2e tests (Spec 6.12). It must reach only
// the fake Mend server; IT-10 and ST-18 look for it everywhere else.
const mcKeyE2E = "mend-e2e-key-7a6b5c4d3e2f1a0b9c8d7e6f"

// mcPlaceholder is the default depot.mergeConfidence.placeholderToken.
const mcPlaceholder = "plumbline-mc-placeholder"

// mcFleet is a depot fleet with depot-http and the Merge Confidence proxy
// on, the switch on for the tenant and the pool (Spec 6.12, Spec 5.4.1).
// kube, if set, gets the fake clientset before the kubelet starts.
func mcFleet(t *testing.T, kube func(*k8sfake.Clientset)) (*depotFleet, *mend.Server) {
	t.Helper()
	fake := mend.New("/")
	d := newDepotFleet(t, depotOptions{
		fleetOptions: fleetOptions{YAML: apiYAML, Tenant: "mergeConfidence: true\n", Pool: "depot:\n  mergeConfidence: true\n", Kube: kube},
		HTTP:         true, Mend: fake, MCKey: mcKeyE2E,
	})
	return d, fake
}

// mcGet sends GET path to port 8443 of replica i with the headers of a job
// (the placeholder in Authorization) and the extra headers.
func (d *depotFleet) mcGet(i int, method, path string, hdr map[string]string) (*http.Response, string) {
	d.t.Helper()
	d.mu.Lock()
	addr := d.reps[i].addrs["mirror"]
	d.mu.Unlock()
	req, err := http.NewRequest(method, "https://"+addr+path, nil)
	if err != nil {
		d.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+mcPlaceholder)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := d.mirror.Do(req)
	if err != nil {
		d.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// TestIT25MergeConfidencePassThrough is IT-25 (Spec 6.12, Spec 7.8, Spec 5.4.1;
// FR-SUB-008 to FR-SUB-012) with the fake Mend server of Spec 13.1.3:
//   - the config.json of a job of a pool and tenant with the switch on has
//     mergeConfidenceEndpoint (the /mc/ path of the depot-http Service),
//     mergeConfidenceDatasources and the host rule with the placeholder; the
//     job Secret has no Mend key;
//   - upstream, Mend gets the key as Bearer and only the three headers of
//     Spec 6.12 (Accept, Authorization, User-Agent);
//   - concurrent lookups of one path make one upstream request (single
//     flight);
//   - the status of Mend passes through (429 with Retry-After);
//   - after the listener of port 8443 stops, a new connection gets
//     "connection refused" (ECONNREFUSED, the neutral answer of the CLI,
//     Spec 6.9).
func TestIT25MergeConfidencePassThrough(t *testing.T) {
	t.Parallel()
	d, fake := mcFleet(t, nil)
	_, _, hook := d.startDepot()
	d.waitPoolCheck()

	// Job keys.
	id, run := d.pushJob(hook, repoAppID, repoApp, "it25-a", script{})
	if h := d.historyOf(id, 90*time.Second); h.Outcome != "success" {
		t.Fatalf("job: outcome %s", h.Outcome)
	}
	var cfg struct {
		Endpoint    string           `json:"mergeConfidenceEndpoint"`
		Datasources []string         `json:"mergeConfidenceDatasources"`
		HostRules   []map[string]any `json:"hostRules"`
	}
	if err := json.Unmarshal(run.Secret.ConfigJSON, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoint != "https://"+depotService+":8443/mc/" {
		t.Errorf("mergeConfidenceEndpoint %q", cfg.Endpoint)
	}
	if strings.Join(cfg.Datasources, ",") != "go,maven,npm,nuget,packagist,pypi,rubygems" {
		t.Errorf("mergeConfidenceDatasources %v", cfg.Datasources)
	}
	found := false
	for _, h := range cfg.HostRules {
		if h["matchHost"] == cfg.Endpoint && h["token"] == mcPlaceholder {
			found = true
		}
	}
	if !found {
		t.Errorf("no host rule of the /mc/ endpoint with the placeholder: %v", cfg.HostRules)
	}
	if strings.Contains(string(run.Secret.ConfigJSON)+run.Secret.Env, mcKeyE2E) {
		t.Error("the Mend key is in the job Secret")
	}

	// The key header upstream.
	fake.Set(mend.PathJSONPrefix+"npm/lodash/4.17.20/4.17.21", mend.Answer{Body: `{"confidence":"high"}`})
	resp, body := d.mcGet(0, http.MethodGet, "/mc/api/mc/json/npm/lodash/4.17.20/4.17.21",
		map[string]string{"Cookie": "s=1", "X-Forwarded-For": "10.0.0.1"})
	if resp.StatusCode != 200 || body != `{"confidence":"high"}` {
		t.Fatalf("lookup: %d %q", resp.StatusCode, body)
	}
	reqs := fake.Requests()
	if len(reqs) != 1 {
		t.Fatalf("%d upstream requests, want 1", len(reqs))
	}
	var names []string
	for k := range reqs[0].Header {
		names = append(names, k)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "Accept,Authorization,User-Agent" || reqs[0].Header.Get("Authorization") != "Bearer "+mcKeyE2E ||
		reqs[0].Host != mendHost {
		t.Errorf("upstream request: host %s, header names %v (Authorization is the key: %v)", reqs[0].Host, names,
			reqs[0].Header.Get("Authorization") == "Bearer "+mcKeyE2E)
	}

	// Single flight. The followers are counted in
	// plumbline_mc_proxy_coalesced_total of replica 0 when they join the
	// flight (Spec 6.12 "Single flight and the response store"), so the
	// test releases the leader only when all of them joined: each follower
	// dials its own TLS connection and can be slow under -race.
	d.mu.Lock()
	rep0 := d.reps[0]
	d.mu.Unlock()
	coalesced := func() float64 {
		v, _ := metricValue(rep0.metrics(t), "plumbline_mc_proxy_coalesced_total", "")
		return v
	}
	coalesced0 := coalesced()
	fake.Reset()
	fake.Hold()
	const n = 5
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := d.mcGet(0, http.MethodGet, "/mc/api/mc/json/npm/axios/1.7.0/1.7.4", nil)
			codes[i] = r.StatusCode
		}()
	}
	eventually(t, 20*time.Second, "the leader of the flight reached Mend", func() bool { return fake.InFlight() == 1 })
	eventually(t, 20*time.Second, "the other lookups joined the flight", func() bool { return coalesced()-coalesced0 == n-1 })
	fake.Release()
	wg.Wait()
	if c := fake.Count(); c != 1 {
		t.Errorf("%d upstream requests for %d concurrent lookups, want 1", c, n)
	}
	for i, c := range codes {
		if c != 200 {
			t.Errorf("lookup %d: %d", i, c)
		}
	}

	// Status pass-through.
	fake.Set(mend.PathJSONPrefix+"npm/limited/1/2", mend.Answer{Status: 429, Body: "{}", RetryAfter: "12"})
	if r, b := d.mcGet(0, http.MethodGet, "/mc/api/mc/json/npm/limited/1/2", nil); r.StatusCode != 429 ||
		r.Header.Get("Retry-After") != "12" || b != "{}" {
		t.Errorf("429 of Mend: %d %q Retry-After %q", r.StatusCode, b, r.Header.Get("Retry-After"))
	}

	// The stopped listener: connection refused.
	d.mu.Lock()
	addr := d.reps[1].addrs["mirror"]
	d.mu.Unlock()
	d.stopRole(d.reps[1])
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err == nil {
		_ = c.Close()
		t.Fatal("a new connection to the stopped port 8443 succeeded")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a new connection to the stopped port 8443: %v, want ECONNREFUSED", err)
	}
}
