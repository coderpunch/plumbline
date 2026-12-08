//go:build kind

package kind

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/ingest/dashboard"
)

// The names of the Web UI in the test cluster (test/kind/README.md, "Web
// UI"; M4 Q-34, Q-93). Each host port equals the port of the Service, so a
// URL is the same in the cluster and on the host.
const (
	uiHost      = "plumbline-api.plumbline.svc"
	uiPort      = "38843" // NodePort 30843, port 8443 of kt-api-nodeport
	uiURL       = "https://" + uiHost + ":" + uiPort
	oidcHost    = "fake-oidc.kt-infra.svc"
	issuerURL   = "https://" + oidcHost + ":38444/realms/kt"
	ghWebHost   = "fake-github-web.kt-infra.svc"
	gwHost      = "fake-gateway.kt-infra.svc"
	gwURL       = "https://" + gwHost + ":38446"
	relayIP     = "127.0.0.2" // the cuttable relay of the live log step
	browserDir  = "browser"
	repoLive    = "kt/ui-live"   // sleepSeconds 30 with marker lines (deploy/config.yaml.tmpl; C-18)
	repoDash    = "kt/ui-dash"   // the seeded dashboard of Create/Rebase (C-18)
	repoLinked  = "kt/ui-linked" // the one repository of the GitHub user kt-linker
	ghAdmin     = "kt-gh-admin"  // rbac.systemAllowedUsers
	ghMember    = "kt-gh-member" // org member with read on kt/exit-0
	ghLinker    = "kt-linker"
	memberRepo  = "kt/exit-0"
	gwHeaderOID = "X-Oidc-Id-Token"
)

// expectedCSP is the Content-Security-Policy of Spec 8.7 with the defaults
// of ui.csp and the origin of the end_session_endpoint of the test OIDC
// provider in form-action: both releases use the same provider (the mode
// oidc of plumbline, the gateway discovery of plumbline-gw).
const expectedCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data: https:; " +
	"connect-src 'self'; font-src 'self'; form-action 'self' https://" + oidcHost + ":38444; " +
	"frame-ancestors 'none'; base-uri 'none'; object-src 'none'"

// oidcUsers are the users of the test OIDC provider and their groups
// (rbac.oidcGroups of deploy/config.yaml.tmpl).
var oidcUsers = map[string]map[string]any{
	"kt-admin":    {"sub": "kt-admin", "preferred_username": "kt-admin", "name": "KT Admin", "groups": []string{"kt-admins"}},
	"kt-operator": {"sub": "kt-operator", "preferred_username": "kt-operator", "name": "KT Operator", "groups": []string{"kt-operators"}},
	"kt-viewer":   {"sub": "kt-viewer", "preferred_username": "kt-viewer", "name": "KT Viewer", "groups": []string{"kt-viewers"}},
	"kt-nogroup":  {"sub": "kt-nogroup", "preferred_username": "kt-nogroup", "name": "KT No Role", "groups": []string{"kt-other"}},
}

// loopbackDial dials the in-cluster names of the UI on the loopback
// address: the Go side of the host mapping of the browser.
func loopbackDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	switch host {
	case uiHost, oidcHost, ghWebHost, gwHost, "localhost":
		host = "127.0.0.1"
	default:
		return nil, fmt.Errorf("the UI tests dial only the names of the test cluster, not %s", host)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, net.JoinHostPort(host, port))
}

