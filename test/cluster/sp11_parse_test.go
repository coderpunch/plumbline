package cluster

// The contrast check of SP-11 (sp11_test.go) with its test on fixed data.
// This file has no build tag, so the check is tested in each `go test ./...`
// without h3xinfra (as et13_parse_test.go).

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// contrastAPI is what the contrast check of SP-11 needs from plumbline-api.
// Each function stops the test on an API error or a timeout.
type contrastAPI struct {
	jobs    func() []repoJob                            // getRepoJobs of the repository, newest addedAt first (Spec 7.3.4)
	wait    func(jobID string)                          // waits until the job is finished
	log     func(jobID string) ([]map[string]any, bool) // the debug log (Spec 7.3.4); false if the job has none
	enqueue func() string                               // POST /system/v1/jobs/add (Spec 7.3.2): a job with reason api-request
	reason  func(jobID string) string                   // the reason of the job detail (Spec 7.4)
	logf    func(format string, args ...any)
}

// contrastJob is the job that shows the repository value of SP-11.
type contrastJob struct {
	JobID, Reason string
	Enqueued      bool // the check added the job
}

// sp11Contrast is the contrast check of SP-11 (Spec 13.2, Spec 4.11.4): a
// job of the repository with another reason than remediate must run with
// osvVulnerabilityAlerts false, so that the OSV alerts of the remediate job
// come from force and not from a true value of the repository, of a preset
// that it extends or of an inherited configuration. The contrast job is the
// newest job of another reason; an active one is waited for. Without such a
// job, or when its log is absent or ends before the update lookup
// (msgLookupDone), or when it ran as a remediate job, the check enqueues a
// job and takes it. The check fails when the log of the contrast job has
// the OSV lookup, and when it cannot produce a contrast job.
func sp11Contrast(c contrastAPI) (contrastJob, error) {
	if j, ok := newestJob(c.jobs(), remediateReason, false, time.Time{}); !ok {
		c.logf("the repository has no job of another reason than %s: a new job is the contrast", remediateReason)
	} else if cj, final, err := existingContrast(c, j); final {
		return cj, err
	}
	id := c.enqueue()
	c.wait(id)
	cj := contrastJob{JobID: id, Reason: c.reason(id), Enqueued: true}
	// Spec 4.7.2: an enqueue joins the pending entry of the repository, and
	// the reason of the higher priority wins. A pending remediate entry with
	// a higher priority (limits.jobPriorities) keeps the reason remediate.
	if cj.Reason == remediateReason {
		return cj, fmt.Errorf("no contrast job: the new job %s joined a pending %s entry of the repository and ran with the remediate preset", id, remediateReason)
	}
	lines, ok := c.log(id)
	if !ok {
		return cj, fmt.Errorf("no contrast job: the new job %s (%s) has no log", id, cj.Reason)
	}
	done, err := contrastLog(id, cj.Reason, lines)
	if err == nil && !done {
		err = fmt.Errorf("no contrast job: the log of the new job %s (%s) ends before the update lookup (no %q)", id, cj.Reason, msgLookupDone)
	}
	return cj, err
}

// existingContrast judges the newest job j of another reason than
// remediate: final is true when j decides the check (its log reached the
// update lookup, or it has the OSV lookup), false when a new job must be the
// contrast.
func existingContrast(c contrastAPI, j repoJob) (cj contrastJob, final bool, err error) {
	if !j.finished() {
		c.logf("job %s (%s) is %s: waiting for its end", j.JobID, j.Reason, j.Status)
		c.wait(j.JobID)
		// Spec 4.7.2: an enqueue that joins a pending entry keeps its ID and
		// takes the reason of the higher priority, so a job that was pending
		// can run as a remediate job (priority 85, above every reason that
		// no user starts).
		if j.Reason = c.reason(j.JobID); j.Reason == remediateReason {
			c.logf("job %s ran with the reason %s (an enqueue joined it): a new job is the contrast", j.JobID, j.Reason)
			return contrastJob{}, false, nil
		}
	}
	lines, ok := c.log(j.JobID)
	if !ok {
		c.logf("job %s (%s) has no log: a new job is the contrast", j.JobID, j.Reason)
		return contrastJob{}, false, nil
	}
	done, err := contrastLog(j.JobID, j.Reason, lines)
	if err == nil && !done {
		c.logf("the log of job %s (%s) ends before the update lookup (no %q): a new job is the contrast", j.JobID, j.Reason, msgLookupDone)
		return contrastJob{}, false, nil
	}
	return contrastJob{JobID: j.JobID, Reason: j.Reason}, true, err
}

