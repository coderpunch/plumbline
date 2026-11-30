package gauges_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/gauges"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

var ctx = context.Background()

// value returns the value of the one series of name with exactly the labels
// want, and whether it exists.
func value(t *testing.T, g prometheus.Gatherer, name string, want map[string]string) (float64, bool) {
	t.Helper()
	mfs, err := g.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.GetMetric() {
			if labelsEqual(m, want) {
				return m.GetGauge().GetValue(), true
			}
		}
	}
	return 0, false
}

func count(t *testing.T, g prometheus.Gatherer, name string) int {
	t.Helper()
	mfs, err := g.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == name {
			return len(mf.GetMetric())
		}
	}
	return 0
}

func labelsEqual(m *dto.Metric, want map[string]string) bool {
	if len(m.GetLabel()) != len(want) {
		return false
	}
	for _, l := range m.GetLabel() {
		if want[l.GetName()] != l.GetValue() {
			return false
		}
	}
	return true
}

type gaugeCase struct {
	name   string
	labels map[string]string
	want   float64
}

func check(t *testing.T, g prometheus.Gatherer, cases []gaugeCase) {
	t.Helper()
	for _, c := range cases {
		v, ok := value(t, g, c.name, c.labels)
		switch {
		case !ok:
			t.Errorf("%s%v: no series", c.name, c.labels)
		case v != c.want:
			t.Errorf("%s%v = %v, want %v", c.name, c.labels, v, c.want)
		}
	}
}

