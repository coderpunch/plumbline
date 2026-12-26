//go:build cluster

package cluster

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Environment variables of the M2 h3x tests (README.md, section M2).
// Design choice: the prefix H3X_ as for the M1 tests (helpers_test.go).
const (
	envBotLogin      = "H3X_BOT_LOGIN"          // SP-17: the login of the Plumbline App bot, for example plumbline-coderpunch[bot]
	envSP17Repo      = "H3X_SP17_REPO"          // SP-17: a sandbox repository whose jobs resolve to a pool with dryRun: full
	envT9Repos       = "H3X_T9_REPOS"           // T9: comma-separated repositories of the dry-run stage
	envT11DepotJobs  = "H3X_T11_DEPOT_JOBS"     // T11: comma-separated job IDs of runs with depot-http
	envT11NoDepot    = "H3X_T11_NODEPOT_JOBS"   // T11: comma-separated job IDs of runs without depot-http
	envD1Repo        = "H3X_D1_REPO"            // D1: a sandbox repository whose run installs the tool of H3X_D1_URL
	envD1URL         = "H3X_D1_URL"             // D1: the original GitHub release URL of the tool
	envD2URL         = "H3X_D2_URL"             // D2: the original URL of the largest tool download
	envSP09Repo      = "H3X_SP09_REPO"          // SP-09: a sandbox repository whose run installs a tool and downloads osv-offline
	envSP09Host      = "H3X_SP09_HOST"          // SP-09: the depot-http host entry with the test budget that gives 429
	envET19Domain    = "H3X_ET19_TEST_DOMAIN"   // ET-19: the test domain ID of the key prefix plb:<id>: (default et19-<random>)
	envMT12Repos     = "H3X_MT12_REPOS"         // MT-12: comma-separated full names of the moved repositories
	envMT13Runs      = "H3X_MT13_RUNS"          // MT-13: repo=firstJobID:secondJobID,... (the two normal runs after the move)
	envMT08Cycles    = "H3X_MT08_CYCLES"        // MT-08: Z=start/end,A=start/end,B=start/end (RFC 3339)
	envMT08Domain    = "H3X_MT08_DOMAIN"        // MT-08: the domain ID of the measured repositories (default coderpunch)
	envMT08Rho       = "H3X_MT08_RHO"           // MT-08: the acceptance value of the total request ratio (default 0.5)
	envMT09Window    = "H3X_MT09_WINDOW"        // MT-09: the time of one cap step, as a Go duration (default 24h)
	envMT09Cap       = "H3X_MT09_CAP"           // MT-09: the tenant cap of the step that the window covers
	envSP06Window    = "H3X_SP06_WINDOW"        // SP-06: start/end of cycle B (RFC 3339)
	envSP21FineToken = "H3X_SP21_FINE_TOKEN"    // SP-21: fine-grained token of the test user; never logged
	envSP21Classic   = "H3X_SP21_CLASSIC_TOKEN" // SP-21: classic token of the test user; never logged
	envSP21User      = "H3X_SP21_USER"          // SP-21: the login of the test user
	envSP21Repos     = "H3X_SP21_REPOS"         // SP-21: read=<repo>,write=<repo>,none=<repo>
	envWebhookURL    = "H3X_WEBHOOK_URL"        // MT-01: the URL of POST /webhook of plumbline-webhook
	envWebhookSecret = "H3X_WEBHOOK_SECRET"     // MT-01: the webhook secret of the App; never logged
	envMT01Dir       = "H3X_MT01_DELIVERIES"    // MT-01: a directory of recorded deliveries (JSON files)
	envMT03Rounds    = "H3X_MT03_ROUNDS"        // MT-03: how often each sandbox repository runs (default 1)
)

