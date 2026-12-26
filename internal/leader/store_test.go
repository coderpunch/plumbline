package leader_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

var ctx = context.Background()

const (
	holderA = "pod-a/0123456789abcdef"
	holderB = "pod-b/fedcba9876543210"
)

// TestLeaseTakeRenewRelease: the SQL of Spec 3.4.2 as the role controller.
// The first take has no previous expiry ('-infinity'); a take of a held
// lease returns nil; the renewal needs the holder and the epoch; a release
// lets the standby take at once with the epoch plus one.
func TestLeaseTakeRenewRelease(t *testing.T) {
	e := queuetest.New(t)
	st := leader.NewStore(e.Pool(dbtest.RoleController))

	tk, err := st.Take(ctx, leader.LeaseController, holderA, 15*time.Second)
	if err != nil || tk == nil {
		t.Fatalf("first take = %+v, %v", tk, err)
	}
	if tk.Fence != (leader.Fence{Lease: leader.LeaseController, Holder: holderA, Epoch: 1}) || !tk.PreviousExpiry.IsZero() || tk.TakenAt.IsZero() {
		t.Fatalf("first take %+v", tk)
	}
	// Spec 3.4.6: no other holder's lease ended before the first take.
	if !leader.StartupAllowed(true, *tk, 15*time.Second) {
		t.Error("the first take of a fresh database must run the start-up tasks")
	}
	if other, err := st.Take(ctx, leader.LeaseController, holderB, 15*time.Second); err != nil || other != nil {
		t.Fatalf("take of a held lease = %+v, %v; want nil", other, err)
	}
	exp, ok, err := st.Renew(ctx, tk.Fence, 15*time.Second)
	if err != nil || !ok || time.Until(exp) < 10*time.Second {
		t.Fatalf("Renew = %s, %v, %v", exp, ok, err)
	}
	for _, f := range []leader.Fence{
		{Lease: leader.LeaseController, Holder: holderB, Epoch: 1},
		{Lease: leader.LeaseController, Holder: holderA, Epoch: 2},
	} {
		if _, ok, err := st.Renew(ctx, f, 15*time.Second); err != nil || ok {
			t.Fatalf("Renew(%+v) = %v, %v; want false", f, ok, err)
		}
	}
	if err := st.Release(ctx, tk.Fence); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.Renew(ctx, tk.Fence, 15*time.Second); ok {
		t.Fatal("renewal after the release passed")
	}
	tb, err := st.Take(ctx, leader.LeaseController, holderB, 15*time.Second)
	if err != nil || tb == nil || tb.Fence.Epoch != 2 {
		t.Fatalf("take after release = %+v, %v; want epoch 2", tb, err)
	}
	// Spec 3.4.6: the lease of another holder ended less than one TTL ago.
	if !tb.OtherHolderEndedRecently(15*time.Second) || leader.StartupAllowed(true, *tb, 15*time.Second) {
		t.Errorf("take after a release: previous expiry %s, taken %s; the start-up tasks must not run", tb.PreviousExpiry, tb.TakenAt)
	}
}

// TestLeaseStealAfterExpiry: a lease that was not renewed for its TTL is
// taken by another replica; the old holder's renewal then fails (Spec 3.4.2).
func TestLeaseStealAfterExpiry(t *testing.T) {
	e := queuetest.New(t)
	st := leader.NewStore(e.Pool(dbtest.RoleController))
	tk, err := st.Take(ctx, leader.LeaseController, holderA, time.Second)
	if err != nil || tk == nil {
		t.Fatal(tk, err)
	}
	if other, _ := st.Take(ctx, leader.LeaseController, holderB, time.Second); other != nil {
		t.Fatal("take before the TTL ended passed")
	}
	time.Sleep(1100 * time.Millisecond)
	tb, err := st.Take(ctx, leader.LeaseController, holderB, time.Minute)
	if err != nil || tb == nil || tb.Fence.Epoch != tk.Fence.Epoch+1 {
		t.Fatalf("take after expiry = %+v, %v", tb, err)
	}
	if d := tb.TakenAt.Sub(tb.PreviousExpiry); d < 0 || d > time.Second {
		t.Errorf("previous expiry %s, taken %s", tb.PreviousExpiry, tb.TakenAt)
	}
	if _, ok, err := st.Renew(ctx, tk.Fence, time.Second); err != nil || ok {
		t.Fatalf("renewal of the old holder = %v, %v; want false", ok, err)
	}
	if err := leader.WithFence(ctx, e.Pool(dbtest.RoleController), tk.Fence, func(pgx.Tx) error { return nil }); !errors.Is(err, leader.ErrNotLeader) {
		t.Fatalf("fence of the old holder = %v, want ErrNotLeader", err)
	}
}

