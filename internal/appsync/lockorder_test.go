package appsync

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/queue"
)

// pause stops one goroutine at a point until the test releases it.
type pause struct {
	once    sync.Once
	reached chan struct{}
	release chan struct{}
	freed   sync.Once
}

func newPause() *pause {
	return &pause{reached: make(chan struct{}), release: make(chan struct{})}
}

func (p *pause) wait() {
	p.once.Do(func() {
		close(p.reached)
		<-p.release
	})
}

func (p *pause) free() { p.freed.Do(func() { close(p.release) }) }

// pauseTx stops before the first Exec that match selects.
type pauseTx struct {
	pgx.Tx
	match func(sql string, args []any) bool
	p     *pause
}

func (t pauseTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if t.match(sql, args) {
		t.p.wait()
	}
	return t.Tx.Exec(ctx, sql, args...)
}

// pauseFencer gives each fenced transaction a pauseTx.
type pauseFencer struct {
	inner leader.Fencer
	match func(sql string, args []any) bool
	p     *pause
}

func (f pauseFencer) WithFence(ctx context.Context, fe leader.Fence, fn func(pgx.Tx) error) error {
	return f.inner.WithFence(ctx, fe, func(tx pgx.Tx) error { return fn(pauseTx{tx, f.match, f.p}) })
}

// recordFencer records the result of each fenced transaction, also of a
// transaction that App Sync runs again.
type recordFencer struct {
	inner leader.Fencer
	mu    sync.Mutex
	errs  []error
}

func (f *recordFencer) WithFence(ctx context.Context, fe leader.Fence, fn func(pgx.Tx) error) error {
	err := f.inner.WithFence(ctx, fe, fn)
	f.mu.Lock()
	f.errs = append(f.errs, err)
	f.mu.Unlock()
	return err
}

func (f *recordFencer) deadlocks() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, err := range f.errs {
		if isDeadlock(err) {
			n++
		}
	}
	return n
}

// claimOrgUpdate selects the UPDATE of the org row of the claim (Spec
// 3.3.5): the claim holds the job row and the tenant row at that point.
func claimOrgUpdate(sql string, _ []any) bool {
	return strings.Contains(sql, "UPDATE plumbline.org") && strings.Contains(sql, "last_dispatch_at")
}

func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timeout: %s", what)
	}
}

