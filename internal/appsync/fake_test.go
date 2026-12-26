package appsync

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// fakeDiscoverer is a platform.Discoverer with installations and pages of
// two repositories.
type fakeDiscoverer struct {
	mu        sync.Mutex
	insts     []platform.Installation
	repos     map[int64][]platform.Repository
	failPage  map[int64]int // installation -> the page (1-based) that fails
	failList  error
	listCalls map[int64]int
	bot       platform.Bot
	botCalls  int
	pageSize  int // repositories of one page; 0 means 2
	// hook, if set, runs at the start of ListInstallations (installation
	// 0) and of ListRepositories (the installation ID), outside the lock.
	hook func(installation int64)
}

func newDiscoverer() *fakeDiscoverer {
	return &fakeDiscoverer{repos: map[int64][]platform.Repository{}, failPage: map[int64]int{}, listCalls: map[int64]int{},
		bot: platform.Bot{UserID: 4242, Login: "plumbline[bot]"}}
}

func (f *fakeDiscoverer) Bot(context.Context) (platform.Bot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.botCalls++
	return f.bot, nil
}

func (f *fakeDiscoverer) ListInstallations(context.Context) ([]platform.Installation, error) {
	f.runHook(0)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failList != nil {
		return nil, f.failList
	}
	return append([]platform.Installation(nil), f.insts...), nil
}

func (f *fakeDiscoverer) runHook(installation int64) {
	f.mu.Lock()
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(installation)
	}
}

func (f *fakeDiscoverer) ListRepositories(_ context.Context, inst platform.InstallationRef, visit func([]platform.Repository) error) error {
	f.runHook(inst.ID)
	f.mu.Lock()
	f.listCalls[inst.ID]++
	repos := append([]platform.Repository(nil), f.repos[inst.ID]...)
	fail := f.failPage[inst.ID]
	size := f.pageSize
	f.mu.Unlock()
	if size <= 0 {
		size = 2
	}
	page := 0
	for i := 0; i < len(repos); i += size {
		page++
		if page == fail {
			return errors.New("page failed")
		}
		if err := visit(repos[i:min(i+size, len(repos))]); err != nil {
			return err
		}
	}
	if fail > page {
		return errors.New("page failed")
	}
	return nil
}

func (f *fakeDiscoverer) set(id int64, account string, suspended bool, repos ...platform.Repository) {
	f.mu.Lock()
	defer f.mu.Unlock()
	in := platform.Installation{Ref: platform.InstallationRef{ID: id, Account: account}, RepositorySelection: "selected",
		AccountID: id * 100}
	if suspended {
		t := time.Now()
		in.SuspendedAt = &t
	}
	found := false
	for i := range f.insts {
		if f.insts[i].Ref.ID == id {
			f.insts[i], found = in, true
		}
	}
	if !found {
		f.insts = append(f.insts, in)
	}
	for i := range repos {
		repos[i].Organization = account
	}
	f.repos[id] = repos
}

// setAccount gives the installation id the account ID accountID: a
// reinstall of an account gets a new installation ID (Spec 3.2.4).
func (f *fakeDiscoverer) setAccount(id, accountID int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.insts {
		if f.insts[i].Ref.ID == id {
			f.insts[i].AccountID = accountID
		}
	}
}

// setSelection gives the installation id the repository selection sel
// (all or selected, Spec 4.2.3); set always writes selected.
func (f *fakeDiscoverer) setSelection(id int64, sel string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.insts {
		if f.insts[i].Ref.ID == id {
			f.insts[i].RepositorySelection = sel
		}
	}
}

func (f *fakeDiscoverer) drop(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.insts {
		if f.insts[i].Ref.ID == id {
			f.insts = append(f.insts[:i], f.insts[i+1:]...)
			return
		}
	}
}

func repo(id int64, name string) platform.Repository {
	return platform.Repository{PlatformID: id, FullName: name, DefaultBranch: "main", Private: true}
}

