package scheduler

import (
	"time"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// StaleRepo is what the isStale rule of Spec 7.4 ("Post-run repository
// information", U-10) needs of a repository: its current status and the
// properties of the scheduler selection of Spec 4.4.1.
//
// Design choice: the M3 plan (Section 2.8) gives StaleAfter only the
// status; the selection properties are here so that rule 1 of Spec 7.4
// has one place.
type StaleRepo struct {
	Status       model.RepoStatus
	Enabled      bool // repo.enabled
	Installed    bool // repo.state = installed (removed_at IS NULL)
	OrgSuspended bool // org.suspended
	OrgRemoved   bool // org.removed_at IS NOT NULL
}

// selectable reports whether a scheduler can select the repository (Spec
// 4.4.1): enabled = true, state = installed, organization not suspended
// and not removed.
func (r StaleRepo) selectable() bool {
	return r.Enabled && r.Installed && !r.OrgSuspended && !r.OrgRemoved
}

// StaleAfter returns the age of the last finished job above which the
// repository is stale: two times the smallest interval of the candidate
// schedulers (Spec 7.4 "Post-run repository information", rules 1 to 5):
//
//  1. A repository that no scheduler selects (Spec 4.4.1) has no limit.
//  2. The candidates are HOT, COLD, CAPPED and ALL, with the value of a
//     repository rule in place of the global value (Spec 4.4.7). A
//     candidate counts if its status set contains the status of the
//     repository and its value is a cron expression or always.
//  3. The interval of a cron expression is Next(Last(now)) - Last(now) in
//     the zone of the top-level key timeZone (Spec 9.2, scheduler.Location);
//     the interval of always is schedulers.alwaysMinInterval.
//  4. The limit is two times the smallest interval.
//  5. off is no candidate; without a candidate there is no limit.
//
// ok is false when there is no limit, so isStale is false.
func StaleAfter(cfg *config.Config, res rules.Resolved, r StaleRepo, now time.Time) (time.Duration, bool) {
	if !r.selectable() {
		return 0, false
	}
	loc := Location(cfg)
	global := map[model.JobScheduler]config.Scheduler{
		model.JobSchedulerHot: cfg.Schedulers.Hot, model.JobSchedulerCold: cfg.Schedulers.Cold,
		model.JobSchedulerCapped: cfg.Schedulers.Capped, model.JobSchedulerAll: cfg.Schedulers.All,
	}
	var (
		best  time.Duration
		found bool
	)
	for _, js := range model.JobSchedulers {
		v := global[js]
		if rv, ok := res.Schedule[js]; ok {
			v = rv.Value
		}
		if v.IsOff() || !js.Selects(r.Status) {
			continue
		}
		d, ok := interval(v, cfg.Schedulers.AlwaysMinInterval, loc, now)
		if !ok {
			continue
		}
		if !found || d < best {
			best, found = d, true
		}
	}
	if !found {
		return 0, false
	}
	return 2 * best, true
}

// interval is rule 3 of StaleAfter for one scheduler value.
//
// Design choice: an expression without a fire time at or before now
// (Last gives the zero time) uses the distance of its next two fires; an
// expression without any fire time, or a value that does not parse (the
// start checks refuse it, Spec 9.8), is no candidate.
func interval(v config.Scheduler, alwaysMin time.Duration, loc *time.Location, now time.Time) (time.Duration, bool) {
	if v.IsAlways() {
		return alwaysMin, true
	}
	c, err := ParseCron(string(v), loc)
	if err != nil {
		return 0, false
	}
	from := c.Last(now)
	if from.IsZero() {
		from = c.Next(now)
	}
	if from.IsZero() {
		return 0, false
	}
	next := c.Next(from)
	if next.IsZero() {
		return 0, false
	}
	return next.Sub(from), true
}

// IsStale is the field isStale of PostRunRepositoryInfo (Spec 7.4, U-10):
// true if now minus completedAt of the last finished job is above the
// limit of StaleAfter. Without a finished job (completedAt nil) or without
// a limit it is false.
func IsStale(cfg *config.Config, res rules.Resolved, r StaleRepo, completedAt *time.Time, now time.Time) bool {
	if completedAt == nil {
		return false
	}
	limit, ok := StaleAfter(cfg, res, r, now)
	return ok && now.Sub(*completedAt) > limit
}
