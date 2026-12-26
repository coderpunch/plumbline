// Package gql holds test CT-06 (Spec 13.2): the GraphQL conformance of the
// Package API (Spec 7.7). It compares the introspection result of the three
// endpoints with the MIT SDL files, runs the example queries of
// third_party/mend/package-api.md against the seeded data set of
// internal/conformance/ctenv (Spec 7.11 step 2), and checks the limits, the
// pagination, the media types and both compatibility modes. Each
// GraphqlResponse is validated against the OA schema GraphqlResponse.
//
// The suite runs against two targets with the same cases:
//   - role: the handler of port 8080 built by the builder of plumbline-api
//     (ctenv.Handler, Spec 7.11 step 1), with the server secret;
//   - engine: the engine of package pkgapi on the real index store and the
//     seeded database, behind a small adapter that resolves the scope from
//     the path as restapi does. It shows the engine and the store alone.
//
// The database tests skip without the build tag integration (Spec 13.1.5).
package gql

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/gqlschema"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/conformance/openapi"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/pkgapi"
	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// The paths of the three GraphQL operations (Spec 7.3.1 rows 5, 23, 24).
const (
	pathSystem = "/system/v1beta1/packages/graphql"
	pathOrg    = "/api/v1beta1/orgs/coderpunch/-/packages/graphql"
	pathRepo   = "/api/v1beta1/repos/coderpunch/reported/-/packages/graphql"
	grj        = "application/graphql-response+json"
)

// target builds the handler of one mode with a change of the configuration.
type target struct {
	name    string
	auth    string
	handler func(t *testing.T, mode harness.Mode, mod func(*config.Config)) http.Handler
}

func roleTarget(e *ctenv.Env) target {
	return target{name: "role", auth: e.Creds.Secret, handler: func(t *testing.T, mode harness.Mode, mod func(*config.Config)) http.Handler {
		return e.Handler(t, ctenv.Options{Mode: mode, Mod: mod})
	}}
}

func engineTarget(e *ctenv.Env) target {
	return target{name: "engine", handler: func(t *testing.T, mode harness.Mode, mod func(*config.Config)) http.Handler {
		t.Helper()
		cfg := e.Config(mode)
		if mod != nil {
			mod(cfg)
		}
		am, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
		if err != nil {
			t.Fatal(err)
		}
		s, err := pkgapi.New(pkgapi.Options{Store: pkgindex.New(), Acquire: pkgapi.PoolAcquire(e.API),
			MaxDepth: cfg.API.GraphQL.MaxDepth, MaxCost: cfg.API.GraphQL.MaxCost, Requests: am.GraphQLRequests})
		if err != nil {
			t.Fatal(err)
		}
		return &engineAdapter{e: e, s: s, mode: string(mode)}
	}}
}

// engineAdapter resolves the scope from the path, as restapi does after the
// authentication (Spec 7.7 "Schema summary"), and calls the engine.
type engineAdapter struct {
	e    *ctenv.Env
	s    *pkgapi.Server
	mode string
}

func (a *engineAdapter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p := r.URL.Path
	call := pkgindex.GraphQLCall{Body: body, Mode: a.mode}
	lookup := func(sql, name string) (int64, bool) {
		var id int64
		err := a.e.API.QueryRow(r.Context(), sql, name).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			http.Error(w, err.Error(), 500)
			return 0, false
		}
		return id, true
	}
	switch {
	case p == pathSystem:
		call.Endpoint, call.Scope = pkgindex.EndpointSystem, pkgindex.Scope{Kind: pkgindex.ScopeSystem}
	case strings.HasPrefix(p, "/api/v1beta1/orgs/") && strings.HasSuffix(p, "/-/packages/graphql"):
		call.Endpoint, call.Scope = pkgindex.EndpointOrg, pkgindex.Scope{Kind: pkgindex.ScopeEmpty}
		name := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1beta1/orgs/"), "/-/packages/graphql")
		if id, ok := lookup(`SELECT id FROM plumbline.org WHERE name = $1`, name); ok {
			call.Scope = pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: id}
		}
	case strings.HasPrefix(p, "/api/v1beta1/repos/") && strings.HasSuffix(p, "/-/packages/graphql"):
		call.Endpoint, call.Scope = pkgindex.EndpointRepo, pkgindex.Scope{Kind: pkgindex.ScopeEmpty}
		name := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1beta1/repos/"), "/-/packages/graphql")
		if id, ok := lookup(`SELECT id FROM plumbline.repo WHERE full_name = $1`, name); ok {
			call.Scope = pkgindex.Scope{Kind: pkgindex.ScopeRepo, RepoID: id}
		}
	default:
		http.NotFound(w, r)
		return
	}
	a.s.Serve(w, r, call)
}

