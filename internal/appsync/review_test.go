package appsync

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/scheduler"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// TestReinstallAfterSuspend: Spec 4.2.2 step 5, Spec 4.3.4 and Spec 4.2.4.
// An account whose installation was suspended and then removed comes back
// with a new installation ID. The org row keeps suspended = true from the
// old installation; the reinstall is not suspended, so App Sync clears the
// flag (unsuspend), and each repository gets the reason installed (50). No
// entry is purged.
func TestReinstallAfterSuspend(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))
	s := ev.syncer(cfg)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	orgID := ev.e.Int(`SELECT id FROM plumbline.org WHERE name = 'acme'`)
	ev.disc.set(10, "acme", true, repo(1, "acme/a"), repo(2, "acme/b"))
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.disc.drop(10)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	var suspended bool
	ev.e.Scan(`SELECT suspended FROM plumbline.org WHERE id = $1`, []any{orgID}, &suspended)
	if !suspended {
		t.Fatal("precondition: the removed org row keeps suspended = true")
	}
	ev.e.Exec(`DELETE FROM plumbline.job`)
	ev.e.Exec(`DELETE FROM plumbline.job_history`)

	ev.disc.set(20, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))
	ev.disc.setAccount(20, 1000) // the account of installation 10
	res, err := s.Sync(ctx, ev.fence, Request{})
	if err != nil {
		t.Fatal(err)
	}
	var inst int64
	ev.e.Scan(`SELECT suspended, installation_id FROM plumbline.org WHERE id = $1`, []any{orgID}, &suspended, &inst)
	if suspended || inst != 20 {
		t.Errorf("org after the reinstall: suspended %v installation %d, want false 20", suspended, inst)
	}
	want := "map[acme/a:installed:50 acme/b:installed:50]"
	if j := fmt.Sprint(ev.jobs()); j != want || res.Purged != 0 {
		t.Errorf("reinstall jobs %s purged %d, want %s and 0", j, res.Purged, want)
	}
}

// TestKnownInstallationWithoutInstalledRepos: Spec 4.2.4. An installation
// that Plumbline knows is not new when all its repositories are removed:
// a new repository gets repositories-added (60) from a webhook sync and
// repositories-added-sync (60) from a periodic sync, not installed (50).
func TestKnownInstallationWithoutInstalledRepos(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	s := ev.syncer(cfg)
	for _, list := range [][]platform.Repository{{repo(1, "acme/a")}, nil} {
		ev.disc.set(10, "acme", false, list...)
		if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
			t.Fatal(err)
		}
	}
	ev.e.Exec(`DELETE FROM plumbline.job`)

	// Spec 4.5.4 row 7: installation_repositories added gives a scoped
	// webhook sync.
	ev.disc.set(10, "acme", false, repo(2, "acme/x"))
	if _, err := s.Sync(ctx, ev.fence, Request{Installations: []int64{10}, FromWebhook: true}); err != nil {
		t.Fatal(err)
	}
	if j := fmt.Sprint(ev.jobs()); j != "map[acme/x:repositories-added:60]" {
		t.Errorf("webhook sync: %s, want acme/x:repositories-added:60", j)
	}
	ev.e.Exec(`DELETE FROM plumbline.job`)

	ev.disc.set(10, "acme", false) // acme/x leaves the selection
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.disc.set(10, "acme", false, repo(3, "acme/y"))
	fire := time.Now().UTC().Truncate(time.Minute)
	if _, err := s.Sync(ctx, ev.fence, Request{FireAt: &fire}); err != nil {
		t.Fatal(err)
	}
	if j := fmt.Sprint(ev.jobs()); j != "map[acme/y:repositories-added-sync:60]" {
		t.Errorf("periodic sync: %s, want acme/y:repositories-added-sync:60", j)
	}
}

