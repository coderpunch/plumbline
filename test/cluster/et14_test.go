//go:build cluster

package cluster

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/testfake/mend"
)

// Environment variables of ET-14 (Spec 13.2 ET-14; M5 plan MC-8, M5 Q-101,
// Q-102, C-9). Design choice: the prefix H3X_ET14_ as for the other h3x
// tests; test/cluster/README.md lists them.
const (
	envET14Repo        = "H3X_ET14_REPO"            // the sandbox repository with the renovate.json of TestET14MergeConfidence
	envET14Low         = "H3X_ET14_LOW"             // <datasource>/<package as the CLI escapes it>/<from>/<to> of the update that gets low
	envET14High        = "H3X_ET14_HIGH"            // the same for the update that gets high
	envET14LowBranch   = "H3X_ET14_LOW_BRANCH"      // the branch of the low update, for example renovate/left-pad-1.x
	envET14GroupBranch = "H3X_ET14_GROUP_BRANCH"    // the branch of the group "et14 confident" (default renovate/et14-confident)
	envET14StubNS      = "H3X_ET14_STUB_NAMESPACE"  // the namespace of the stub (default plumbline-spike, Spec 12.6.5)
	envET14StubName    = "H3X_ET14_STUB_NAME"       // the Deployment, the Service and the label app.kubernetes.io/name of the stub (default mend-stub)
	envET14StubTLS     = "H3X_ET14_STUB_TLS_SECRET" // the Secret of the stub certificate with ca.crt (default <stub name>-tls)
	envET14NoEndpoints = "H3X_ET14_NO_ENDPOINTS"    // the record of Section 7.8: both (default), stub or depot-http (one part per window), none (fails: record incomplete)
)

// et14StatusContext is the default of statusCheckNames.mergeConfidence of the
// CLI (renovate/lib/config/options/index.ts, statusCheckNames).
const et14StatusContext = "renovate/merge-confidence"

