package restapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// TestEnqueueSystemPackageJobs: Spec 7.7 "Package job trigger" (EE-118)
// and Spec 8.3: the count over all organizations in one transaction with
// the task insert; 202 with exactly {"matchedRepositories": n}; one task
// package-fanout of type internal with org_id NULL, reason api-request, the
// dedup key package-fanout:<Plumbline-Request-Id>, the payload {repoIds,
// requestedBy} and an empty repositories column (Design choice: M5 Q-35);
// the audit row package-jobs.enqueue ok also for 0 matches (Q-34); no task
// for 0 matches.
func TestEnqueueSystemPackageJobs(t *testing.T) {
	e := newEnv(t)
	for _, mode := range []string{"strict", "ee"} {
		t.Run(mode, func(t *testing.T) {
			e.Exec(t, `DELETE FROM plumbline.task WHERE action = 'package-fanout'`)
			st := &pkgStore{repos: []pkgindex.RepoRef{{ID: 11, OrgID: 1, FullName: "coderpunch/a"}, {ID: 12, OrgID: 1, FullName: "coderpunch/b"}}}
			h := e.pkgHandler(mode, st, &gqlEngine{}, nil, nil)
			w := do(h, "POST", "/system/v1beta1/packages/npm/%40angular%2Fcore/jobs", "", authBearer)
			if w.Code != http.StatusAccepted || strings.TrimSpace(w.Body.String()) != `{"matchedRepositories":2}` {
				t.Fatalf("answer %d %s, want 202 {\"matchedRepositories\":2}", w.Code, w.Body.String())
			}
			calls := st.recorded()
			if len(calls) != 1 || !calls[0].inTx || calls[0].scope.Kind != pkgindex.ScopeSystem ||
				calls[0].trigger.Datasource != "npm" || calls[0].trigger.PackageName != "@angular/core" {
				t.Fatalf("MatchingRepos calls %+v: want one, in the transaction, system scope, decoded one time (Spec 7.2 rule 1)", calls)
			}
			tasks := e.pkgTasks(t)
			if len(tasks) != 1 {
				t.Fatalf("%d package-fanout tasks, want 1", len(tasks))
			}
			k := tasks[0]
			reqID := w.Header().Get(apierr.HeaderRequestID)
			if k.Type != "internal" || k.Executor != "api" || k.OrgID != nil || k.Reason != "api-request" ||
				k.DedupKey != "package-fanout:"+reqID || len(k.Repositories) != 0 {
				t.Fatalf("task %+v (request ID %s), Spec 7.7 / Q-35", k, reqID)
			}
			ids, _ := k.Payload["repoIds"].([]any)
			if len(ids) != 2 || ids[0] != float64(11) || ids[1] != float64(12) || k.Payload["requestedBy"] != auth.KindServerSecret {
				t.Fatalf("payload %v", k.Payload)
			}
			a := e.lastAudit(t, "package-jobs.enqueue")
			if a.Result != "ok" || a.target() != "package:npm/@angular/core" || a.Details["repositories"] != float64(2) ||
				a.Actor != auth.KindServerSecret {
				t.Fatalf("audit %+v", a)
			}

			// Zero matches: 202 {0}, no task, an ok row with repositories 0.
			st.repos = nil
			w = do(h, "POST", "/system/v1beta1/packages/npm/lodash/jobs", "", authBearer)
			if w.Code != http.StatusAccepted || strings.TrimSpace(w.Body.String()) != `{"matchedRepositories":0}` {
				t.Fatalf("answer %d %s, want 202 {0}", w.Code, w.Body.String())
			}
			if n := len(e.pkgTasks(t)); n != 1 {
				t.Fatalf("%d tasks after a trigger without a match, want still 1 (Spec 7.7 step 3)", n)
			}
			a = e.lastAudit(t, "package-jobs.enqueue")
			if a.Result != "ok" || a.target() != "package:npm/lodash" || a.Details["repositories"] != float64(0) {
				t.Fatalf("audit for 0 matches %+v (Design choice: M5 Q-34)", a)
			}
		})
	}
}

