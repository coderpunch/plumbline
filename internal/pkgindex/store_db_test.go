package pkgindex

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/restapi/cursor"
)

// storeFixture: the organizations and repositories of the store tests. acme
// is a normal organization, dis is disabled, sus is suspended and rem is
// removed. acme/off is a disabled repository and acme/gone a removed one.
const storeFixture = `
SET search_path TO plumbline;
INSERT INTO tenant (id) VALUES ('default');
INSERT INTO org (tenant_id, platform_key, name, installation_id, enabled, suspended, removed_at) VALUES
  ('default', '1', 'acme', 10, true, false, NULL),
  ('default', '2', 'dis', 20, false, false, NULL),
  ('default', '3', 'sus', 30, true, true, NULL),
  ('default', '4', 'rem', 40, true, false, now());
INSERT INTO repo (org_id, platform_key, full_name, name, enabled, disabled_reason, state, removed_at)
SELECT o.id, v.k, v.full_name, split_part(v.full_name, '/', 2), v.enabled, v.reason, v.state, v.removed
  FROM (VALUES ('11', 'acme', 'acme/alpha', true, NULL, 'installed', NULL::timestamptz),
               ('12', 'acme', 'acme/beta', true, NULL, 'installed', NULL),
               ('13', 'acme', 'acme/off', false, 'filter', 'installed', NULL),
               ('14', 'acme', 'acme/gone', true, NULL, 'removed', now()),
               ('21', 'dis', 'dis/r', true, NULL, 'installed', NULL),
               ('31', 'sus', 'sus/r', true, NULL, 'installed', NULL),
               ('41', 'rem', 'rem/r', true, NULL, 'installed', NULL)) AS v (k, org, full_name, enabled, reason, state, removed)
  JOIN org o ON o.name = v.org;
`

// fixtureUsage is one package_usage row of a test.
type fixtureUsage struct {
	repo, name, ds, reg, depType    string
	cv, digest, locked, replacement *string
	abandoned, deprecated           *bool
}

type storeEnv struct {
	ctx   context.Context
	url   string // the scratch database
	admin *pgx.Conn
	api   *pgx.Conn
	ids   map[string]int64 // usage key -> id
}

func newStoreEnv(t *testing.T) *storeEnv {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	t.Cleanup(cancel)
	db := dbtest.New(t)
	e := &storeEnv{ctx: ctx, url: db, admin: dbtest.Conn(t, db), api: dbtest.ConnAs(t, db, dbtest.RoleAPI), ids: map[string]int64{}}
	if _, err := e.admin.Exec(ctx, storeFixture); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *storeEnv) add(t *testing.T, key string, u fixtureUsage) {
	t.Helper()
	if u.reg == "" {
		u.reg = UnknownRegistry
	}
	var id int64
	if err := e.admin.QueryRow(e.ctx, `
INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, dep_type, package_name,
       datasource, registry_url, current_value, current_digest, locked_version, abandoned, deprecated, replacement_name)
SELECT id, gen_random_uuid(), 'main', 'package.json', 'npm', $2, $3, $4, $5, $6, $7, $8, $9, $10, $11
  FROM plumbline.repo WHERE full_name = $1
RETURNING id`, u.repo, u.depType, u.name, u.ds, u.reg, u.cv, u.digest, u.locked, u.abandoned, u.deprecated,
		u.replacement).Scan(&id); err != nil {
		t.Fatalf("usage %s: %v", key, err)
	}
	e.ids[key] = id
}

