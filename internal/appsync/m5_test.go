package appsync

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/leader"
)

// syncerWithOutbox is syncer with an outbox of typed events for the sink log.
func (ev *env) syncerWithOutbox(cfg *config.Config) *Syncer {
	ev.t.Helper()
	s, err := New(Options{Config: cfg, Discoverer: ev.disc, Fencer: ev.fencer, Queue: ev.q, Tasks: ev.tq,
		Log: slog.New(slog.DiscardHandler), Jitter: func(max time.Duration) time.Duration { return max / 2 },
		Outbox: events.NewOutbox(config.Events{Sinks: []string{"log"}, Typed: true})})
	if err != nil {
		ev.t.Fatal(err)
	}
	return s
}

// orgEvents returns the org events as "<type> <key> <installationId> <repositorySelection>".
func (ev *env) orgEvents() []string {
	ev.t.Helper()
	var out []string
	for _, x := range ev.e.Events() {
		if x.Type != events.TypeOrgInstalled && x.Type != events.TypeOrgUninstalled {
			continue
		}
		if x.Org != x.Key || x.Repository != "" || x.JobID != "" || !slices.Equal(x.Sinks, []string{"log"}) {
			ev.t.Fatalf("org event row %+v (Spec 7.9 row layout)", x)
		}
		out = append(out, fmt.Sprintf("%s %s %v %v", x.Type, x.Key, x.Data["installationId"], x.Data["repositorySelection"]))
	}
	return out
}

// TestOrgEvents: Spec 7.9 "Writers of the outbox" (Design choice: M5
// Q-46): App Sync writes org.installed for a new org row and for a
// reinstall (removed row back, or a new installation ID of the account),
// and org.uninstalled when the removal changes the row; a sync without a
// change, a suspend and an unsuspend write no org event.
func TestOrgEvents(t *testing.T) {
	ev := newEnv(t)
	s := ev.syncerWithOutbox(baseConfig())
	sync := func(step string) {
		t.Helper()
		if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	sync("new")
	sync("unchanged")
	ev.disc.set(10, "acme", true, repo(1, "acme/a"))
	sync("suspend")
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	sync("unsuspend")
	ev.disc.drop(10)
	sync("removed")
	sync("still removed")
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	sync("back")
	// A reinstall: the account gets a new installation ID.
	ev.disc.drop(10)
	ev.disc.set(12, "acme", false, repo(1, "acme/a"))
	ev.disc.setAccount(12, 1000)
	sync("reinstall")
	sync("unchanged after the reinstall")
	want := []string{
		"org.installed acme 10 selected",
		"org.uninstalled acme 10 selected",
		"org.installed acme 10 selected",
		"org.installed acme 12 selected",
	}
	if got := ev.orgEvents(); !slices.Equal(got, want) {
		t.Fatalf("org events\n got %q\nwant %q", got, want)
	}
}

// TestOrgUpdateWritesNoOrgEvent: Spec 7.9 "Writers of the outbox"
// (org.installed: a new organization row, or an update that clears
// removed_at or sets a new installation_id; ADR-039): an update of the org
// row of a known installation that is not a new installation writes no org
// event. Each case changes a field that App Sync writes at each sync (Spec
// 4.2.3 name and repositorySelection; Spec 4.2.2 a configuration that moves
// the organization to another tenant), and the test checks that the sync
// did change the row: a sync that changes no row cannot show the rule.
func TestOrgUpdateWritesNoOrgEvent(t *testing.T) {
	for _, tc := range []struct {
		name string
		// change changes the installation and returns the configuration of
		// the second sync.
		change func(ev *env) *config.Config
		want   string // the org rows after the second sync
	}{
		{"account rename", func(ev *env) *config.Config {
			// The same installation and account ID with a new account login.
			ev.disc.set(10, "acme-next", false, repo(1, "acme-next/a"))
			cfg := baseConfig()
			cfg.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"acme-next", "beta"}}}
			return cfg
		}, "t1 acme-next 10 selected installed"},
		{"repository selection change", func(ev *env) *config.Config {
			ev.disc.setSelection(10, "all")
			return baseConfig()
		}, "t1 acme 10 all installed"},
		{"tenant move", func(*env) *config.Config {
			cfg := baseConfig()
			cfg.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"beta"}}, {ID: "t2", Orgs: []string{"acme"}}}
			return cfg
		}, "t2 acme 10 selected installed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := newEnv(t)
			ev.disc.set(10, "acme", false, repo(1, "acme/a"))
			if _, err := ev.syncerWithOutbox(baseConfig()).Sync(ctx, ev.fence, Request{}); err != nil {
				t.Fatalf("first sync: %v", err)
			}
			installed := ev.orgEvents()
			if want := []string{"org.installed acme 10 selected"}; !slices.Equal(installed, want) {
				t.Fatalf("first sync: org events %q, want %q", installed, want)
			}
			if _, err := ev.syncerWithOutbox(tc.change(ev)).Sync(ctx, ev.fence, Request{}); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			var rows string
			ev.e.Scan(`SELECT string_agg(concat_ws(' ', tenant_id, name, installation_id, coalesce(repository_selection, 'null'),
                         CASE WHEN removed_at IS NULL THEN 'installed' ELSE 'removed' END), ', ' ORDER BY id)
  FROM plumbline.org`, nil, &rows)
			if rows != tc.want {
				t.Fatalf("%s: org rows %q, want %q", tc.name, rows, tc.want)
			}
			if got := ev.orgEvents(); !slices.Equal(got, installed) {
				t.Fatalf("%s: org events\n got %q\nwant %q (an update of a known installation writes no org event)", tc.name, got, installed)
			}
		})
	}
}

