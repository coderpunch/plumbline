package restapi

import (
	"net/http"
	"slices"
	"testing"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

func repoNames(items []repoInfoT) []string {
	out := []string{}
	for _, r := range items {
		out = append(out, r.Name)
	}
	return out
}

// RPT-09 (R-03), EE-143, Spec 7.3.5 getOrgRepos: RepositoryInfo by full
// name, A to Z; the state filter; status as the OA value with the inverse
// map (unknown has new, resource-limit has kernel-out-of-memory, M3 Q-41);
// q on the name without the organization; the effective queue; the keyset
// pages of Spec 7.2; an unknown organization gives 200 [] to the secret
// (no 404 in OA) and 403 to a caller with one name.
func TestGetOrgRepos(t *testing.T) {
	e := newEnv(t)
	_, apps := e.Repo(t, "coderpunch/apps")
	e.Repo(t, "coderpunch/Fresh")
	_, oom := e.Repo(t, "coderpunch/oom")
	_, limit := e.Repo(t, "coderpunch/limit")
	_, gone := e.Repo(t, "coderpunch/gone")
	e.Repo(t, "other/apps")
	e.Exec(t, `UPDATE plumbline.repo SET status = 'activated' WHERE id = $1`, apps)
	e.Exec(t, `UPDATE plumbline.repo SET status = 'kernel-out-of-memory' WHERE id = $1`, oom)
	e.Exec(t, `UPDATE plumbline.repo SET status = 'resource-limit' WHERE id = $1`, limit)
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, gone)
	e.Exec(t, `INSERT INTO plumbline.worker_queue (name) VALUES ('canary')`)
	e.Exec(t, `INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ('repo', 'coderpunch/apps', 'canary')`)

	for mode, h := range e.handlers() {
		base := "/api/v1/orgs/coderpunch/-/repos"
		cases := []struct {
			query string
			want  []string
		}{
			{"", []string{"apps", "Fresh", "limit", "oom"}},
			{"?state=uninstalled", []string{"gone"}},
			{"?state=all", []string{"apps", "Fresh", "gone", "limit", "oom"}},
			{"?status=unknown", []string{"Fresh"}},
			{"?status=resource-limit", []string{"limit", "oom"}},
			{"?status=activated", []string{"apps"}},
			{"?status=timeout", []string{}},
			{"?q=FR", []string{"Fresh"}},
			{"?q=coderpunch", []string{}},
			{"?q=%25", []string{}},
		}
		for _, tc := range cases {
			got := repoNames(want200[[]repoInfoT](t, get(h, base+tc.query)))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("%s %q: %v, want %v", mode, tc.query, got, tc.want)
			}
		}
		items := want200[[]repoInfoT](t, get(h, base+"?state=all"))
		for _, r := range items {
			switch r.Name {
			case "apps":
				if r.FullName != "coderpunch/apps" || r.QueueName != "canary" || r.Status != "activated" || !r.Enabled {
					t.Fatalf("%s apps %+v", mode, r)
				}
			case "Fresh":
				if r.Status != "unknown" || r.QueueName != "main" {
					t.Fatalf("%s Fresh %+v", mode, r)
				}
			case "oom":
				if r.Status != "resource-limit" {
					t.Fatalf("%s oom %+v", mode, r)
				}
			case "gone":
				if r.RemovedAt == nil {
					t.Fatalf("%s gone %+v", mode, r)
				}
			}
		}
		var paged []string
		for _, p := range pages[repoInfoT](t, h, base+"?limit=1&state=all") {
			paged = append(paged, repoNames(p)...)
		}
		if !slices.Equal(paged, []string{"apps", "Fresh", "gone", "limit", "oom"}) {
			t.Fatalf("%s pages %v", mode, paged)
		}
		w := get(h, base+"?limit=1")
		wantError(t, get(h, base+"?status=unknown&cursor="+w.Header().Get(HeaderNextCursor)), 400, "invalid-cursor")
		wantError(t, get(h, base+"?status=new"), 400, "invalid-parameter")
		wantError(t, get(h, base+"?state=suspended"), 400, "invalid-parameter")
		// Spec 7.2 org rule 5: no 404 in OA.
		if got := want200[[]repoInfoT](t, get(h, "/api/v1/orgs/nobody/-/repos")); len(got) != 0 {
			t.Fatalf("%s unknown org: %v", mode, got)
		}
		wantError(t, get(e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "nobody"}), nil),
			"/api/v1/orgs/nobody/-/repos"), 403, "")
	}
}

