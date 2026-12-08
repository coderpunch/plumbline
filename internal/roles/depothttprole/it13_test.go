package depothttprole_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/depot/httpcache"
	"github.com/coderpunch/plumbline/internal/server"
)

const (
	osvLatest  = "/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"
	osvExport  = "/m/osv-vulnerabilities.storage.googleapis.com/npm/all.zip"
	nodeIndex  = "/m/nodejs.org/dist/index.json"
	releaseURL = "https://github.com/renovatebot/osv-offline/releases/download/v1.2.3/osv-offline.zip"
	assetURL   = "https://release-assets.githubusercontent.com/github-production-release-asset/1/osv-offline.zip?sig=abc"
)

// it13Upstream answers for github.com (the OSV latest redirect chain),
// release-assets.githubusercontent.com, the OSV export bucket and nodejs.org.
func it13Upstream(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Host == "github.com" && r.URL.Path == "/renovatebot/osv-offline/releases/latest/download/osv-offline.zip":
		http.Redirect(w, r, releaseURL, http.StatusFound)
	case r.Host == "github.com" && r.URL.Path == "/renovatebot/osv-offline/releases/download/v1.2.3/osv-offline.zip":
		http.Redirect(w, r, assetURL, http.StatusFound)
	case r.Host == "release-assets.githubusercontent.com":
		_, _ = w.Write([]byte("OSV-OFFLINE-ZIP"))
	case r.Host == "osv-vulnerabilities.storage.googleapis.com" && r.URL.Path == "/npm/all.zip":
		_, _ = w.Write([]byte("NPM-ALL-ZIP"))
	case r.Host == "nodejs.org" && r.URL.Path == "/dist/index.json":
		_, _ = w.Write([]byte("[]"))
	default:
		http.NotFound(w, r)
	}
}

func expectResult(t *testing.T, name string, resp *http.Response, body string, result, wantBody string) {
	t.Helper()
	if resp.StatusCode != 200 || body != wantBody || resp.Header.Get(httpcache.HeaderDepot) != result {
		t.Errorf("%s: %d %q %s=%q, want 200 %q %s", name, resp.StatusCode, body, httpcache.HeaderDepot,
			resp.Header.Get(httpcache.HeaderDepot), wantBody, result)
	}
}

func stats(t *testing.T, r *replica) depotwire.Stats {
	t.Helper()
	code, body := r.admin(depotwire.PathStats, "Bearer "+token1, "")
	if code != 200 {
		t.Fatalf("stats: %d %s", code, body)
	}
	var st depotwire.Stats
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	return st
}

