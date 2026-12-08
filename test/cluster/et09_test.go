//go:build cluster

package cluster

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Environment variables of ET-09 (Spec 13.2, FR-AUTH-005, FR-AUTH-009). The
// values can be the ones of SP-21 (README.md).
const (
	envET09FineToken = "H3X_ET09_FINE_TOKEN"    // fine-grained token of the test user; never logged
	envET09Classic   = "H3X_ET09_CLASSIC_TOKEN" // classic token of the same user; never logged
	envET09Repos     = "H3X_ET09_REPOS"         // read=<owner>/<repo>,write=<owner>/<repo>[,none=<owner>/<repo>]
)

// et09Case is one request of ET-09 with its expected status. A request that
// the permission matrix of Spec 8.4 allows must answer one of ok; a denied
// request must answer 403.
type et09Case struct {
	name, method, path string
	allowed            bool
	ok                 []int
	check              func(body []byte) error // optional check of an allowed 200 answer
}

// want is the set of statuses that pass the case.
func (c et09Case) want() []int {
	if c.allowed {
		return c.ok
	}
	return []int{http.StatusForbidden}
}

// et09Holds is what a platform token holds (Spec 8.4 "Scopes and the rule"):
// the repository scope of each repository and the organization scope of
// each organization. org:write includes repo:write on each repository of the
// organization; org:write includes org:read.
type et09Holds struct {
	repo map[string]auth.Scope
	org  map[string]auth.Scope
}

func (h et09Holds) repoRead(repo string) bool {
	return h.repo[repo] >= auth.ScopeRepoRead || h.orgWrite(ownerOf(repo))
}

func (h et09Holds) repoWrite(repo string) bool {
	return h.repo[repo] == auth.ScopeRepoWrite || h.orgWrite(ownerOf(repo))
}

func (h et09Holds) orgRead(org string) bool { return h.org[org] >= auth.ScopeOrgRead }

func (h et09Holds) orgWrite(org string) bool { return h.org[org] == auth.ScopeOrgWrite }

var (
	okRead   = []int{http.StatusOK}
	okJobs   = []int{http.StatusOK, http.StatusCreated}                       // enqueue (Spec 7.3.1 row 19)
	okLogs   = []int{http.StatusOK, http.StatusNotFound}                      // LogsNotFound before the first upload (Spec 7.3.1 row 20)
	okCancel = []int{http.StatusOK, http.StatusAccepted, http.StatusConflict} // pending, active or finished (Spec 7.4 cancel)
	okRate   = []int{http.StatusOK, http.StatusNoContent}                     // no snapshot gives 204 (Spec 7.3.1 row 28)
	okPost   = []int{http.StatusOK, http.StatusNotFound}                      // job-not-found without a finished job (Spec 7.2)
)