// waitLockWait waits until a session of the scratch database waits for a
// lock.
func waitLockWait(t *testing.T, ev *env) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ev.e.Int(`SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timeout: no session waits for a lock")
}

type claimResult struct {
	c   *queue.Claimed
	err error
}

// lockOrderEnv has the installations acme (tenant t1) and beta (tenant t2)
// after one sync. The only pending job of beta is the job of beta/x, which
// the claim can take now; its ID is returned.
func lockOrderEnv(t *testing.T) (*env, *config.Config, string) {
	t.Helper()
	ev := newEnv(t)
	cfg := baseConfig()
	cfg.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"acme"}}, {ID: "t2", Orgs: []string{"beta"}}}
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	ev.disc.set(11, "beta", false, repo(20, "beta/x"), repo(21, "beta/y"))
	if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.e.Exec(`DELETE FROM plumbline.job WHERE repo_id = $1`, ev.repoID("beta/y"))
	ev.e.Exec(`UPDATE plumbline.job SET not_before = now() - interval '1 second'`)
	var id string
	ev.e.Scan(`SELECT id::text FROM plumbline.job WHERE repo_id = $1`, []any{ev.repoID("beta/x")}, &id)
	return ev, cfg, id
}

func (ev *env) setHook(h func(int64)) {
	ev.disc.mu.Lock()
	ev.disc.hook = h
	ev.disc.mu.Unlock()
}

// claimBeta runs the claim of Spec 3.3.5 for tenant t2 in a goroutine; the
// claim stops before its UPDATE of the org row (pause p).
func (ev *env) claimBeta(p *pause) <-chan claimResult {
	cq := queue.New(ev.fencer.Pool, pauseFencer{inner: ev.fencer, match: claimOrgUpdate, p: p})
	out := make(chan claimResult, 1)
	go func() {
		c, err := cq.Claim(ctx, ev.fence, queue.ClaimFilter{Pool: "default", AllQueues: true, Tenants: []string{"t2"}})
		out <- claimResult{c, err}
	}()
	return out
}

func (ev *env) syncWith(cfg *config.Config, fencer leader.Fencer) <-chan error {
	s, err := New(Options{Config: cfg, Discoverer: ev.disc, Fencer: fencer, Queue: ev.q, Tasks: ev.tq,
		Log: slog.New(slog.DiscardHandler), Jitter: func(max time.Duration) time.Duration { return max / 2 }})
	if err != nil {
		ev.t.Fatal(err)
	}
	out := make(chan error, 1)
	go func() {
		_, err := s.Sync(ctx, ev.fence, Request{})
		out <- err
	}()
	return out
}

func recv[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("timeout: %s", what)
		panic("unreachable")
	}
}

// TestPurgeLockOrder: Spec 3.4.3 ("a fenced transaction must be short";
// lock_timeout 2 s) with the claim of Spec 3.3.5, and the purge of App
// Sync (Spec 4.3.4, Spec 4.3.5, Spec 3.3.9). The claim locks the job row,
// then the tenant row, then the org row. The App Sync transactions that
// change an organization and purge its pending jobs (installation removed,
// installation suspended, step 8) lock the pending job rows that the purge
// moves before they change the org row. Thus a claim that holds such a job
// row while App Sync runs causes no deadlock (SQLSTATE 40P01): App Sync
// waits for the claim, and the claimed job is not purged.
func TestPurgeLockOrder(t *testing.T) {
	cases := []struct {
		name   string
		change func(ev *env)
		hookAt int64 // the claim starts at this discoverer call
	}{
		{"installation removed (Spec 4.3.5)", func(ev *env) { ev.disc.drop(11) }, 0},
		{"installation suspended (Spec 4.3.4)", func(ev *env) {
			ev.disc.set(11, "beta", true, repo(20, "beta/x"), repo(21, "beta/y"))
		}, 10},
		{"repository not in the list, step 8 (Spec 4.3.5)", func(ev *env) {
			ev.disc.set(11, "beta", false, repo(21, "beta/y"))
		}, 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, cfg, jobID := lockOrderEnv(t)
			tc.change(ev)

			// App Sync stops at the discoverer call hookAt: after the
			// upsert of the beta row (which waits for the tenant row of a
			// claim), before the transaction with the purge of beta.
			at, goOn := newPause(), newPause()
			defer goOn.free()
			ev.setHook(func(id int64) {
				if id == tc.hookAt {
					at.once.Do(func() { close(at.reached); <-goOn.release })
				}
			})
			rec := &recordFencer{inner: ev.fencer}
			syncDone := ev.syncWith(cfg, rec)
			waitFor(t, at.reached, "App Sync at the discoverer call")

			p := newPause()
			defer p.free()
			claimDone := ev.claimBeta(p)
			waitFor(t, p.reached, "the claim holds the job row")
			goOn.free()
			waitLockWait(t, ev) // App Sync waits for the job row of the claim
			p.free()

			cr := recv(t, claimDone, "claim")
			syncErr := recv(t, syncDone, "App Sync")
			if cr.err != nil || cr.c == nil || cr.c.JobID.String() != jobID {
				t.Errorf("claim: %+v, %v; want job %s", cr.c, cr.err, jobID)
			}
			if syncErr != nil {
				t.Errorf("App Sync: %v", syncErr)
			}
			if n := rec.deadlocks(); n != 0 {
				t.Errorf("App Sync transactions with a deadlock (40P01): %d, want 0", n)
			}
			var state string
			ev.e.Scan(`SELECT state FROM plumbline.job WHERE id = $1::uuid`, []any{jobID}, &state)
			if state != "claimed" {
				t.Errorf("job state %q, want claimed (not purged)", state)
			}
		})
	}
}

// TestPurgeDeadlockRetry: Spec 3.4.3 and Spec 4.3.4. A job that becomes
// pending after App Sync locked the pending rows of the organization, and
// that a claim takes before the purge, can still cause a deadlock between
// the claim and the purge. App Sync then runs its transaction once again,
// so the sync does not fail.
func TestPurgeDeadlockRetry(t *testing.T) {
	ev, cfg, _ := lockOrderEnv(t)
	betaOrg := ev.e.Int(`SELECT id FROM plumbline.org WHERE name = 'beta'`)
	ev.e.Exec(`DELETE FROM plumbline.job`)
	ev.disc.set(11, "beta", true, repo(20, "beta/x"), repo(21, "beta/y"))

	// App Sync stops before the purge of beta in the suspend transaction.
	at := newPause()
	defer at.free()
	purgeBeta := func(sql string, args []any) bool {
		return strings.Contains(sql, "DELETE FROM plumbline.job j") && len(args) == 2 && args[1] == betaOrg
	}
	rec := &recordFencer{inner: pauseFencer{inner: ev.fencer, match: purgeBeta, p: at}}
	syncDone := ev.syncWith(cfg, rec)
	waitFor(t, at.reached, "App Sync before the purge of beta")

	// A new pending job of beta, which the claim takes.
	var jobID string
	ev.e.Scan(`INSERT INTO plumbline.job (id, repo_id, reason, priority, not_before)
VALUES (gen_random_uuid(), $1, 'api-request', 130, now() - interval '1 second') RETURNING id::text`,
		[]any{ev.repoID("beta/x")}, &jobID)
	p := newPause()
	defer p.free()
	claimDone := ev.claimBeta(p)
	waitFor(t, p.reached, "the claim holds the new job row")
	at.free()
	waitLockWait(t, ev) // the purge waits for the job row of the claim
	p.free()

	cr := recv(t, claimDone, "claim")
	if err := recv(t, syncDone, "App Sync"); err != nil {
		t.Fatalf("App Sync: %v", err)
	}
	var state string
	switch {
	case cr.err == nil:
		// App Sync lost the deadlock and ran its transaction again.
		if n := rec.deadlocks(); n != 1 {
			t.Errorf("App Sync transactions with a deadlock: %d, want 1", n)
		}
		ev.e.Scan(`SELECT state FROM plumbline.job WHERE id = $1::uuid`, []any{jobID}, &state)
		if cr.c == nil || cr.c.JobID.String() != jobID || state != "claimed" {
			t.Errorf("claim %+v, job state %q; want the claimed job %s", cr.c, state, jobID)
		}
	case isDeadlock(cr.err):
		// The claim lost the deadlock; the purge moved the job.
		ev.e.Scan(`SELECT outcome FROM plumbline.job_history WHERE id = $1::uuid`, []any{jobID}, &state)
		if state != "purged" {
			t.Errorf("history outcome %q, want purged", state)
		}
	default:
		t.Errorf("claim: %v", cr.err)
	}
	var suspended bool
	ev.e.Scan(`SELECT suspended FROM plumbline.org WHERE id = $1`, []any{betaOrg}, &suspended)
	if !suspended {
		t.Error("beta must be suspended")
	}
}