// contrastLog judges the log of a contrast job: an error when it has the
// OSV lookup (osvVulnerabilityAlerts was true), done when the run reached
// the update lookup without it, neither when it ended before the lookup.
func contrastLog(jobID, reason string, lines []map[string]any) (done bool, err error) {
	r := parseRemediateLog(lines)
	if r.OSVOn {
		return false, fmt.Errorf("job %s with reason %s has the OSV lookup (%q): osvVulnerabilityAlerts is true outside %s "+
			"(the repository, a preset that it extends or an inherited configuration), so the %s job does not show force (Spec 4.11.4)",
			jobID, reason, msgOSVOn, remediateReason, remediateReason)
	}
	return r.LookupDone, nil
}

// fakeContrast is a plumbline-api of fixed jobs and logs for TestSP11Contrast.
type fakeContrast struct {
	jobs      []repoJob
	logs      map[string][]map[string]any // absent: the job has no log
	reasons   map[string]string           // the reason of a listed job after its end
	newReason string                      // the reason of the enqueued job
	waited    []string
	enqueued  int
}

func (f *fakeContrast) api(t *testing.T) contrastAPI {
	return contrastAPI{
		jobs: func() []repoJob { return f.jobs },
		wait: func(id string) { f.waited = append(f.waited, id) },
		log: func(id string) ([]map[string]any, bool) {
			l, ok := f.logs[id]
			return l, ok
		},
		enqueue: func() string { f.enqueued++; return "new" },
		reason: func(id string) string {
			if id == "new" {
				return f.newReason
			}
			r, ok := f.reasons[id]
			if !ok {
				t.Fatalf("reason of %s: the check reads the reason only of a job that was active or new", id)
			}
			return r
		},
		logf: t.Logf,
	}
}

