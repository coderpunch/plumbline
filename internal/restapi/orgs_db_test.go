package restapi

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// orgNames returns the names of orgMetaT items.
func orgNames(items []orgMetaT) []string {
	out := []string{}
	for _, o := range items {
		out = append(out, o.Name)
	}
	return out
}

// RPT-09 (R-02), EE-142, Spec 7.2 "Pagination" and Spec 7.3.5 getOrgs and
// "State filters": orgMetaT by name, A to Z (case-insensitive), the state
// filter, q as a case-insensitive substring with the LIKE wildcards
// escaped, the keyset pages with Link and x-next-cursor, and a cursor of
// another filter refused.
func TestGetOrgs(t *testing.T) {
	e := newEnv(t)
	alpha := e.org(t, "alpha")
	e.org(t, "Beta")
	gamma := e.org(t, "gamma")
	e.Exec(t, `UPDATE plumbline.org SET suspended = true WHERE id = $1`, gamma)
	delta := e.org(t, "delta")
	e.Exec(t, `UPDATE plumbline.org SET removed_at = now(), installation_id = NULL WHERE id = $1`, delta)
	for i := range 5 {
		e.org(t, "org-0"+strconv.Itoa(i))
	}
	e.Exec(t, `INSERT INTO plumbline.worker_queue (name) VALUES ('canary')`)
	e.Exec(t, `INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ('org', 'beta', 'canary')`)

	installed := []string{"alpha", "Beta", "gamma", "org-00", "org-01", "org-02", "org-03", "org-04"}
	for mode, h := range e.handlers() {
		cases := []struct {
			query string
			want  []string
		}{
			{"", installed},
			{"?state=installed", installed},
			{"?state=active", []string{"alpha", "Beta", "org-00", "org-01", "org-02", "org-03", "org-04"}},
			{"?state=suspended", []string{"gamma"}},
			{"?state=uninstalled", []string{"delta"}},
			{"?state=all", []string{"alpha", "Beta", "delta", "gamma", "org-00", "org-01", "org-02", "org-03", "org-04"}},
			{"?q=ET", []string{"Beta"}},
			{"?q=TA&state=all", []string{"Beta", "delta"}},
			{"?q=org_", []string{}},
			{"?q=org-0", []string{"org-00", "org-01", "org-02", "org-03", "org-04"}},
		}
		for _, tc := range cases {
			got := orgNames(want200[[]orgMetaT](t, get(h, "/api/v1/orgs"+tc.query)))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("%s %q: %v, want %v", mode, tc.query, got, tc.want)
			}
		}
		// The orgMetaT fields (OA:L2976-L3012): queueName is the assignment,
		// else main.
		all := want200[[]orgMetaT](t, get(h, "/api/v1/orgs?state=all"))
		for _, o := range all {
			switch o.Name {
			case "Beta":
				if o.QueueName != "canary" {
					t.Fatalf("Beta queueName %q", o.QueueName)
				}
			case "alpha":
				if o.ID != strconv.FormatInt(alpha, 10) || o.QueueName != "main" || !o.Enabled || o.Suspended ||
					o.InstalledAt == nil || o.InstallationID == nil || o.RemovedAt != nil {
					t.Fatalf("alpha %+v", o)
				}
			case "delta":
				if o.RemovedAt == nil || o.InstallationID != nil {
					t.Fatalf("delta %+v", o)
				}
			case "gamma":
				if !o.Suspended {
					t.Fatalf("gamma %+v", o)
				}
			}
		}
		// Spec 7.2: pages of limit 3 give the same list.
		var paged []string
		for _, p := range pages[orgMetaT](t, h, "/api/v1/orgs?limit=3") {
			if len(p) > 3 {
				t.Fatalf("page of %d items", len(p))
			}
			paged = append(paged, orgNames(p)...)
		}
		if !slices.Equal(paged, installed) {
			t.Fatalf("%s pages %v", mode, paged)
		}
		// A cursor of another filter is refused (Spec 7.2).
		w := get(h, "/api/v1/orgs?limit=1")
		cur := w.Header().Get(HeaderNextCursor)
		wantError(t, get(h, "/api/v1/orgs?state=all&cursor="+cur), 400, "invalid-cursor")
		wantError(t, get(h, "/api/v1/orgs?cursor=bm9wZQ"), 400, "invalid-cursor")
		wantError(t, get(h, "/api/v1/orgs?limit=0"), 400, "invalid-limit")
		wantError(t, get(h, "/api/v1/orgs?state=gone"), 400, "invalid-parameter")
	}
}

