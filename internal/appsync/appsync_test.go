package appsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

var ctx = context.Background()

func boolp(b bool) *bool { return &b }

// TestOnBot (Spec 4.1.2 step 3, Spec 5.16.2, D-5): App Sync calls OnBot
// once, after it stored a new bot identity in the platform row; a later sync
// with the identity already stored does not call it.
func TestOnBot(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/app"))
	var got []platform.Bot
	s, err := New(Options{Config: cfg, Discoverer: ev.disc, Fencer: ev.fencer, Queue: ev.q, Tasks: ev.tq,
		Log: slog.New(slog.DiscardHandler), OnBot: func(b platform.Bot) { got = append(got, b) }})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 1 || got[0].UserID != 4242 || got[0].Login != "plumbline[bot]" {
		t.Errorf("OnBot calls %+v, want one call with the bot 4242 plumbline[bot]", got)
	}
}

// TestNewInstallation: Spec 4.2.2 steps 1, 2, 6 and 7 for a new
// installation (IT-02): the org row gets the tenant that names the account;
// each repository is upserted by its platform ID with repo.private (ADR-034);
// the repository filter, the repository rules, archived and fork rules of
// Spec 4.3 set enabled; each new, enabled repository gets a job with
// reason installed (Spec 4.2.4) and not_before = now + random(0, spread);
// an installation without a tenant gets no row and counts in
// plumbline_appsync_unassigned_installations (ADR-026); the bot identity is
// written after the first installation (Spec 4.1.2).
func TestNewInstallation(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	cfg.Sync.AutodiscoverFilter = []string{"acme/*", "!acme/excluded"}
	cfg.RepositoryRules = []config.RepositoryRule{
		{Match: []string{"acme/ruled-off"}, Enabled: boolp(false)},
		{Match: []string{"acme/app"}, PriorityOffset: new(5)},
	}
	app := repo(1, "acme/app")
	public := repo(2, "acme/public")
	public.Private = false
	fork := repo(3, "acme/fork")
	fork.Fork = true
	archived := repo(4, "acme/archived")
	archived.Archived = true
	disabled := repo(5, "acme/platform-off")
	disabled.Disabled = true
	ev.disc.set(10, "acme", false, app, public, fork, archived, disabled, repo(6, "acme/excluded"), repo(7, "acme/ruled-off"),
		repo(8, "acme/.."))
	ev.disc.set(11, "stranger", false, repo(20, "stranger/repo"))

	res, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if res.NewOrgs != 1 || len(res.Unassigned) != 1 || res.Unassigned[0] != "stranger" {
		t.Fatalf("result %+v", res)
	}
	if g := gauge(t, ev.m.AppSyncUnassigned.WithLabelValues()); g != 1 {
		t.Errorf("plumbline_appsync_unassigned_installations = %v, want 1", g)
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.org WHERE name = 'stranger'`); n != 0 {
		t.Error("an installation without a tenant must get no org row (ADR-026)")
	}
	if ev.disc.listCalls[11] != 0 {
		t.Error("no repository list for an installation without a tenant")
	}
	var tenant, key, sel string // key: the account ID (Spec 3.2.4)
	var inst int64
	var installedAt *time.Time
	ev.e.Scan(`SELECT tenant_id, platform_key, installation_id, repository_selection, installed_at FROM plumbline.org WHERE name = 'acme'`,
		nil, &tenant, &key, &inst, &sel, &installedAt)
	if tenant != "t1" || key != "1000" || inst != 10 || sel != "selected" || installedAt == nil {
		t.Errorf("org row: %s %s %d %s %v", tenant, key, inst, sel, installedAt)
	}
	want := map[string]struct {
		enabled bool
		reason  string
		private bool
		fork    bool
	}{
		"acme/app":          {true, "", true, false},
		"acme/public":       {true, "", false, false},
		"acme/fork":         {true, "", true, true}, // Spec 4.3.3: forks are not filtered
		"acme/archived":     {false, "archived", true, false},
		"acme/platform-off": {false, "platform-disabled", true, false},
		"acme/excluded":     {false, "filter", true, false},
		"acme/ruled-off":    {false, "rule", true, false},
	}
	rows, err := ev.e.Admin.Query(ctx, `SELECT full_name, enabled, coalesce(disabled_reason, ''), private, is_fork, state, platform_key
  FROM plumbline.repo`)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for rows.Next() {
		var name, reason, state, pk string
		var enabled, private, isFork bool
		if err := rows.Scan(&name, &enabled, &reason, &private, &isFork, &state, &pk); err != nil {
			t.Fatal(err)
		}
		n++
		w, ok := want[name]
		if !ok || w.enabled != enabled || w.reason != reason || w.private != private || w.fork != isFork || state != "installed" {
			t.Errorf("repo %s: enabled %v reason %q private %v fork %v state %s", name, enabled, reason, private, isFork, state)
		}
	}
	rows.Close()
	if n != len(want) {
		t.Errorf("%d repo rows, want %d (the bad name acme/.. is skipped)", n, len(want))
	}
	jobs := ev.jobs()
	wantJobs := map[string]string{"acme/app": "installed:55", "acme/public": "installed:50", "acme/fork": "installed:50"}
	if fmt.Sprint(jobs) != fmt.Sprint(wantJobs) {
		t.Errorf("jobs %v, want %v", jobs, wantJobs)
	}
	var wait float64
	ev.e.Scan(`SELECT extract(epoch FROM max(not_before) - now()) FROM plumbline.job`, nil, &wait)
	if wait < 250 || wait > 305 {
		t.Errorf("not_before - now = %.0f s, want the spread (jitter 5 min)", wait)
	}
	var botID int64
	var botLogin string
	ev.e.Scan(`SELECT bot_user_id, bot_login FROM plumbline.platform`, nil, &botID, &botLogin)
	if botID != 4242 || botLogin != "plumbline[bot]" {
		t.Errorf("bot identity %d %s", botID, botLogin)
	}
	var enabled bool
	ev.e.Scan(`SELECT enabled FROM plumbline.org WHERE name = 'acme'`, nil, &enabled)
	if !enabled {
		t.Error("org.enabled must be true while one repository is enabled")
	}

	// A second sync changes nothing and enqueues nothing new.
	ev.e.Exec(`DELETE FROM plumbline.job`)
	res, err = ev.syncer(cfg).Sync(ctx, ev.fence, Request{})
	if err != nil || res.NewRepos != 0 || res.Enqueued != 0 || len(ev.jobs()) != 0 {
		t.Errorf("second sync: %+v %v %v", res, err, ev.jobs())
	}
	if ev.disc.botCalls != 1 {
		t.Errorf("bot lookups: %d, want 1", ev.disc.botCalls)
	}

	// When a later configuration names the account, the next sync treats
	// the installation as new (ADR-026).
	cfg.Tenants = append(cfg.Tenants, config.Tenant{ID: "t2", Orgs: []string{"stranger"}})
	cfg.Sync.AutodiscoverFilter = nil
	if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if j := ev.jobs()["stranger/repo"]; j != "installed:50" {
		t.Errorf("stranger/repo job %q, want installed:50", j)
	}
	if g := gauge(t, ev.m.AppSyncUnassigned.WithLabelValues()); g != 0 {
		t.Errorf("gauge after the tenant change: %v", g)
	}
}

// TestDiscoveryReasons: Spec 4.2.4: a periodic sync that finds a new
// repository in a known installation gives repositories-added-sync and
// writes last_scheduling of app-sync (step 9); a sync from a webhook gives
// repositories-added, also for a rename (same platform ID, new name) and an
// unarchive; the upsert key keeps the repository ID across a rename.
func TestDiscoveryReasons(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	arch := repo(2, "acme/old")
	arch.Archived = true
	ev.disc.set(10, "acme", false, repo(1, "acme/app"), arch)
	s := ev.syncer(cfg)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.e.Exec(`DELETE FROM plumbline.job`)
	appID := ev.repoID("acme/app")

	ev.disc.set(10, "acme", false, repo(1, "acme/app"), arch, repo(3, "acme/new1"))
	fire := time.Now().UTC().Truncate(time.Minute)
	if _, err := s.Sync(ctx, ev.fence, Request{FireAt: &fire}); err != nil {
		t.Fatal(err)
	}
	if j := ev.jobs(); fmt.Sprint(j) != "map[acme/new1:repositories-added-sync:60]" {
		t.Errorf("periodic sync jobs %v", j)
	}
	var last time.Time
	ev.e.Scan(`SELECT last_scheduling FROM plumbline.scheduler_state WHERE name = 'app-sync'`, nil, &last)
	if !last.Equal(fire) {
		t.Errorf("last_scheduling %s, want %s", last, fire)
	}
	ev.e.Exec(`DELETE FROM plumbline.job`)

	unarch := repo(2, "acme/old")
	ev.disc.set(10, "acme", false, repo(1, "acme/app-renamed"), unarch, repo(3, "acme/new1"), repo(4, "acme/new2"))
	if _, err := s.Sync(ctx, ev.fence, Request{Installations: []int64{10}, FromWebhook: true}); err != nil {
		t.Fatal(err)
	}
	want := "map[acme/app-renamed:repositories-added:60 acme/new2:repositories-added:60 acme/old:repositories-added:60]"
	if j := ev.jobs(); fmt.Sprint(j) != want {
		t.Errorf("webhook sync jobs %v, want %s", j, want)
	}
	if id := ev.repoID("acme/app-renamed"); id != appID {
		t.Errorf("rename changed the repository ID: %d, want %d", id, appID)
	}
}

// TestRemoval: Spec 4.3.5 and Spec 4.3.4 (system stop, ADR-026): a
// repository that is not in the list gets state removed, removed_at and
// enabled false; its pending entry moves to the history with outcome
// purged; its active job gets a job_cancel row with the reason removed by
// system:app-sync. A failed page never removes a repository (data-safety
// rule of Spec 4.2.2). An installation that is not in the list gets
// org.removed_at, and each of its repositories the removal effect.
func TestRemoval(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/c"), repo(4, "acme/d"))
	ev.disc.set(11, "beta", false, repo(10, "beta/x"))
	s := ev.syncer(cfg)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.e.Exec(`DELETE FROM plumbline.job WHERE repo_id <> $1`, ev.repoID("acme/b"))
	activeC := ev.active("acme/c")
	activeX := ev.active("beta/x")

	// A failed second page: nothing is removed and the sync fails.
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(4, "acme/d"), repo(5, "acme/e"))
	ev.disc.failPage[10] = 2
	if _, err := s.Sync(ctx, ev.fence, Request{}); err == nil {
		t.Fatal("a failed page must fail the sync")
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.repo WHERE state = 'removed'`); n != 0 {
		t.Fatalf("a failed list removed %d repositories", n)
	}

	delete(ev.disc.failPage, 10)
	res, err := s.Sync(ctx, ev.fence, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if res.RemovedRepos != 2 || res.Purged != 1 || res.Cancels != 1 {
		t.Errorf("result %+v", res)
	}
	var state, reason string
	var enabled bool
	var removedAt *time.Time
	ev.e.Scan(`SELECT state, enabled, disabled_reason, removed_at FROM plumbline.repo WHERE full_name = 'acme/b'`, nil,
		&state, &enabled, &reason, &removedAt)
	if state != "removed" || enabled || removedAt == nil {
		t.Errorf("acme/b: %s %v %s %v", state, enabled, reason, removedAt)
	}
	var outcome, by string
	ev.e.Scan(`SELECT outcome, requested_by FROM plumbline.job_history WHERE repo_id = $1`, []any{ev.repoID("acme/b")}, &outcome, &by)
	if outcome != "purged" || by != "system:app-sync" {
		t.Errorf("history of acme/b: %s %s", outcome, by)
	}
	ev.e.Scan(`SELECT reason, requested_by FROM plumbline.job_cancel WHERE job_id = $1::uuid`, []any{activeC}, &reason, &by)
	if reason != "removed" || by != "system:app-sync" {
		t.Errorf("cancel of acme/c: %s %s", reason, by)
	}

	// The installation beta leaves the list.
	ev.disc.drop(11)
	res, err = s.Sync(ctx, ev.fence, Request{})
	if err != nil {
		t.Fatal(err)
	}
	if res.RemovedOrgs != 1 {
		t.Errorf("result %+v", res)
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.org WHERE name = 'beta' AND removed_at IS NOT NULL`); n != 1 {
		t.Error("org beta must have removed_at")
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.repo WHERE full_name = 'beta/x' AND state = 'removed'`); n != 1 {
		t.Error("beta/x must be removed")
	}
	ev.e.Scan(`SELECT reason FROM plumbline.job_cancel WHERE job_id = $1::uuid`, []any{activeX}, &reason)
	if reason != "removed" {
		t.Errorf("cancel of beta/x: %s", reason)
	}

	// A failed installation list removes nothing (step 1).
	ev.disc.failList = errors.New("down")
	ev.disc.drop(10)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err == nil {
		t.Fatal("a failed installation list must fail the sync")
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.org WHERE name = 'acme' AND removed_at IS NULL`); n != 1 {
		t.Error("a failed installation list removed acme")
	}
}

// TestSuspend: Spec 4.3.4 and steps 4 and 5 of Spec 4.2.2 (EE-023, U-11): a
// suspended installation sets org.suspended, moves the pending entries to
// the history with outcome purged, gets a job_cancel row with the reason
// suspend for each active job, and mints no token (no repository list).
// The unsuspend clears the flag and enqueues each enabled repository with
// the reason unsuspend.
func TestSuspend(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	arch := repo(3, "acme/arch")
	arch.Archived = true
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"), arch)
	s := ev.syncer(cfg)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.e.Exec(`DELETE FROM plumbline.job WHERE repo_id = $1`, ev.repoID("acme/b"))
	active := ev.active("acme/b")
	calls := ev.disc.listCalls[10]

	ev.disc.set(10, "acme", true, repo(1, "acme/a"), repo(2, "acme/b"), arch)
	res, err := s.Sync(ctx, ev.fence, Request{})
	if err != nil {
		t.Fatal(err)
	}
	var suspended bool
	ev.e.Scan(`SELECT suspended FROM plumbline.org WHERE name = 'acme'`, nil, &suspended)
	if !suspended || res.Purged != 1 || res.Cancels != 1 || ev.disc.listCalls[10] != calls {
		t.Errorf("suspend: %v %+v list calls %d", suspended, res, ev.disc.listCalls[10]-calls)
	}
	var reason string
	ev.e.Scan(`SELECT reason FROM plumbline.job_cancel WHERE job_id = $1::uuid`, []any{active}, &reason)
	if reason != "suspend" {
		t.Errorf("cancel reason %q", reason)
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.job WHERE state = 'pending'`); n != 0 {
		t.Errorf("pending entries of a suspended org: %d", n)
	}

	ev.e.Exec(`DELETE FROM plumbline.job`)
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"), arch)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.e.Scan(`SELECT suspended FROM plumbline.org WHERE name = 'acme'`, nil, &suspended)
	want := "map[acme/a:unsuspend:50 acme/b:unsuspend:50]"
	if suspended || fmt.Sprint(ev.jobs()) != want {
		t.Errorf("unsuspend: %v %v, want %s", suspended, ev.jobs(), want)
	}
}

func delivery(id int64, guid string, at time.Time, status string) github.HookDelivery {
	return github.HookDelivery{ID: id, GUID: guid, DeliveredAt: at, Status: status}
}

// TestRedelivery: Spec 4.2.6 (IT-08): after step 9 of a periodic sync, the
// failed deliveries of the list are redelivered: the oldest GUID first,
// each GUID one time with the numeric id of its newest delivery; a GUID
// with an OK delivery or a webhook_inbox row is complete; the list stops
// at platform.redelivery_after, or at 3 days without a value; at most 100
// redeliveries; the delivered_at of the last examined GUID is written.
func TestRedelivery(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	now := time.Now().UTC().Truncate(time.Second)
	ev.redel.deliveries = []github.HookDelivery{ // newest first
		delivery(9, "A", now.Add(-1*time.Minute), "Invalid HTTP Response: 503"),
		delivery(8, "B", now.Add(-2*time.Minute), "OK"),
		delivery(7, "C", now.Add(-3*time.Minute), "timed out"),
		delivery(6, "B", now.Add(-4*time.Minute), "Invalid HTTP Response: 500"),
		delivery(5, "D", now.Add(-5*time.Minute), "timed out"),
		delivery(4, "A", now.Add(-6*time.Minute), "timed out"),
		delivery(3, "E", now.Add(-4*24*time.Hour), "timed out"), // older than 3 days
	}
	ev.e.Exec(`INSERT INTO plumbline.webhook_inbox (delivery_id, event, body) VALUES ('C', 'push', '\x7b7d')`)
	s := ev.syncer(cfg)
	fire := now
	res, err := s.Sync(ctx, ev.fence, Request{FireAt: &fire})
	if err != nil {
		t.Fatal(err)
	}
	// A (oldest delivery -6 min) before D (-5 min); B and C are complete; E is too old.
	if fmt.Sprint(ev.redel.redelivered) != "[9 5]" || res.Redelivered != 2 {
		t.Errorf("redelivered ids %v, want [9 5] (A with its newest id, then D)", ev.redel.redelivered)
	}
	var after time.Time
	ev.e.Scan(`SELECT redelivery_after FROM plumbline.platform`, nil, &after)
	// The order of step 4 is A (-6 min), D (-5 min), B (-4 min), C (-3 min).
	if !after.Equal(now.Add(-3 * time.Minute)) {
		t.Errorf("redelivery_after %s, want the oldest delivered_at of the last examined GUID C (%s)", after, now.Add(-3*time.Minute))
	}

	// A non-periodic sync does not redeliver; a scoped one neither.
	ev.redel.redelivered = nil
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil || len(ev.redel.redelivered) != 0 {
		t.Errorf("non-periodic sync redelivered %v", ev.redel.redelivered)
	}

	// The next periodic sync lists only the deliveries after
	// redelivery_after: B (-2 min, OK), A (-1 min, its redelivery failed
	// again) and 120 new GUIDs; it stops after 100 redeliveries.
	var list []github.HookDelivery
	for i := 120; i >= 1; i-- {
		list = append(list, delivery(int64(1000+i), fmt.Sprintf("G%03d", i), now.Add(time.Duration(i)*time.Second), "timed out"))
	}
	list = append(list, ev.redel.deliveries...)
	ev.redel.deliveries = list
	if _, err := s.Sync(ctx, ev.fence, Request{FireAt: &fire}); err != nil {
		t.Fatal(err)
	}
	if r := ev.redel.redelivered; len(r) != MaxRedeliveries || r[0] != 9 || r[1] != 1001 || r[99] != 1099 {
		t.Errorf("%d redeliveries: %v", len(r), r)
	}
	ev.e.Scan(`SELECT redelivery_after FROM plumbline.platform`, nil, &after)
	if !after.Equal(now.Add(99 * time.Second)) {
		t.Errorf("redelivery_after %s, want the last examined GUID G099", after)
	}
	cfg.Sync.RedeliverFailed = false
	ev.redel.redelivered = nil
	if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{FireAt: &fire}); err != nil || len(ev.redel.redelivered) != 0 {
		t.Errorf("sync.redeliverFailed false redelivered %v", ev.redel.redelivered)
	}
}

