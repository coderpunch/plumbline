package cluster

// The log parser of the remediate tests ET-13, SP-11 and MT-11 (et13_test.go)
// and the fix pull request check of ET-13, with their tests on fixed data.
// This file has no build tag, so they are tested in each `go test ./...`
// without h3xinfra (as et10_parse_test.go, M4 Q-96).

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Messages of the debug log of the pinned CLI (renovate
// lib/workers/repository/process/extract-update.ts, fetch.ts,
// vulnerabilities.ts and update/pr/index.ts).
//
// msgLookupDone is the line of fetchUpdates after the update lookup of a
// base branch. lookup() of extract-update.ts calls fetchVulnerabilities
// before fetchUpdates, and fetchVulnerabilities writes msgOSVOn only when
// osvVulnerabilityAlerts is true. Thus a log with msgLookupDone and without
// msgOSVOn ran with osvVulnerabilityAlerts false; a log without
// msgLookupDone shows nothing about the value (the run ended before the
// lookup).
const (
	msgOSVOn      = "fetchVulnerabilities() - osvVulnerabilityAlerts=true"
	msgLookupDone = "Package releases lookups complete"
	msgPRCreated  = "PR created"
)

// remediateReason is the job reason of the remediate scheduler (Spec 4.6,
// Spec 4.11.3).
const remediateReason = "remediate"

var (
	reVulnAffects = regexp.MustCompile(`^Vulnerability (\S+) affects (.+) (\S+)$`)
	reVulnFix     = regexp.MustCompile(`^Setting allowed version (.+) to fix vulnerability (\S+) in (.+) (\S+)$`)
	reVulnNoFix   = regexp.MustCompile(`^No fixed version available for vulnerability (\S+) in (.+) (\S+)$`)
)

// repoJob is the part of JobReport (getRepoJobs, Spec 7.3.4) that the tests
// read.
type repoJob struct {
	JobID       string     `json:"jobId"`
	Reason      string     `json:"reason"`
	Status      string     `json:"status"`
	AddedAt     time.Time  `json:"addedAt"`
	CompletedAt *time.Time `json:"completedAt"`
}

// finished reports a job that ended: JobReport has completedAt only for a
// finished job, and the status of an active job is pending or running
// (Spec 7.3.4).
func (j repoJob) finished() bool {
	return j.CompletedAt != nil && j.Status != "pending" && j.Status != "running"
}

// newestJob returns the newest job with the reason (want true) or with
// another reason (want false), added at or after since.
func newestJob(jobs []repoJob, reason string, want bool, since time.Time) (repoJob, bool) {
	for _, j := range jobs {
		if (j.Reason == reason) == want && !j.AddedAt.Before(since) {
			return j, true
		}
	}
	return repoJob{}, false
}

// vulnFinding is one advisory of one package in a CLI log.
type vulnFinding struct {
	Advisory string
	Package  string
	Version  string
	Fix      string // the allowed version of the fix; "" without a fix
	NoFix    bool   // the CLI logged that no fixed version exists
}

// remediateLog is what the remediate tests read from the debug log of a job.
type remediateLog struct {
	OSVOn      bool
	LookupDone bool // the log has msgLookupDone: the run passed the point of the OSV lookup
	Findings   []vulnFinding
	PRs        []createdPR // the pull requests of "PR created", once each, in log order
}

// parseRemediateLog reads the lines of a debug log (Spec 7.3.4) in order.
func parseRemediateLog(lines []map[string]any) remediateLog {
	var out remediateLog
	idx := map[string]int{}
	find := func(adv, pkg, ver string) *vulnFinding {
		k := adv + "\x00" + pkg + "\x00" + ver
		i, ok := idx[k]
		if !ok {
			i = len(out.Findings)
			idx[k] = i
			out.Findings = append(out.Findings, vulnFinding{Advisory: adv, Package: pkg, Version: ver})
		}
		return &out.Findings[i]
	}
	prIdx := map[int]int{}
	for _, l := range lines {
		msg, _ := l["msg"].(string)
		switch {
		case msg == msgOSVOn:
			out.OSVOn = true
		case msg == msgLookupDone:
			out.LookupDone = true
		case msg == msgPRCreated:
			// The pinned CLI writes two lines for one pull request: the
			// platform line {branch, pr, draft} at debug and the worker line
			// {pr, prTitle, labels} at info. The fields of both lines are
			// merged by the number.
			n, ok := num(l["pr"])
			if !ok {
				continue
			}
			i, seen := prIdx[int(n)]
			if !seen {
				i = len(out.PRs)
				prIdx[int(n)] = i
				out.PRs = append(out.PRs, createdPR{Number: int(n)})
			}
			if b, ok := l["branch"].(string); ok && b != "" {
				out.PRs[i].Ref = b
			}
			if t, ok := l["prTitle"].(string); ok && t != "" {
				out.PRs[i].Title = t
			}
		default:
			if m := reVulnAffects.FindStringSubmatch(msg); m != nil {
				find(m[1], m[2], m[3])
			} else if m := reVulnFix.FindStringSubmatch(msg); m != nil {
				find(m[2], m[3], m[4]).Fix = m[1]
			} else if m := reVulnNoFix.FindStringSubmatch(msg); m != nil {
				find(m[1], m[2], m[3]).NoFix = true
			}
		}
	}
	return out
}

// prNumbers returns the numbers of the created pull requests.
func (r remediateLog) prNumbers() []int {
	out := make([]int, 0, len(r.PRs))
	for _, p := range r.PRs {
		out = append(out, p.Number)
	}
	return out
}

// advisoryPackages returns the packages of the findings of the advisory.
func (r remediateLog) advisoryPackages(adv string) []string {
	var pkgs []string
	for _, f := range r.Findings {
		if f.Advisory == adv && !slices.Contains(pkgs, f.Package) {
			pkgs = append(pkgs, f.Package)
		}
	}
	return pkgs
}

func (r remediateLog) advisories() []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range r.Findings {
		if !seen[f.Advisory] {
			seen[f.Advisory] = true
			out = append(out, f.Advisory)
		}
	}
	return out
}

