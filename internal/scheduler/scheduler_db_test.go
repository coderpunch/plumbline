package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
	"github.com/coderpunch/plumbline/internal/tasks"
)

type dbEnv struct {
	e      *queuetest.Env
	fencer leader.PoolFencer
	fires  *leader.PGFireStore
	q      *queue.PG
	tq     *queue.PGTasks
	fence  leader.Fence
	repos  map[string]int64
}

func newDBEnv(t *testing.T) *dbEnv {
	t.Helper()
	e := queuetest.New(t)
	pool := e.Pool(dbtest.RoleController)
	fencer := leader.PoolFencer{Pool: pool}
	d := &dbEnv{e: e, fencer: fencer, fires: leader.NewFireStore(pool, fencer), q: queue.New(pool, fencer),
		tq: queue.NewTasks(pool, fencer), repos: map[string]int64{}}
	d.fence = e.Lease(pool, leader.LeaseController)
	return d
}

// repo inserts a repository with a status.
func (d *dbEnv) repo(org int64, name string, status model.RepoStatus) int64 {
	id := d.e.Repo(org, name)
	d.e.Exec(`UPDATE plumbline.repo SET status = $2 WHERE id = $1`, id, string(status))
	d.repos[name] = id
	return id
}

// jobs returns the repositories with a pending entry of the reason.
func (d *dbEnv) jobs(t *testing.T, reason model.Reason) []string {
	t.Helper()
	rows, err := d.e.Admin.Query(context.Background(), `SELECT r.full_name FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id WHERE j.state = 'pending' AND j.reason = $1 ORDER BY 1`, string(reason))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func (d *dbEnv) scheduler(t *testing.T, cfg *config.Config, now func() time.Time, opts ...func(*Options)) *Scheduler {
	t.Helper()
	if now == nil {
		now = time.Now
	}
	o := Options{Config: cfg, Fires: d.fires, Fencer: d.fencer, Queue: d.q, Log: quiet(), Now: now}
	for _, f := range opts {
		f(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fireTask(name model.SchedulerName, at time.Time) *queue.Task {
	p, _ := json.Marshal(tasks.FirePayload{Scheduler: name, FireAt: at})
	return &queue.Task{ID: "t", Action: model.TaskScheduleFire, Payload: p}
}

// TestSelectionRules: Spec 4.4.1: the status set of each scheduler, and
// only repositories with enabled = true, state = installed and an
// organization that is not suspended and not removed. The reason is that
// of the scheduler (Spec 4.6) and step 4 writes last_scheduling (EE-031).
// IT-06, UT-02.
func TestSelectionRules(t *testing.T) {
	ctx := context.Background()
	d := newDBEnv(t)
	acme := d.e.Org("t1", "acme")
	for _, st := range model.RepoStatuses {
		d.repo(acme, "acme/"+string(st), st)
	}
	d.e.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE id = $1`, d.repo(acme, "acme/off", model.RepoStatusNew))
	d.e.Exec(`UPDATE plumbline.repo SET state = 'removed', removed_at = now(), enabled = false, disabled_reason = 'platform-disabled'
               WHERE id = $1`, d.repo(acme, "acme/gone", model.RepoStatusNew))
	susp := d.e.Org("t1", "susp")
	d.repo(susp, "susp/repo", model.RepoStatusNew)
	d.e.Exec(`UPDATE plumbline.org SET suspended = true WHERE id = $1`, susp)
	rem := d.e.Org("t1", "rem")
	d.repo(rem, "rem/repo", model.RepoStatusNew)
	d.e.Exec(`UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, rem)

	s := d.scheduler(t, config.Defaults(), nil)
	if _, err := s.Start(ctx, d.fence); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		js   model.JobScheduler
		want []string
	}{
		{model.JobSchedulerHot, []string{"activated", "new"}},
		{model.JobSchedulerCold, []string{"failed", "onboarded", "onboarding", "unknown"}},
		{model.JobSchedulerCapped, []string{"kernel-out-of-memory", "resource-limit", "timeout"}},
		{model.JobSchedulerAll, []string{"activated", "disabled", "failed", "kernel-out-of-memory", "new", "onboarded",
			"onboarding", "resource-limit", "timeout", "unknown"}},
	}
	at := time.Now().UTC().Truncate(time.Minute)
	for _, c := range cases {
		t.Run(string(c.js), func(t *testing.T) {
			d.e.Exec(`DELETE FROM plumbline.job`)
			if err := s.Handle(ctx, tasks.Run{Task: fireTask(c.js.Name(), at), Fence: &d.fence}); err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, w := range c.want {
				want = append(want, "acme/"+w)
			}
			if got := d.jobs(t, c.js.Reason()); strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("%s selected %v, want %v", c.js, got, want)
			}
			var last time.Time
			d.e.Scan(`SELECT last_scheduling FROM plumbline.scheduler_state WHERE name = $1`, []any{string(c.js.Name())}, &last)
			if !last.Equal(at) {
				t.Errorf("last_scheduling = %s, want %s", last, at)
			}
		})
	}
}

// TestFireSpreadPriorityAndRules: Spec 4.4.5: not_before = fire_at +
// random(0, spread); priority 10 plus the boost of 5 for a vulnerable
// repository while remediate is on (Spec 4.6); Spec 4.4.7: a fire of the
// global value skips the repositories whose rule changes that scheduler, a
// fire of the rule value selects only the repositories of the rule. IT-06.
func TestFireSpreadPriorityAndRules(t *testing.T) {
	ctx := context.Background()
	d := newDBEnv(t)
	acme := d.e.Org("t1", "acme")
	for i := range 20 {
		d.repo(acme, fmt.Sprintf("acme/r%02d", i), model.RepoStatusOnboarded)
	}
	d.e.Exec(`UPDATE plumbline.repo SET vulnerable_at = now() WHERE id = $1`, d.repos["acme/r00"])
	d.repo(acme, "acme/h3xinfra-apps", model.RepoStatusOnboarded)

	cfg := config.Defaults()
	cfg.Schedulers.Spread = 10 * time.Minute
	cfg.Schedulers.Remediate.Enabled = true
	// Spec 4.11.2 and 4.11.7: the boost needs the remediate scheduler on
	// for the tenant of the repository; an organization in no tenant is off.
	cfg.Tenants = []config.Tenant{{ID: "acme", Orgs: []string{"acme"}}}
	cfg.RepositoryRules = []config.RepositoryRule{{Name: "apps-hourly", Match: []string{"acme/h3xinfra-apps"},
		PriorityOffset: new(7), Schedule: &config.RuleSchedule{Cold: "35 * * * *"}}}
	s := d.scheduler(t, cfg, nil)
	if _, err := s.Start(ctx, d.fence); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Minute)
	if err := s.Handle(ctx, tasks.Run{Task: fireTask(model.SchedulerCold, at), Fence: &d.fence}); err != nil {
		t.Fatal(err)
	}
	got := d.jobs(t, model.ReasonScheduleCold)
	if len(got) != 20 || got[len(got)-1] == "acme/h3xinfra-apps" {
		t.Fatalf("global COLD must skip the rule repository: %v", got)
	}
	var lo, hi time.Time
	d.e.Scan(`SELECT min(not_before), max(not_before) FROM plumbline.job`, nil, &lo, &hi)
	if lo.Before(at.Add(-time.Second)) || hi.After(at.Add(10*time.Minute+5*time.Second)) || !hi.After(lo) {
		t.Errorf("not_before in [%s, %s], want within fire_at + [0, 10m] and spread", lo, hi)
	}
	var prios []int
	rows, _ := d.e.Admin.Query(ctx, `SELECT priority FROM plumbline.job ORDER BY priority`)
	for rows.Next() {
		var p int
		_ = rows.Scan(&p)
		prios = append(prios, p)
	}
	rows.Close()
	if prios[0] != 10 || prios[len(prios)-1] != 15 || sort.SearchInts(prios, 15) != len(prios)-1 {
		t.Errorf("priorities %v: 10, and 15 for the one vulnerable repository", prios)
	}

	// Spec 4.11.7 "Tenant of the boost" (M5 Q-66, FR-SUB-006): with the
	// tenant switch off, the vulnerable repository gets no boost.
	off := false
	cfg.Tenants[0].Remediate = &config.TenantRemediate{Enabled: &off}
	d.e.Exec(`DELETE FROM plumbline.job`)
	if err := d.scheduler(t, cfg, nil).Handle(ctx, tasks.Run{Task: fireTask(model.SchedulerCold, at), Fence: &d.fence}); err != nil {
		t.Fatal(err)
	}
	if n := d.e.Int(`SELECT count(*) FROM plumbline.job WHERE priority <> 10`); n != 0 {
		t.Errorf("%d jobs with a boost while the tenant has remediate off", n)
	}
	cfg.Tenants[0].Remediate = nil

	d.e.Exec(`DELETE FROM plumbline.job`)
	if err := s.Handle(ctx, tasks.Run{Task: fireTask("cold-apps-hourly", at), Fence: &d.fence}); err != nil {
		t.Fatal(err)
	}
	if got := d.jobs(t, model.ReasonScheduleCold); len(got) != 1 || got[0] != "acme/h3xinfra-apps" {
		t.Errorf("rule COLD selected %v", got)
	}
	var prio int
	d.e.Scan(`SELECT priority FROM plumbline.job`, nil, &prio)
	if prio != 17 {
		t.Errorf("priority with the rule offset: %d, want 17", prio)
	}
	if n := d.e.Int(`SELECT count(*) FROM plumbline.scheduler_state WHERE name = 'cold-apps-hourly' AND cron = '35 * * * *'`); n != 1 {
		t.Error("the rule scheduler needs its own scheduler_state row (Spec 4.4.7)")
	}
}

