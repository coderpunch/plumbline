package scheduler

import (
	"fmt"
	"time"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// Entry is one scheduler: a scheduler_state row (Spec 3.2.8) with the task
// that its fire inserts (Spec 3.4.4).
type Entry struct {
	Name  model.SchedulerName
	Value string // "off", "always" or a cron expression: scheduler_state.cron
	Cron  *Cron  // nil for off and always

	// The task of a fire (leader.FireRequest).
	Action   model.TaskAction
	Executor model.TaskExecutor
	Priority int
	DedupKey string // "" for schedule-fire

	// Job is the job scheduler of a schedule-fire entry, "" for the others.
	Job model.JobScheduler
	// Rule is the rule name of a rule value (Spec 4.4.7), "" for a global value.
	Rule string
}

// Off reports the value off (Spec 4.4.2).
func (e Entry) Off() bool { return e.Value == model.CronOff }

// Always reports the value always (Spec 4.4.2).
func (e Entry) Always() bool { return e.Value == model.CronAlways }

// jobEntry builds the entry of a global job scheduler or of a rule value.
func jobEntry(name model.SchedulerName, js model.JobScheduler, rule string, v config.Scheduler, loc *time.Location) (Entry, error) {
	e := Entry{Name: name, Value: string(v), Action: model.TaskScheduleFire, Executor: model.ExecutorController,
		Priority: model.TaskScheduleFire.Priority(), Job: js, Rule: rule}
	if v.IsOff() || v.IsAlways() {
		return e, nil
	}
	c, err := ParseCron(string(v), loc)
	if err != nil {
		return Entry{}, fmt.Errorf("scheduler %s: %w", name, err)
	}
	e.Cron = c
	return e, nil
}

// TaskEntry builds the entry of a scheduler whose fire inserts the task of
// action with its fixed dedup key (Spec 3.4.4, Spec 3.6.4, Spec 4.10.2):
// app-sync, history-cleanup, log-cleanup, rollup-repair and remediate-scan.
// value is "off" or a cron expression.
func TaskEntry(name model.SchedulerName, action model.TaskAction, value string, loc *time.Location) (Entry, error) {
	e := Entry{Name: name, Value: value, Action: action, Executor: action.Executor(),
		Priority: action.Priority(), DedupKey: tasks.FixedKey(action)}
	if value == model.CronOff {
		return e, nil
	}
	if value == model.CronAlways {
		return Entry{}, fmt.Errorf("scheduler %s: must be off or a cron expression, not always", name)
	}
	c, err := ParseCron(value, loc)
	if err != nil {
		return Entry{}, fmt.Errorf("scheduler %s: %w", name, err)
	}
	e.Cron = c
	return e, nil
}

// Entries returns the schedulers of milestone M1 from the configuration:
// the four job schedulers (Spec 4.4.1), the rule values (Spec 4.4.7), App
// Sync (sync.cron, Spec 4.2.1), history-cleanup and log-cleanup (Spec
// 3.6.4). rollup-repair (M3, RollupRepairEntry) and remediate-scan (M5,
// RemediateScanEntry) need their task handler; the wiring adds their entry
// together with the handler.
func Entries(cfg *config.Config) ([]Entry, error) {
	loc := Location(cfg)
	var out []Entry
	global := map[model.JobScheduler]config.Scheduler{
		model.JobSchedulerHot:    cfg.Schedulers.Hot,
		model.JobSchedulerCold:   cfg.Schedulers.Cold,
		model.JobSchedulerCapped: cfg.Schedulers.Capped,
		model.JobSchedulerAll:    cfg.Schedulers.All,
	}
	for _, js := range model.JobSchedulers {
		e, err := jobEntry(js.Name(), js, "", global[js], loc)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	for _, rs := range rules.RuleSchedulers(cfg.RepositoryRules) {
		if rs.Name == "" {
			return nil, fmt.Errorf("repository rule %q with a schedule needs a name of the form ^[a-z][a-z-]{0,30}$ (Spec 4.4.7)", rs.Rule)
		}
		e, err := jobEntry(rs.Name, rs.Scheduler, rs.Rule, rs.Value, loc)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	fixed := []struct {
		name   model.SchedulerName
		action model.TaskAction
		value  string
	}{
		{model.SchedulerAppSync, model.TaskAppSync, string(cfg.Sync.Cron)},
		{model.SchedulerHistoryCleanup, model.TaskRetention, string(cfg.Retention.HistoryCleanupCron)},
		{model.SchedulerLogCleanup, model.TaskLogExpire, string(cfg.Retention.LogCleanupCron)},
	}
	for _, f := range fixed {
		e, err := TaskEntry(f.name, f.action, f.value, loc)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	seen := map[model.SchedulerName]bool{}
	for _, e := range out {
		if !e.Name.Valid() || seen[e.Name] {
			return nil, fmt.Errorf("scheduler name %q is not valid or not unique (Spec 3.2.8)", e.Name)
		}
		seen[e.Name] = true
	}
	return out, nil
}

// RollupRepairEntry is the scheduler rollup-repair of milestone M3 (Spec
// 3.4.4, Spec 4.10.2, Spec 7.6 "LibYears"): its fire inserts the task
// rollup-repair of the controller with the value of
// schedulers.libyearsRepair. The controller wiring adds it to Entries
// together with the handler of the task (M3 plan Section 2.8).
func RollupRepairEntry(cfg *config.Config) (Entry, error) {
	return TaskEntry(model.SchedulerRollupRepair, model.TaskRollupRepair, string(cfg.Schedulers.LibyearsRepair), Location(cfg))
}

// RemediateScanEntry is the scheduler remediate-scan of milestone M5 (Spec
// 4.11.2, Spec 4.11.3, Spec 4.10.2): its fire inserts the task
// remediate-scan of the api executor with priority 50 and the fixed dedup
// key remediate-scan, so a fire and a pending task of a security_advisory
// webhook (row 43 of Spec 4.5.4) give one task. The value is
// schedulers.remediate.cron while the remediate scheduler is on for at
// least one tenant (config.RemediateOn, Spec 4.11.2), else off. The
// controller wiring adds it to Entries; the api registers the handler.
func RemediateScanEntry(cfg *config.Config) (Entry, error) {
	value := model.CronOff
	if cfg.RemediateOn() {
		value = string(cfg.Schedulers.Remediate.Cron)
	}
	return TaskEntry(model.SchedulerRemediateScan, model.TaskRemediateScan, value, Location(cfg))
}

// Location is the zone of timeZone (Spec 4.4.4); UTC if not set.
func Location(cfg *config.Config) *time.Location {
	if cfg.Location != nil {
		return cfg.Location
	}
	if cfg.TimeZone != "" {
		if l, err := time.LoadLocation(cfg.TimeZone); err == nil {
			return l
		}
	}
	return time.UTC
}

// TimeZone is the IANA name of the zone for scheduler_state.time_zone.
func TimeZone(cfg *config.Config) string {
	if cfg.TimeZone == "" {
		return "UTC"
	}
	return cfg.TimeZone
}