// TestAPIGauges (UT-21 style, Spec 10.4.4, D-7): the queue gauges of
// plumbline-api from the database, read as the role plumbline_api so that a
// missing grant fails, with the labels of the catalogue; a deleted worker
// queue loses its series at the next apply.
func TestAPIGauges(t *testing.T) {
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	org := e.Org("default", "acme")
	r1, r2, r3 := e.Repo(org, "acme/one"), e.Repo(org, "acme/two"), e.Repo(org, "acme/three")
	e.Exec(`UPDATE plumbline.repo SET status = 'onboarded' WHERE id = $1`, r3)
	e.Exec(`INSERT INTO plumbline.worker_queue (name) VALUES ('canary'), ('orphan')`)
	e.Exec(`INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ('repo', 'acme/two', 'canary')`)
	// Pending: r1 in main (requested, 1 h old), r2 in canary (schedule-hot by hourly, 10 min old).
	e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority, added_at) VALUES
  (gen_random_uuid(), $1, 'api-request', 10, now() - interval '1 hour'),
  (gen_random_uuid(), $2, 'hourly', 10, now() - interval '10 minutes')`, r1, r2)
	// Active: r3 claimed from main as schedule-cold.
	e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool, queue_at_dequeue)
VALUES (gen_random_uuid(), $1, 'schedule-cold', 10, 'running', now(), 1, 'default', 'main')`, r3)
	e.Exec(`INSERT INTO plumbline.task (executor, type, action, reason) VALUES
  ('api', 'internal', 'purge', 'cron'), ('api', 'internal', 'purge', 'cron'), ('controller', 'internal', 'retention', 'cron')`)

	reg := prometheus.NewPedanticRegistry()
	m, err := metrics.NewAPI(reg, metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	pools := [][]string{{"main"}, {"main", "untrusted", "main"}}
	a, err := gauges.ReadAPI(ctx, api, pools)
	if err != nil {
		t.Fatal(err)
	}
	g := gauges.NewAPIGauges(m)
	g.Apply(a)

	within := func(name string, labels map[string]string, lo, hi float64) {
		t.Helper()
		v, ok := value(t, reg, name, labels)
		if !ok || v < lo || v > hi {
			t.Errorf("%s%v = %v (exists %v), want in [%v, %v]", name, labels, v, ok, lo, hi)
		}
	}
	within("plumbline_queue_max_wait", map[string]string{"queue_type": "requested"}, 3590, 3700)
	within("plumbline_queue_max_wait", map[string]string{"queue_type": "schedule-hot"}, 590, 700)
	within("plumbline_worker_queue_max_wait", map[string]string{"queue": "canary", "schedule": "schedule-hot"}, 590, 700)
	check(t, reg, []gaugeCase{
		{"plumbline_queue_size", map[string]string{"queue_type": "requested"}, 1},
		{"plumbline_queue_size", map[string]string{"queue_type": "schedule-hot"}, 1},
		{"plumbline_queue_size", map[string]string{"queue_type": "schedule-cold"}, 0}, // the active job left the queue
		{"plumbline_queue_size", map[string]string{"queue_type": "schedule-all"}, 0},
		{"plumbline_queue_max_wait", map[string]string{"queue_type": "schedule-capped"}, 0},
		{"plumbline_worker_queue_size", map[string]string{"queue": "main", "schedule": "requested", "status": "pending"}, 1},
		{"plumbline_worker_queue_size", map[string]string{"queue": "canary", "schedule": "schedule-hot", "status": "pending"}, 1},
		{"plumbline_worker_queue_size", map[string]string{"queue": "main", "schedule": "schedule-cold", "status": "running"}, 1},
		{"plumbline_worker_queue_size", map[string]string{"queue": "orphan", "schedule": "requested", "status": "pending"}, 0},
		{"plumbline_worker_queue_max_wait", map[string]string{"queue": "main", "schedule": "schedule-cold"}, 0},
		{"plumbline_worker_queue_pools", map[string]string{"queue": "main"}, 2},
		{"plumbline_worker_queue_pools", map[string]string{"queue": "untrusted"}, 1},
		{"plumbline_worker_queue_pools", map[string]string{"queue": "canary"}, 0}, // PlumblineQueueWithoutPool
		{"plumbline_worker_queue_pools", map[string]string{"queue": "orphan"}, 0},
		{"plumbline_repositories", map[string]string{"status": "new"}, 2},
		{"plumbline_repositories", map[string]string{"status": "onboarded"}, 1},
		{"plumbline_repositories", map[string]string{"status": "failed"}, 0},
		{"plumbline_task_queue_size", map[string]string{"type": "internal", "executor": "api"}, 2},
		{"plumbline_task_queue_size", map[string]string{"type": "internal", "executor": "controller"}, 1},
		{"plumbline_task_queue_size", map[string]string{"type": "external", "executor": "api"}, 0},
	})
	if n := count(t, reg, "plumbline_repositories"); n != len(model.RepoStatuses) {
		t.Errorf("plumbline_repositories has %d series, want one per status (%d)", n, len(model.RepoStatuses))
	}

	// A deleted queue loses its series at the next apply.
	e.Exec(`DELETE FROM plumbline.worker_queue WHERE name = 'orphan'`)
	a, err = gauges.ReadAPI(ctx, api, pools)
	if err != nil {
		t.Fatal(err)
	}
	g.Apply(a)
	if _, ok := value(t, reg, "plumbline_worker_queue_pools", map[string]string{"queue": "orphan"}); ok {
		t.Error("the deleted queue orphan still has a plumbline_worker_queue_pools series")
	}
	if n := count(t, reg, "plumbline_worker_queue_size"); n != 3*len(gauges.QueueTypes)*2 {
		t.Errorf("plumbline_worker_queue_size has %d series, want %d", n, 3*len(gauges.QueueTypes)*2)
	}
}

