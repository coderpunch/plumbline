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

// TestSP11ForceOSV is SP-11 (Spec 13.2, FR-SUB-003): the CLI option force
// is global-only and overrides the repository configuration (Spec 4.11.4),
// so a remediate job of a repository with osvVulnerabilityAlerts: false
// must give OSV alerts. The job log must have the OSV lookup of the CLI and
// at least one advisory. The newest job of another reason, if the
// repository has one with a log, must not have the OSV lookup: it shows
// that the repository value false is in effect outside remediate.
func TestSP11ForceOSV(t *testing.T) {
	a := newAPI(t)
	repo := need(t, envSP11Repo)[envSP11Repo]
	if token := getenvDefault(envGitHubToken, ""); token != "" {
		sp11CheckRepoConfig(t, token, repo, getenvDefault(envSP11File, "renovate.json"))
	} else {
		t.Logf("%s is absent: the owner confirms osvVulnerabilityAlerts: false in %s (README.md)", envGitHubToken, repo)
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

	other, ok := newestJob(a.repoJobs(t, repo), remediateReason, false, time.Time{})
	if !ok || other.Status == "pending" || other.Status == "running" {
		t.Logf("no finished job of another reason: the contrast check is skipped")
		return
	}
	status, body := a.call(t, http.MethodGet, "/system/v1/jobs/logs/"+other.JobID, nil)
	if status != http.StatusOK {
		t.Logf("job %s (%s) has no log (%d): the contrast check is skipped", other.JobID, other.Reason, status)
		return
	}
	if parseRemediateLog(jsonLines(body)).OSVOn {
		t.Errorf("job %s with reason %s has the OSV lookup: the repository does not set osvVulnerabilityAlerts: false", other.JobID, other.Reason)
	}
}

// sp11CheckRepoConfig reads the configuration file of the repository with
// the GitHub API and checks osvVulnerabilityAlerts: false. A file in JSON5
// that the JSON decoder refuses is only logged.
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
		t.Logf("configuration %s of %s is not plain JSON (%v): the owner confirms osvVulnerabilityAlerts: false", file, repo, err)
		return
	}
	// The CLI default is false (Spec 4.11.1); a preset that the file
	// extends can still set true, which the contrast check finds.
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
