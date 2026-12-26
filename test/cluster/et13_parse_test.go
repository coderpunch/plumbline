package cluster

// The log parser of the remediate tests ET-13, SP-11 and MT-11 (et13_test.go)
// and the fix pull request check of ET-13, with their tests on fixed data.
// This file has no build tag, so they are tested in each `go test ./...`
// without h3xinfra (as et10_parse_test.go, M4 Q-96).

import (
	"errors"
	"fmt"
	"net/http"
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

// msgAlertRules is the line of the pinned CLI with the package rules that it
// makes from the GitHub (Dependabot) alerts of the repository, in the field
// alertPackageRules (renovate lib/workers/repository/init/vulnerability.ts
// detectVulnerabilityAlerts, at the start of each job; the App may read the
// alerts, Spec 5.5.2 vulnerability_alerts: read). These rules force the
// option vulnerabilityAlerts as the OSV rules do, so their pull requests have
// the same branch suffix -vulnerability and [SECURITY] in the title.
const msgAlertRules = "alert package rules"

// Values of the remediate scheduler: the job reason and priority (Spec 4.6,
// Spec 4.11.7) and requested_by of its enqueues (Spec 4.11.3 "Fields of the
// enqueue").
const (
	remediateReason      = "remediate"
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

func deref(s *string) string {
	if s == nil {
		return "<null>"
	}
	return *s
}

// jobSnapshot is the jobs of a repository by ID, as getRepoJobs lists them
// (Spec 7.3.4), before a wait for a remediate job. The pending entry of the
// repository is always on the first page: an enqueue joins it while it is
// pending (Spec 3.3.2), so no job of the repository is newer.
func jobSnapshot(jobs []repoJob) map[string]repoJob {
	out := make(map[string]repoJob, len(jobs))
	for _, j := range jobs {
		out[j.JobID] = j
	}
	return out
}

// newRemediateJob returns the newest job with the reason remediate that runs
// after the snapshot before: a job that was not in it (an entry of step 6
// or step 8 of Spec 4.11.3), or a job that was pending in it. A pending
// entry of another reason that the enqueue of the scan joins keeps its ID
// and its added_at and takes the reason remediate (Spec 3.3.2, a lower
// priority than 85), so its addedAt does not matter; a pending remediate
// entry of the snapshot is claimed after the start too. A job that was
// running or finished in the snapshot ran on the repository before the
// start and is not taken.
func newRemediateJob(before map[string]repoJob, jobs []repoJob) (repoJob, bool) {
	for _, j := range jobs {
		if j.Reason != remediateReason {
			continue
		}
		if b, seen := before[j.JobID]; !seen || b.Status == "pending" {
			return j, true
		}
	}
	return repoJob{}, false
}

// remediateFields checks the fields of a remediate job (Spec 13.2 ET-13:
// "A `remediate` job with priority 85"; Spec 4.11.3 "Fields of the
// enqueue"): problems fail the test, notes go to its log. The reason
// remediate and the priority 85 are required. requested_by
// system:remediate-scan comes with trigger_ref, the ID of the first
// matching advisory (step 6), or with none (step 8). A job with another
// requestedBy is a pending entry that the enqueue of the scan joined: it
// keeps its requested_by and trigger_ref (Spec 3.3.2), so they are only
// logged.
func remediateFields(d remediateDetail) (problems, notes []string) {
	if d.Reason != remediateReason || d.Priority != remediatePriority {
		return []string{fmt.Sprintf("reason %q priority %d, want %s and %d (Spec 13.2 ET-13, Spec 4.6, Spec 4.11.7)",
			d.Reason, d.Priority, remediateReason, remediatePriority)}, nil
	}
	switch {
	case deref(d.RequestedBy) != remediateRequestedBy:
		notes = append(notes, fmt.Sprintf("a pending entry with requestedBy %s, triggerRef %s that the enqueue of the scan joined: it took the reason %s and the priority %d and kept its requestedBy, triggerRef and addedAt (Spec 3.3.2)",
			deref(d.RequestedBy), deref(d.TriggerRef), remediateReason, remediatePriority))
	case d.TriggerRef == nil:
		notes = append(notes, "an entry of step 8 (Spec 4.11.3, the re-drive of a mark): it has no triggerRef")
	case *d.TriggerRef == "":
		problems = append(problems, fmt.Sprintf("requestedBy %s with an empty triggerRef, want the ID of the first matching advisory (step 6) or null (step 8) (Spec 4.11.3)", remediateRequestedBy))
	default:
		notes = append(notes, "an entry of step 6 (Spec 4.11.3), first matching advisory "+*d.TriggerRef)
	}
	return problems, notes
}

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
	AlertRules int         // the package rules of GitHub alerts (msgAlertRules); 0 without the line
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
		case msg == msgAlertRules:
			rules, _ := l["alertPackageRules"].([]any)
			out.AlertRules += len(rules)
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

// fixedPackages returns the packages of the OSV findings with a fix (the
// line "Setting allowed version ... to fix vulnerability ..."), of the
// advisory adv when adv is not "". Only the OSV lookup of the CLI writes
// that line (renovate lib/workers/repository/process/vulnerabilities.ts).
func (r remediateLog) fixedPackages(adv string) []string {
	var pkgs []string
	for _, f := range r.Findings {
		if f.Fix != "" && (adv == "" || f.Advisory == adv) && !slices.Contains(pkgs, f.Package) {
			pkgs = append(pkgs, f.Package)
		}
	}
	return pkgs
}

// et13FixPackages returns the packages of which ET-13 needs the fix pull
// request (Spec 13.2 ET-13, FR-SUB-002: the CLI selects the fix version
// with osvVulnerabilityAlerts): the packages of the OSV findings with a fix
// of the job, of the advisory adv (H3X_ET13_ADVISORY) when it is set. The
// CLI writes msgOSVOn before it reads the OSV data and only warns when the
// read fails, and it makes [SECURITY] pull requests from GitHub alerts too
// (msgAlertRules), so without such a finding a fix pull request does not
// show the OSV lookup of the job.
func et13FixPackages(r remediateLog, adv string) ([]string, error) {
	pkgs := r.fixedPackages(adv)
	switch {
	case len(pkgs) > 0:
		return pkgs, nil
	case adv == "":
		return nil, errors.New("the log has no OSV finding with a fix (no line \"Setting allowed version ... to fix vulnerability ...\"): " +
			"the OSV lookup of the job made no fix, and a [SECURITY] pull request can come from the GitHub alerts of the repository (FR-SUB-002, Spec 4.11.4)")
	case !slices.Contains(r.advisories(), adv):
		return nil, fmt.Errorf("the log does not name the advisory %s (no line \"Vulnerability %s affects ...\")", adv, adv)
	}
	return nil, fmt.Errorf("the CLI found no fixed version for the advisory %s in the job (\"No fixed version available ...\"), so no OSV finding with a fix: there is no fix pull request to open", adv)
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

// TestRemediateJobChecks checks the selection and the field check of the
// remediate job of ET-13 and SP-11 on fixed data. Spec 13.2 ET-13: "A
// `remediate` job with priority 85 must open the fix pull request". Spec
// 4.11.3 "Fields of the enqueue": requested_by system:remediate-scan, and
// trigger_ref the first matching advisory, none for an entry of step 8.
// Spec 3.3.2: an enqueue that joins a pending entry of a lower priority
// changes only its priority, reason, not_before and checked_branches; the
// entry keeps its ID, added_at, requested_by and trigger_ref. It needs no
// h3xinfra.
func TestRemediateJobChecks(t *testing.T) {
	done := time.Unix(900, 0)
	hot := repoJob{JobID: "hot", Reason: "schedule-hot", Status: "pending", AddedAt: time.Unix(800, 0)}
	old := repoJob{JobID: "old", Reason: remediateReason, Status: "success", AddedAt: time.Unix(700, 0), CompletedAt: &done}
	for _, c := range []struct {
		name   string
		before []repoJob // the jobs of the repository before the wait
		jobs   []repoJob // the jobs at a poll, newest addedAt first
		want   string    // "" for none
	}{
		{"a new remediate job (step 6 or step 8)", []repoJob{hot, old},
			[]repoJob{{JobID: "new", Reason: remediateReason, Status: "pending", AddedAt: time.Unix(1000, 0)}, hot, old}, "new"},
		{"a pending entry that the scan joined keeps its ID and its old addedAt", []repoJob{hot, old},
			[]repoJob{{JobID: "hot", Reason: remediateReason, Status: "running", AddedAt: hot.AddedAt}, old}, "hot"},
		{"an old remediate job of the snapshot is not taken", []repoJob{hot, old}, []repoJob{hot, old}, ""},
		{"a pending entry that ran with its own reason is not taken", []repoJob{hot, old},
			[]repoJob{{JobID: "hot", Reason: "schedule-hot", Status: "success", AddedAt: hot.AddedAt, CompletedAt: &done}, old}, ""},
		{"a pending remediate entry of the snapshot runs after the start",
			[]repoJob{{JobID: "p", Reason: remediateReason, Status: "pending", AddedAt: time.Unix(800, 0)}, old},
			[]repoJob{{JobID: "p", Reason: remediateReason, Status: "running", AddedAt: time.Unix(800, 0)}, old}, "p"},
		{"a remediate job that ran before the start is not taken",
			[]repoJob{{JobID: "r", Reason: remediateReason, Status: "running", AddedAt: time.Unix(800, 0)}},
			[]repoJob{{JobID: "r", Reason: remediateReason, Status: "success", AddedAt: time.Unix(800, 0), CompletedAt: &done}}, ""},
		{"the newest new remediate job", []repoJob{old},
			[]repoJob{{JobID: "n2", Reason: remediateReason, Status: "pending", AddedAt: time.Unix(1100, 0)},
				{JobID: "n1", Reason: remediateReason, Status: "success", AddedAt: time.Unix(1000, 0), CompletedAt: &done}, old}, "n2"},
		{"no job before the wait", nil, []repoJob{{JobID: "new", Reason: remediateReason, Status: "pending"}}, "new"},
	} {
		t.Run(c.name, func(t *testing.T) {
			j, ok := newRemediateJob(jobSnapshot(c.before), c.jobs)
			if ok != (c.want != "") || j.JobID != c.want {
				t.Errorf("job %q %v, want %q", j.JobID, ok, c.want)
			}
		})
	}

	str := func(s string) *string { return &s }
	for _, c := range []struct {
		name    string
		d       remediateDetail
		problem string // a part of the one problem; "" for none
		note    string // a part of a note
	}{
		{"an entry of step 6", remediateDetail{Reason: remediateReason, Priority: 85, RequestedBy: str(remediateRequestedBy), TriggerRef: str("GHSA-aaaa-bbbb-cccc")},
			"", "step 6 (Spec 4.11.3), first matching advisory GHSA-aaaa-bbbb-cccc"},
		{"an entry of step 8 has no trigger_ref", remediateDetail{Reason: remediateReason, Priority: 85, RequestedBy: str(remediateRequestedBy)},
			"", "step 8"},
		{"a joined schedule-hot entry", remediateDetail{Reason: remediateReason, Priority: 85, RequestedBy: str("system:scheduler"), TriggerRef: str("hot@2026-12-26T10:00:00Z")},
			"", "requestedBy system:scheduler, triggerRef hot@2026-12-26T10:00:00Z"},
		{"a joined entry without requestedBy", remediateDetail{Reason: remediateReason, Priority: 85},
			"", "requestedBy <null>, triggerRef <null>"},
		{"another priority", remediateDetail{Reason: remediateReason, Priority: 90, RequestedBy: str(remediateRequestedBy), TriggerRef: str("GHSA-x")},
			"priority 90", ""},
		{"another reason", remediateDetail{Reason: "pr-update", Priority: 90, RequestedBy: str(remediateRequestedBy)},
			`reason "pr-update"`, ""},
		{"an empty trigger_ref of the scan", remediateDetail{Reason: remediateReason, Priority: 85, RequestedBy: str(remediateRequestedBy), TriggerRef: str("")},
			"empty triggerRef", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			problems, notes := remediateFields(c.d)
			switch {
			case c.problem == "" && len(problems) > 0:
				t.Errorf("problems %q, want none", problems)
			case c.problem != "" && (len(problems) != 1 || !strings.Contains(problems[0], c.problem)):
				t.Errorf("problems %q, want one with %q", problems, c.problem)
			}
			if c.note != "" && !slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, c.note) }) {
				t.Errorf("notes %q, want one with %q", notes, c.note)
			}
		})
	}
}