// TestPackageTriggerQuery: Spec 7.7 "Package job trigger" step 1 and the
// query rules (Design choice: M5 Q-38): an empty path segment gets 400
// invalid-parameter; the optional filters are passed exactly, an empty
// value is a filter on the empty string; a repeated, non-UTF-8 or NUL value gets 400
// invalid-parameter; unknown parameters are ignored.
func TestPackageTriggerQuery(t *testing.T) {
	e := newEnv(t)
	st := &pkgStore{}
	h := e.pkgHandler("strict", st, &gqlEngine{}, nil, nil)
	e.Repo(t, "coderpunch/base")
	for _, base := range []string{"/system/v1beta1/packages/", "/api/v1beta1/orgs/coderpunch/-/packages/"} {
		for _, bad := range []string{"npm//jobs", "/lodash/jobs", "%2F%ff/x/jobs", "npm/a%00b/jobs",
			"npm/lodash/jobs?registryUrl=a&registryUrl=b", "npm/lodash/jobs?currentValue=%ff",
			"npm/lodash/jobs?lockedVersion=a%00", "npm/lodash/jobs?currentDigest=%zz"} {
			wantError(t, do(h, "POST", base+bad, "", authBearer), http.StatusBadRequest, "invalid-parameter")
		}
		n := len(st.recorded())
		w := do(h, "POST", base+"npm/lodash/jobs?registryUrl=&currentValue=%5E1.0.0&other=%ff&lockedVersion=1.2.3", "", authBearer)
		if w.Code != http.StatusAccepted {
			t.Fatalf("%s: %d %s", base, w.Code, w.Body.String())
		}
		calls := st.recorded()
		if len(calls) != n+1 {
			t.Fatalf("%s: %d calls", base, len(calls)-n)
		}
		f := calls[n].trigger
		if f.RegistryURL == nil || *f.RegistryURL != "" || f.CurrentValue == nil || *f.CurrentValue != "^1.0.0" ||
			f.LockedVersion == nil || *f.LockedVersion != "1.2.3" || f.CurrentDigest != nil {
			t.Fatalf("%s: filter %+v (Design choice: M5 Q-38)", base, f)
		}
	}
}

// TestPackageTriggerAuth: Spec 8.4 and Spec 8.3: the System trigger needs
// System; a 403 writes the denied row with the decoded target, NULL for a
// path that does not decode (Design choice: M5 Q-34). The organization
// trigger needs org:write, writes no audit row, inserts a task of type
// external with the org_id; an organization without a row gives 202 with
// 0 to a caller with the scope on every name and 403 to any other caller
// (Spec 7.2 org rule 5, Q-28). Missing wiring and a store fault give 500
// internal, and the fault leaves no task.
func TestPackageTriggerAuth(t *testing.T) {
	e := newEnv(t)
	orgID, repoID := e.Repo(t, "coderpunch/trig")
	st := &pkgStore{repos: []pkgindex.RepoRef{{ID: repoID, OrgID: orgID, FullName: "coderpunch/trig"}}}
	noSys := keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "coderpunch"})
	h := e.pkgHandler("strict", st, &gqlEngine{}, noSys, nil)

	wantError(t, do(h, "POST", "/system/v1beta1/packages/npm/lodash/jobs", "", "Bearer x"), 403, "")
	if a := e.lastAudit(t, "package-jobs.enqueue"); a.Result != "denied" || a.target() != "package:npm/lodash" {
		t.Fatalf("denied row %+v", a)
	}
	wantError(t, do(h, "POST", "/system/v1beta1/packages/npm/%ff/jobs", "", "Bearer x"), 403, "")
	if a := e.lastAudit(t, "package-jobs.enqueue"); a.Result != "denied" || a.target() != "NULL" {
		t.Fatalf("denied row of a bad path %+v, want target NULL", a)
	}

	before := len(e.audits(t, "package-jobs.enqueue"))
	w := do(h, "POST", "/api/v1beta1/orgs/CoderPunch/-/packages/npm/lodash/jobs", "", "Bearer x")
	if w.Code != http.StatusAccepted || strings.TrimSpace(w.Body.String()) != `{"matchedRepositories":1}` {
		t.Fatalf("org trigger %d %s", w.Code, w.Body.String())
	}
	calls := st.recorded()
	if c := calls[len(calls)-1]; c.scope != (pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: orgID}) {
		t.Fatalf("org scope %+v, want org %d", c.scope, orgID)
	}
	tasks := e.pkgTasks(t)
	if k := tasks[len(tasks)-1]; k.Type != "external" || k.OrgID == nil || *k.OrgID != orgID || k.Payload["requestedBy"] != "api-key:3f9c0a7e5d1b2c48" {
		t.Fatalf("org task %+v (Design choice: M5 Q-35)", k)
	}
	if n := len(e.audits(t, "package-jobs.enqueue")); n != before {
		t.Fatalf("the organization trigger wrote %d audit rows (Spec 8.3: none)", n-before)
	}

	// Spec 7.2 org rule 5.
	n := len(st.recorded())
	other := keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "nope-org"})
	wantError(t, do(e.pkgHandler("strict", st, nil, other, nil), "POST", "/api/v1beta1/orgs/nope-org/-/packages/npm/lodash/jobs", "", "Bearer x"), 403, "")
	w = do(e.pkgHandler("strict", st, nil, nil, nil), "POST", "/api/v1beta1/orgs/nope-org/-/packages/npm/lodash/jobs", "", authBearer)
	if w.Code != http.StatusAccepted || strings.TrimSpace(w.Body.String()) != `{"matchedRepositories":0}` {
		t.Fatalf("unknown org with S: %d %s, want 202 {0}", w.Code, w.Body.String())
	}
	if len(st.recorded()) != n {
		t.Fatal("the store ran for an organization without a row")
	}
	// RBAC refuses: 403.
	deny := rbacFake(func(auth.Requirement) bool { return false })
	wantError(t, do(e.pkgHandler("strict", st, nil, ghUser(), deny), "POST", "/api/v1beta1/orgs/coderpunch/-/packages/npm/lodash/jobs", "", "Bearer x"), 403, "")
	// A bad org path: 400 invalid-org-repo (Spec 7.2 org rule 4).
	wantError(t, do(h, "POST", "/api/v1beta1/orgs/a%2F%2Fb/-/packages/npm/lodash/jobs", "", "Bearer x"), 400, "invalid-org-repo")

	// Wiring and faults: 500 internal, no task.
	tasksBefore := len(e.pkgTasks(t))
	for _, p := range []string{"/system/v1beta1/packages/npm/lodash/jobs", "/api/v1beta1/orgs/coderpunch/-/packages/npm/lodash/jobs"} {
		wantError(t, do(e.pkgHandler("strict", nil, nil, nil, nil), "POST", p, "", authBearer), 500, "internal")
		bad := &pkgStore{repos: st.repos, err: errors.New("boom")}
		wantError(t, do(e.pkgHandler("strict", bad, nil, nil, nil), "POST", p, "", authBearer), 500, "internal")
	}
	if n := len(e.pkgTasks(t)); n != tasksBefore {
		t.Fatalf("%d tasks after faults", n-tasksBefore)
	}
}