// TestStartup: Spec 4.2.7 and Spec 3.4.6: the start-up tasks run only for
// Term.Startup; enqueueOnStartup enabled adds schedule-all for each enabled
// repository after the start-up sync; disabled makes the start-up sync
// enqueue no job; a failed start-up sync inserts an app-sync task with the
// reason startup and the leader goes on.
func TestStartup(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))

	if err := ev.syncer(cfg).Startup(ctx, ev.fence, leader.Term{Startup: false}); err != nil {
		t.Fatal(err)
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.repo`); n != 0 {
		t.Fatal("no start-up sync without Term.Startup")
	}

	cfg.Sync.EnqueueOnStartup = "disabled"
	if err := ev.syncer(cfg).Startup(ctx, ev.fence, leader.Term{Startup: true}); err != nil {
		t.Fatal(err)
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.repo`); n != 2 || len(ev.jobs()) != 0 {
		t.Errorf("disabled: %d repos, jobs %v", n, ev.jobs())
	}

	cfg.Sync.EnqueueOnStartup = "enabled"
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/c"))
	if err := ev.syncer(cfg).Startup(ctx, ev.fence, leader.Term{Startup: true}); err != nil {
		t.Fatal(err)
	}
	// acme/c is new (repositories-added-sync, 60); the upsert keeps the
	// higher priority, then schedule-all adds the others.
	want := "map[acme/a:schedule-all:10 acme/b:schedule-all:10 acme/c:repositories-added-sync:60]"
	if j := fmt.Sprint(ev.jobs()); j != want {
		t.Errorf("enabled: %s, want %s", j, want)
	}

	ev.disc.failList = errors.New("down")
	cfg.Sync.EnqueueOnStartup = "discovered"
	if err := ev.syncer(cfg).Startup(ctx, ev.fence, leader.Term{Startup: true}); err != nil {
		t.Fatalf("a failed start-up sync must not stop the leader: %v", err)
	}
	var reason, payload, key string
	ev.e.Scan(`SELECT reason, payload::text, dedup_key FROM plumbline.task WHERE action = 'app-sync'`, nil, &reason, &payload, &key)
	if reason != "startup" || payload != `{"startup": true}` || key != "app-sync:all" {
		t.Errorf("retry task: %s %s %s", reason, payload, key)
	}
}