// TestStartupRule: the start-up tasks run only at the first take of a
// process and only if no other holder's lease ended less than one TTL
// before the take (Spec 3.4.6, EE-016, EE-019).
func TestStartupRule(t *testing.T) {
	e := queuetest.New(t)
	st := leader.NewStore(e.Pool(dbtest.RoleController))
	ttl := 15 * time.Second
	cases := []struct {
		name      string
		expiredAt string // SQL expression of the old expires_at
		first     bool
		want      bool
	}{
		{"long ago, first take", "now() - interval '1 hour'", true, true},
		{"long ago, later take", "now() - interval '1 hour'", false, false},
		{"just ended, first take", "now() - interval '1 second'", true, false},
		{"one TTL and a bit ago", "now() - interval '16 seconds'", true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e.Exec(`UPDATE plumbline.leader_lease SET holder = $1, expires_at = `+c.expiredAt+` WHERE name = 'controller'`, holderB)
			tk, err := st.Take(ctx, leader.LeaseController, holderA, ttl)
			if err != nil || tk == nil {
				t.Fatal(tk, err)
			}
			if got := leader.StartupAllowed(c.first, *tk, ttl); got != c.want {
				t.Errorf("StartupAllowed = %v, want %v (previous %s, taken %s)", got, c.want, tk.PreviousExpiry, tk.TakenAt)
			}
		})
	}
}

// TestLeaseRoles: each role writes only its own lease row (Spec 3.2.3,
// row-level security of Spec 3.2.12).
func TestLeaseRoles(t *testing.T) {
	e := queuetest.New(t)
	ctrl := leader.NewStore(e.Pool(dbtest.RoleController))
	api := leader.NewStore(e.Pool(dbtest.RoleAPI))
	if tk, err := ctrl.Take(ctx, leader.LeaseEvents, holderA, time.Minute); err != nil || tk != nil {
		t.Errorf("controller took the lease events: %+v, %v", tk, err)
	}
	if tk, err := api.Take(ctx, leader.LeaseController, holderA, time.Minute); err != nil || tk != nil {
		t.Errorf("api took the lease controller: %+v, %v", tk, err)
	}
	if tk, err := api.Take(ctx, leader.LeaseEvents, holderA, time.Minute); err != nil || tk == nil {
		t.Errorf("api take of events = %+v, %v", tk, err)
	}
	if _, err := ctrl.Take(ctx, "other", holderA, time.Minute); !errors.Is(err, leader.ErrInvalidLease) {
		t.Errorf("take of an unknown lease = %v", err)
	}
	if _, err := ctrl.Take(ctx, leader.LeaseController, "bad holder", time.Minute); !errors.Is(err, leader.ErrInvalidLease) {
		t.Errorf("take with a bad holder = %v", err)
	}
}