// TestET14MergeConfidence is ET-14 (Spec 13.2; Spec 6.12, Spec 7.8; EE-223,
// EE-225; FR-SUB-010, FR-SUB-014): Merge Confidence through the proxy of
// depot-http with the stub Mend server of the ET-14 window (Spec 12.6.5: the
// test fakes image in the mode mend, a certificate of the internal CA
// issuer, depotHttp.egressEndpoints for the stub, a dummy key).
//
// The sandbox repository H3X_ET14_REPO has two dependencies with one
// update each, and this renovate.json:
//
//	{
//	  "packageRules": [
//	    {"matchPackageNames": ["*"], "minimumConfidence": "high", "internalChecksFilter": "none"},
//	    {"matchConfidence": ["high", "very high"], "groupName": "et14 confident"}
//	  ]
//	}
//
// The test programs the stub: low for H3X_ET14_LOW, high for H3X_ET14_HIGH.
// Then it runs one job and checks:
//  1. the deployed configuration has the three switches on for the job, and
//     its configuration check passed (with H3X_PROM_URL);
//  2. the stub got the availability path and both lookup paths below its
//     base path, each with a key that is not the placeholder, and no other
//     header than Accept, Authorization and User-Agent (Spec 6.12);
//  3. plumbline_mc_proxy_requests_total of depot-http grew for both paths;
//  4. the debug log has "merge confidence API - successfully authenticated"
//     and no certificate error: the CLI completed the TLS handshake with the
//     path /mc/ of depot-http with the run-time CA of the job Secret (ADR-027);
//     the job image has no CA of its own (DT-01);
//  5. matchConfidence works: the high update is on the group branch, the low
//     update on its own branch; the status check renovate/merge-confidence
//     is success on the group branch and pending on the low branch.
//
// Then it records the error kind of the CLI and the outcome without a ready
// endpoint (Section 7.8; both records are part of ET-14): first for the
// Service of the stub, then for the Service depot-http. For each, it
// patches the selector of the ClusterIP Service to a label that matches no
// Pod; the replicas and the headless Service depot-http-headless stay, so
// the depot-http gate of the controller (Spec 6.7, FR-DEPOT-012) stays open
// and the job is claimed. The selector comes back at the end.
// H3X_ET14_NO_ENDPOINTS is both (default), stub or depot-http (one part per
// window), or none, which fails the test: the record is then incomplete.
// The CLI keeps its lookups for 60 minutes in depot-kv (Section 7.8 "CLI
// cache"), so a second run within the hour sends only the availability
// path: start each window with a new update or a purge of the key prefix.
func TestET14MergeConfidence(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	v := need(t, envET14Repo, envET14Low, envET14High, envET14LowBranch, envGitHubToken)
	repo, token := v[envET14Repo], v[envGitHubToken]
	groupBranch := getenvDefault(envET14GroupBranch, "renovate/et14-confident")

	_, cfg := k.deployedConfig(t, systemNS)
	mc := cfg.Depot.MergeConfidence
	if !mc.Enabled {
		t.Fatal("depot.mergeConfidence.enabled is false: open the ET-14 window first (Spec 12.6.5)")
	}
	tenant := et14Tenant(cfg, ownerOf(repo))
	if tenant == nil || !tenant.MergeConfidence {
		t.Fatalf("the tenant of %s has mergeConfidence off", repo)
	}
	stub := openET14Stub(t, k, mc)
	stub.reset(t)
	stub.program(t, map[string]mend.Answer{
		mend.PathJSONPrefix + v[envET14Low]:  {Status: http.StatusOK, Body: `{"confidence":"low"}`},
		mend.PathJSONPrefix + v[envET14High]: {Status: http.StatusOK, Body: `{"confidence":"high"}`},
	})

	replicas := k.depotHTTPReplicas(t)
	before := mcCounts(t, replicas)
	d := a.runJob(t, repo, 60*time.Minute)
	if d.outcome() != "success" {
		t.Errorf("job %s: outcome %q (flags %v), want success", d.JobID, d.outcome(), d.Flags)
	}

	// 1. The switches and the configuration check of the pool.
	if d.Pool == nil {
		t.Fatalf("job %s has no pool", d.JobID)
	}
	if p := et14Pool(cfg, *d.Pool); p == nil || !p.Depot.MergeConfidence {
		t.Errorf("pool %s has depot.mergeConfidence off", *d.Pool)
	}
	if prom := getenvDefault(envPromURL, ""); prom != "" {
		q := `plumbline_config_check_state{pool="` + *d.Pool + `",state="passed"}`
		if r := promQuery(t, prom, q); len(r) == 0 || r[0].Value != 1 {
			t.Errorf("%s: %v, want 1: the configuration check with the Merge Confidence keys did not pass", q, r)
		}
	} else {
		t.Logf("configuration check: skipped (set %s)", envPromURL)
	}

	// 2. The requests of the stub.
	placeholder := mc.PlaceholderToken
	if placeholder == "" {
		placeholder = "plumbline-mc-placeholder"
	}
	for _, p := range checkStubRequests(stub.requests(t), stub.base, []string{
		mend.PathAvailability, mend.PathJSONPrefix + v[envET14Low], mend.PathJSONPrefix + v[envET14High],
	}, placeholder) {
		t.Error(p)
	}

	// 3. The metrics of the proxy.
	after := mcCounts(t, replicas)
	for _, path := range []string{"availability", "json"} {
		key := path + "/200"
		delta := after[key] - before[key]
		t.Logf("plumbline_mc_proxy_requests_total{path=%q,code=\"200\"}: +%v", path, delta)
		want := 1.0
		if path == "json" {
			want = 2
		}
		if delta < want {
			t.Errorf("plumbline_mc_proxy_requests_total{path=%q,code=\"200\"} grew by %v, want %v or more", path, delta, want)
		}
	}

	// 4. The TLS handshake with /mc/ of depot-http.
	lines := a.debugLog(t, d.JobID)
	if len(msgLines(lines, "merge confidence API - successfully authenticated")) == 0 {
		t.Error("the debug log has no line \"merge confidence API - successfully authenticated\"")
	}
	for _, e := range mcErrors(lines) {
		t.Errorf("Merge Confidence error in the debug log: %s", e)
	}
	if bad := certErrors(lines); len(bad) > 0 {
		t.Errorf("certificate errors in the debug log: %v", bad)
	}

	// 5. matchConfidence and the status check.
	if got := branchStatus(t, token, repo, groupBranch); got != "success" {
		t.Errorf("%s on %s: %q, want success (the high update)", et14StatusContext, groupBranch, got)
	}
	if got := branchStatus(t, token, repo, v[envET14LowBranch]); got != "pending" {
		t.Errorf("%s on %s: %q, want pending (the low update)", et14StatusContext, v[envET14LowBranch], got)
	}
	highPkg, lowPkg := et14Package(v[envET14High]), et14Package(v[envET14Low])
	if body, ok := pullBody(t, token, repo, groupBranch); !ok {
		t.Errorf("no open pull request of the group branch %s", groupBranch)
	} else if !strings.Contains(body, highPkg) || strings.Contains(body, lowPkg) {
		t.Errorf("the group pull request must name %s and not %s", highPkg, lowPkg)
	}

	switch mode := getenvDefault(envET14NoEndpoints, "both"); mode {
	case "none":
		t.Errorf("%s=none: the record of Section 7.8 without a ready endpoint is incomplete; ET-14 needs the stub and the depot-http record", envET14NoEndpoints)
	case "stub", "depot-http", "both":
		if mode != "depot-http" {
			t.Run("stub without endpoints", func(t *testing.T) {
				recordNoEndpoints(t, a, k, repo, stub.ns, stub.name)
			})
		}
		if mode != "stub" {
			t.Run("depot-http without endpoints", func(t *testing.T) {
				recordNoEndpoints(t, a, k, repo, appsNS, depotHTTPService)
			})
		}
		if mode != "both" {
			t.Logf("record of one part only (%s=%s): ET-14 needs both records; run the other part in a new window", envET14NoEndpoints, mode)
		}
	default:
		t.Fatalf("%s=%q: want both, stub, depot-http or none", envET14NoEndpoints, mode)
	}
}