// Spec 8.4 "List filters" and U-34 on getOrgs: the list has only the
// organizations where the caller has org:write; the filter runs before the
// page cut, so each page has limit visible items; a principal without any
// grant, without system and without platform RBAC gets 403; a platform
// that does not answer gives rbac-unavailable (Spec 7.2).
func TestGetOrgsFilter(t *testing.T) {
	e := newEnv(t)
	for _, n := range []string{"alpha", "Beta", "gamma", "org-00", "org-01", "org-02", "org-03"} {
		e.org(t, n)
	}
	allowed := map[string]bool{"Beta": true, "org-02": true}
	var asked []auth.Requirement
	rbac := rbacFake(func(req auth.Requirement) bool {
		asked = append(asked, req)
		return slices.Equal(req.AnyOf, []auth.Scope{auth.ScopeOrgWrite}) && allowed[req.Org]
	})
	for _, mode := range []string{"strict", "ee"} {
		h := e.as(mode, ghUser(), rbac)
		p := pages[orgMetaT](t, h, "/api/v1/orgs?limit=1")
		if len(p) != 2 || orgNames(p[0])[0] != "Beta" || orgNames(p[1])[0] != "org-02" {
			t.Fatalf("%s RBAC pages %v", mode, p)
		}
		// A static grant: org:write on alpha (case-insensitive on GitHub).
		key := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "ALPHA"}), nil)
		if got := orgNames(want200[[]orgMetaT](t, get(key, "/api/v1/orgs"))); !slices.Equal(got, []string{"alpha"}) {
			t.Fatalf("%s key list %v", mode, got)
		}
		// org:read is not org:write (Spec 8.4 permission matrix).
		reader := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgRead, Org: auth.Any}), nil)
		if got := want200[[]orgMetaT](t, get(reader, "/api/v1/orgs")); len(got) != 0 {
			t.Fatalf("%s org:read list %v", mode, got)
		}
		// U-34: no grant, no system, no platform RBAC.
		wantError(t, get(e.as(mode, keyOf(), nil), "/api/v1/orgs"), 403, "")
		noRBAC := func(c *config.Config) { c.RBAC.Enabled = false }
		wantError(t, get(e.as(mode, ghUser(), rbac, noRBAC), "/api/v1/orgs"), 403, "")
	}
	if len(asked) == 0 {
		t.Fatal("the Authorizer was not asked")
	}
	for mode, status := range map[string]int{"strict": 503, "ee": 500} {
		w := get(e.as(mode, ghUser(), rbacDown), "/api/v1/orgs")
		wantError(t, w, status, "rbac-unavailable")
		if w.Header().Get("Retry-After") != "30" {
			t.Fatalf("%s Retry-After %q", mode, w.Header().Get("Retry-After"))
		}
	}
}