func (e *storeEnv) repoID(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := e.admin.QueryRow(e.ctx, `SELECT id FROM plumbline.repo WHERE full_name = $1`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *storeEnv) orgID(t *testing.T, name string) int64 {
	t.Helper()
	var id int64
	if err := e.admin.QueryRow(e.ctx, `SELECT id FROM plumbline.org WHERE name = $1`, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// keys maps the IDs of a page back to the usage keys of the fixture.
func (e *storeEnv) keys(items []Usage) []string {
	out := make([]string, 0, len(items))
	for _, u := range items {
		for k, id := range e.ids {
			if id == u.ID {
				out = append(out, k)
			}
		}
	}
	return out
}

// searchFixture adds the usages of the search tests (u1 to u10). Only
// u6 (disabled repository), u7 (removed repository) and u8 (disabled
// organization) are outside the filter of the searches.
func (e *storeEnv) searchFixture(t *testing.T) {
	t.Helper()
	tr, fa := ptr(true), ptr(false)
	e.add(t, "u1", fixtureUsage{repo: "acme/alpha", name: "lodash", ds: "npm", reg: "https://registry.npmjs.org/",
		cv: ptr("^4.17.0"), digest: ptr("sha256:a"), locked: ptr("4.17.20"), abandoned: fa, deprecated: tr, replacement: ptr("lodash-es")})
	e.add(t, "u2", fixtureUsage{repo: "acme/alpha", name: "Lodash", ds: "npm", cv: ptr(""), abandoned: tr})
	e.add(t, "u3", fixtureUsage{repo: "acme/alpha", name: `50%_off\pkg`, ds: "npm"})
	e.add(t, "u4", fixtureUsage{repo: "acme/beta", name: "lodash", ds: "npm", cv: ptr("^4.0.0"), replacement: ptr("")})
	e.add(t, "u5", fixtureUsage{repo: "acme/beta", name: "requests", ds: "pypi", reg: "https://pypi.org/simple/"})
	e.add(t, "u6", fixtureUsage{repo: "acme/off", name: "lodash", ds: "npm"})
	e.add(t, "u7", fixtureUsage{repo: "acme/gone", name: "lodash", ds: "npm"})
	e.add(t, "u8", fixtureUsage{repo: "dis/r", name: "lodash", ds: "npm"})
	e.add(t, "u9", fixtureUsage{repo: "sus/r", name: "lodash", ds: "npm"})
	e.add(t, "u10", fixtureUsage{repo: "rem/r", name: "lodash", ds: "npm"})
}

// Spec 7.7 "Filter semantics" (EE-161) and the filter table: each filter
// row, the AND of filters, the scopes, and the base filter (enabled
// repositories of enabled organizations, installed). The searches show a
// suspended or removed organization (only the paths that enqueue exclude
// them, Spec 7.7).
func TestSearchUsagesFilters(t *testing.T) {
	e := newStoreEnv(t)
	e.searchFixture(t)
	store := New()
	sys := Scope{Kind: ScopeSystem}
	tr, fa := ptr(true), ptr(false)
	for _, tc := range []struct {
		name  string
		scope Scope
		f     UsageFilter
		want  []string
	}{
		{"no filter", sys, UsageFilter{}, []string{"u1", "u2", "u3", "u4", "u5", "u10", "u9"}},
		{"datasource exact", sys, UsageFilter{Datasource: ptr("pypi")}, []string{"u5"}},
		{"datasource no prefix", sys, UsageFilter{Datasource: ptr("np")}, nil},
		{"packageName exact, case-sensitive", sys, UsageFilter{PackageName: ptr("lodash")}, []string{"u1", "u4", "u10", "u9"}},
		{"packageName other case", sys, UsageFilter{PackageName: ptr("Lodash")}, []string{"u2"}},
		{"packageNameContains case-insensitive", sys, UsageFilter{PackageNameContains: ptr("ODAS")}, []string{"u1", "u2", "u4", "u10", "u9"}},
		{"packageNameContains % escaped", sys, UsageFilter{PackageNameContains: ptr("%")}, []string{"u3"}},
		{"packageNameContains _ escaped", sys, UsageFilter{PackageNameContains: ptr("_o")}, []string{"u3"}},
		{"packageNameContains \\ escaped", sys, UsageFilter{PackageNameContains: ptr(`\p`)}, []string{"u3"}},
		{"packageNameContains empty matches all", sys, UsageFilter{PackageNameContains: ptr("")}, []string{"u1", "u2", "u3", "u4", "u5", "u10", "u9"}},
		{"registryUrl exact", sys, UsageFilter{RegistryURL: ptr("https://registry.npmjs.org/")}, []string{"u1"}},
		{"registryUrl no normalization", sys, UsageFilter{RegistryURL: ptr("https://registry.npmjs.org")}, nil},
		{"registryUrl __unknown__", sys, UsageFilter{RegistryURL: ptr(UnknownRegistry)}, []string{"u2", "u3", "u4", "u10", "u9"}},
		{"currentValue exact", sys, UsageFilter{CurrentValue: ptr("^4.17.0")}, []string{"u1"}},
		{"currentValue empty string", sys, UsageFilter{CurrentValue: ptr("")}, []string{"u2"}},
		{"currentValue no range evaluation", sys, UsageFilter{CurrentValue: ptr("4.17.0")}, nil},
		{"currentDigest", sys, UsageFilter{CurrentDigest: ptr("sha256:a")}, []string{"u1"}},
		{"lockedVersion", sys, UsageFilter{LockedVersion: ptr("4.17.20")}, []string{"u1"}},
		{"abandoned true", sys, UsageFilter{Abandoned: tr}, []string{"u2"}},
		{"abandoned false", sys, UsageFilter{Abandoned: fa}, []string{"u1"}},
		{"deprecated true", sys, UsageFilter{Deprecated: tr}, []string{"u1"}},
		{"deprecated false matches nothing", sys, UsageFilter{Deprecated: fa}, nil},
		{"replacementAvailable true (with newName and '')", sys, UsageFilter{ReplacementAvailable: tr}, []string{"u1", "u4"}},
		{"replacementAvailable false matches nothing", sys, UsageFilter{ReplacementAvailable: fa}, nil},
		{"AND of filters", sys, UsageFilter{PackageName: ptr("lodash"), RegistryURL: ptr(UnknownRegistry)}, []string{"u4", "u10", "u9"}},
		{"AND without match", sys, UsageFilter{PackageName: ptr("lodash"), Datasource: ptr("pypi")}, nil},
		{"org scope", Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "acme")}, UsageFilter{}, []string{"u1", "u2", "u3", "u4", "u5"}},
		{"org scope of a disabled organization", Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "dis")}, UsageFilter{}, nil},
		{"repo scope", Scope{Kind: ScopeRepo, RepoID: e.repoID(t, "acme/beta")}, UsageFilter{}, []string{"u4", "u5"}},
		{"repo scope with a filter", Scope{Kind: ScopeRepo, RepoID: e.repoID(t, "acme/beta")}, UsageFilter{PackageName: ptr("lodash")}, []string{"u4"}},
		{"repo scope of a disabled repository", Scope{Kind: ScopeRepo, RepoID: e.repoID(t, "acme/off")}, UsageFilter{}, nil},
		{"repo scope of a removed repository", Scope{Kind: ScopeRepo, RepoID: e.repoID(t, "acme/gone")}, UsageFilter{}, nil},
		{"empty scope", Scope{Kind: ScopeEmpty}, UsageFilter{}, nil},
		{"zero scope", Scope{}, UsageFilter{}, nil},
		{"non-text filter U+0000", sys, UsageFilter{PackageName: ptr("lo\x00dash")}, nil},
		{"non-text filter invalid UTF-8", sys, UsageFilter{PackageNameContains: ptr("\xff")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, err := store.SearchUsages(e.ctx, e.api, tc.scope, tc.f, nil, 100, false)
			if err != nil {
				t.Fatal(err)
			}
			if got := e.keys(page.Items); !slices.Equal(got, tc.want) && (len(got) != 0 || len(tc.want) != 0) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			if page.HasNext {
				t.Fatal("HasNext on a short page")
			}
		})
	}
}