// TestBatchAndHandler: Spec 4.2.5 (EE-017, U-41): in the mode batch the
// periodic task inserts one child app-sync task for each group of
// sync.batchSize installations, with the reason parent-task; the handler
// of a child syncs only its installation, which is still new to Plumbline
// (reason installed).
func TestBatchAndHandler(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	cfg.Sync.Mode = "batch"
	cfg.Sync.BatchSize = 1
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	ev.disc.set(11, "beta", false, repo(2, "beta/b"))
	s := ev.syncer(cfg)
	fire := time.Now().UTC().Truncate(time.Minute)
	res, err := s.Sync(ctx, ev.fence, Request{FireAt: &fire})
	if err != nil {
		t.Fatal(err)
	}
	if res.Children != 2 || ev.disc.listCalls[10] != 0 {
		t.Fatalf("batch parent: %+v list calls %v", res, ev.disc.listCalls)
	}
	rows, err := ev.e.Admin.Query(ctx, `SELECT id, dedup_key, reason, type, payload FROM plumbline.task ORDER BY dedup_key`)
	if err != nil {
		t.Fatal(err)
	}
	var tasksList []*queue.Task
	for rows.Next() {
		tk := &queue.Task{Action: model.TaskAppSync}
		var typ string
		var payload []byte
		if err := rows.Scan(&tk.ID, &tk.DedupKey, &tk.Reason, &typ, &payload); err != nil {
			t.Fatal(err)
		}
		tk.Payload = json.RawMessage(payload)
		tk.Type = model.TaskType(typ)
		tasksList = append(tasksList, tk)
	}
	rows.Close()
	if len(tasksList) != 2 || tasksList[0].DedupKey != "app-sync:batch:10" || tasksList[0].Reason != "parent-task" || tasksList[0].Type != "external" {
		t.Fatalf("children %+v", tasksList)
	}
	if err := s.Handle(ctx, tasks.Run{Task: tasksList[0], Fence: &ev.fence}); err != nil {
		t.Fatal(err)
	}
	if j := fmt.Sprint(ev.jobs()); j != "map[acme/a:installed:50]" || ev.disc.listCalls[11] != 0 {
		t.Errorf("child of acme: %s, beta list calls %d", j, ev.disc.listCalls[11])
	}
	if err := s.Handle(ctx, tasks.Run{Task: tasksList[0]}); err == nil {
		t.Error("app-sync needs the fence of the controller leader")
	}
}