// TestCT06 is CT-06 on the handler that the builder of plumbline-api makes
// (Spec 7.11 step 1).
func TestCT06(t *testing.T) {
	e := ctenv.New(t)
	run(t, e, roleTarget(e))
}

// TestCT06Engine is CT-06 on the engine and the index store alone.
func TestCT06Engine(t *testing.T) {
	e := ctenv.New(t)
	run(t, e, engineTarget(e))
}

func run(t *testing.T, e *ctenv.Env, tg target) {
	doc := harness.Load(t, filepath.Join(harness.MendDir(t), "openapi-enterprise.yaml"))
	for _, mode := range []harness.Mode{harness.ModeStrict, harness.ModeEE} {
		t.Run(string(mode), func(t *testing.T) {
			s := &suite{t: t, e: e, tg: tg, mode: mode, doc: doc, h: tg.handler(t, mode, nil)}
			t.Run("introspection", s.introspection)
			t.Run("examples", s.examples)
			t.Run("oa examples", s.oaExamples)
			t.Run("scope", s.scope)
			t.Run("limits", s.limits)
			t.Run("pagination", s.pagination)
			t.Run("request errors", s.requestErrors)
		})
	}
}

type suite struct {
	t    *testing.T
	e    *ctenv.Env
	tg   target
	mode harness.Mode
	doc  *openapi.Doc
	h    http.Handler
}

type answer struct {
	code  int
	ctype string
	body  string
	data  json.RawMessage
	errs  []struct {
		Message    string         `json:"message"`
		Extensions map[string]any `json:"extensions"`
	}
	hasData bool
}

func (a answer) code0() string {
	if len(a.errs) == 0 {
		return ""
	}
	c, _ := a.errs[0].Extensions["code"].(string)
	return c
}

func (s *suite) request(path, accept string, body io.Reader) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, body)
	if s.tg.auth != "" {
		r.Header.Set("Authorization", s.tg.auth)
	}
	r.Header.Set("Content-Type", "application/json")
	if accept != "" {
		r.Header.Set("Accept", accept)
	}
	return r
}

// post sends a GraphqlRequest and validates the answer: a GraphqlResponse
// that passes the OA schema, without the member extensions (Spec 7.11 step
// 7), with the negotiated media type (Spec 7.7).
func (s *suite) post(t *testing.T, h http.Handler, path, accept string, req map[string]any) answer {
	t.Helper()
	b, _ := json.Marshal(req)
	return s.postRaw(t, h, path, accept, string(b))
}

