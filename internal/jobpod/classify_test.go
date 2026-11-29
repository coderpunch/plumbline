package jobpod

import (
	"reflect"
	"testing"

	"github.com/coderpunch/plumbline/internal/model"
)

func code(c int32) *int32 { return &c }

// ran is a Pod that reached Running and whose container ended with c.
func ran(c int32) PodFacts {
	return PodFacts{ReachedRunning: true, ExitCode: code(c), TermReason: "Error"}
}

func finished(status string) *JobResult {
	return &JobResult{FinishedLine: true, CLIStatus: status, CLIResult: "done", ReportPresent: true}
}

func withReason(p PodFacts, reason, msg string) PodFacts { p.Reason, p.Message = reason, msg; return p }
func withTerm(p PodFacts, term string) PodFacts          { p.TermReason = term; return p }

// TestClassifyRules has one case for each rule of Spec 5.9.3 (UT for Spec
// 5.9.6), with the outcome, the EE summary, err.name, the repository status,
// the flags and the retry of the table of Spec 5.9.2.
func TestClassifyRules(t *testing.T) {
	none := []string{}
	cases := []struct {
		name string
		p    PodFacts
		r    *JobResult
		c    ControllerFacts
		rule int
		want Classification
	}{
		{"1 user cancel", ran(143), finished("activated"), ControllerFacts{CancelledByUser: true}, 1,
			Classification{model.OutcomeCancelled, "purged", "cancelled", "", none, false}},
		{"2 system stop", ran(143), finished("activated"), ControllerFacts{CancelledBySystem: true}, 2,
			Classification{model.OutcomeCancelled, "purged", "cancelled", "", none, false}},
		{"3 mint failed", PodFacts{}, nil, ControllerFacts{MintFailed: true}, 3,
			Classification{model.OutcomeAccessTokenError, "access-token-error", "", "", none, true}},
		{"4 never started: image pull", PodFacts{NeverStarted: NeverStartedImagePull}, nil, ControllerFacts{}, 4,
			Classification{model.OutcomeInfraFailure, "worker-failure", "infra-failure", "", none, true}},
		{"5 node lost", PodFacts{ReachedRunning: true, NodeLost: true}, nil, ControllerFacts{}, 5,
			Classification{model.OutcomeInfraFailure, "worker-failure", "infra-failure", "", none, true}},
		{"6 deadline", withReason(ran(143), ReasonDeadlineExceeded, "Pod was active on the node longer than the specified deadline"),
			finished("activated"), ControllerFacts{}, 6,
			Classification{model.OutcomeTimeout, "timeout", "", "timeout", none, false}},
		{"7 evicted for an emptyDir", withReason(ran(137), ReasonEvicted, `Usage of EmptyDir volume "tmp" exceeds the limit "8Gi". `),
			nil, ControllerFacts{}, 7,
			Classification{model.OutcomeResourceLimit, "cli-error", "resource-limit", "resource-limit", []string{"ingest-timeout"}, false}},
		{"8 guest OOM", withTerm(ran(137), TermOOMKilled), &JobResult{}, ControllerFacts{}, 8,
			Classification{model.OutcomeKernelOutOfMemory, "cli-error", "kernel-out-of-memory", "kernel-out-of-memory", []string{"no-report"}, false}},
		{"9 SIGTERM from outside", ran(143), &JobResult{ReportPresent: true}, ControllerFacts{}, 9,
			Classification{model.OutcomeInfraFailure, "worker-failure", "infra-failure", "", none, true}},
		{"10 wrapper input refused", ran(80), &JobResult{ReportPresent: true}, ControllerFacts{}, 10,
			Classification{model.OutcomeInfraFailure, "worker-failure", "infra-failure", "", none, true}},
		{"11 exit 3 out-of-memory", ran(3), &JobResult{FinishedLine: true, CLIResult: "out-of-memory", ReportPresent: true}, ControllerFacts{}, 11,
			Classification{model.OutcomeKernelOutOfMemory, "cli-error", "kernel-out-of-memory", "kernel-out-of-memory", none, false}},
		{"12 exit 3 disk-space", ran(3), &JobResult{FinishedLine: true, CLIResult: "disk-space", ReportPresent: true}, ControllerFacts{}, 12,
			Classification{model.OutcomeResourceLimit, "cli-error", "resource-limit", "resource-limit", none, false}},
		{"13 success", withTerm(ran(0), "Completed"), finished("onboarding"), ControllerFacts{}, 13,
			Classification{model.OutcomeSuccess, "success", "", "onboarding", none, false}},
		{"14 exit 1 with the line", ran(1), finished("activated"), ControllerFacts{}, 14,
			Classification{model.OutcomeSuccess, "success", "", "activated", []string{"logged-errors"}, false}},
		{"15 cli error group", ran(5), finished("activated"), ControllerFacts{}, 15,
			Classification{model.OutcomeCLIError, "cli-error", "", "failed", none, false}},
		{"16 exit 8", ran(8), finished("activated"), ControllerFacts{}, 16,
			Classification{model.OutcomeUnknownError, "unknown-error", "", "unknown", none, false}},
	}
	seen := map[int]bool{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule, got := ClassifyRule(tc.p, tc.r, tc.c)
			if rule != tc.rule {
				t.Errorf("rule = %d, want %d", rule, tc.rule)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Classify() = %+v\nwant         %+v", got, tc.want)
			}
			if !reflect.DeepEqual(Classify(tc.p, tc.r, tc.c), got) {
				t.Errorf("Classify and ClassifyRule differ")
			}
		})
		seen[tc.rule] = true
	}
	for i := 1; i <= 16; i++ {
		if !seen[i] {
			t.Errorf("no case for rule %d", i)
		}
	}
}