// TestTableBytes (Spec 10.4.5, Spec 3.9.2, D-7): plumbline_db_table_bytes
// has one series for each table of the schema plumbline, read as the role
// plumbline_controller.
func TestTableBytes(t *testing.T) {
	e := queuetest.New(t)
	ctrl := e.Pool(dbtest.RoleController)
	reg := prometheus.NewPedanticRegistry()
	m, err := metrics.NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	m.TakeLease(1, metrics.LeaderSets{})
	sizes, err := gauges.ReadTableBytes(ctx, ctrl)
	if err != nil {
		t.Fatal(err)
	}
	tables := e.Int(`SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname = 'plumbline' AND c.relkind = 'r'`)
	if int64(len(sizes)) != tables || tables == 0 {
		t.Fatalf("%d sizes, want %d tables", len(sizes), tables)
	}
	gauges.NewController(m).ApplyTableBytes(sizes)
	if n := count(t, reg, "plumbline_db_table_bytes"); int64(n) != tables {
		t.Fatalf("%d series, want %d", n, tables)
	}
	if v, ok := value(t, reg, "plumbline_db_table_bytes", map[string]string{"table": "job"}); !ok || v <= 0 {
		t.Errorf(`plumbline_db_table_bytes{table="job"} = %v (exists %v), want > 0`, v, ok)
	}
}

type fakeLimiter struct {
	snap map[int64]platform.RateLimitSnapshot
	fail map[int64]error
	got  []platform.InstallationRef
}

func (f *fakeLimiter) RateLimit(_ context.Context, inst platform.InstallationRef) (platform.RateLimitSnapshot, error) {
	f.got = append(f.got, inst)
	if err := f.fail[inst.ID]; err != nil {
		return platform.RateLimitSnapshot{}, err
	}
	return f.snap[inst.ID], nil
}

func snapshot(remaining int) platform.RateLimitSnapshot {
	return platform.RateLimitSnapshot{
		Resources: map[string]platform.RateLimitResource{
			"core":    {Limit: 5000, Used: 5000 - remaining, Remaining: remaining, Reset: 1764417600},
			"graphql": {Limit: 5000, Remaining: 4999, Reset: 1764417601},
			"search":  {Limit: 30, Remaining: 30, Reset: 1764417602},
		},
		Rate: platform.RateLimitResource{Limit: 5000, Remaining: remaining, Reset: 1764417600},
	}
}

