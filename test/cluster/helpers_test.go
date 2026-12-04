//go:build cluster

package cluster

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/config"
)

// Environment variables of the h3x tests (Spec 13.1.5: the h3x tests read
// their targets from the environment). Design choice: the prefix H3X_ keeps
// them apart from the PLUMBLINE_* names of the roles (Spec 9.3).
const (
	envContext     = "H3X_KUBE_CONTEXT"     // kubectl context of h3xinfra
	envAPIURL      = "H3X_API_URL"          // base URL of plumbline-api port 8080, for example a port-forward
	envAPIKey      = "H3X_API_KEY"          // serverApiSecret or a key with the grant system; never logged
	envRepos       = "H3X_SANDBOX_REPOS"    // comma-separated sandbox repository full names
	envGitHubToken = "H3X_GITHUB_TOKEN"     // ET-01: a token that can push to the first sandbox repository; never logged
	envPushFile    = "H3X_ET01_PUSH_FILE"   // ET-01: the configuration file that the push changes (default renovate.json)
	envPublicURL   = "H3X_PUBLIC_URL"       // ST-03: the public origin, https://plumbline.app.h3x.cat
	envLokiURL     = "H3X_LOKI_URL"         // ET-01: base URL of Loki
	envPromURL     = "H3X_PROM_URL"         // ET-01, ET-11, MT-10: base URL of Prometheus
	envLANTargets  = "H3X_ST10_LAN_TARGETS" // ST-10: comma-separated host:port of LAN addresses
	envCordonNode  = "H3X_ET05_CORDON_NODE" // ET-05: the Kata node to cordon (default: the last ready Kata node)
	envET11Window  = "H3X_ET11_WINDOW"      // ET-11: the time since the apply of layer 35 (default 2h)
)

// Fixed names of the h3xinfra deployment (Spec 12.2.3, Spec 12.6.1).
const (
	jobNS        = "plumbline-jobs"
	systemNS     = "plumbline-system"
	appsNS       = "plumbline"
	kataLabel    = "h3xinfra.io/kata-ci"
	runtimeClass = "kata-ci"
	configMap    = "plumbline-config" // Spec 12.2.6, key config.yaml
)

// need returns the values of the variables, or skips the test if one is
// absent (Spec 13.1.5).
func need(t *testing.T, names ...string) map[string]string {
	t.Helper()
	out := map[string]string{}
	var missing []string
	for _, n := range names {
		v := strings.TrimSpace(os.Getenv(n))
		if v == "" {
			missing = append(missing, n)
		}
		out[n] = v
	}
	if len(missing) > 0 {
		t.Skipf("h3x test: set %s (test/cluster/README.md)", strings.Join(missing, ", "))
	}
	return out
}

// getenvDefault returns the variable, or def if it is absent.
func getenvDefault(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

// sandboxRepos returns the sandbox repositories, or skips if fewer than n are set.
func sandboxRepos(t *testing.T, n int) []string {
	t.Helper()
	v := need(t, envRepos)[envRepos]
	var repos []string
	for _, r := range strings.Split(v, ",") {
		if r = strings.TrimSpace(r); r != "" {
			repos = append(repos, r)
		}
	}
	if len(repos) < n {
		t.Skipf("h3x test: %s names %d repositories; this test needs %d", envRepos, len(repos), n)
	}
	return repos
}

// waitFor polls cond each interval until it is true, it fails, or d passes.
func waitFor(d, interval time.Duration, cond func() (bool, error)) error {
	deadline := time.Now().Add(d)
	for {
		ok, err := cond()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("condition not met within %s", d)
		}
		time.Sleep(interval)
	}
}

// httpClient follows no redirect: a redirect is an answer that a test checks.
var httpClient = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// doHTTP sends one request and returns the status and the body. The header
// values are never part of an error message.
func doHTTP(method, u string, header http.Header, body []byte) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, u, r)
	if err != nil {
		return 0, nil, err
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, u, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, b, err
}

// --- Plumbline API -------------------------------------------------------------

type api struct {
	base string
	key  string
}

func newAPI(t *testing.T) api {
	t.Helper()
	v := need(t, envAPIURL, envAPIKey)
	return api{base: strings.TrimRight(v[envAPIURL], "/"), key: v[envAPIKey]}
}

func (a api) call(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var b []byte
	h := http.Header{"Authorization": {"Bearer " + a.key}}
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
		h.Set("Content-Type", "application/json")
	}
	status, out, err := doHTTP(method, a.base+path, h, b)
	if err != nil {
		t.Fatalf("plumbline-api: %v", err)
	}
	return status, out
}