// TestOrgEventsWithoutTypedSink: Spec 7.9: without an outbox App Sync
// writes no event row.
func TestOrgEventsWithoutTypedSink(t *testing.T) {
	ev := newEnv(t)
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	if _, err := ev.syncer(baseConfig()).Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if n := len(ev.e.Events()); n != 0 {
		t.Fatalf("%d event rows, want 0", n)
	}
}

// packageRows inserts n package_usage rows of the repository, each with
// one package_update_target row.
func (ev *env) packageRows(name string, n int) {
	ev.t.Helper()
	ev.e.Exec(`WITH u AS (
  INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource)
  SELECT $1, gen_random_uuid(), 'main', 'package.json', 'npm', 'pkg-' || g, 'npm' FROM generate_series(1, $2) g
  RETURNING id)
INSERT INTO plumbline.package_update_target (usage_id, ordinal, branch_name, branch_state, indexed_at)
SELECT id, 0, 'renovate/x', 'pr-open', now() FROM u`, ev.repoID(name), n)
}

// packageCounts returns the package_usage and package_update_target rows
// per repository as "<full name>:<usages>/<targets>".
func (ev *env) packageCounts() string {
	ev.t.Helper()
	var s string
	ev.e.Scan(`SELECT coalesce(string_agg(full_name || ':' || u || '/' || t, ' ' ORDER BY full_name), '')
  FROM (SELECT r.full_name, count(DISTINCT pu.id) AS u, count(pt.usage_id) AS t
          FROM plumbline.package_usage pu
          JOIN plumbline.repo r ON r.id = pu.repo_id
          LEFT JOIN plumbline.package_update_target pt ON pt.usage_id = pu.id
         GROUP BY r.full_name) x`, nil, &s)
	return s
}