// et09Cases builds the matrix requests of Spec 8.4 for one token: the
// repository rows for each repository, the organization rows and list
// filters (U-34) for each organization, the System rows (an RBAC user has no
// system grant: 403), the System rows of /plumbline/v1 (403 for each platform
// token, ADR-037) and the scoped rows of /plumbline/v1 for the jobs of
// jobOf. absent is a repository name that does not exist.
func et09Cases(h et09Holds, repos []string, jobOf map[string]string, absent string) []et09Case {
	var cs []et09Case
	orgs := map[string]bool{}
	for _, r := range repos {
		orgs[ownerOf(r)] = true
		read := h.repoRead(r)
		cs = append(cs,
			et09Case{name: "getRepositoryStats " + r, method: http.MethodGet, path: "/api/v1/repos/" + r, allowed: read, ok: okRead},
			et09Case{name: "getRepoJobs " + r, method: http.MethodGet, path: "/api/v1/repos/" + r + "/-/jobs", allowed: read, ok: okRead},
			et09Case{name: "getRepositoryDashboard " + r, method: http.MethodGet, path: "/api/v1/repos/" + r + "/-/dashboard", allowed: read, ok: okRead},
			et09Case{name: "repoLibYears " + r, method: http.MethodGet, path: "/api/v1/repos/" + r + "/-/libyears", allowed: read, ok: okRead},
			et09Case{name: "getPullRequests " + r, method: http.MethodGet, path: "/api/v1/repos/" + r + "/-/pulls", allowed: read, ok: okRead},
			et09Case{name: "getPostRunRepositoryInfo " + r, method: http.MethodGet, path: "/plumbline/v1/repos/" + r + "/-/post-run", allowed: read, ok: okPost},
		)
		if id := jobOf[r]; id != "" {
			cs = append(cs,
				et09Case{name: "downloadJobLogsPublic " + r, method: http.MethodGet, path: "/api/v1/repos/" + r + "/-/jobs/" + id, allowed: read, ok: okLogs},
				et09Case{name: "job detail " + r, method: http.MethodGet, path: "/plumbline/v1/jobs/" + id, allowed: read, ok: okRead},
				et09Case{name: "downloadJobLogs " + r, method: http.MethodGet, path: "/system/v1/jobs/logs/" + id, allowed: false},
			)
		}
	}
	for org := range orgs {
		var inOrg []string
		for _, r := range repos {
			if ownerOf(r) == org && h.repoRead(r) {
				inOrg = append(inOrg, r)
			}
		}
		cs = append(cs,
			et09Case{name: "getOrgStats " + org, method: http.MethodGet, path: "/api/v1/orgs/" + org, allowed: h.orgWrite(org), ok: okRead},
			et09Case{name: "orgLibYears " + org, method: http.MethodGet, path: "/api/v1/orgs/" + org + "/-/libyears", allowed: h.orgWrite(org), ok: okRead},
			et09Case{name: "getOrgRateLimitSnapshot " + org, method: http.MethodGet, path: "/api/v1/orgs/" + org + "/-/rate-limit", allowed: h.orgRead(org), ok: okRate},
			et09Case{name: "getOrgRepos " + org, method: http.MethodGet, path: "/api/v1/orgs/" + org + "/-/repos?limit=10000", allowed: true, ok: okRead,
				check: listHas("fullName", inOrg, nil)},
			et09Case{name: "getOrgs", method: http.MethodGet, path: "/api/v1/orgs?limit=10000", allowed: true, ok: okRead,
				check: listHas("name", when(h.orgWrite(org), org), when(!h.orgWrite(org), org))},
			et09Case{name: "getOrgRateLimitSnapshots", method: http.MethodGet, path: "/api/v1/orgs/-/rate-limit?limit=10000", allowed: true, ok: okRead,
				check: listHas("org", nil, when(!h.orgRead(org), org))},
		)
		if absent != "" && ownerOf(absent) == org && !h.orgWrite(org) {
			cs = append(cs, et09Case{name: "getRepositoryStats of a name without a repository", method: http.MethodGet, path: "/api/v1/repos/" + absent, allowed: false})
		}
	}
	cs = append(cs,
		et09Case{name: "systemLibYears", method: http.MethodGet, path: "/api/v1/orgs/-/libyears", allowed: true, ok: okRead},
		et09Case{name: "getStatus", method: http.MethodGet, path: "/system/v1/status", allowed: false},
		et09Case{name: "getJobQueue", method: http.MethodGet, path: "/system/v1/jobs/queue", allowed: false},
		et09Case{name: "getTaskQueue", method: http.MethodGet, path: "/system/v1/tasks/queue", allowed: false},
		et09Case{name: "listWorkerQueues", method: http.MethodGet, path: "/system/v1/queues", allowed: false},
		et09Case{name: "pools", method: http.MethodGet, path: "/plumbline/v1/pools", allowed: false},
		et09Case{name: "api-keys list", method: http.MethodGet, path: "/plumbline/v1/api-keys", allowed: false},
		et09Case{name: "audit", method: http.MethodGet, path: "/plumbline/v1/audit", allowed: false},
		et09Case{name: "depot stats", method: http.MethodGet, path: "/plumbline/v1/depot/stats", allowed: false},
	)
	return cs
}

func when(cond bool, v string) []string {
	if cond {
		return []string{v}
	}
	return nil
}

// listHas checks a JSON array answer: each value of want must be the field
// of an item, and no value of not.
func listHas(field string, want, not []string) func([]byte) error {
	return func(body []byte) error {
		var items []map[string]any
		if err := json.Unmarshal(body, &items); err != nil {
			return fmt.Errorf("not a JSON array: %v", err)
		}
		var got []string
		for _, it := range items {
			if s, ok := it[field].(string); ok {
				got = append(got, s)
			}
		}
		for _, w := range want {
			if !slices.Contains(got, w) {
				return fmt.Errorf("%s %q is not in the list %v", field, w, got)
			}
		}
		for _, n := range not {
			if slices.Contains(got, n) {
				return fmt.Errorf("%s %q is in the list, but the token has no scope for it (U-34)", field, n)
			}
		}
		return nil
	}
}

// runET09Case sends one case and reports a status outside the expected set.
func runET09Case(t *testing.T, a api, kind, authz string, c et09Case) {
	t.Helper()
	status, body := a.callAuth(t, authz, c.method, c.path)
	want := c.want()
	t.Logf("%-12s %-58s %4d want %v", kind, c.name, status, want)
	if !slices.Contains(want, status) {
		t.Errorf("%s token: %s %s: %d %.300s, want %v (Spec 8.4 permission matrix)", kind, c.method, c.path, status, body, want)
		return
	}
	if c.check != nil && status == http.StatusOK {
		if err := c.check(body); err != nil {
			t.Errorf("%s token: %s %s: %v", kind, c.method, c.path, err)
		}
	}
}