// Fixed names of the depot on h3xinfra (Spec 6.6, Spec 12.2.4, Spec 12.2.5, Spec 12.2.7).
const (
	depotHTTPSet       = "depot-http"               // StatefulSet; the Pod names have this prefix (Spec 6.6)
	depotHTTPTLSSecret = "plumbline-depot-http-tls" // Spec 12.2.5
	depotHTTPHeadless  = "depot-http-headless"      // depot.http.replicaService (Spec 6.6)
	depotKVAdminSecret = "plumbline-depot-kv-admin" // key admin-password, namespace plumbline-system (Spec 12.2.4)
	depotKVCAFile      = "/tls/ca.crt"              // the CA path of the chart in the depot-kv Pod (Spec 10.10.16)
	pgCluster          = "plumbline-pg"             // CNPG Cluster (Spec 12.2.7)
	controllerDeploy   = "plumbline-controller"
	mirrorPort         = 8443 // Spec 6.6
	metricsPort        = 9090
)

// list splits a comma-separated value and drops empty items.
func list(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// runJob enqueues one api-request job (Spec 7.3.2), cancels it at the end of
// the test if it is still active, and waits until it is finished.
func (a api) runJob(t *testing.T, repo string, d time.Duration) jobDetail {
	t.Helper()
	id := a.enqueue(t, repo)
	a.cancelAtEnd(t, id)
	t.Logf("job %s of %s", id, repo)
	return a.waitFinished(t, id, d)
}

// debugLog returns the log of record of a job: GET /system/v1/jobs/logs/{jobId}
// gives the uploaded debug LOG_FILE as JSON Lines (Spec 7.3.4); getJobLog
// reads it in full.
func (a api) debugLog(t *testing.T, jobID string) []map[string]any {
	t.Helper()
	status, lines, body := a.getJobLog(t, jobID)
	if status != http.StatusOK {
		t.Fatalf("log of job %s: %d %.300s", jobID, status, body)
	}
	return lines
}

// envLogMaxBytes is the cap of a job log read (getJobLog): the
// limits.uploads.logMaxBytes of the deployment (Spec 9.2), as a quantity or
// a number of bytes; default the initial 128Mi.
const envLogMaxBytes = "H3X_LOG_MAX_BYTES"

// logClient reads job logs. A log of up to limits.uploads.logMaxBytes (Spec
// 9.2) can take longer than the 30 s of httpClient over a port-forward. It
// follows no redirect either.
var logClient = &http.Client{
	Timeout:       10 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// getJobLog is GET /system/v1/jobs/logs/{jobId} (Spec 7.3.4,
// downloadJobLogs). For 200 it streams the body into readJobLog, which reads
// the whole log up to H3X_LOG_MAX_BYTES: a longer body stops the test, and
// the body is never cut (Spec 7.5: a debug log of up to
// limits.uploads.logMaxBytes). A last line that is no JSON object is the cut
// line of a run that stopped while it wrote: it is skipped with a log line,
// but it stops the test for a job with the outcome success, whose log ends
// with a whole line. For another status it returns the status and the start
// of the body. The API key is never part of an error message.
func (a api) getJobLog(t *testing.T, jobID string) (status int, lines []map[string]any, body []byte) {
	t.Helper()
	maxBytes, err := logMaxBytes(getenvDefault(envLogMaxBytes, ""))
	if err != nil {
		t.Fatalf("%s: %v", envLogMaxBytes, err)
	}
	path := "/system/v1/jobs/logs/" + jobID
	req, err := http.NewRequest(http.MethodGet, a.base+path, nil)
	if err != nil {
		t.Fatalf("plumbline-api: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	resp, err := logClient.Do(req)
	if err != nil {
		t.Fatalf("plumbline-api: GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return resp.StatusCode, nil, b
	}
	l, err := readJobLog(resp.Body, maxBytes)
	switch {
	case errors.Is(err, errLogTooLarge):
		t.Fatalf("log of job %s: %v; set %s to the limits.uploads.logMaxBytes of the deployment (Spec 9.2)", jobID, err, envLogMaxBytes)
	case err != nil:
		t.Fatalf("log of job %s: %v", jobID, err)
	}
	if l.Skipped > 0 {
		t.Logf("log of job %s (%d bytes): %d lines that are no JSON object are skipped", jobID, l.Bytes, l.Skipped)
	}
	if l.CutLast {
		if o := a.job(t, jobID).outcome(); o == "success" {
			t.Fatalf("log of job %s (%d bytes): the last line is no JSON object, but the job has the outcome success, whose log ends with a whole line", jobID, l.Bytes)
		} else {
			t.Logf("log of job %s (%d bytes): the last line is cut (outcome %q: the run stopped while it wrote); it is skipped", jobID, l.Bytes, o)
		}
	}
	return http.StatusOK, l.Lines, nil
}

// msgLines returns the log lines whose field msg equals msg.
func msgLines(lines []map[string]any, msg string) []map[string]any {
	var out []map[string]any
	for _, l := range lines {
		if s, _ := l["msg"].(string); s == msg {
			out = append(out, l)
		}
	}
	return out
}

// secretValue reads one key of a Secret. The value is never logged and never
// part of an error message.
func (k kube) secretValue(t *testing.T, ns, name, key string) []byte {
	t.Helper()
	out := k.must(t, "-n", ns, "get", "secret", name, "-o", "jsonpath={.data."+strings.ReplaceAll(key, ".", `\.`)+"}")
	v, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil || len(v) == 0 {
		t.Fatalf("Secret %s/%s has no key %s", ns, name, key)
	}
	return v
}

// --- PostgreSQL ----------------------------------------------------------------

// pgPrimary returns the Pod of the primary instance of plumbline-pg. The
// runbooks run SQL there (Spec 10.10).
func (k kube) pgPrimary(t *testing.T) string {
	t.Helper()
	for _, sel := range []string{
		"cnpg.io/cluster=" + pgCluster + ",cnpg.io/instanceRole=primary",
		"cnpg.io/cluster=" + pgCluster + ",role=primary", // the label of older CNPG versions
	} {
		if ps := k.pods(t, systemNS, sel); len(ps) == 1 {
			return ps[0].Name
		}
	}
	t.Fatalf("no primary Pod of the CNPG cluster %s in %s", pgCluster, systemNS)
	return ""
}

var psqlParam = regexp.MustCompile(`\$[0-9]+`)

// psql runs one statement on the primary instance, database plumbline, with
// psql of the postgres container (kubectl exec, as `kubectl cnpg psql`). The
// statement keeps its $n parameters: psql binds args with \bind (PostgreSQL
// 16 and later). It returns the rows; the columns are tab-separated.
func (k kube) psql(t *testing.T, statement string, args ...string) [][]string {
	t.Helper()
	if n := len(psqlParam.FindAllString(statement, -1)); n > 0 && len(args) == 0 {
		t.Fatalf("psql: the statement has parameters but no arguments")
	}
	stmt := strings.TrimSpace(statement)
	stmt = strings.TrimSuffix(stmt, ";")
	var in strings.Builder
	in.WriteString("SET search_path TO plumbline;\n") // Spec 3.1: the schema plumbline
	in.WriteString(stmt)
	in.WriteString("\n\\bind")
	for _, a := range args {
		in.WriteString(" '" + strings.ReplaceAll(a, "'", "''") + "'")
	}
	in.WriteString(" \\g\n")
	out, err := k.run([]byte(in.String()), "-n", systemNS, "exec", "-i", k.pgPrimary(t), "-c", "postgres", "--",
		"psql", "-X", "-q", "-A", "-t", "-F", "\t", "-v", "ON_ERROR_STOP=1", "-d", "plumbline")
	if err != nil {
		t.Fatalf("psql: %v", err)
	}
	var rows [][]string
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if line != "" {
			rows = append(rows, strings.Split(line, "\t"))
		}
	}
	return rows
}

// --- depot-http ------------------------------------------------------------------

// depotReplicas returns the Pod names depot-http-0 to depot-http-(N-1) of the
// StatefulSet (Spec 6.6: the expected set).
func (k kube) depotReplicas(t *testing.T) []string {
	t.Helper()
	out := strings.TrimSpace(k.must(t, "-n", appsNS, "get", "statefulset", depotHTTPSet, "-o", "jsonpath={.spec.replicas}"))
	n, err := strconv.Atoi(out)
	if err != nil || n < 1 {
		t.Fatalf("StatefulSet %s: replicas %q", depotHTTPSet, out)
	}
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("%s-%d", depotHTTPSet, i)
	}
	return names
}

// portForward starts kubectl port-forward to a Pod and returns the local
// port of each remote port. The process stops at the end of the test.
func (k kube) portForward(t *testing.T, ns, pod string, ports ...int) map[int]int {
	t.Helper()
	args := []string{"--context", k.context, "-n", ns, "port-forward", "pod/" + pod}
	for _, p := range ports {
		args = append(args, fmt.Sprintf(":%d", p))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("kubectl port-forward %s: %v", pod, err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	re := regexp.MustCompile(`^Forwarding from 127\.0\.0\.1:([0-9]+) -> ([0-9]+)$`)
	got := map[int]int{}
	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	timeout := time.After(30 * time.Second)
	for len(got) < len(ports) {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("kubectl port-forward %s ended", pod)
			}
			if m := re.FindStringSubmatch(l); m != nil {
				local, _ := strconv.Atoi(m[1])
				remote, _ := strconv.Atoi(m[2])
				got[remote] = local
			}
		case <-timeout:
			t.Fatalf("kubectl port-forward %s: no forward within 30 s", pod)
		}
	}
	go func() { // keep reading so that kubectl does not block on a full pipe
		for range lines {
		}
	}()
	return got
}

// depotReplica is one depot-http replica, reached through kubectl
// port-forward on its mirror and metrics ports.
type depotReplica struct {
	pod     string
	mirror  string // https://127.0.0.1:<port>
	metrics string // http://127.0.0.1:<port>
	client  *http.Client
}

// depotHTTPReplicas opens a port-forward to each replica. The client trusts
// the CA of the Secret plumbline-depot-http-tls and checks the Pod name of
// the certificate (Spec 6.6: the certificate names hold the Pod names under
// the headless Service).
func (k kube) depotHTTPReplicas(t *testing.T) []depotReplica {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(k.secretValue(t, appsNS, depotHTTPTLSSecret, "ca.crt")) {
		t.Fatalf("Secret %s: ca.crt holds no certificate", depotHTTPTLSSecret)
	}
	var out []depotReplica
	for _, pod := range k.depotReplicas(t) {
		ports := k.portForward(t, appsNS, pod, mirrorPort, metricsPort)
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:    pool,
				ServerName: pod + "." + depotHTTPHeadless + "." + appsNS + ".svc",
				MinVersion: tls.VersionTLS12,
			},
			MaxIdleConnsPerHost: 32,
		}
		out = append(out, depotReplica{
			pod:     pod,
			mirror:  fmt.Sprintf("https://127.0.0.1:%d", ports[mirrorPort]),
			metrics: fmt.Sprintf("http://127.0.0.1:%d", ports[metricsPort]),
			client:  &http.Client{Transport: tr, Timeout: 30 * time.Minute},
		})
	}
	return out
}

// mirrorPath maps an original https URL to the mirror path /m/<host>/<path>
// (Spec 6.6). The escaped path and the query stay byte for byte.
func mirrorPath(t *testing.T, raw string) (host, path string) {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Port() != "" {
		t.Fatalf("%q is not an https URL without a port", raw)
	}
	p := "/m/" + u.Host + u.EscapedPath()
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return u.Host, p
}

// fetch sends one mirror request and reads the whole body. It returns the
// status, the result word of X-Plumbline-Depot and the body size.
func (r depotReplica) fetch(method, path string) (int, string, int64, error) {
	req, err := http.NewRequest(method, r.mirror+path, nil)
	if err != nil {
		return 0, "", 0, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return 0, "", 0, err
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header.Get("X-Plumbline-Depot"), n, err
}

// counter reads /metrics of the replica and returns the sum of the series
// of name whose labels contain want.
func (r depotReplica) counter(t *testing.T, name string, want map[string]string) float64 {
	t.Helper()
	return scrapeSum(t, r.metrics+"/metrics", name, want)
}

// series reads /metrics of the replica and returns the samples of name.
func (r depotReplica) series(t *testing.T, name string) []sample {
	t.Helper()
	return scrapeSeries(t, r.metrics+"/metrics", name)
}

var seriesLine = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{(.*)\})? ([^ ]+)`)
var labelPair = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"`)