// enqueue is POST /system/v1/jobs/add (Spec 7.3.2): 201 for a new entry, 200
// if the repository has an entry in state pending already.
func (a api) enqueue(t *testing.T, repo string) string {
	t.Helper()
	status, body := a.call(t, http.MethodPost, "/system/v1/jobs/add", map[string]string{"repository": repo})
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("enqueue %s: %d %s", repo, status, body)
	}
	var res struct {
		JobID string `json:"jobId"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.JobID == "" {
		t.Fatalf("enqueue %s: answer %s", repo, body)
	}
	return res.JobID
}

// cancelAtEnd cancels the job when the test ends, if it is still active, so
// a failed test leaves no job on h3xinfra.
func (a api) cancelAtEnd(t *testing.T, jobID string) {
	t.Cleanup(func() {
		status, _, err := doHTTP(http.MethodPost, a.base+"/plumbline/v1/jobs/"+jobID+"/cancel",
			http.Header{"Authorization": {"Bearer " + a.key}}, nil)
		if err != nil {
			t.Logf("cancel of job %s at the end: %v", jobID, err)
		} else if status == http.StatusAccepted || status == http.StatusOK {
			t.Logf("cancel of job %s at the end: %d", jobID, status)
		}
	})
}

// jobDetail is the part of GET /plumbline/v1/jobs/{jobId} (Spec 7.4 "Job
// detail") that the tests read.
type jobDetail struct {
	JobID            string     `json:"jobId"`
	Repository       string     `json:"repository"`
	State            string     `json:"state"`
	Status           string     `json:"status"`
	PlumblineOutcome *string    `json:"plumblineOutcome"`
	Flags            []string   `json:"flags"`
	Pool             *string    `json:"pool"`
	PodName          *string    `json:"podName"`
	NodeName         *string    `json:"nodeName"`
	CancelRequested  bool       `json:"cancelRequested"`
	AddedAt          time.Time  `json:"addedAt"`
	StartedAt        *time.Time `json:"startedAt"`
	CompletedAt      *time.Time `json:"completedAt"`
	DurationMS       *int64     `json:"durationMs"`
	SizeClass        *string    `json:"sizeClass"`
	Result           *struct {
		ReportPresent   bool   `json:"reportPresent"`
		DebugLogPresent bool   `json:"debugLogPresent"`
		RepoCacheStored bool   `json:"repoCacheStored"`
		DiskUsedBytes   *int64 `json:"diskUsedBytes"`
	} `json:"result"`
}

func (d jobDetail) outcome() string {
	if d.PlumblineOutcome == nil {
		return ""
	}
	return *d.PlumblineOutcome
}

func (a api) job(t *testing.T, jobID string) jobDetail {
	t.Helper()
	status, body := a.call(t, http.MethodGet, "/plumbline/v1/jobs/"+jobID, nil)
	if status != http.StatusOK {
		t.Fatalf("job detail %s: %d %s", jobID, status, body)
	}
	var d jobDetail
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatalf("job detail %s: %v", jobID, err)
	}
	return d
}

// waitJob polls the job detail each 2 s until ok is true.
func (a api) waitJob(t *testing.T, jobID string, d time.Duration, what string, ok func(jobDetail) bool) jobDetail {
	t.Helper()
	var last jobDetail
	if err := waitFor(d, 2*time.Second, func() (bool, error) {
		last = a.job(t, jobID)
		return ok(last), nil
	}); err != nil {
		t.Fatalf("job %s: %s: %v (state %s, outcome %q)", jobID, what, err, last.State, last.outcome())
	}
	return last
}

// waitRunning waits for the state running with a Pod and a node.
func (a api) waitRunning(t *testing.T, jobID string, d time.Duration) jobDetail {
	t.Helper()
	return a.waitJob(t, jobID, d, "state running", func(j jobDetail) bool {
		if j.State == "finished" {
			t.Fatalf("job %s ended (outcome %q) before the test saw the state running", jobID, j.outcome())
		}
		return j.State == "running" && j.PodName != nil && j.NodeName != nil
	})
}

func (a api) waitFinished(t *testing.T, jobID string, d time.Duration) jobDetail {
	t.Helper()
	return a.waitJob(t, jobID, d, "state finished", func(j jobDetail) bool { return j.State == "finished" })
}

// --- Kubernetes ------------------------------------------------------------------

type kube struct{ context string }

func newKube(t *testing.T) kube {
	t.Helper()
	return kube{context: need(t, envContext)[envContext]}
}

func (k kube) run(stdin []byte, args ...string) (string, error) {
	cmd := exec.Command("kubectl", append([]string{"--context", k.context}, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("kubectl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

func (k kube) must(t *testing.T, args ...string) string {
	t.Helper()
	out, err := k.run(nil, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (k kube) getJSON(t *testing.T, v any, args ...string) {
	t.Helper()
	out := k.must(t, append(args, "-o", "json")...)
	if err := json.Unmarshal([]byte(out), v); err != nil {
		t.Fatalf("kubectl %s: %v", strings.Join(args, " "), err)
	}
}

// pod returns the Pod, or nil if it does not exist.
func (k kube) pod(t *testing.T, ns, name string) *corev1.Pod {
	t.Helper()
	out := k.must(t, "-n", ns, "get", "pod", name, "-o", "json", "--ignore-not-found")
	if strings.TrimSpace(out) == "" {
		return nil
	}
	var p corev1.Pod
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

func (k kube) exists(t *testing.T, ns, kind, name string) bool {
	t.Helper()
	return strings.TrimSpace(k.must(t, "-n", ns, "get", kind, name, "-o", "name", "--ignore-not-found")) != ""
}

func (k kube) pods(t *testing.T, ns, selector string) []corev1.Pod {
	t.Helper()
	var l corev1.PodList
	k.getJSON(t, &l, "-n", ns, "get", "pods", "-l", selector)
	return l.Items
}

func (k kube) node(t *testing.T, name string) corev1.Node {
	t.Helper()
	var n corev1.Node
	k.getJSON(t, &n, "get", "node", name)
	return n
}

// readyKataNodes returns the names of the ready Kata nodes of Spec 5.12.2:
// the label h3xinfra.io/kata-ci=true, the condition Ready=True and no
// unschedulable flag. The names are sorted.
func (k kube) readyKataNodes(t *testing.T) []string {
	t.Helper()
	var l corev1.NodeList
	k.getJSON(t, &l, "get", "nodes", "-l", kataLabel+"=true")
	var out []string
	for _, n := range l.Items {
		if isReady(n) && !n.Spec.Unschedulable {
			out = append(out, n.Name)
		}
	}
	sort.Strings(out)
	return out
}

func isReady(n corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// checkKataPod checks that the Pod runs with the RuntimeClass kata-ci on a
// Kata node (Spec 5.2.2, Spec 12.6.1).
func (k kube) checkKataPod(t *testing.T, p *corev1.Pod) {
	t.Helper()
	if p.Spec.RuntimeClassName == nil || *p.Spec.RuntimeClassName != runtimeClass {
		t.Errorf("Pod %s: runtimeClassName %v, want %s", p.Name, p.Spec.RuntimeClassName, runtimeClass)
	}
	if p.Spec.NodeName == "" {
		t.Fatalf("Pod %s has no node", p.Name)
	}
	if n := k.node(t, p.Spec.NodeName); n.Labels[kataLabel] != "true" {
		t.Errorf("Pod %s runs on %s, which has no label %s=true", p.Name, n.Name, kataLabel)
	}
}

// deployedConfig reads the configuration file of the deployment from the
// ConfigMap plumbline-config of the namespace (Spec 12.2.6) and loads it
// with the checks of `plumbline config check --file` (Spec 9.8).
func (k kube) deployedConfig(t *testing.T, ns string) ([]byte, *config.Config) {
	t.Helper()
	var cm corev1.ConfigMap
	k.getJSON(t, &cm, "-n", ns, "get", "configmap", configMap)
	data, ok := cm.Data["config.yaml"]
	if !ok {
		t.Fatalf("ConfigMap %s/%s has no key config.yaml", ns, configMap)
	}
	f, err := os.CreateTemp(t.TempDir(), "config-*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	cfg, problems := config.LoadWith(f.Name(),
		config.Options{Role: config.RoleCheck, Getenv: func(string) string { return "" }, Environ: []string{}})
	if err := config.Err(problems); err != nil || cfg == nil {
		t.Fatalf("the deployed configuration does not load: %v", err)
	}
	return []byte(data), cfg
}

// --- Prometheus --------------------------------------------------------------------

type promSample struct {
	Metric map[string]string
	Value  float64
}

// promQuery runs an instant query (Prometheus HTTP API /api/v1/query) and
// returns the vector.
func promQuery(t *testing.T, base, query string) []promSample {
	t.Helper()
	return promQueryAt(t, base, query, time.Time{})
}

// promQueryAt runs an instant query at the time at (the zero time: now).
func promQueryAt(t *testing.T, base, query string, at time.Time) []promSample {
	t.Helper()
	u := strings.TrimRight(base, "/") + "/api/v1/query?query=" + url.QueryEscape(query)
	if !at.IsZero() {
		u += "&time=" + strconv.FormatInt(at.Unix(), 10)
	}
	status, body, err := doHTTP(http.MethodGet, u, nil, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("Prometheus query %q: %d %s %v", query, status, body, err)
	}
	var res struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.Status != "success" || res.Data.ResultType != "vector" {
		t.Fatalf("Prometheus query %q: answer %s (%v)", query, body, err)
	}
	out := make([]promSample, 0, len(res.Data.Result))
	for _, r := range res.Data.Result {
		s, _ := r.Value[1].(string)
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			t.Fatalf("Prometheus query %q: value %v", query, r.Value[1])
		}
		out = append(out, promSample{Metric: r.Metric, Value: v})
	}
	return out
}

// githubAPI calls api.github.com with the token of H3X_GITHUB_TOKEN.
func githubAPI(t *testing.T, token, method, path string, body any) (int, []byte) {
	t.Helper()
	h := http.Header{
		"Authorization":        {"Bearer " + token},
		"Accept":               {"application/vnd.github+json"},
		"X-GitHub-Api-Version": {"2022-11-28"},
	}
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
		h.Set("Content-Type", "application/json")
	}
	status, out, err := doHTTP(method, "https://api.github.com"+path, h, b)
	if err != nil {
		t.Fatalf("GitHub API: %v", err)
	}
	return status, out
}