// uiClient is an HTTPS client for the UI names that trusts the test CA,
// keeps cookies and does not follow redirects (each test follows them to
// see every Set-Cookie and Location).
func uiClient(t *testing.T) *http.Client {
	t.Helper()
	base := kt.https.Transport.(*http.Transport)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Timeout: 20 * time.Second,
		Jar:     jar,
		Transport: &http.Transport{TLSClientConfig: base.TLSClientConfig.Clone(), DialContext: loopbackDial, Proxy: nil,
			ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// hop is one response of a redirect chain, without its body.
type hop struct {
	method, url string
	status      int
	header      http.Header
	cookies     []*http.Cookie
}

// follow sends req and follows up to 10 redirects (303 and 302 as GET, the
// way a browser does). It returns each response; the body of the last one
// is read into body.
func follow(t *testing.T, c *http.Client, req *http.Request) (hops []hop, body []byte) {
	t.Helper()
	for range 10 {
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", req.Method, redactURL(req.URL.String()), err)
		}
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		hops = append(hops, hop{req.Method, req.URL.String(), resp.StatusCode, resp.Header, resp.Cookies()})
		loc := resp.Header.Get("Location")
		if resp.StatusCode < 300 || resp.StatusCode > 399 || loc == "" {
			return hops, body
		}
		next, err := req.URL.Parse(loc)
		if err != nil {
			t.Fatalf("Location of %s: %v", redactURL(req.URL.String()), err)
		}
		req, _ = http.NewRequest(http.MethodGet, next.String(), nil)
	}
	t.Fatalf("more than 10 redirects from %s", redactURL(hops[0].url))
	return nil, nil
}

// get follows a GET of rawURL.
func get(t *testing.T, c *http.Client, rawURL string, hdr http.Header) ([]hop, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	maps := req.Header
	for k, v := range hdr {
		maps[k] = v
	}
	return follow(t, c, req)
}

// queryRE removes the query of URLs in text that a test logs: a query can
// hold an authorization code, a state or an ID token hint.
var queryRE = regexp.MustCompile(`(https?://[^\s"'?]+)\?[^\s"']*`)

func redactURL(s string) string { return queryRE.ReplaceAllString(s, "$1?<query>") }

// setOIDCUser sets the user of the next authorization at the test OIDC
// provider (fakes/ui.go).
func setOIDCUser(t *testing.T, name string) {
	t.Helper()
	b, _ := json.Marshal(oidcUsers[name])
	resp, err := kt.https.Post(fakesURL+"/_fake/oidc/user", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		t.Fatalf("setting the OIDC user: %d", resp.StatusCode)
	}
}

// signInOIDC signs c in at the release plumbline in mode oidc as name and
// returns the redirect chain.
func signInOIDC(t *testing.T, c *http.Client, name string) []hop {
	t.Helper()
	setOIDCUser(t, name)
	hops, _ := get(t, c, uiURL+"/oauth/oidc/start?return=%2Fui%2F", nil)
	last := hops[len(hops)-1]
	if last.status != http.StatusOK || !strings.HasPrefix(last.url, uiURL+"/ui/") {
		t.Fatalf("OIDC sign-in of %s ends with %d at %s", name, last.status, redactURL(last.url))
	}
	return hops
}

var csrfMetaRE = regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)">`)

// csrfToken reads the CSRF token of the page /ui/ (Spec 8.7 "CSRF"). The
// caller never logs it.
func csrfToken(t *testing.T, c *http.Client, base string) string {
	t.Helper()
	_, body := get(t, c, base+"/ui/", nil)
	m := csrfMetaRE.FindSubmatch(body)
	if m == nil {
		t.Fatalf("no csrf-token meta on %s/ui/", base)
	}
	return string(m[1])
}

// waitPoolVersions waits until the image check has written
// pool_state.renovate_version of the pool default (Spec 5.3.2 step 6; the
// stub image has the label plumbline.h3x.cat/renovate-version, C-18) and
// returns the versions of the pools that have one.
func waitPoolVersions(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := waitFor(3*time.Minute, func() (bool, error) {
		rows, err := kt.db.Query(context.Background(),
			`SELECT pool, renovate_version FROM plumbline.pool_state WHERE renovate_version IS NOT NULL`)
		if err != nil {
			return false, nil
		}
		defer rows.Close()
		clear(out)
		for rows.Next() {
			var p, v string
			if err := rows.Scan(&p, &v); err != nil {
				return false, err
			}
			out[p] = v
		}
		return out["default"] != "", nil
	})
	if err != nil {
		t.Fatalf("pool_state.renovate_version of the pool default: %v", err)
	}
	return out
}

// dashBranches are the selectable branches of the seeded dashboard.
var dashBranches = []string{"renovate/kt-ui-a", "renovate/kt-ui-b", "renovate/kt-ui-c"}

