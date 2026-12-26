package cluster

// The parser of H3X_MT11_REPOS and the record table of MT-11 (mt11_test.go)
// with their tests on fixed data. This file has no build tag, so they are
// tested in each `go test ./...` without h3xinfra (as et10_parse_test.go,
// M4 Q-96).

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Environment variables of MT-11 (Spec 13.2).
const (
	// envMT11Repos names one sandbox repository for each manager of
	// EE-215 as manager=<owner>/<repo>, comma-separated, with the manager
	// keys of mt11Managers. A value manager=<owner>/<repo>@<jobId> names
	// the remediate job; without it the test takes the newest remediate
	// job of the repository.
	envMT11Repos = "H3X_MT11_REPOS"
	// envMT11Record is the file that the test writes the record table to
	// (default plumbline-mt11-record.md in the temporary directory).
	envMT11Record = "H3X_MT11_RECORD"
)

// mt11Managers are the managers of EE-215 in the order of the MT-11 record
// table of docs/milestones/M5.md (Section 7.3).
var mt11Managers = []struct{ key, name string }{
	{"maven", "Maven"}, {"gradle", "Gradle"}, {"gomod", "Go Modules"}, {"npm", "npm"}, {"yarn", "Yarn"},
	{"nuget", "NuGet"}, {"pip", "pip"}, {"pipenv", "pipenv"}, {"poetry", "poetry"}, {"setuptools", "setuptools"},
	{"composer", "Composer"},
}

type mt11Target struct {
	repo, job string
}

// parseMT11Repos reads H3X_MT11_REPOS. An unknown manager key or a value
// without <owner>/<repo> is an error.
func parseMT11Repos(v string) (map[string]mt11Target, error) {
	known := map[string]bool{}
	for _, m := range mt11Managers {
		known[m.key] = true
	}
	out := map[string]mt11Target{}
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, val, ok := strings.Cut(part, "=")
		k = strings.ToLower(strings.TrimSpace(k))
		if !ok || !known[k] {
			return nil, fmt.Errorf("%q: want manager=<owner>/<repo>[@<jobId>] with a manager of %v", part, mt11Keys())
		}
		repo, job, _ := strings.Cut(strings.TrimSpace(val), "@")
		if o, r, ok := strings.Cut(repo, "/"); !ok || o == "" || r == "" || strings.Contains(r, "/") {
			return nil, fmt.Errorf("%q: the repository is not <owner>/<repo>", part)
		}
		if _, dup := out[k]; dup {
			return nil, fmt.Errorf("manager %s is named twice", k)
		}
		out[k] = mt11Target{repo: repo, job: job}
	}
	return out, nil
}

func mt11Keys() []string {
	var out []string
	for _, m := range mt11Managers {
		out = append(out, m.key)
	}
	return out
}

// newestFinishedJob is the job of an MT-11 row without @<jobId>: the newest
// finished job with the reason in the pages of getRepoJobs (Spec 7.3.4,
// newest addedAt first) that next returns; next gives one page and whether
// another page follows (Spec 7.2 cursor). The walk stops at the first
// finished job with the reason or after the last page. It also returns the
// newer jobs with the reason that are still active: the scan delays a
// remediate job by random(0, spread) (Spec 4.11.3), and such a job has no
// values yet. newestJob, which ET-13 and SP-11 use to wait for an active
// job, stays as it is.
func newestFinishedJob(next func() ([]repoJob, bool), reason string) (job repoJob, skipped []repoJob, ok bool) {
	for {
		page, more := next()
		for _, j := range page {
			if j.Reason != reason {
				continue
			}
			if j.finished() {
				return j, skipped, true
			}
			skipped = append(skipped, j)
		}
		if !more {
			return repoJob{}, skipped, false
		}
	}
}

// mt11Row is one row of the MT-11 record table.
type mt11Row struct {
	Manager, Repo, Job, Outcome string
	Log                         remediateLog
	Missing                     string // why the row has no value
}