// gqlPost sends a GraphQL POST with the Accept header accept.
func gqlPost(h http.Handler, target, accept string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, strings.NewReader(`{"query":"{ searchPackages { nodes { packageName } } }"}`))
	r.Host = "plumbline.lan.example"
	r.Header.Set("Authorization", authBearer)
	if accept != "" {
		r.Header.Set("Accept", accept)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(context.Background()))
	return w
}

// TestPackagesGraphQLRoutes: Spec 7.7 "Transport and limits" and "Schema
// summary": the scope comes from the path (system, the org row, the repo
// row) and the engine gets the body, the endpoint and the mode; a name
// without a row gives the empty scope to a caller with the scope on every
// name and 403 to any other caller (Spec 7.2 rule 5, Q-28); a bad org or
// orgRepo path gets 400 with a GraphqlResponse BAD_REQUEST in the
// negotiated media type (Q-23, Q-30); 401 and 403 are ErrorResponses; the
// request context has the 10 s time limit (Q-27).
func TestPackagesGraphQLRoutes(t *testing.T) {
	e := newEnv(t)
	orgID, repoID := e.Repo(t, "coderpunch/gql")
	for _, mode := range []string{"strict", "ee"} {
		g := &gqlEngine{}
		h := e.pkgHandler(mode, &pkgStore{}, g, nil, nil)
		for _, tc := range []struct {
			path  string
			ep    pkgindex.Endpoint
			scope pkgindex.Scope
		}{
			{"/system/v1beta1/packages/graphql", pkgindex.EndpointSystem, pkgindex.Scope{Kind: pkgindex.ScopeSystem}},
			{"/api/v1beta1/orgs/coderpunch/-/packages/graphql", pkgindex.EndpointOrg, pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: orgID}},
			{"/api/v1beta1/orgs/nope-org/-/packages/graphql", pkgindex.EndpointOrg, pkgindex.Scope{Kind: pkgindex.ScopeEmpty}},
			{"/api/v1beta1/repos/coderpunch/gql/-/packages/graphql", pkgindex.EndpointRepo, pkgindex.Scope{Kind: pkgindex.ScopeRepo, RepoID: repoID}},
			{"/api/v1beta1/repos/coderpunch/none/-/packages/graphql", pkgindex.EndpointRepo, pkgindex.Scope{Kind: pkgindex.ScopeEmpty}},
		} {
			w := gqlPost(h, tc.path, "")
			c, ok := g.last()
			if w.Code != 200 || !ok || c.Endpoint != tc.ep || c.Scope != tc.scope || c.Mode != mode ||
				!strings.Contains(string(c.Body), "searchPackages") {
				t.Fatalf("%s %s: %d %s, call %+v", mode, tc.path, w.Code, w.Body.String(), c)
			}
			if g.deadline <= 0 || g.deadline > PackageGraphQLTimeLimit {
				t.Fatalf("%s: deadline %v, want at most %v (Design choice: M5 Q-27)", tc.path, g.deadline, PackageGraphQLTimeLimit)
			}
		}
		// Bad paths: 400 BAD_REQUEST without data in both modes.
		n := g.count()
		for _, p := range []string{"/api/v1beta1/orgs/a%2F%2Fb/-/packages/graphql", "/api/v1beta1/repos/solo/-/packages/graphql",
			"/api/v1beta1/repos/-/x/-/packages/graphql"} {
			for _, accept := range []string{"", pkgindex.MediaTypeGraphQLResponse} {
				w := gqlPost(h, p, accept)
				want := pkgindex.ContentTypeJSON
				if accept != "" {
					want = pkgindex.ContentTypeGraphQL
				}
				if w.Code != 400 || w.Header().Get("Content-Type") != want || strings.Contains(w.Body.String(), `"data"`) ||
					!strings.Contains(w.Body.String(), `"code":"BAD_REQUEST"`) {
					t.Fatalf("%s %s Accept %q: %d %q %s", mode, p, accept, w.Code, w.Header().Get("Content-Type"), w.Body.String())
				}
			}
		}
		if g.count() != n {
			t.Fatal("the engine ran for a bad path")
		}
		// 401 without a credential (ErrorResponse, Spec 7.2).
		if w := do(h, "POST", "/system/v1beta1/packages/graphql", `{"query":"{a}"}`, ""); w.Code != 401 {
			t.Fatalf("no credential: %d", w.Code)
		}
	}

	// 403: no System on the system endpoint; a static grant for one other
	// name; RBAC refuses.
	g := &gqlEngine{}
	noSys := keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "nope-org"})
	h := e.pkgHandler("strict", &pkgStore{}, g, noSys, nil)
	for _, p := range []string{"/system/v1beta1/packages/graphql", "/api/v1beta1/orgs/nope-org/-/packages/graphql",
		"/api/v1beta1/orgs/coderpunch/-/packages/graphql", "/api/v1beta1/repos/coderpunch/gql/-/packages/graphql"} {
		wantError(t, do(h, "POST", p, `{"query":"{a}"}`, "Bearer x"), 403, "")
	}
	deny := rbacFake(func(auth.Requirement) bool { return false })
	wantError(t, do(e.pkgHandler("strict", &pkgStore{}, g, ghUser(), deny), "POST",
		"/api/v1beta1/repos/coderpunch/gql/-/packages/graphql", `{"query":"{a}"}`, "Bearer x"), 403, "")
	// repo:write on the repository is enough (Spec 8.4 row 24).
	rw := keyOf(auth.Grant{Scope: auth.ScopeRepoWrite, Org: "coderpunch", Repo: "gql"})
	if w := gqlPost(e.pkgHandler("strict", &pkgStore{}, g, rw, nil), "/api/v1beta1/repos/coderpunch/gql/-/packages/graphql", ""); w.Code != 200 {
		t.Fatalf("repo:write: %d %s", w.Code, w.Body.String())
	}
	if g.count() != 1 {
		t.Fatalf("the engine ran %d times, want 1", g.count())
	}

	// Wiring and faults (Spec 7.7 "Faults", Q-26): 500 internal.
	for _, p := range []string{"/system/v1beta1/packages/graphql", "/api/v1beta1/orgs/coderpunch/-/packages/graphql",
		"/api/v1beta1/repos/coderpunch/gql/-/packages/graphql"} {
		wantError(t, do(e.pkgHandler("strict", &pkgStore{}, nil, nil, nil), "POST", p, `{"query":"{a}"}`, authBearer), 500, "internal")
		o := testOptions(brokenPool(t), testConfig("strict"))
		o.Packages, o.PackageGraphQL = &pkgStore{}, g
		wantError(t, do(New(o), "POST", p, `{"query":"{a}"}`, authBearer), 500, "internal")
	}
}

