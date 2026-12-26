//go:build cluster

package cluster

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// mt11PageSize is the limit of each getRepoJobs page that MT-11 reads; the
// walk follows the cursor to the end of the list (Spec 7.2).
const mt11PageSize = 1000

// TestMT11Coverage is MT-11 (Spec 13.2, FR-SUB-002): one sandbox repository
// for each manager of EE-215 has a dependency with an advisory, also a
// transitive one. For each repository the test reads the newest finished
// remediate job (or the named one), and records the advisories, the fixes
// that the CLI makes, the advisories without a fixed version, the fix pull
// requests and the other pull requests it opened. It writes the table of
// docs/milestones/M5.md Section 7.3 to H3X_MT11_RECORD and logs it. MT-11
// is a measurement: the test fails only if a value is absent (a manager
// without a repository or without a finished remediate job).
func TestMT11Coverage(t *testing.T) {
	a := newAPI(t)
	targets, err := parseMT11Repos(need(t, envMT11Repos)[envMT11Repos])
	if err != nil {
		t.Fatalf("%s: %v", envMT11Repos, err)
	}
	var rows []mt11Row
	for _, m := range mt11Managers {
		tg, ok := targets[m.key]
		if !ok {
			rows = append(rows, mt11Row{Manager: m.name, Missing: "no repository in " + envMT11Repos})
			continue
		}
		row := mt11Row{Manager: m.name, Repo: tg.repo, Job: tg.job}
		if row.Job == "" {
			j, skipped, ok := newestFinishedJob(a.repoJobPages(t, tg.repo), remediateReason)
			for _, s := range skipped {
				t.Logf("MT-11 %s: the newer %s job %s of %s is %s; the record takes the newest finished one (run again after its end to record it)",
					m.name, remediateReason, s.JobID, tg.repo, s.Status)
			}
			if !ok {
				row.Missing = "no finished remediate job"
				rows = append(rows, row)
				continue
			}
			row.Job = j.JobID
		}
		d := a.remediateDetail(t, row.Job)
		switch {
		case d.Repository != tg.repo:
			row.Missing = "the job is of " + d.Repository
		case d.Reason != remediateReason:
			row.Missing = "the job has the reason " + d.Reason
		case d.State != "finished":
			row.Missing = "the job is in state " + d.State
		default:
			row.Outcome = deref(d.PlumblineOutcome)
			row.Log = parseRemediateLog(a.debugLog(t, row.Job))
		}
		rows = append(rows, row)
	}
	table := mt11Table(func(r string) string { return "https://github.com/" + r }, rows)
	path := getenvDefault(envMT11Record, filepath.Join(os.TempDir(), "plumbline-mt11-record.md"))
	if err := os.WriteFile(path, []byte("### 7.3 MT-11 record\n\n"+table), 0o644); err != nil {
		t.Fatalf("record file: %v", err)
	}
	t.Logf("MT-11 record (written to %s):\n%s", path, table)
	for _, r := range rows {
		if r.Missing != "" {
			t.Errorf("MT-11 %s: %s", r.Manager, r.Missing)
		}
	}
}

// repoJobPages returns the pages of GET /api/v1/repos/{orgRepo}/-/jobs
// (EE-133, Spec 7.3.4) for newestFinishedJob: each call reads the next page
// of mt11PageSize jobs with the cursor of the header x-next-cursor of the
// page before (Spec 7.2) and tells whether another page follows.
func (a api) repoJobPages(t *testing.T, repo string) func() ([]repoJob, bool) {
	cursor := ""
	return func() ([]repoJob, bool) {
		t.Helper()
		q := url.Values{"limit": {strconv.Itoa(mt11PageSize)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		status, body, next := a.getPage(t, "/api/v1/repos/"+repo+"/-/jobs?"+q.Encode())
		if status != http.StatusOK {
			t.Fatalf("jobs of %s: %d %.300s", repo, status, body)
		}
		var out []repoJob
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("jobs of %s: %v", repo, err)
		}
		cursor = next
		return out, next != ""
	}
}

// getPage is a GET of plumbline-api that also returns the header
// x-next-cursor of a paged answer (Spec 7.2). The API key is never part of
// an error message.
func (a api) getPage(t *testing.T, path string) (int, []byte, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, a.base+path, nil)
	if err != nil {
		t.Fatalf("plumbline-api: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("plumbline-api: GET %s: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		t.Fatalf("plumbline-api: GET %s: %v", path, err)
	}
	return resp.StatusCode, b, resp.Header.Get("x-next-cursor")
}
