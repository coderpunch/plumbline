//go:build cluster

package cluster

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Environment variables of SP-11 (Spec 13.2).
const (
	envSP11Repo = "H3X_SP11_REPO" // sandbox repository with osvVulnerabilityAlerts: false and a dependency with an advisory, <owner>/<repo>
	envSP11Job  = "H3X_SP11_JOB"  // a remediate job of the repository (optional): no wait for a new one
	envSP11File = "H3X_SP11_FILE" // the repository configuration file (default renovate.json); read with H3X_GITHUB_TOKEN
)

// sp11JobWait is the wait for the end of a contrast job, as for the jobs of
// the other h3x tests.
const sp11JobWait = 60 * time.Minute

// TestSP11ForceOSV is SP-11 (Spec 13.2, FR-SUB-003): the CLI option force
// is global-only and overrides the repository configuration (Spec 4.11.4),
// so a remediate job of a repository with osvVulnerabilityAlerts: false
// must give OSV alerts. The job log must have the OSV lookup of the CLI and
// at least one advisory. The contrast check (sp11Contrast) then shows that
// the value false is in effect outside remediate: a job of the repository
// with another reason (the newest one, else a new job) must reach the
// update lookup without the OSV lookup. A preset that the configuration
// extends or an inherited configuration can set true, which no file check
// sees, so the test fails when it cannot produce such a job.
func TestSP11ForceOSV(t *testing.T) {
	a := newAPI(t)
	repo := need(t, envSP11Repo)[envSP11Repo]
	if token := getenvDefault(envGitHubToken, ""); token != "" {
		sp11CheckRepoConfig(t, token, repo, getenvDefault(envSP11File, "renovate.json"))
	} else {
		t.Logf("%s is absent: the configuration file of %s is not read; the contrast job shows the value", envGitHubToken, repo)
	}
	wait := remediateWait(t)
	id := remediateJob(t, a, repo, envSP11Job, wait)
	j := waitRemediateEnd(t, a, id, wait)
	if j.Repository != repo {
		t.Fatalf("job %s is of %s, not of %s", id, j.Repository, repo)
	}
	r := parseRemediateLog(a.debugLog(t, id))
	if !r.OSVOn {
		t.Errorf("SP-11: the remediate job %s has no OSV lookup (%q): force.osvVulnerabilityAlerts did not override the repository value", id, msgOSVOn)
	}
	if len(r.Findings) == 0 {
		t.Errorf("SP-11: the remediate job %s gives no OSV alert", id)
	}
	for _, f := range r.Findings {
		t.Logf("alert %s: %s %s, fix %q, no fix %v", f.Advisory, f.Package, f.Version, f.Fix, f.NoFix)
	}

	c, err := sp11Contrast(contrastAPI{
		jobs: func() []repoJob { return a.repoJobs(t, repo) },
		wait: func(id string) { a.waitFinished(t, id, sp11JobWait) },
		log:  func(id string) ([]map[string]any, bool) { return a.jobLog(t, id) },
		enqueue: func() string {
			id := a.enqueue(t, repo)
			a.cancelAtEnd(t, id)
			t.Logf("contrast job %s of %s", id, repo)
			return id
		},
		reason: func(id string) string { return a.remediateDetail(t, id).Reason },
		logf:   t.Logf,
	})
	if err != nil {
		t.Fatalf("SP-11 contrast: %v", err)
	}
	t.Logf("contrast job %s (%s, enqueued by the test: %v): the update lookup ran without the OSV lookup, so osvVulnerabilityAlerts is false outside %s",
		c.JobID, c.Reason, c.Enqueued, remediateReason)
}

// jobLog is GET /system/v1/jobs/logs/{jobId} (Spec 7.3.4): the debug log as
// JSON Lines, or false if the job has no log (404).
func (a api) jobLog(t *testing.T, jobID string) ([]map[string]any, bool) {
	t.Helper()
	status, body := a.call(t, http.MethodGet, "/system/v1/jobs/logs/"+jobID, nil)
	switch status {
	case http.StatusOK:
		return jsonLines(body), true
	case http.StatusNotFound:
		return nil, false
	}
	t.Fatalf("log of job %s: %d %.300s", jobID, status, body)
	return nil, false
}

// sp11CheckRepoConfig reads the configuration file of the repository with
// the GitHub API and refuses osvVulnerabilityAlerts with a value other than
// false. It is an early check only: a file in JSON5 that the JSON decoder
// refuses is only logged, and a file without the key passes. The contrast
// check of TestSP11ForceOSV shows the effective value.
func sp11CheckRepoConfig(t *testing.T, token, repo, file string) {
	t.Helper()
	status, body := githubAPI(t, token, http.MethodGet, "/repos/"+repo+"/contents/"+url.PathEscape(file), nil)
	if status != http.StatusOK {
		t.Fatalf("configuration %s of %s: %d %.200s", file, repo, status, body)
	}
	var c struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(body, &c); err != nil || c.Encoding != "base64" {
		t.Fatalf("configuration %s of %s: %v (encoding %q)", file, repo, err, c.Encoding)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(c.Content, "\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Logf("configuration %s of %s is not plain JSON (%v): not checked; the contrast job shows the value", file, repo, err)
		return
	}
	// The CLI default is false (Spec 4.11.1); a preset that the file
	// extends or an inherited configuration can still set true, which the
	// contrast check finds.
	if v, ok := cfg["osvVulnerabilityAlerts"]; ok && v != false {
		t.Fatalf("SP-11 needs osvVulnerabilityAlerts: false in %s of %s, found %v", file, repo, v)
	}
}

// jsonLines decodes a JSON Lines body; a line that is not a JSON object is
// skipped, as in debugLog.
func jsonLines(body []byte) []map[string]any {
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}
