package rules

import (
	"fmt"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// Resolver applies repositoryRules to one repository (Spec 9.2
// repositoryRules, ADR-016). For each field, the rule that wins among the
// rules that match and set the field gives the value: exact rules win over
// glob rules; within the same kind, higher precedence wins, then the later
// rule in the file.
type Resolver struct {
	rules []compiled
}

type compiled struct {
	index int
	exact bool
	rule  config.RepositoryRule
	list  *List
}

// NewResolver compiles the rules. It returns an error for a match pattern
// that does not compile (the loader refuses such a file before, CHK of Spec 9.8).
func NewResolver(rs []config.RepositoryRule) (*Resolver, error) {
	r := &Resolver{}
	for i, rule := range rs {
		l, err := Compile(rule.Match)
		if err != nil {
			return nil, fmt.Errorf("repositoryRules[%d].match: %w", i, err)
		}
		r.rules = append(r.rules, compiled{index: i, exact: rule.IsExact(), rule: rule, list: l})
	}
	return r, nil
}

// beats reports whether a wins over b (Spec 9.2 repositoryRules order).
func (a compiled) beats(b compiled) bool {
	if a.exact != b.exact {
		return a.exact
	}
	if a.rule.Precedence != b.rule.Precedence {
		return a.rule.Precedence > b.rule.Precedence
	}
	return a.index > b.index
}

// ScheduleValue is the value of one scheduler that a rule sets for a
// repository (Spec 4.4.7).
type ScheduleValue struct {
	Rule  string           // the rule name
	Value config.Scheduler // off, always or a cron expression
}

// Resolved holds the rule values of one repository that App Sync and the
// schedulers read (Spec 4.3.2).
type Resolved struct {
	// Enabled is the value of the winning rule with an enabled key, or nil.
	Enabled *bool
	// PriorityOffset is the priorityOffset of the winning rule (Spec 4.6).
	PriorityOffset int
	// Schedule holds the schedulers that a rule changes for the repository.
	Schedule map[model.JobScheduler]ScheduleValue
}

// Disabled reports whether a rule sets enabled: false (Spec 4.3.2).
func (r Resolved) Disabled() bool { return r.Enabled != nil && !*r.Enabled }

// Resolve returns the rule values for the repository fullName.
//
// Design choice: priorityOffset has no "not set" form in the configuration
// types (an int with the default 0), so a rule sets the field only with a
// value other than 0.
func (r *Resolver) Resolve(fullName string) Resolved {
	out := Resolved{}
	if r == nil {
		return out
	}
	var (
		enabled, offset *compiled
		sched           = map[model.JobScheduler]*compiled{}
	)
	pick := func(cur **compiled, c *compiled) {
		if *cur == nil || c.beats(**cur) {
			*cur = c
		}
	}
	for i := range r.rules {
		c := &r.rules[i]
		if !c.list.Match(fullName) {
			continue
		}
		if c.rule.Enabled != nil {
			pick(&enabled, c)
		}
		if c.rule.PriorityOffset != 0 {
			pick(&offset, c)
		}
		if s := c.rule.Schedule; s != nil {
			for js, v := range scheduleValues(s) {
				if v != "" {
					cur := sched[js]
					pick(&cur, c)
					sched[js] = cur
				}
			}
		}
	}
	if enabled != nil {
		v := *enabled.rule.Enabled
		out.Enabled = &v
	}
	if offset != nil {
		out.PriorityOffset = offset.rule.PriorityOffset
	}
	for js, c := range sched {
		if out.Schedule == nil {
			out.Schedule = map[model.JobScheduler]ScheduleValue{}
		}
		out.Schedule[js] = ScheduleValue{Rule: c.rule.Name, Value: scheduleValues(c.rule.Schedule)[js]}
	}
	return out
}

// scheduleValues maps the keys of repositoryRules[].schedule.
func scheduleValues(s *config.RuleSchedule) map[model.JobScheduler]config.Scheduler {
	return map[model.JobScheduler]config.Scheduler{
		model.JobSchedulerHot:    s.Hot,
		model.JobSchedulerCold:   s.Cold,
		model.JobSchedulerCapped: s.Capped,
		model.JobSchedulerAll:    s.All,
	}
}

// RuleSchedulers returns the rule schedulers of the file: one entry for each
// scheduler value of a named rule, with the name <scheduler>-<rule name>
// (Spec 4.4.7), in the order of the file and of HOT, COLD, CAPPED, ALL.
func RuleSchedulers(rs []config.RepositoryRule) []RuleScheduler {
	var out []RuleScheduler
	for _, r := range rs {
		if r.Schedule == nil {
			continue
		}
		vals := scheduleValues(r.Schedule)
		for _, js := range model.JobSchedulers {
			if v := vals[js]; v != "" {
				out = append(out, RuleScheduler{Scheduler: js, Rule: r.Name, Name: js.RuleName(r.Name), Value: v})
			}
		}
	}
	return out
}

// RuleScheduler is one scheduler value of a repository rule (Spec 4.4.7).
type RuleScheduler struct {
	Scheduler model.JobScheduler
	Rule      string
	Name      model.SchedulerName // <scheduler>-<rule name>
	Value     config.Scheduler
}

// Priority is the effective priority of Spec 4.6 for a job of reason:
// the base of the reason table or limits.jobPriorities, plus the
// priorityOffset of the repository rule, plus the remediate boost of 5 for
// a schedule-* reason of a vulnerable repository while the remediate
// scheduler is on; never below 0.
func Priority(cfg *config.Config, reason model.Reason, offset int, vulnerable bool) int {
	base := reason.BasePriority()
	if v, ok := cfg.Limits.JobPriorities[string(reason)]; ok {
		base = v
	}
	return model.EffectivePriority(reason, base, offset, vulnerable && cfg.Schedulers.Remediate.Enabled)
}
