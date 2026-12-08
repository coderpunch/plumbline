package appsync

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
)

// cacheRows inserts two repo_cache generations for the repository name.
func (ev *env) cacheRows(name string) {
	ev.t.Helper()
	for g := 1; g <= 2; g++ {
		ev.e.Exec(`INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, $2, '\x00', 1, 1, decode(repeat('01', 32), 'hex'), gen_random_uuid())`, ev.repoID(name), g)
	}
}

func (ev *env) cacheCount(platformKey string) int64 {
	return ev.e.Int(`SELECT count(*) FROM plumbline.repo_cache c JOIN plumbline.repo r ON r.id = c.repo_id
 WHERE r.platform_key = $1`, platformKey)
}

// Spec 6.3 rule I9, Spec 4.2.2 (design decision ADR-036, M2 Q-43): when the
// tenant of a repository changes, App Sync deletes the repo_cache rows of
// the repository in the transaction of that change: a transfer to an
// organization of another tenant, and a configuration that moves the
// organization to another tenant. A rename, or a transfer inside one
// tenant, keeps the repository cache (Spec 4.2.2 upsert by the platform
// repository ID).
func TestTenantChangeDeletesRepoCache(t *testing.T) {
	ev := newEnv(t)
	cfg := baseConfig()
	cfg.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"acme", "alpha"}}, {ID: "t2", Orgs: []string{"beta"}}}
	ev.disc.set(10, "acme", false, repo(1, "acme/app"), repo(2, "acme/lib"), repo(3, "acme/tool"))
	ev.disc.set(11, "beta", false, repo(4, "beta/svc"))
	ev.disc.set(12, "alpha", false)
	s := ev.syncer(cfg)
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"acme/app", "acme/lib", "acme/tool", "beta/svc"} {
		ev.cacheRows(n)
	}

	// acme/app moves to beta (tenant t2); acme/lib moves to alpha (tenant t1);
	// acme/tool is renamed.
	ev.disc.set(10, "acme", false, repo(3, "acme/tool-renamed"))
	ev.disc.set(11, "beta", false, repo(4, "beta/svc"), repo(1, "beta/app"))
	ev.disc.set(12, "alpha", false, repo(2, "alpha/lib"))
	if _, err := s.Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]int64{"1": 0, "2": 2, "3": 2, "4": 2} {
		if got := ev.cacheCount(key); got != want {
			t.Errorf("repository %s: %d repo_cache rows, want %d", key, got, want)
		}
	}

	// The configuration moves beta to tenant t1: each repository of beta
	// loses its repository cache; the other organizations keep theirs.
	ev.cacheRows("beta/app")
	cfg2 := baseConfig()
	cfg2.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"acme", "alpha", "beta"}}}
	if _, err := ev.syncer(cfg2).Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if tenant := ev.e.Int(`SELECT count(*) FROM plumbline.org WHERE name = 'beta' AND tenant_id = 't1'`); tenant != 1 {
		t.Fatal("beta did not move to t1")
	}
	for key, want := range map[string]int64{"1": 0, "2": 2, "3": 2, "4": 0} {
		if got := ev.cacheCount(key); got != want {
			t.Errorf("after the tenant move: repository %s: %d repo_cache rows, want %d", key, got, want)
		}
	}
	// A sync without a change deletes nothing.
	ev.cacheRows("beta/svc")
	if _, err := ev.syncer(cfg2).Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	if got := ev.cacheCount("4"); got != 2 {
		t.Errorf("a sync without a tenant change deleted the cache: %d rows", got)
	}
}

// tenantMoveCase is one tenant change of Spec 4.2.2 for the race tests
// below. Before the change, acme (tenant t1) has acme/app and beta (tenant
// t2) has beta/svc; key is the platform key of the repository that changes
// its tenant.
type tenantMoveCase struct {
	name  string
	key   string
	cfg   func() *config.Config
	apply func(ev *env)
	pause func(ev *env) func(sql string, args []any) bool // the Exec before which App Sync stops, holding its locks
}

func tenantMoveCases() []tenantMoveCase {
	twoTenants := func() *config.Config {
		cfg := baseConfig()
		cfg.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"acme"}}, {ID: "t2", Orgs: []string{"beta"}}}
		return cfg
	}
	return []tenantMoveCase{
		{
			name: "transfer to an organization of another tenant", key: "1", cfg: twoTenants,
			apply: func(ev *env) {
				ev.disc.set(10, "acme", false)
				ev.disc.set(11, "beta", false, repo(4, "beta/svc"), repo(1, "beta/app"))
			},
			pause: func(*env) func(string, []any) bool {
				return func(sql string, _ []any) bool { return sql == repoCacheTenantSQL }
			},
		},
		{
			name: "configuration moves the organization to another tenant", key: "4",
			cfg: func() *config.Config {
				cfg := baseConfig()
				cfg.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"acme", "beta"}}}
				return cfg
			},
			apply: func(*env) {},
			pause: func(ev *env) func(string, []any) bool {
				beta := ev.e.Int(`SELECT id FROM plumbline.org WHERE name = 'beta'`)
				return func(sql string, args []any) bool {
					return sql == orgUpdateSQL && len(args) > 0 && args[0] == beta
				}
			},
		},
	}
}

