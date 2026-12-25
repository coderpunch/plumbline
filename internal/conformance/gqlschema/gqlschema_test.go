package gqlschema

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/pkgapi"
	"github.com/coderpunch/plumbline/internal/pkgindex"
)

type noStore struct{ pkgindex.Store }

func (noStore) SearchUsages(context.Context, pkgindex.Querier, pkgindex.Scope, pkgindex.UsageFilter, *pkgindex.UsageKey, int, bool) (pkgindex.Page[pkgindex.Usage], error) {
	return pkgindex.Page[pkgindex.Usage]{}, errors.New("not used")
}

func mendFile(t *testing.T, name string) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "third_party", "mend", name)
}

// engine serves the GraphQL engine of the endpoint e as a handler, as
// restapi calls it.
func engine(t *testing.T, e pkgindex.Endpoint) http.Handler {
	t.Helper()
	s, err := pkgapi.New(pkgapi.Options{Store: noStore{}, MaxDepth: 10, MaxCost: 10000,
		Acquire: func(context.Context) (pkgindex.Querier, func(), error) { return nil, func() {}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.Serve(w, r, pkgindex.GraphQLCall{Endpoint: e, Scope: pkgindex.Scope{Kind: pkgindex.ScopeSystem}, Body: body, Mode: "strict"})
	})
}

func post(body io.Reader) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/graphql", body)
}

// Spec 7.7 "Schema summary", CT-06 (M5 Q-33): the engine serves both SDL
// files without change.
func TestEngineServesSDL(t *testing.T) {
	for _, c := range []struct {
		endpoint pkgindex.Endpoint
		sdl      string
	}{{pkgindex.EndpointSystem, "packages.graphql"}, {pkgindex.EndpointOrg, "packages.graphql"}, {pkgindex.EndpointRepo, "repository-packages.graphql"}} {
		want, err := LoadSDL(mendFile(t, c.sdl))
		if err != nil {
			t.Fatal(err)
		}
		got, err := Introspect(engine(t, c.endpoint), post)
		if err != nil {
			t.Fatal(err)
		}
		if d := Diff(want, got); len(d) > 0 {
			t.Errorf("%s vs %s:\n%s", c.endpoint, c.sdl, strings.Join(d, "\n"))
		}
		if len(want.Types) < 8 || want.Types["Usage"].Fields["updateTargets"].Type != "[UpdateTarget!]!" ||
			want.Types[want.QueryType].Fields["searchUsages"].Args["first"].Default != "50" {
			t.Errorf("%s: normal form misses parts", c.sdl)
		}
	}
	// The other SDL file differs from the repo endpoint.
	pk, _ := LoadSDL(mendFile(t, "packages.graphql"))
	got, err := Introspect(engine(t, pkgindex.EndpointRepo), post)
	if err != nil {
		t.Fatal(err)
	}
	d := strings.Join(Diff(pk, got), "\n")
	for _, want := range []string{`schema query type: want "Query", got "RepositoryQuery"`, "type Query: in SDL true, served false"} {
		if !strings.Contains(d, want) {
			t.Errorf("diff lacks %q:\n%s", want, d)
		}
	}
}

// Self test of the comparison: each mutation of the SDL gives a difference
// that names the changed part.
func TestDiffFindsMutations(t *testing.T) {
	b, err := os.ReadFile(mendFile(t, "packages.graphql"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	served, err := Introspect(engine(t, pkgindex.EndpointSystem), post)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, old, new, want string }{
		{"description", `"""One package/registry pair reported by Renovate."""`, `"""Another text."""`, "type PackageSummary description"},
		{"nullability", "  datasource: String!\n  packageName: String!", "  datasource: String\n  packageName: String!", "field PackageSummary.datasource type"},
		{"list", "nodes: [PackageSummary!]!", "nodes: [PackageSummary]!", "field PackageConnection.nodes type"},
		{"default", "first: Int = 50\n\n    \"\"\"Continue after a previous endCursor using the same filters.\"\"\"\n    after: String\n  ): PackageConnection!", "first: Int = 20\n\n    \"\"\"Continue after a previous endCursor using the same filters.\"\"\"\n    after: String\n  ): PackageConnection!", "argument Query.searchPackages(first) default"},
		{"argument type", "    after: String\n  ): PackageConnection!", "    after: ID\n  ): PackageConnection!", "argument Query.searchPackages(after) type"},
		{"removed field", "  hasNextPage: Boolean!\n", "", "field PageInfo.hasNextPage: in SDL false, served true"},
		{"added field", "type Repository {\n  fullName: String!\n}", "type Repository {\n  fullName: String!\n  id: ID\n}", "field Repository.id: in SDL true, served false"},
		{"deprecation", "  sourceUrl: String\n", "  sourceUrl: String @deprecated(reason: \"gone\")\n", "field Usage.sourceUrl deprecated"},
		{"added enum", "type Repository {", "enum E { A }\ntype Repository {", "type E: in SDL true, served false"},
		{"argument description", `"""Exact Renovate datasource match."""`, `"""Exact match."""`, "argument Query.searchUsages(datasource) description"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if !strings.Contains(src, c.old) {
				t.Fatalf("SDL lacks %q", c.old)
			}
			m, err := FromSDL("mutated.graphql", strings.Replace(src, c.old, c.new, 1))
			if err != nil {
				t.Fatal(err)
			}
			d := strings.Join(Diff(m, served), "\n")
			if !strings.Contains(d, c.want) {
				t.Fatalf("diff lacks %q:\n%s", c.want, d)
			}
		})
	}
}

func TestIntrospectErrors(t *testing.T) {
	for _, h := range []http.HandlerFunc{
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) },
		func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"errors":[{"message":"x"}]}`) },
		func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"data":{}}`) },
		func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `not json`) },
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"data":{"__schema":{"types":[{"kind":"OBJECT","name":"T","fields":[{"name":"f","type":{"kind":"NON_NULL"}}]}]}}}`)
		},
	} {
		if _, err := Introspect(h, post); err == nil {
			t.Error("Introspect accepted a bad answer")
		}
	}
}