// seedDashboard writes the repo_report row of kt/ui-dash with a dashboard
// that has three named branches and one without a name (Spec 8.6
// "Dependency Dashboard action"; C-18: the stub report has no branch). The
// dashboard is built with the converter of Spec 7.6, so it has the stored
// form.
func seedDashboard(t *testing.T) {
	t.Helper()
	s := dashboard.S
	br := []dashboard.Branch{
		{BranchName: s(dashBranches[0]), PrTitle: s("Update kt-a"), Result: "pending", PrNo: 11},
		{BranchName: s(dashBranches[1]), PrTitle: s("Update kt-b"), Result: "not-scheduled"},
		{BranchName: s(dashBranches[2]), PrTitle: s("Update kt-c"), Result: "needs-approval"},
		{BranchName: dashboard.Null(), PrTitle: s("Branch without a name"), Result: "error"},
	}
	d, warnings := dashboard.Build(dashboard.Input{Branches: br})
	if len(warnings) > 0 {
		t.Fatalf("dashboard warnings %v", warnings)
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = kt.db.Exec(context.Background(), `
INSERT INTO plumbline.repo_report (repo_id, job_id, status, result, dashboard)
VALUES ($1, '00000000-0000-4000-8000-00000000c018', 'onboarded', 'done', $2)
ON CONFLICT (repo_id) DO UPDATE SET dashboard = EXCLUDED.dashboard, updated_at = now()`, repoID(t, repoDash), b)
	if err != nil {
		t.Fatalf("seeding the dashboard of %s: %v", repoDash, err)
	}
}

// relay is a TCP relay from relayIP to the HTTPS NodePort of plumbline-api
// whose connections a step can cut: the live log step cuts the SSE stream
// this way, and EventSource connects again with Last-Event-ID (Spec 8.6).
//
// Design choice: a cut of the TCP connections is the only way to break a
// running stream from outside the page; the offline mode of the browser
// keeps open connections (checked with Playwright 1.63.0).
type relay struct {
	ln    net.Listener
	ctl   *http.Server
	ctlLn net.Listener
	mu    sync.Mutex
	conns map[net.Conn]bool
	cuts  int
}

func startRelay(t *testing.T) *relay {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(relayIP, uiPort))
	if err != nil {
		t.Fatalf("relay on %s:%s (Linux routes 127.0.0.0/8 to lo): %v", relayIP, uiPort, err)
	}
	r := &relay{ln: ln, conns: map[net.Conn]bool{}}
	go r.serve()
	if r.ctlLn, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /cut", func(w http.ResponseWriter, _ *http.Request) {
		r.cut()
		w.WriteHeader(http.StatusOK)
	})
	r.ctl = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = r.ctl.Serve(r.ctlLn) }()
	t.Cleanup(func() {
		_ = r.ctl.Close()
		_ = r.ln.Close()
		r.cut()
	})
	return r
}

// cutCount returns how many times a step has cut the connections.
func (r *relay) cutCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cuts
}

func (r *relay) cutURL() string { return "http://" + r.ctlLn.Addr().String() + "/cut" }

func (r *relay) serve() {
	for {
		in, err := r.ln.Accept()
		if err != nil {
			return
		}
		go r.pipe(in)
	}
}

func (r *relay) pipe(in net.Conn) {
	out, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", uiPort), 5*time.Second)
	if err != nil {
		in.Close()
		return
	}
	r.mu.Lock()
	r.conns[in], r.conns[out] = true, true
	r.mu.Unlock()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(out, in); done <- struct{}{} }()
	go func() { _, _ = io.Copy(in, out); done <- struct{}{} }()
	<-done
	in.Close()
	out.Close()
	r.mu.Lock()
	delete(r.conns, in)
	delete(r.conns, out)
	r.mu.Unlock()
}

func (r *relay) cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.conns {
		c.Close()
	}
	r.cuts++
}

// browserStep is one line of a browser suite (browser/lib.mjs).
type browserStep struct {
	Step  string          `json:"step"`
	OK    bool            `json:"ok"`
	Error string          `json:"error"`
	Data  json.RawMessage `json:"data"`
}

// proxyEnv are the variables that Playwright reads for a proxy; with them
// Chromium sends the mapped names to the proxy (README.md, "Web UI").
var proxyEnv = []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"}

// browserConfig is the config file of a suite (browser/lib.mjs).
func browserConfig(t *testing.T, r *relay, suite string) map[string]any {
	t.Helper()
	pools := waitPoolVersions(t)
	return map[string]any{
		"uiURL": uiURL, "gwURL": gwURL, "issuer": issuerURL, "fakesURL": fakesURL,
		"hosts": []map[string]string{
			{"host": uiHost, "ip": relayIP}, {"host": oidcHost, "ip": "127.0.0.1"},
			{"host": ghWebHost, "ip": "127.0.0.1"}, {"host": gwHost, "ip": "127.0.0.1"},
		},
		"relayCutURL":  r.cutURL(),
		"shots":        filepath.Join(kt.work, "browser", suite),
		"users":        oidcUsers,
		"repos":        map[string]string{"live": repoLive, "dash": repoDash, "linked": repoLinked},
		"pools":        pools,
		"cliVersion":   pools["default"],
		"dashBranches": dashBranches,
		"linker":       ghLinker, "githubAdmin": ghAdmin, "githubMember": ghMember, "memberRepo": memberRepo,
		"csp": map[string]string{"ui": expectedCSP, "gw": expectedCSP},
	}
}

