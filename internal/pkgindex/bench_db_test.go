package pkgindex

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/dbtest"
)

// benchSeed: 2000 repositories of one organization with 500 usages each (1
// M usages, the P2 target of Spec 3.9.3), 20000 package names of 4
// datasources, every tenth usage with a registry URL.
const benchSeed = `
SET search_path TO plumbline;
INSERT INTO tenant (id) VALUES ('default');
INSERT INTO org (tenant_id, platform_key, name, installation_id) VALUES ('default', '1', 'acme', 10);
INSERT INTO repo (org_id, platform_key, full_name, name)
SELECT o.id, 'r' || i, 'acme/repo-' || i, 'repo-' || i FROM org o, generate_series(1, 2000) AS i;
INSERT INTO package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource,
                           registry_url, current_value)
SELECT r.id, gen_random_uuid(), 'main', 'package.json', 'npm', 'pkg-' || ((r.id * 500 + g) % 20000),
       (ARRAY['npm', 'pypi', 'maven', 'go'])[1 + g % 4],
       CASE WHEN g % 10 = 0 THEN 'https://registry.npmjs.org/' ELSE '__unknown__' END, '^1.' || g
  FROM repo r, generate_series(1, 500) AS g;
ANALYZE;
`

// BenchmarkSearchUsages is the non-gating measurement of searchUsages at 1
// M usages (Spec 3.9.3; Design choice: M5 Q-9): exact packageName,
// packageNameContains and registryUrl with first 50, as plumbline_api. It
// runs only with PLUMBLINE_BENCH_PKGINDEX=1 and the tag integration:
//
//	PLUMBLINE_BENCH_PKGINDEX=1 go test -tags integration -run '^$' -bench SearchUsages ./internal/pkgindex/
//
// The result goes to the record of M5 (docs/milestones/M5.md).
func BenchmarkSearchUsages(b *testing.B) {
	if os.Getenv("PLUMBLINE_BENCH_PKGINDEX") != "1" {
		b.Skip("set PLUMBLINE_BENCH_PKGINDEX=1 to run the package index measurement")
	}
	ctx := context.Background()
	db := dbtest.New(b)
	admin := dbtest.Conn(b, db)
	start := time.Now()
	if _, err := admin.Exec(ctx, benchSeed); err != nil {
		b.Fatal(err)
	}
	b.Logf("seed of 1000000 usages: %s", time.Since(start).Round(time.Millisecond))
	api := dbtest.ConnAs(b, db, dbtest.RoleAPI)
	store := New()
	for _, bc := range []struct {
		name string
		f    UsageFilter
	}{
		{"exact", UsageFilter{PackageName: ptr("pkg-1234")}},
		{"contains", UsageFilter{PackageNameContains: ptr("KG-1234")}},
		{"registryUrl", UsageFilter{RegistryURL: ptr("https://registry.npmjs.org/")}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			for b.Loop() {
				page, err := store.SearchUsages(ctx, api, Scope{Kind: ScopeSystem}, bc.f, nil, 50, true)
				if err != nil || len(page.Items) == 0 {
					b.Fatalf("%d items, %v", len(page.Items), err)
				}
			}
		})
	}
}