// depotHTTPService is the ClusterIP Service of depot-http that the jobs use
// (Spec 6.6). The controller probes the replicas through the headless
// Service depotHTTPHeadless instead (Spec 6.7).
const depotHTTPService = "depot-http"

// et14NoMatchLabel is the selector label that recordNoEndpoints adds to a
// Service: no Pod has it.
const et14NoMatchLabel = "plumbline.test/et14-no-endpoints"

func et14Tenant(cfg *config.Config, owner string) *config.Tenant {
	for i := range cfg.Tenants {
		for _, o := range cfg.Tenants[i].Orgs {
			if strings.EqualFold(o, owner) {
				return &cfg.Tenants[i]
			}
		}
	}
	return nil
}

func et14Pool(cfg *config.Config, name string) *config.Pool {
	for i := range cfg.Pools {
		if cfg.Pools[i].Name == name {
			return &cfg.Pools[i]
		}
	}
	return nil
}

// et14Stub is the stub Mend server, reached through kubectl port-forward. The
// client trusts the CA of its certificate Secret and checks the name of the
// upstream URL.
type et14Stub struct {
	ns, name string
	base     string // the base path of depot.mergeConfidence.upstream, with "/" at both ends
	url      string // https://127.0.0.1:<port>
	client   *http.Client
}

func openET14Stub(t *testing.T, k kube, mc config.DepotMergeConfidence) et14Stub {
	t.Helper()
	ns := getenvDefault(envET14StubNS, "plumbline-spike")
	name := getenvDefault(envET14StubName, "mend-stub")
	u, err := url.Parse(string(mc.Upstream))
	if err != nil || u.Scheme != "https" {
		t.Fatalf("depot.mergeConfidence.upstream %q is not an https URL", mc.Upstream)
	}
	if !strings.HasPrefix(u.Hostname(), name+"."+ns+".svc") {
		t.Fatalf("depot.mergeConfidence.upstream %s does not name the stub Service %s.%s", u.Redacted(), name, ns)
	}
	pods := k.pods(t, ns, "app.kubernetes.io/name="+name)
	if len(pods) == 0 || len(pods[0].Spec.Containers) == 0 || len(pods[0].Spec.Containers[0].Ports) == 0 {
		t.Fatalf("no stub Pod with a container port in %s (label app.kubernetes.io/name=%s)", ns, name)
	}
	port := int(pods[0].Spec.Containers[0].Ports[0].ContainerPort)
	local := k.portForward(t, ns, pods[0].Name, port)[port]
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(k.secretValue(t, ns, getenvDefault(envET14StubTLS, name+"-tls"), "ca.crt")) {
		t.Fatal("the stub certificate Secret holds no CA certificate")
	}
	base := "/" + strings.Trim(u.EscapedPath(), "/") + "/"
	if base == "//" {
		base = "/"
	}
	return et14Stub{
		ns: ns, name: name, base: base,
		url: "https://127.0.0.1:" + strconv.Itoa(local),
		client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
			RootCAs: pool, ServerName: u.Hostname(), MinVersion: tls.VersionTLS12,
		}}},
	}
}