// sample is one sample of a Prometheus text exposition.
type sample struct {
	labels map[string]string
	value  float64
}

// scrapeSeries reads a Prometheus text exposition and returns the samples
// of name.
func scrapeSeries(t *testing.T, u, name string) []sample {
	t.Helper()
	status, body, err := doHTTP(http.MethodGet, u, nil, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("scrape %s: %d %v", u, status, err)
	}
	return parseSeries(string(body), name)
}

// scrapeSum reads a Prometheus text exposition and sums the samples of name
// whose labels contain want.
func scrapeSum(t *testing.T, u, name string, want map[string]string) float64 {
	t.Helper()
	return sumBy(scrapeSeries(t, u, name), want, "")[""]
}

// parseSeries returns the samples of name of a text exposition. A NaN
// value is left out.
func parseSeries(body, name string) []sample {
	var out []sample
	for _, line := range strings.Split(body, "\n") {
		m := seriesLine.FindStringSubmatch(line)
		if m == nil || m[1] != name {
			continue
		}
		v, err := strconv.ParseFloat(m[4], 64)
		if err != nil || math.IsNaN(v) {
			continue
		}
		labels := map[string]string{}
		for _, p := range labelPair.FindAllStringSubmatch(m[3], -1) {
			labels[p[1]] = p[2]
		}
		out = append(out, sample{labels, v})
	}
	return out
}

