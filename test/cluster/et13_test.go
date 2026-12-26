//go:build cluster

package cluster

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// Environment variables of the remediate tests ET-13, SP-11 and MT-11 (Spec
// 13.2, Spec 4.11). The jobs come from the scan of Spec 4.11.3: it enqueues a
// repository only for an advisory that OSV modified after the ecosystem
// watermark minus 24 h (Spec 4.11.3 step 3), so the owner picks a recently
// modified advisory or names the job of an earlier match (README.md).
const (
	envRemediateWait = "H3X_REMEDIATE_WAIT" // how long ET-13 and SP-11 wait for a remediate job of the repository (default 2h)
	envET13Repo      = "H3X_ET13_REPO"      // ET-13: sandbox repository with a dependency of a known HIGH advisory, <owner>/<repo>
	envET13Advisory  = "H3X_ET13_ADVISORY"  // ET-13: the advisory ID (optional): the job log must name it
	envET13Job       = "H3X_ET13_JOB"       // ET-13: a remediate job of the repository (optional): no wait for a new one
)

// Values of Spec 4.11.3 and Spec 4.6 (remediateReason: et13_parse_test.go).
const (
	remediatePriority    = 85
	remediateRequestedBy = "system:remediate-scan"
)

// remediateDetail is the part of GET /plumbline/v1/jobs/{jobId} (Spec 7.4
// "Job detail") that the remediate tests read.
type remediateDetail struct {
	JobID            string     `json:"jobId"`
	Repository       string     `json:"repository"`
	State            string     `json:"state"`
	Reason           string     `json:"reason"`
	Priority         int        `json:"priority"`
	RequestedBy      *string    `json:"requestedBy"`
	TriggerRef       *string    `json:"triggerRef"`
	PlumblineOutcome *string    `json:"plumblineOutcome"`
	AddedAt          time.Time  `json:"addedAt"`
	StartedAt        *time.Time `json:"startedAt"`
	CompletedAt      *time.Time `json:"completedAt"`
}

func (a api) remediateDetail(t *testing.T, jobID string) remediateDetail {
	t.Helper()
	status, body := a.call(t, http.MethodGet, "/plumbline/v1/jobs/"+jobID, nil)
	if status != http.StatusOK {
		t.Fatalf("job detail %s: %d %.300s", jobID, status, body)
	}
	var d remediateDetail
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatalf("job detail %s: %v", jobID, err)
	}
	return d
}

// repoJobs is GET /api/v1/repos/{orgRepo}/-/jobs (EE-133): the newest jobs of
// the repository, active jobs too, newest addedAt first.
func (a api) repoJobs(t *testing.T, repo string) []repoJob {
	t.Helper()
	status, body := a.call(t, http.MethodGet, "/api/v1/repos/"+repo+"/-/jobs?limit=50", nil)
	if status != http.StatusOK {
		t.Fatalf("jobs of %s: %d %.300s", repo, status, body)
	}
	var out []repoJob
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("jobs of %s: %v", repo, err)
	}
	return out
}

// remediateJob returns the remediate job of the repository: the job of the
// variable jobEnv if it is set, else the newest job with the reason
// remediate. With wait > 0 it waits for a job added after the start of the
// test; the scan runs at schedulers.remediate.cron and delays a job by
// random(0, spread) (Spec 4.11.3).
func remediateJob(t *testing.T, a api, repo, jobEnv string, wait time.Duration) string {
	t.Helper()
	if id := getenvDefault(jobEnv, ""); id != "" {
		return id
	}
	since := time.Time{}
	if wait > 0 {
		since = time.Now().Add(-time.Minute)
		t.Logf("waiting up to %s for a %s job of %s (set %s to name one)", wait, remediateReason, repo, jobEnv)
	}
	var id string
	err := waitFor(wait, 30*time.Second, func() (bool, error) {
		j, ok := newestJob(a.repoJobs(t, repo), remediateReason, true, since)
		id = j.JobID
		return ok, nil
	})
	if err != nil {
		t.Fatalf("no %s job of %s: %v", remediateReason, repo, err)
	}
	return id
}

// remediateWait is the wait of H3X_REMEDIATE_WAIT.
func remediateWait(t *testing.T) time.Duration {
	t.Helper()
	d, err := time.ParseDuration(getenvDefault(envRemediateWait, "2h"))
	if err != nil || d <= 0 {
		t.Fatalf("%s: %v", envRemediateWait, err)
	}
	return d
}