// brokenPool is a pool whose server refuses each connection.
func brokenPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), "postgres://plumbline_api:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

// TestPackageRouteGatesAndMethods: Spec 7.1 "Necessary switches" (Design
// choice: M5 Q-32): the System package operations need master, System,
// Reporting and Packages; the others master, Reporting and Packages; each
// switch alone turns its operations off (404 api-disabled). Spec 7.7: a
// method other than POST gets 405 with Allow: POST before the switch check
// (Q-25).
func TestPackageRouteGatesAndMethods(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/gate")
	routes := []struct {
		path   string
		system bool
	}{
		{"/system/v1beta1/packages/graphql", true},
		{"/system/v1beta1/packages/npm/lodash/jobs", true},
		{"/api/v1beta1/orgs/coderpunch/-/packages/graphql", false},
		{"/api/v1beta1/repos/coderpunch/gate/-/packages/graphql", false},
		{"/api/v1beta1/orgs/coderpunch/-/packages/npm/lodash/jobs", false},
	}
	for _, sw := range []struct {
		name string
		off  func(*config.Config)
		sys  bool // the switch gates the System package operations only
	}{
		{"master", func(c *config.Config) { c.API.Enabled = false }, false},
		{"system", func(c *config.Config) { c.API.EnableSystem = false }, true},
		{"reporting", func(c *config.Config) { c.API.EnableReporting = false }, false},
		{"packages", func(c *config.Config) { c.API.BetaPackagesEnabled = false }, false},
		{"jobs", func(c *config.Config) { c.API.EnableJobs = false }, false},
		{"extension", func(c *config.Config) { c.API.EnableExtension = false }, false},
	} {
		h := e.pkgHandler("strict", &pkgStore{}, &gqlEngine{}, nil, nil, sw.off)
		for _, rt := range routes {
			off := sw.name == "master" || sw.name == "reporting" || sw.name == "packages" || (sw.sys && rt.system)
			w := do(h, "POST", rt.path, `{"query":"{a}"}`, authBearer)
			if off {
				wantError(t, w, 404, "api-disabled")
			} else if w.Code == 404 {
				t.Fatalf("%s off: %s answers 404 %s", sw.name, rt.path, w.Body.String())
			}
			for _, m := range []string{"GET", "PUT", "DELETE"} {
				w := do(h, m, rt.path, "", authBearer)
				if w.Code != 405 || w.Header().Get("Allow") != "POST" {
					t.Fatalf("%s off: %s %s: %d Allow %q (Q-25)", sw.name, m, rt.path, w.Code, w.Header().Get("Allow"))
				}
			}
		}
	}
}