// sumBy sums the samples whose labels contain want, by the value of the
// label by. With by empty, the one key is "".
func sumBy(ss []sample, want map[string]string, by string) map[string]float64 {
	out := map[string]float64{}
	for _, s := range ss {
		ok := true
		for k, v := range want {
			if s.labels[k] != v {
				ok = false
			}
		}
		if ok {
			out[s.labels[by]] += s.value
		}
	}
	return out
}

// upstreamFlights splits upstream requests of one host, by the label code
// of plumbline_depot_http_upstream_requests_total, into final answers and
// redirect hops. Spec 6.6: "A redirect hop counts under the entry host."
// depot-http follows the redirects of a stored class (Spec 6.6
// "Redirects"). Thus one flight counts one 3xx code for each hop and one
// final answer: a status that is not 3xx, or "error" for a failed attempt.
func upstreamFlights(byCode map[string]float64) (answers, hops float64) {
	for code, n := range byCode {
		if len(code) == 3 && code[0] == '3' && code != "304" {
			hops += n
		} else {
			answers += n
		}
	}
	return answers, hops
}

// --- Prometheus and Loki --------------------------------------------------------------

// promValue runs an instant query that gives one value, or false without a
// series.
func promValue(t *testing.T, base, query string) (float64, bool) {
	t.Helper()
	r := promQuery(t, base, query)
	if len(r) == 0 {
		return 0, false
	}
	return r[0].Value, true
}

