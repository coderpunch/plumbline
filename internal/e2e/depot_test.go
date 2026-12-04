package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/depot/httpcache"
	"github.com/coderpunch/plumbline/internal/depot/kvadmin"
	"github.com/coderpunch/plumbline/internal/jobpod"
)

// The OSV paths of IT-13 (Spec 6.6, Spec 6.8, SP-05).
const (
	osvLatestURL  = "https://github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"
	osvLatest     = "/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"
	osvExport     = "/m/osv-vulnerabilities.storage.googleapis.com/npm/all.zip"
	nodeIndex     = "/m/nodejs.org/dist/index.json"
	osvReleaseURL = "https://github.com/renovatebot/osv-offline/releases/download/v1.2.3/osv-offline.zip"
)

// it13Upstream answers the upstream requests of the replicas: the OSV
// latest URL redirects two times to the same host (github.com), then
// serves; the OSV export and the Node.js index serve at once.
func it13Upstream(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Host == "github.com" && r.URL.Path == "/renovatebot/osv-offline/releases/latest/download/osv-offline.zip":
		http.Redirect(w, r, "https://github.com/renovatebot/osv-offline/releases/download/latest/osv-offline.zip", http.StatusFound)
	case r.Host == "github.com" && r.URL.Path == "/renovatebot/osv-offline/releases/download/latest/osv-offline.zip":
		http.Redirect(w, r, osvReleaseURL, http.StatusFound)
	case r.Host == "github.com" && r.URL.Path == "/renovatebot/osv-offline/releases/download/v1.2.3/osv-offline.zip":
		_, _ = io.WriteString(w, "OSV-OFFLINE-ZIP")
	case r.Host == "osv-vulnerabilities.storage.googleapis.com" && r.URL.Path == "/npm/all.zip":
		_, _ = io.WriteString(w, "NPM-ALL-ZIP")
	case r.Host == "nodejs.org" && r.URL.Path == "/dist/index.json":
		_, _ = io.WriteString(w, "[]")
	default:
		http.NotFound(w, r)
	}
}