// TestRemediateLogParse checks the log parser of ET-13, SP-11 and MT-11 on
// fixed lines. It needs no h3xinfra.
func TestRemediateLogParse(t *testing.T) {
	lines := []map[string]any{
		{"msg": "fetchVulnerabilities() - osvVulnerabilityAlerts=true"},
		{"msg": "Package releases lookups complete", "baseBranch": "main"},
		{"msg": "Vulnerability GHSA-aaaa-bbbb-cccc affects lodash 4.17.15"},
		{"msg": "Vulnerability GHSA-dddd-eeee-ffff affects @scope/pkg name 1.0.0"},
		{"msg": "Setting allowed version 4.17.21 to fix vulnerability GHSA-aaaa-bbbb-cccc in lodash 4.17.15", "datasource": "npm"},
		{"msg": "No fixed version available for vulnerability GHSA-dddd-eeee-ffff in @scope/pkg name 1.0.0"},
		// One pull request gives two lines in the pinned CLI (MT-11 record,
		// ET-13): the platform line at debug, then the worker line at info.
		{"msg": "PR created", "branch": "renovate/npm-lodash-vulnerability", "pr": float64(12), "draft": false},
		{"msg": "PR created", "pr": float64(12), "prTitle": "Update dependency lodash to v4.17.21 [SECURITY]"},
		{"msg": "PR created"},
		{"msg": "Vulnerability broken"},
	}
	got := parseRemediateLog(lines)
	wantPR := createdPR{Number: 12, Title: "Update dependency lodash to v4.17.21 [SECURITY]", Ref: "renovate/npm-lodash-vulnerability"}
	if !got.OSVOn || !got.LookupDone || len(got.PRs) != 1 || got.PRs[0] != wantPR || len(got.Findings) != 2 {
		t.Fatalf("%+v", got)
	}
	// A run that ended before the update lookup shows nothing about
	// osvVulnerabilityAlerts (SP-11 contrast).
	if r := parseRemediateLog([]map[string]any{{"msg": "Repository started"}}); r.OSVOn || r.LookupDone {
		t.Errorf("a log without the lookup: %+v", r)
	}
	if n := got.prNumbers(); !slices.Equal(n, []int{12}) {
		t.Errorf("pull request numbers %v, want [12]", n)
	}
	if p := got.advisoryPackages("GHSA-aaaa-bbbb-cccc"); !slices.Equal(p, []string{"lodash"}) {
		t.Errorf("packages of the advisory %v", p)
	}
	if f := got.Findings[0]; f.Advisory != "GHSA-aaaa-bbbb-cccc" || f.Package != "lodash" || f.Version != "4.17.15" || f.Fix != "4.17.21" || f.NoFix {
		t.Errorf("finding 0 %+v", f)
	}
	if f := got.Findings[1]; f.Package != "@scope/pkg name" || f.Fix != "" || !f.NoFix {
		t.Errorf("finding 1 %+v", f)
	}
	if a := got.advisories(); strings.Join(a, ",") != "GHSA-aaaa-bbbb-cccc,GHSA-dddd-eeee-ffff" {
		t.Errorf("advisories %v", a)
	}
	jobs := []repoJob{
		{JobID: "3", Reason: "schedule-hot", AddedAt: time.Unix(300, 0)},
		{JobID: "2", Reason: "remediate", AddedAt: time.Unix(200, 0)},
		{JobID: "1", Reason: "remediate", AddedAt: time.Unix(100, 0)},
	}
	if j, ok := newestJob(jobs, "remediate", true, time.Time{}); !ok || j.JobID != "2" {
		t.Errorf("newest remediate %+v", j)
	}
	if _, ok := newestJob(jobs, "remediate", true, time.Unix(250, 0)); ok {
		t.Error("a job before since")
	}
	if j, ok := newestJob(jobs, "remediate", false, time.Time{}); !ok || j.JobID != "3" {
		t.Errorf("newest other %+v", j)
	}
	// Spec 7.3.4: completedAt only for a finished job; pending or running
	// for an active job.
	done := time.Unix(400, 0)
	for _, c := range []struct {
		j    repoJob
		want bool
	}{
		{repoJob{Status: "pending"}, false},
		{repoJob{Status: "running"}, false},
		{repoJob{Status: "success", CompletedAt: &done}, true},
		{repoJob{Status: "", CompletedAt: &done}, true},
		{repoJob{Status: "success"}, false},
		{repoJob{Status: "running", CompletedAt: &done}, false},
	} {
		if got := c.j.finished(); got != c.want {
			t.Errorf("finished %+v: %v, want %v", c.j, got, c.want)
		}
	}

	// ET-13: the fix pull request among the pull requests of the job.
	prs := []createdPR{
		{Number: 7, Title: "Update dependency foo to v2", Ref: "renovate/foo-2.x"},
		{Number: 8, Title: "Update dependency lodash to v4.17.21 [SECURITY]", Ref: "renovate/npm-lodash-vulnerability"},
	}
	for _, c := range []struct {
		name string
		prs  []createdPR
		pkgs []string
		want int
		ok   bool
	}{
		{"fix among ordinary updates", prs, nil, 8, true},
		{"fix of the advisory package", prs, []string{"lodash"}, 8, true},
		{"fix of another package", prs, []string{"minimist"}, 0, false},
		{"only ordinary updates", prs[:1], nil, 0, false},
		{"security title without the branch suffix", []createdPR{{Number: 9, Title: "x [SECURITY]", Ref: "renovate/x"}}, nil, 0, false},
	} {
		if n, ok := fixPR(c.prs, c.pkgs); n != c.want || ok != c.ok {
			t.Errorf("fixPR %s: %d %v, want %d %v", c.name, n, ok, c.want, c.ok)
		}
	}

	// ET-13 without H3X_GITHUB_TOKEN (Spec 13.2 ET-13: the job must open
	// the fix pull request): the check runs on the merged lines of the log.
	platform := func(n int, branch string) map[string]any {
		return map[string]any{"msg": "PR created", "branch": branch, "pr": float64(n), "draft": false}
	}
	worker := func(n int, title string) map[string]any {
		return map[string]any{"msg": "PR created", "pr": float64(n), "prTitle": title}
	}
	fixLog := []map[string]any{
		platform(7, "renovate/foo-2.x"), worker(7, "Update dependency foo to v2"),
		platform(8, "renovate/npm-lodash-vulnerability"), worker(8, "Update dependency lodash to v4.17.21 [SECURITY]"),
	}
	for _, c := range []struct {
		name  string
		lines []map[string]any
		pkgs  []string
		want  int
		fails string
	}{
		{"fix among ordinary updates", fixLog, nil, 8, ""},
		{"fix of the advisory package", fixLog, []string{"lodash"}, 8, ""},
		{"fix of another package", fixLog, []string{"minimist"}, 0, "no vulnerability fix pull request"},
		{"only ordinary update pull requests", fixLog[:2], nil, 0, "no vulnerability fix pull request"},
		{"no platform line", fixLog[1:], nil, 0, "cannot run"},
		{"no worker line", fixLog[:3], nil, 0, "cannot run"},
		{"no pull request", nil, nil, 0, "no vulnerability fix pull request"},
	} {
		n, err := logFixPR(parseRemediateLog(c.lines).PRs, c.pkgs)
		switch {
		case c.fails == "" && (err != nil || n != c.want):
			t.Errorf("logFixPR %s: %d %v, want %d", c.name, n, err, c.want)
		case c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails)):
			t.Errorf("logFixPR %s: %d %v, want an error with %q", c.name, n, err, c.fails)
		}
	}
}