// TestRepoPackagesGraphQLRule5States: Spec 7.2 org rule 5
// (repoPackagesGraphql bullet) and Spec 7.7 "Faults" (ADR-039): a removed
// repository, a repository of a removed organization and a disabled
// repository get the answers of a repository with no row. The server API
// secret, a static grant on `*` and the bypass get 200 with the empty
// scope; a caller with RBAC scopes only and a static grant on the single
// repository get 403, and the engine does not run.
func TestRepoPackagesGraphQLRule5States(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/old")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE full_name = 'coderpunch/old'`)
	e.Repo(t, "gone-org/x")
	e.Exec(t, `UPDATE plumbline.org SET removed_at = now(), installation_id = NULL WHERE name = 'gone-org'`)
	e.Repo(t, "coderpunch/off")
	e.Exec(t, `UPDATE plumbline.repo SET enabled = false, disabled_reason = 'archived' WHERE full_name = 'coderpunch/off'`)
	allow := rbacFake(func(auth.Requirement) bool { return true })
	bypass := auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 7, Login: "bob"}, "gho_bob", false,
		[]auth.Grant{{Scope: auth.ScopeOrgWrite, Org: auth.Any}})
	for _, name := range []string{"coderpunch/old", "gone-org/x", "coderpunch/off"} {
		path := "/api/v1beta1/repos/" + name + "/-/packages/graphql"
		org, repo := splitOrgRepoName(name)
		for _, tc := range []struct {
			caller string
			p      *auth.Principal
			az     auth.Authorizer
			ok     bool
		}{
			{"server secret", nil, nil, true},
			{"static grant on *", keyOf(auth.Grant{Scope: auth.ScopeRepoWrite, Org: auth.Any, Repo: auth.Any}), nil, true},
			{"bypass", bypass, allow, true},
			{"RBAC only", ghUser(), allow, false},
			{"static grant on the repository", keyOf(auth.Grant{Scope: auth.ScopeRepoWrite, Org: org, Repo: repo}), nil, false},
		} {
			g := &gqlEngine{}
			w := gqlPost(e.pkgHandler("strict", &pkgStore{}, g, tc.p, tc.az), path, "")
			if !tc.ok {
				wantError(t, w, 403, "")
				if g.count() != 0 {
					t.Fatalf("%s, %s: the engine ran", name, tc.caller)
				}
				continue
			}
			c, ran := g.last()
			if w.Code != 200 || !ran || c.Scope != (pkgindex.Scope{Kind: pkgindex.ScopeEmpty}) {
				t.Fatalf("%s, %s: %d %s, call %+v; want 200 with the empty scope (Spec 7.2 org rule 5)",
					name, tc.caller, w.Code, w.Body.String(), c)
			}
		}
	}
}

// gqlErrors returns plumbline_graphql_requests_total{endpoint, result="error"}
// of the options o.
func gqlErrors(o Options, ep pkgindex.Endpoint) float64 {
	return testutil.ToFloat64(o.Metrics.API.GraphQLRequests.WithLabelValues(string(ep), "error"))
}

