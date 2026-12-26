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
	envET13Advisory  = "H3X_ET13_ADVISORY"  // ET-13: the advisory ID (optional): the job log must have an OSV finding with a fix of it
	envET13Job       = "H3X_ET13_JOB"       // ET-13: a remediate job of the repository (optional): no wait for a new one
)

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
// variable jobEnv if it is set, else it reads the jobs of the repository and
// waits up to wait for a job with the reason remediate that runs after that
// read (newRemediateJob): a new entry, or a pending entry that the enqueue
// of the scan joined (Spec 3.3.2: it keeps its ID and its addedAt). The
// scan runs at schedulers.remediate.cron and delays a job by random(0,
// spread) (Spec 4.11.3).
func remediateJob(t *testing.T, a api, repo, jobEnv string, wait time.Duration) string {
	t.Helper()
	if id := getenvDefault(jobEnv, ""); id != "" {
		return id
	}
	before := jobSnapshot(a.repoJobs(t, repo))
	t.Logf("waiting up to %s for a %s job of %s (set %s to name one)", wait, remediateReason, repo, jobEnv)
	var id string
	err := waitFor(wait, 30*time.Second, func() (bool, error) {
		j, ok := newRemediateJob(before, a.repoJobs(t, repo))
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

// waitRemediateEnd waits until the job is finished and checks its fields
// with remediateFields: reason remediate and priority 85 (Spec 13.2 ET-13);
// requested_by and trigger_ref of Spec 4.11.3, or those of a pending entry
// that the scan joined (Spec 3.3.2), which are only logged.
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
	problems, notes := remediateFields(j)
	for _, p := range problems {
		t.Errorf("job %s: %s", jobID, p)
	}
	for _, n := range notes {
		t.Logf("job %s: %s", jobID, n)
	}
	t.Logf("job %s of %s: outcome %s, added at %s", jobID, j.Repository, deref(j.PlumblineOutcome), j.AddedAt.Format(time.RFC3339))
	return j
}

// TestET13Remediate is ET-13 (Spec 13.2, FR-SUB-002, FR-SUB-003): the owner
// adds a dependency with a known advisory of severity HIGH to a sandbox
// repository. The scan of Spec 4.11.3 enqueues a remediate job with
// priority 85 (Spec 4.6, EE-220); the job runs with the remediate preset
// (Spec 4.11.4) and must open the fix pull request. The fix must come from
// the OSV lookup of the job (FR-SUB-002: the CLI selects the fix version
// with osvVulnerabilityAlerts): the job log must have an OSV finding with a
// fix, and the fix pull request must name its package. The CLI also makes
// such pull requests from the GitHub (Dependabot) alerts of the repository
// in every job, so the alerts of the sandbox repository must be off
// (README.md): with H3X_GITHUB_TOKEN the test reads the setting before the
// wait, and package rules of GitHub alerts in the job log fail the test.
func TestET13Remediate(t *testing.T) {
	a := newAPI(t)
	repo := need(t, envET13Repo)[envET13Repo]
	token := getenvDefault(envGitHubToken, "")
	if token != "" {
		checkAlertsOff(t, token, repo)
	} else {
		t.Logf("%s is absent: the Dependabot alert setting of %s is not read; the job log shows the package rules of GitHub alerts (%q)", envGitHubToken, repo, msgAlertRules)
	}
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
	if r.AlertRules > 0 {
		t.Errorf("job %s: the log has %d package rules of the GitHub alerts of %s (%q): the CLI makes [SECURITY] pull requests from them too, "+
			"so a fix pull request does not show the OSV lookup; ET-13 needs the Dependabot alerts of the repository off (README.md)", id, r.AlertRules, repo, msgAlertRules)
	}
	adv := getenvDefault(envET13Advisory, "")
	for _, f := range r.Findings {
		if adv == "" || f.Advisory == adv {
			t.Logf("OSV finding %s: %s %s, fix %q, no fixed version %v", f.Advisory, f.Package, f.Version, f.Fix, f.NoFix)
		}
	}
	// The packages of the OSV findings with a fix (of H3X_ET13_ADVISORY
	// when it is set): the fix pull request must name one of them.
	pkgs, err := et13FixPackages(r, adv)
	if err != nil {
		t.Fatalf("job %s: %v", id, err)
	}
	if len(r.PRs) == 0 {
		t.Fatalf("job %s opened no pull request (no %q line); if an earlier job opened the fix pull request of %v, the remediate job only updates it: "+
			"ET-13 needs the Dependabot alerts of the repository off and no osvVulnerabilityAlerts: true in its configuration (README.md)", id, msgPRCreated, pkgs)
	}
	// At least one created pull request must be the vulnerability fix of
	// such a package: the branch topic and the title suffix of the CLI
	// option vulnerabilityAlerts. A remediate job is an ordinary run with
	// the remediate preset on top (Spec 4.11.4), so it may also open
	// ordinary update pull requests; those are only logged.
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
	} else {
		t.Errorf("job %s opened no open vulnerability fix pull request (branch suffix -vulnerability, title with [SECURITY]) for %v, the packages of its OSV findings with a fix: %+v",
			id, pkgs, prs)
	}
}

// checkAlertsOff reads the Dependabot alert setting of the repository with
// GET /repos/{owner}/{repo}/vulnerability-alerts before the wait (ET-13,
// README.md). The pinned CLI makes [SECURITY] pull requests with the branch
// suffix -vulnerability also from the GitHub alerts of the repository, in
// every job (msgAlertRules): such a pull request does not show the OSV
// lookup of the remediate job, and an earlier job can open the fix pull
// request first. So alerts that are on stop the test. A token without the
// permission Administration (read) gets 403: the test logs it and goes on,
// and the job log still shows the package rules of the alerts.
func checkAlertsOff(t *testing.T, token, repo string) {
	t.Helper()
	status, body := githubAPI(t, token, http.MethodGet, "/repos/"+repo+"/vulnerability-alerts", nil)
	state, err := alertsStateOf(status)
	switch {
	case err != nil:
		t.Fatalf("Dependabot alert setting of %s: %v %.200s", repo, err, body)
	case state == alertsOn:
		t.Fatalf("ET-13 needs the Dependabot alerts of %s off (README.md): the CLI makes [SECURITY] pull requests from them too, "+
			"so a fix pull request would not show the OSV lookup of the remediate job, and an earlier job could open it first", repo)
	case state == alertsUnknown:
		t.Logf("the token cannot read the Dependabot alert setting of %s (403: it needs Administration read); the job log shows the package rules of GitHub alerts", repo)
	default:
		t.Logf("the Dependabot alerts of %s are off (404); the job log is checked for package rules of GitHub alerts too", repo)
	}
}