// apiCall sends one request of the extension API with the server API
// secret (system scope, Spec 8.4) or with auth, and returns the status and
// the body.
func apiCall(t *testing.T, api *running, method, path, body, auth string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+api.addr("api")+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

const systemAuth = "Bearer " + serverSecret

// TestDepotAdministration is the assembly of IT-13 (Spec 6.6, Spec 7.4,
// Spec 8.3, Spec 8.4; FR-DEPOT-011, FR-DEPOT-013, NFR-OBS-004): two
// depot-http replicas run as the role depot-http; plumbline-api reaches
// them under their Pod names through port 8445; the controller runs the
// task depot-kv-purge against a real depot-kv. It checks:
//   - the OSV latest URL with two redirects to the same host and one OSV
//     export file through port 8443 (SP-05);
//   - the stats over both replicas, the delete of one URL and of one host,
//     and the metrics of the replicas by host and result;
//   - POST /plumbline/v1/depot/kv/purge makes one controller task that
//     deletes only the keys of its prefix;
//   - the repository cache roll back deletes the newest generation and the
//     delete deletes all generations;
//   - each operation needs system; each of the four operations that change
//     state writes one audit row, the stats read none;
//   - a job of a pool with depot-kv gets its Valkey user and
//     RENOVATE_REDIS_URL, the user is gone after the job, and the counts of
//     the job (HTTP statistics) reach job_result and
//     plumbline_job_upstream_requests_total.
func TestDepotAdministration(t *testing.T) {
	t.Parallel()
	d := newDepotFleet(t, depotOptions{fleetOptions: fleetOptions{YAML: apiYAML}, HTTP: true, Upstream: it13Upstream})
	ctrl, api, hook := d.startDepot()
	d.waitPoolCheck()

	// Port 8443: the OSV latest URL through two redirects, stored under the
	// original URL; the OSV export file; the Node.js index on both replicas.
	for _, c := range []struct {
		rep        int
		path, body string
		result     string
	}{
		{0, osvLatest, "OSV-OFFLINE-ZIP", httpcache.ResultMiss},
		{0, osvLatest, "OSV-OFFLINE-ZIP", httpcache.ResultHit},
		{1, osvExport, "NPM-ALL-ZIP", httpcache.ResultMiss},
		{0, nodeIndex, "[]", httpcache.ResultMiss},
		{1, nodeIndex, "[]", httpcache.ResultMiss},
	} {
		code, body, result := d.get(c.rep, c.path)
		if code != 200 || body != c.body || result != c.result {
			t.Errorf("GET %s on replica %d: %d %q %s, want 200 %q %s", c.path, c.rep, code, body, result, c.body, c.result)
		}
	}
	for _, want := range []string{
		`plumbline_depot_http_requests_total{host="github.com",result="hit"} 1`,
		`plumbline_depot_http_requests_total{host="nodejs.org",result="miss"} 1`,
	} {
		if m := d.reps[0].metrics(t); !strings.Contains(m, want) {
			t.Errorf("metrics of depot-http-0 have no %s", want)
		}
	}
	if m := d.reps[1].metrics(t); !strings.Contains(m, `plumbline_depot_http_requests_total{host="osv-vulnerabilities.storage.googleapis.com",result="miss"} 1`) {
		t.Error("metrics of depot-http-1 have no miss of the OSV export host")
	}

	// Each operation needs system (Spec 8.4): without a credential 401, and
	// no audit row for an unauthenticated call.
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/plumbline/v1/depot/stats", ""},
		{"POST", "/plumbline/v1/depot/purge", `{"host":"nodejs.org"}`},
		{"POST", "/plumbline/v1/depot/kv/purge", `{"domain":"coderpunch"}`},
		{"POST", "/plumbline/v1/repos/coderpunch/app/-/repo-cache/rollback", ""},
		{"DELETE", "/plumbline/v1/repos/coderpunch/app/-/repo-cache", ""},
	} {
		if code, b := apiCall(t, api, c.method, c.path, c.body, ""); code != http.StatusUnauthorized {
			t.Errorf("%s %s without a credential: %d %s, want 401", c.method, c.path, code, b)
		}
	}

	// GET /plumbline/v1/depot/stats: the sum over both replicas.
	code, b := apiCall(t, api, "GET", "/plumbline/v1/depot/stats", "", systemAuth)
	var st struct {
		Total    depotwire.Stats           `json:"total"`
		Replicas []depotwire.ReplicaResult `json:"replicas"`
	}
	if err := json.Unmarshal(b, &st); err != nil || code != 200 {
		t.Fatalf("depot stats: %d %s %v", code, b, err)
	}
	if len(st.Replicas) != depotReplicas || st.Replicas[0].Replica != "depot-http-0" || st.Replicas[1].Replica != "depot-http-1" {
		t.Errorf("stats replicas %+v", st.Replicas)
	}
	if st.Total.Total.Entries != 4 || st.Total.Hosts["nodejs.org"].Entries != 2 || st.Total.Hosts["nodejs.org"].Miss != 2 ||
		st.Total.Hosts["github.com"].Hit != 1 {
		t.Errorf("stats total %+v", st.Total)
	}

	// POST /plumbline/v1/depot/purge: one URL (one replica holds it), then
	// one host (both replicas hold it).
	for _, c := range []struct {
		body    string
		deleted int64
	}{{`{"url":"` + osvLatestURL + `"}`, 1}, {`{"host":"nodejs.org"}`, 2}} {
		code, b := apiCall(t, api, "POST", "/plumbline/v1/depot/purge", c.body, systemAuth)
		var pr depotwire.PurgeResponse
		if err := json.Unmarshal(b, &pr); err != nil || code != 200 || pr.Deleted != c.deleted {
			t.Errorf("purge %s: %d %s, want 200 deleted %d", c.body, code, b, c.deleted)
		}
	}
	if code, _, result := d.get(0, osvLatest); code != 200 || result != httpcache.ResultMiss {
		t.Errorf("the purged OSV latest URL: %d %s, want a miss", code, result)
	}

	// POST /plumbline/v1/depot/kv/purge: one task; the controller deletes
	// the keys of plb:coderpunch: only.
	d.seedKeys("coderpunch", 1500)
	d.seedKeys("coderpunchx", 3)
	d.seedKeys("coderpunch.cs0123456789ab", 2)
	code, b = apiCall(t, api, "POST", "/plumbline/v1/depot/kv/purge", `{"domain":"coderpunch"}`, systemAuth)
	var task struct {
		TaskID string `json:"taskId"`
	}
	if err := json.Unmarshal(b, &task); err != nil || code != http.StatusAccepted || task.TaskID == "" {
		t.Fatalf("kv purge: %d %s", code, b)
	}
	eventually(t, 60*time.Second, "the task depot-kv-purge ends with success", func() bool {
		return d.count(`SELECT count(*) FROM plumbline.task_history WHERE id::text = $1 AND action = 'depot-kv-purge'
  AND result = 'success'`, task.TaskID) == 1
	})
	if n := d.keys("coderpunch"); n != 0 {
		t.Errorf("%d keys of plb:coderpunch: left after the purge", n)
	}
	if n := d.keys("coderpunchx"); n != 3 {
		t.Errorf("plb:coderpunchx: has %d keys, want 3", n)
	}
	if n := d.keys("coderpunch.cs0123456789ab"); n != 2 {
		t.Errorf("plb:coderpunch.cs0123456789ab: has %d keys, want 2", n)
	}
	if m := ctrl.metrics(t); !strings.Contains(m, `plumbline_tasks_total{action="depot-kv-purge",result="success",type="internal"} 1`) {
		t.Error("the controller did not count the task depot-kv-purge")
	}

	// A job of the default pool (depot.kv rw): the Valkey user exists while
	// the job runs and RENOVATE_REDIS_URL names it (Spec 6.3, Spec 6.8);
	// the user is gone after the job (Spec 6.3).
	hold := make(chan struct{})
	jobID, run := d.pushJob(hook, repoAppID, repoApp, "kv-job-1", script{Hold: hold})
	user := kvadmin.UserName(uuid.MustParse(jobID))
	if !strings.Contains(run.Secret.Env, "RENOVATE_REDIS_URL=rediss://"+user+":") {
		t.Errorf("the job env has no RENOVATE_REDIS_URL of %s", user)
	}
	if !slices.Contains(d.users(), user) {
		t.Errorf("the Valkey user %s does not exist while the job runs", user)
	}
	close(hold)
	h := d.historyOf(jobID, 90*time.Second)
	if h.Outcome != "success" {
		t.Errorf("job outcome %s", h.Outcome)
	}
	eventually(t, 30*time.Second, "the delete of the Valkey user", func() bool { return !slices.Contains(d.users(), user) })
	// The counts of the job (Spec 6.10, Spec 7.6): HTTP statistics of the
	// debug log.
	var hosts []byte
	if err := d.admin.QueryRow(context.Background(), `SELECT http_requests::text FROM plumbline.job_result WHERE job_id = $1`,
		jobID).Scan(&hosts); err != nil || !bytes.Contains(hosts, []byte(`"api.github.com": 12`)) {
		t.Errorf("job_result.http_requests %s %v", hosts, err)
	}
	if m := api.metrics(t); !strings.Contains(m, `plumbline_job_upstream_requests_total{host="api.github.com"} 12`) {
		t.Error("plumbline-api did not count the HTTP statistics of the job")
	}

	// The repository cache: the job stored generation 1; a second
	// generation, then the roll back deletes the newest and the delete
	// deletes all (Spec 3.8.4, Spec 7.4).
	repoID := d.count(`SELECT id FROM plumbline.repo WHERE full_name = $1`, repoApp)
	d.exec(`INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
SELECT repo_id, generation + 1, data, raw_size_bytes, size_bytes, sha256, gen_random_uuid() FROM plumbline.repo_cache
 WHERE repo_id = $1 ORDER BY generation DESC LIMIT 1`, repoID)
	gens := func() string {
		return d.scalar(`SELECT coalesce(string_agg(generation::text, ',' ORDER BY generation), '') FROM plumbline.repo_cache WHERE repo_id = $1`,
			repoID).(string)
	}
	if g := gens(); g != "1,2" {
		t.Fatalf("generations before the roll back: %q", g)
	}
	if code, b := apiCall(t, api, "POST", "/plumbline/v1/repos/coderpunch/app/-/repo-cache/rollback", "", systemAuth); code != 200 {
		t.Errorf("roll back: %d %s", code, b)
	}
	if g := gens(); g != "1" {
		t.Errorf("generations after the roll back: %q, want 1", g)
	}
	if code, b := apiCall(t, api, "DELETE", "/plumbline/v1/repos/coderpunch/app/-/repo-cache", "", systemAuth); code != 200 {
		t.Errorf("delete: %d %s", code, b)
	}
	if g := gens(); g != "" {
		t.Errorf("generations after the delete: %q, want none", g)
	}

	// Spec 8.3: one row for each of the four operations that change state
	// and each call; the stats read writes none.
	for action, want := range map[string]int{"depot.purge": 2, "depot.kv-purge": 1, "repo-cache.rollback": 1, "repo-cache.delete": 1} {
		if n := d.count(`SELECT count(*) FROM plumbline.audit_log WHERE action = $1 AND result = 'ok'`, action); n != want {
			t.Errorf("audit rows %s: %d, want %d", action, n, want)
		}
	}
	if n := d.count(`SELECT count(*) FROM plumbline.audit_log WHERE action LIKE 'depot.stats%'`); n != 0 {
		t.Errorf("the stats read wrote %d audit rows", n)
	}
	// The job Secret is gone with the job (Spec 5.2.5).
	if _, err := d.kube.CoreV1().Secrets(jobpod.Namespace).Get(context.Background(), jobpod.JobName(jobID), metav1.GetOptions{}); err == nil {
		t.Error("the job Secret is still there")
	}
}