func (s *suite) postRaw(t *testing.T, h http.Handler, path, accept, body string) answer {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, s.request(path, accept, strings.NewReader(body)))
	a := answer{code: w.Code, ctype: w.Header().Get("Content-Type"), body: w.Body.String()}
	want := "application/json; charset=utf-8"
	if strings.Contains(accept, grj) {
		want = grj + "; charset=utf-8"
	}
	if a.ctype != want {
		t.Fatalf("%s: Content-Type %q, want %q (status %d %s)", path, a.ctype, want, a.code, harness.Truncate(a.body))
	}
	if r := s.doc.ValidateJSON(openapi.SchemaRef("GraphqlResponse"), w.Body.Bytes()); !r.OK() {
		t.Fatalf("%s: the answer does not pass GraphqlResponse: %v: %s", path, r.Problems, harness.Truncate(a.body))
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["extensions"]; ok {
		t.Fatalf("%s: GraphqlResponse with the member extensions: %s", path, a.body)
	}
	a.data, a.hasData = raw["data"]
	if e, ok := raw["errors"]; ok {
		if err := json.Unmarshal(e, &a.errs); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

// ok posts a query that must succeed: 200, data, no errors.
func (s *suite) ok(t *testing.T, path string, req map[string]any) json.RawMessage {
	t.Helper()
	a := s.post(t, s.h, path, "", req)
	if a.code != http.StatusOK || len(a.errs) > 0 || !a.hasData {
		t.Fatalf("%s: %d %s", path, a.code, harness.Truncate(a.body))
	}
	return a.data
}

// FR-PKG-003, Spec 7.7 "Schema summary", Spec 7.11 step 6: the
// introspection result of each endpoint equals its SDL file, with both
// media types.
func (s *suite) introspection(t *testing.T) {
	for _, c := range []struct{ path, sdl string }{
		{pathSystem, "packages.graphql"}, {pathOrg, "packages.graphql"}, {pathRepo, "repository-packages.graphql"},
	} {
		want, err := gqlschema.LoadSDL(filepath.Join(harness.MendDir(t), c.sdl))
		if err != nil {
			t.Fatal(err)
		}
		for _, accept := range []string{"", grj} {
			got, err := gqlschema.Introspect(s.h, func(body io.Reader) *http.Request { return s.request(c.path, accept, body) })
			if err != nil {
				t.Fatalf("%s %q: %v", c.path, accept, err)
			}
			if d := gqlschema.Diff(want, got); len(d) > 0 {
				t.Errorf("%s %q differs from %s:\n%s", c.path, accept, c.sdl, strings.Join(d, "\n"))
			}
		}
	}
}

// The example queries of third_party/mend/package-api.md (PKG:L60-L345),
// with the values of the seed (FR-PKG-004, FR-PKG-005).
func (s *suite) examples(t *testing.T) {
	// GraphQL introspection (PKG:L65-L106).
	got := s.ok(t, pathOrg, map[string]any{"query": "{\n  __schema {\n    queryType {\n      fields {\n        name\n      }\n    }\n  }\n}\n"})
	jsonEqual(t, "introspection example", got, `{"__schema":{"queryType":{"fields":[{"name":"searchPackages"},{"name":"searchUsages"}]}}}`)

	// Find a package (PKG:L112-L170): the variable of the example finds
	// nothing in the seed; "LOD" finds the two lodash triples.
	const find = `query Packages($nameContains: String) {
  searchPackages(packageNameContains: $nameContains, first: 50) {
    nodes {
      datasource
      packageName
      registryUrl
    }
    pageInfo {
      hasNextPage
      endCursor
    }
  }
}`
	got = s.ok(t, pathSystem, map[string]any{"query": find, "variables": map[string]any{"nameContains": "go"}})
	jsonEqual(t, "find a package (go)", got, `{"searchPackages":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`)
	got = s.ok(t, pathSystem, map[string]any{"query": find, "variables": map[string]any{"nameContains": "LOD"}})
	var pk struct {
		SearchPackages struct {
			Nodes    []map[string]string
			PageInfo struct {
				HasNextPage bool
				EndCursor   *string
			}
		}
	}
	mustUnmarshal(t, got, &pk)
	if fmt.Sprint(pk.SearchPackages.Nodes) != "[map[datasource:npm packageName:lodash registryUrl:__unknown__] map[datasource:npm packageName:lodash registryUrl:https://registry.npmjs.org]]" ||
		pk.SearchPackages.PageInfo.HasNextPage || pk.SearchPackages.PageInfo.EndCursor == nil {
		t.Errorf("find a package (LOD): %s", got)
	}

	// Inspect usages and updates (PKG:L183-L298): the usages of lodash in
	// the organization, without the disabled, the removed repository and
	// the disabled organization.
	got = s.ok(t, pathOrg, map[string]any{"query": usagesExample, "variables": map[string]any{"datasource": "npm", "packageName": "lodash", "after": nil}})
	var us usagesPage
	mustUnmarshal(t, got, &us)
	want := `[{coderpunch/reported lodash package.json ^4.17.20 [{patch ^4.17.21 renovate/lodash-4.x pr-edited} {major ^4.17.21 renovate/major-lodash pending}]} ` +
		`{coderpunch/reported lodash package.json ^4.17.20 []} {coderpunch/status-activated lodash web/package.json ^4.17.20 []}]`
	if g := us.String(); g != want || us.SearchUsages.PageInfo.HasNextPage {
		t.Errorf("inspect usages:\n got %s\nwant %s", g, want)
	}

	// Inspect one repository (PKG:L314-L373).
	got = s.ok(t, pathRepo, map[string]any{"query": `{
  searchUsages(first: 50) {
    nodes {
      datasource
      packageName
      packageFilePath
      currentValue
    }
    pageInfo {
      hasNextPage
      endCursor
    }
  }
}`})
	var repo struct {
		SearchUsages struct{ Nodes []map[string]string }
	}
	mustUnmarshal(t, got, &repo)
	var names []string
	for _, n := range repo.SearchUsages.Nodes {
		names = append(names, n["datasource"]+"/"+n["packageName"]+"@"+n["packageFilePath"])
	}
	if g := strings.Join(names, " "); g != "npm/lodash@package.json npm/lodash@package.json npm/request@package.json npm/node-sass@package.json" {
		t.Errorf("inspect one repository: %s", g)
	}

	// The fields of the Usage table (Spec 7.7): replacement, deprecated,
	// abandoned and the timestamps.
	got = s.ok(t, pathSystem, map[string]any{"query": `{ searchUsages(packageNameContains: "-", first: 10) { nodes { packageName abandoned } }
		d: searchUsages(deprecated: true) { nodes { packageName deprecated deprecationMessage } }
		r: searchUsages(replacementAvailable: true) { nodes { packageName replacement { newName } indexedAt } } }`})
	var f struct {
		SearchUsages struct{ Nodes []map[string]any }
		D, R         struct{ Nodes []map[string]any }
	}
	mustUnmarshal(t, got, &f)
	if fmt.Sprint(f.SearchUsages.Nodes) != "[map[abandoned:<nil> packageName:node-sass] map[abandoned:true packageName:left-pad]]" ||
		fmt.Sprint(f.D.Nodes) != "[map[deprecated:true deprecationMessage:request has been deprecated packageName:request]]" ||
		len(f.R.Nodes) != 1 || fmt.Sprint(f.R.Nodes[0]["replacement"]) != "map[newName:sass]" {
		t.Errorf("usage fields: %s", got)
	}
	if len(f.R.Nodes) == 1 {
		if at, _ := f.R.Nodes[0]["indexedAt"].(string); len(at) != len("2006-01-02T15:04:05.000Z") || !strings.HasSuffix(at, "Z") {
			t.Errorf("indexedAt %q is not the form of Spec 7.2", at)
		}
	}
}

// oaExample returns the value of an example of a request body of the EE
// OpenAPI document (a full GraphqlRequest: query, variables, operationName),
// so that the test cannot drift from the document.
func (s *suite) oaExample(t *testing.T, body, name string) map[string]any {
	t.Helper()
	v, err := s.doc.Node("#/components/requestBodies/" + body + "/content/application~1json/examples/" + name + "/value")
	if err != nil {
		t.Fatal(err)
	}
	m, ok := v.(map[string]any)
	if !ok || m["query"] == nil || m["operationName"] == nil {
		t.Fatalf("example %s/%s is not a GraphqlRequest with operationName: %v", body, name, v)
	}
	return m
}

// The examples of the request bodies PackageGraphqlQuery (searchPackages,
// searchUsages) and RepositoryPackageGraphqlQuery (repositoryUsages) of the
// EE OpenAPI document (OA:L2060-L2106), sent as full request bodies with
// both media types (Spec 13.2 CT-06 "Run the EE example queries"; FR-PKG-004,
// M5 plan G2 item 4). They use operationName, first and after: null as
// variables, updateState.prNumber and, on the repository endpoint,
// registryUrl and baseBranch. postRaw checks each answer against the OA
// schema GraphqlResponse without the member extensions.
func (s *suite) oaExamples(t *testing.T) {
	send := func(t *testing.T, path, accept string, req map[string]any) json.RawMessage {
		t.Helper()
		a := s.post(t, s.h, path, accept, req)
		if a.code != http.StatusOK || len(a.errs) > 0 || !a.hasData {
			t.Fatalf("%s %q: %d %s", path, accept, a.code, harness.Truncate(a.body))
		}
		return a.data
	}
	packages := s.oaExample(t, "PackageGraphqlQuery", "searchPackages")
	usages := s.oaExample(t, "PackageGraphqlQuery", "searchUsages")
	repoUsages := s.oaExample(t, "RepositoryPackageGraphqlQuery", "repositoryUsages")
	for _, accept := range []string{"", grj} {
		for _, path := range []string{pathSystem, pathOrg} {
			// searchPackages: the two lodash triples of the seed.
			got := send(t, path, accept, packages)
			var pk struct {
				SearchPackages struct {
					Nodes    []map[string]string
					PageInfo struct {
						HasNextPage bool
						EndCursor   *string
					}
				}
			}
			mustUnmarshal(t, got, &pk)
			if fmt.Sprint(pk.SearchPackages.Nodes) != "[map[datasource:npm packageName:lodash registryUrl:__unknown__] map[datasource:npm packageName:lodash registryUrl:https://registry.npmjs.org]]" ||
				pk.SearchPackages.PageInfo.HasNextPage || pk.SearchPackages.PageInfo.EndCursor == nil {
				t.Errorf("OA searchPackages %s %q: %s", path, accept, got)
			}

			// searchUsages: the usages of lodash with the update targets;
			// prNumber is set for the target with a pull request only.
			got = send(t, path, accept, usages)
			var us struct {
				SearchUsages struct {
					Nodes []struct {
						Repository    struct{ FullName string }
						DepName       string
						CurrentValue  string
						UpdateTargets []struct {
							UpdateType, ToValue string
							UpdateState         struct {
								BranchName string
								PRNumber   *int `json:"prNumber"`
								State      string
							}
						}
					}
					PageInfo struct{ HasNextPage bool }
				}
			}
			mustUnmarshal(t, got, &us)
			var parts []string
			for _, n := range us.SearchUsages.Nodes {
				var ts []string
				for _, x := range n.UpdateTargets {
					pr := "null"
					if x.UpdateState.PRNumber != nil {
						pr = fmt.Sprint(*x.UpdateState.PRNumber)
					}
					ts = append(ts, fmt.Sprintf("{%s %s %s %s %s}", x.UpdateType, x.ToValue, x.UpdateState.BranchName, pr, x.UpdateState.State))
				}
				parts = append(parts, fmt.Sprintf("{%s %s %s [%s]}", n.Repository.FullName, n.DepName, n.CurrentValue, strings.Join(ts, " ")))
			}
			want := "{coderpunch/reported lodash ^4.17.20 [{patch ^4.17.21 renovate/lodash-4.x 12 pr-edited} {major ^4.17.21 renovate/major-lodash null pending}]} " +
				"{coderpunch/reported lodash ^4.17.20 []} {coderpunch/status-activated lodash ^4.17.20 []}"
			if g := strings.Join(parts, " "); g != want || us.SearchUsages.PageInfo.HasNextPage {
				t.Errorf("OA searchUsages %s %q:\n got %s\nwant %s", path, accept, g, want)
			}
		}

		// repositoryUsages: the usages of coderpunch/reported with the
		// registry URL and the base branch.
		got := send(t, pathRepo, accept, repoUsages)
		var ru struct {
			SearchUsages struct {
				Nodes    []map[string]string
				PageInfo struct{ HasNextPage bool }
			}
		}
		mustUnmarshal(t, got, &ru)
		var rows []string
		for _, n := range ru.SearchUsages.Nodes {
			rows = append(rows, fmt.Sprintf("%s/%s@%s:%s registry=%s dep=%s value=%s", n["datasource"], n["packageName"],
				n["baseBranch"], n["packageFilePath"], n["registryUrl"], n["depName"], n["currentValue"]))
		}
		want := "npm/lodash@main:package.json registry=__unknown__ dep=lodash value=^4.17.20|" +
			"npm/lodash@develop:package.json registry=__unknown__ dep=lodash value=^4.17.20|" +
			"npm/request@main:package.json registry=__unknown__ dep=request value=^4.17.20|" +
			"npm/node-sass@main:package.json registry=__unknown__ dep=node-sass value=^4.17.20"
		if g := strings.Join(rows, "|"); g != want || ru.SearchUsages.PageInfo.HasNextPage {
			t.Errorf("OA repositoryUsages %q:\n got %s\nwant %s", accept, g, want)
		}
	}
}

const usagesExample = `query Usages($datasource: String, $packageName: String, $after: String) {
  searchUsages(
    datasource: $datasource
    packageName: $packageName
    first: 50
    after: $after
  ) {
    nodes {
      repository {
        fullName
      }
      depName
      packageFilePath
      currentValue
      updateTargets {
        updateType
        toValue
        updateState {
          branchName
          state
        }
      }
    }
    pageInfo {
      hasNextPage
      endCursor
    }
  }
}`

type usagesPage struct {
	SearchUsages struct {
		Nodes []struct {
			Repository      struct{ FullName string }
			DepName         string
			PackageFilePath string
			CurrentValue    string
			UpdateTargets   []struct {
				UpdateType, ToValue string
				UpdateState         struct{ BranchName, State string }
			}
		}
		PageInfo struct {
			HasNextPage bool
			EndCursor   *string
		}
	}
}

func (u usagesPage) String() string {
	var parts []string
	for _, n := range u.SearchUsages.Nodes {
		var ts []string
		for _, x := range n.UpdateTargets {
			ts = append(ts, fmt.Sprintf("{%s %s %s %s}", x.UpdateType, x.ToValue, x.UpdateState.BranchName, x.UpdateState.State))
		}
		parts = append(parts, fmt.Sprintf("{%s %s %s %s [%s]}", n.Repository.FullName, n.DepName, n.PackageFilePath, n.CurrentValue, strings.Join(ts, " ")))
	}
	return "[" + strings.Join(parts, " ") + "]"
}

// FR-PKG-004, Spec 7.7 "Schema summary": the scope comes from the path; no
// argument changes it.
func (s *suite) scope(t *testing.T) {
	a := s.post(t, s.h, pathOrg, "", map[string]any{"query": `{ searchUsages(repository: "coderpunch/reported") { nodes { packageName } } }`})
	if a.code0() != "GRAPHQL_VALIDATION_FAILED" || a.hasData {
		t.Errorf("a scope argument: %d %s", a.code, harness.Truncate(a.body))
	}
	got := s.ok(t, "/api/v1beta1/repos/coderpunch/status-activated/-/packages/graphql", map[string]any{"query": "{ searchUsages { nodes { repository { fullName } packageName } } }"})
	var us struct {
		SearchUsages struct {
			Nodes []struct {
				Repository  struct{ FullName string }
				PackageName string
			}
		}
	}
	mustUnmarshal(t, got, &us)
	var names []string
	for _, n := range us.SearchUsages.Nodes {
		names = append(names, n.Repository.FullName+":"+n.PackageName)
	}
	if g := strings.Join(names, " "); g != "coderpunch/status-activated:lodash coderpunch/status-activated:left-pad coderpunch/status-activated:nginx" {
		t.Errorf("repository scope: %s", g)
	}
	// A disabled organization, a disabled and a removed repository list
	// nothing (Spec 7.7 "Filter semantics").
	for _, p := range []string{"/api/v1beta1/orgs/disabled-org/-/packages/graphql", "/api/v1beta1/repos/coderpunch/archived/-/packages/graphql", "/api/v1beta1/repos/gone/repo/-/packages/graphql"} {
		got := s.ok(t, p, map[string]any{"query": "{ searchUsages { nodes { packageName } } }"})
		jsonEqual(t, p, got, `{"searchUsages":{"nodes":[]}}`)
	}
}

// FR-PKG-006, Spec 7.7 "Depth limit", "Complexity limit", "Pagination".
func (s *suite) limits(t *testing.T) {
	expect := func(t *testing.T, h http.Handler, query string, wantCode string, wantStatus int) {
		t.Helper()
		a := s.post(t, h, pathSystem, "", map[string]any{"query": query})
		if a.code != wantStatus || a.code0() != wantCode {
			t.Errorf("%.60s: %d %s, want %d %q", query, a.code, harness.Truncate(a.body), wantStatus, wantCode)
		}
	}
	nested := func(levels int) string {
		return "{ " + strings.Repeat("f { ", levels-1) + "x" + strings.Repeat(" }", levels-1) + " }"
	}
	chain := func(levels int) string {
		return `{ __type(name: "Usage") { ` + strings.Repeat("ofType { ", levels-2) + "name" + strings.Repeat(" }", levels-2) + " } }"
	}
	// maxDepth 10 (initial): 10 levels pass the depth check, 11 do not.
	docStatus := http.StatusBadRequest
	if s.mode == harness.ModeEE {
		docStatus = http.StatusOK
	}
	expect(t, s.h, nested(10), "GRAPHQL_VALIDATION_FAILED", docStatus)
	expect(t, s.h, nested(11), pkgapi.CodeQueryTooDeep, http.StatusBadRequest)
	expect(t, s.h, chain(16), "", http.StatusOK)
	expect(t, s.h, chain(17), pkgapi.CodeQueryTooDeep, http.StatusBadRequest)
	// maxCost 10000 (initial): nodes { packageName } costs 2 per row.
	expect(t, s.h, "{ searchUsages(first: 4999) { nodes { packageName } } }", "", http.StatusOK)
	expect(t, s.h, "{ searchUsages(first: 5000) { nodes { packageName } } }", pkgapi.CodeComplexityExceeded, http.StatusBadRequest)
	expect(t, s.h, "{ searchPackages(first: 0) { nodes { datasource } } }", pkgapi.CodeBadUserInput, http.StatusOK)
	// The values of api.graphql reach the engine.
	small := s.tg.handler(t, s.mode, func(c *config.Config) { c.API.GraphQL.MaxDepth = 4 })
	expect(t, small, "{ searchUsages { nodes { updateTargets { toValue } } } }", "", http.StatusOK)
	expect(t, small, "{ searchUsages { nodes { updateTargets { updateState { state } } } } }", pkgapi.CodeQueryTooDeep, http.StatusBadRequest)
	big := s.tg.handler(t, s.mode, func(c *config.Config) { c.API.GraphQL.MaxCost = 1 << 20 })
	expect(t, big, "{ searchPackages(first: 20000) { nodes { datasource } } }", "", http.StatusOK)
	expect(t, big, "{ searchUsages(first: 10001) { nodes { packageName } } }", "", http.StatusOK)
}

// FR-PKG-005, Spec 7.7 "Pagination": the endCursor round trip, and
// INVALID_CURSOR with data null for a cursor of other filters or of another
// scope.
func (s *suite) pagination(t *testing.T) {
	const q = `query($p: String, $after: String) { searchUsages(packageName: $p, first: 1, after: $after) {
		nodes { repository { fullName } packageFilePath } pageInfo { hasNextPage endCursor } } }`
	var seen []string
	var first string
	var after any
	for i := 0; ; i++ {
		got := s.ok(t, pathOrg, map[string]any{"query": q, "variables": map[string]any{"p": "lodash", "after": after}})
		var pg struct {
			SearchUsages struct {
				Nodes []struct {
					Repository      struct{ FullName string }
					PackageFilePath string
				}
				PageInfo struct {
					HasNextPage bool
					EndCursor   *string
				}
			}
		}
		mustUnmarshal(t, got, &pg)
		if len(pg.SearchUsages.Nodes) != 1 || pg.SearchUsages.PageInfo.EndCursor == nil {
			t.Fatalf("page %d: %s", i, got)
		}
		n := pg.SearchUsages.Nodes[0]
		seen = append(seen, n.Repository.FullName+"@"+n.PackageFilePath)
		if i == 0 {
			first = *pg.SearchUsages.PageInfo.EndCursor
		}
		if !pg.SearchUsages.PageInfo.HasNextPage {
			break
		}
		if i > 5 {
			t.Fatal("no last page")
		}
		after = *pg.SearchUsages.PageInfo.EndCursor
	}
	if g := strings.Join(seen, " "); g != "coderpunch/reported@package.json coderpunch/reported@package.json coderpunch/status-activated@web/package.json" {
		t.Errorf("pages: %s", g)
	}
	for _, c := range []struct {
		name, path string
		vars       map[string]any
	}{
		{"other filter", pathOrg, map[string]any{"p": "request", "after": first}},
		{"other scope", pathSystem, map[string]any{"p": "lodash", "after": first}},
		{"not a cursor", pathOrg, map[string]any{"p": "lodash", "after": "eyJ2IjoxfQ"}},
	} {
		a := s.post(t, s.h, c.path, "", map[string]any{"query": q, "variables": c.vars})
		if a.code != http.StatusOK || a.code0() != pkgapi.CodeInvalidCursor || string(a.data) != "null" {
			t.Errorf("%s: %d %s", c.name, a.code, harness.Truncate(a.body))
		}
	}
}

// Spec 7.7 "Request errors", Spec 7.11 step 3: the status of each error
// kind in the mode, with both media types; data absent on 400.
func (s *suite) requestErrors(t *testing.T) {
	for _, c := range []struct {
		name, body, code string
		document         bool // parse or validation error: 200 in ee mode with application/json
	}{
		{"parse error", `{"query":"{ searchUsages { "}`, "GRAPHQL_PARSE_FAILED", true},
		{"validation error", `{"query":"{ searchUsages { nodes { nope } } }"}`, "GRAPHQL_VALIDATION_FAILED", true},
		{"mutation", `{"query":"mutation { x }"}`, "GRAPHQL_VALIDATION_FAILED", false},
		{"unknown operationName", `{"query":"query A { __typename }","operationName":"B"}`, "GRAPHQL_VALIDATION_FAILED", false},
		{"variable does not coerce", `{"query":"query($n: Int) { searchUsages(first: $n) { nodes { packageName } } }","variables":{"n":"x"}}`, "GRAPHQL_VALIDATION_FAILED", false},
		// Int is a 32-bit signed integer (GraphQL spec, "Int"): a value outside
		// it is a variable that does not coerce or a document that does not
		// validate, not a page size (Spec 7.7 "Pagination").
		{"Int variable outside 32 bits", `{"query":"query($n: Int) { searchUsages(first: $n) { nodes { packageName } } }","variables":{"n":2147483648}}`, "GRAPHQL_VALIDATION_FAILED", false},
		{"Int literal outside 32 bits", `{"query":"{ searchUsages(first: 2147483648) { nodes { packageName } } }"}`, "GRAPHQL_VALIDATION_FAILED", true},
		{"unknown member", `{"query":"{ __typename }","foo":1}`, pkgindex.CodeBadRequest, false},
		{"query not a string", `{"query":1}`, pkgindex.CodeBadRequest, false},
	} {
		for _, path := range []string{pathSystem, pathOrg, pathRepo} {
			for _, accept := range []string{"", grj} {
				a := s.postRaw(t, s.h, path, accept, c.body)
				want := http.StatusBadRequest
				if c.document && s.mode == harness.ModeEE && accept == "" {
					want = http.StatusOK
				}
				if a.code != want || a.code0() != c.code || a.hasData {
					t.Errorf("%s %s %q: %d %s, want %d %s without data", c.name, path, accept, a.code, harness.Truncate(a.body), want, c.code)
				}
			}
		}
	}
	// Null members pass (M5 C-14).
	a := s.postRaw(t, s.h, pathRepo, "", `{"query":"{ __typename }","variables":null,"operationName":null,"extensions":null}`)
	if a.code != http.StatusOK || string(a.data) != `{"__typename":"RepositoryQuery"}` {
		t.Errorf("null members: %d %s", a.code, harness.Truncate(a.body))
	}
}

func mustUnmarshal(t *testing.T, data json.RawMessage, v any) {
	t.Helper()
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
}

func jsonEqual(t *testing.T, name string, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if json.Unmarshal(got, &g) != nil || json.Unmarshal([]byte(want), &w) != nil || fmt.Sprint(g) != fmt.Sprint(w) {
		t.Errorf("%s:\n got %s\nwant %s", name, got, want)
	}
}