// TestFireStore: the fire transaction of Spec 3.4.4 and the scheduler state
// of Spec 3.4.5, as the role controller behind the fence.
func TestFireStore(t *testing.T) {
	e := queuetest.New(t)
	pool := e.Pool(dbtest.RoleController)
	f := e.Lease(pool, leader.LeaseController)
	fs := leader.NewFireStore(pool, leader.PoolFencer{Pool: pool})

	st, err := fs.SyncSchedulerState(ctx, f, model.SchedulerHot, "0 * * * *", "")
	if err != nil || st.Cron != "0 * * * *" || st.TimeZone != "UTC" || st.Name != model.SchedulerHot {
		t.Fatalf("SyncSchedulerState = %+v, %v", st, err)
	}
	same, err := fs.SyncSchedulerState(ctx, f, model.SchedulerHot, "0 * * * *", "UTC")
	if err != nil || !same.ConfiguredAt.Equal(st.ConfiguredAt) {
		t.Fatalf("an unchanged value moved configured_at: %s to %s (%v)", st.ConfiguredAt, same.ConfiguredAt, err)
	}
	changed, err := fs.SyncSchedulerState(ctx, f, model.SchedulerHot, "0 * * * *", "Europe/Berlin")
	if err != nil || !changed.ConfiguredAt.After(st.ConfiguredAt) {
		t.Fatalf("a changed time zone kept configured_at: %+v, %v", changed, err)
	}

	p := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	next := p.Add(time.Hour)
	req := leader.FireRequest{Name: model.SchedulerHot, FireAt: p, Replay: leader.IsReplay(p, p.Add(time.Minute), 5*time.Second), NextFireAt: next}
	res, err := fs.RecordFire(ctx, f, req)
	if err != nil || !res.Recorded || res.TaskID == "" {
		t.Fatalf("RecordFire = %+v, %v", res, err)
	}
	var (
		action, executor, reason, dedup string
		prio                            int
		payload                         map[string]any
	)
	e.Scan(`SELECT action, executor, reason, priority, dedup_key, payload FROM plumbline.task WHERE id = $1`, []any{res.TaskID},
		&action, &executor, &reason, &prio, &dedup, &payload)
	if action != "schedule-fire" || executor != "controller" || reason != "schedule-hot" || prio != 0 ||
		payload["scheduler"] != "schedule-hot" || dedup[:len("schedule-hot@")] != "schedule-hot@" {
		t.Fatalf("fire task %s %s %s %d %s %v", action, executor, reason, prio, dedup, payload)
	}
	var (
		replay bool
		epoch  int64
		taskID string
		nextAt time.Time
	)
	e.Scan(`SELECT replay, epoch, task_id FROM plumbline.scheduler_fire WHERE name = 'schedule-hot' AND fire_at = $1`, []any{p}, &replay, &epoch, &taskID)
	if !replay || epoch != f.Epoch || taskID != res.TaskID {
		t.Fatalf("fire row replay %v epoch %d task %s", replay, epoch, taskID)
	}
	e.Scan(`SELECT next_fire_at FROM plumbline.scheduler_state WHERE name = 'schedule-hot'`, nil, &nextAt)
	if !nextAt.Equal(next) {
		t.Errorf("next_fire_at %s, want %s", nextAt, next)
	}
	if ok, err := fs.FireExists(ctx, model.SchedulerHot, p); err != nil || !ok {
		t.Fatalf("FireExists = %v, %v", ok, err)
	}
	if ok, _ := fs.FireExists(ctx, model.SchedulerHot, next); ok {
		t.Fatal("FireExists of a fire that did not happen")
	}

	// A second leader (new epoch) records the same fire: nothing happens.
	e.ExpireLease(leader.LeaseController)
	f2 := e.Lease(pool, leader.LeaseController)
	if res, err := fs.RecordFire(ctx, f2, req); err != nil || res.Recorded || res.TaskID != "" {
		t.Fatalf("second RecordFire = %+v, %v; want not recorded", res, err)
	}
	if n := e.Int(`SELECT count(*) FROM plumbline.task`); n != 1 {
		t.Fatalf("tasks = %d, want 1: a fire runs at most one time", n)
	}
	// The old leader cannot record a fire.
	if _, err := fs.RecordFire(ctx, f, leader.FireRequest{Name: model.SchedulerHot, FireAt: next}); !errors.Is(err, leader.ErrNotLeader) {
		t.Fatalf("RecordFire of the old epoch = %v", err)
	}

	// A cleanup scheduler: its fixed dedup_key; a second fire while the task
	// waits records the fire with task_id NULL.
	cleanup := leader.FireRequest{Name: model.SchedulerHistoryCleanup, FireAt: p, Action: model.TaskRetention,
		Executor: model.ExecutorController, Priority: model.TaskRetention.Priority(), DedupKey: "retention"}
	r1, err := fs.RecordFire(ctx, f2, cleanup)
	if err != nil || !r1.Recorded || r1.TaskID == "" {
		t.Fatalf("cleanup fire = %+v, %v", r1, err)
	}
	e.Scan(`SELECT action, reason, priority, dedup_key FROM plumbline.task WHERE id = $1`, []any{r1.TaskID}, &action, &reason, &prio, &dedup)
	if action != "retention" || reason != model.TaskReasonCron || prio != 10 || dedup != "retention" {
		t.Fatalf("cleanup task %s %s %d %s", action, reason, prio, dedup)
	}
	cleanup.FireAt = next
	r2, err := fs.RecordFire(ctx, f2, cleanup)
	if err != nil || !r2.Recorded || r2.TaskID != "" {
		t.Fatalf("cleanup fire with a waiting task = %+v, %v; want recorded without a task", r2, err)
	}
	var nullTask *string
	e.Scan(`SELECT task_id FROM plumbline.scheduler_fire WHERE name = 'history-cleanup' AND fire_at = $1`, []any{next}, &nullTask)
	if nullTask != nil {
		t.Errorf("task_id %v, want NULL", *nullTask)
	}
}

type termLog struct {
	mu      sync.Mutex
	active  int
	overlap bool
	terms   chan leader.Term
}

func (l *termLog) Lead(ctx context.Context, term leader.Term) {
	l.mu.Lock()
	l.active++
	if l.active > 1 {
		l.overlap = true
	}
	l.mu.Unlock()
	l.terms <- term
	<-ctx.Done()
	l.mu.Lock()
	l.active--
	l.mu.Unlock()
}