// TestPackageRowsOfRemovedRepositories: Spec 7.7 "Index writes", Spec
// 3.6.2, ADR-039 (Design choice: M5 Q-20, PKG-04): the removal of one
// repository (step 8) and of a whole installation deletes the package_usage
// rows of the removed repositories and, by the foreign key, their
// package_update_target rows, after the removal transaction, in batches of
// 1000 usages until none is left, also for a repository with more than one
// batch; a reinstall does not bring them back.
func TestPackageRowsOfRemovedRepositories(t *testing.T) {
	ev := newEnv(t)
	s := ev.syncer(baseConfig())
	sync := func(step string) {
		t.Helper()
		if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/c"))
	ev.disc.set(11, "beta", false, repo(10, "beta/x"))
	sync("first")
	ev.packageRows("acme/a", 1200)
	ev.packageRows("acme/b", 2500)
	ev.packageRows("acme/c", 1)
	ev.packageRows("beta/x", 2)
	if got, want := ev.packageCounts(), "acme/a:1200/1200 acme/b:2500/2500 acme/c:1/1 beta/x:2/2"; got != want {
		t.Fatalf("fixture: %s, want %s", got, want)
	}

	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(3, "acme/c")) // acme/b leaves the list
	sync("one repository removed")
	if got, want := ev.packageCounts(), "acme/a:1200/1200 acme/c:1/1 beta/x:2/2"; got != want {
		t.Fatalf("step 8: %s, want %s", got, want)
	}

	ev.disc.drop(10)
	sync("installation removed")
	if got, want := ev.packageCounts(), "beta/x:2/2"; got != want {
		t.Fatalf("installation removed: %s, want %s", got, want)
	}

	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/c"))
	sync("reinstall")
	if got, want := ev.packageCounts(), "beta/x:2/2"; got != want {
		t.Fatalf("reinstall: %s, want %s", got, want)
	}
	if n := ev.e.Int(`SELECT count(*) FROM plumbline.repo WHERE state = 'installed'`); n != 4 {
		t.Fatalf("%d installed repositories after the reinstall, want 4", n)
	}
}

// TestLeftoverPackageRows: Spec 3.6.2 and Spec 7.7 "Index writes"
// (Design choice: M5 Q-20): each sync deletes the remaining package rows of
// repositories with state = 'removed' (a delete that failed after its
// removal committed) in batches of 1000 usages, at most 100 batches
// (100000 usages) in one sync, whatever the number of repositories; the
// next sync deletes the rest. The rows of installed repositories stay.
func TestLeftoverPackageRows(t *testing.T) {
	ev := newEnv(t)
	ev.disc.set(10, "acme", false, repo(1, "acme/a"))
	s := ev.syncer(baseConfig())
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	org := ev.e.Int(`SELECT id FROM plumbline.org WHERE name = 'acme'`)
	// Two removed repositories with 50250 usages each: 100500 usages, more
	// than the 100 batches of one sync, in fewer than 1000 repositories.
	ev.e.Exec(`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name, state, removed_at, enabled, disabled_reason)
SELECT $1, 'gone-' || g, 'acme/gone-' || g, 'gone-' || g, 'removed', now(), false, 'platform-disabled'
  FROM generate_series(1, 2) g`, org)
	ev.e.Exec(`INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource)
SELECT id, gen_random_uuid(), 'main', 'go.mod', 'gomod', 'x' || g, 'go'
  FROM plumbline.repo, generate_series(1, 50250) g WHERE state = 'removed'`)
	ev.packageRows("acme/a", 1)
	left := func() int64 {
		return ev.e.Int(`SELECT count(*) FROM plumbline.package_usage u JOIN plumbline.repo r ON r.id = u.repo_id
 WHERE r.state = 'removed'`)
	}
	for i, want := range []int64{500, 0} {
		if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
			t.Fatal(err)
		}
		if n := left(); n != want {
			t.Fatalf("after sync %d: %d leftover rows, want %d", i+1, n, want)
		}
	}
	if got := ev.packageCounts(); got != "acme/a:1/1" {
		t.Fatalf("rows of an installed repository: %s", got)
	}
}

