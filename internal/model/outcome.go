package model

// Outcome is the closed Plumbline outcome of a job attempt (Spec 5.9.2, U-09):
// the columns job_attempt.outcome and job_history.outcome (Spec 3.2.6).
type Outcome string

const (
	OutcomeSuccess           Outcome = "success"
	OutcomeCLIError          Outcome = "cli-error"
	OutcomeUnknownError      Outcome = "unknown-error"
	OutcomeTimeout           Outcome = "timeout"
	OutcomeKernelOutOfMemory Outcome = "kernel-out-of-memory"
	OutcomeResourceLimit     Outcome = "resource-limit"
	OutcomeInfraFailure      Outcome = "infra-failure"
	OutcomeAccessTokenError  Outcome = "access-token-error"
	OutcomeCancelled         Outcome = "cancelled"
	OutcomePurged            Outcome = "purged"
)

// Outcomes lists the 10 values in the order of the CHECK lists of
// job_attempt.outcome and job_history.outcome.
var Outcomes = []Outcome{
	OutcomeSuccess, OutcomeCLIError, OutcomeUnknownError, OutcomeTimeout, OutcomeKernelOutOfMemory,
	OutcomeResourceLimit, OutcomeInfraFailure, OutcomeAccessTokenError, OutcomeCancelled, OutcomePurged,
}

// Valid reports whether o is one of the 10 outcomes.
func (o Outcome) Valid() bool { return contains(Outcomes, o) }

// ParseOutcome returns s as an Outcome, or an error for an unknown value.
func ParseOutcome(s string) (Outcome, error) { return parseEnum("outcome", Outcomes, s) }

// Termination is the EE TerminationSummary of the outcome (Spec 5.9.2 table,
// column "EE TerminationSummary"). It returns "" for an unknown outcome.
func (o Outcome) Termination() Termination {
	switch o {
	case OutcomeSuccess:
		return TerminationSuccess
	case OutcomeCLIError, OutcomeKernelOutOfMemory, OutcomeResourceLimit:
		return TerminationCLIError
	case OutcomeUnknownError:
		return TerminationUnknownError
	case OutcomeTimeout:
		return TerminationTimeout
	case OutcomeInfraFailure:
		return TerminationWorkerFailure
	case OutcomeAccessTokenError:
		return TerminationAccessTokenError
	case OutcomeCancelled, OutcomePurged:
		return TerminationPurged
	}
	return ""
}

// ErrName is the JobSummary.err.name of the outcome (Spec 5.9.2 table, column
// "err.name"), or "" if the outcome has none.
func (o Outcome) ErrName() string {
	switch o {
	case OutcomeKernelOutOfMemory, OutcomeResourceLimit, OutcomeInfraFailure, OutcomeCancelled, OutcomePurged:
		return string(o)
	}
	return ""
}

// Retries is the number of retries that the outcome allows (Spec 5.9.2,
// Spec 5.10.2, ADR-022): one for infra-failure and access-token-error, else none.
func (o Outcome) Retries() int {
	if o == OutcomeInfraFailure || o == OutcomeAccessTokenError {
		return 1
	}
	return 0
}

// Flag is one outcome flag (Spec 5.9.2, ADR-026): the elements of
// job_attempt.flags and job_history.flags (Spec 3.2.6).
type Flag string

const (
	// FlagChildOOM: OOMKilled with exit code 0; a child process ran out of memory.
	FlagChildOOM Flag = "child-oom"
	// FlagLoggedErrors: exit code 1 with a "Repository finished" line.
	FlagLoggedErrors Flag = "logged-errors"
	// FlagIngestTimeout: no job_result within the ingest wait.
	FlagIngestTimeout Flag = "ingest-timeout"
	// FlagNoReport: no report upload.
	FlagNoReport Flag = "no-report"
)

// Flags lists the 4 values in the order of the CHECK lists of the flags columns.
var Flags = []Flag{FlagChildOOM, FlagLoggedErrors, FlagIngestTimeout, FlagNoReport}

// Valid reports whether f is one of the 4 flags.
func (f Flag) Valid() bool { return contains(Flags, f) }

// Termination is the EE TerminationSummary (OA:L2652-L2662): the column
// job_history.termination (Spec 3.2.6). Plumbline never sets
// error-fetching-new-job (U-09), so the type has no such value.
type Termination string

const (
	TerminationSuccess          Termination = "success"
	TerminationCLIError         Termination = "cli-error"
	TerminationUnknownError     Termination = "unknown-error"
	TerminationTimeout          Termination = "timeout"
	TerminationWorkerFailure    Termination = "worker-failure"
	TerminationAccessTokenError Termination = "access-token-error"
	TerminationPurged           Termination = "purged"
)

// Terminations lists the values in the order of the CHECK list of job_history.termination.
var Terminations = []Termination{
	TerminationSuccess, TerminationCLIError, TerminationUnknownError, TerminationTimeout,
	TerminationWorkerFailure, TerminationAccessTokenError, TerminationPurged,
}

// Valid reports whether t is a value of the CHECK list of job_history.termination.
func (t Termination) Valid() bool { return contains(Terminations, t) }