// RPT-10 (R-02), EE-144, EE-151, Spec 7.3.5 getOrgStats and M3 critic
// addition C-2: orgMetaT with the counts of the org_aggregate row; the 8
// statuses with 0 for a missing status and the EE status map; an
// organization without a row has 0 for each count; a stored value of a
// bad shape gives 0; an unknown name gives 404 org-not-found to the secret
// and 403 to a caller with one name (Spec 7.2 org rule 5); a nested
// organization name is the rest of the path.
func TestGetOrgStats(t *testing.T) {
	e := newEnv(t)
	cp := e.org(t, "coderpunch")
	e.aggregate(t, cp, `{"installed":3,"uninstalled":1,"total":4}`,
		`{"activated":1,"new":1,"unknown":2,"kernel-out-of-memory":1,"resource-limit":1,"total":6}`,
		`{"merged":2,"open":1,"ignored":1,"total":4}`, `{}`, time.Now())
	e.org(t, "empty")
	bad := e.org(t, "bad")
	e.aggregate(t, bad, `{"installed":-1,"uninstalled":0,"total":0}`, `[1]`, `{"merged":"x"}`, `{}`, time.Now())
	e.org(t, "group/sub")

	for mode, h := range e.handlers() {
		r := want200[orgReportT](t, get(h, "/api/v1/orgs/coderpunch"))
		if r.Name != "coderpunch" || r.ID != strconv.FormatInt(cp, 10) || r.QueueName != "main" {
			t.Fatalf("%s meta %+v", mode, r.orgMetaT)
		}
		if r.Repositories != (OrgInstallationStatusCounts{Installed: 3, Uninstalled: 1, Total: 4}) {
			t.Fatalf("%s repositories %+v", mode, r.Repositories)
		}
		want := RenovateRepositoryStatuses{Activated: 1, Unknown: 3, ResourceLimit: 2, Total: 6}
		if r.RenovateStatuses != want {
			t.Fatalf("%s statuses %+v, want %+v", mode, r.RenovateStatuses, want)
		}
		if r.PullRequests != (PullRequestSummary{Merged: 2, Open: 1, Ignored: 1, Total: 4}) {
			t.Fatalf("%s pull requests %+v", mode, r.PullRequests)
		}
		// C-2: no row gives 0; each of the 8 statuses is in the body.
		w := get(h, "/api/v1/orgs/empty")
		z := want200[map[string]any](t, w)
		st, _ := z["renovateStatuses"].(map[string]any)
		for _, k := range repoStatuses {
			if v, ok := st[k]; !ok || v != float64(0) {
				t.Fatalf("%s empty: renovateStatuses %v", mode, st)
			}
		}
		for _, name := range []string{"empty", "bad"} {
			z := want200[orgReportT](t, get(h, "/api/v1/orgs/"+name))
			if z.Repositories != (OrgInstallationStatusCounts{}) || z.RenovateStatuses != (RenovateRepositoryStatuses{}) ||
				z.PullRequests != (PullRequestSummary{}) {
				t.Fatalf("%s %s: %+v", mode, name, z)
			}
		}
		for _, p := range []string{"/api/v1/orgs/group/sub", "/api/v1/orgs/group%2Fsub"} {
			if got := want200[orgReportT](t, get(h, p)); got.Name != "group/sub" {
				t.Fatalf("%s %s: %+v", mode, p, got)
			}
		}
		wantError(t, get(h, "/api/v1/orgs/nobody"), 404, "org-not-found")
		one := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "nobody"}), nil)
		wantError(t, get(one, "/api/v1/orgs/nobody"), 403, "")
		wantError(t, get(e.as(mode, ghUser(), rbacFake(func(auth.Requirement) bool { return true })),
			"/api/v1/orgs/nobody"), 403, "")
		wantError(t, get(one, "/api/v1/orgs/coderpunch"), 403, "")
	}
	for mode, status := range map[string]int{"strict": 503, "ee": 500} {
		wantError(t, get(e.as(mode, ghUser(), rbacDown), "/api/v1/orgs/coderpunch"), status, "rbac-unavailable")
	}
}