// Spec 7.7 "Pagination" (EE-163): the order and the keyset are
// (r.full_name, u.id); hasNextPage is true if row first+1 exists; first
// above 10000 is 10000 and below 1 is an error; the fields of a usage and
// its update targets in the order of the report.
func TestSearchUsagesPagesAndFields(t *testing.T) {
	e := newStoreEnv(t)
	e.searchFixture(t)
	store := New()
	sys := Scope{Kind: ScopeSystem}
	all := []string{"u1", "u2", "u3", "u4", "u5", "u10", "u9"}
	var got []string
	var after *UsageKey
	for pages := 0; ; pages++ {
		page, err := store.SearchUsages(e.ctx, e.api, sys, UsageFilter{}, after, 2, false)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, e.keys(page.Items)...)
		if !page.HasNext {
			if pages != 3 || len(page.Items) != 1 {
				t.Fatalf("last page %d with %d items", pages, len(page.Items))
			}
			break
		}
		last := page.Items[len(page.Items)-1]
		after = &UsageKey{FullName: last.Repository, ID: last.ID}
	}
	if !slices.Equal(got, all) {
		t.Fatalf("pages %v, want %v", got, all)
	}
	for _, tc := range []struct {
		first   int
		n       int
		hasNext bool
	}{{7, 7, false}, {6, 6, true}, {1, 1, true}, {MaxFirst + 1, 7, false}} {
		page, err := store.SearchUsages(e.ctx, e.api, sys, UsageFilter{}, nil, tc.first, false)
		if err != nil || len(page.Items) != tc.n || page.HasNext != tc.hasNext {
			t.Fatalf("first %d: %d items, HasNext %v, %v", tc.first, len(page.Items), page.HasNext, err)
		}
	}
	if _, err := store.SearchUsages(e.ctx, e.api, sys, UsageFilter{}, nil, 0, false); err == nil {
		t.Fatal("first 0 is no error")
	}
	if page, err := store.SearchUsages(e.ctx, e.api, sys, UsageFilter{}, &UsageKey{FullName: "a\x00", ID: 1}, 5, false); err != nil || len(page.Items) != 0 {
		t.Fatalf("non-text keyset: %v, %v", page.Items, err)
	}

	// Update targets: ordinal order, the NULL columns, an empty list for a
	// usage without targets.
	if _, err := e.admin.Exec(e.ctx, `
INSERT INTO plumbline.package_update_target (usage_id, ordinal, update_type, to_version, to_digest, to_value,
       branch_name, pr_number, branch_state, indexed_at)
VALUES ($1, 1, 'major', '5.0.0', NULL, NULL, 'renovate/major-lodash', NULL, 'unknown', '2026-12-01T10:00:00Z'),
       ($1, 0, 'minor', '4.17.21', 'sha256:b', '^4.17.21', 'renovate/lodash-4.x', 40, 'already-existed', '2026-12-01T10:00:00Z')`,
		e.ids["u1"]); err != nil {
		t.Fatal(err)
	}
	page, err := store.SearchUsages(e.ctx, e.api, Scope{Kind: ScopeRepo, RepoID: e.repoID(t, "acme/alpha")},
		UsageFilter{}, nil, 2, true)
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("%v, %v", page.Items, err)
	}
	u1, u2 := page.Items[0], page.Items[1]
	if u1.Repository != "acme/alpha" || u1.PackageName != "lodash" || u1.Datasource != "npm" ||
		u1.RegistryURL != "https://registry.npmjs.org/" || u1.BaseBranch != "main" || u1.PackageFilePath != "package.json" ||
		u1.Manager != "npm" || u1.DepType != "" || u1.DepName != nil || deref(u1.CurrentValue) != "^4.17.0" ||
		deref(u1.LockedVersion) != "4.17.20" || deref(u1.ReplacementName) != "lodash-es" || u1.SourceURL != nil ||
		u1.Abandoned == nil || *u1.Abandoned || u1.Deprecated == nil || !*u1.Deprecated || u1.IndexedAt.IsZero() ||
		u1.IndexedAt.Location() != time.UTC {
		t.Fatalf("u1 %+v", u1)
	}
	if len(u1.UpdateTargets) != 2 {
		t.Fatalf("targets %+v", u1.UpdateTargets)
	}
	t0, t1 := u1.UpdateTargets[0], u1.UpdateTargets[1]
	if t0.BranchName != "renovate/lodash-4.x" || deref(t0.ToDigest) != "sha256:b" || t0.PRNumber == nil || *t0.PRNumber != 40 ||
		t0.State != "already-existed" || !t0.IndexedAt.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("target 0 %+v", t0)
	}
	if deref(t1.UpdateType) != "major" || t1.ToDigest != nil || t1.PRNumber != nil || t1.State != "unknown" {
		t.Fatalf("target 1 %+v", t1)
	}
	if u2.UpdateTargets == nil || len(u2.UpdateTargets) != 0 {
		t.Fatalf("u2 targets %#v, want an empty list", u2.UpdateTargets)
	}
	if page, _ := store.SearchUsages(e.ctx, e.api, sys, UsageFilter{}, nil, 1, false); page.Items[0].UpdateTargets != nil {
		t.Fatal("targets read without withTargets")
	}
}