// createdPR is a pull request that a job created.
type createdPR struct {
	Number int
	Title  string
	Ref    string // the head branch
}

// logFixPR is the fix check of ET-13 on the pull requests of the job log
// alone (no GitHub token): each pull request must have its branch (the
// platform line) and its title (the worker line), else the check cannot
// run; then fixPR must find the fix pull request.
func logFixPR(prs []createdPR, pkgs []string) (int, error) {
	for _, p := range prs {
		if p.Ref == "" || p.Title == "" {
			return 0, fmt.Errorf("pull request #%d has no branch (platform line) or no title (worker line) in the %q lines, so the fix check cannot run: %+v", p.Number, msgPRCreated, prs)
		}
	}
	if n, ok := fixPR(prs, pkgs); ok {
		return n, nil
	}
	if len(pkgs) > 0 {
		return 0, fmt.Errorf("no vulnerability fix pull request (branch suffix -vulnerability, title with [SECURITY]) for %v: %+v", pkgs, prs)
	}
	return 0, fmt.Errorf("no vulnerability fix pull request (branch suffix -vulnerability, title with [SECURITY]): %+v", prs)
}

// isFixPR reports a vulnerability fix pull request of the CLI: its head
// branch ends in -vulnerability and its title holds [SECURITY], the
// branchTopic and the commitMessageSuffix of the CLI option
// vulnerabilityAlerts. Other pull requests of a job are ordinary updates.
func isFixPR(p createdPR) bool {
	return strings.HasSuffix(p.Ref, "-vulnerability") && strings.Contains(p.Title, "[SECURITY]")
}

// fixPR returns the first pull request that is a vulnerability fix of the
// CLI (isFixPR). With pkgs (the packages of the finding of the named
// advisory), its title must also name one of them. The other pull requests
// of the job (ordinary updates) do not count.
func fixPR(prs []createdPR, pkgs []string) (int, bool) {
	for _, p := range prs {
		if !isFixPR(p) {
			continue
		}
		if len(pkgs) > 0 && !slices.ContainsFunc(pkgs, func(pkg string) bool { return strings.Contains(p.Title, pkg) }) {
			continue
		}
		return p.Number, true
	}
	return 0, false
}

// num reads a JSON number of a decoded log line.
func num(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok
}