// TestET09RealTokens calls the API with a fine-grained and a classic token of
// a test user (ET-09, FR-AUTH-005, FR-AUTH-009, Spec 8.2, Spec 8.4). The
// user has read on one repository and write on another (H3X_ET09_REPOS) and
// is on neither rbac.systemAllowedUsers nor rbac.bypassUsers; the deployment
// has rbac.enabled: true. For each token, the test first reads the scopes of
// the user from GitHub (GET /repos/{owner}/{repo} and the organization
// memberships, the maps of Spec 8.4) and stops if they do not match the
// precondition. Then each request of the permission matrix must give its
// status: the allowed reads 200, the enqueue on the write repository 201 or
// 200 and the one on the read repository 403, the organization rows by the
// organization scope, the filtered lists 200 (U-34), and 403 on each System
// row and each System row of /plumbline/v1. The job detail and the cancel of
// /plumbline/v1 run on a job of each repository. Tokens that GitHub refuses
// and server-to-server tokens get 401 (Spec 8.2 "Order of the checks").
// The jobs are cancelled at the end. The tokens are never logged.
func TestET09RealTokens(t *testing.T) {
	a := newAPI(t)
	v := need(t, envET09FineToken, envET09Classic, envET09Repos)
	repos := accessRepos(t, envET09Repos, v[envET09Repos], "read", "write")
	readRepo, writeRepo := repos["read"], repos["write"]
	names := []string{readRepo, writeRepo}
	if n := repos["none"]; n != "" {
		names = append(names, n)
	}
	absent := ownerOf(readRepo) + "/plumbline-et09-absent-" + strings.ToLower(rand.Text()[:8])

	// One job of the read repository, enqueued with H3X_API_KEY: the token
	// can read it but not cancel it.
	readJob := a.enqueue(t, readRepo)
	a.cancelAtEnd(t, readJob)

	tokens := []struct{ kind, value string }{{"fine-grained", v[envET09FineToken]}, {"classic", v[envET09Classic]}}
	for _, tok := range tokens {
		t.Run(tok.kind, func(t *testing.T) {
			authz := "Bearer " + tok.value
			h := et09Holds{repo: map[string]auth.Scope{}, org: map[string]auth.Scope{}}
			for _, r := range names {
				h.repo[r], _, _ = githubRepoScope(t, tok.value, r)
				if _, ok := h.org[ownerOf(r)]; !ok {
					h.org[ownerOf(r)] = githubOrgScope(t, tok.value, ownerOf(r))
				}
			}
			if !h.repoRead(readRepo) || h.repoWrite(readRepo) || !h.repoWrite(writeRepo) {
				t.Fatalf("precondition: the test user must have read (not write) on %s and write on %s; GitHub gives %s and %s, organization scopes %v",
					readRepo, writeRepo, h.repo[readRepo], h.repo[writeRepo], h.org)
			}

			// enqueueRepoJobPublic (Spec 7.3.1 row 19): write repository allowed.
			runET09Case(t, a, tok.kind, authz, et09Case{name: "enqueueRepoJobPublic " + readRepo, method: http.MethodPost,
				path: "/api/v1/repos/" + readRepo + "/-/jobs/run", allowed: h.repoWrite(readRepo), ok: okJobs})
			writeJob := enqueueAs(t, a, authz, writeRepo)
			a.cancelAtEnd(t, writeJob)

			jobOf := map[string]string{readRepo: readJob, writeRepo: writeJob}
			for _, c := range et09Cases(h, names, jobOf, absent) {
				runET09Case(t, a, tok.kind, authz, c)
			}
			// The cancel last: the read job stays, the write job ends.
			runET09Case(t, a, tok.kind, authz, et09Case{name: "cancel " + readRepo, method: http.MethodPost,
				path: "/plumbline/v1/jobs/" + readJob + "/cancel", allowed: h.repoWrite(readRepo), ok: okCancel})
			runET09Case(t, a, tok.kind, authz, et09Case{name: "cancel " + writeRepo, method: http.MethodPost,
				path: "/plumbline/v1/jobs/" + writeJob + "/cancel", allowed: h.repoWrite(writeRepo), ok: okCancel})
		})
	}

	t.Run("refused tokens", func(t *testing.T) {
		for _, c := range []struct{ name, authz string }{
			{"classic token that GitHub refuses", "Bearer ghp_" + randomToken(36)},
			{"fine-grained token that GitHub refuses", "Bearer github_pat_" + randomToken(22) + "_" + randomToken(59)},
			{"server-to-server token", "Bearer ghs_" + randomToken(36)},
			{"empty value", "Bearer "},
			{"no header", ""},
		} {
			status, body := a.callAuth(t, c.authz, http.MethodGet, "/api/v1/repos/"+readRepo)
			t.Logf("%-40s %d", c.name, status)
			if status != http.StatusUnauthorized {
				t.Errorf("%s: %d %.300s, want 401 (Spec 8.2 order of the checks, Spec 8.4)", c.name, status, body)
			}
		}
	})
}

