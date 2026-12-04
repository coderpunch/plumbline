package jobpod

import "github.com/coderpunch/plumbline/internal/model"

// This file holds the input and the output types of the classifier of
// Spec 5.9.6. The Go block of Spec 5.9.6 (package execution) is copied here
// verbatim, with these changes:
//
//   - Design choice: Outcome is an alias of model.Outcome, so that the closed
//     enum of Spec 5.9.2 has one definition.
//   - The function is declared in the implementation file of the classifier:
//
//     // Classify applies the rules of Section 5.9.3 in order. r is nil after an ingest timeout.
//     func Classify(p PodFacts, r *JobResult, c ControllerFacts) Classification
//
//     The classifier is a pure function. A table test covers each rule of
//     Spec 5.9.3.

type Outcome = model.Outcome // closed enum of Section 5.9.2

type PodFacts struct {
	ReachedRunning bool
	NeverStarted   string // "", "create-refused", "image-pull", "unschedulable", "sandbox", "init-failed", "maxpending"
	Reason         string // status.reason, for example "DeadlineExceeded" or "Evicted"
	Message        string // status.message
	ExitCode       *int32 // container renovate; nil if it never ended
	TermReason     string // terminated.reason after the second read: "OOMKilled", "Error", "Completed"
	NodeLost       bool
	DeletedByOther bool
}

// Values of PodFacts.NeverStarted: the cases of rule 4 of Spec 5.9.3.
const (
	NeverStartedCreateRefused = "create-refused" // admission denial or an object that is not valid
	NeverStartedImagePull     = "image-pull"
	NeverStartedUnschedulable = "unschedulable"
	NeverStartedSandbox       = "sandbox"
	NeverStartedInitFailed    = "init-failed" // init container prepare failed
	NeverStartedMaxPending    = "maxpending"  // maxPending passed (Spec 5.1.6)
)

type JobResult struct { // plumbline-api ingest; untrusted, one repository
	FinishedLine  bool
	CLIStatus     string // activated, onboarded, onboarding, disabled, unknown
	CLIResult     string // for example done, disk-space, out-of-memory
	ReportPresent bool
}

type ControllerFacts struct {
	CancelledByUser   bool // job_cancel reason "user" (rule 1)
	CancelledBySystem bool // job_cancel reason "suspend" or "removed" (rule 2)
	MintFailed        bool
	InfraInARow       int // infra-failure outcomes of this repository just before this job
}

type Classification struct {
	Outcome    Outcome
	EESummary  string   // TerminationSummary
	ErrName    string   // JobSummary.err.name
	RepoStatus string   // "" means unchanged
	Flags      []string // child-oom, logged-errors, ingest-timeout, no-report
	Retry      bool
}