// TestRemediateFixEvidence checks the evidence of ET-13 that the OSV lookup
// of the remediate job made the fix (Spec 13.2 ET-13, FR-SUB-002: "the CLI
// then selects the fix version with `osvVulnerabilityAlerts`", Spec
// 4.11.4) on fixed data. The pinned CLI makes pull requests with the branch
// suffix -vulnerability and [SECURITY] in the title also from the GitHub
// (Dependabot) alerts of the repository, in every job, and the App may read
// them (Spec 5.5.2 vulnerability_alerts: read). So a fix pull request
// counts only for a package of an OSV finding with a fix, and the package
// rules of GitHub alerts in the log or alerts that are on fail ET-13. It
// needs no h3xinfra.
func TestRemediateFixEvidence(t *testing.T) {
	osvFix := map[string]any{"msg": "Setting allowed version >= 4.17.21 to fix vulnerability GHSA-aaaa-bbbb-cccc in lodash 4.17.15", "datasource": "npm"}
	osvPy := map[string]any{"msg": "Setting allowed version >= 3.1.4 to fix vulnerability GHSA-h5c8-rqwp-cp95 in jinja2 3.1.2", "datasource": "pypi"}
	noFix := map[string]any{"msg": "No fixed version available for vulnerability GHSA-dddd-eeee-ffff in minimist 1.2.0"}
	affects := map[string]any{"msg": "Vulnerability GHSA-dddd-eeee-ffff affects minimist 1.2.0"}
	alerts := map[string]any{"msg": "alert package rules", "alertPackageRules": []any{
		map[string]any{"matchPackageNames": []any{"lodash"}, "isVulnerabilityAlert": true}, map[string]any{"matchPackageNames": []any{"qs"}}}}

	// The line of the CLI with the package rules of the GitHub alerts
	// (renovate lib/workers/repository/init/vulnerability.ts).
	for _, c := range []struct {
		name string
		line map[string]any
		want int
	}{
		{"two rules", alerts, 2},
		{"alerts without a patched version give no rule", map[string]any{"msg": "alert package rules", "alertPackageRules": []any{}}, 0},
		{"no alert line", map[string]any{"msg": "No vulnerability alerts found"}, 0},
	} {
		if got := parseRemediateLog([]map[string]any{c.line}).AlertRules; got != c.want {
			t.Errorf("alert rules of %s: %d, want %d", c.name, got, c.want)
		}
	}

	for _, c := range []struct {
		name  string
		lines []map[string]any
		adv   string
		want  []string
		fails string
	}{
		{"the OSV findings with a fix", []map[string]any{osvFix, affects, noFix, osvPy}, "", []string{"lodash", "jinja2"}, ""},
		{"the findings of the advisory", []map[string]any{osvFix, osvPy}, "GHSA-h5c8-rqwp-cp95", []string{"jinja2"}, ""},
		// The OSV download of the job failed: the CLI only warns, and a
		// [SECURITY] pull request can still come from a GitHub alert.
		{"no OSV finding", []map[string]any{{"msg": msgOSVOn}}, "", nil, "no OSV finding with a fix"},
		{"only findings without a fix", []map[string]any{affects, noFix}, "", nil, "no OSV finding with a fix"},
		{"the advisory is not in the log", []map[string]any{osvFix}, "GHSA-zzzz-zzzz-zzzz", nil, "does not name the advisory GHSA-zzzz-zzzz-zzzz"},
		{"the advisory has no fixed version", []map[string]any{osvFix, affects, noFix}, "GHSA-dddd-eeee-ffff", nil, "no fixed version for the advisory GHSA-dddd-eeee-ffff"},
	} {
		got, err := et13FixPackages(parseRemediateLog(c.lines), c.adv)
		switch {
		case c.fails == "" && (err != nil || !slices.Equal(got, c.want)):
			t.Errorf("et13FixPackages %s: %v %v, want %v", c.name, got, err, c.want)
		case c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails)):
			t.Errorf("et13FixPackages %s: %v %v, want an error with %q", c.name, got, err, c.fails)
		}
	}

	// The CLI logs the packageName of a finding, the title has the depName:
	// the Python managers set packageName to the PEP 503 form of depName
	// (renovate lib/modules/datasource/pypi/common.ts), so Jinja2 is jinja2
	// and typing_extensions is typing-extensions in the finding.
	for _, c := range []struct {
		title, pkg string
		want       bool
	}{
		{"Update dependency Jinja2 to v3.1.4 [SECURITY]", "jinja2", true},
		{"Update dependency typing_extensions to v4.12.2 [SECURITY]", "typing-extensions", true},
		{"Update dependency Newtonsoft.Json to v13.0.1 [SECURITY]", "Newtonsoft.Json", true},
		{"Update dependency org.apache.commons:commons-text to v1.10.0 [SECURITY]", "org.apache.commons:commons-text", true},
		{"Update module golang.org/x/net to v0.33.0 [SECURITY]", "golang.org/x/net", true},
		{"Update dependency lodash to v4.17.21 [SECURITY]", "minimist", false},
		{"Update dependency lodash.merge to v4.6.2 [SECURITY]", "lodash", false},
		{"fix(deps): update dependency lodash to v4.17.21 [security]", "lodash", true},
	} {
		if got := namesPackage(c.title, c.pkg); got != c.want {
			t.Errorf("namesPackage(%q, %q) = %v, want %v", c.title, c.pkg, got, c.want)
		}
	}
	if n, ok := fixPR([]createdPR{{Number: 4, Title: "Update dependency Jinja2 to v3.1.4 [SECURITY]", Ref: "renovate/pypi-jinja2-vulnerability"}}, []string{"jinja2"}); !ok || n != 4 {
		t.Errorf("the fix pull request of a Python package in another form: %d %v", n, ok)
	}

	// GET /repos/{owner}/{repo}/vulnerability-alerts of the GitHub REST API:
	// 204 when the alerts are on, 404 when they are off; a token without
	// Administration read gets 403.
	for _, c := range []struct {
		status int
		want   alertsState
		err    bool
	}{
		{204, alertsOn, false},
		{404, alertsOff, false},
		{403, alertsUnknown, false},
		{401, alertsUnknown, true},
		{500, alertsUnknown, true},
	} {
		got, err := alertsStateOf(c.status)
		if got != c.want || (err != nil) != c.err {
			t.Errorf("alertsStateOf(%d) = %v %v, want %v (error %v)", c.status, got, err, c.want, c.err)
		}
	}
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
// CLI (isFixPR). With pkgs (the packages of the OSV findings with a fix),
// its title must also name one of them (namesPackage). The other pull
// requests of the job (ordinary updates) do not count.
func fixPR(prs []createdPR, pkgs []string) (int, bool) {
	for _, p := range prs {
		if !isFixPR(p) {
			continue
		}
		if len(pkgs) > 0 && !slices.ContainsFunc(pkgs, func(pkg string) bool { return namesPackage(p.Title, pkg) }) {
			continue
		}
		return p.Number, true
	}
	return 0, false
}