// splitPRs sorts the pull requests of a job for the record. fix holds the
// vulnerability fixes of the CLI (isFixPR) whose title names a package of
// fixPkgs, the packages of the OSV findings with a fix of the job
// (namesPackage). alert holds the other vulnerability fixes: the CLI makes
// them also from the GitHub (Dependabot) alerts of the repository
// (msgAlertRules), in every job, so they do not show the OSV lookup of the
// remediate job. other holds the pull requests with a branch and a title
// that are not fixes, the ordinary updates of the run (Spec 4.11.4: the
// remediate preset is the top layer of an ordinary run). unclassified holds
// the pull requests that the log cannot classify, because one of their two
// "PR created" lines is missing (no branch or no title).
func splitPRs(prs []createdPR, fixPkgs []string) (fix, alert, other, unclassified []createdPR) {
	for _, p := range prs {
		switch {
		case isFixPR(p) && slices.ContainsFunc(fixPkgs, func(pkg string) bool { return namesPackage(p.Title, pkg) }):
			fix = append(fix, p)
		case isFixPR(p):
			alert = append(alert, p)
		case p.Ref == "" || p.Title == "":
			unclassified = append(unclassified, p)
		default:
			other = append(other, p)
		}
	}
	return fix, alert, other, unclassified
}

// result is the Result column: the fixes that the CLI makes, the
// advisories without a fix, the vulnerability pull requests without an OSV
// fix finding, the pull requests that are not fixes (link renders one pull
// request), the package rules of GitHub alerts and the outcome.
func (r mt11Row) result(link func(int) string) string {
	if r.Missing != "" {
		return "not measured: " + r.Missing
	}
	var fixes, noFix []string
	for _, f := range r.Log.Findings {
		switch {
		case f.Fix != "":
			fixes = append(fixes, fmt.Sprintf("%s %s -> %s", f.Package, f.Version, f.Fix))
		case f.NoFix:
			noFix = append(noFix, fmt.Sprintf("%s %s", f.Package, f.Version))
		}
	}
	var parts []string
	if len(r.Log.Findings) == 0 {
		parts = append(parts, "no OSV alert")
	}
	if len(fixes) > 0 {
		parts = append(parts, "fix: "+strings.Join(fixes, "; "))
	}
	if len(noFix) > 0 {
		parts = append(parts, "no fixed version: "+strings.Join(noFix, "; "))
	}
	_, alert, other, unclassified := splitPRs(r.Log.PRs, r.Log.fixedPackages(""))
	if len(alert) > 0 {
		parts = append(parts, "vulnerability pull requests without an OSV fix finding (the CLI makes them from the GitHub alerts of the repository): "+prLinks(alert, link))
	}
	if len(other) > 0 {
		parts = append(parts, "other pull requests: "+prLinks(other, link))
	}
	if len(unclassified) > 0 {
		parts = append(parts, fmt.Sprintf("unclassified pull requests (a %q line without the branch or the title): %s", msgPRCreated, prLinks(unclassified, link)))
	}
	if r.Log.AlertRules > 0 {
		parts = append(parts, fmt.Sprintf("package rules of GitHub alerts: %d", r.Log.AlertRules))
	}
	parts = append(parts, "outcome "+r.Outcome)
	return strings.Join(parts, "; ")
}

// prLinks renders pull requests with link, comma-separated.
func prLinks(prs []createdPR, link func(int) string) string {
	out := make([]string, 0, len(prs))
	for _, p := range prs {
		out = append(out, link(p.Number))
	}
	return strings.Join(out, ", ")
}

// mt11Table renders the rows as the table of docs/milestones/M5.md Section
// 7.3. The column "Fix pull request" has only the vulnerability fixes of
// the CLI for a package of an OSV finding with a fix of the job
// (splitPRs); the Result cell lists the other pull requests of the job. The
// owner adds the transitive or direct judgment of each fix from the pull
// requests.
func mt11Table(repoURL func(string) string, rows []mt11Row) string {
	var b strings.Builder
	b.WriteString("| Manager | Advisory | `remediate` job | Fix pull request | Result |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")
	for _, r := range rows {
		link := func(n int) string { return fmt.Sprintf("[#%d](%s/pull/%d)", n, repoURL(r.Repo), n) }
		adv := strings.Join(r.Log.advisories(), ", ")
		fix, _, _, _ := splitPRs(r.Log.PRs, r.Log.fixedPackages(""))
		job := r.Job
		if r.Repo != "" {
			job = strings.TrimSpace(r.Repo + " " + r.Job)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", r.Manager, cell(adv), cell(job), cell(prLinks(fix, link)), cell(r.result(link)))
	}
	return b.String()
}

// cell keeps a value inside one Markdown table cell.
func cell(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "|", `\|`), "\n", " ")
	if s == "" {
		return "-"
	}
	return s
}