// TestReinstallInBatchChild: Spec 4.2.4 and Spec 4.2.5. In the mode batch
// the parent writes the org row of a reinstall (step 2), and the child does
// steps 4 to 8 later; the installation is still new to Plumbline in the
// child, as in the mode bulk, so each new repository gets installed (50).
// This holds whether or not a sync saw the removal of the old installation.
func TestReinstallInBatchChild(t *testing.T) {
	for _, c := range []struct {
		name    string
		removed bool
		want    string
	}{
		{"after the removal", true, "map[acme/a:installed:50 acme/b:installed:50]"},
		// acme/a keeps its installed row, so it is not a new repository.
		{"without a sync between", false, "map[acme/b:installed:50]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ev := newEnv(t)
			cfg := baseConfig()
			ev.disc.set(10, "acme", false, repo(1, "acme/a"))
			s := ev.syncer(cfg)
			if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
				t.Fatal(err)
			}
			ev.disc.drop(10)
			if c.removed {
				if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
					t.Fatal(err)
				}
			}
			ev.e.Exec(`DELETE FROM plumbline.job`)

			cfg.Sync.Mode = "batch"
			cfg.Sync.BatchSize = 1
			s = ev.syncer(cfg)
			ev.disc.set(30, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))
			ev.disc.setAccount(30, 1000)
			fire := time.Now().UTC().Truncate(time.Minute)
			if res, err := s.Sync(ctx, ev.fence, Request{FireAt: &fire}); err != nil || res.Children != 1 {
				t.Fatalf("batch parent: %+v %v", res, err)
			}
			if err := s.Handle(ctx, tasks.Run{Task: ev.task(tasks.AppSyncBatchKey([]int64{30})), Fence: &ev.fence}); err != nil {
				t.Fatal(err)
			}
			if j := fmt.Sprint(ev.jobs()); j != c.want {
				t.Errorf("batch child of a reinstall: %s, want %s", j, c.want)
			}
		})
	}
}

// TestBatchChildKeepsWebhookSync: Spec 4.10.2 ("a periodic sync never
// absorbs a webhook sync, and the webhook sync keeps fromWebhook: true").
// A pending batch child of one installation and the webhook sync of that
// installation are two tasks; the webhook task has fromWebhook true.
func TestBatchChildKeepsWebhookSync(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	cfg.Sync.Mode = "batch"
	cfg.Sync.BatchSize = 1
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	fire := time.Now().UTC().Truncate(time.Minute)
	if res, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{FireAt: &fire}); err != nil || res.Children != 1 {
		t.Fatalf("batch parent: %+v %v", res, err)
	}
	if err := ev.fencer.WithFence(ctx, ev.fence, func(tx pgx.Tx) error {
		_, _, err := ev.tq.Add(ctx, tx, tasks.WebhookAppSync(10, nil))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.task WHERE action = 'app-sync' AND state = 'pending'`); n != 2 {
		t.Errorf("%d pending app-sync tasks, want the batch child and the webhook sync", n)
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.task
 WHERE action = 'app-sync' AND state = 'pending' AND (payload->>'fromWebhook')::boolean`); n != 1 {
		t.Errorf("%d pending app-sync tasks with fromWebhook true, want 1", n)
	}
}

// TestFilterChange: Spec 4.3.1 and Spec 4.3.2. App Sync applies a changed
// filter at the next run: a repository that the filter excludes, or that
// a rule sets to enabled: false, keeps its row (state installed) with
// enabled = false and the disabled_reason filter or rule; its pending job
// moves to the history with outcome purged by system:app-sync.
func TestFilterChange(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/c"))
	if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if n := len(ev.jobs()); n != 3 {
		t.Fatalf("precondition: %d pending jobs, want 3", n)
	}
	cfg.Sync.AutodiscoverFilter = []string{"acme/a", "acme/c"}
	cfg.RepositoryRules = []config.RepositoryRule{{Match: []string{"acme/c"}, Enabled: boolp(false)}}
	res, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Purged != 2 {
		t.Errorf("purged %d, want 2", res.Purged)
	}
	for name, wantReason := range map[string]string{"acme/b": "filter", "acme/c": "rule"} {
		var (
			enabled        bool
			reason, state  string
			removedAt      *time.Time
			outcome, reqBy string
		)
		ev.e.Scan(`SELECT enabled, coalesce(disabled_reason, ''), state, removed_at FROM plumbline.repo WHERE full_name = $1`,
			[]any{name}, &enabled, &reason, &state, &removedAt)
		if enabled || reason != wantReason || state != "installed" || removedAt != nil {
			t.Errorf("%s: enabled %v reason %q state %s removed_at %v, want false %q installed nil",
				name, enabled, reason, state, removedAt, wantReason)
		}
		ev.e.Scan(`SELECT outcome, requested_by FROM plumbline.job_history WHERE repo_id = $1`, []any{ev.repoID(name)}, &outcome, &reqBy)
		if outcome != "purged" || reqBy != "system:app-sync" {
			t.Errorf("history of %s: %s %s, want purged system:app-sync", name, outcome, reqBy)
		}
		if c := ev.e.Int(`SELECT count(*) FROM plumbline.job WHERE repo_id = $1`, ev.repoID(name)); c != 0 {
			t.Errorf("%s keeps %d job rows", name, c)
		}
	}
	if j := fmt.Sprint(ev.jobs()); j != "map[acme/a:installed:50]" {
		t.Errorf("jobs %s, want acme/a keeps its pending job", j)
	}
}