// TestIT13DepotHTTP is the depot-http half of IT-13 (FR-DEPOT-006,
// FR-DEPOT-011, Spec 6.6): two in-process replicas, each with its own
// cache; the OSV latest download with two redirects is stored under the
// original URL; the OSV export goes through port 8443; the purge of one URL
// and of one host on each replica; the stats and the metrics by host and
// result.
func TestIT13DepotHTTP(t *testing.T) {
	ca := newTestCA(t)
	up := newUpstream(t, ca, it13Upstream)
	a := startReplica(t, ca, up)
	b := startReplica(t, ca, up)
	for _, r := range []*replica{a, b} {
		r.waitReady(server.ListenerMirror, 200, "ready")
	}

	// OSV latest: two redirects (github.com, then release-assets), one body
	// under the original URL; the second request is a hit on the replica
	// that stored it, and a miss on the other replica.
	resp, body := a.get(osvLatest)
	expectResult(t, "OSV latest, replica a", resp, body, httpcache.ResultMiss, "OSV-OFFLINE-ZIP")
	if n := up.count.Load(); n != 3 {
		t.Errorf("upstream requests of the OSV latest chain: %d, want 3", n)
	}
	resp, body = a.get(osvLatest)
	expectResult(t, "OSV latest again, replica a", resp, body, httpcache.ResultHit, "OSV-OFFLINE-ZIP")
	resp, body = b.get(osvLatest)
	expectResult(t, "OSV latest, replica b", resp, body, httpcache.ResultMiss, "OSV-OFFLINE-ZIP")

	// The OSV export through 8443 (Spec 6.8: OSV_OFFLINE_DATABASE_URL).
	resp, body = a.get(osvExport)
	expectResult(t, "OSV export", resp, body, httpcache.ResultMiss, "NPM-ALL-ZIP")
	resp, body = a.get(osvExport)
	expectResult(t, "OSV export again", resp, body, httpcache.ResultHit, "NPM-ALL-ZIP")

	for _, r := range []*replica{a, b} {
		resp, body = r.get(nodeIndex)
		expectResult(t, "node index", resp, body, httpcache.ResultMiss, "[]")
		resp, body = r.get(nodeIndex)
		expectResult(t, "node index again", resp, body, httpcache.ResultHit, "[]")
	}

	// Stats of replica a before the purge.
	st := stats(t, a)
	if gh := st.Hosts["github.com"]; gh.Entries != 1 || gh.Bytes != int64(len("OSV-OFFLINE-ZIP")) || gh.Hit != 1 || gh.Miss != 1 {
		t.Errorf("stats github.com: %+v", gh)
	}
	if osv := st.Hosts["osv-vulnerabilities.storage.googleapis.com"]; osv.Entries != 1 || osv.Hit != 1 || osv.Miss != 1 {
		t.Errorf("stats OSV bucket: %+v", osv)
	}
	if st.Total.Entries != 3 || st.Total.Hit != 3 || st.Total.Miss != 3 || st.Total.Error != 0 {
		t.Errorf("stats total: %+v", st.Total)
	}

	// Metrics by host and result.
	for _, c := range []struct {
		host, result string
		want         float64
	}{
		{"github.com", httpcache.ResultMiss, 1}, {"github.com", httpcache.ResultHit, 1},
		{"osv-vulnerabilities.storage.googleapis.com", httpcache.ResultHit, 1},
		{"nodejs.org", httpcache.ResultMiss, 1}, {"nodejs.org", httpcache.ResultHit, 1},
	} {
		if got := a.metric("plumbline_depot_http_requests_total", map[string]string{"host": c.host, "result": c.result}); got != c.want {
			t.Errorf("requests_total{host=%s,result=%s}: %v, want %v", c.host, c.result, got, c.want)
		}
	}
	if got := a.metric("plumbline_depot_http_upstream_requests_total", map[string]string{"host": "github.com", "code": "302"}); got != 2 {
		t.Errorf("upstream_requests_total{github.com,302}: %v, want 2", got)
	}
	// The host label is the allowlist entry: the hop to the redirect
	// target counts under github.com.
	if got := a.metric("plumbline_depot_http_upstream_requests_total", map[string]string{"host": "github.com", "code": "200"}); got != 1 {
		t.Errorf("upstream_requests_total{github.com,200}: %v, want 1", got)
	}
	if got := a.metric("plumbline_depot_http_upstream_requests_total", map[string]string{"host": "release-assets.githubusercontent.com"}); got != -1 {
		t.Errorf("upstream_requests_total has the redirect target as host: %v", got)
	}

	// The purge of one URL on each replica (the api role fans it out to
	// each replica, Spec 6.6 "Admin API and deletion").
	for _, r := range []*replica{a, b} {
		code, out := r.admin(depotwire.PathPurge, "Bearer "+token2, `{"url":"https://nodejs.org/dist/index.json"}`)
		if code != 200 || out != `{"deleted":1}`+"\n" {
			t.Errorf("url purge: %d %q", code, out)
		}
		resp, body = r.get(nodeIndex)
		expectResult(t, "node index after the purge", resp, body, httpcache.ResultMiss, "[]")
	}
	// The purge of one host deletes the entry stored under the original
	// URL of the redirect chain.
	for _, r := range []*replica{a, b} {
		code, out := r.admin(depotwire.PathPurge, "Bearer "+token1, `{"host":"github.com"}`)
		if code != 200 || out != `{"deleted":1}`+"\n" {
			t.Errorf("host purge: %d %q", code, out)
		}
		if st := stats(t, r); st.Hosts["github.com"].Entries != 0 {
			t.Errorf("github.com entries after the host purge: %+v", st.Hosts["github.com"])
		}
		resp, body = r.get(osvLatest)
		expectResult(t, "OSV latest after the host purge", resp, body, httpcache.ResultMiss, "OSV-OFFLINE-ZIP")
	}
	if got := a.metric("plumbline_depot_http_purges_total", map[string]string{"scope": "url"}); got != 1 {
		t.Errorf("purges_total{url}: %v", got)
	}
	if got := a.metric("plumbline_depot_http_purges_total", map[string]string{"scope": "host"}); got != 1 {
		t.Errorf("purges_total{host}: %v", got)
	}
}
