package dispatch

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// pendingEntry inserts a due pending entry of repo (as the superuser).
func pendingEntry(e *queuetest.Env, repo int64, notBefore time.Duration) {
	e.T.Helper()
	e.Exec(`INSERT INTO plumbline.job (id, repo_id, reason, priority, not_before)
VALUES ($1, $2, 'api-request', 50, now() + make_interval(secs => $3))`, uuid.New(), repo, notBefore.Seconds())
}

// snapshotAged stores a snapshot of org that is age old.
func snapshotAged(e *queuetest.Env, org int64, age time.Duration) {
	e.T.Helper()
	e.Exec(`INSERT INTO plumbline.rate_limit_snapshot (org_id, installation_id, snapshot, updated_at)
SELECT id, installation_id, '{}', now() - make_interval(secs => $2) FROM plumbline.org WHERE id = $1`, org, age.Seconds())
}

// TestStaleOrgs is IT-14 "the stale read" on the dispatcher side (FR-GOV-003,
// Spec 6.7 "At dispatch"): the organizations with a due pending entry whose
// snapshot is absent or older than staleAfter, the oldest first, at most
// MaxStaleOrgs, read as plumbline_controller.
func TestStaleOrgs(t *testing.T) {
	e := queuetest.New(t)
	ctrl := e.Pool("plumbline_controller")
	ctx := context.Background()
	org := func(name string, due bool) int64 {
		id := e.Org("t1", name)
		r := e.Repo(id, name+"/r")
		if due {
			pendingEntry(e, r, -time.Second)
		}
		return id
	}
	absent := org("absent", true)
	old := org("old", true)
	snapshotAged(e, old, 11*time.Minute)
	older := org("older", true)
	snapshotAged(e, older, 30*time.Minute)
	fresh := org("fresh", true)
	snapshotAged(e, fresh, 9*time.Minute)
	reinstalled := org("reinstalled", true)
	snapshotAged(e, reinstalled, time.Minute)
	e.Exec(`UPDATE plumbline.org SET installation_id = installation_id + 1 WHERE id = $1`, reinstalled)
	org("idle", false)
	notDue := org("notdue", false)
	pendingEntry(e, e.Repo(notDue, "notdue/later"), time.Hour)
	suspended := org("suspended", true)
	e.Exec(`UPDATE plumbline.org SET suspended = true WHERE id = $1`, suspended)
	disabledRepo := org("disabledrepo", true)
	e.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'rule' WHERE org_id = $1`, disabledRepo)

	got, err := PGState{Pool: ctrl, StaleAfter: 10 * time.Minute}.StaleOrgs(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	// NULLS FIRST: the absent and the reinstalled snapshot first, by ID.
	want := []int64{absent, reinstalled, older, old}
	if !slices.Equal(got, want) {
		t.Errorf("StaleOrgs = %v, want %v (absent %d, reinstalled %d, older %d, old %d; not fresh %d)", got, want, absent, reinstalled, older, old, fresh)
	}

	var many []int64
	for i := range MaxStaleOrgs + 2 {
		many = append(many, org("many"+string(rune('a'+i)), true))
	}
	if got, err = (PGState{Pool: ctrl, StaleAfter: 10 * time.Minute}).StaleOrgs(ctx, nil); err != nil || len(got) != MaxStaleOrgs {
		t.Errorf("StaleOrgs = %d orgs, %v; want %d", len(got), err, MaxStaleOrgs)
	}

	// Spec 6.7 "At dispatch" with "After a failed call": the organizations
	// whose call waits after a failed call send no call, so they are left
	// out before the limit of MaxStaleOrgs. Here the 10 first organizations
	// of the order (absent and reinstalled first, then the absent "many"
	// ones by ID) wait; the next ones still get their read.
	all := append([]int64{absent, reinstalled}, many...)
	all = append(all, older, old)
	waiting := all[:MaxStaleOrgs]
	got, err = PGState{Pool: ctrl, StaleAfter: 10 * time.Minute}.StaleOrgs(ctx, waiting)
	if err != nil {
		t.Fatal(err)
	}
	if want := all[MaxStaleOrgs:]; !slices.Equal(got, want) {
		t.Errorf("StaleOrgs without the waiting organizations = %v, want %v", got, want)
	}
}

// TestContentWindows is IT-14 "the content counter" (FR-GOV-007, Spec 6.7
// "Content-creation counter"): the sums of content_created of the jobs that
// ended in 60 s and in 3600 s, read as plumbline_controller; the gate
// content-limit holds an organization at 64 in 60 s or 400 in 3600 s (80 %
// of 80 and 500) and ends without an action when old jobs leave the window.
func TestContentWindows(t *testing.T) {
	cases := []struct {
		name string
		jobs []struct {
			ago     time.Duration
			content int
		}
		held bool
	}{
		{"64 in 60 s", []struct {
			ago     time.Duration
			content int
		}{{10 * time.Second, 64}}, true},
		{"63 in 60 s", []struct {
			ago     time.Duration
			content int
		}{{10 * time.Second, 63}}, false},
		{"64 that left the 60 s window", []struct {
			ago     time.Duration
			content int
		}{{61 * time.Second, 64}}, false},
		{"400 in 3600 s", []struct {
			ago     time.Duration
			content int
		}{{10 * time.Minute, 200}, {50 * time.Minute, 200}}, true},
		{"399 in 3600 s", []struct {
			ago     time.Duration
			content int
		}{{10 * time.Minute, 200}, {50 * time.Minute, 199}}, false},
		{"400 that left the 3600 s window", []struct {
			ago     time.Duration
			content int
		}{{10 * time.Minute, 200}, {61 * time.Minute, 200}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := queuetest.New(t)
			ctrl := e.Pool("plumbline_controller")
			org := e.Org("t1", "org1")
			r := e.Repo(org, "org1/a")
			for _, j := range tc.jobs {
				endedJob(e, r, j.ago, j.content)
			}
			st, err := PGState{Pool: ctrl}.Read(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			h := newHarness(t, nil)
			held := h.d.contentHolds(st.Content)
			if got := slices.Contains(held, org); got != tc.held {
				t.Errorf("held = %v (content %+v), want %v", got, st.Content, tc.held)
			}
		})
	}
}

// holdingGovernor writes a hold for each organization it refreshes, as the
// governor does for a low snapshot (Spec 6.7).
type holdingGovernor struct {
	e     *queuetest.Env
	calls int
}

func (g *holdingGovernor) Waiting() []int64 { return nil }

func (g *holdingGovernor) RefreshStale(_ context.Context, orgs []int64) {
	g.calls++
	for _, o := range orgs {
		g.e.Exec(`UPDATE plumbline.org SET rate_hold_until = now() + interval '1 hour' WHERE id = $1`, o)
	}
}

// TestRefreshBeforeClaimPostgres is IT-14 with the queue of PostgreSQL
// (FR-GOV-003, FR-GOV-004, Spec 6.7): the dispatcher refreshes the stale
// organization before its claim, so a hold that the refresh writes holds
// the entry in the same pass (the claim skips held organizations); the
// organization with a fresh snapshot is not read and its entry starts.
func TestRefreshBeforeClaimPostgres(t *testing.T) {
	e := queuetest.New(t)
	ctrl := e.Pool("plumbline_controller")
	fence := e.Lease(ctrl, leader.LeaseController)
	q := queue.New(ctrl, leader.PoolFencer{Pool: ctrl})
	ctx := context.Background()
	stale := e.Org("t1", "org1")
	fresh := e.Org("t1", "org2")
	snapshotAged(e, fresh, time.Minute)
	staleRepo, freshRepo := e.Repo(stale, "org1/a"), e.Repo(fresh, "org2/b")
	for _, r := range []int64{staleRepo, freshRepo} {
		if _, err := q.Enqueue(ctx, nil, queue.EnqueueRequest{RepoID: r, Reason: string(model.ReasonAPIRequest), Priority: 50}); err != nil {
			t.Fatal(err)
		}
	}
	e.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state) VALUES ('default', 'abc', 'passed')`)
	cfg := testConfig()
	cfg.Tenants[0].Orgs = []string{"org1", "org2"}
	bigTenant(cfg)
	gov := &holdingGovernor{e: e}
	starts := okStarter{jobs: make(chan *queue.Claimed, 10)}
	state := PGState{Pool: ctrl, StaleAfter: 10 * time.Minute}
	d, err := New(Options{
		Config: cfg, Queue: q, State: state, StaleOrgs: state, Governor: gov, Starter: starts,
		Images: fakeImages{"default": true}, Checksums: fakeChecksums{"default": "abc"},
		Cluster: &fakeCluster{ready: 3, schedulable: 3}, Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.pass(ctx, fence); err != nil {
		t.Fatal(err)
	}
	if gov.calls != 1 {
		t.Fatalf("RefreshStale calls %d, want 1", gov.calls)
	}
	close(starts.jobs)
	var claimed []int64
	for j := range starts.jobs {
		claimed = append(claimed, j.RepoID)
	}
	if !slices.Equal(claimed, []int64{freshRepo}) {
		t.Errorf("claimed repositories %v, want only %d (the stale org %d is held by the refresh)", claimed, freshRepo, stale)
	}
}