// Spec 8.4 "List filters" and U-34 on getOrgRepos: org:write on the
// organization keeps every repository; else only the repositories with
// repo:read; the filter runs before the page cut; no grant gives 403; a
// platform that does not answer gives rbac-unavailable.
func TestGetOrgReposFilter(t *testing.T) {
	e := newEnv(t)
	for _, n := range []string{"a1", "a2", "a3", "a4", "a5"} {
		e.Repo(t, "coderpunch/"+n)
	}
	base := "/api/v1/orgs/coderpunch/-/repos"
	for _, mode := range []string{"strict", "ee"} {
		reader := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "a2"},
			auth.Grant{Scope: auth.ScopeRepoWrite, Org: "coderpunch", Repo: "a4"}), nil)
		p := pages[repoInfoT](t, reader, base+"?limit=1")
		if len(p) != 2 || p[0][0].Name != "a2" || p[1][0].Name != "a4" {
			t.Fatalf("%s repo grants: %v", mode, p)
		}
		writer := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "coderpunch"}), nil)
		if got := want200[[]repoInfoT](t, get(writer, base)); len(got) != 5 {
			t.Fatalf("%s org:write: %v", mode, got)
		}
		rbac := rbacFake(func(req auth.Requirement) bool { return req.Repo == "a5" })
		if got := repoNames(want200[[]repoInfoT](t, get(e.as(mode, ghUser(), rbac), base))); !slices.Equal(got, []string{"a5"}) {
			t.Fatalf("%s RBAC: %v", mode, got)
		}
		// Spec 8.4 "List filters": getOrgRepos names one organization, so a
		// caller without a scope on it gets 403, as for a name without a
		// row (M3 round 3 R3-AUTH-2).
		other := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "other"}), nil)
		wantError(t, get(other, base), 403, "")
		wantError(t, get(e.as(mode, keyOf(), nil), base), 403, "")
	}
	for mode, status := range map[string]int{"strict": 503, "ee": 500} {
		wantError(t, get(e.as(mode, ghUser(), rbacDown), base), status, "rbac-unavailable")
	}
}

// Spec 8.4 "List filters" ("An operation that names one organization or
// repository returns 403 if the caller has no scope on it. This is also
// true for a name that does not exist.") and Spec 7.2 org rule 5 on
// getOrgRepos (M3 round 3 R3-AUTH-2): the status for a caller without a
// scope on the organization does not depend on whether the organization
// has a row. A caller with a scope on the organization, or on one of its
// repositories, keeps 200 with the filtered list, which can be [] after
// the filters state, status and q. A caller with system gets the empty
// answer for both (Spec 8.4: system gives no RBAC scopes; Spec 7.2 org
// rule 5: no 404 in OA).
func TestGetOrgReposNoExistenceLeak(t *testing.T) {
	e := newEnv(t)
	for _, n := range []string{"a1", "a2", "gone"} {
		e.Repo(t, "acme/"+n)
	}
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE full_name = 'acme/gone'`)
	none := rbacFake(func(auth.Requirement) bool { return false })
	sys := keyOf()
	sys.System = true
	for _, mode := range []string{"strict", "ee"} {
		// No scope on acme: the same 403 for acme (a row) and for nobody
		// (no row).
		for name, h := range map[string]http.Handler{
			"key on other":   e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "other"}), nil),
			"key on */x":     e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: auth.Any, Repo: "x"}), nil),
			"org:read@*":     e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgRead, Org: auth.Any}), nil),
			"RBAC, no scope": e.as(mode, ghUser(), none),
		} {
			for _, org := range []string{"acme", "nobody"} {
				if w := get(h, "/api/v1/orgs/"+org+"/-/repos"); w.Code != 403 {
					t.Fatalf("%s %s %s: %d %s, want 403", mode, name, org, w.Code, w.Body.String())
				}
			}
		}
		// A scope on one repository: 200, also when the filters leave [].
		for name, h := range map[string]http.Handler{
			"key on acme/a2":   e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "acme", Repo: "a2"}), nil),
			"key on */a2":      e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: auth.Any, Repo: "a2"}), nil),
			"RBAC on acme/a2":  e.as(mode, ghUser(), rbacFake(func(r auth.Requirement) bool { return r.Repo == "a2" })),
			"RBAC on removed":  e.as(mode, ghUser(), rbacFake(func(r auth.Requirement) bool { return r.Repo == "gone" })),
			"org:write@acme":   e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "acme"}), nil),
			"RBAC org:write":   e.as(mode, ghUser(), rbacFake(func(r auth.Requirement) bool { return r.Repo == "" })),
			"system, no scope": e.as(mode, sys, nil),
		} {
			for _, query := range []string{"?q=zzz", "?status=timeout"} {
				if got := want200[[]repoInfoT](t, get(h, "/api/v1/orgs/acme/-/repos"+query)); len(got) != 0 {
					t.Fatalf("%s %s %s: %v", mode, name, query, got)
				}
			}
		}
		// Without filters, the removed repository is not in the default
		// state installed: the list is [] and the answer is 200.
		h := e.as(mode, ghUser(), rbacFake(func(r auth.Requirement) bool { return r.Repo == "gone" }))
		if got := want200[[]repoInfoT](t, get(h, "/api/v1/orgs/acme/-/repos")); len(got) != 0 {
			t.Fatalf("%s removed only: %v", mode, got)
		}
		// system: the empty answer for an organization without a row too
		// (Spec 7.2 org rule 5).
		if got := want200[[]repoInfoT](t, get(e.as(mode, sys, nil), "/api/v1/orgs/nobody/-/repos")); len(got) != 0 {
			t.Fatalf("%s system nobody: %v", mode, got)
		}
	}
}