// TestMT11RecordTable checks the parser of H3X_MT11_REPOS and the record
// table on fixed data. It needs no h3xinfra.
func TestMT11RecordTable(t *testing.T) {
	got, err := parseMT11Repos(" npm=o/web , GoMod=o/svc@0b8e4e7a-0000-4000-8000-000000000001,")
	if err != nil || len(got) != 2 || got["npm"] != (mt11Target{repo: "o/web"}) ||
		got["gomod"] != (mt11Target{repo: "o/svc", job: "0b8e4e7a-0000-4000-8000-000000000001"}) {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"cargo=o/r", "npm", "npm=o", "npm=o/r/x", "npm=o/a,npm=o/b"} {
		if _, err := parseMT11Repos(bad); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
	// Spec 13.2 MT-11 ("Record which fixes the CLI makes"): the column "Fix
	// pull request" has only the vulnerability fixes of the CLI (isFixPR).
	// A remediate job is an ordinary run with the preset on top (Spec
	// 4.11.4), so its other pull requests are ordinary updates; they stay
	// visible in the Result cell, as do the pull requests that the log
	// cannot classify (a "PR created" line without the branch or the title).
	rows := []mt11Row{
		{Manager: "npm", Repo: "o/web", Job: "j1", Outcome: "success", Log: remediateLog{
			Findings: []vulnFinding{{Advisory: "GHSA-1", Package: "lodash", Version: "4.17.15", Fix: "4.17.21"},
				{Advisory: "GHSA-2", Package: "a|b", Version: "1.0.0", NoFix: true}},
			PRs: []createdPR{{Number: 7}}}},
		{Manager: "Maven", Missing: "no repository in " + envMT11Repos},
		{Manager: "Yarn", Repo: "o/yarn", Job: "j2", Outcome: "success", Log: remediateLog{
			Findings: []vulnFinding{{Advisory: "GHSA-3", Package: "lodash", Version: "4.17.15", Fix: "4.17.21"}},
			PRs: []createdPR{
				{Number: 7, Title: "Update dependency foo to v2", Ref: "renovate/foo-2.x"},
				{Number: 8, Title: "Update dependency lodash to v4.17.21 [SECURITY]", Ref: "renovate/npm-lodash-vulnerability"},
			}}},
		{Manager: "pip", Repo: "o/py", Job: "j3", Outcome: "success", Log: remediateLog{
			Findings: []vulnFinding{{Advisory: "GHSA-4", Package: "django", Version: "3.2.0", NoFix: true}},
			PRs:      []createdPR{{Number: 3, Title: "Update dependency foo to v2", Ref: "renovate/foo-2.x"}}}},
		// The CLI also makes vulnerability pull requests from the GitHub
		// (Dependabot) alerts of the repository: the column credits only a
		// pull request of a package with an OSV fix finding of the job.
		{Manager: "Composer", Repo: "o/php", Job: "j4", Outcome: "success", Log: remediateLog{
			Findings:   []vulnFinding{{Advisory: "GHSA-5", Package: "guzzlehttp/guzzle", Version: "7.4.0", Fix: ">= 7.4.5"}},
			AlertRules: 1,
			PRs: []createdPR{
				{Number: 5, Title: "Update dependency guzzlehttp/guzzle to v7.4.5 [SECURITY]", Ref: "renovate/packagist-guzzlehttp-guzzle-vulnerability"},
				{Number: 6, Title: "Update dependency symfony/http-kernel to v5.4.20 [SECURITY]", Ref: "renovate/packagist-symfony-http-kernel-vulnerability"},
			}}},
	}
	table := mt11Table(func(r string) string { return "https://github.com/" + r }, rows)
	want := "| Manager | Advisory | `remediate` job | Fix pull request | Result |\n" +
		"| --- | --- | --- | --- | --- |\n" +
		"| npm | GHSA-1, GHSA-2 | o/web j1 | - | fix: lodash 4.17.15 -> 4.17.21; no fixed version: a\\|b 1.0.0; " +
		"unclassified pull requests (a \"PR created\" line without the branch or the title): [#7](https://github.com/o/web/pull/7); outcome success |\n" +
		"| Maven | - | - | - | not measured: no repository in H3X_MT11_REPOS |\n" +
		"| Yarn | GHSA-3 | o/yarn j2 | [#8](https://github.com/o/yarn/pull/8) | fix: lodash 4.17.15 -> 4.17.21; " +
		"other pull requests: [#7](https://github.com/o/yarn/pull/7); outcome success |\n" +
		"| pip | GHSA-4 | o/py j3 | - | no fixed version: django 3.2.0; other pull requests: [#3](https://github.com/o/py/pull/3); outcome success |\n" +
		"| Composer | GHSA-5 | o/php j4 | [#5](https://github.com/o/php/pull/5) | fix: guzzlehttp/guzzle 7.4.0 -> >= 7.4.5; " +
		"vulnerability pull requests without an OSV fix finding (the CLI makes them from the GitHub alerts of the repository): [#6](https://github.com/o/php/pull/6); " +
		"package rules of GitHub alerts: 1; outcome success |\n"
	if table != want {
		t.Errorf("table\n%s\nwant\n%s", table, want)
	}

	// The pinned CLI writes two "PR created" lines for one pull request
	// (the platform and the worker line): the record lists it once.
	row := mt11Row{Manager: "npm", Repo: "o/web", Job: "j1", Outcome: "success", Log: parseRemediateLog([]map[string]any{
		{"msg": "Setting allowed version >= 4.17.21 to fix vulnerability GHSA-1 in lodash 4.17.15", "datasource": "npm"},
		{"msg": "PR created", "branch": "renovate/npm-lodash-vulnerability", "pr": float64(7), "draft": false},
		{"msg": "PR created", "pr": float64(7), "prTitle": "Update dependency lodash to v4.17.21 [SECURITY]"},
	})}
	table = mt11Table(func(r string) string { return "https://github.com/" + r }, []mt11Row{row})
	if c := strings.Count(table, "/pull/7)"); c != 1 {
		t.Errorf("the pull request #7 is listed %d times, want once:\n%s", c, table)
	}
	if !strings.Contains(table, "| [#7](https://github.com/o/web/pull/7) |") {
		t.Errorf("the merged lines of #7 are not the fix pull request:\n%s", table)
	}
}

// TestMT11JobSelection checks the job of an MT-11 row without @<jobId> on
// fixed pages of getRepoJobs (Spec 7.3.4, newest addedAt first): the newest
// finished remediate job, also on a later page (Spec 7.2 cursor), so that a
// newer remediate job that is still pending or running (the scan delays it
// by random(0, spread), Spec 4.11.3) does not hide the values of a finished
// one. It needs no h3xinfra.
func TestMT11JobSelection(t *testing.T) {
	done := time.Unix(900, 0)
	fin := func(id, reason string) repoJob {
		return repoJob{JobID: id, Reason: reason, Status: "success", CompletedAt: &done}
	}
	act := func(id, reason, status string) repoJob { return repoJob{JobID: id, Reason: reason, Status: status} }
	for _, c := range []struct {
		name    string
		pages   [][]repoJob
		want    string // "" for none
		skipped []string
		reads   int // pages read
	}{
		{"newer pending remediate job", [][]repoJob{{act("p", remediateReason, "pending"), fin("f", remediateReason)}}, "f", []string{"p"}, 1},
		{"newer running remediate job", [][]repoJob{{act("r", remediateReason, "running"), fin("h", "schedule-hot"), fin("f", remediateReason)}}, "f", []string{"r"}, 1},
		{"finished remediate job on a later page", [][]repoJob{
			{fin("h1", "schedule-hot"), act("r", remediateReason, "running")}, {fin("h2", "schedule-cold")}, {fin("f", remediateReason), fin("g", remediateReason)},
		}, "f", []string{"r"}, 3},
		{"the walk stops at the first finished one", [][]repoJob{{fin("f", remediateReason)}, {fin("g", remediateReason)}}, "f", nil, 1},
		{"no finished remediate job", [][]repoJob{{act("p", remediateReason, "pending")}, {fin("h", "schedule-hot")}}, "", []string{"p"}, 2},
		{"no job", [][]repoJob{nil}, "", nil, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			reads := 0
			next := func() ([]repoJob, bool) {
				if reads >= len(c.pages) {
					t.Fatalf("page %d read after the last page", reads+1)
				}
				reads++
				return c.pages[reads-1], reads < len(c.pages)
			}
			j, skipped, ok := newestFinishedJob(next, remediateReason)
			if ok != (c.want != "") || j.JobID != c.want {
				t.Errorf("job %q %v, want %q", j.JobID, ok, c.want)
			}
			var ids []string
			for _, s := range skipped {
				ids = append(ids, s.JobID)
			}
			if !slices.Equal(ids, c.skipped) {
				t.Errorf("skipped %v, want %v", ids, c.skipped)
			}
			if reads != c.reads {
				t.Errorf("%d pages read, want %d", reads, c.reads)
			}
		})
	}
}