// TestClassifyRuleOrder: when the facts of two rules hold, the first rule of
// Spec 5.9.3 wins.
func TestClassifyRuleOrder(t *testing.T) {
	oomFail := withTerm(ran(137), TermOOMKilled)
	cases := []struct {
		name string
		p    PodFacts
		r    *JobResult
		c    ControllerFacts
		rule int
	}{
		{"1 before 2 and 3", ran(0), nil, ControllerFacts{CancelledByUser: true, CancelledBySystem: true, MintFailed: true}, 1},
		{"2 before 3", PodFacts{}, nil, ControllerFacts{CancelledBySystem: true, MintFailed: true}, 2},
		{"3 before 4", PodFacts{NeverStarted: NeverStartedCreateRefused}, nil, ControllerFacts{MintFailed: true}, 3},
		{"4 before 5", PodFacts{NeverStarted: NeverStartedMaxPending, NodeLost: true}, nil, ControllerFacts{}, 4},
		{"5 before 6", withReason(PodFacts{ReachedRunning: true, NodeLost: true}, ReasonDeadlineExceeded, ""), nil, ControllerFacts{}, 5},
		{"6 before 7", withReason(ran(143), ReasonDeadlineExceeded, "ephemeral"), nil, ControllerFacts{}, 6},
		{"7 before 8", withReason(oomFail, ReasonEvicted, "Pod ephemeral local storage usage exceeds the total limit of containers 12Gi."), nil, ControllerFacts{}, 7},
		{"8 before 9", oomFail, nil, ControllerFacts{}, 8},
		{"9 before 16: evicted for memory pressure", withReason(ran(137), ReasonEvicted, "The node was low on resource: memory."), nil, ControllerFacts{}, 9},
		{"11 before 12", ran(3), &JobResult{CLIResult: "out-of-memory"}, ControllerFacts{}, 11},
		{"12 without a result", ran(3), nil, ControllerFacts{}, 12},
		{"13 before 16", ran(0), finished("activated"), ControllerFacts{}, 13},
		{"exit 0 without the line is 16", ran(0), &JobResult{FinishedLine: false}, ControllerFacts{}, 16},
		{"exit 1 without the line is 16", ran(1), &JobResult{}, ControllerFacts{}, 16},
		{"exit 2 is 16", ran(2), finished("activated"), ControllerFacts{}, 16},
		{"exit 4 to 7 is 15 also with the line", ran(7), finished("activated"), ControllerFacts{}, 15},
		{"deleted after the container ended is not 5", PodFacts{ReachedRunning: true, DeletedByOther: true, ExitCode: code(0)}, finished("activated"), ControllerFacts{}, 13},
		{"deleted before the container ended is 5", PodFacts{ReachedRunning: true, DeletedByOther: true}, nil, ControllerFacts{}, 5},
		{"running Pod without an exit code is 16", PodFacts{ReachedRunning: true}, nil, ControllerFacts{}, 16},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rule, _ := ClassifyRule(tc.p, tc.r, tc.c); rule != tc.rule {
				t.Errorf("rule = %d, want %d", rule, tc.rule)
			}
		})
	}
}