// runBrowser runs browser/<suite>.mjs with cfg and returns its steps by
// name. It fails when node or the pinned Playwright is missing (CI runs
// `npm ci --ignore-scripts` and `npx playwright install --with-deps
// chromium` in test/kind/browser first), when a step that want names is
// missing, and it reports each failed step as a subtest error.
func runBrowser(t *testing.T, suite string, cfg map[string]any, want []string) map[string]browserStep {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("node is not in PATH; the browser suites need Node.js 22 (README.md, \"Web UI\")")
	}
	if _, err := os.Stat(filepath.Join(browserDir, "node_modules", "playwright", "package.json")); err != nil {
		t.Fatal("test/kind/browser/node_modules has no playwright; run `npm ci --ignore-scripts` and " +
			"`npx playwright install --with-deps chromium` in test/kind/browser (README.md, \"Web UI\")")
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, suite+".mjs", cfgPath)
	cmd.Dir = browserDir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(proxyEnv, k) || k == "NODE_EXTRA_CA_CERTS"
	}), "NODE_EXTRA_CA_CERTS="+filepath.Join(kt.work, "pki", "ca.crt"))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	steps := map[string]browserStep{}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var s browserStep
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil || s.Step == "" {
			t.Logf("%s: %s", suite, redactURL(sc.Text()))
			continue
		}
		steps[s.Step] = s
		t.Run(s.Step, func(t *testing.T) {
			if !s.OK {
				t.Error(redactURL(s.Error))
			}
		})
	}
	werr := cmd.Wait()
	if werr != nil || stderr.Len() > 0 {
		t.Logf("%s stderr:\n%s", suite, redactURL(stderr.String()))
	}
	var exit *exec.ExitError
	if werr != nil && !errors.As(werr, &exit) {
		t.Fatalf("%s: %v", suite, werr)
	}
	if werr != nil {
		t.Errorf("%s exited with %v", suite, werr)
	}
	for _, name := range want {
		if _, ok := steps[name]; !ok {
			t.Errorf("%s: step %s did not run", suite, name)
		}
	}
	return steps
}

// stepData decodes the data of a step that passed; ok is false otherwise.
func stepData(steps map[string]browserStep, name string, v any) bool {
	s, ok := steps[name]
	return ok && s.OK && json.Unmarshal(s.Data, v) == nil
}

// jobRow is the record of a job in job or job_history.
type jobRow struct {
	reason, requestedBy string
	branches            []string
}

// findJob returns the job of the ID from job or job_history.
func findJob(t *testing.T, id string) jobRow {
	t.Helper()
	var j jobRow
	var by *string
	err := kt.db.QueryRow(context.Background(), `
SELECT reason, requested_by, checked_branches FROM plumbline.job WHERE id = $1
UNION ALL
SELECT reason, requested_by, checked_branches FROM plumbline.job_history WHERE id = $1
LIMIT 1`, id).Scan(&j.reason, &by, &j.branches)
	if err != nil {
		t.Fatalf("job %s: %v", id, err)
	}
	if by != nil {
		j.requestedBy = *by
	}
	return j
}

// latestJobWithBranches returns the newest job of repo with checked
// branches, from job or job_history.
func latestJobWithBranches(t *testing.T, repo string, since time.Time) (string, jobRow) {
	t.Helper()
	var id string
	var j jobRow
	var by *string
	err := kt.db.QueryRow(context.Background(), `
SELECT id::text, reason, requested_by, checked_branches, added_at FROM (
  SELECT id, reason, requested_by, checked_branches, added_at FROM plumbline.job WHERE repo_id = $1
  UNION ALL
  SELECT id, reason, requested_by, checked_branches, added_at FROM plumbline.job_history WHERE repo_id = $1
) j WHERE cardinality(checked_branches) > 0 AND added_at >= $2 ORDER BY added_at DESC LIMIT 1`,
		repoID(t, repo), since).Scan(&id, &j.reason, &by, &j.branches, new(time.Time))
	if err != nil {
		t.Fatalf("Create/Rebase job of %s: %v", repo, err)
	}
	if by != nil {
		j.requestedBy = *by
	}
	return id, j
}