// Spec 7.7 "Pagination" (ADR-039): a page of usages ends before the usage
// that goes above MaxPageBytes, with HasNext true, and it always has one
// usage; the pages together hold each usage one time. The update targets
// count only in a page that reads them.
func TestSearchUsagesPageBytes(t *testing.T) {
	e := newStoreEnv(t)
	// 20 usages with 1000 update targets of 1000 bytes each, about 1.6 MiB
	// for each usage: 5 fit in a page. One usage alone is above the limit.
	if _, err := e.admin.Exec(e.ctx, `
WITH u AS (
  INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, dep_type, package_name, datasource, registry_url)
  SELECT r.id, gen_random_uuid(), 'main', 'package.json', 'npm', '', 'p' || i, 'npm', '__unknown__'
    FROM generate_series(1, 20) i, plumbline.repo r WHERE r.full_name = 'acme/alpha'
  RETURNING id, package_name)
INSERT INTO plumbline.package_update_target (usage_id, ordinal, to_value, branch_name, branch_state, indexed_at)
SELECT u.id, t, repeat('v', CASE u.package_name WHEN 'p12' THEN 9000 ELSE 1000 END), 'renovate/t', 'unknown', now()
  FROM u, generate_series(0, 999) t`); err != nil {
		t.Fatal(err)
	}
	store, scope := New(), Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "acme")}
	read := func(first int, withTargets bool) (pages []int) {
		t.Helper()
		var after *UsageKey
		seen := map[int64]bool{}
		for {
			page, err := store.SearchUsages(e.ctx, e.api, scope, UsageFilter{}, after, first, withTargets)
			if err != nil {
				t.Fatal(err)
			}
			size := 0
			for i := range page.Items {
				u := &page.Items[i]
				if seen[u.ID] || (withTargets && len(u.UpdateTargets) != 1000) {
					t.Fatalf("usage %d again or with %d targets", u.ID, len(u.UpdateTargets))
				}
				seen[u.ID] = true
				size += u.Bytes()
			}
			if len(page.Items) == 0 || (size > MaxPageBytes && len(page.Items) > 1) {
				t.Fatalf("a page of %d usages with %d bytes", len(page.Items), size)
			}
			pages = append(pages, len(page.Items))
			if !page.HasNext {
				break
			}
			last := page.Items[len(page.Items)-1]
			after = &UsageKey{FullName: last.Repository, ID: last.ID}
		}
		if len(seen) != 20 {
			t.Fatalf("%d usages, want 20", len(seen))
		}
		return pages
	}
	if got, want := read(100, true), []int{5, 5, 1, 1, 5, 3}; !slices.Equal(got, want) {
		t.Errorf("pages %v, want %v", got, want)
	}
	if got, want := read(4, true), []int{4, 4, 3, 1, 4, 4}; !slices.Equal(got, want) {
		t.Errorf("first 4: pages %v, want %v", got, want)
	}
	if got, want := read(100, false), []int{20}; !slices.Equal(got, want) {
		t.Errorf("without targets: pages %v, want %v", got, want)
	}
}

// Spec 7.7 "Index writes" ("not empty for a required field": an empty
// value is valid for a nullable field) and the Usage and UpdateTarget
// tables: a stored ” of dep_name and update_type reads back as "", the
// NULL as nil, so that a reported "" differs from an absent value.
func TestSearchUsagesEmptyVersusNull(t *testing.T) {
	e := newStoreEnv(t)
	e.add(t, "empty", fixtureUsage{repo: "acme/alpha", name: "a", ds: "npm"})
	e.add(t, "null", fixtureUsage{repo: "acme/alpha", name: "b", ds: "npm"})
	if _, err := e.admin.Exec(e.ctx, `
UPDATE plumbline.package_usage SET dep_name = '' WHERE id = $1;`, e.ids["empty"]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.admin.Exec(e.ctx, `
INSERT INTO plumbline.package_update_target (usage_id, ordinal, update_type, branch_name, branch_state, indexed_at)
VALUES ($1, 0, '', 'renovate/a', 'unknown', now()), ($1, 1, NULL, 'renovate/b', 'unknown', now())`,
		e.ids["empty"]); err != nil {
		t.Fatal(err)
	}
	page, err := New().SearchUsages(e.ctx, e.api, Scope{Kind: ScopeSystem}, UsageFilter{}, nil, 10, true)
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("%+v, %v", page.Items, err)
	}
	empty, null := page.Items[0], page.Items[1]
	if empty.PackageName != "a" || empty.DepName == nil || *empty.DepName != "" {
		t.Errorf("depName of the usage with '': %v, want \"\"", empty.DepName)
	}
	if null.PackageName != "b" || null.DepName != nil {
		t.Errorf("depName of the usage with NULL: %q, want nil", deref(null.DepName))
	}
	if len(empty.UpdateTargets) != 2 {
		t.Fatalf("targets %+v", empty.UpdateTargets)
	}
	if ut := empty.UpdateTargets[0].UpdateType; ut == nil || *ut != "" {
		t.Errorf("updateType of the target with '': %v, want \"\"", ut)
	}
	if ut := empty.UpdateTargets[1].UpdateType; ut != nil {
		t.Errorf("updateType of the target with NULL: %q, want nil", *ut)
	}
}

