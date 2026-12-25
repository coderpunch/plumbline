package rules

import (
	"fmt"
	"sort"
	"strings"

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

// Resolved holds the rule values of one repository (Spec 4.3.2, Spec 9.2
// repositoryRules). App Sync and the schedulers read Enabled,
// PriorityOffset and Schedule; the start reads Class and JobTimeoutMinutes
// (Spec 5.6.3); the job configuration reads HostRulesFiles and Untrusted
// (Spec 6.3).
type Resolved struct {
	// Enabled is the value of the winning rule with an enabled key, or nil.
	Enabled *bool
	// PriorityOffset is the priorityOffset of the winning rule (Spec 4.6).
	PriorityOffset int
	// Schedule holds the schedulers that a rule changes for the repository.
	Schedule map[model.JobScheduler]ScheduleValue
	// Class is the size class of the winning rule with a class key, or "".
	Class string
	// JobTimeoutMinutes is the value of the winning rule with a
	// jobTimeoutMinutes key, or nil.
	JobTimeoutMinutes *int
	// HostRulesFiles are the hostRulesFiles of the winning rule with the
	// key, or nil (Spec 6.3: they give the credential set).
	HostRulesFiles []config.Path
	// Untrusted reports whether a matching rule sets trust: untrusted
	// (Spec 6.3 "Read-only rules": the first rule that matches wins).
	Untrusted bool
}

// Disabled reports whether a rule sets enabled: false (Spec 4.3.2).
func (r Resolved) Disabled() bool { return r.Enabled != nil && !*r.Enabled }

// RunValues returns the effective size class and jobTimeoutMinutes of a
// job in the pool p (Spec 9.2, Spec 5.6.3): the value of the winning rule,
// else the pool value (which holds the limits.* value after the load), and
// defaultClass for a pool without a class.
func (r Resolved) RunValues(p config.Pool, defaultClass string) (class string, timeoutMinutes int) {
	class, timeoutMinutes = p.Class, p.JobTimeoutMinutes
	if class == "" {
		class = defaultClass
	}
	if r.Class != "" {
		class = r.Class
	}
	if r.JobTimeoutMinutes != nil {
		timeoutMinutes = *r.JobTimeoutMinutes
	}
	return class, timeoutMinutes
}

// Resolve returns the rule values for the repository fullName. A rule sets
// a field when the key is in the file; an explicit priorityOffset: 0 also
// sets it (Spec 9.2). Without a rule that sets it, priorityOffset is 0.
func (r *Resolver) Resolve(fullName string) Resolved {
	out := Resolved{}
	if r == nil {
		return out
	}
	var (
		enabled, offset, class, timeout, files *compiled
		sched                                  = map[model.JobScheduler]*compiled{}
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
		if c.rule.PriorityOffset != nil {
			pick(&offset, c)
		}
		if c.rule.Class != "" {
			pick(&class, c)
		}
		if c.rule.JobTimeoutMinutes != nil {
			pick(&timeout, c)
		}
		if len(c.rule.HostRulesFiles) > 0 {
			pick(&files, c)
		}
		if c.rule.Trust == "untrusted" {
			out.Untrusted = true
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
		out.PriorityOffset = *offset.rule.PriorityOffset
	}
	if class != nil {
		out.Class = class.rule.Class
	}
	if timeout != nil {
		v := *timeout.rule.JobTimeoutMinutes
		out.JobTimeoutMinutes = &v
	}
	if files != nil {
		out.HostRulesFiles = files.rule.HostRulesFiles
	}
	for js, c := range sched {
		if out.Schedule == nil {
			out.Schedule = map[model.JobScheduler]ScheduleValue{}
		}
		out.Schedule[js] = ScheduleValue{Rule: c.rule.Name, Value: scheduleValues(c.rule.Schedule)[js]}
	}
	return out
}

// Matching returns the rules that match the repository fullName, the
// weakest first (Spec 5.4.2 layer 4, ADR-016): the job configuration merges
// them in this order, so the strongest rule merges last and wins.
func (r *Resolver) Matching(fullName string) []config.RepositoryRule {
	if r == nil {
		return nil
	}
	var out []config.RepositoryRule
	for _, c := range r.ordered() {
		if c.list.Match(fullName) {
			out = append(out, c.rule)
		}
	}
	return out
}

// All returns every rule, the weakest first (the order of Matching). The
// configuration check job merges all rules (Spec 5.16.2).
func (r *Resolver) All() []config.RepositoryRule {
	if r == nil {
		return nil
	}
	out := make([]config.RepositoryRule, 0, len(r.rules))
	for _, c := range r.ordered() {
		out = append(out, c.rule)
	}
	return out
}

// ordered returns the compiled rules, the weakest first.
func (r *Resolver) ordered() []*compiled {
	m := make([]*compiled, len(r.rules))
	for i := range r.rules {
		m[i] = &r.rules[i]
	}
	sort.SliceStable(m, func(i, j int) bool { return m[j].beats(*m[i]) })
	return m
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
// a schedule-* reason of a vulnerable repository (repo.vulnerable_at set)
// while the remediate scheduler is on for the tenant of the organization
// org (cfg.RemediateFor(org).Enabled; Design choice: M5 Q-66); never below
// 0. A caller without a vulnerable flag passes vulnerable false.
func Priority(cfg *config.Config, reason model.Reason, org string, offset int, vulnerable bool) int {
	base := reason.BasePriority()
	if v, ok := cfg.Limits.JobPriorities[string(reason)]; ok {
		base = v
	}
	return model.EffectivePriority(reason, base, offset, vulnerable && cfg.RemediateFor(org).Enabled)
}

// OrgOf returns the organization of a repository full name <org>/<repo>:
// the text before the first '/', or the whole name without one.
func OrgOf(fullName string) string {
	org, _, _ := strings.Cut(fullName, "/")
	return org
}