// fakeRedeliverer is a github.Redeliverer with a fixed delivery list,
// newest first, in pages of 10.
type fakeRedeliverer struct {
	mu          sync.Mutex
	deliveries  []github.HookDelivery
	redelivered []int64        // each call, also a failed one
	fail        map[int64]bool // ids whose call fails (HTTP 502)
}

func (f *fakeRedeliverer) ListDeliveries(_ context.Context, visit func([]github.HookDelivery) (bool, error)) error {
	f.mu.Lock()
	list := append([]github.HookDelivery(nil), f.deliveries...)
	f.mu.Unlock()
	for i := 0; i < len(list); i += 10 {
		more, err := visit(list[i:min(i+10, len(list))])
		if err != nil || !more {
			return err
		}
	}
	return nil
}

func (f *fakeRedeliverer) Redeliver(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redelivered = append(f.redelivered, id)
	if f.fail[id] {
		return errors.New("github: HTTP 502")
	}
	return nil
}

// env is one scratch database with a Syncer as the role controller.
type env struct {
	t      *testing.T
	e      *queuetest.Env
	fencer leader.PoolFencer
	q      *queue.PG
	tq     *queue.PGTasks
	fence  leader.Fence
	disc   *fakeDiscoverer
	redel  *fakeRedeliverer
	m      *metrics.Controller
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := queuetest.New(t)
	pool := e.Pool(dbtest.RoleController)
	fencer := leader.PoolFencer{Pool: pool}
	m, err := metrics.NewController(prometheus.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	ev := &env{t: t, e: e, fencer: fencer, q: queue.New(pool, fencer), tq: queue.NewTasks(pool, fencer),
		disc: newDiscoverer(), redel: &fakeRedeliverer{}, m: m}
	ev.fence = e.Lease(pool, leader.LeaseController)
	e.Exec(`INSERT INTO plumbline.platform (type, endpoint) VALUES ('github', 'https://api.github.com/')`)
	e.Exec(`INSERT INTO plumbline.scheduler_state (name, cron) VALUES ('app-sync', '0 0,4,8,12,16,20 * * *')`)
	return ev
}

func baseConfig() *config.Config {
	c := config.Defaults()
	c.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"acme", "beta"}}}
	c.Schedulers.Spread = 10 * time.Minute
	return c
}

func (ev *env) syncer(cfg *config.Config) *Syncer {
	ev.t.Helper()
	s, err := New(Options{Config: cfg, Discoverer: ev.disc, Redeliverer: ev.redel, Fencer: ev.fencer, Queue: ev.q,
		Tasks: ev.tq, Metrics: ev.m, Log: slog.New(slog.DiscardHandler),
		Jitter: func(max time.Duration) time.Duration { return max / 2 }})
	if err != nil {
		ev.t.Fatal(err)
	}
	return s
}

func gauge(t *testing.T, g prometheus.Gauge) float64 {
	t.Helper()
	var m dto.Metric
	if err := g.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetGauge().GetValue()
}

// jobs returns "<full name>:<reason>:<priority>" of each pending entry.
func (ev *env) jobs() map[string]string {
	ev.t.Helper()
	rows, err := ev.e.Admin.Query(context.Background(), `SELECT r.full_name, j.reason, j.priority FROM plumbline.job j
  JOIN plumbline.repo r ON r.id = j.repo_id WHERE j.state = 'pending'`)
	if err != nil {
		ev.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, r string
		var p int
		if err := rows.Scan(&n, &r, &p); err != nil {
			ev.t.Fatal(err)
		}
		out[n] = r + ":" + strconv.Itoa(p)
	}
	return out
}

func (ev *env) repoID(name string) int64 {
	return ev.e.Int(`SELECT id FROM plumbline.repo WHERE full_name = $1`, name)
}

// active makes the repository have an active (running) job and returns its ID.
func (ev *env) active(name string) string {
	var id string
	ev.e.Scan(`INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch, pool, queue_at_dequeue)
VALUES (gen_random_uuid(), $1, 'api-request', 130, 'running', now(), 1, 'default', 'main') RETURNING id::text`,
		[]any{ev.repoID(name)}, &id)
	return id
}