// TestSP11Contrast checks the contrast check of SP-11 (Spec 13.2 SP-11,
// Spec 4.11.4) on fixed data: it never passes without a contrast job that
// reached the update lookup, waits for an active job of another reason,
// enqueues a job when no usable one exists, and fails on the OSV lookup.
// It needs no h3xinfra.
func TestSP11Contrast(t *testing.T) {
	done := time.Unix(500, 0)
	remediate := repoJob{JobID: "rem", Reason: remediateReason, Status: "success", AddedAt: time.Unix(400, 0), CompletedAt: &done}
	hot := repoJob{JobID: "hot", Reason: "schedule-hot", Status: "success", AddedAt: time.Unix(300, 0), CompletedAt: &done}
	running := repoJob{JobID: "hot", Reason: "schedule-hot", Status: "running", AddedAt: time.Unix(300, 0)}
	pending := repoJob{JobID: "hot", Reason: "schedule-hot", Status: "pending", AddedAt: time.Unix(300, 0)}
	older := repoJob{JobID: "old", Reason: "schedule-cold", Status: "success", AddedAt: time.Unix(100, 0), CompletedAt: &done}
	osvOff := []map[string]any{{"msg": "Repository started"}, {"msg": msgLookupDone, "baseBranch": "main"}}
	osvOn := []map[string]any{{"msg": msgOSVOn}, {"msg": msgLookupDone, "baseBranch": "main"}}
	osvOnly := []map[string]any{{"msg": msgOSVOn}}
	early := []map[string]any{{"msg": "Repository started"}, {"msg": "Repository finished"}}
	for _, c := range []struct {
		name      string
		jobs      []repoJob
		logs      map[string][]map[string]any
		reasons   map[string]string
		newReason string
		want      string   // the contrast job
		wantRsn   string   // the reason of the contrast job, if set
		waited    []string // the jobs that the check waited for
		fails     string   // a part of the error; "" passes
	}{
		{name: "finished job of another reason without the OSV lookup", jobs: []repoJob{remediate, hot, older},
			logs: map[string][]map[string]any{"hot": osvOff}, want: "hot"},
		{name: "the newest job of another reason is taken", jobs: []repoJob{remediate, hot, older},
			logs: map[string][]map[string]any{"hot": osvOn, "old": osvOff}, want: "hot", fails: "has the OSV lookup"},
		{name: "an active job of another reason is waited for", jobs: []repoJob{running, remediate},
			logs: map[string][]map[string]any{"hot": osvOff}, reasons: map[string]string{"hot": "schedule-hot"},
			want: "hot", wantRsn: "schedule-hot", waited: []string{"hot"}},
		// Spec 4.7.2: an enqueue that joins a pending entry takes the reason
		// of the higher priority (remediate 85 is above every reason that no
		// user starts), and the entry keeps its ID.
		{name: "a pending job of another reason that ran as remediate: a new job", jobs: []repoJob{pending, remediate},
			logs: map[string][]map[string]any{"hot": osvOn, "new": osvOff}, reasons: map[string]string{"hot": remediateReason},
			newReason: "api-request", want: "new", wantRsn: "api-request", waited: []string{"hot", "new"}},
		{name: "a pending job that a user request joined", jobs: []repoJob{pending},
			logs: map[string][]map[string]any{"hot": osvOff}, reasons: map[string]string{"hot": "api-request"},
			want: "hot", wantRsn: "api-request", waited: []string{"hot"}},
		{name: "OSV lookup without the update lookup fails", jobs: []repoJob{hot},
			logs: map[string][]map[string]any{"hot": osvOnly}, want: "hot", fails: "has the OSV lookup"},
		{name: "only remediate jobs: a new job", jobs: []repoJob{remediate}, newReason: "api-request",
			logs: map[string][]map[string]any{"new": osvOff}, want: "new", waited: []string{"new"}},
		{name: "no job at all: a new job", newReason: "api-request",
			logs: map[string][]map[string]any{"new": osvOff}, want: "new", waited: []string{"new"}},
		{name: "a job of another reason without a log: a new job", jobs: []repoJob{remediate, hot}, newReason: "api-request",
			logs: map[string][]map[string]any{"new": osvOff}, want: "new", waited: []string{"new"}},
		{name: "a log that ends before the lookup: a new job", jobs: []repoJob{hot}, newReason: "api-request",
			logs: map[string][]map[string]any{"hot": early, "new": osvOff}, want: "new", waited: []string{"new"}},
		{name: "the new job has the OSV lookup", jobs: []repoJob{remediate}, newReason: "api-request",
			logs: map[string][]map[string]any{"new": osvOn}, want: "new", waited: []string{"new"}, fails: "has the OSV lookup"},
		{name: "the new job has no log", jobs: []repoJob{remediate}, newReason: "api-request",
			want: "new", waited: []string{"new"}, fails: "no contrast job"},
		{name: "the new job ends before the lookup", jobs: []repoJob{remediate}, newReason: "api-request",
			logs: map[string][]map[string]any{"new": early}, want: "new", waited: []string{"new"}, fails: "no contrast job"},
		{name: "the new job joined a pending remediate entry", jobs: []repoJob{remediate}, newReason: remediateReason,
			logs: map[string][]map[string]any{"new": osvOn}, want: "new", waited: []string{"new"}, fails: "no contrast job"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeContrast{jobs: c.jobs, logs: c.logs, reasons: c.reasons, newReason: c.newReason}
			got, err := sp11Contrast(f.api(t))
			switch {
			case c.fails == "" && err != nil:
				t.Errorf("error %v, want none", err)
			case c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails)):
				t.Errorf("error %v, want one with %q", err, c.fails)
			}
			if got.JobID != c.want {
				t.Errorf("contrast job %q, want %q", got.JobID, c.want)
			}
			if c.wantRsn != "" && got.Reason != c.wantRsn {
				t.Errorf("contrast job reason %q, want %q", got.Reason, c.wantRsn)
			}
			if got.Enqueued != (c.want == "new") || f.enqueued != map[bool]int{true: 1}[c.want == "new"] {
				t.Errorf("enqueued %v (%d calls), want a new job: %v", got.Enqueued, f.enqueued, c.want == "new")
			}
			if !slices.Equal(f.waited, c.waited) {
				t.Errorf("waited for %v, want %v", f.waited, c.waited)
			}
		})
	}
}