// promRange is the PromQL range of the time from start to end, in seconds.
func promRange(start, end time.Time) string {
	s := int(math.Ceil(end.Sub(start).Seconds()))
	if s < 60 {
		s = 60
	}
	return fmt.Sprintf("%ds", s)
}

// lokiEntries returns the lines of a LogQL query between start and end, at
// most limit lines (Loki HTTP API query_range).
func lokiEntries(t *testing.T, base, query string, start, end time.Time, limit int) []string {
	t.Helper()
	v := url.Values{
		"query":     {query},
		"start":     {strconv.FormatInt(start.UnixNano(), 10)},
		"end":       {strconv.FormatInt(end.UnixNano(), 10)},
		"limit":     {strconv.Itoa(limit)},
		"direction": {"forward"},
	}
	status, body, err := doHTTP(http.MethodGet, strings.TrimRight(base, "/")+"/loki/api/v1/query_range?"+v.Encode(), nil, nil)
	if err != nil || status != http.StatusOK {
		t.Fatalf("Loki query: %d %.300s %v", status, body, err)
	}
	var res struct {
		Data struct {
			Result []struct {
				Values [][2]string `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("Loki answer: %v", err)
	}
	var out []string
	for _, r := range res.Data.Result {
		for _, v := range r.Values {
			out = append(out, v[1])
		}
	}
	return out
}

// --- small statistics ---------------------------------------------------------------------

// quantile returns the q quantile of xs with the nearest-rank method.
func quantile(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return math.NaN()
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	i := int(math.Ceil(q*float64(len(s)))) - 1
	if i < 0 {
		i = 0
	}
	return s[i]
}

// parallel runs f n times at the same time and waits for all runs.
func parallel(n int, f func(i int)) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); f(i) }()
	}
	wg.Wait()
}

// window parses "start/end" in RFC 3339.
func window(t *testing.T, v string) (time.Time, time.Time) {
	t.Helper()
	s, e, ok := strings.Cut(v, "/")
	start, err1 := time.Parse(time.RFC3339, strings.TrimSpace(s))
	end, err2 := time.Parse(time.RFC3339, strings.TrimSpace(e))
	if !ok || err1 != nil || err2 != nil || !end.After(start) {
		t.Fatalf("window %q: want <start>/<end> in RFC 3339", v)
	}
	return start, end
}

// purgeDepotHTTP sends POST /plumbline/v1/depot/purge (Spec 7.4) with
// {"url": ...} or {"host": ...} and returns the deleted count, the sum over
// the replicas.
func (a api) purgeDepotHTTP(t *testing.T, key, value string) int {
	t.Helper()
	status, body := a.call(t, http.MethodPost, "/plumbline/v1/depot/purge", map[string]string{key: value})
	if status != http.StatusOK {
		t.Fatalf("depot purge %s=%s: %d %.300s", key, value, status, body)
	}
	var res struct {
		Deleted *int `json:"deleted"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.Deleted == nil {
		t.Fatalf("depot purge %s=%s: answer %.300s", key, value, body)
	}
	return *res.Deleted
}

// rateDeltas reads the controller lines "rate-limit delta" of Spec 6.10
// step 2 from Loki between start and end. It returns coreUsed and
// graphqlUsed by job ID, only for the lines that have both values (a line
// without them: a leader change, a failed call or a reset in the job).
func rateDeltas(t *testing.T, loki string, start, end time.Time) map[string][2]float64 {
	t.Helper()
	out := map[string][2]float64{}
	for _, line := range lokiEntries(t, loki, `{namespace="`+systemNS+`"} |= "rate-limit delta"`, start, end, 5000) {
		var l map[string]any
		if json.Unmarshal([]byte(line), &l) != nil || l["msg"] != "rate-limit delta" {
			continue
		}
		id, _ := l["job_id"].(string)
		core, ok1 := num(l["coreUsed"])
		graphql, ok2 := num(l["graphqlUsed"])
		if id != "" && ok1 && ok2 {
			out[id] = [2]float64{core, graphql}
		}
	}
	return out
}

// httpStats reads the lines "HTTP statistics" (hosts.<host>.count) and
// "HTTP cache statistics" (<origin>.<path>.hit) of a debug log (Spec 6.10
// "Statistics from each job"; renovate/lib/util/stats.ts). It returns the
// requests and the reused 304 answers of host.
func httpStats(lines []map[string]any, host string) (requests, revalidated float64, ok bool) {
	for _, l := range msgLines(lines, "HTTP statistics") {
		hosts, _ := l["hosts"].(map[string]any)
		h, _ := hosts[host].(map[string]any)
		if c, found := num(h["count"]); found {
			requests, ok = c, true
		}
	}
	for _, l := range msgLines(lines, "HTTP cache statistics") {
		paths, _ := l["https://"+host].(map[string]any)
		for _, p := range paths {
			s, _ := p.(map[string]any)
			if hit, found := num(s["hit"]); found {
				revalidated += hit
			}
		}
	}
	return requests, revalidated, ok
}