// reNameSeparators is a run of the characters that PEP 503 treats as one.
var reNameSeparators = regexp.MustCompile(`[-_.]+`)

// nameForm is the form in which namesPackage compares names: lower case,
// with each run of -, _ and . as one -.
func nameForm(s string) string {
	return reNameSeparators.ReplaceAllString(strings.ToLower(s), "-")
}

// namesPackage reports a pull request title that names the package of an
// OSV finding: one word of the title is the package. The finding has the
// packageName of the CLI and the title the depName, and the Python managers
// set packageName to the PEP 503 form of depName (renovate
// lib/modules/datasource/pypi/common.ts normalizePythonDepName: Jinja2 is
// jinja2, typing_extensions is typing-extensions), so both are compared in
// nameForm. A whole word, so that the fix of lodash.merge is no fix of
// lodash.
func namesPackage(title, pkg string) bool {
	return slices.Contains(strings.Fields(nameForm(title)), nameForm(pkg))
}

// alertsState is the state of the GitHub (Dependabot) alerts of a
// repository.
type alertsState int

const (
	alertsOff alertsState = iota
	alertsOn
	alertsUnknown
)

// alertsStateOf maps the status of GET /repos/{owner}/{repo}/vulnerability-alerts
// of the GitHub REST API ("Check if vulnerability alerts are enabled for a
// repository") to the state: 204 when the alerts are on, 404 when they are
// off. A token without the permission Administration (read) gets 403, which
// leaves the state unknown. Another status is an error.
func alertsStateOf(status int) (alertsState, error) {
	switch status {
	case http.StatusNoContent:
		return alertsOn, nil
	case http.StatusNotFound:
		return alertsOff, nil
	case http.StatusForbidden:
		return alertsUnknown, nil
	}
	return alertsUnknown, fmt.Errorf("status %d, want 204 (on), 404 (off) or 403 (no permission)", status)
}

// num reads a JSON number of a decoded log line.
func num(v any) (float64, bool) {
	f, ok := v.(float64)
	return f, ok
}