// TestPackagesGraphQLErrorMetric: Spec 10.4.7
// plumbline_graphql_requests_total: result error counts BAD_REQUEST and a
// fault before the operation (500) of the requests after the
// authentication, the API switches and the body limit. The handler counts
// the 400 BAD_REQUEST of a bad org or orgRepo path (Spec 7.2 org rule 4,
// rule 5; M5 Q-23) and the 500 of the scope lookup and the connection check
// (Spec 7.7 "Faults"); a 403 is an authorization outcome and does not count.
func TestPackagesGraphQLErrorMetric(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/gqlm")
	o := testOptions(e.API, testConfig("strict"))
	o.Packages, o.PackageGraphQL = &pkgStore{}, &gqlEngine{}
	h := New(o)
	for _, tc := range []struct {
		path string
		ep   pkgindex.Endpoint
	}{
		{"/api/v1beta1/orgs/a%2F%2Fb/-/packages/graphql", pkgindex.EndpointOrg},
		{"/api/v1beta1/repos/solo/-/packages/graphql", pkgindex.EndpointRepo},
	} {
		before := gqlErrors(o, tc.ep)
		if w := gqlPost(h, tc.path, ""); w.Code != 400 {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body.String())
		}
		if got := gqlErrors(o, tc.ep) - before; got != 1 {
			t.Fatalf("%s: error count +%v, want +1 (Spec 10.4.7 BAD_REQUEST)", tc.path, got)
		}
	}

	// A scope lookup or connection fault: 500 internal, counted.
	ob := testOptions(brokenPool(t), testConfig("strict"))
	ob.Packages, ob.PackageGraphQL = &pkgStore{}, &gqlEngine{}
	hb := New(ob)
	for _, tc := range []struct {
		path string
		ep   pkgindex.Endpoint
	}{
		{"/system/v1beta1/packages/graphql", pkgindex.EndpointSystem},
		{"/api/v1beta1/orgs/coderpunch/-/packages/graphql", pkgindex.EndpointOrg},
		{"/api/v1beta1/repos/coderpunch/gqlm/-/packages/graphql", pkgindex.EndpointRepo},
	} {
		before := gqlErrors(ob, tc.ep)
		wantError(t, gqlPost(hb, tc.path, ""), 500, "internal")
		if got := gqlErrors(ob, tc.ep) - before; got != 1 {
			t.Fatalf("%s: error count +%v, want +1 (Spec 10.4.7: a fault before the operation)", tc.path, got)
		}
	}

	// 403 of rule 5 (a grant on one unknown name): not counted.
	of := testOptions(e.API, testConfig("strict"))
	of.Packages, of.PackageGraphQL = &pkgStore{}, &gqlEngine{}
	of.Authenticator = seamAuth{p: keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "nope-org"})}
	before := gqlErrors(of, pkgindex.EndpointOrg)
	wantError(t, gqlPost(New(of), "/api/v1beta1/orgs/nope-org/-/packages/graphql", ""), 403, "")
	if got := gqlErrors(of, pkgindex.EndpointOrg) - before; got != 0 {
		t.Fatalf("a 403 counted %v errors, want 0", got)
	}
}

// TestPackagesGraphQLTimeLimitFromStart: Spec 7.7 "Time limit": 10 s for
// each request from the start of the handler; before the operation starts,
// the expiry gives 500 internal. An authorization that takes longer than
// the limit (on the clock of the handler) leaves no time: the answer is 500
// internal, the engine does not run, and the fault counts as an error
// (Spec 10.4.7).
func TestPackagesGraphQLTimeLimitFromStart(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/slow")
	var offset atomic.Int64
	slow := checkAuthz{check: func(*auth.Principal, auth.Requirement) error {
		offset.Add(int64(PackageGraphQLTimeLimit + time.Second))
		return nil
	}}
	for _, tc := range []struct {
		path string
		ep   pkgindex.Endpoint
	}{
		{"/api/v1beta1/orgs/coderpunch/-/packages/graphql", pkgindex.EndpointOrg},
		{"/api/v1beta1/repos/coderpunch/slow/-/packages/graphql", pkgindex.EndpointRepo},
	} {
		cfg := testConfig("strict")
		cfg.RBAC.Enabled = true
		o := testOptions(e.API, cfg)
		g := &gqlEngine{}
		o.Packages, o.PackageGraphQL = &pkgStore{}, g
		o.Authenticator, o.Authorizer = seamAuth{p: ghUser()}, slow
		o.Now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		before := gqlErrors(o, tc.ep)
		wantError(t, gqlPost(New(o), tc.path, ""), 500, "internal")
		if g.count() != 0 {
			t.Fatalf("%s: the engine ran after the time limit", tc.path)
		}
		if got := gqlErrors(o, tc.ep) - before; got != 1 {
			t.Fatalf("%s: error count +%v, want +1", tc.path, got)
		}
	}
}

