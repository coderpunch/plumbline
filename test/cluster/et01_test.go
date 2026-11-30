//go:build cluster

package cluster

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// pushConfigChange makes one commit on the default branch of the repository
// that changes only the trailing line break of the configuration file. The
// webhook then gives a job with the reason renovate-config-commit (Spec 4.5,
// row 17). The JSON content does not change.
func pushConfigChange(t *testing.T, token, repo, file string) {
	t.Helper()
	path := "/repos/" + repo + "/contents/" + file
	status, body := githubAPI(t, token, http.MethodGet, path, nil)
	if status != http.StatusOK {
		t.Fatalf("read %s of %s: %d", file, repo, status)
	}
	var cur struct {
		Content string `json:"content"`
		SHA     string `json:"sha"`
	}
	if err := json.Unmarshal(body, &cur); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(cur.Content, "\n", ""))
	if err != nil {
		t.Fatalf("content of %s: %v", file, err)
	}
	s := string(raw)
	if strings.HasSuffix(s, "\n") {
		s = strings.TrimSuffix(s, "\n")
	} else {
		s += "\n"
	}
	status, body = githubAPI(t, token, http.MethodPut, path, map[string]string{
		"message": "test: ET-01 push (Plumbline h3x test)",
		"content": base64.StdEncoding.EncodeToString([]byte(s)),
		"sha":     cur.SHA,
	})
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("push to %s: %d %.300s", repo, status, body)
	}
}

// pushJob waits for the job that the push gave: a job of the repository with
// a push reason in the job queue (GET /system/v1/jobs/queue, Spec 7.3.2).
func pushJob(t *testing.T, a api, repo string) string {
	t.Helper()
	var id string
	err := waitFor(5*time.Minute, 2*time.Second, func() (bool, error) {
		status, body := a.call(t, http.MethodGet, "/system/v1/jobs/queue", nil)
		if status != http.StatusOK {
			t.Fatalf("job queue: %d %s", status, body)
		}
		type queued struct {
			JobID      string `json:"jobId"`
			Repository string `json:"repository"`
			Reason     string `json:"reason"`
		}
		var q struct {
			Running []queued `json:"running"`
			Pending []queued `json:"pending"`
		}
		if err := json.Unmarshal(body, &q); err != nil {
			return false, err
		}
		for _, j := range append(q.Running, q.Pending...) {
			if j.Repository == repo && (j.Reason == "renovate-config-commit" || j.Reason == "main-commit") {
				id = j.JobID
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("no job of %s with a push reason in the job queue: %v", repo, err)
	}
	return id
}

// lokiLines returns the count of lines of the LogQL query since start.
func lokiLines(t *testing.T, base, query string, start time.Time) int {
	t.Helper()
	v := url.Values{
		"query": {query},
		"start": {strconv.FormatInt(start.UnixNano(), 10)},
		"end":   {strconv.FormatInt(time.Now().UnixNano(), 10)},
		"limit": {"100"},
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
	n := 0
	for _, r := range res.Data.Result {
		n += len(r.Values)
	}
	return n
}

// TestET01FirstRun pushes to a sandbox repository and follows the run
// (ET-01). The webhook must give a job (Spec 4.5). The job must run in a Kata
// VM (Spec 5.2.2) and end with the outcome success. Its uploads must arrive
// at the job API, so the wrapper completed the TLS handshake with the
// run-time CA in the Kata Pod (Spec 5.3, Spec 7.5). The repository must have
// an open pull request of the bot. With H3X_PROM_URL, the configuration
// check of the pool must be passed (Spec 5.16.7). With H3X_LOKI_URL, Loki
// must have the job stdout with the job ID in the JSON field logContext
// (Spec 10.6). The step with a configuration that is not valid is an owner
// procedure (README.md).
func TestET01FirstRun(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	repo := sandboxRepos(t, 1)[0]
	token := need(t, envGitHubToken)[envGitHubToken]
	file := getenvDefault(envPushFile, "renovate.json")

	start := time.Now().Add(-time.Minute)
	pushConfigChange(t, token, repo, file)
	id := pushJob(t, a, repo)
	a.cancelAtEnd(t, id)
	t.Logf("job %s of %s", id, repo)

	d := a.waitRunning(t, id, 15*time.Minute)
	pod := k.pod(t, jobNS, *d.PodName)
	if pod == nil {
		t.Fatalf("job %s: Pod %s does not exist in state running", id, *d.PodName)
	}
	k.checkKataPod(t, pod)

	if prom := getenvDefault(envPromURL, ""); prom != "" && d.Pool != nil {
		q := `plumbline_config_check_state{pool="` + *d.Pool + `",state="passed"}`
		r := promQuery(t, prom, q)
		if len(r) == 0 || r[0].Value != 1 {
			t.Errorf("%s: %v, want 1: the configuration check of pool %s did not pass", q, r, *d.Pool)
		}
	} else {
		t.Logf("configuration check: skipped (set %s)", envPromURL)
	}

	end := a.waitFinished(t, id, 60*time.Minute)
	if end.outcome() != "success" {
		t.Fatalf("job %s: outcome %q (flags %v), want success", id, end.outcome(), end.Flags)
	}
	if end.Result == nil || !end.Result.ReportPresent || !end.Result.DebugLogPresent {
		t.Errorf("job %s: result %+v: the report and the debug log must arrive at the job API", id, end.Result)
	}

	status, body := githubAPI(t, token, http.MethodGet, "/repos/"+repo+"/pulls?state=open&per_page=100", nil)
	if status != http.StatusOK {
		t.Fatalf("pull requests of %s: %d", repo, status)
	}
	var pulls []struct {
		Head struct {
			Ref string `json:"ref"`
		} `json:"head"`
		User struct {
			Type string `json:"type"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &pulls); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range pulls {
		found = found || (p.User.Type == "Bot" && strings.HasPrefix(p.Head.Ref, "renovate/"))
	}
	if !found {
		t.Errorf("%s has no open pull request of the bot with a branch renovate/*", repo)
	}

	if loki := getenvDefault(envLokiURL, ""); loki != "" {
		q := `{namespace="plumbline-jobs", app="plumbline-job"} | json | logContext="` + id + `"`
		if err := waitFor(3*time.Minute, 5*time.Second, func() (bool, error) {
			return lokiLines(t, loki, q, start) > 0, nil
		}); err != nil {
			t.Errorf("Loki has no line for %s: %v", q, err)
		}
	} else {
		t.Logf("Loki: skipped (set %s)", envLokiURL)
	}
}