// TestFireEndToEnd: Spec 3.4.4 and Spec 4.4.5 on PostgreSQL: a check
// records the fire row and the schedule-fire task in one fenced
// transaction; the task runner runs the task with Scheduler.Handle; a
// second check and a second leader do not fire again; a late record has
// replay = true. IT-06.
func TestFireEndToEnd(t *testing.T) {
	ctx := context.Background()
	d := newDBEnv(t)
	acme := d.e.Org("t1", "acme")
	d.repo(acme, "acme/a", model.RepoStatusNew)
	d.repo(acme, "acme/b", model.RepoStatusActivated)

	cfg := config.Defaults()
	cfg.Schedulers.Hot = "* * * * *"
	cfg.Schedulers.Spread = 0
	// The value was configured before the fire: a row with an old configured_at.
	d.e.Exec(`INSERT INTO plumbline.scheduler_state (name, cron, time_zone, configured_at)
VALUES ('schedule-hot', '* * * * *', 'UTC', now() - interval '1 day')`)
	now := time.Now().UTC().Truncate(time.Minute).Add(20 * time.Second)
	s := d.scheduler(t, cfg, func() time.Time { return now })
	term, err := s.Start(ctx, d.fence)
	if err != nil {
		t.Fatal(err)
	}
	if err := term.Check(ctx); err != nil {
		t.Fatal(err)
	}
	p := now.Truncate(time.Minute)
	var replay bool
	var taskID string
	d.e.Scan(`SELECT replay, task_id FROM plumbline.scheduler_fire WHERE name = 'schedule-hot' AND fire_at = $1`, []any{p}, &replay, &taskID)
	if !replay || taskID == "" {
		t.Errorf("fire row: replay %v (20 s late is more than one renewal interval), task %q", replay, taskID)
	}
	// A second leader of the same database fires nothing for the same p.
	s2 := d.scheduler(t, cfg, func() time.Time { return now })
	term2, err := s2.Start(ctx, d.fence)
	if err != nil {
		t.Fatal(err)
	}
	if err := term2.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if n := d.e.Int(`SELECT count(*) FROM plumbline.task WHERE action = 'schedule-fire'`); n != 1 {
		t.Errorf("schedule-fire tasks: %d, want 1", n)
	}

	r, err := tasks.New(tasks.Config{Executor: model.ExecutorController, Holder: d.fence.Holder, Log: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Register(model.TaskScheduleFire, s); err != nil {
		t.Fatal(err)
	}
	if ran, err := r.RunOnce(ctx, d.tq.Fenced(d.fence), &d.fence); !ran || err != nil {
		t.Fatalf("RunOnce = %v, %v", ran, err)
	}
	if got := d.jobs(t, model.ReasonScheduleHot); len(got) != 2 {
		t.Errorf("jobs %v", got)
	}
	if n := d.e.Int(`SELECT count(*) FROM plumbline.task_history WHERE action = 'schedule-fire' AND result = 'success'`); n != 1 {
		t.Errorf("task_history: %d", n)
	}
}

// TestAlways: Spec 4.4.2 (U-05, ADR-026): the start rule enqueues each
// repository that an always scheduler selects at the start after a lease
// take, with not_before = now + random(0, spread); after a job end the
// rule of always enqueues the repository again with not_before =
// max(now, started_at + alwaysMinInterval), with the reason of the first
// always scheduler of HOT, COLD, CAPPED, ALL whose set has the new status.
func TestAlways(t *testing.T) {
	ctx := context.Background()
	d := newDBEnv(t)
	acme := d.e.Org("t1", "acme")
	newRepo := d.repo(acme, "acme/new", model.RepoStatusNew)
	onb := d.repo(acme, "acme/onboarded", model.RepoStatusOnboarded)
	rule := d.repo(acme, "acme/ruled", model.RepoStatusOnboarded)

	cfg := config.Defaults()
	cfg.Schedulers.Hot = "always"
	cfg.Schedulers.Spread = 0
	cfg.Schedulers.AlwaysMinInterval = 5 * time.Minute
	cfg.RepositoryRules = []config.RepositoryRule{{Name: "fast", Match: []string{"acme/ruled"},
		Schedule: &config.RuleSchedule{Cold: "always"}}}
	s := d.scheduler(t, cfg, nil)
	if _, err := s.Start(ctx, d.fence); err != nil {
		t.Fatal(err)
	}
	if got := d.jobs(t, model.ReasonScheduleHot); len(got) != 1 || got[0] != "acme/new" {
		t.Errorf("start rule of HOT always: %v", got)
	}
	if got := d.jobs(t, model.ReasonScheduleCold); len(got) != 1 || got[0] != "acme/ruled" {
		t.Errorf("start rule of the rule value always: %v", got)
	}
	d.e.Exec(`DELETE FROM plumbline.job`)

	started := time.Now().Add(-time.Minute)
	r, err := s.AfterJobEnd(ctx, d.fence, newRepo, started)
	if err != nil || r != model.ReasonScheduleHot {
		t.Fatalf("AfterJobEnd(new) = %q, %v", r, err)
	}
	var wait float64
	d.e.Scan(`SELECT extract(epoch FROM not_before - now()) FROM plumbline.job WHERE repo_id = $1`, []any{newRepo}, &wait)
	if wait < 200 || wait > 245 {
		t.Errorf("not_before - now = %.0f s, want about 240 s (started_at + 5 min)", wait)
	}
	if r, err := s.AfterJobEnd(ctx, d.fence, onb, started); err != nil || r != "" {
		t.Errorf("onboarded with only HOT always: %q, %v", r, err)
	}
	if r, err := s.AfterJobEnd(ctx, d.fence, rule, time.Now().Add(-time.Hour)); err != nil || r != model.ReasonScheduleCold {
		t.Errorf("rule value always: %q, %v", r, err)
	}
	d.e.Scan(`SELECT extract(epoch FROM not_before - now()) FROM plumbline.job WHERE repo_id = $1`, []any{rule}, &wait)
	if wait > 2 {
		t.Errorf("not_before must be now when started_at + interval is past: %.0f s", wait)
	}
	// U-05: an attempt that never started (zero started_at) still waits
	// alwaysMinInterval; else it would run again at once (Spec 4.4.2).
	never := d.repo(acme, "acme/never-started", model.RepoStatusNew)
	if r, err := s.AfterJobEnd(ctx, d.fence, never, time.Time{}); err != nil || r != model.ReasonScheduleHot {
		t.Fatalf("AfterJobEnd(never started) = %q, %v", r, err)
	}
	d.e.Scan(`SELECT extract(epoch FROM not_before - now()) FROM plumbline.job WHERE repo_id = $1`, []any{never}, &wait)
	if wait < 295 || wait > 305 {
		t.Errorf("never started: not_before - now = %.0f s, want about 300 s (now + 5 min)", wait)
	}
	// The upsert adds at most one entry.
	if _, err := s.AfterJobEnd(ctx, d.fence, newRepo, started); err != nil {
		t.Fatal(err)
	}
	if n := d.e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1`, newRepo); n != 1 {
		t.Errorf("entries of acme/new: %d", n)
	}
}

// TestAlwaysVulnerableBoost: Spec 4.11.7 and FR-SUB-006 on the path of the
// rule of always (Spec 4.4.2): a repository with vulnerable_at set gets
// the boost of 5 over the base priority of its schedule-* reason
// (Spec 4.6: 10 for schedule-hot) when AfterJobEnd enqueues it again, and
// the boost follows the effective switch of the tenant of the
// organization of the repository (Spec 4.11.2; M5 Q-66, C-4): off for a
// tenant with remediate.enabled: false and for an organization in no
// tenant (Q-84). The priority is read from the queue row.
func TestAlwaysVulnerableBoost(t *testing.T) {
	ctx := context.Background()
	d := newDBEnv(t)
	acme := d.e.Org("t1", "acme")
	other := d.e.Org("t1", "other")
	vuln := d.repo(acme, "acme/vulnerable", model.RepoStatusNew)
	plain := d.repo(acme, "acme/plain", model.RepoStatusNew)
	loose := d.repo(other, "other/vulnerable", model.RepoStatusNew)
	d.e.Exec(`UPDATE plumbline.repo SET vulnerable_at = now() WHERE id = ANY($1)`, []int64{vuln, loose})

	off := false
	cases := []struct {
		name   string
		tenant *config.TenantRemediate
		repo   int64
		want   int
	}{
		{"tenant remediate on, vulnerable", nil, vuln, 15},
		{"tenant remediate on, not vulnerable", nil, plain, 10},
		{"organization in no tenant, vulnerable", nil, loose, 10},
		{"tenant remediate off, vulnerable", &config.TenantRemediate{Enabled: &off}, vuln, 10},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Schedulers.Hot = "always"
			cfg.Schedulers.Spread = 0
			cfg.Schedulers.Remediate.Enabled = true
			cfg.Tenants = []config.Tenant{{ID: "acme", Orgs: []string{"acme"}, Remediate: c.tenant}}
			s := d.scheduler(t, cfg, nil)
			d.e.Exec(`DELETE FROM plumbline.job`)
			r, err := s.AfterJobEnd(ctx, d.fence, c.repo, time.Now())
			if err != nil || r != model.ReasonScheduleHot {
				t.Fatalf("AfterJobEnd = %q, %v; want %q", r, err, model.ReasonScheduleHot)
			}
			var prio int
			d.e.Scan(`SELECT priority FROM plumbline.job WHERE repo_id = $1 AND state = 'pending'`, []any{c.repo}, &prio)
			if prio != c.want {
				t.Errorf("priority = %d, want %d", prio, c.want)
			}
		})
	}
}

// failQueue fails the enqueue of the repository failID after the enqueues
// before it in the same transaction ran.
type failQueue struct {
	*queue.PG
	failID int64
}

func (q failQueue) Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error) {
	if r.RepoID == q.failID {
		return queue.EnqueueResult{}, errors.New("enqueue refused")
	}
	return q.PG.Enqueue(ctx, tx, r)
}

// TestJobsEnqueuedMetric: Spec 10.4.2: plumbline_jobs_enqueued_total{role,
// reason, result} counts the enqueue results of the controller role too
// (EE-045): a HOT fire and the rule of always move the series of the
// controller by result; a batch that rolls back adds nothing (R1-01).
func TestJobsEnqueuedMetric(t *testing.T) {
	ctx := context.Background()
	d := newDBEnv(t)
	acme := d.e.Org("t1", "acme")
	a := d.repo(acme, "acme/a", model.RepoStatusNew)
	d.repo(acme, "acme/b", model.RepoStatusActivated)
	common, err := metrics.NewCommon(prometheus.NewRegistry(), metrics.Info{Role: "controller"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Schedulers.Spread = 0
	s := d.scheduler(t, cfg, nil, func(o *Options) { o.JobsEnqueued = common.JobsEnqueued })
	if _, err := s.Start(ctx, d.fence); err != nil {
		t.Fatal(err)
	}
	get := func(reason model.Reason, result string) float64 {
		t.Helper()
		var m dto.Metric
		if err := common.JobsEnqueued.WithLabelValues(string(reason), result).Write(&m); err != nil {
			t.Fatal(err)
		}
		return m.GetCounter().GetValue()
	}
	at := time.Now().UTC().Truncate(time.Minute)
	if err := s.Handle(ctx, tasks.Run{Task: fireTask(model.SchedulerHot, at), Fence: &d.fence}); err != nil {
		t.Fatal(err)
	}
	if got := get(model.ReasonScheduleHot, queue.ChangeInserted); got != 2 {
		t.Errorf("schedule-hot inserted = %v, want 2", got)
	}
	// The same fire again: the upsert changes no row it inserted.
	if err := s.Handle(ctx, tasks.Run{Task: fireTask(model.SchedulerHot, at), Fence: &d.fence}); err != nil {
		t.Fatal(err)
	}
	if ins, other := get(model.ReasonScheduleHot, queue.ChangeInserted),
		get(model.ReasonScheduleHot, queue.ChangeUpdated)+get(model.ReasonScheduleHot, queue.ChangeUnchanged); ins != 2 || other != 2 {
		t.Errorf("second fire: inserted %v (want 2), updated+unchanged %v (want 2)", ins, other)
	}

	// A batch that fails rolls back and adds nothing.
	d.e.Exec(`DELETE FROM plumbline.job`)
	fs := d.scheduler(t, cfg, nil, func(o *Options) {
		o.JobsEnqueued = common.JobsEnqueued
		o.Queue = failQueue{PG: d.q, failID: d.repos["acme/b"]}
		o.Shuffle = func(int, func(i, j int)) {} // acme/a first, then acme/b fails
	})
	if err := fs.Handle(ctx, tasks.Run{Task: fireTask(model.SchedulerHot, at), Fence: &d.fence}); err == nil {
		t.Fatal("the failed batch must fail the fire")
	}
	if n := d.e.Int(`SELECT count(*) FROM plumbline.job`); n != 0 {
		t.Fatalf("the failed batch committed %d entries", n)
	}
	if got := get(model.ReasonScheduleHot, queue.ChangeInserted); got != 2 {
		t.Errorf("a rolled-back batch was counted: inserted = %v, want 2", got)
	}

	// The rule of always after a job end (Spec 4.4.2).
	cfg2 := config.Defaults()
	cfg2.Schedulers.Hot = "always"
	cfg2.Schedulers.Spread = 0
	as := d.scheduler(t, cfg2, nil, func(o *Options) { o.JobsEnqueued = common.JobsEnqueued })
	if r, err := as.AfterJobEnd(ctx, d.fence, a, time.Now()); err != nil || r != model.ReasonScheduleHot {
		t.Fatalf("AfterJobEnd = %q, %v", r, err)
	}
	if got := get(model.ReasonScheduleHot, queue.ChangeInserted); got != 3 {
		t.Errorf("rule of always: inserted = %v, want 3", got)
	}
}

// batchFailFencer fails the call failAt (0 based) of WithFence one time
// with a plain error (a statement timeout), after fn ran, so the
// transaction rolls back.
type batchFailFencer struct {
	leader.PoolFencer
	mu     sync.Mutex
	calls  int
	failAt int
}

func (f *batchFailFencer) WithFence(ctx context.Context, fe leader.Fence, fn func(pgx.Tx) error) error {
	f.mu.Lock()
	i := f.calls
	f.calls++
	f.mu.Unlock()
	if i == f.failAt {
		return f.PoolFencer.WithFence(ctx, fe, func(tx pgx.Tx) error {
			if err := fn(tx); err != nil {
				return err
			}
			return errors.New("canceling statement due to statement timeout")
		})
	}
	return f.PoolFencer.WithFence(ctx, fe, fn)
}

// TestRunRetriesFailedEnqueueBatch: Spec 3.4.3, Spec 10.1.2: a plain error
// of an enqueue batch of the start rule of always (Spec 4.4.2 case 2, Spec
// 4.4.5 step 3) does not end Run; the retry enqueues each selected
// repository one time (the upsert makes the repeat safe).
func TestRunRetriesFailedEnqueueBatch(t *testing.T) {
	d := newDBEnv(t)
	acme := d.e.Org("t1", "acme")
	want := []string{"acme/a", "acme/b", "acme/c"}
	for _, n := range want {
		d.repo(acme, n, model.RepoStatusNew)
	}
	cfg := config.Defaults()
	cfg.Schedulers.Hot = "always"
	cfg.Schedulers.Spread = 0
	// Call 0 is the selection, call 1 the first enqueue batch.
	ff := &batchFailFencer{PoolFencer: d.fencer, failAt: 1}
	s := d.scheduler(t, cfg, nil, func(o *Options) { o.Fencer = ff })
	s.checkEvery = 5 * time.Millisecond
	s.backoff = func(int) time.Duration { return time.Millisecond }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, d.fence) }()
	deadline := time.Now().Add(10 * time.Second)
	for len(d.jobs(t, model.ReasonScheduleHot)) < len(want) {
		select {
		case err := <-done:
			t.Fatalf("Run returned %v on a failed enqueue batch; it must retry", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("start rule not retried: %v", d.jobs(t, model.ReasonScheduleHot))
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run after cancel = %v, want nil", err)
	}
	if got := d.jobs(t, model.ReasonScheduleHot); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("entries %v, want %v", got, want)
	}
}