// TestRateRefresh (Spec 10.4.5, Spec 6.7, D-7): the snapshot of each
// organization with an installation is stored behind the fence as the role
// plumbline_controller, the three gauges have the labels org and resource
// (core and graphql only), and plumbline_rate_hold_active shows
// org.rate_hold_until. A failed GET /rate_limit keeps the last snapshot.
func TestRateRefresh(t *testing.T) {
	e := queuetest.New(t)
	ctrl := e.Pool(dbtest.RoleController)
	fencer := leader.PoolFencer{Pool: ctrl}
	f := e.Lease(ctrl, leader.LeaseController)
	acme, beta := e.Org("default", "acme"), e.Org("default", "beta")
	e.Exec(`UPDATE plumbline.org SET rate_hold_until = now() + interval '1 hour' WHERE id = $1`, beta)
	gone := e.Org("default", "gone")
	e.Exec(`UPDATE plumbline.org SET suspended = true WHERE id = $1`, gone)
	instOf := func(id int64) int64 { return e.Int(`SELECT installation_id FROM plumbline.org WHERE id = $1`, id) }

	reg := prometheus.NewPedanticRegistry()
	m, err := metrics.NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	m.TakeLease(f.Epoch, metrics.LeaderSets{})
	lim := &fakeLimiter{snap: map[int64]platform.RateLimitSnapshot{instOf(acme): snapshot(4000), instOf(beta): snapshot(100)}}
	rr := gauges.RateRefresh{DB: ctrl, Fencer: fencer, Limiter: lim, Gauges: gauges.NewController(m)}
	if err := rr.Run(ctx, f); err != nil {
		t.Fatal(err)
	}
	if len(lim.got) != 2 || lim.got[0].Account != "acme" || lim.got[1].Account != "beta" {
		t.Fatalf("GET /rate_limit calls %+v, want acme and beta (not the suspended gone)", lim.got)
	}
	check(t, reg, []gaugeCase{
		{"plumbline_github_rate_remaining", map[string]string{"org": "acme", "resource": "core"}, 4000},
		{"plumbline_github_rate_remaining", map[string]string{"org": "beta", "resource": "core"}, 100},
		{"plumbline_github_rate_remaining", map[string]string{"org": "acme", "resource": "graphql"}, 4999},
		{"plumbline_github_rate_limit", map[string]string{"org": "acme", "resource": "core"}, 5000},
		{"plumbline_github_rate_reset_timestamp_seconds", map[string]string{"org": "acme", "resource": "graphql"}, 1764417601},
		{"plumbline_rate_hold_active", map[string]string{"org": "acme"}, 0},
		{"plumbline_rate_hold_active", map[string]string{"org": "beta"}, 1},
	})
	if n := count(t, reg, "plumbline_github_rate_remaining"); n != 4 {
		t.Errorf("plumbline_github_rate_remaining has %d series, want 4 (no search resource)", n)
	}
	if got := e.Int(`SELECT (snapshot->'resources'->'core'->>'remaining')::bigint FROM plumbline.rate_limit_snapshot WHERE org_id = $1`, acme); got != 4000 {
		t.Errorf("stored core remaining %d, want 4000", got)
	}

	// acme fails: its last values stay; beta refreshes.
	lim.fail = map[int64]error{instOf(acme): errors.New("HTTP 502")}
	lim.snap[instOf(beta)] = snapshot(90)
	if err := rr.Run(ctx, f); err == nil || !strings.Contains(err.Error(), "acme") {
		t.Fatalf("Run: %v, want the error of acme", err)
	}
	check(t, reg, []gaugeCase{
		{"plumbline_github_rate_remaining", map[string]string{"org": "acme", "resource": "core"}, 4000},
		{"plumbline_github_rate_remaining", map[string]string{"org": "beta", "resource": "core"}, 90},
	})

	// A removed organization loses its series.
	e.Exec(`UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, acme)
	if err := rr.Run(ctx, f); err != nil {
		t.Fatal(err)
	}
	if _, ok := value(t, reg, "plumbline_github_rate_remaining", map[string]string{"org": "acme", "resource": "core"}); ok {
		t.Error("the removed organization acme still has a series")
	}

	// A stale fence writes nothing.
	e.ExpireLease(leader.LeaseController)
	f2 := e.Lease(ctrl, leader.LeaseController)
	if err := rr.Run(ctx, f); !errors.Is(err, leader.ErrNotLeader) {
		t.Fatalf("Run with the old fence: %v, want ErrNotLeader", err)
	}
	if err := rr.Run(ctx, f2); err != nil {
		t.Fatal(err)
	}
}

// TestRateRefreshNewTerm (Spec 6.7 "the last snapshot stays", Spec 10.4.5
// "Last GET /rate_limit value"): after a lease handover back to this
// replica, a failed first refresh exports the snapshot that is stored in
// rate_limit_snapshot (written by the other leader in the meantime), never
// the value that this process kept from its earlier term.
func TestRateRefreshNewTerm(t *testing.T) {
	e := queuetest.New(t)
	ctrl := e.Pool(dbtest.RoleController)
	fencer := leader.PoolFencer{Pool: ctrl}
	acme, beta := e.Org("default", "acme"), e.Org("default", "beta")
	instOf := func(id int64) int64 { return e.Int(`SELECT installation_id FROM plumbline.org WHERE id = $1`, id) }
	reg := prometheus.NewPedanticRegistry()
	m, err := metrics.NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	g := gauges.NewController(m)
	lim := &fakeLimiter{snap: map[int64]platform.RateLimitSnapshot{instOf(acme): snapshot(4000), instOf(beta): snapshot(3000)}}
	rr := gauges.RateRefresh{DB: ctrl, Fencer: fencer, Limiter: lim, Gauges: g}

	// Term 1 of this replica.
	f1 := e.Lease(ctrl, leader.LeaseController)
	m.TakeLease(f1.Epoch, metrics.LeaderSets{})
	if err := rr.Run(ctx, f1); err != nil {
		t.Fatal(err)
	}
	m.LoseLease()
	g.Reset()

	// The other leader stores newer snapshots of acme; beta has no newer
	// row from it, and its stored row is removed (a new installation).
	e.ExpireLease(leader.LeaseController)
	other := e.Lease(ctrl, leader.LeaseController)
	otherRR := gauges.RateRefresh{DB: ctrl, Fencer: fencer, Limiter: &fakeLimiter{snap: map[int64]platform.RateLimitSnapshot{instOf(acme): snapshot(50), instOf(beta): snapshot(3000)}}, Gauges: gauges.NewController(m)}
	if err := otherRR.Run(ctx, other); err != nil {
		t.Fatal(err)
	}
	m.LoseLease()
	e.Exec(`DELETE FROM plumbline.rate_limit_snapshot WHERE org_id = $1`, beta)

	// Term 2 of this replica: the first refresh of both fails.
	e.ExpireLease(leader.LeaseController)
	f2 := e.Lease(ctrl, leader.LeaseController)
	m.TakeLease(f2.Epoch, metrics.LeaderSets{})
	lim.fail = map[int64]error{instOf(acme): errors.New("HTTP 502"), instOf(beta): errors.New("HTTP 502")}
	if err := rr.Run(ctx, f2); err == nil {
		t.Fatal("Run: no error, want the errors of acme and beta")
	}
	check(t, reg, []gaugeCase{
		{"plumbline_github_rate_remaining", map[string]string{"org": "acme", "resource": "core"}, 50},
		{"plumbline_github_rate_limit", map[string]string{"org": "acme", "resource": "core"}, 5000},
	})
	if v, ok := value(t, reg, "plumbline_github_rate_remaining", map[string]string{"org": "beta", "resource": "core"}); ok {
		t.Errorf("beta exports %v from the earlier term of this process, want no series (no stored snapshot)", v)
	}
}

// TestWorkerQueuePoolsAll: Spec 9.2 pools[].queues ("all for every queue",
// EE-055), Spec 9.6 and Spec 10.4.4 plumbline_worker_queue_pools ("Number of
// pools that list the queue. 0 means that no pool serves it"): a pool with
// all serves each queue and counts at most once for it; all has no series
// (PlumblineQueueWithoutPool must not fire for a served queue).
func TestWorkerQueuePoolsAll(t *testing.T) {
	e := queuetest.New(t)
	api := e.Pool(dbtest.RoleAPI)
	e.Exec(`INSERT INTO plumbline.worker_queue (name) VALUES ('canary')`)
	for _, c := range []struct {
		name  string
		pools [][]string
		want  map[string]float64
	}{
		{"all", [][]string{{"all"}}, map[string]float64{"main": 1, "canary": 1}},
		{"all and canary", [][]string{{"all", "canary"}}, map[string]float64{"main": 1, "canary": 1}},
		{"all and a named pool", [][]string{{"all"}, {"canary", "extra"}}, map[string]float64{"main": 1, "canary": 2, "extra": 2}},
	} {
		t.Run(c.name, func(t *testing.T) {
			reg := prometheus.NewPedanticRegistry()
			m, err := metrics.NewAPI(reg, metrics.APISets{})
			if err != nil {
				t.Fatal(err)
			}
			a, err := gauges.ReadAPI(ctx, api, c.pools)
			if err != nil {
				t.Fatal(err)
			}
			gauges.NewAPIGauges(m).Apply(a)
			for q, want := range c.want {
				if v, ok := value(t, reg, "plumbline_worker_queue_pools", map[string]string{"queue": q}); !ok || v != want {
					t.Errorf("plumbline_worker_queue_pools{queue=%q} = %v (exists %v), want %v", q, v, ok, want)
				}
			}
			if n := count(t, reg, "plumbline_worker_queue_pools"); n != len(c.want) {
				t.Errorf("%d series, want %d", n, len(c.want))
			}
			if _, ok := value(t, reg, "plumbline_worker_queue_pools", map[string]string{"queue": "all"}); ok {
				t.Error(`a series queue="all" exists`)
			}
		})
	}
}