// TestPackageDeleteFailureKeepsRemoval: Spec 4.3.5 and Spec 3.3.9 (the
// system stop of a removed repository or organization in the same App
// Sync run), Spec 3.6.2 ("a failed run is repaired by a later one";
// Design choice: M5 Q-20): a failed package delete after the removal
// commit is a warning. The run still counts the removals, stops the
// active jobs of the removed repository and organization, syncs the other
// installations and succeeds; a later sync deletes the rows.
func TestPackageDeleteFailureKeepsRemoval(t *testing.T) {
	ev := newEnv(t)
	s := ev.syncer(baseConfig())
	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))
	ev.disc.set(11, "beta", false, repo(10, "beta/x"))
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	ev.e.Exec(`DELETE FROM plumbline.job`)
	activeB, activeX := ev.active("acme/b"), ev.active("beta/x")
	ev.packageRows("acme/a", 1)
	ev.packageRows("acme/b", 2)
	ev.packageRows("beta/x", 3)
	// Every package delete fails, the one after each removal and the
	// leftover delete of the run.
	ev.e.Exec(`CREATE FUNCTION plumbline.test_refuse_package_delete() RETURNS trigger LANGUAGE plpgsql
AS $$BEGIN RAISE EXCEPTION 'package delete refused by the test'; END$$`)
	ev.e.Exec(`CREATE TRIGGER test_refuse BEFORE DELETE ON plumbline.package_usage
FOR EACH ROW EXECUTE FUNCTION plumbline.test_refuse_package_delete()`)

	ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(3, "acme/new")) // acme/b leaves the list
	ev.disc.drop(11)                                                       // the installation beta leaves the list
	res, err := s.Sync(ctx, ev.fence, Request{})
	if err != nil {
		t.Fatalf("a failed package delete failed the sync: %v", err)
	}
	if res.RemovedOrgs != 1 || res.RemovedRepos != 2 {
		t.Errorf("result %+v, want RemovedOrgs 1 and RemovedRepos 2", res)
	}
	for name, job := range map[string]string{"acme/b": activeB, "beta/x": activeX} {
		var reason string
		ev.e.Scan(`SELECT coalesce((SELECT reason FROM plumbline.job_cancel WHERE job_id = $1::uuid), '')`, []any{job}, &reason)
		if reason != "removed" {
			t.Errorf("active job of %s: cancel reason %q, want removed in the same run", name, reason)
		}
	}
	if j := ev.jobs()["acme/new"]; j == "" {
		t.Errorf("steps 4 to 8 of acme did not run: jobs %v", ev.jobs())
	}
	if got, want := ev.packageCounts(), "acme/a:1/1 acme/b:2/2 beta/x:3/3"; got != want {
		t.Fatalf("rows with the failing delete: %s, want %s", got, want)
	}

	ev.e.Exec(`DROP TRIGGER test_refuse ON plumbline.package_usage`)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if got, want := ev.packageCounts(), "acme/a:1/1"; got != want {
		t.Fatalf("after the repair sync: %s, want %s", got, want)
	}
}

// TestStartupRemediateBoost: Spec 4.6 and Spec 4.2.7 (Design choice: M5
// Q-85, RM-6): the start-up enqueue (schedule-all) of a repository with
// repo.vulnerable_at set gets the remediate boost of 5 while the remediate
// scheduler is on for its tenant, and no boost while it is off.
func TestStartupRemediateBoost(t *testing.T) {
	for _, tc := range []struct {
		name      string
		remediate bool
		want      string
	}{
		{"remediate on", true, "map[acme/a:schedule-all:15 acme/b:schedule-all:10]"},
		{"remediate off", false, "map[acme/a:schedule-all:10 acme/b:schedule-all:10]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev := newEnv(t)
			cfg := baseConfig()
			cfg.Schedulers.Remediate.Enabled = tc.remediate
			ev.disc.set(10, "acme", false, repo(1, "acme/a"), repo(2, "acme/b"))
			if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{}); err != nil {
				t.Fatal(err)
			}
			ev.e.Exec(`DELETE FROM plumbline.job`)
			ev.e.Exec(`UPDATE plumbline.repo SET vulnerable_at = now() WHERE full_name = 'acme/a'`)
			cfg.Sync.OnStartup = false
			cfg.Sync.EnqueueOnStartup = "enabled"
			if err := ev.syncer(cfg).Startup(ctx, ev.fence, leader.Term{Startup: true}); err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprint(ev.jobs()); got != tc.want {
				t.Fatalf("jobs %s, want %s", got, tc.want)
			}
		})
	}
}