// enqueueAs is enqueueRepoJobPublic with a platform token: 201 or 200 with
// the job ID (Spec 7.3.1 row 19).
func enqueueAs(t *testing.T, a api, authz, repo string) string {
	t.Helper()
	status, body := a.callAuth(t, authz, http.MethodPost, "/api/v1/repos/"+repo+"/-/jobs/run")
	if status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("enqueueRepoJobPublic %s with the token: %d %.300s, want 201 or 200 (repo:write, Spec 8.4)", repo, status, body)
	}
	var res struct {
		JobID string `json:"jobId"`
	}
	if err := json.Unmarshal(body, &res); err != nil || res.JobID == "" {
		t.Fatalf("enqueueRepoJobPublic %s: answer %.300s", repo, body)
	}
	return res.JobID
}

// randomToken returns n random characters of the token alphabet; the tokens
// have the form of a GitHub token and no owner.
func randomToken(n int) string {
	var b strings.Builder
	for b.Len() < n {
		b.WriteString(rand.Text())
	}
	return b.String()[:n]
}

// TestET09Matrix checks the expected statuses that ET-09 derives from the
// scopes of a token (Spec 8.4 "Scopes and the rule", "List filters",
// "Permission matrix") on fixed data. It needs no cluster.
func TestET09Matrix(t *testing.T) {
	const r, w, n = "acme/read", "acme/write", "acme/none"
	member := et09Holds{
		repo: map[string]auth.Scope{r: auth.ScopeRepoRead, w: auth.ScopeRepoWrite, n: auth.ScopeNone},
		org:  map[string]auth.Scope{"acme": auth.ScopeOrgRead},
	}
	owner := et09Holds{repo: map[string]auth.Scope{n: auth.ScopeNone}, org: map[string]auth.Scope{"acme": auth.ScopeOrgWrite}}
	jobs := map[string]string{r: "j1", w: "j2"}
	tests := []struct {
		holds   et09Holds
		name    string
		allowed bool
	}{
		{member, "getRepositoryStats " + r, true},
		{member, "getRepositoryStats " + n, false},
		{member, "job detail " + r, true},
		{member, "downloadJobLogs " + w, false}, // System row
		{member, "getOrgStats acme", false},     // org:write
		{member, "orgLibYears acme", false},
		{member, "getOrgRateLimitSnapshot acme", true}, // org:read
		{member, "getOrgRepos acme", true},             // filtered list (U-34)
		{member, "getStatus", false},
		{member, "pools", false},
		{member, "api-keys list", false},
		{member, "getRepositoryStats of a name without a repository", false},
		{owner, "getRepositoryStats " + n, true}, // org:write includes repo:write
		{owner, "getOrgStats acme", true},
		{owner, "getStatus", false}, // RBAC never gives System access
		{owner, "audit", false},     // platform tokens: 403 on System rows of /plumbline/v1
	}
	for _, tt := range tests {
		var found *et09Case
		for _, c := range et09Cases(tt.holds, []string{r, w, n}, jobs, "acme/absent") {
			if c.name == tt.name {
				found = &c
				break
			}
		}
		if found == nil {
			t.Errorf("no case %q", tt.name)
			continue
		}
		if found.allowed != tt.allowed {
			t.Errorf("%s: allowed %v, want %v", tt.name, found.allowed, tt.allowed)
		}
		if !tt.allowed && !slices.Equal(found.want(), []int{http.StatusForbidden}) {
			t.Errorf("%s: want %v, a denied row must want 403", tt.name, found.want())
		}
	}
	for _, c := range et09Cases(owner, []string{r}, nil, "acme/absent") {
		if strings.Contains(c.name, "without a repository") {
			t.Errorf("an org:write token has scope on each name of the organization; the case %q must not be built", c.name)
		}
	}

	check := listHas("fullName", []string{r, w}, []string{n})
	if err := check([]byte(`[{"fullName": "acme/read"}, {"fullName": "acme/write"}]`)); err != nil {
		t.Errorf("listHas: %v", err)
	}
	if err := check([]byte(`[{"fullName": "acme/read"}, {"fullName": "acme/write"}, {"fullName": "acme/none"}]`)); err == nil {
		t.Error("listHas: an item without scope must fail (U-34)")
	}
	if err := check([]byte(`[{"fullName": "acme/read"}]`)); err == nil {
		t.Error("listHas: a missing item must fail")
	}
	if tok := randomToken(59); len(tok) != 59 {
		t.Errorf("randomToken(59) has %d characters", len(tok))
	}
}
