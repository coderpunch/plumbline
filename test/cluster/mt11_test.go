//go:build cluster

package cluster

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMT11Coverage is MT-11 (Spec 13.2, FR-SUB-002): one sandbox repository
// for each manager of EE-215 has a dependency with an advisory, also a
// transitive one. For each repository the test reads the newest remediate
// job (or the named one), and records the advisories, the fixes that the
// CLI makes, the advisories without a fixed version and the pull requests
// it opened. It writes the table of docs/milestones/M5.md Section 7.3 to
// H3X_MT11_RECORD and logs it. MT-11 is a measurement: the test fails only
// if a value is absent (a manager without a repository or without a
// finished remediate job).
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
			j, ok := newestJob(a.repoJobs(t, tg.repo), remediateReason, true, time.Time{})
			if !ok {
				row.Missing = "no remediate job"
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
