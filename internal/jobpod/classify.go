package jobpod

import (
	"strings"

	"github.com/coderpunch/plumbline/internal/model"
)

// Container termination reasons and Pod status reasons that the rules read
// (Spec 5.9.3), and the rule that also raises an alert.
const (
	TermOOMKilled          = "OOMKilled"
	ReasonDeadlineExceeded = "DeadlineExceeded"
	ReasonEvicted          = "Evicted"
	// RuleWrapperInputRefused is rule 10 (exit code 80): infra-failure and an
	// alert (Spec 5.9.3).
	RuleWrapperInputRefused = 10
)

const (
	cliResultOutOfMemory    = "out-of-memory"
	exitSuccess             = 0
	exitLoggedErrors        = 1
	exitResourceGroup       = 3
	firstCLIErrorGroup      = 4
	lastCLIErrorGroup       = 7
	exitWrapperInputRefused = 80
	exitSIGKILL             = 137
	exitSIGTERM             = 143
	repoStatusUnchanged     = ""
	// Spec 5.9.3: the second infra-failure in a row gives the status unknown.
	infraFailuresForUnknown = 2
)

// Classify applies the rules of Section 5.9.3 in order. r is nil after an ingest timeout.
func Classify(p PodFacts, r *JobResult, c ControllerFacts) Classification {
	_, cl := ClassifyRule(p, r, c)
	return cl
}

// ClassifyRule is Classify that also returns the number (1 to 16) of the
// rule of Spec 5.9.3 that matched, for the log and for the alert of rule 10.
func ClassifyRule(p PodFacts, r *JobResult, c ControllerFacts) (int, Classification) {
	rule, o, status, flags := match(p, r, c)
	// Flags that hold for every rule (Spec 5.9.2). Design choice: the
	// ingest flags need an ended container, because only then does the
	// controller wait for job_result (Spec 5.1.5, step 13). Without a
	// job_result the report state is not known, so no-report needs one.
	if p.TermReason == TermOOMKilled && p.ExitCode != nil && *p.ExitCode == exitSuccess {
		flags = append(flags, model.FlagChildOOM)
	}
	if p.ExitCode != nil {
		if r == nil {
			flags = append(flags, model.FlagIngestTimeout)
		} else if !r.ReportPresent {
			flags = append(flags, model.FlagNoReport)
		}
	}
	if o == model.OutcomeInfraFailure && c.InfraInARow+1 >= infraFailuresForUnknown {
		status = model.RepoStatusUnknown
	}
	return rule, Classification{
		Outcome:    o,
		EESummary:  string(o.Termination()),
		ErrName:    o.ErrName(),
		RepoStatus: string(status),
		Flags:      orderFlags(flags),
		Retry:      o.Retries() > 0,
	}
}

// match is the table of Spec 5.9.3: the first rule that matches wins.
func match(p PodFacts, r *JobResult, c ControllerFacts) (int, model.Outcome, model.RepoStatus, []model.Flag) {
	code, ended := int32(0), p.ExitCode != nil
	if ended {
		code = *p.ExitCode
	}
	oom := p.TermReason == TermOOMKilled
	line := r != nil && r.FinishedLine
	switch {
	case c.CancelledByUser:
		return 1, model.OutcomeCancelled, repoStatusUnchanged, nil
	case c.CancelledBySystem:
		return 2, model.OutcomeCancelled, repoStatusUnchanged, nil
	case c.MintFailed:
		return 3, model.OutcomeAccessTokenError, repoStatusUnchanged, nil
	case p.NeverStarted != "" || !p.ReachedRunning:
		return 4, model.OutcomeInfraFailure, repoStatusUnchanged, nil
	// Design choice: "before the container ended" applies to a delete by
	// another client; a lost node is rule 5 at any time (Spec 5.10.4).
	case p.NodeLost || (p.DeletedByOther && !ended):
		return 5, model.OutcomeInfraFailure, repoStatusUnchanged, nil
	case p.Reason == ReasonDeadlineExceeded:
		return 6, model.OutcomeTimeout, model.RepoStatusTimeout, nil
	case p.Reason == ReasonEvicted && evictedForDisk(p.Message):
		return 7, model.OutcomeResourceLimit, model.RepoStatusResourceLimit, nil
	case oom && ended && code != exitSuccess:
		return 8, model.OutcomeKernelOutOfMemory, model.RepoStatusKernelOutOfMemory, nil
	case ended && (code == exitSIGTERM || (code == exitSIGKILL && !oom)):
		return 9, model.OutcomeInfraFailure, repoStatusUnchanged, nil
	case ended && code == exitWrapperInputRefused:
		return RuleWrapperInputRefused, model.OutcomeInfraFailure, repoStatusUnchanged, nil
	case ended && code == exitResourceGroup && r != nil && r.CLIResult == cliResultOutOfMemory:
		return 11, model.OutcomeKernelOutOfMemory, model.RepoStatusKernelOutOfMemory, nil
	case ended && code == exitResourceGroup:
		return 12, model.OutcomeResourceLimit, model.RepoStatusResourceLimit, nil
	case ended && code == exitSuccess && line:
		return 13, model.OutcomeSuccess, cliStatus(r.CLIStatus), nil
	case ended && code == exitSuccess && r == nil:
		// Spec 5.9.3: exit code 0 without a job_result after the ingest
		// wait is success with the repository status unchanged (and the
		// flag ingest-timeout), so an ingest outage changes no status.
		return 13, model.OutcomeSuccess, repoStatusUnchanged, nil
	case ended && code == exitLoggedErrors && line:
		return 14, model.OutcomeSuccess, cliStatus(r.CLIStatus), []model.Flag{model.FlagLoggedErrors}
	case ended && code >= firstCLIErrorGroup && code <= lastCLIErrorGroup:
		return 15, model.OutcomeCLIError, model.RepoStatusFailed, nil
	default:
		return 16, model.OutcomeUnknownError, model.RepoStatusUnknown, nil
	}
}

// evictedForDisk reports whether the eviction message names the ephemeral
// storage or an emptyDir volume (rule 7). The kubelet writes, for example,
// "Pod ephemeral local storage usage exceeds the total limit of containers
// 12Gi." and "Usage of EmptyDir volume \"tmp\" exceeds the limit \"8Gi\".".
func evictedForDisk(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "ephemeral") || strings.Contains(m, "emptydir")
}

// cliStatus maps the untrusted cli_status of job_result to a repository
// status (rules 13 and 14). Design choice: a value outside the five values
// of Spec 5.9.6 gives unknown; plumbline-api validates it already
// (Spec 7.6), so this is a second guard only.
func cliStatus(s string) model.RepoStatus {
	switch st := model.RepoStatus(s); st {
	case model.RepoStatusActivated, model.RepoStatusOnboarded, model.RepoStatusOnboarding,
		model.RepoStatusDisabled, model.RepoStatusUnknown:
		return st
	}
	return model.RepoStatusUnknown
}

// orderFlags returns the flags as strings in the order of model.Flags.
// The result is never nil: the flags columns are NOT NULL (Spec 3.2.6).
func orderFlags(flags []model.Flag) []string {
	out := []string{}
	for _, f := range model.Flags {
		for _, g := range flags {
			if f == g {
				out = append(out, string(f))
				break
			}
		}
	}
	return out
}