func (s et14Stub) do(t *testing.T, method, path string, body string) []byte {
	t.Helper()
	req, err := http.NewRequest(method, s.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("stub %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil || resp.StatusCode >= 300 {
		t.Fatalf("stub %s %s: %d %.200s %v", method, path, resp.StatusCode, b, err)
	}
	return b
}

func (s et14Stub) reset(t *testing.T) { s.do(t, http.MethodPost, "/_fake/reset", "") }

// program sets the answers; the paths are below the base path.
func (s et14Stub) program(t *testing.T, m map[string]mend.Answer) {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s.do(t, http.MethodPut, "/_fake/answers", string(b))
}

// requests reads the records. The stub shows each credential only as
// "<scheme> sha256:<hex>" (test/kind/fakes/mend.go), so no key reaches
// this test.
func (s et14Stub) requests(t *testing.T) []mend.Request {
	t.Helper()
	var out []mend.Request
	if err := json.Unmarshal(s.do(t, http.MethodGet, "/_fake/requests", ""), &out); err != nil {
		t.Fatalf("stub records: %v", err)
	}
	return out
}

// mcCounts sums plumbline_mc_proxy_requests_total of all replicas by
// "<path>/<code>".
func mcCounts(t *testing.T, replicas []depotReplica) map[string]float64 {
	t.Helper()
	out := map[string]float64{}
	for _, r := range replicas {
		for _, s := range r.series(t, "plumbline_mc_proxy_requests_total") {
			out[s.labels["path"]+"/"+s.labels["code"]] += s.value
		}
	}
	return out
}

// branchStatus returns the state of the status et14StatusContext on the head
// commit of a branch, or "" if the branch or the status is missing.
func branchStatus(t *testing.T, token, repo, branch string) string {
	t.Helper()
	status, body := githubAPI(t, token, http.MethodGet, "/repos/"+repo+"/git/ref/heads/"+branch, nil)
	if status != http.StatusOK {
		t.Logf("branch %s of %s: %d", branch, repo, status)
		return ""
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal(body, &ref); err != nil || ref.Object.SHA == "" {
		t.Fatalf("branch %s of %s: answer %.200s", branch, repo, body)
	}
	status, body = githubAPI(t, token, http.MethodGet, "/repos/"+repo+"/commits/"+ref.Object.SHA+"/status", nil)
	if status != http.StatusOK {
		t.Fatalf("status of %s: %d", ref.Object.SHA, status)
	}
	var res struct {
		Statuses []struct {
			Context string `json:"context"`
			State   string `json:"state"`
		} `json:"statuses"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("status of %s: %v", ref.Object.SHA, err)
	}
	for _, s := range res.Statuses {
		if s.Context == et14StatusContext {
			return s.State
		}
	}
	return ""
}

// pullBody returns the body of the open pull request of a branch.
func pullBody(t *testing.T, token, repo, branch string) (string, bool) {
	t.Helper()
	q := url.Values{"state": {"open"}, "head": {ownerOf(repo) + ":" + branch}}
	status, body := githubAPI(t, token, http.MethodGet, "/repos/"+repo+"/pulls?"+q.Encode(), nil)
	if status != http.StatusOK {
		t.Fatalf("pull requests of %s: %d", repo, status)
	}
	var pulls []struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal(body, &pulls); err != nil {
		t.Fatalf("pull requests of %s: %v", repo, err)
	}
	if len(pulls) == 0 {
		return "", false
	}
	return pulls[0].Body, true
}

// recordNoEndpoints removes the ready endpoints of a ClusterIP Service,
// runs one job and records the error kind of the CLI and the outcome
// (Section 7.8, Spec 13.2 IT-25 and ET-14). It replaces the selector of
// the Service with one that matches no Pod: the workload keeps running, so
// for depot-http the replicas still answer the probe of the controller
// through the headless Service, and the depot-http gate stays open
// (Spec 6.7, FR-DEPOT-012). The test checks the gate before the job. At
// the end it restores the saved selector and waits for ready endpoints.
// The record is the evidence; the test fails if the job does not end, the
// gate closed, or the log has no Merge Confidence line.
func recordNoEndpoints(t *testing.T, a api, k kube, repo, ns, service string) {
	var svc struct {
		Spec struct {
			ClusterIP string            `json:"clusterIP"`
			Selector  map[string]string `json:"selector"`
		} `json:"spec"`
	}
	k.getJSON(t, &svc, "-n", ns, "get", "service", service)
	if len(svc.Spec.Selector) == 0 || svc.Spec.ClusterIP == "" || svc.Spec.ClusterIP == "None" {
		t.Fatalf("Service %s/%s: want a ClusterIP Service with a selector (clusterIP %q, selector %v)",
			ns, service, svc.Spec.ClusterIP, svc.Spec.Selector)
	}
	if _, ok := svc.Spec.Selector[et14NoMatchLabel]; ok {
		t.Fatalf("Service %s/%s still has the selector label %s of an earlier run: restore the selector first", ns, service, et14NoMatchLabel)
	}
	saved := svc.Spec.Selector
	patch := func(sel map[string]string) error {
		b, err := json.Marshal([]map[string]any{{"op": "replace", "path": "/spec/selector", "value": sel}})
		if err != nil {
			return err
		}
		_, err = k.run(nil, "-n", ns, "patch", "service", service, "--type=json", "-p", string(b))
		return err
	}
	t.Cleanup(func() {
		if err := patch(saved); err != nil {
			t.Errorf("restore the selector of Service %s/%s to %v: %v", ns, service, saved, err)
			return
		}
		if err := waitFor(10*time.Minute, 5*time.Second, func() (bool, error) {
			return readyEndpoints(t, k, ns, service) > 0, nil
		}); err != nil {
			t.Errorf("Service %s/%s has no ready endpoint again: %v", ns, service, err)
		}
	})
	noMatch := map[string]string{}
	for key, v := range saved {
		noMatch[key] = v
	}
	noMatch[et14NoMatchLabel] = "true"
	if err := patch(noMatch); err != nil {
		t.Fatalf("patch the selector of Service %s/%s: %v", ns, service, err)
	}
	if err := waitFor(5*time.Minute, 5*time.Second, func() (bool, error) {
		return readyEndpoints(t, k, ns, service) == 0, nil
	}); err != nil {
		t.Fatalf("Service %s/%s still has ready endpoints: %v", ns, service, err)
	}
	// The probe of the controller runs on its own interval: wait past one
	// round, then the gate must still be open.
	time.Sleep(time.Minute)
	if held := depotHTTPGateHeld(t, k); held {
		t.Fatalf("the depot-http gate of the controller closed without the endpoints of Service %s/%s: no job would be claimed", ns, service)
	}
	d := a.runJob(t, repo, 60*time.Minute)
	errs := mcErrors(a.debugLog(t, d.JobID))
	kindOf, aborted := errorKind(errs)
	t.Logf("record ET-14 (Service %s/%s without a ready endpoint): error kind %s, aborted %v, job outcome %q, flags %v, lines %q",
		ns, service, kindOf, aborted, d.outcome(), d.Flags, errs)
	if len(errs) == 0 {
		t.Error("the debug log has no Merge Confidence error line: the record has no evidence")
	}
}

// depotHTTPGateHeld reads plumbline_dispatch_held{gate="depot-http"} of each
// controller Pod (Spec 10.4.5): the leader sets it in each dispatch pass.
func depotHTTPGateHeld(t *testing.T, k kube) bool {
	t.Helper()
	pods := k.pods(t, systemNS, "app.kubernetes.io/name=plumbline-controller")
	if len(pods) == 0 {
		t.Fatal("no controller Pod in " + systemNS)
	}
	seen := false
	for _, p := range pods {
		if p.Status.Phase != "Running" {
			continue
		}
		local := k.portForward(t, systemNS, p.Name, metricsPort)[metricsPort]
		for _, s := range scrapeSeries(t, fmt.Sprintf("http://127.0.0.1:%d/metrics", local), "plumbline_dispatch_held") {
			if s.labels["gate"] == "depot-http" {
				seen = true
				if s.value != 0 {
					return true
				}
			}
		}
	}
	if !seen {
		t.Fatal("no controller exports plumbline_dispatch_held{gate=\"depot-http\"}: the gate cannot be checked")
	}
	return false
}

// readyEndpoints counts the ready endpoints of the EndpointSlices of a Service.
func readyEndpoints(t *testing.T, k kube, ns, service string) int {
	t.Helper()
	var l struct {
		Items []struct {
			Endpoints []struct {
				Conditions struct {
					Ready *bool `json:"ready"`
				} `json:"conditions"`
			} `json:"endpoints"`
		} `json:"items"`
	}
	k.getJSON(t, &l, "-n", ns, "get", "endpointslices", "-l", "kubernetes.io/service-name="+service)
	n := 0
	for _, s := range l.Items {
		for _, e := range s.Endpoints {
			if e.Conditions.Ready == nil || *e.Conditions.Ready {
				n++
			}
		}
	}
	return n
}
