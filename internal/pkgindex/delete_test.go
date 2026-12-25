package pkgindex_test

import (
	"context"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// deleteFixture: two repositories with two usages each, one usage with two
// update targets (Spec 3.2 package_usage, package_update_target).
const deleteFixture = `
SET search_path TO plumbline;
INSERT INTO tenant (id) VALUES ('default');
INSERT INTO org (tenant_id, platform_key, name, installation_id) VALUES ('default', '1', 'acme', 10);
INSERT INTO repo (org_id, platform_key, full_name, name)
SELECT id, k, 'acme/' || n, n FROM org, (VALUES ('11', 'one'), ('12', 'two'), ('13', 'three')) AS v (k, n);
INSERT INTO package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource)
SELECT r.id, gen_random_uuid(), 'main', 'package.json', 'npm', p, 'npm'
  FROM repo r, (VALUES ('lodash'), ('react')) AS v (p) WHERE r.name IN ('one', 'two');
INSERT INTO package_update_target (usage_id, ordinal, update_type, branch_name, branch_state, indexed_at)
SELECT u.id, o, 'minor', 'renovate/lodash-' || o, 'unknown', now()
  FROM package_usage u JOIN repo r ON r.id = u.repo_id, (VALUES (0), (1)) AS v (o)
 WHERE r.name = 'one' AND u.package_name = 'lodash';
`

// Spec 7.7 "Index writes" and Spec 3.6 (Design choice: M5 Q-20, plan F
// item 6): DeleteRepos deletes the usages of the named repositories and,
// through the foreign key, their update targets, and keeps the rows of the
// other repositories. It runs as plumbline_controller (App Sync) and as
// plumbline_api.
func TestDeleteRepos(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db := dbtest.New(t)
	admin := dbtest.Conn(t, db)
	if _, err := admin.Exec(ctx, deleteFixture); err != nil {
		t.Fatal(err)
	}
	id := func(name string) int64 {
		var v int64
		if err := admin.QueryRow(ctx, `SELECT id FROM plumbline.repo WHERE name = $1`, name).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	count := func(sql string) int64 {
		var n int64
		if err := admin.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	ctrl := dbtest.ConnAs(t, db, dbtest.RoleController)
	if n, err := pkgindex.DeleteRepos(ctx, ctrl, nil); err != nil || n != 0 {
		t.Fatalf("no IDs: %d, %v", n, err)
	}
	// A repository without rows and an unknown ID delete nothing.
	if n, err := pkgindex.DeleteRepos(ctx, ctrl, []int64{id("three"), 999999}); err != nil || n != 0 {
		t.Fatalf("no rows: %d, %v", n, err)
	}
	n, err := pkgindex.DeleteRepos(ctx, ctrl, []int64{id("one")})
	if err != nil || n != 2 {
		t.Fatalf("controller delete: %d, %v", n, err)
	}
	if c := count(`SELECT count(*) FROM plumbline.package_update_target`); c != 0 {
		t.Errorf("%d update targets left after the delete of their usages", c)
	}
	if c := count(`SELECT count(*) FROM plumbline.package_usage u JOIN plumbline.repo r ON r.id = u.repo_id WHERE r.name = 'two'`); c != 2 {
		t.Errorf("other repository: %d usages, want 2", c)
	}

	api := dbtest.ConnAs(t, db, dbtest.RoleAPI)
	if n, err := pkgindex.DeleteRepos(ctx, api, []int64{id("two")}); err != nil || n != 2 {
		t.Fatalf("api delete: %d, %v", n, err)
	}
	if c := count(`SELECT count(*) FROM plumbline.package_usage`); c != 0 {
		t.Errorf("%d usages left", c)
	}

	// More repository IDs than DeleteBatch are one call: the batch counts
	// usages, not repositories.
	ids := make([]int64, 2*pkgindex.DeleteBatch)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	if _, err := pkgindex.DeleteRepos(ctx, api, ids); err != nil {
		t.Fatalf("a delete of %d repository IDs: %v", len(ids), err)
	}
}

// TestDeleteReposBatchOfUsages: Spec 7.7 "Index writes" and ADR-039 ("in
// batches of 1000 usages in separate fenced transactions"), Spec 3.4.3 (a
// fenced transaction must be short): one DeleteRepos call deletes at most
// 1000 package_usage rows (with their update targets), even when one
// repository holds more; repeated calls delete the rest, and a call after
// the last row deletes nothing.
func TestDeleteReposBatchOfUsages(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db := dbtest.New(t)
	admin := dbtest.Conn(t, db)
	if _, err := admin.Exec(ctx, deleteFixture); err != nil {
		t.Fatal(err)
	}
	// Repository three gets 2500 usages, each with two update targets.
	if _, err := admin.Exec(ctx, `WITH u AS (
  INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource)
  SELECT r.id, gen_random_uuid(), 'main', 'go.mod', 'gomod', 'pkg-' || g, 'go'
    FROM plumbline.repo r, generate_series(1, 2500) g WHERE r.name = 'three'
  RETURNING id)
INSERT INTO plumbline.package_update_target (usage_id, ordinal, update_type, branch_name, branch_state, indexed_at)
SELECT u.id, o, 'minor', 'renovate/x-' || o, 'unknown', now() FROM u, (VALUES (0), (1)) AS v (o)`); err != nil {
		t.Fatal(err)
	}
	var three int64
	if err := admin.QueryRow(ctx, `SELECT id FROM plumbline.repo WHERE name = 'three'`).Scan(&three); err != nil {
		t.Fatal(err)
	}
	count := func(sql string) int64 {
		var n int64
		if err := admin.QueryRow(ctx, sql).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ctrl := dbtest.ConnAs(t, db, dbtest.RoleController)
	// The literal 1000 is the rule of Spec 7.7, not the constant.
	if pkgindex.DeleteBatch != 1000 {
		t.Fatalf("DeleteBatch = %d, Spec 7.7 says 1000 usages", pkgindex.DeleteBatch)
	}
	for i, want := range []int64{1000, 1000, 500, 0} {
		n, err := pkgindex.DeleteRepos(ctx, ctrl, []int64{three})
		if err != nil || n != want {
			t.Fatalf("batch %d: %d usages, %v; want %d", i+1, n, err, want)
		}
	}
	if c := count(`SELECT count(*) FROM plumbline.package_usage u JOIN plumbline.repo r ON r.id = u.repo_id WHERE r.name = 'three'`); c != 0 {
		t.Errorf("%d usages of repository three left", c)
	}
	// The other repositories keep their rows: 4 usages, 2 update targets.
	if u, pt := count(`SELECT count(*) FROM plumbline.package_usage`), count(`SELECT count(*) FROM plumbline.package_update_target`); u != 4 || pt != 2 {
		t.Errorf("rows left: %d usages, %d update targets; want 4, 2", u, pt)
	}
}