// waitRemediateEnd waits until the job is finished and checks the fields of
// Spec 4.11.3: reason remediate, priority 85, requested_by
// system:remediate-scan and a trigger_ref (the first matching advisory).
func waitRemediateEnd(t *testing.T, a api, jobID string, d time.Duration) remediateDetail {
	t.Helper()
	a.cancelAtEnd(t, jobID)
	var j remediateDetail
	if err := waitFor(d, 10*time.Second, func() (bool, error) {
		j = a.remediateDetail(t, jobID)
		return j.State == "finished", nil
	}); err != nil {
		t.Fatalf("job %s: state finished: %v (state %s)", jobID, err, j.State)
	}
	if j.Reason != remediateReason || j.Priority != remediatePriority {
		t.Errorf("job %s: reason %q priority %d, want %s and %d (Spec 4.6, Spec 4.11.3)", jobID, j.Reason, j.Priority, remediateReason, remediatePriority)
	}
	if j.RequestedBy == nil || *j.RequestedBy != remediateRequestedBy || j.TriggerRef == nil || *j.TriggerRef == "" {
		t.Errorf("job %s: requestedBy %v triggerRef %v, want %s and the advisory ID (Spec 4.11.3)", jobID, deref(j.RequestedBy), deref(j.TriggerRef), remediateRequestedBy)
	}
	t.Logf("job %s of %s: outcome %s, trigger %s", jobID, j.Repository, deref(j.PlumblineOutcome), deref(j.TriggerRef))
	return j
}

func deref(s *string) string {
	if s == nil {
		return "<null>"
	}
	return *s
}

// TestET13Remediate is ET-13 (Spec 13.2, FR-SUB-002, FR-SUB-003): the owner
// adds a dependency with a known advisory of severity HIGH to a sandbox
// repository. The scan of Spec 4.11.3 enqueues a remediate job with
// priority 85 (Spec 4.6, EE-220); the job runs with the remediate preset
// (Spec 4.11.4) and must open the fix pull request.
func TestET13Remediate(t *testing.T) {
	a := newAPI(t)
	repo := need(t, envET13Repo)[envET13Repo]
	wait := remediateWait(t)
	id := remediateJob(t, a, repo, envET13Job, wait)
	j := waitRemediateEnd(t, a, id, wait)
	if j.Repository != repo {
		t.Fatalf("job %s is of %s, not of %s", id, j.Repository, repo)
	}
	if deref(j.PlumblineOutcome) != "success" {
		t.Errorf("job %s: outcome %s, want success", id, deref(j.PlumblineOutcome))
	}
	r := parseRemediateLog(a.debugLog(t, id))
	t.Logf("advisories of the job: %v; pull requests created: %v", r.advisories(), r.PRs)
	if !r.OSVOn {
		t.Errorf("job %s: the log has no %q (Spec 4.11.4: force.osvVulnerabilityAlerts)", id, msgOSVOn)
	}
	if adv := getenvDefault(envET13Advisory, ""); adv != "" {
		found := false
		for _, f := range r.Findings {
			if f.Advisory == adv {
				found = true
				t.Logf("advisory %s: %s %s, fix %q", adv, f.Package, f.Version, f.Fix)
			}
		}
		if !found {
			t.Errorf("job %s: the log does not name the advisory %s", id, adv)
		}
	}
	if len(r.PRs) == 0 {
		t.Fatalf("job %s opened no pull request (no %q line)", id, msgPRCreated)
	}
	// At least one created pull request must be the vulnerability fix: the
	// branch topic and the title suffix of the CLI option
	// vulnerabilityAlerts. A remediate job is an ordinary run with the
	// remediate preset on top (Spec 4.11.4), so it may also open ordinary
	// update pull requests; those are only logged. With the advisory, the
	// title must name a package of its finding.
	adv := getenvDefault(envET13Advisory, "")
	var pkgs []string
	if adv != "" {
		pkgs = r.advisoryPackages(adv)
	}
	token := getenvDefault(envGitHubToken, "")
	if token == "" {
		// Without a token the debug log is the evidence: the branch of the
		// platform line and the title of the worker line of each "PR
		// created" (Spec 5.2.4: LOG_FILE_LEVEL=debug).
		n, err := logFixPR(r.PRs, pkgs)
		if err != nil {
			t.Fatalf("job %s (%s is absent, the job log is read): %v", id, envGitHubToken, err)
		}
		t.Logf("%s is absent: the fix pull request #%d is taken from the job log (its state is not read)", envGitHubToken, n)
		return
	}
	var prs []createdPR
	for _, n := range r.prNumbers() {
		status, body := githubAPI(t, token, http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, n), nil)
		if status != http.StatusOK {
			t.Errorf("pull request #%d: %d %.200s", n, status, body)
			continue
		}
		var pr struct {
			State   string `json:"state"`
			Title   string `json:"title"`
			HTMLURL string `json:"html_url"`
			Head    struct {
				Ref string `json:"ref"`
			} `json:"head"`
		}
		if err := json.Unmarshal(body, &pr); err != nil {
			t.Fatal(err)
		}
		t.Logf("pull request %s: %s (%s, branch %s)", pr.HTMLURL, pr.Title, pr.State, pr.Head.Ref)
		if pr.State != "open" {
			continue
		}
		prs = append(prs, createdPR{Number: n, Title: pr.Title, Ref: pr.Head.Ref})
	}
	if n, ok := fixPR(prs, pkgs); ok {
		t.Logf("the fix pull request is #%d", n)
	} else if len(pkgs) > 0 {
		t.Errorf("job %s opened no open vulnerability fix pull request (branch suffix -vulnerability, title with [SECURITY]) for %v of the advisory %s: %+v",
			id, pkgs, adv, prs)
	} else {
		t.Errorf("job %s opened no open vulnerability fix pull request (branch suffix -vulnerability, title with [SECURITY]): %+v", id, prs)
	}
}