// TestElectorFailover: two replicas on one database; one leads at a time.
// At the graceful stop of the leader, the standby takes the lease within
// one take interval, with the epoch plus one and without the start-up tasks
// (Spec 3.4.1, Spec 3.4.2, Spec 3.4.6).
func TestElectorFailover(t *testing.T) {
	e := queuetest.New(t)
	timings := leader.Timings{TTL: time.Second, RenewEvery: 200 * time.Millisecond, TakeEvery: 100 * time.Millisecond, LockTimeout: time.Second}
	log := &termLog{terms: make(chan leader.Term, 4)}
	run := func(holder string) (context.CancelFunc, chan error) {
		el, err := leader.NewElector(leader.ElectorConfig{Store: leader.NewStore(e.Pool(dbtest.RoleController)),
			Lease: leader.LeaseController, Holder: holder, Timings: timings})
		if err != nil {
			t.Fatal(err)
		}
		c, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- el.Run(c, log) }()
		return cancel, done
	}
	cancelA, doneA := run(holderA)
	first := <-log.terms
	if first.Fence.Holder != holderA || !first.Startup {
		t.Fatalf("first term %+v", first)
	}
	cancelB, doneB := run(holderB)
	defer func() { cancelB(); <-doneB }()
	time.Sleep(500 * time.Millisecond)
	select {
	case tm := <-log.terms:
		t.Fatalf("the standby led while the leader renewed: %+v", tm)
	default:
	}
	stop := time.Now()
	cancelA()
	if err := <-doneA; err != nil {
		t.Fatal(err)
	}
	var second leader.Term
	select {
	case second = <-log.terms:
	case <-time.After(5 * time.Second):
		t.Fatal("the standby did not take the lease")
	}
	if d := time.Since(stop); d > timings.TakeEvery+500*time.Millisecond {
		t.Errorf("failover after a graceful stop took %s", d)
	}
	if second.Fence.Holder != holderB || second.Fence.Epoch != first.Fence.Epoch+1 || second.Startup {
		t.Fatalf("second term %+v, want holder B, epoch %d, no start-up", second, first.Fence.Epoch+1)
	}
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.overlap {
		t.Fatal("two replicas led at the same time")
	}
}

// TestWithFenceCallTimeout: Spec 3.3.12 gives a timeout for each call, and
// Spec 3.4.3 says "a fenced transaction must be short. The lock_timeout and
// the call timeouts of Section 3.3.12 limit it." The timeout of the fenced
// call bounds every statement in the transaction, also a statement that the
// callback runs with a context without a deadline. A call without a deadline
// gets the call timeout of the fencer ("Other writes 10 s"). The statement is
// cancelled, not only the commit, and the lease row is free after the call.
func TestWithFenceCallTimeout(t *testing.T) {
	const limit = 300 * time.Millisecond
	for _, c := range []struct {
		name   string
		fencer func(*leader.PoolFencer)
		ctx    func() (context.Context, context.CancelFunc)
	}{
		{"timeout of the caller", func(*leader.PoolFencer) {},
			func() (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, limit) }},
		{"call timeout of the fencer", func(p *leader.PoolFencer) { p.CallTimeout = limit },
			func() (context.Context, context.CancelFunc) { return context.WithCancel(ctx) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := queuetest.New(t)
			pool := e.Pool(dbtest.RoleController)
			f := e.Lease(pool, leader.LeaseController)
			p := leader.PoolFencer{Pool: pool}
			c.fencer(&p)
			cctx, cancel := c.ctx()
			defer cancel()
			var stmtErr error
			start := time.Now()
			err := p.WithFence(cctx, f, func(tx pgx.Tx) error {
				// A closure over a context without a deadline.
				_, stmtErr = tx.Exec(context.Background(), `SELECT pg_sleep(3)`)
				return stmtErr
			})
			d := time.Since(start)
			if err == nil || stmtErr == nil {
				t.Fatalf("WithFence = %v, statement = %v; want both to fail at the call timeout", err, stmtErr)
			}
			if d > limit+time.Second {
				t.Errorf("the call ended after %s, want about %s", d, limit)
			}
			deadline := time.Now().Add(5 * time.Second)
			for e.Int(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND query LIKE 'SELECT pg_sleep(3)' AND state = 'active'`) != 0 {
				if time.Now().After(deadline) {
					t.Fatal("the statement still runs after the call timeout")
				}
				time.Sleep(20 * time.Millisecond)
			}
			// The lease row is free: a renewal does not wait.
			rctx, rcancel := context.WithTimeout(ctx, time.Second)
			defer rcancel()
			if _, ok, err := leader.NewStore(pool).Renew(rctx, f, time.Minute); err != nil || !ok {
				t.Fatalf("renewal after the call = %v, %v", ok, err)
			}
		})
	}
}
