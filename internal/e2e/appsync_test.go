package e2e

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// testProxy is a forward HTTP proxy that records each request it passes on.
type testProxy struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string // "METHOD path" of the upstream requests
}

func newTestProxy(t *testing.T) *testProxy {
	p := &testProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() {
			http.Error(w, "not a proxy request", http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		p.seen = append(p.seen, r.Method+" "+r.URL.Path)
		p.mu.Unlock()
		out := r.Clone(r.Context())
		out.RequestURI = ""
		out.Header.Del("Proxy-Connection")
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		maps.Copy(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *testProxy) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seen)
}

// specMint is the permission body of Spec 5.5.2.
var specMint = map[string]string{
	"administration": "read", "checks": "write", "statuses": "write", "contents": "write", "issues": "write",
	"merge_queues": "write", "pull_requests": "write", "workflows": "write", "vulnerability_alerts": "read",
	"metadata": "read", "members": "read",
}

// TestControllerAgainstFakeGitHub is IT-02 (FR-PLAT-001, FR-PLAT-005,
// FR-PLAT-011, FR-DISC-001, FR-DISC-004, FR-DISC-007, FR-EXEC-007,
// FR-EXEC-008): the controller runs App Sync at the start (the new
// installation and its repositories, enqueueOnStartup discovered), the
// token mint of each job with the exact body of Spec 5.5.2 (the fake checks
// it as GitHub does), the revoke at the job end (Spec 5.5.3) and the
// redelivery of a failed delivery (Spec 4.2.6). Every call to GitHub goes
// through a forward proxy of the outbound client (Spec 11.8.3).
func TestControllerAgainstFakeGitHub(t *testing.T) {
	t.Parallel()
	// schedulers.spread 0s: the start-up jobs of the new repositories get no
	// jitter (Spec 4.4.5), so they run at once.
	f := newFleet(t, fleetOptions{Sync: "sync:\n  enqueueOnStartup: discovered\n", YAML: "schedulers:\n  spread: 0s\n"})
	proxy := newTestProxy(t)
	pu, _ := url.Parse(proxy.URL)
	f.client.Transport.(*http.Transport).Proxy = http.ProxyURL(pu)
	f.start("controller-0", config.RoleController, nil)
	api := f.start("api-0", config.RoleAPI, nil)
	f.sim.setJobAPI(api.addr("job-api"))
	hook := f.start("webhook-0", config.RoleWebhook, nil)

	// App Sync: the organization with the account ID as platform_key
	// (Spec 3.2.4) and the repositories with their GitHub IDs.
	eventually(t, 30*time.Second, "App Sync at the start", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.repo`) == 2
	})
	var orgName, orgKey string
	var inst int64
	if err := f.admin.QueryRow(context.Background(), `SELECT name, platform_key, installation_id FROM plumbline.org`).
		Scan(&orgName, &orgKey, &inst); err != nil {
		t.Fatal(err)
	}
	if orgName != org || orgKey != "10010" || inst != instID {
		t.Errorf("org %s key %s installation %d", orgName, orgKey, inst)
	}
	for full, key := range map[string]string{repoApp: "555", repoLib: "556"} {
		if n := f.count(`SELECT count(*) FROM plumbline.repo WHERE full_name = $1 AND platform_key = $2 AND state = 'installed'`, full, key); n != 1 {
			t.Errorf("repo %s with key %s: %d rows", full, key, n)
		}
	}

	// enqueueOnStartup discovered: one job for each new repository; both run.
	var tokens []string
	for _, full := range []string{repoApp, repoLib} {
		id := f.jobOf(full, 60*time.Second)
		run := f.sim.waitRun(id, 60*time.Second)
		h := f.historyOf(id, 90*time.Second)
		if h.Outcome != "success" {
			t.Errorf("job of %s: %+v", full, h)
		}
		tokens = append(tokens, run.Secret.GitHubToken)
	}

	// The mint body of Spec 5.5.2, one repository by name, all permissions.
	jobMints := 0
	for _, m := range f.gh.Mints() {
		if !slices.Contains(tokens, m.Token) {
			continue
		}
		jobMints++
		var body map[string]json.RawMessage
		if err := json.Unmarshal(m.Raw, &body); err != nil || len(body) != 2 {
			t.Errorf("mint body %s: want exactly repositories and permissions", m.Raw)
		}
		if len(m.Repositories) != 1 || (m.Repositories[0] != "app" && m.Repositories[0] != "lib") {
			t.Errorf("mint repositories %v", m.Repositories)
		}
		if !maps.Equal(m.Permissions, specMint) {
			t.Errorf("mint permissions %v\nwant %v", m.Permissions, specMint)
		}
	}
	if jobMints != 2 {
		t.Errorf("%d job token mints, want 2", jobMints)
	}
	// The revoke at the job end.
	for _, tok := range tokens {
		if !slices.Contains(f.gh.Revoked(), tok) {
			t.Errorf("token %s not revoked", tok)
		}
	}

	// The redelivery of a failed delivery, through the proxy.
	f.gh.SetHookTarget("http://"+hook.addr("api")+"/webhook", []byte(webhookSecret))
	d := f.gh.AddDelivery(ghfake.Delivery{GUID: "it02-failed", DeliveredAt: time.Now().Add(-time.Minute).UTC(),
		Status: "Invalid HTTP Response: 503", StatusCode: 503}, "ping", []byte(`{"zen":"z","hook_id":1}`))
	f.waitTaskDone(f.fireAppSync(), 60*time.Second)
	if got := f.gh.Redelivered(); !slices.Equal(got, []int64{d.ID}) {
		t.Errorf("redelivered %v, want [%d]", got, d.ID)
	}
	if r := f.inboxResult("it02-failed"); deref(r.Result) != "ignored" {
		t.Errorf("redelivered ping: %v", deref(r.Result))
	}

	// Every request that the fake GitHub saw came through the proxy.
	var direct []string
	for _, r := range f.gh.Requests() {
		direct = append(direct, r.Method+" "+r.Path)
	}
	via := proxy.requests()
	sort.Strings(direct)
	sort.Strings(via)
	if !slices.Equal(direct, via) {
		t.Errorf("requests at the fake GitHub and at the proxy differ:\nfake  %v\nproxy %v", direct, via)
	}
	for _, want := range []string{"GET /app", "GET /app/installations", "POST /app/installations/1001/access_tokens",
		"DELETE /installation/token", "GET /app/hook/deliveries"} {
		if !slices.Contains(via, want) {
			t.Errorf("the proxy did not see %s", want)
		}
	}
	if !slices.ContainsFunc(via, func(s string) bool { return strings.HasPrefix(s, "POST /app/hook/deliveries/") }) {
		t.Errorf("the proxy did not see the redelivery")
	}
}
