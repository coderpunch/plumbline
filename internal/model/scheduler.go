package model

import "regexp"

// SchedulerName is the name of a scheduler: the column scheduler_state.name
// and scheduler_fire.name (Spec 3.2.8, Spec 4.4).
type SchedulerName string

// The global schedulers (Spec 3.2.8 rule of scheduler_state.name). The first
// five give the EE Scheduler object (OA:L2512-L2527).
const (
	SchedulerAppSync        SchedulerName = "app-sync"
	SchedulerHot            SchedulerName = "schedule-hot"
	SchedulerCold           SchedulerName = "schedule-cold"
	SchedulerCapped         SchedulerName = "schedule-capped"
	SchedulerAll            SchedulerName = "schedule-all"
	SchedulerLogCleanup     SchedulerName = "log-cleanup"
	SchedulerHistoryCleanup SchedulerName = "history-cleanup"
	SchedulerRollupRepair   SchedulerName = "rollup-repair"
	SchedulerRemediateScan  SchedulerName = "remediate-scan"
)

// SchedulerNames lists the global schedulers in the order of Spec 3.2.8.
var SchedulerNames = []SchedulerName{
	SchedulerAppSync, SchedulerHot, SchedulerCold, SchedulerCapped, SchedulerAll,
	SchedulerLogCleanup, SchedulerHistoryCleanup, SchedulerRollupRepair, SchedulerRemediateScan,
}

// schedulerNameRe is the CHECK of scheduler_state.name (Spec 3.2.8).
var schedulerNameRe = regexp.MustCompile(`^[a-z][a-z-]{1,39}$`)

// Valid reports whether n matches the CHECK of scheduler_state.name. A
// repository rule adds names of the form <scheduler>-<rule name> (Spec 4.4.7),
// so the set of valid names is open.
func (n SchedulerName) Valid() bool { return schedulerNameRe.MatchString(string(n)) }

// Global reports whether n is one of the global schedulers of Spec 3.2.8.
func (n SchedulerName) Global() bool { return contains(SchedulerNames, n) }

// JobScheduler is one of the four job schedulers HOT, COLD, CAPPED and ALL
// (Spec 4.4.1, EE-024 to EE-027). Its value is the key under schedulers and
// under repositoryRules[].schedule (Spec 4.4.7, Spec 9.2).
type JobScheduler string

const (
	JobSchedulerHot    JobScheduler = "hot"
	JobSchedulerCold   JobScheduler = "cold"
	JobSchedulerCapped JobScheduler = "capped"
	JobSchedulerAll    JobScheduler = "all"
)

// JobSchedulers lists the four schedulers in the check order of the value
// always (Spec 4.4.2: HOT, COLD, CAPPED and then ALL).
var JobSchedulers = []JobScheduler{JobSchedulerHot, JobSchedulerCold, JobSchedulerCapped, JobSchedulerAll}

// Valid reports whether s is one of the four job schedulers.
func (s JobScheduler) Valid() bool { return contains(JobSchedulers, s) }

// Name is the scheduler_state name of the global value (Spec 3.2.8).
func (s JobScheduler) Name() SchedulerName {
	if !s.Valid() {
		return ""
	}
	return SchedulerName("schedule-" + string(s))
}

// Reason is the job reason of the scheduler (Spec 4.4.1).
func (s JobScheduler) Reason() Reason {
	if !s.Valid() {
		return ""
	}
	return Reason("schedule-" + string(s))
}

// schedulerStatuses is the column "Statuses that it selects" of Spec 4.4.1.
var schedulerStatuses = map[JobScheduler][]RepoStatus{
	JobSchedulerHot:    {RepoStatusNew, RepoStatusActivated},
	JobSchedulerCold:   {RepoStatusOnboarded, RepoStatusOnboarding, RepoStatusFailed, RepoStatusUnknown},
	JobSchedulerCapped: {RepoStatusResourceLimit, RepoStatusTimeout, RepoStatusKernelOutOfMemory},
	JobSchedulerAll:    RepoStatuses, // all statuses, disabled also (U-06)
}

// Selects reports whether the scheduler selects repositories with the status
// st (Spec 4.4.1). ALL selects every status, also disabled (U-06).
func (s JobScheduler) Selects(st RepoStatus) bool { return contains(schedulerStatuses[s], st) }

// ruleNameRe is the rule name pattern of a repository rule with a schedule key (Spec 4.4.7).
var ruleNameRe = regexp.MustCompile(`^[a-z][a-z-]{0,30}$`)

// ValidScheduleRuleName reports whether name can be the name of a repository
// rule with a schedule key (Spec 4.4.7).
func ValidScheduleRuleName(name string) bool { return ruleNameRe.MatchString(name) }

// RuleName is the scheduler name of a rule value: <scheduler>-<rule name>,
// for example "cold-apps-hourly" (Spec 4.4.7). It returns "" if s or rule is
// not valid.
func (s JobScheduler) RuleName(rule string) SchedulerName {
	if !s.Valid() || !ValidScheduleRuleName(rule) {
		return ""
	}
	return SchedulerName(string(s) + "-" + rule)
}

// Scheduler values besides a cron expression (Spec 4.4.2, EE-028, U-05).
const (
	CronOff    = "off"
	CronAlways = "always"
)
