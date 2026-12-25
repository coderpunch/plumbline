package scheduler

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

const (
	// selectSQL: step 1 of Spec 4.4.5 with the base rule of Spec 4.4.1:
	// enabled = true, state = installed, organization not suspended and not
	// removed, and a status of the set of the scheduler.
	selectSQL = `SELECT r.id, r.full_name, r.vulnerable_at IS NOT NULL
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.enabled AND r.state = 'installed' AND NOT o.suspended AND o.removed_at IS NULL
   AND r.status = ANY($1::text[])
 ORDER BY r.id`

	// repoSQL reads one repository for the rule of the value always.
	repoSQL = `SELECT r.full_name, r.status, r.vulnerable_at IS NOT NULL
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.id = $1 AND r.enabled AND r.state = 'installed' AND NOT o.suspended AND o.removed_at IS NULL`

	// lastSchedulingSQL: step 4 of Spec 4.4.5 (EE-031). A retry of an older
	// fire never moves the value back.
	lastSchedulingSQL = `UPDATE plumbline.scheduler_state
   SET last_scheduling = $2, updated_at = now()
 WHERE name = $1 AND (last_scheduling IS NULL OR last_scheduling < $2)`
)

// RequestedBy is the requested_by value of the entries of the schedulers.
// (Design choice: Spec 4.7.2 gives no actor for a scheduled entry.)
const RequestedBy = "system:scheduler"

// candidate is one repository of a selection.
type candidate struct {
	id         int64
	fullName   string
	vulnerable bool
	offset     int
}

// statuses returns the status set of a job scheduler (Spec 4.4.1).
func statuses(js model.JobScheduler) []string {
	var out []string
	for _, st := range model.RepoStatuses {
		if js.Selects(st) {
			out = append(out, string(st))
		}
	}
	return out
}

// selects reports whether the entry selects a repository with the rule
// values res (Spec 4.4.7): a global value selects only the repositories
// whose rule does not change that scheduler; a rule value selects only the
// repositories of that rule.
func selects(e Entry, res rules.Resolved) bool {
	v, ok := res.Schedule[e.Job]
	if e.Rule == "" {
		return !ok
	}
	return ok && v.Rule == e.Rule
}

// selection runs step 1 of Spec 4.4.5 for the job entry e.
func (s *Scheduler) selection(ctx context.Context, tx pgx.Tx, e Entry) ([]candidate, error) {
	rows, err := tx.Query(ctx, selectSQL, statuses(e.Job))
	if err != nil {
		return nil, err
	}
	var (
		out []candidate
		c   candidate
	)
	_, err = pgx.ForEachRow(rows, []any{&c.id, &c.fullName, &c.vulnerable}, func() error {
		res := s.resolver.Resolve(c.fullName)
		if selects(e, res) {
			c.offset = res.PriorityOffset
			out = append(out, c)
		}
		return nil
	})
	return out, err
}

// enqueueSelection selects the repositories of e, shuffles them (EE-030)
// and enqueues each with the reason of the scheduler, in fenced
// transactions of BatchSize repositories (Spec 4.4.5 steps 1 to 3). delay
// gives the random part of not_before for each repository; base is the
// time it adds to (fire_at, or now for the start rule).
func (s *Scheduler) enqueueSelection(ctx context.Context, f leader.Fence, e Entry, delay func() time.Duration, base time.Time) (int, error) {
	var list []candidate
	if err := s.o.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
		var err error
		list, err = s.selection(ctx, tx, e)
		return err
	}); err != nil {
		return 0, err
	}
	s.o.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
	reason := e.Job.Reason()
	trigger := fmt.Sprintf("%s@%s", e.Name, base.UTC().Format(time.RFC3339))
	for start := 0; start < len(list); start += BatchSize {
		batch := list[start:min(start+BatchSize, len(list))]
		changes := make([]string, 0, len(batch))
		err := s.o.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
			changes = changes[:0]
			now := s.o.Now()
			for _, c := range batch {
				// not_before = base + random(0, spread); the queue adds the
				// delay to now() of the database.
				d := max(base.Add(delay()).Sub(now), 0)
				res, err := s.o.Queue.Enqueue(ctx, tx, queue.EnqueueRequest{
					RepoID: c.id, Reason: string(reason),
					Priority: rules.Priority(s.o.Config, reason, rules.OrgOf(c.fullName), c.offset, c.vulnerable),
					Delay:    d, RequestedBy: RequestedBy, TriggerRef: trigger,
				})
				if err != nil {
					return fmt.Errorf("enqueue of repository %d: %w", c.id, err)
				}
				changes = append(changes, res.Change)
			}
			return nil
		})
		if err != nil {
			return start, err
		}
		s.countEnqueued(reason, changes)
	}
	return len(list), nil
}

