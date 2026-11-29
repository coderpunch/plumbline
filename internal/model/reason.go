package model

// Reason is the EE JobReason of a job: the column job.reason (Spec 3.2.6,
// Spec 4.6, EE-033, OA:L2528-L2553). It has 23 values.
type Reason string

const (
	ReasonAutomerge             Reason = "automerge"
	ReasonManualPRMerge         Reason = "manual-pr-merge"
	ReasonRebaseRequest         Reason = "rebase-request"
	ReasonDependencyDashboard   Reason = "dependency-dashboard"
	ReasonOnboardingUpdate      Reason = "onboarding-update"
	ReasonMainCommit            Reason = "main-commit"
	ReasonRenovateConfigCommit  Reason = "renovate-config-commit"
	ReasonPRUpdate              Reason = "pr-update"
	ReasonManualPRClose         Reason = "manual-pr-close"
	ReasonClosedPRRename        Reason = "closed-pr-rename"
	ReasonHourly                Reason = "hourly" // no Plumbline producer; wire compatibility only (Spec 4.4.1)
	ReasonScheduleAll           Reason = "schedule-all"
	ReasonScheduleCapped        Reason = "schedule-capped"
	ReasonScheduleCold          Reason = "schedule-cold"
	ReasonScheduleHot           Reason = "schedule-hot"
	ReasonInstalled             Reason = "installed"
	ReasonUnsuspend             Reason = "unsuspend"
	ReasonRepositoriesAdded     Reason = "repositories-added"
	ReasonRepositoriesAddedSync Reason = "repositories-added-sync"
	ReasonRemediate             Reason = "remediate"
	ReasonAPIRequest            Reason = "api-request"
	ReasonWebUI                 Reason = "web-ui"
	ReasonPackageAPIRequest     Reason = "package-api-request"
)

// Reasons lists the 23 values in the order of the CHECK list of job.reason.
var Reasons = []Reason{
	ReasonAutomerge, ReasonManualPRMerge, ReasonRebaseRequest, ReasonDependencyDashboard,
	ReasonOnboardingUpdate, ReasonMainCommit, ReasonRenovateConfigCommit, ReasonPRUpdate,
	ReasonManualPRClose, ReasonClosedPRRename, ReasonHourly, ReasonScheduleAll, ReasonScheduleCapped,
	ReasonScheduleCold, ReasonScheduleHot, ReasonInstalled, ReasonUnsuspend, ReasonRepositoriesAdded,
	ReasonRepositoriesAddedSync, ReasonRemediate, ReasonAPIRequest, ReasonWebUI, ReasonPackageAPIRequest,
}

// basePriority is the table of Spec 4.6 (ADR-021). A higher number runs first.
var basePriority = map[Reason]int{
	ReasonAPIRequest:            130,
	ReasonWebUI:                 130,
	ReasonRebaseRequest:         120,
	ReasonDependencyDashboard:   110,
	ReasonOnboardingUpdate:      100,
	ReasonPRUpdate:              90,
	ReasonRemediate:             85,
	ReasonClosedPRRename:        80,
	ReasonManualPRMerge:         70,
	ReasonRepositoriesAdded:     60,
	ReasonRepositoriesAddedSync: 60,
	ReasonInstalled:             50,
	ReasonUnsuspend:             50,
	ReasonMainCommit:            40,
	ReasonRenovateConfigCommit:  40,
	ReasonAutomerge:             30,
	ReasonPackageAPIRequest:     25,
	ReasonManualPRClose:         20,
	ReasonHourly:                10,
	ReasonScheduleHot:           10,
	ReasonScheduleCold:          10,
	ReasonScheduleCapped:        10,
	ReasonScheduleAll:           10,
}

// Valid reports whether r is one of the 23 EE JobReason values.
func (r Reason) Valid() bool { _, ok := basePriority[r]; return ok }

// ParseReason returns s as a Reason, or an error for an unknown value.
// limits.jobPriorities uses it: an unknown reason stops the start (Spec 4.6).
func ParseReason(s string) (Reason, error) { return parseEnum("job reason", Reasons, s) }

// BasePriority returns the priority of the table of Spec 4.6 (ADR-021), or 0
// for an unknown reason. limits.jobPriorities can override it; Spec 4.6 gives
// the effective priority.
func (r Reason) BasePriority() int { return basePriority[r] }

// RemediateBoost is the priority boost of a schedule-* entry for a repository
// with repo.vulnerable_at while the remediate scheduler is on (Spec 4.6, Spec 4.11.7).
const RemediateBoost = 5

// Scheduled reports whether r is one of the reasons of a scheduler:
// hourly, schedule-hot, schedule-cold, schedule-capped and schedule-all.
// The remediate boost of Spec 4.6 applies only to these.
func (r Reason) Scheduled() bool {
	switch r {
	case ReasonHourly, ReasonScheduleHot, ReasonScheduleCold, ReasonScheduleCapped, ReasonScheduleAll:
		return true
	}
	return false
}

// MetricQueueType is the queue type label of the job metrics (Spec 4.6, EE-035):
// "schedule-hot" for hourly and schedule-hot, the scheduler name for the
// other schedule-* reasons, and "requested" for all other reasons.
func (r Reason) MetricQueueType() string {
	switch r {
	case ReasonHourly, ReasonScheduleHot:
		return "schedule-hot"
	case ReasonScheduleCold, ReasonScheduleCapped, ReasonScheduleAll:
		return string(r)
	}
	return "requested"
}

// EffectivePriority computes the effective priority of Spec 4.6:
// base + offset of the repository rule + RemediateBoost if boost applies to
// a scheduled reason, and never below 0. base is BasePriority or the value of
// limits.jobPriorities.
func EffectivePriority(r Reason, base, ruleOffset int, vulnerableAndRemediateOn bool) int {
	p := base + ruleOffset
	if vulnerableAndRemediateOn && r.Scheduled() {
		p += RemediateBoost
	}
	return max(p, 0)
}