// tenantMoveEnv runs the first sync of a tenantMoveCase.
func tenantMoveEnv(t *testing.T, tc tenantMoveCase) *env {
	t.Helper()
	ev := newEnv(t)
	cfg := baseConfig()
	cfg.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"acme"}}, {ID: "t2", Orgs: []string{"beta"}}}
	ev.disc.set(10, "acme", false, repo(1, "acme/app"))
	ev.disc.set(11, "beta", false, repo(4, "beta/svc"))
	if _, err := ev.syncer(cfg).Sync(ctx, ev.fence, Request{}); err != nil {
		t.Fatal(err)
	}
	tc.apply(ev)
	return ev
}

// lockNotAvailable reports SQLSTATE 55P03 (lock_not_available).
func lockNotAvailable(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "55P03"
}

// Spec 6.3 rule I9, Spec 4.2.2 (design choice M2 Q-43): the transaction of
// App Sync that changes the tenant of a repository holds the repo row
// (FOR NO KEY UPDATE) from before its DELETE of the repo_cache rows until
// its commit: the upsert of a transfer, and an explicit lock of the
// repositories of an organization that the configuration moves. The write
// transaction of a repository cache upload reads the repo row FOR SHARE
// before it reads the tenant (job API), so it cannot read the old tenant
// and commit a copy after the DELETE. Here an upload, as the role
// plumbline_api, tries the FOR SHARE NOWAIT while App Sync stops before
// its commit; it must get lock_not_available.
func TestTenantMoveLocksRepoRows(t *testing.T) {
	for _, tc := range tenantMoveCases() {
		t.Run(tc.name, func(t *testing.T) {
			ev := tenantMoveEnv(t, tc)
			repoID := ev.e.Int(`SELECT id FROM plumbline.repo WHERE platform_key = $1`, tc.key)
			api := ev.e.Pool(dbtest.RoleAPI)

			p := newPause()
			defer p.free()
			syncDone := ev.syncWith(tc.cfg(), pauseFencer{inner: ev.fencer, match: tc.pause(ev), p: p})
			waitFor(t, p.reached, "App Sync at the tenant change")
			_, err := api.Exec(ctx, `SELECT org_id FROM plumbline.repo WHERE id = $1 FOR SHARE NOWAIT`, repoID)
			if !lockNotAvailable(err) {
				t.Errorf("FOR SHARE NOWAIT of the repo row during the tenant change: %v, want SQLSTATE 55P03", err)
			}
			p.free()
			if err := recv(t, syncDone, "App Sync"); err != nil {
				t.Fatal(err)
			}
			if _, err := api.Exec(ctx, `SELECT org_id FROM plumbline.repo WHERE id = $1 FOR SHARE NOWAIT`, repoID); err != nil {
				t.Errorf("FOR SHARE NOWAIT after the commit of App Sync: %v", err)
			}
		})
	}
}

// TestTenantMoveWaitsForUpload: Spec 6.3 rule I9, Spec 4.2.2 (design
// choice M2 Q-43), the other order of TestTenantMoveLocksRepoRows. An
// upload whose write transaction holds the repo row FOR SHARE and has
// inserted a generation that is not committed yet makes App Sync wait
// before its DELETE; after the commit of the upload, the DELETE of App
// Sync also deletes that generation. Thus no copy of the old trust domain
// stays.
func TestTenantMoveWaitsForUpload(t *testing.T) {
	for _, tc := range tenantMoveCases() {
		t.Run(tc.name, func(t *testing.T) {
			ev := tenantMoveEnv(t, tc)
			repoID := ev.e.Int(`SELECT id FROM plumbline.repo WHERE platform_key = $1`, tc.key)

			// The write transaction of the upload (job API, role plumbline_api).
			up, err := ev.e.Pool(dbtest.RoleAPI).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = up.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := up.Exec(ctx, `SELECT org_id FROM plumbline.repo WHERE id = $1 FOR SHARE`, repoID); err != nil {
				t.Fatal(err)
			}
			if _, err := up.Exec(ctx, `INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, 1, '\x00', 1, 1, decode(repeat('01', 32), 'hex'), gen_random_uuid())`, repoID); err != nil {
				t.Fatal(err)
			}

			syncDone := ev.syncWith(tc.cfg(), ev.fencer)
			waitAppSyncLockWait(t, ev, syncDone)
			if err := up.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := recv(t, syncDone, "App Sync"); err != nil {
				t.Fatal(err)
			}
			if n := ev.cacheCount(tc.key); n != 0 {
				t.Errorf("after the tenant change: %d repo_cache rows of the old tenant, want 0", n)
			}
			var tenant string
			ev.e.Scan(`SELECT o.tenant_id FROM plumbline.repo r JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.platform_key = $1`, []any{tc.key}, &tenant)
			if want := map[string]string{"1": "t2", "4": "t1"}[tc.key]; tenant != want {
				t.Errorf("tenant %q, want %q", tenant, want)
			}
		})
	}
}

// waitAppSyncLockWait waits until a session waits for a lock; App Sync
// must not end before.
func waitAppSyncLockWait(t *testing.T, ev *env, syncDone <-chan error) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ev.e.Int(`SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("timeout: App Sync does not wait for the upload")
		}
		select {
		case err := <-syncDone:
			t.Fatalf("App Sync did not wait for the upload that holds the repo row (error %v)", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
}