// UT-13 (M3 critic addition C-10), Spec 7.3.5 renovateStatuses: each of the
// 8 OA statuses, 0 for a status without repositories, the EE status map
// (new to unknown, kernel-out-of-memory to resource-limit), total as the
// sum of the 8; the stored key total and an unknown key are not counts.
func TestFillStatuses(t *testing.T) {
	got := fillStatuses(map[string]int64{"new": 2, "unknown": 1, "kernel-out-of-memory": 3, "resource-limit": 1,
		"onboarded": 4, "total": 99, "bogus": 7})
	want := RenovateRepositoryStatuses{Unknown: 3, ResourceLimit: 4, Onboarded: 4, Total: 11}
	if got != want {
		t.Fatalf("fillStatuses = %+v, want %+v", got, want)
	}
	if got := fillStatuses(nil); got != (RenovateRepositoryStatuses{}) {
		t.Fatalf("fillStatuses(nil) = %+v", got)
	}
	all := map[string]int64{}
	for i, s := range repoStatuses {
		all[s] = int64(i + 1)
	}
	if got := fillStatuses(all); got.Total != 36 || got.Timeout != 8 || got.Activated != 1 {
		t.Fatalf("fillStatuses(all) = %+v", got)
	}
}

// Spec 7.2 "Errors" (invalid-parameter, invalid-org-repo, invalid-cursor;
// 500 internal only for an internal fault) and Spec 7.3.4 (a repository
// name that no row can have is an unknown repository): client text with
// U+0000, or that is not UTF-8, never reaches PostgreSQL, which refuses it
// with SQLSTATE 22021 (M3 round 3 RPT-02, SEC-02). The filter q gets 400
// invalid-parameter, as the audit filters (Spec 7.4); a path segment gets
// 400 invalid-org-repo; a cursor gets 400 invalid-cursor; the repository
// of downloadJobLogs and of enqueueRepoJob is an unknown repository.
func TestClientTextWithoutNUL(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/apps")
	nulCursor := EncodeCursor("getOrgs", filterString("state", "installed", "q", ""), []string{"a\x00", "1"})
	nulRateCursor := EncodeCursor("getOrgRateLimitSnapshots", filterString("sort", "", "state", "installed", "q", "",
		"usagePercentage", "", "stale", ""), []string{"a\x00", "1"})
	for mode, h := range e.handlers() {
		for _, tc := range []struct {
			path   string
			status int
			code   string
		}{
			{"/api/v1/orgs?q=%00", 400, "invalid-parameter"},
			{"/api/v1/orgs?q=a%FFb", 400, "invalid-parameter"},
			{"/api/v1/orgs/coderpunch/-/repos?q=%00", 400, "invalid-parameter"},
			{"/api/v1/orgs/-/rate-limit?q=%00", 400, "invalid-parameter"},
			{"/api/v1/orgs?cursor=" + nulCursor, 400, "invalid-cursor"},
			{"/api/v1/orgs/-/rate-limit?cursor=" + nulRateCursor, 400, "invalid-cursor"},
			{"/api/v1/repos/coderpunch/a%00b", 400, "invalid-org-repo"},
			{"/api/v1/repos/coderpunch/a%00b/-/jobs", 400, "invalid-org-repo"},
			{"/api/v1/orgs/a%00/-/libyears", 400, "invalid-org-repo"},
			{"/api/v1/orgs/a%00/-/repos", 400, "invalid-org-repo"},
			{"/api/v1/orgs/a%00", 400, "invalid-org-repo"},
			{"/plumbline/v1/repos/coderpunch/a%00/-/post-run", 400, "invalid-org-repo"},
		} {
			wantError(t, get(h, tc.path), tc.status, tc.code)
		}
		w := get(h, "/system/v1/jobs/logs/latest?repository=a%00/b")
		if b := decode[logsNotFound](t, w); w.Code != 404 || b.PlumblineCode != "repo-not-installed" {
			t.Fatalf("%s logs: %d %s", mode, w.Code, w.Body.String())
		}
		wantError(t, do(h, "POST", "/system/v1/jobs/add", `{"repository":"coderpunch/a\u0000"}`, authBearer),
			404, "repo-not-installed")
	}
}