// TestClassifyNeverStarted: each case of rule 4 gives infra-failure.
func TestClassifyNeverStarted(t *testing.T) {
	for _, ns := range []string{NeverStartedCreateRefused, NeverStartedImagePull, NeverStartedUnschedulable,
		NeverStartedSandbox, NeverStartedInitFailed, NeverStartedMaxPending} {
		rule, got := ClassifyRule(PodFacts{NeverStarted: ns}, nil, ControllerFacts{})
		if rule != 4 || got.Outcome != model.OutcomeInfraFailure || !got.Retry || len(got.Flags) != 0 {
			t.Errorf("%s: rule %d, %+v", ns, rule, got)
		}
	}
}

// TestClassifyFlagsAndExceptions covers the flags of Spec 5.9.2 and the
// rules for a job_result that is not there after the ingest wait.
func TestClassifyFlagsAndExceptions(t *testing.T) {
	cases := []struct {
		name string
		p    PodFacts
		r    *JobResult
		want Classification
		rule int
	}{
		{"exit 0 after an ingest timeout: success, status unchanged", ran(0), nil,
			Classification{model.OutcomeSuccess, "success", "", "", []string{"ingest-timeout"}, false}, 13},
		{"child OOM with exit 0", withTerm(ran(0), TermOOMKilled), finished("activated"),
			Classification{model.OutcomeSuccess, "success", "", "activated", []string{"child-oom"}, false}, 13},
		{"no report", ran(0), &JobResult{FinishedLine: true, CLIStatus: "disabled"},
			Classification{model.OutcomeSuccess, "success", "", "disabled", []string{"no-report"}, false}, 13},
		{"exit 1 after an ingest timeout has no line", ran(1), nil,
			Classification{model.OutcomeUnknownError, "unknown-error", "", "unknown", []string{"ingest-timeout"}, false}, 16},
		{"flag order", withTerm(ran(0), TermOOMKilled), nil,
			Classification{model.OutcomeSuccess, "success", "", "", []string{"child-oom", "ingest-timeout"}, false}, 13},
		{"unknown cli_status is unknown", ran(0), finished("owned-by-job"),
			Classification{model.OutcomeSuccess, "success", "", "unknown", []string{}, false}, 13},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule, got := ClassifyRule(tc.p, tc.r, ControllerFacts{})
			if rule != tc.rule || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ClassifyRule() = %d, %+v\nwant              %d, %+v", rule, got, tc.rule, tc.want)
			}
		})
	}
}

// TestClassifyInfraInARow: the second infra-failure in a row for one
// repository sets the status unknown (Spec 5.9.3, Spec 5.9.6); other
// outcomes do not.
func TestClassifyInfraInARow(t *testing.T) {
	for _, tc := range []struct {
		inARow int
		p      PodFacts
		want   string
	}{
		{0, ran(143), ""},
		{1, ran(143), "unknown"},
		{3, PodFacts{NeverStarted: NeverStartedUnschedulable}, "unknown"},
		{1, ran(5), "failed"},
	} {
		got := Classify(tc.p, &JobResult{ReportPresent: true}, ControllerFacts{InfraInARow: tc.inARow})
		if got.RepoStatus != tc.want {
			t.Errorf("InfraInARow %d, exit %v: status %q, want %q", tc.inARow, tc.p.ExitCode, got.RepoStatus, tc.want)
		}
	}
}

// TestClassifyFlagsNeverNil: the flags columns are NOT NULL (Spec 3.2.6).
func TestClassifyFlagsNeverNil(t *testing.T) {
	if got := Classify(PodFacts{}, nil, ControllerFacts{CancelledByUser: true}); got.Flags == nil {
		t.Errorf("Flags is nil")
	}
}