// Spec 7.7 "Filter semantics": searchPackages returns the distinct triples
// of the usages that match, ordered by the triple, with the triple as the
// keyset.
func TestSearchPackages(t *testing.T) {
	e := newStoreEnv(t)
	e.searchFixture(t)
	store := New()
	sys := Scope{Kind: ScopeSystem}
	tr, fa := ptr(true), ptr(false)
	type triple = PackageSummary
	lodashNpm := triple{"npm", "lodash", "https://registry.npmjs.org/"}
	lodashUnk := triple{"npm", "lodash", UnknownRegistry}
	upper := triple{"npm", "Lodash", UnknownRegistry}
	special := triple{"npm", `50%_off\pkg`, UnknownRegistry}
	requests := triple{"pypi", "requests", "https://pypi.org/simple/"}
	for _, tc := range []struct {
		name  string
		scope Scope
		f     PackageFilter
		want  []triple
	}{
		{"no filter: distinct triples", sys, PackageFilter{}, []triple{lodashNpm, lodashUnk, upper, special, requests}},
		{"packageNameContains", sys, PackageFilter{PackageNameContains: ptr("LODASH")}, []triple{lodashNpm, lodashUnk, upper}},
		{"packageNameContains escaped", sys, PackageFilter{PackageNameContains: ptr("%_")}, []triple{special}},
		{"registryUrl", sys, PackageFilter{RegistryURL: ptr(UnknownRegistry)}, []triple{lodashUnk, upper, special}},
		{"abandoned", sys, PackageFilter{Abandoned: tr}, []triple{upper}},
		{"deprecated true", sys, PackageFilter{Deprecated: tr}, []triple{lodashNpm}},
		{"deprecated false", sys, PackageFilter{Deprecated: fa}, nil},
		{"replacementAvailable", sys, PackageFilter{ReplacementAvailable: tr}, []triple{lodashNpm, lodashUnk}},
		{"replacementAvailable false", sys, PackageFilter{ReplacementAvailable: fa}, nil},
		{"repo scope", Scope{Kind: ScopeRepo, RepoID: e.repoID(t, "acme/beta")}, PackageFilter{}, []triple{lodashUnk, requests}},
		{"org scope", Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "sus")}, PackageFilter{}, []triple{lodashUnk}},
		{"empty scope", Scope{Kind: ScopeEmpty}, PackageFilter{}, nil},
		{"non-text filter", sys, PackageFilter{RegistryURL: ptr("\x00")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, err := store.SearchPackages(e.ctx, e.api, tc.scope, tc.f, nil, 100)
			if err != nil {
				t.Fatal(err)
			}
			got := slices.Clone(page.Items)
			sortTriples(got)
			want := slices.Clone(tc.want)
			sortTriples(want)
			if !slices.Equal(got, want) || page.HasNext {
				t.Fatalf("got %v (HasNext %v), want %v", page.Items, page.HasNext, tc.want)
			}
		})
	}
	// Pages of one triple each give the order of one page of all.
	full, err := store.SearchPackages(e.ctx, e.api, sys, PackageFilter{}, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	var paged []PackageSummary
	var after *PackageKey
	for {
		page, err := store.SearchPackages(e.ctx, e.api, sys, PackageFilter{}, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		paged = append(paged, page.Items...)
		if !page.HasNext {
			break
		}
		p := page.Items[0]
		after = &PackageKey{p.Datasource, p.PackageName, p.RegistryURL}
	}
	if !slices.Equal(paged, full.Items) {
		t.Fatalf("paged %v, full %v", paged, full.Items)
	}
	if _, err := store.SearchPackages(e.ctx, e.api, sys, PackageFilter{}, nil, -1); err == nil {
		t.Fatal("first -1 is no error")
	}
}

func sortTriples(s []PackageSummary) {
	slices.SortFunc(s, func(a, b PackageSummary) int {
		return strings.Compare(a.Datasource+"\x00"+a.PackageName+"\x00"+a.RegistryURL,
			b.Datasource+"\x00"+b.PackageName+"\x00"+b.RegistryURL)
	})
}

// Spec 7.7 "Index writes" and Spec 7.2 (Design choice: M5 Q-12): the
// largest triple of the caps round-trips through the searchPackages
// pagination with the cursor of the API.
func TestSearchPackagesLargestTripleCursor(t *testing.T) {
	e := newStoreEnv(t)
	store := New()
	big := fixtureUsage{repo: "acme/alpha", ds: strings.Repeat("d", 64), name: strings.Repeat("p", 300),
		reg: "https://r.example/" + strings.Repeat("r", 282)}
	e.add(t, "big", big)
	e.add(t, "after", fixtureUsage{repo: "acme/alpha", ds: strings.Repeat("d", 64), name: strings.Repeat("q", 10)})
	e.add(t, "before", fixtureUsage{repo: "acme/alpha", ds: "a", name: "a"})
	f := cursor.Hash(Scope{Kind: ScopeSystem}.Canonical() + PackageFilter{}.Canonical())
	var seen []string
	var after *PackageKey
	for {
		page, err := store.SearchPackages(e.ctx, e.api, Scope{Kind: ScopeSystem}, PackageFilter{}, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		p := page.Items[0]
		seen = append(seen, p.PackageName)
		if !page.HasNext {
			break
		}
		c, err := cursor.Encode("searchPackages", f, []string{p.Datasource, p.PackageName, p.RegistryURL})
		if err != nil {
			t.Fatalf("cursor of %d bytes: %v", len(p.PackageName), err)
		}
		k, err := cursor.Decode(c, "searchPackages", f, 3)
		if err != nil {
			t.Fatal(err)
		}
		after = &PackageKey{k[0], k[1], k[2]}
	}
	if len(seen) != 3 || !slices.Contains(seen, big.name) {
		t.Fatalf("pages %d", len(seen))
	}
}

// Spec 7.7 "Package job trigger" step 2: the distinct repositories of the
// scope with a matching usage (two usages of one repository count once);
// a suspended or removed organization does not count; the query filters
// are optional and an empty value is an exact filter on "".
func TestMatchingRepos(t *testing.T) {
	e := newStoreEnv(t)
	e.searchFixture(t)
	e.add(t, "u11", fixtureUsage{repo: "acme/alpha", name: "lodash", ds: "npm", cv: ptr("~4")})
	store := New()
	sys := Scope{Kind: ScopeSystem}
	alpha, beta := e.repoID(t, "acme/alpha"), e.repoID(t, "acme/beta")
	for _, tc := range []struct {
		name  string
		scope Scope
		f     TriggerFilter
		want  []int64
	}{
		{"system", sys, TriggerFilter{Datasource: "npm", PackageName: "lodash"}, []int64{alpha, beta}},
		{"case-sensitive name", sys, TriggerFilter{Datasource: "npm", PackageName: "Lodash"}, []int64{alpha}},
		{"other datasource", sys, TriggerFilter{Datasource: "pypi", PackageName: "lodash"}, nil},
		{"registryUrl", sys, TriggerFilter{Datasource: "npm", PackageName: "lodash", RegistryURL: ptr(UnknownRegistry)}, []int64{alpha, beta}},
		{"registryUrl exact", sys, TriggerFilter{Datasource: "npm", PackageName: "lodash", RegistryURL: ptr("https://registry.npmjs.org/")}, []int64{alpha}},
		{"currentValue", sys, TriggerFilter{Datasource: "npm", PackageName: "lodash", CurrentValue: ptr("^4.0.0")}, []int64{beta}},
		{"empty currentValue is exact", sys, TriggerFilter{Datasource: "npm", PackageName: "Lodash", CurrentValue: ptr("")}, []int64{alpha}},
		{"empty currentValue without match", sys, TriggerFilter{Datasource: "npm", PackageName: "lodash", CurrentValue: ptr("")}, nil},
		{"currentDigest", sys, TriggerFilter{Datasource: "npm", PackageName: "lodash", CurrentDigest: ptr("sha256:a")}, []int64{alpha}},
		{"lockedVersion", sys, TriggerFilter{Datasource: "npm", PackageName: "lodash", LockedVersion: ptr("4.17.20")}, []int64{alpha}},
		{"org scope", Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "acme")}, TriggerFilter{Datasource: "npm", PackageName: "lodash"}, []int64{alpha, beta}},
		{"suspended organization", Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "sus")}, TriggerFilter{Datasource: "npm", PackageName: "lodash"}, nil},
		{"removed organization", Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "rem")}, TriggerFilter{Datasource: "npm", PackageName: "lodash"}, nil},
		{"disabled organization", Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "dis")}, TriggerFilter{Datasource: "npm", PackageName: "lodash"}, nil},
		{"empty scope", Scope{Kind: ScopeEmpty}, TriggerFilter{Datasource: "npm", PackageName: "lodash"}, nil},
		{"non-text filter", sys, TriggerFilter{Datasource: "npm", PackageName: "lodash", LockedVersion: ptr("\x00")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs, err := store.MatchingRepos(e.ctx, e.api, tc.scope, tc.f)
			if err != nil {
				t.Fatal(err)
			}
			var got []int64
			want := slices.Clone(tc.want)
			slices.Sort(want)
			for _, r := range refs {
				got = append(got, r.ID)
				if r.OrgID != e.orgID(t, "acme") || !strings.HasPrefix(r.FullName, "acme/") {
					t.Fatalf("ref %+v", r)
				}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

// Spec 4.11.6: PostgreSQL computes the PEP 503 form of each pypi name of the
// index one time, whatever plan it takes. Without statistics it takes a nested
// loop; with one form for each pair, these 3 million pairs take about 20 s.
func TestMatchByNamePyPITime(t *testing.T) {
	e := newStoreEnv(t)
	if _, err := e.admin.Exec(e.ctx, `
INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource, registry_url)
SELECT r.id, gen_random_uuid(), 'main', 'requirements.txt', 'pip_requirements', 'Some_Package.' || n, 'pypi', $1
  FROM plumbline.repo r, generate_series(1, 3000) n
 WHERE r.full_name = 'acme/alpha'`, UnknownRegistry); err != nil {
		t.Fatal(err)
	}
	keys := make([]NameKey, 1000)
	for i := range keys {
		keys[i] = NameKey{"pypi", fmt.Sprintf("some-package-%d", 2*i+2)}
	}
	tx, err := e.api.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.ctx) }()
	if _, err := tx.Exec(e.ctx, `
SET LOCAL enable_hashjoin = off;
SET LOCAL enable_mergejoin = off;
SET LOCAL statement_timeout = '8s'`); err != nil {
		t.Fatal(err)
	}
	ms, err := New().MatchByName(e.ctx, tx, keys)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != len(keys) {
		t.Errorf("%d matches, want %d", len(ms), len(keys))
	}
}

// Spec 4.11.3 steps 2 and 5, Spec 4.11.6 (Design choices: M5 C-3, Q-75,
// Q-76, Q-84): the remediate name match ignores the case, compares the PEP
// 503 form for pypi, maps an index row go of the datasources go and
// golang-version to the OSV name stdlib only with dep_type toolchain, takes
// pairs of datasource and name, and reads only repositories whose jobs can
// run.
func TestMatchByNameAndUsedDatasources(t *testing.T) {
	e := newStoreEnv(t)
	e.searchFixture(t)
	e.add(t, "p1", fixtureUsage{repo: "acme/alpha", name: "Foo_Bar", ds: "pypi"})
	e.add(t, "p2", fixtureUsage{repo: "acme/alpha", name: "zope..interface", ds: "pypi"})
	e.add(t, "g1", fixtureUsage{repo: "acme/beta", name: "go", ds: "go", depType: "toolchain"})
	e.add(t, "g2", fixtureUsage{repo: "acme/alpha", name: "go", ds: "golang-version", depType: "golang"})
	e.add(t, "g3", fixtureUsage{repo: "acme/alpha", name: "stdlib", ds: "go"})
	e.add(t, "x1", fixtureUsage{repo: "sus/r", name: "evil", ds: "hex"})
	e.add(t, "x2", fixtureUsage{repo: "dis/r", name: "evil", ds: "crate"})
	e.add(t, "x3", fixtureUsage{repo: "acme/off", name: "evil", ds: "nuget"})
	store := New()
	alpha, beta := e.repoID(t, "acme/alpha"), e.repoID(t, "acme/beta")
	type hit struct {
		repo     int64
		ds, name string
	}
	for _, tc := range []struct {
		name string
		keys []NameKey
		want []hit
	}{
		{"case: u1, u2 and u11 count once per repository", []NameKey{{"npm", "lodash"}}, []hit{{alpha, "npm", "lodash"}, {beta, "npm", "lodash"}}},
		{"pypi PEP 503 form of the index name", []NameKey{{"pypi", "foo-bar"}, {"pypi", "zope-interface"}},
			[]hit{{alpha, "pypi", "foo-bar"}, {alpha, "pypi", "zope-interface"}}},
		{"pairs: no datasource x name product", []NameKey{{"npm", "requests"}, {"pypi", "lodash"}}, nil},
		{"go toolchain row matches stdlib", []NameKey{{"go", "stdlib"}}, []hit{{alpha, "go", "stdlib"}, {beta, "go", "stdlib"}}},
		{"golang-version row without toolchain", []NameKey{{"golang-version", "stdlib"}}, nil},
		{"a row named go never matches go", []NameKey{{"go", "go"}, {"golang-version", "go"}}, nil},
		{"toolchain has no map", []NameKey{{"go", "toolchain"}}, nil},
		{"suspended, disabled organization, disabled repository", []NameKey{{"hex", "evil"}, {"crate", "evil"}, {"nuget", "evil"}}, nil},
		{"removed organization", []NameKey{{"npm", "lodash"}}, []hit{{alpha, "npm", "lodash"}, {beta, "npm", "lodash"}}},
		{"non-text key left out", []NameKey{{"npm", "lo\x00dash"}}, nil},
		{"no keys", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ms, err := store.MatchByName(e.ctx, e.api, tc.keys)
			if err != nil {
				t.Fatal(err)
			}
			var got []hit
			want := slices.Clone(tc.want)
			slices.SortStableFunc(want, func(a, b hit) int { return int(a.repo - b.repo) })
			for _, m := range ms {
				got = append(got, hit{m.RepoID, m.Datasource, m.NameLower})
				if m.Org != "acme" || m.OrgID != e.orgID(t, "acme") {
					t.Fatalf("match %+v", m)
				}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
	ds, err := store.UsedDatasources(e.ctx, e.api)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"go", "golang-version", "npm", "pypi"}; !slices.Equal(ds, want) {
		t.Fatalf("UsedDatasources %v, want %v", ds, want)
	}
}

// Spec 7.7 "Filter semantics" (ADR-039, Design choice: M5 Q-10): the
// searchUsages statement prepares on PostgreSQL as plumbline_api, with the
// types bigint for $1, $2 and $14; so do the other statements of the store.
func TestStatementsPrepare(t *testing.T) {
	e := newStoreEnv(t)
	sd, err := e.api.Prepare(e.ctx, "search_usages", searchUsagesSQL)
	if err != nil {
		t.Fatal(err)
	}
	const int8OID = 20
	for _, i := range []int{0, 1, 13} {
		if sd.ParamOIDs[i] != int8OID {
			t.Errorf("$%d has the type OID %d, want bigint", i+1, sd.ParamOIDs[i])
		}
	}
	for name, sql := range map[string]string{"usages_targets": searchUsagesTargetsSQL, "packages": searchPackagesSQL,
		"trigger": matchingReposSQL, "datasources": usedDatasourcesSQL, "match": matchByNameSQL,
		"lock": lockSQL, "replace": replaceSQL, "usages": insertUsagesSQL, "update_targets": insertTargetsSQL} {
		if _, err := e.api.Prepare(e.ctx, name, sql); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// hookQuerier runs hook once, right after the first Query of a search has
// returned its rows: an index write that commits between two statements of
// the search.
type hookQuerier struct {
	Querier
	hook func()
	done bool
}

func (h *hookQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := h.Querier.Query(ctx, sql, args...)
	if !h.done {
		h.done = true
		h.hook()
	}
	return rows, err
}

// Spec 7.7 Usage table (updateTargets are the targets of the usage) and
// U-30 (each write replaces all rows of the repository in one transaction):
// a page of searchUsages and its update targets come from one snapshot. A
// write that commits while the search runs gives the old usages with their
// old targets or the new usages with their new targets, never the old
// usages without targets.
func TestSearchUsagesOneSnapshot(t *testing.T) {
	e := newStoreEnv(t)
	x := NewIndexer(Options{Config: indexConfig()})
	in := e.input(t, "acme/alpha", indexFiles)
	e.index(t, x, in)
	in2 := e.input(t, "acme/alpha", `{"npm": [{"packageFile": "package.json", "deps": [{"depName": "react",
	  "datasource": "npm", "updates": [{"updateType": "major", "newVersion": "19.0.0", "branchName": "renovate/react-19"}]}]}]}`)
	replace := func() {
		tx, err := e.admin.Begin(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(e.ctx) }()
		if err := x.Index(e.ctx, tx, in2); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	q := &hookQuerier{Querier: e.api, hook: replace}
	page, err := New().SearchUsages(e.ctx, q, Scope{Kind: ScopeRepo, RepoID: in.RepoID}, UsageFilter{}, nil, 10, true)
	if err != nil {
		t.Fatal(err)
	}
	if !q.done {
		t.Fatal("the write did not run during the search")
	}
	want := map[string]int{"lodash": 2, "express": 0, "docker.io/library/node": 0} // the old rows
	if len(page.Items) == 1 {
		want = map[string]int{"react": 1} // the new rows
	}
	if len(page.Items) != len(want) {
		t.Fatalf("%d usages: %+v", len(page.Items), page.Items)
	}
	for _, u := range page.Items {
		n, ok := want[u.PackageName]
		if !ok || len(u.UpdateTargets) != n {
			t.Errorf("usage %s has %d update targets, want %d (a torn read)", u.PackageName, len(u.UpdateTargets), n)
		}
	}
	if n := e.usagesOf(t, "acme/alpha"); n != 1 {
		t.Fatalf("%d usages after the write", n)
	}
}

// countConn counts the bytes that arrive from PostgreSQL.
type countConn struct {
	net.Conn
	n *atomic.Int64
}

func (c countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// cancelTracer counts the ends of the statements of a connection: the ends
// that SearchUsages asked for (CanceledOnPurpose) and the other errors.
type cancelTracer struct{ purposeful, failed atomic.Int64 }

func (tr *cancelTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (tr *cancelTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	switch {
	case CanceledOnPurpose(ctx, d.Err):
		tr.purposeful.Add(1)
	case d.Err != nil:
		tr.failed.Add(1)
	}
}

// apiConn is a connection of the role plumbline_api to the scratch database
// that counts the bytes it reads in read and traces its statements with tr.
func (e *storeEnv) apiConn(t *testing.T, read *atomic.Int64, tr pgx.QueryTracer) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig(dbtest.URLAs(t, e.url, dbtest.RoleAPI))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tracer = tr
	dial := cfg.DialFunc
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return countConn{c, read}, nil
	}
	conn, err := pgx.ConnectConfig(e.ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// targetRows adds n usages to acme/alpha, each with 250 update targets of
// 4096 bytes: 1 MiB of rows and 1.1 MiB of Usage.Bytes for each usage, so a
// page with the targets has 7 usages.
func targetRows(n int) string {
	return fmt.Sprintf(`
WITH u AS (
  INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, dep_type, package_name, datasource, registry_url)
  SELECT r.id, gen_random_uuid(), 'main', 'package.json', 'npm', '', 'p' || i, 'npm', '__unknown__'
    FROM generate_series(1, %d) i, plumbline.repo r WHERE r.full_name = 'acme/alpha'
  RETURNING id)
INSERT INTO plumbline.package_update_target (usage_id, ordinal, to_value, branch_name, branch_state, indexed_at)
SELECT u.id, t, repeat('v', 4096), 'renovate/t', 'unknown', now() FROM u, generate_series(0, 249) t`, n)
}

// Spec 7.7 "Pagination" and "Memory budget" (ADR-039): a page that
// MaxPageBytes cuts ends its statement, so the database neither reads nor
// sends the rest of the first+1 rows, with and without the update targets:
// only about one page of bytes arrives from PostgreSQL. The connection
// serves the next page. The end of the statement is no database error
// (CanceledOnPurpose, Spec 10.4.2).
func TestSearchUsagesCutEndsStatement(t *testing.T) {
	for _, c := range []struct {
		name        string
		rows        string // the usages of acme/alpha
		withTargets bool
		perPage     int // the usages of a cut page
	}{
		// 150 MiB of rows.
		{"update targets", targetRows(150), true, 7},
		// 4000 usages whose 10 free text values each have 4096 control
		// characters, which the checks of the index writer let pass: 160 MiB
		// of rows without targets. A control character counts 6 bytes in
		// Usage.Bytes, so a page has 34 usages and LIMIT 10001 has the rest.
		{"control characters", `
INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, dep_type, package_name, datasource,
       registry_url, dep_name, current_value, current_digest, locked_version, source_url, skip_reason, deprecation_message,
       replacement_name)
SELECT r.id, gen_random_uuid(), 'main', v, 'npm', v, 'p' || lpad(i::text, 4, '0'), 'npm', '__unknown__', v, v, v, v, v, v, v, v
  FROM generate_series(1, 4000) i, plumbline.repo r, repeat(chr(1), 4096) v WHERE r.full_name = 'acme/alpha'`, false, 34},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newStoreEnv(t)
			if _, err := e.admin.Exec(e.ctx, c.rows); err != nil {
				t.Fatal(err)
			}
			var read atomic.Int64
			tr := &cancelTracer{}
			conn := e.apiConn(t, &read, tr)
			scope := Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "acme")}
			var after *UsageKey
			for i := range 3 {
				before := read.Load()
				page, err := New().SearchUsages(e.ctx, conn, scope, UsageFilter{}, after, MaxFirst, c.withTargets)
				if err != nil {
					t.Fatalf("page %d: %v", i+1, err)
				}
				if len(page.Items) != c.perPage || !page.HasNext {
					t.Fatalf("page %d: %d usages, HasNext %v", i+1, len(page.Items), page.HasNext)
				}
				// Above the page: only what is under way in the socket buffers.
				got := read.Load() - before
				t.Logf("page %d: %d KiB arrived from PostgreSQL", i+1, got>>10)
				if got > 64<<20 {
					t.Errorf("page %d of 8 MiB: %d MiB arrived from PostgreSQL", i+1, got>>20)
				}
				if p, f := tr.purposeful.Load(), tr.failed.Load(); p != int64(i+1) || f != 0 {
					t.Fatalf("page %d: %d statements ended on purpose, %d failed", i+1, p, f)
				}
				last := page.Items[len(page.Items)-1]
				if after != nil && (last.Repository != after.FullName || last.ID <= after.ID) {
					t.Fatalf("page %d ends at usage %d, the page before at %d", i+1, last.ID, after.ID)
				}
				after = &UsageKey{FullName: last.Repository, ID: last.ID}
			}
		})
	}
}

// Spec 7.7 "Pagination": in a transaction, a page that MaxPageBytes cuts
// reads the rest of its rows and sends no cancel request, because the
// cancel would abort the transaction. The transaction goes on.
func TestSearchUsagesCutInTransaction(t *testing.T) {
	e := newStoreEnv(t)
	// The rest of the page (33 MiB) is still under way at the cut.
	if _, err := e.admin.Exec(e.ctx, targetRows(40)); err != nil {
		t.Fatal(err)
	}
	var read atomic.Int64
	tr := &cancelTracer{}
	tx, err := e.apiConn(t, &read, tr).Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.ctx) }()
	page, err := New().SearchUsages(e.ctx, tx, Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "acme")}, UsageFilter{}, nil,
		MaxFirst, true)
	if err != nil || len(page.Items) != 7 || !page.HasNext {
		t.Fatalf("%d usages, HasNext %v, %v", len(page.Items), page.HasNext, err)
	}
	if p, f := tr.purposeful.Load(), tr.failed.Load(); p != 0 || f != 0 {
		t.Fatalf("%d statements ended on purpose, %d failed", p, f)
	}
	var n int
	if err := tx.QueryRow(e.ctx, `SELECT count(*) FROM plumbline.package_usage`).Scan(&n); err != nil || n != 40 {
		t.Fatalf("the transaction after the page: %d usages, %v", n, err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
}

// closeHookQuerier gives rows that run hook after each Close.
type closeHookQuerier struct {
	Querier
	hook func()
}

func (q closeHookQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	rows, err := q.Querier.Query(ctx, sql, args...)
	return closeHookRows{Rows: rows, hook: q.hook}, err
}

type closeHookRows struct {
	pgx.Rows
	hook func()
}

func (r closeHookRows) Close() {
	r.Rows.Close()
	r.hook()
}

// Spec 7.7 "Pagination" and "Time limit": the end on purpose of the
// statement of a cut page is no error only while the request goes on. A
// request that ended during the cut gets the error.
func TestSearchUsagesCutAfterRequestEnd(t *testing.T) {
	e := newStoreEnv(t)
	if _, err := e.admin.Exec(e.ctx, targetRows(40)); err != nil {
		t.Fatal(err)
	}
	var read atomic.Int64
	conn := e.apiConn(t, &read, &cancelTracer{})
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	_, err := New().SearchUsages(ctx, closeHookQuerier{Querier: conn, hook: cancel},
		Scope{Kind: ScopeOrg, OrgID: e.orgID(t, "acme")}, UsageFilter{}, nil, MaxFirst, true)
	if !isCanceled(err) {
		t.Fatalf("got %v, want the end of the statement", err)
	}
}

// isCanceled reports the SQLSTATE query_canceled.
func isCanceled(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "57014"
}