// Handle is the handler of the schedule-fire task (Spec 4.4.5, EE-032). A
// retry repeats steps 1 to 4; the enqueue upsert makes the repeat safe.
func (s *Scheduler) Handle(ctx context.Context, r tasks.Run) error {
	if r.Fence == nil {
		return tasks.Permanent(errors.New("scheduler: schedule-fire runs only on the controller leader"))
	}
	var p tasks.FirePayload
	if err := tasks.Decode(r.Task.Payload, &p); err != nil {
		return tasks.Permanent(err)
	}
	e, ok := s.byName[p.Scheduler]
	if !ok || e.Job == "" {
		// The configuration changed after the fire: no scheduler of this
		// name selects repositories now. (Design choice: success, nothing to do.)
		s.o.Log.Warn("scheduler: fire of a scheduler that the configuration no longer has", "scheduler", p.Scheduler, "fireAt", p.FireAt)
		return nil
	}
	spread := s.o.Config.Schedulers.Spread
	n, err := s.enqueueSelection(ctx, *r.Fence, e, func() time.Duration { return s.o.Jitter(spread) }, p.FireAt)
	if err != nil {
		return err
	}
	if err := s.o.Fencer.WithFence(ctx, *r.Fence, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, lastSchedulingSQL, string(e.Name), p.FireAt)
		return err
	}); err != nil {
		return err
	}
	s.o.Log.Info("scheduler: fire enqueued the selected repositories", "scheduler", e.Name, "fireAt", p.FireAt, "repositories", n)
	return nil
}

// AlwaysReason returns the reason of the rule of the value always for a
// repository with the status st and the rule values res (Spec 4.4.2): the
// first scheduler of HOT, COLD, CAPPED and ALL whose value for the
// repository is always and whose status set contains st. ok is false if
// none applies.
func AlwaysReason(cfg *config.Config, res rules.Resolved, st model.RepoStatus) (model.Reason, bool) {
	global := map[model.JobScheduler]config.Scheduler{
		model.JobSchedulerHot: cfg.Schedulers.Hot, model.JobSchedulerCold: cfg.Schedulers.Cold,
		model.JobSchedulerCapped: cfg.Schedulers.Capped, model.JobSchedulerAll: cfg.Schedulers.All,
	}
	for _, js := range model.JobSchedulers {
		v := global[js]
		if rv, ok := res.Schedule[js]; ok {
			v = rv.Value
		}
		if v.IsAlways() && js.Selects(st) {
			return js.Reason(), true
		}
	}
	return "", false
}

// AfterJobEnd is the rule of the value always (Spec 4.4.2, U-05): when a
// job of the repository ends, the controller looks at the new status of
// the repository; if an always scheduler selects it, it enqueues the
// repository again with not_before = max(now, startedAt +
// schedulers.alwaysMinInterval); a zero startedAt counts as now. The
// enqueue is the normal upsert, so the rule adds at most one entry. The
// finalize path calls it after the finalize transaction committed. It returns the reason, or "" if no
// scheduler applies.
func (s *Scheduler) AfterJobEnd(ctx context.Context, f leader.Fence, repoID int64, startedAt time.Time) (model.Reason, error) {
	var (
		reason model.Reason
		change string
	)
	err := s.o.Fencer.WithFence(ctx, f, func(tx pgx.Tx) error {
		reason = ""
		var (
			fullName, status string
			vulnerable       bool
		)
		err := tx.QueryRow(ctx, repoSQL, repoID).Scan(&fullName, &status, &vulnerable)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // not selectable: removed, disabled or suspended
		}
		if err != nil {
			return err
		}
		res := s.resolver.Resolve(fullName)
		r, ok := AlwaysReason(s.o.Config, res, model.RepoStatus(status))
		if !ok {
			return nil
		}
		// U-05: an attempt that never reached Running has no started_at
		// (zero). Design choice: its start counts as now, so the repository
		// still waits alwaysMinInterval and does not run again at once.
		base := startedAt
		if base.IsZero() {
			base = s.o.Now()
		}
		delay := max(base.Add(s.o.Config.Schedulers.AlwaysMinInterval).Sub(s.o.Now()), 0)
		er, err := s.o.Queue.Enqueue(ctx, tx, queue.EnqueueRequest{
			RepoID: repoID, Reason: string(r),
			Priority: rules.Priority(s.o.Config, r, rules.OrgOf(fullName), res.PriorityOffset, vulnerable),
			Delay:    delay, RequestedBy: RequestedBy, TriggerRef: model.CronAlways,
		})
		if err != nil {
			return err
		}
		reason, change = r, er.Change
		return nil
	})
	if err == nil && reason != "" {
		s.countEnqueued(reason, []string{change})
	}
	return reason, err
}