// TestNotGitHub: Spec 4.2.9 is M7: App Sync refuses the other platforms.
func TestNotGitHub(t *testing.T) {
	cfg := baseConfig()
	cfg.Platform.Type = "gitlab"
	_, err := New(Options{Config: cfg, Discoverer: newDiscoverer(), Fencer: leader.PoolFencer{}, Queue: &queue.PG{}, Tasks: &queue.PGTasks{}})
	if !errors.Is(err, platform.ErrNotAvailable) {
		t.Errorf("New with gitlab: %v", err)
	}
}

// queueOnly hides PurgeOrg of *queue.PG.
type queueOnly struct{ queue.Queue }

// TestNewNeedsOrgPurger: App Sync runs its purge through queue.PurgeOrg
// (Spec 4.3.1, Spec 4.3.4, Spec 4.3.5), so New refuses a Queue without it.
func TestNewNeedsOrgPurger(t *testing.T) {
	base := Options{Config: baseConfig(), Discoverer: newDiscoverer(), Fencer: leader.PoolFencer{}, Tasks: &queue.PGTasks{}}
	o := base
	o.Queue = queueOnly{&queue.PG{}}
	if _, err := New(o); err == nil {
		t.Error("New with a Queue without PurgeOrg: no error")
	}
	o.Queue = &queue.PG{}
	if _, err := New(o); err != nil {
		t.Errorf("New with *queue.PG: %v", err)
	}
}
