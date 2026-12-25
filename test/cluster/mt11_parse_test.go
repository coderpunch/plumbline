package cluster

// The parser of H3X_MT11_REPOS and the record table of MT-11 (mt11_test.go)
// with their tests on fixed data. This file has no build tag, so they are
// tested in each `go test ./...` without h3xinfra (as et10_parse_test.go,
// M4 Q-96).

import (
	"fmt"
	"strings"
	"testing"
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

// mt11Row is one row of the MT-11 record table.
type mt11Row struct {
	Manager, Repo, Job, Outcome string
	Log                         remediateLog
	Missing                     string // why the row has no value
}

// mt11Result is the Result column: the fixes that the CLI makes and the
// advisories without a fix.
func (r mt11Row) result() string {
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
	parts = append(parts, "outcome "+r.Outcome)
	return strings.Join(parts, "; ")
}

// mt11Table renders the rows as the table of docs/milestones/M5.md Section
// 7.3. The owner adds the transitive or direct judgment of each fix from
// the pull requests.
func mt11Table(repoURL func(string) string, rows []mt11Row) string {
	var b strings.Builder
	b.WriteString("| Manager | Advisory | `remediate` job | Fix pull request | Result |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")
	for _, r := range rows {
		adv := strings.Join(r.Log.advisories(), ", ")
		var prs []string
		for _, n := range r.Log.prNumbers() {
			prs = append(prs, fmt.Sprintf("[#%d](%s/pull/%d)", n, repoURL(r.Repo), n))
		}
		job := r.Job
		if r.Repo != "" {
			job = strings.TrimSpace(r.Repo + " " + r.Job)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", r.Manager, cell(adv), cell(job), cell(strings.Join(prs, ", ")), cell(r.result()))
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
	rows := []mt11Row{
		{Manager: "npm", Repo: "o/web", Job: "j1", Outcome: "success", Log: remediateLog{
			Findings: []vulnFinding{{Advisory: "GHSA-1", Package: "lodash", Version: "4.17.15", Fix: "4.17.21"},
				{Advisory: "GHSA-2", Package: "a|b", Version: "1.0.0", NoFix: true}},
			PRs: []createdPR{{Number: 7}}}},
		{Manager: "Maven", Missing: "no repository in " + envMT11Repos},
	}
	table := mt11Table(func(r string) string { return "https://github.com/" + r }, rows)
	want := "| Manager | Advisory | `remediate` job | Fix pull request | Result |\n" +
		"| --- | --- | --- | --- | --- |\n" +
		"| npm | GHSA-1, GHSA-2 | o/web j1 | [#7](https://github.com/o/web/pull/7) | fix: lodash 4.17.15 -> 4.17.21; no fixed version: a\\|b 1.0.0; outcome success |\n" +
		"| Maven | - | - | - | not measured: no repository in H3X_MT11_REPOS |\n"
	if table != want {
		t.Errorf("table\n%s\nwant\n%s", table, want)
	}

	// The pinned CLI writes two "PR created" lines for one pull request
	// (the platform and the worker line): the record lists it once.
	row := mt11Row{Manager: "npm", Repo: "o/web", Job: "j1", Outcome: "success", Log: parseRemediateLog([]map[string]any{
		{"msg": "PR created", "branch": "renovate/npm-lodash-vulnerability", "pr": float64(7), "draft": false},
		{"msg": "PR created", "pr": float64(7), "prTitle": "Update dependency lodash to v4.17.21 [SECURITY]"},
	})}
	table = mt11Table(func(r string) string { return "https://github.com/" + r }, []mt11Row{row})
	if c := strings.Count(table, "/pull/7)"); c != 1 {
		t.Errorf("the pull request #7 is listed %d times, want once:\n%s", c, table)
	}
}