// batchProbe records, for each fenced transaction, the number of enqueues
// in it, and counts the enqueues whose context has no call timeout.
type batchProbe struct {
	inner      leader.Fencer
	cur        int
	perTx      []int
	noDeadline int
}

func (p *batchProbe) WithFence(ctx context.Context, f leader.Fence, fn func(pgx.Tx) error) error {
	return p.inner.WithFence(ctx, f, func(tx pgx.Tx) error {
		p.cur = 0
		err := fn(tx)
		if p.cur > 0 {
			p.perTx = append(p.perTx, p.cur)
		}
		return err
	})
}

// probeQueue is *queue.PG (with its PurgeOrg) that counts the enqueues.
type probeQueue struct {
	*queue.PG
	p *batchProbe
}

func (q probeQueue) Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error) {
	q.p.cur++
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > queue.EnqueueTimeout {
		q.p.noDeadline++
	}
	return q.PG.Enqueue(ctx, tx, r)
}

func (ev *env) probedSyncer(cfg *config.Config, p *batchProbe) *Syncer {
	ev.t.Helper()
	p.inner = ev.fencer
	s, err := New(Options{Config: cfg, Discoverer: ev.disc, Fencer: p, Queue: probeQueue{ev.q, p},
		Tasks: ev.tq, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		ev.t.Fatal(err)
	}
	return s
}

// TestEnqueueAllBatches: Spec 3.4.3 ("a fenced transaction must be short")
// with Spec 4.2.7 and Spec 4.4.5 step 3 (one transaction for each group of
// 500 repositories). The start-up enqueue of sync.enqueueOnStartup enabled
// and the unsuspend of Spec 4.3.4 enqueue in fenced transactions of at most
// scheduler.BatchSize repositories, each under the call timeout of
// Spec 3.3.12.
func TestEnqueueAllBatches(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	const n = 2*scheduler.BatchSize + 101
	var list []platform.Repository
	for i := 1; i <= n; i++ {
		list = append(list, repo(int64(i), fmt.Sprintf("acme/r%04d", i)))
	}
	ev.disc.pageSize = 100
	ev.disc.set(10, "acme", false, list...)
	if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.e.Exec(`DELETE FROM plumbline.job`)
	wantTx := fmt.Sprint([]int{scheduler.BatchSize, scheduler.BatchSize, 101})

	cfg.Sync.OnStartup = false
	cfg.Sync.EnqueueOnStartup = "enabled"
	p := &batchProbe{}
	if err := ev.probedSyncer(cfg, p).Startup(ctx, ev.fence, leader.Term{Startup: true}); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(p.perTx); got != wantTx || p.noDeadline != 0 {
		t.Errorf("start-up enqueue: enqueues per transaction %s, want %s; %d without a call timeout", got, wantTx, p.noDeadline)
	}
	if c := ev.e.Int(`SELECT count(*) FROM plumbline.job WHERE reason = 'schedule-all' AND state = 'pending'`); c != n {
		t.Errorf("start-up enqueue: %d schedule-all entries, want %d", c, n)
	}

	ev.disc.set(10, "acme", true, list...)
	if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.disc.set(10, "acme", false, list...)
	p = &batchProbe{}
	res, err := ev.probedSyncer(cfg, p).Sync(ctx, ev.fence, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(p.perTx); got != wantTx || p.noDeadline != 0 || res.Enqueued != n {
		t.Errorf("unsuspend: enqueues per transaction %s, want %s; %d without a call timeout; enqueued %d",
			got, wantTx, p.noDeadline, res.Enqueued)
	}
	var suspended bool
	ev.e.Scan(`SELECT suspended FROM plumbline.org WHERE name = 'acme'`, nil, &suspended)
	if c := ev.e.Int(`SELECT count(*) FROM plumbline.job WHERE reason = 'unsuspend' AND state = 'pending'`); c != n || suspended {
		t.Errorf("unsuspend: %d unsuspend entries (want %d), suspended %v", c, n, suspended)
	}
}

// task reads the pending task with the dedup key.
func (ev *env) task(key string) *queue.Task {
	ev.t.Helper()
	tk := &queue.Task{}
	var typ, action string
	var payload []byte
	ev.e.Scan(`SELECT id::text, dedup_key, reason, type, action, payload FROM plumbline.task WHERE dedup_key = $1 AND state = 'pending'`,
		[]any{key}, &tk.ID, &tk.DedupKey, &tk.Reason, &typ, &action, &payload)
	tk.Type, tk.Action, tk.Payload = model.TaskType(typ), model.TaskAction(action), payload
	return tk
}