// TestPackageSegmentDecodedOneTime: Spec 7.2 rule 1 ("It decodes each
// segment one time") and Spec 7.7 "Package job trigger" step 1: an escaped
// percent stays a percent (a%2540b is a%40b, not a@b), and a raw '+' in a
// path segment is a literal '+' (path decoding, not query decoding: deb
// libstdc++6). The store and the System audit target get the decoded
// value, on the System and the organization route.
func TestPackageSegmentDecodedOneTime(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/dec")
	st := &pkgStore{}
	h := e.pkgHandler("strict", st, &gqlEngine{}, nil, nil)
	for _, tc := range []struct{ ds, escaped, want string }{
		{"npm", "a%2540b", "a%40b"},
		{"deb", "libstdc++6", "libstdc++6"},
		{"deb", "libstdc%2B%2B6", "libstdc++6"},
	} {
		if got, err := decodePackageSegment(tc.escaped, "packageName"); err != nil || got != tc.want {
			t.Fatalf("decodePackageSegment(%q) = %q, %v; want %q", tc.escaped, got, err, tc.want)
		}
		for _, base := range []string{"/system/v1beta1/packages/", "/api/v1beta1/orgs/coderpunch/-/packages/"} {
			w := do(h, "POST", base+tc.ds+"/"+tc.escaped+"/jobs", "", authBearer)
			if w.Code != http.StatusAccepted {
				t.Fatalf("%s%s: %d %s", base, tc.escaped, w.Code, w.Body.String())
			}
			calls := st.recorded()
			if f := calls[len(calls)-1].trigger; f.Datasource != tc.ds || f.PackageName != tc.want {
				t.Fatalf("%s%s: filter %+v, want packageName %q (Spec 7.2 rule 1)", base, tc.escaped, f, tc.want)
			}
			if strings.HasPrefix(base, "/system/") {
				if a := e.lastAudit(t, "package-jobs.enqueue"); a.target() != "package:"+tc.ds+"/"+tc.want {
					t.Fatalf("%s: audit target %q, want package:%s/%s", tc.escaped, a.target(), tc.ds, tc.want)
				}
			}
		}
	}
}

// failAfterAdd is a queue.Tasks that runs the real Add and then fails, as
// a fault after the task insert (a later audit write or the commit) would.
type failAfterAdd struct {
	queue.Tasks
	nilTx atomic.Bool
}

func (f *failAfterAdd) Add(ctx context.Context, tx pgx.Tx, t queue.NewTask) (string, bool, error) {
	if tx == nil {
		f.nilTx.Store(true)
	}
	if _, _, err := f.Tasks.Add(ctx, tx, t); err != nil {
		return "", false, err
	}
	return "", false, errors.New("a fault after the task insert")
}

// TestPackageJobsTaskInTransaction: Spec 7.7 "Package job trigger" steps 2
// and 3 (M5 plan G3 item 1): the task insert runs in the transaction of
// the count, so a fault after the insert gives 500 internal and leaves no
// package-fanout task and no ok row, on the System and the organization
// route. The fault comes before the audit write; the rule that the ok row
// commits with the task has its own test,
// TestPackageJobsAuditInTaskTransaction.
func TestPackageJobsTaskInTransaction(t *testing.T) {
	e := newEnv(t)
	orgID, repoID := e.Repo(t, "coderpunch/txn")
	st := &pkgStore{repos: []pkgindex.RepoRef{{ID: repoID, OrgID: orgID, FullName: "coderpunch/txn"}}}
	for _, p := range []string{"/system/v1beta1/packages/npm/txn-pkg/jobs", "/api/v1beta1/orgs/coderpunch/-/packages/npm/txn-pkg/jobs"} {
		o := testOptions(e.API, testConfig("strict"))
		ft := &failAfterAdd{Tasks: o.Tasks}
		o.Tasks, o.Packages, o.PackageGraphQL = ft, st, &gqlEngine{}
		tasksBefore, oksBefore := len(e.pkgTasks(t)), e.auditResults(t, "package-jobs.enqueue")[auditOK]
		wantError(t, do(New(o), "POST", p, "", authBearer), 500, "internal")
		if ft.nilTx.Load() {
			t.Fatalf("%s: Tasks.Add ran without the transaction (Spec 7.7)", p)
		}
		if n := len(e.pkgTasks(t)); n != tasksBefore {
			t.Fatalf("%s: %d package-fanout tasks committed after the fault, want 0", p, n-tasksBefore)
		}
		if oks := e.auditResults(t, "package-jobs.enqueue")[auditOK]; oks != oksBefore {
			t.Fatalf("%s: %d ok rows after the fault, want 0", p, oks-oksBefore)
		}
	}
}

// refuseEnqueueOK makes the database refuse each commit of an ok row of
// package-jobs.enqueue, for the faults of an audit write: with deferred
// false, a BEFORE INSERT trigger on plumbline.audit_log fails the insert of
// the row; with deferred true, a deferred constraint trigger fails the
// commit of the transaction that inserted it. The denied and failed rows
// still go in.
func (e *env) refuseEnqueueOK(t *testing.T, deferred bool) {
	t.Helper()
	e.Exec(t, `CREATE FUNCTION plumbline.test_refuse_enqueue_ok() RETURNS trigger LANGUAGE plpgsql
AS $$BEGIN RAISE EXCEPTION 'the ok row of package-jobs.enqueue is refused by the test'; END$$`)
	when := `FOR EACH ROW WHEN (NEW.action = 'package-jobs.enqueue' AND NEW.result = 'ok')
EXECUTE FUNCTION plumbline.test_refuse_enqueue_ok()`
	if deferred {
		e.Exec(t, `CREATE CONSTRAINT TRIGGER test_refuse_enqueue_ok AFTER INSERT ON plumbline.audit_log
DEFERRABLE INITIALLY DEFERRED `+when)
		return
	}
	e.Exec(t, `CREATE TRIGGER test_refuse_enqueue_ok BEFORE INSERT ON plumbline.audit_log `+when)
}

// TestPackageJobsAuditInTaskTransaction: Spec 7.7 "Package job trigger"
// (Audit: "enqueueSystemPackageJobs writes package-jobs.enqueue with the
// result ok in the transaction of the task insert, also for 0 matches")
// and Spec 8.3 (package-jobs.enqueue; Design choice: M5 Q-34). The ok row
// commits with the task or neither commits. When the insert of the ok row
// fails, or the commit after it fails, the System REST route answers 500
// internal and the System scope Run of the Packages screen
// (Service.EnqueuePackageJobs, Spec 8.6) returns the error. Neither leaves
// a package-fanout task, and each writes one failed row with the code
// internal in its own transaction (Spec 8.3 "failed"). With 0 matches the
// ok row is still part of the transaction: its fault gives 500 too.
func TestPackageJobsAuditInTaskTransaction(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deferred bool
	}{
		{"the insert of the ok row fails", false},
		{"the commit after the ok row fails", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			orgID, repoID := e.Repo(t, "coderpunch/audit")
			one := []pkgindex.RepoRef{{ID: repoID, OrgID: orgID, FullName: "coderpunch/audit"}}
			e.refuseEnqueueOK(t, tc.deferred)
			sys := uiUser(auth.ActorKindOIDC, true)
			for _, p := range []struct {
				name, actor string
				repos       []pkgindex.RepoRef
				run         func(t *testing.T, st *pkgStore)
			}{
				{"REST", auth.KindServerSecret, one, func(t *testing.T, st *pkgStore) {
					h := e.pkgHandler("strict", st, &gqlEngine{}, nil, nil)
					wantError(t, do(h, "POST", "/system/v1beta1/packages/npm/audit-pkg/jobs", "", authBearer), 500, "internal")
				}},
				{"Service", sys.Subject, one, func(t *testing.T, st *pkgStore) {
					n, err := pkgService(e, st).EnqueuePackageJobs(context.Background(), sys, "",
						pkgindex.TriggerFilter{Datasource: "npm", PackageName: "audit-pkg"}, "ui-req-audit")
					if err == nil {
						t.Fatalf("the Run gave %d matches without its ok row, want an error", n)
					}
				}},
				// 0 matches: no task to lose, but the ok row is still required.
				{"REST with 0 matches", auth.KindServerSecret, nil, func(t *testing.T, st *pkgStore) {
					h := e.pkgHandler("strict", st, &gqlEngine{}, nil, nil)
					wantError(t, do(h, "POST", "/system/v1beta1/packages/npm/audit-pkg/jobs", "", authBearer), 500, "internal")
				}},
			} {
				t.Run(p.name, func(t *testing.T) {
					tasksBefore, before := len(e.pkgTasks(t)), e.auditResults(t, "package-jobs.enqueue")
					p.run(t, &pkgStore{repos: p.repos})
					if n := len(e.pkgTasks(t)); n != tasksBefore {
						t.Fatalf("%d package-fanout tasks committed without their ok row, want 0 (Spec 7.7 Audit)", n-tasksBefore)
					}
					after := e.auditResults(t, "package-jobs.enqueue")
					if after[auditFailed] != before[auditFailed]+1 || after[auditOK] != before[auditOK] {
						t.Fatalf("audit rows %v, before %v; want one more failed row and no ok row", after, before)
					}
					a := e.lastAudit(t, "package-jobs.enqueue")
					if a.Result != auditFailed || a.target() != "package:npm/audit-pkg" || a.Actor != p.actor ||
						a.Details["code"] != "internal" {
						t.Fatalf("failed row %+v (Spec 8.3)", a)
					}
				})
			}
		})
	}
}
