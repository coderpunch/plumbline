package pkgapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/99designs/gqlgen/complexity"
	"github.com/99designs/gqlgen/graphql"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/lexer"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"
	"github.com/vektah/gqlparser/v2/validator/rules"

	"github.com/coderpunch/plumbline/internal/conformance/gqlschema"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/restapi/cursor"
)

// fakeStore is a pkgindex.Store that records the calls of the engine.
type fakeStore struct {
	mu       sync.Mutex
	usages   []pkgindex.Usage
	packages []pkgindex.PackageSummary
	hasNext  bool
	err      error
	block    bool // wait for the end of the context
	blockOK  bool // wait for the end of the context, then answer
	panicMsg string

	calls       int
	lastScope   pkgindex.Scope
	lastFirst   int
	lastTargets bool
	lastUAfter  *pkgindex.UsageKey
	lastPAfter  *pkgindex.PackageKey
	lastUFilter pkgindex.UsageFilter
	lastPFilter pkgindex.PackageFilter
}

func (f *fakeStore) enter(ctx context.Context, s pkgindex.Scope, first int) error {
	f.mu.Lock()
	f.calls++
	f.lastScope, f.lastFirst = s, first
	block, blockOK, err, p := f.block, f.blockOK, f.err, f.panicMsg
	f.mu.Unlock()
	if p != "" {
		panic(p)
	}
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	if blockOK {
		<-ctx.Done()
	}
	return err
}

func (f *fakeStore) SearchUsages(ctx context.Context, _ pkgindex.Querier, s pkgindex.Scope, fl pkgindex.UsageFilter, after *pkgindex.UsageKey, first int, withTargets bool) (pkgindex.Page[pkgindex.Usage], error) {
	if err := f.enter(ctx, s, first); err != nil {
		return pkgindex.Page[pkgindex.Usage]{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastTargets, f.lastUAfter, f.lastUFilter = withTargets, after, fl
	items := make([]pkgindex.Usage, len(f.usages))
	copy(items, f.usages)
	if !withTargets {
		for i := range items {
			items[i].UpdateTargets = nil
		}
	}
	return pkgindex.Page[pkgindex.Usage]{Items: items, HasNext: f.hasNext}, nil
}

func (f *fakeStore) SearchPackages(ctx context.Context, _ pkgindex.Querier, s pkgindex.Scope, fl pkgindex.PackageFilter, after *pkgindex.PackageKey, first int) (pkgindex.Page[pkgindex.PackageSummary], error) {
	if err := f.enter(ctx, s, first); err != nil {
		return pkgindex.Page[pkgindex.PackageSummary]{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastPAfter, f.lastPFilter = after, fl
	return pkgindex.Page[pkgindex.PackageSummary]{Items: f.packages, HasNext: f.hasNext}, nil
}

func (f *fakeStore) MatchingRepos(context.Context, pkgindex.Querier, pkgindex.Scope, pkgindex.TriggerFilter) ([]pkgindex.RepoRef, error) {
	return nil, errors.New("not used")
}
func (f *fakeStore) UsedDatasources(context.Context, pkgindex.Querier) ([]string, error) {
	return nil, errors.New("not used")
}
func (f *fakeStore) MatchByName(context.Context, pkgindex.Querier, []pkgindex.NameKey) ([]pkgindex.NameMatch, error) {
	return nil, errors.New("not used")
}
func (f *fakeStore) DeleteRepos(context.Context, pkgindex.Querier, []int64) (int64, error) {
	return 0, errors.New("not used")
}

type env struct {
	t     *testing.T
	store *fakeStore
	srv   *Server
	reg   *prometheus.Registry
	api   *metrics.API
}

type envOpt func(*Options)

func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	reg := prometheus.NewRegistry()
	api, err := metrics.NewAPI(reg, metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	st := &fakeStore{}
	o := Options{Store: st, MaxDepth: 10, MaxCost: 10000, Requests: api.GraphQLRequests,
		Acquire: func(context.Context) (pkgindex.Querier, func(), error) { return nil, func() {}, nil }}
	for _, f := range opts {
		f(&o)
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, store: st, srv: s, reg: reg, api: api}
}

// call is one request to the engine.
type call struct {
	endpoint pkgindex.Endpoint
	scope    pkgindex.Scope
	mode     string // "strict" (default) or "ee"
	accept   string
	body     string // raw body; else built from query, vars, opName
	query    string
	vars     map[string]any
	opName   string
}

type answer struct {
	code   int
	ctype  string
	raw    map[string]json.RawMessage
	errs   []gqlErr
	data   json.RawMessage
	hasKey func(string) bool
	body   string
}

type gqlErr struct {
	Message    string         `json:"message"`
	Path       []any          `json:"path"`
	Extensions map[string]any `json:"extensions"`
}

func (e *env) do(c call) answer {
	e.t.Helper()
	if c.endpoint == "" {
		c.endpoint = pkgindex.EndpointSystem
	}
	if c.scope.Kind == 0 {
		c.scope = pkgindex.Scope{Kind: pkgindex.ScopeSystem}
	}
	if c.mode == "" {
		c.mode = "strict"
	}
	body := c.body
	if body == "" {
		m := map[string]any{"query": c.query}
		if c.vars != nil {
			m["variables"] = c.vars
		}
		if c.opName != "" {
			m["operationName"] = c.opName
		}
		b, _ := json.Marshal(m)
		body = string(b)
	}
	r := httptest.NewRequest(http.MethodPost, "/system/v1beta1/packages/graphql", strings.NewReader(body))
	if c.accept != "" {
		r.Header.Set("Accept", c.accept)
	}
	w := httptest.NewRecorder()
	e.srv.Serve(w, r, pkgindex.GraphQLCall{Endpoint: c.endpoint, Scope: c.scope, Body: []byte(body), Mode: c.mode})
	a := answer{code: w.Code, ctype: w.Header().Get("Content-Type"), body: w.Body.String()}
	if err := json.Unmarshal(w.Body.Bytes(), &a.raw); err != nil {
		e.t.Fatalf("answer is not a JSON object: %v: %s", err, w.Body.String())
	}
	if v, ok := a.raw["errors"]; ok {
		if err := json.Unmarshal(v, &a.errs); err != nil {
			e.t.Fatalf("errors: %v", err)
		}
	}
	a.data = a.raw["data"]
	a.hasKey = func(k string) bool { _, ok := a.raw[k]; return ok }
	return a
}

func (a answer) code0() string {
	if len(a.errs) == 0 {
		return ""
	}
	c, _ := a.errs[0].Extensions["code"].(string)
	return c
}

// checkShape checks the rules that hold for every GraphqlResponse of Spec
// 7.7: no member extensions, data absent on 400, errors never empty.
func (e *env) checkShape(a answer) {
	e.t.Helper()
	if a.hasKey("extensions") {
		e.t.Errorf("response has the member extensions: %s", a.body)
	}
	for k := range a.raw {
		if k != "data" && k != "errors" {
			e.t.Errorf("response has the member %q", k)
		}
	}
	if a.code == http.StatusBadRequest && a.hasKey("data") {
		e.t.Errorf("400 with data: %s", a.body)
	}
	if a.hasKey("errors") && len(a.errs) == 0 {
		e.t.Errorf("empty errors: %s", a.body)
	}
}

func nested(levels int, leaf string) string {
	var b strings.Builder
	for i := range levels - 1 {
		fmt.Fprintf(&b, "f%d { ", i)
	}
	b.WriteString(leaf)
	for range levels - 1 {
		b.WriteString(" }")
	}
	return "{ " + b.String() + " }"
}

// UT-14 (Spec 7.7 "Depth limit"): the limit counts field levels on the
// parsed document; fragment spreads and inline fragments add no level.
func TestDepthLimit(t *testing.T) {
	e := newEnv(t)
	cases := []struct {
		name  string
		query string
		deep  bool
	}{
		{"10 levels", nested(10, "x"), false},
		{"11 levels", nested(11, "x"), true},
		{"1000 levels (the parser nesting limit)", nested(parser.MaxNestingDepth, "x"), true},
		{"10 levels with fragments", "{ a { ...F } } fragment F on T { b { ... on U { c { ...G } } } } fragment G on V { d { e { f { g { h { i { j } } } } } } }", false},
		{"11 levels with fragments", "{ a { ...F } } fragment F on T { b { ... on U { c { ...G } } } } fragment G on V { d { e { f { g { h { i { j { k } } } } } } } }", true},
		{"11 levels with inline fragments", "{ a { ... on T { b { ... { c { d { e { f { g { h { i { j { k } } } } } } } } } } } } }", true},
		{"self spread", "{ a { ...F } } fragment F on T { b { ...F } }", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, mode := range []string{"strict", "ee"} {
				a := e.do(call{query: c.query, mode: mode})
				e.checkShape(a)
				if c.deep {
					if a.code != http.StatusBadRequest || a.code0() != CodeQueryTooDeep {
						t.Fatalf("%s: got %d %s, want 400 QUERY_TOO_DEEP", mode, a.code, a.body)
					}
					continue
				}
				// Not too deep: the unknown fields fail the validation.
				if a.code0() != "GRAPHQL_VALIDATION_FAILED" {
					t.Fatalf("%s: got %d %s, want GRAPHQL_VALIDATION_FAILED", mode, a.code, a.body)
				}
			}
		})
	}
	// A valid query at the limit of a smaller maxDepth.
	e4 := newEnv(t, func(o *Options) { o.MaxDepth = 4 })
	if a := e4.do(call{query: "{ searchUsages { nodes { updateTargets { toVersion } } } }"}); a.code != 200 || len(a.errs) > 0 {
		t.Fatalf("depth 4: %d %s", a.code, a.body)
	}
	if a := e4.do(call{query: "{ searchUsages { ...N } } fragment N on UsageConnection { nodes { updateTargets { updateState { state } } } }"}); a.code0() != CodeQueryTooDeep {
		t.Fatalf("depth 5: %d %s", a.code, a.body)
	}
}

func introspectionChain(levels int) string {
	// __type(1) { ofType ... } : levels-2 ofType, then name.
	var b strings.Builder
	b.WriteString(`{ __type(name: "Usage") { `)
	for range levels - 2 {
		b.WriteString("ofType { ")
	}
	b.WriteString("name")
	for range levels - 2 {
		b.WriteString(" }")
	}
	b.WriteString(" } }")
	return b.String()
}

// UT-14 (Spec 7.7 "Depth limit", "Introspection"; M5 Q-21): the fields of
// the subtree of __schema and __type count against 16 levels; the standard
// introspection query of the tools passes.
func TestIntrospectionBound(t *testing.T) {
	e := newEnv(t)
	if a := e.do(call{query: introspectionChain(16)}); a.code != 200 || len(a.errs) > 0 {
		t.Fatalf("16 levels: %d %s", a.code, a.body)
	}
	a := e.do(call{query: introspectionChain(17)})
	if a.code != 400 || a.code0() != CodeQueryTooDeep {
		t.Fatalf("17 levels: %d %s", a.code, a.body)
	}
	a = e.do(call{query: gqlschema.IntrospectionQuery})
	if a.code != 200 || len(a.errs) > 0 || !strings.Contains(string(a.data), `"__schema"`) {
		t.Fatalf("standard introspection query: %d %.300s", a.code, a.body)
	}
	// A data field next to introspection keeps the data limit.
	e3 := newEnv(t, func(o *Options) { o.MaxDepth = 3 })
	if a := e3.do(call{query: introspectionChain(16)}); a.code != 200 {
		t.Fatalf("maxDepth 3 introspection: %d %s", a.code, a.body)
	}
	if a := e3.do(call{query: `{ __typename searchUsages { nodes { repository { fullName } } } }`}); a.code0() != CodeQueryTooDeep {
		t.Fatalf("maxDepth 3 data: %d %s", a.code, a.body)
	}
	if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues("system", "rejected-depth")); n != 1 {
		t.Errorf("rejected-depth count %v, want 1", n)
	}
}

// UT-14 (Spec 7.7 "Complexity limit"; M5 Q-22): cost = 1 + (cost of the
// children) x min(max(first, 1), 10000); first 50 when absent. The children
// of nodes { packageName } cost 2.
func TestComplexity(t *testing.T) {
	cases := []struct {
		name     string
		maxCost  int
		query    string
		ok       bool
		endpoint pkgindex.Endpoint // default system
	}{
		{"absent first at limit", 101, "{ searchUsages { nodes { packageName } } }", true, ""},
		{"absent first above limit", 100, "{ searchUsages { nodes { packageName } } }", false, ""},
		{"first 5000 at limit", 10001, "{ searchUsages(first: 5000) { nodes { packageName } } }", true, ""},
		{"first 5001 above limit", 10001, "{ searchUsages(first: 5001) { nodes { packageName } } }", false, ""},
		{"first 10000 at limit", 20001, "{ searchUsages(first: 10000) { nodes { packageName } } }", true, ""},
		{"first 10001 counts as 10000", 20001, "{ searchUsages(first: 10001) { nodes { packageName } } }", true, ""},
		{"first 10000 above limit", 20000, "{ searchUsages(first: 10000) { nodes { packageName } } }", false, ""},
		{"first 10001 above limit", 20000, "{ searchUsages(first: 10001) { nodes { packageName } } }", false, ""},
		{"first 0 counts as 1", 3, "{ searchPackages(first: 0) { nodes { datasource } } }", true, ""},
		{"first from a variable", 11, "query($n: Int) { searchPackages(first: $n) { nodes { datasource } } }", true, ""},
		{"two aliases add up", 201, "{ a: searchPackages { nodes { datasource } } b: searchPackages { nodes { datasource } } }", false, ""},
		// Spec 7.7 "Pagination": an explicit first: null counts as 50.
		{"first null at limit", 101, "{ searchUsages(first: null) { nodes { packageName } } }", true, ""},
		{"first null above limit", 100, "{ searchUsages(first: null) { nodes { packageName } } }", false, ""},
		// The repository endpoint (RepositoryQuery.searchUsages) has the
		// same complexity function.
		{"repo: absent first at limit", 101, "{ searchUsages { nodes { packageName } } }", true, pkgindex.EndpointRepo},
		{"repo: absent first above limit", 100, "{ searchUsages { nodes { packageName } } }", false, pkgindex.EndpointRepo},
		{"repo: first 10000 at limit", 20001, "{ searchUsages(first: 10000) { nodes { packageName } } }", true, pkgindex.EndpointRepo},
		{"repo: first 10000 above limit", 20000, "{ searchUsages(first: 10000) { nodes { packageName } } }", false, pkgindex.EndpointRepo},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, func(o *Options) { o.MaxCost = c.maxCost })
			for _, mode := range []string{"strict", "ee"} {
				a := e.do(call{endpoint: c.endpoint, query: c.query, mode: mode, vars: map[string]any{"n": 5}})
				e.checkShape(a)
				rejected := a.code == http.StatusBadRequest && a.code0() == CodeComplexityExceeded
				if rejected == c.ok {
					t.Fatalf("%s: got %d %s, want ok=%t", mode, a.code, a.body, c.ok)
				}
			}
			if !c.ok {
				if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues(string(orSystem(c.endpoint)), "rejected-cost")); n != 2 {
					t.Errorf("rejected-cost count %v, want 2", n)
				}
			}
		})
	}
}

// doublingFragments returns a document whose fragment Fk spreads F(k+1)
// twice, so that the expanded document has 2^n leaves: root is the
// selection of the operation around the spread of F0, on the type of the
// fragments; inline wraps each pair of spreads in an inline fragment.
func doublingFragments(root, on string, n int, inline bool) string {
	var b strings.Builder
	b.WriteString("{ " + strings.Replace(root, "$", "...F0", 1) + " }")
	for k := range n {
		next := fmt.Sprintf("...F%d", k+1)
		pair := next + " " + next
		if inline {
			pair = "... on " + on + " { " + pair + " }"
		}
		fmt.Fprintf(&b, " fragment F%d on %s { %s }", k, on, pair)
	}
	fmt.Fprintf(&b, " fragment F%d on %s { __typename }", n, on)
	return b.String()
}

// schemaChain returns a document whose fragment Fk on the root type on
// selects __schema { __typename } and spreads F(k+1) twice, so that the
// expanded document has 2^(n+1)-1 __schema fields. The cost rule of gqlgen
// gives each of them the cost 0.
func schemaChain(on string, n int) string {
	var b strings.Builder
	b.WriteString("{ ...F0 }")
	for k := range n {
		fmt.Fprintf(&b, " fragment F%d on %s { __schema { __typename } ...F%d ...F%d }", k, on, k+1, k+1)
	}
	fmt.Fprintf(&b, " fragment F%d on %s { __schema { __typename } }", n, on)
	return b.String()
}

// UT-14 (Spec 7.7 "Complexity limit" and "Time limit"; Spec 11.5.2 TM-11
// "An expensive GraphQL query": depth and cost limits): a chain of 40
// fragments that each spread the next one twice is a document of about
// 2 KB whose expanded form has 2^40 fields. The cost check does not expand
// the fragments again for each spread, so the request gets 400
// COMPLEXITY_LIMIT_EXCEEDED at once, in both modes, on the Query, the
// RepositoryQuery and the Usage type, with spreads and with inline
// fragments, and also when the fragments select only __schema, which the
// gqlgen rule counts as 0; the cost in the message stops at the largest
// int instead of wrapping around.
func TestComplexityFragmentChain(t *testing.T) {
	const n = 40
	cases := []struct {
		name     string
		endpoint pkgindex.Endpoint
		query    string
	}{
		{"Query", pkgindex.EndpointSystem, doublingFragments("$", "Query", n, false)},
		{"Query inline", pkgindex.EndpointSystem, doublingFragments("$", "Query", n, true)},
		{"RepositoryQuery", pkgindex.EndpointRepo, doublingFragments("$", "RepositoryQuery", n, false)},
		{"Usage", pkgindex.EndpointSystem, doublingFragments("searchUsages(first: 1) { nodes { $ } }", "Usage", n, false)},
		{"Usage inline", pkgindex.EndpointRepo, doublingFragments("searchUsages(first: 1) { nodes { $ } }", "Usage", n, true)},
		// A cost above the int range must not wrap around in the list
		// cost: 2^58 leaves times first 64 is 2^64.
		{"list cost overflow", pkgindex.EndpointSystem, doublingFragments("searchPackages(first: 64) { $ }", "PackageConnection", 58, false)},
		// The __schema subtree costs 1 plus its children, as every other
		// field (Spec 7.7 "Complexity limit"); the walker of gqlgen would
		// take 2^40 steps for the cost 0.
		{"Query __schema", pkgindex.EndpointSystem, schemaChain("Query", n)},
		{"RepositoryQuery __schema", pkgindex.EndpointRepo, schemaChain("RepositoryQuery", n)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, mode := range []string{"strict", "ee"} {
				e := newEnv(t)
				done := make(chan answer, 1)
				go func() { done <- e.do(call{endpoint: c.endpoint, query: c.query, mode: mode}) }()
				var a answer
				select {
				case a = <-done:
				case <-time.After(time.Second):
					t.Fatalf("%s: no answer within 1 s", mode)
				}
				e.checkShape(a)
				if a.code != http.StatusBadRequest || a.code0() != CodeComplexityExceeded || len(a.errs) != 1 ||
					!strings.HasPrefix(a.errs[0].Message, "operation has complexity ") ||
					!strings.HasSuffix(a.errs[0].Message, ", which exceeds the limit of 10000") {
					t.Fatalf("%s: got %d %.400s", mode, a.code, a.body)
				}
				if e.store.calls != 0 {
					t.Fatalf("%s: the store ran", mode)
				}
				if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues(string(c.endpoint), "rejected-cost")); n != 1 {
					t.Fatalf("%s: rejected-cost count %v", mode, n)
				}
			}
		})
	}
}

// UT-14 (Spec 7.7 "Complexity limit"): the cost check before the executor
// gives the cost of gqlgen (complexity.Calculate with the complexity
// functions of the Server) for documents with fragment spreads, inline
// fragments, the default and explicit first, a variable first and
// introspection, except that each field of the subtree of __schema costs 1
// plus its children where gqlgen gives the subtree the cost 0. The limit
// at the cost admits a document, one below refuses it.
func TestCostMatchesGqlgen(t *testing.T) {
	cases := []struct {
		endpoint pkgindex.Endpoint
		query    string
		vars     map[string]any
		schema   int // the number of fields of the __schema subtrees
	}{
		{pkgindex.EndpointSystem, "{ searchUsages { nodes { ...U } } } fragment U on Usage { packageName updateTargets { ...T } } fragment T on UpdateTarget { updateType updateState { state } }", nil, 0},
		{pkgindex.EndpointSystem, "query($n: Int) { a: searchPackages(first: $n) { nodes { ...P } pageInfo { hasNextPage } } b: searchUsages(first: 7) { ... on UsageConnection { nodes { ...on Usage { manager } } } } } fragment P on PackageSummary { datasource packageName }", map[string]any{"n": 33}, 0},
		{pkgindex.EndpointSystem, "{ __schema { types { name } } __type(name: \"Usage\") { name fields { name type { name } } } __typename }", nil, 3},
		{pkgindex.EndpointSystem, "{ ...S __schema { queryType { name } } } fragment S on Query { __schema { ...T types { ... on __Type { name } } } } fragment T on __Schema { directives { name } }", nil, 8},
		{pkgindex.EndpointSystem, doublingFragments("searchUsages(first: 2) { nodes { $ } }", "Usage", 5, true), nil, 0},
		{pkgindex.EndpointRepo, "{ ...R } fragment R on RepositoryQuery { searchUsages(first: 3) { nodes { ...U ...U } } } fragment U on Usage { packageName repository { fullName } }", nil, 0},
		{pkgindex.EndpointRepo, "{ __schema { queryType { name fields { name } } } searchUsages(first: 2) { nodes { packageName } } }", nil, 5},
	}
	for _, c := range cases {
		e := newEnv(t)
		eng := e.srv.packages
		if c.endpoint == pkgindex.EndpointRepo {
			eng = e.srv.repository
		}
		doc, err := parser.ParseQuery(&ast.Source{Input: c.query})
		if err != nil {
			t.Fatal(err)
		}
		if errs := validator.ValidateWithRules(eng.schema, doc, rules.NewDefaultRules()); len(errs) > 0 {
			t.Fatalf("%s: %v", c.query, errs)
		}
		op := doc.Operations[0]
		vars, verr := validator.VariableValues(eng.schema, op, c.vars)
		if verr != nil {
			t.Fatal(verr)
		}
		want := complexity.Calculate(context.Background(), eng.es, op, vars) + c.schema
		if got := operationCost(context.Background(), eng.es, op, vars); got != want {
			t.Errorf("%s: cost %d, want gqlgen + %d = %d", c.query, got, c.schema, want)
		}
		for _, limit := range []int{want, want - 1} {
			e := newEnv(t, func(o *Options) { o.MaxCost = limit })
			a := e.do(call{endpoint: c.endpoint, query: c.query, vars: c.vars})
			if refused := a.code0() == CodeComplexityExceeded; refused != (limit < want) {
				t.Errorf("%s at maxCost %d (cost %d): %d %.300s", c.query, limit, want, a.code, a.body)
			}
		}
	}
}

// aliasStep is one step of an aliased introspection chain: its fragment
// has the type condition on and k aliases of field.
type aliasStep struct{ on, field string }

// aliasChain returns root, in which $ is the spread of the first fragment,
// and one fragment for each step: k aliases of the field of the step, each
// with the spread of the next fragment. The last fragment, on leafOn,
// holds k aliases of name. Aliases are distinct response keys, so each
// step multiplies the answer by k for each element of the lists on the way
// (Spec 11.5.2 TM-11).
func aliasChain(root string, k int, steps []aliasStep, leafOn string) string {
	var b strings.Builder
	b.WriteString(strings.Replace(root, "$", "...A0", 1))
	for i, st := range steps {
		fmt.Fprintf(&b, " fragment A%d on %s {", i, st.on)
		for j := range k {
			fmt.Fprintf(&b, " a%d: %s { ...A%d }", j, st.field, i+1)
		}
		b.WriteString(" }")
	}
	fmt.Fprintf(&b, " fragment A%d on %s {", len(steps), leafOn)
	for j := range k {
		fmt.Fprintf(&b, " n%d: name", j)
	}
	b.WriteString(" }")
	return b.String()
}

// UT-14 (Spec 7.7 "Complexity limit" and "Introspection"; Spec 11.5.2
// TM-11 "An expensive GraphQL query"): the fields of the subtree of
// __schema cost 1 plus their children, as every other field, where the
// gqlgen rule gives the subtree the cost 0. Aliased introspection chains
// within the depth, selection and validation limits, whose answer would
// take gigabytes, get 400 COMPLEXITY_LIMIT_EXCEEDED at once on the system
// and the repository endpoint, in both modes. The standard introspection
// query of the GraphQL tools costs 199 and passes at the initial limit on
// the three endpoints.
func TestIntrospectionCost(t *testing.T) {
	fieldsType := []aliasStep{{"__Type", "fields(includeDeprecated: true)"}, {"__Field", "type"}}
	ofType := aliasStep{"__Type", "ofType"}
	long := []aliasStep{{"__Schema", "types"}, fieldsType[0], fieldsType[1], ofType, ofType, ofType, fieldsType[0], fieldsType[1]}
	for range 6 {
		long = append(long, ofType)
	}
	refused := []struct {
		name  string
		query string
	}{
		{"fields, type and ofType, 4 aliases", aliasChain("{ __schema { types { $ } } }", 4,
			[]aliasStep{fieldsType[0], fieldsType[1], ofType, ofType, fieldsType[0], fieldsType[1]}, "__Type")},
		{"fields and type, 30 aliases", aliasChain("{ __schema { types { $ } } }", 30, fieldsType, "__Type")},
		{"fields, type, ofType and fields, 7 aliases", aliasChain("{ __schema { types { $ } } }", 7,
			[]aliasStep{fieldsType[0], fieldsType[1], ofType, fieldsType[0]}, "__Field")},
		{"14 steps, 3 aliases", aliasChain("{ __schema { $ } }", 3, long, "__Type")},
	}
	for _, c := range refused {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			doc, err := parser.ParseQueryWithTokenLimit(&ast.Source{Input: c.query}, ParserTokenLimit)
			if err != nil {
				t.Fatal(err)
			}
			// The document passes every limit before the cost.
			if data, intro := operationDepth(doc, doc.Operations[0]); data != 0 || intro > IntrospectionMaxDepth {
				t.Fatalf("depth %d/%d", data, intro)
			}
			if n := documentSelections(doc); n > MaxSelections {
				t.Fatalf("%d selections", n)
			}
			for _, eng := range []engine{e.srv.packages, e.srv.repository} {
				if errs := validator.ValidateWithRules(eng.schema, doc, rules.NewDefaultRules()); len(errs) > 0 {
					t.Fatalf("validation: %v", errs)
				}
			}
			for _, ep := range []pkgindex.Endpoint{pkgindex.EndpointSystem, pkgindex.EndpointRepo} {
				for _, mode := range []string{"strict", "ee"} {
					start := time.Now()
					a := e.do(call{endpoint: ep, query: c.query, mode: mode})
					e.checkShape(a)
					if a.code != http.StatusBadRequest || a.code0() != CodeComplexityExceeded || len(a.errs) != 1 ||
						!strings.HasSuffix(a.errs[0].Message, ", which exceeds the limit of 10000") {
						t.Fatalf("%s %s: got %d %.300s", ep, mode, a.code, a.body)
					}
					if took := time.Since(start); took > time.Second {
						t.Fatalf("%s %s: %v", ep, mode, took)
					}
				}
				if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues(string(ep), "rejected-cost")); n != 2 {
					t.Fatalf("%s: rejected-cost count %v", ep, n)
				}
			}
		})
	}

	// A chain within the limit runs.
	e := newEnv(t)
	small := aliasChain("{ __schema { types { $ } } }", 3, []aliasStep{fieldsType[0], fieldsType[1], ofType, fieldsType[0]}, "__Field")
	if a := e.do(call{query: small}); a.code != http.StatusOK || len(a.errs) != 0 {
		t.Fatalf("small chain: %d %.300s", a.code, a.body)
	}

	// The standard introspection query: cost 199 on each endpoint.
	for _, eng := range []engine{e.srv.packages, e.srv.repository} {
		doc, err := parser.ParseQuery(&ast.Source{Input: gqlschema.IntrospectionQuery})
		if err != nil {
			t.Fatal(err)
		}
		if errs := validator.ValidateWithRules(eng.schema, doc, rules.NewDefaultRules()); len(errs) > 0 {
			t.Fatal(errs)
		}
		if c := operationCost(context.Background(), eng.es, doc.Operations[0], nil); c != 199 {
			t.Errorf("cost of the standard introspection query: %d, want 199", c)
		}
	}
	for _, ep := range []pkgindex.Endpoint{pkgindex.EndpointSystem, pkgindex.EndpointOrg, pkgindex.EndpointRepo} {
		for _, mode := range []string{"strict", "ee"} {
			if a := e.do(call{endpoint: ep, query: gqlschema.IntrospectionQuery, mode: mode}); a.code != http.StatusOK || len(a.errs) != 0 {
				t.Errorf("%s %s: %d %.300s", ep, mode, a.code, a.body)
			}
		}
	}

	// The boundary: __schema with 39 __typename costs 40 (gqlgen: 0).
	q := "{ __schema { " + strings.Repeat("__typename ", 39) + "} }"
	for _, limit := range []int{40, 39} {
		e := newEnv(t, func(o *Options) { o.MaxCost = limit })
		a := e.do(call{query: q})
		e.checkShape(a)
		switch {
		case limit == 40 && (a.code != http.StatusOK || len(a.errs) != 0):
			t.Errorf("maxCost 40: %d %s", a.code, a.body)
		case limit == 39 && (a.code != http.StatusBadRequest || a.code0() != CodeComplexityExceeded ||
			a.errs[0].Message != "operation has complexity 40, which exceeds the limit of 39"):
			t.Errorf("maxCost 39: %d %s", a.code, a.body)
		}
	}
}

// expiringCtx reports the end of the time limit from its second Err call
// on: the first call is the check of the gqlgen response handler before
// the operation starts (executor.DispatchOperation).
type expiringCtx struct {
	context.Context
	calls atomic.Int32
}

func (c *expiringCtx) Err() error {
	if c.calls.Add(1) > 1 {
		return context.DeadlineExceeded
	}
	return nil
}

// UT-14 (Spec 7.7 "Time limit"; Spec 11.5.2 TM-11): the resolvers of the
// introspection fields and the marshalling of gqlgen do not read the
// context, so the engine checks it before each field resolves: after the
// end of the time limit, a field gets the error "time limit" and null, and
// its children do not resolve.
func TestTimeLimitStopsIntrospection(t *testing.T) {
	e := newEnv(t)
	for _, eng := range []engine{e.srv.packages, e.srv.repository} {
		ctx := graphql.StartOperationTrace(context.Background())
		opCtx, errs := eng.exec.CreateOperationContext(ctx, &graphql.RawParams{Query: "{ __schema { types { name fields { name } } } }"})
		if errs != nil {
			t.Fatal(errs)
		}
		handler, hctx := eng.exec.DispatchOperation(&expiringCtx{Context: ctx}, opCtx)
		resp := handler(hctx)
		if resp == nil {
			t.Fatal("no response")
		}
		if string(resp.Data) != "null" || len(resp.Errors) != 1 || resp.Errors[0].Message != "time limit" ||
			resp.Errors[0].Extensions["code"] != CodeInternal || resp.Errors[0].Path.String() != "__schema" {
			t.Fatalf("data %.200s, errors %v", resp.Data, resp.Errors)
		}
	}
}

// fullUsageQuery selects every field of Usage with its update targets.
const fullUsageQuery = `{ searchUsages { nodes { repository { fullName } packageName registryUrl baseBranch packageFilePath
	manager depType depName currentValue currentDigest lockedVersion sourceUrl datasource abandoned deprecated
	deprecationMessage skipReason replacement { newName } indexedAt
	updateTargets { updateType toVersion toDigest toValue updateState { branchName prNumber state indexedAt } } }
	pageInfo { hasNextPage endCursor } } }`

// UT-14 (Spec 7.7 "Parser limit"; Spec 11 TM-11 "An expensive GraphQL
// query"; Spec 10.2 the memory limit of the api): a document with more
// than 300 selections (fields and fragment spreads), counted as written,
// gets 400 GRAPHQL_VALIDATION_FAILED before the validation, in both modes,
// at once; a response holds at most 100 errors; the standard introspection
// query and a query of all Usage fields stay within the limit.
func TestSelectionLimit(t *testing.T) {
	const grj = "application/graphql-response+json"
	pairs := func(n int) string { // n conflicting alias pairs: 2n+2 selections
		return "{ searchUsages { nodes { " + strings.Repeat("a: manager a: datasource ", n) + "} } }"
	}
	for _, c := range []struct {
		name  string
		query string
		sels  int
	}{
		{"1600 conflicting alias pairs", pairs(1600), 3202},
		{"9990 duplicate fields", "{ searchPackages { nodes { " + strings.Repeat("datasource ", 9990) + "} } }", 9992},
		{"301 selections", "{ " + strings.Repeat("__typename ", 301) + "}", 301},
		{"301 selections in fragments", "{ ...F } fragment F on Query { " + strings.Repeat("__typename ", 299) + "} fragment G on Query { __typename }", 301},
		{"301 fields in inline fragments", "{ " + strings.Repeat("... { __typename } ", 300) + "__typename }", 301},
		{"301 fragment spreads", "{ " + strings.Repeat("...F ", 300) + "} fragment F on Query { __typename }", 301},
	} {
		t.Run(c.name, func(t *testing.T) {
			doc, err := parser.ParseQueryWithTokenLimit(&ast.Source{Input: c.query}, ParserTokenLimit)
			if err != nil {
				t.Fatal(err)
			}
			if n := documentSelections(doc); n != c.sels {
				t.Fatalf("%d selections, want %d", n, c.sels)
			}
			for _, m := range []struct{ mode, accept string }{{"strict", ""}, {"ee", ""}, {"ee", grj}} {
				e := newEnv(t)
				start := time.Now()
				a := e.do(call{query: c.query, mode: m.mode, accept: m.accept})
				took := time.Since(start)
				e.checkShape(a)
				if a.code != http.StatusBadRequest || a.code0() != "GRAPHQL_VALIDATION_FAILED" || len(a.errs) != 1 ||
					!strings.Contains(a.errs[0].Message, "above the limit of 300") {
					t.Fatalf("%s %q: got %d %.300s", m.mode, m.accept, a.code, a.body)
				}
				// The check is linear in the document; the validation of
				// such a document takes seconds.
				if took > 500*time.Millisecond {
					t.Errorf("%s %q: %v", m.mode, m.accept, took)
				}
				if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues("system", "error")); n != 1 {
					t.Errorf("metric result error %v", n)
				}
			}
		})
	}

	// Within the limit, the validation runs and the response keeps the
	// first 100 of its 140 x 140 conflict errors.
	t.Run("errors capped", func(t *testing.T) {
		for _, m := range []struct {
			mode, accept string
			want         int
		}{{"strict", "", 400}, {"ee", grj, 400}, {"ee", "", 200}} {
			e := newEnv(t)
			a := e.do(call{query: pairs(140), mode: m.mode, accept: m.accept})
			e.checkShape(a)
			if a.code != m.want || a.code0() != "GRAPHQL_VALIDATION_FAILED" || len(a.errs) != MaxResponseErrors || len(a.body) > 64<<10 {
				t.Fatalf("%s %q: got %d, %d errors, %d bytes", m.mode, m.accept, a.code, len(a.errs), len(a.body))
			}
		}
	})

	// The limit itself and the largest legal queries pass.
	e := newEnv(t)
	for _, q := range []string{"{ " + strings.Repeat("__typename ", MaxSelections) + "}", gqlschema.IntrospectionQuery, fullUsageQuery} {
		doc, err := parser.ParseQuery(&ast.Source{Input: q})
		if err != nil {
			t.Fatal(err)
		}
		if n := documentSelections(doc); n > MaxSelections {
			t.Fatalf("%.60s: %d selections", q, n)
		}
		if a := e.do(call{query: q}); a.code != http.StatusOK || len(a.errs) != 0 {
			t.Errorf("%.60s: %d %.300s", q, a.code, a.body)
		}
	}
}

// aliases returns a query with n aliases of the root field sel.
func aliases(n int, sel string) string {
	var b strings.Builder
	b.WriteString("{")
	for i := range n {
		fmt.Fprintf(&b, " a%d: %s", i, sel)
	}
	b.WriteString(" }")
	return b.String()
}

// UT-14 (Spec 7.7 "Parser limit": "A response holds at most 100 errors:
// the first 100"; ADR-039): the cap holds for the errors of the operation
// too, not only for the parse and validation errors. Each aliased root
// field whose resolver fails adds one error, and the selection limit
// allows about 150 of them.
func TestResponseErrorCap(t *testing.T) {
	for _, c := range []struct {
		name, query, code, msg string
		block                  bool
	}{
		{"first below 1", aliases(140, "searchPackages(first: 0) { __typename }"), CodeBadUserInput, "first must be from 1 to 10000", false},
		{"bad cursor", aliases(140, `searchUsages(first: 1, after: "x") { __typename }`), CodeInvalidCursor, "", false},
		{"time limit", aliases(140, "searchPackages(first: 1) { __typename }"), CodeInternal, "time limit", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, mode := range []string{"strict", "ee"} {
				e := newEnv(t, func(o *Options) { o.TimeLimit = 50 * time.Millisecond })
				e.store.block = c.block
				a := e.do(call{query: c.query, mode: mode})
				e.checkShape(a)
				if a.code != http.StatusOK || string(a.data) != "null" || len(a.errs) != MaxResponseErrors {
					t.Fatalf("%s: got %d, data %s, %d errors", mode, a.code, a.data, len(a.errs))
				}
				for _, ge := range a.errs {
					if ge.Extensions["code"] != c.code || (c.msg != "" && ge.Message != c.msg) {
						t.Fatalf("%s: error %+v", mode, ge)
					}
				}
			}
		})
	}
}

// UT-14 (Spec 7.7 "Pagination"): first is clamped to 10000, defaults to 50,
// and a value below 1 is BAD_USER_INPUT with data null (status 200).
func TestPageSize(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.MaxCost = 1 << 30 })
	for _, c := range []struct {
		arg  string
		want int
	}{{"", 50}, {"(first: null)", 50}, {"(first: 1)", 1}, {"(first: 10000)", 10000}, {"(first: 10001)", 10000}, {"(first: 2000000000)", 10000},
		{"(first: 2147483647)", 10000}} {
		a := e.do(call{query: "{ searchUsages" + c.arg + " { nodes { packageName } } }"})
		if a.code != 200 || len(a.errs) > 0 || e.store.lastFirst != c.want {
			t.Fatalf("%q: %d %s, store first %d, want %d", c.arg, a.code, a.body, e.store.lastFirst, c.want)
		}
	}
	// The largest Int as a variable (GraphQL input coercion: 32 bits).
	a := e.do(call{query: "query($n: Int) { searchUsages(first: $n) { nodes { packageName } } }", vars: map[string]any{"n": 2147483647}})
	if a.code != 200 || len(a.errs) > 0 || e.store.lastFirst != 10000 {
		t.Fatalf("variable 2147483647: %d %s, store first %d", a.code, a.body, e.store.lastFirst)
	}
	for _, c := range []call{
		{query: "{ searchPackages(first: 0) { nodes { datasource } } }"},
		{query: "{ searchPackages(first: -1) { nodes { datasource } } }"},
		{query: "{ searchPackages(first: -2147483648) { nodes { datasource } } }"},
		{query: "query($n: Int) { searchPackages(first: $n) { nodes { datasource } } }", vars: map[string]any{"n": -2147483648}},
	} {
		e.store.calls = 0
		a := e.do(c)
		e.checkShape(a)
		if a.code != 200 || a.code0() != CodeBadUserInput || string(a.data) != "null" || e.store.calls != 0 {
			t.Fatalf("%s %v: %d %s (store calls %d)", c.query, c.vars, a.code, a.body, e.store.calls)
		}
	}
}

// UT-14 (Spec 7.7 "Pagination"): endCursor round trip, null on an empty
// page, and INVALID_CURSOR with data null for a cursor of other filters,
// of another root field, of another scope, or one that does not decode.
func TestCursor(t *testing.T) {
	e := newEnv(t)
	e.store.usages = []pkgindex.Usage{{ID: 7, Repository: "coderpunch/a", PackageName: "lodash", Datasource: "npm", RegistryURL: "__unknown__"}}
	e.store.packages = []pkgindex.PackageSummary{{Datasource: "npm", PackageName: "lodash", RegistryURL: "https://r/"}}
	e.store.hasNext = true
	org1 := pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: 1}
	org2 := pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: 2}
	const uq = `query($a: String, $p: String) { searchUsages(after: $a, packageName: $p) { nodes { packageName } pageInfo { hasNextPage endCursor } } }`
	const pq = `query($a: String) { searchPackages(after: $a) { nodes { packageName } pageInfo { hasNextPage endCursor } } }`
	endCursor := func(a answer, root string) string {
		var d map[string]struct {
			PageInfo struct {
				HasNextPage bool
				EndCursor   *string
			}
		}
		if err := json.Unmarshal(a.data, &d); err != nil || d[root].PageInfo.EndCursor == nil || !d[root].PageInfo.HasNextPage {
			t.Fatalf("no endCursor: %s", a.body)
		}
		return *d[root].PageInfo.EndCursor
	}
	a := e.do(call{query: uq, scope: org1, vars: map[string]any{"p": "lodash"}})
	uc := endCursor(a, "searchUsages")
	a = e.do(call{query: uq, scope: org1, vars: map[string]any{"p": "lodash", "a": uc}})
	if a.code != 200 || len(a.errs) > 0 || e.store.lastUAfter == nil || *e.store.lastUAfter != (pkgindex.UsageKey{FullName: "coderpunch/a", ID: 7}) {
		t.Fatalf("round trip: %d %s, after %+v", a.code, a.body, e.store.lastUAfter)
	}
	a = e.do(call{query: pq, scope: org1})
	pc := endCursor(a, "searchPackages")
	a = e.do(call{query: pq, scope: org1, vars: map[string]any{"a": pc}})
	if a.code != 200 || e.store.lastPAfter == nil || *e.store.lastPAfter != (pkgindex.PackageKey{Datasource: "npm", PackageName: "lodash", RegistryURL: "https://r/"}) {
		t.Fatalf("packages round trip: %d %s", a.code, a.body)
	}
	// The op of each cursor is its root field (Spec 7.7 "Pagination"): the
	// literal names, not the constants of the engine.
	lodash := "lodash"
	usageHash := filterHash(org1, pkgindex.UsageFilter{PackageName: &lodash}.Canonical())
	if _, err := cursor.Decode(uc, "searchUsages", usageHash, 2); err != nil {
		t.Errorf("searchUsages endCursor with op searchUsages: %v", err)
	}
	if _, err := cursor.Decode(pc, "searchPackages", filterHash(org1, pkgindex.PackageFilter{}.Canonical()), 3); err != nil {
		t.Errorf("searchPackages endCursor with op searchPackages: %v", err)
	}
	if _, err := cursor.Decode(uc, "searchPackages", usageHash, 2); !errors.Is(err, cursor.ErrMismatch) {
		t.Errorf("searchUsages endCursor with op searchPackages: %v, want a mismatch", err)
	}
	// A well-formed cursor of the right op and filters whose keyset ID is
	// not a positive bigint does not decode (Spec 7.7 "Pagination"; the
	// cursor is not signed, Spec 7.2).
	badID := func(id string) string {
		c, err := cursor.Encode("searchUsages", usageHash, []string{"coderpunch/a", id})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, c := range []struct {
		name  string
		query string
		scope pkgindex.Scope
		vars  map[string]any
	}{
		{"keyset ID not a number", uq, org1, map[string]any{"p": "lodash", "a": badID("abc")}},
		{"keyset ID 0", uq, org1, map[string]any{"p": "lodash", "a": badID("0")}},
		{"keyset ID -1", uq, org1, map[string]any{"p": "lodash", "a": badID("-1")}},
		{"keyset ID above bigint", uq, org1, map[string]any{"p": "lodash", "a": badID("9223372036854775808")}},
		{"other filter", uq, org1, map[string]any{"p": "other", "a": uc}},
		{"filter absent instead of set", uq, org1, map[string]any{"a": uc}},
		{"other scope", uq, org2, map[string]any{"p": "lodash", "a": uc}},
		{"other root field", uq, org1, map[string]any{"p": "lodash", "a": pc}},
		{"usage cursor on searchPackages", pq, org1, map[string]any{"a": uc}},
		{"not base64", uq, org1, map[string]any{"p": "lodash", "a": "!!"}},
		{"empty", uq, org1, map[string]any{"p": "lodash", "a": ""}},
		{"too long", uq, org1, map[string]any{"p": "lodash", "a": strings.Repeat("A", 1025)}},
	} {
		e.store.calls = 0
		a := e.do(call{query: c.query, scope: c.scope, vars: c.vars})
		e.checkShape(a)
		if a.code != 200 || a.code0() != CodeInvalidCursor || string(a.data) != "null" || e.store.calls != 0 {
			t.Errorf("%s: %d %s (store calls %d)", c.name, a.code, a.body, e.store.calls)
		}
	}
	// Empty page: endCursor null, hasNextPage false.
	e.store.usages, e.store.hasNext = nil, false
	a = e.do(call{query: uq})
	if want := `{"searchUsages":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`; string(a.data) != want {
		t.Fatalf("empty page: %s, want %s", a.data, want)
	}
}

// UT-14 (Spec 7.7 "Response media type"; M5 Q-30).
func TestMediaTypes(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ accept, want string }{
		{"", "application/json; charset=utf-8"},
		{"application/json", "application/json; charset=utf-8"},
		{"application/graphql-response+json", "application/graphql-response+json; charset=utf-8"},
		{"application/json;q=0.9, application/graphql-response+json", "application/graphql-response+json; charset=utf-8"},
		{"application/graphql-response+json;q=0", "application/json; charset=utf-8"},
	} {
		for _, q := range []string{"{ searchPackages { nodes { datasource } } }", "{", `{"query": 1}`} {
			cl := call{query: q, accept: c.accept}
			if strings.HasPrefix(q, `{"`) {
				cl = call{body: q, accept: c.accept}
			}
			if a := e.do(cl); a.ctype != c.want {
				t.Errorf("Accept %q, %s: Content-Type %q, want %q", c.accept, q, a.ctype, c.want)
			}
		}
	}
}

// UT-14 (Spec 7.7 "Request errors"; M5 Q-23, Q-24, C-14): the status of each
// error kind in strict and ee mode, with both media types.
func TestStatusTable(t *testing.T) {
	const grj = "application/graphql-response+json"
	cases := []struct {
		name     string
		c        call
		code     string
		eeJSON   int // ee mode with application/json; strict and graphql-response+json give 400
		result   string
		dataNull bool
	}{
		{"parse error", call{query: "{ searchPackages { "}, "GRAPHQL_PARSE_FAILED", 200, "error", false},
		{"token limit", call{query: "{" + strings.Repeat(" a", ParserTokenLimit) + " }"}, "GRAPHQL_PARSE_FAILED", 200, "error", false},
		// Spec 7.7 "Parser limit": the gqlparser nesting limit (1000 levels,
		// parser.MaxNestingDepth) is a parse error, below 10000 tokens.
		{"nesting limit", call{query: nested(parser.MaxNestingDepth+1, "x")}, "GRAPHQL_PARSE_FAILED", 200, "error", false},
		{"unknown field", call{query: "{ searchPackages { nodes { nope } } }"}, "GRAPHQL_VALIDATION_FAILED", 200, "error", false},
		{"empty query", call{query: ""}, "GRAPHQL_VALIDATION_FAILED", 200, "error", false},
		{"searchPackages on the repo schema", call{endpoint: pkgindex.EndpointRepo, query: "{ searchPackages { nodes { datasource } } }"}, "GRAPHQL_VALIDATION_FAILED", 200, "error", false},
		{"mutation", call{query: "mutation { x }"}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"subscription", call{query: "subscription { x }"}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"mutation next to a query", call{query: "query A { searchPackages { nodes { datasource } } } mutation B { x }", opName: "A"}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"unknown operationName", call{query: "query A { searchPackages { nodes { datasource } } }", opName: "B"}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"two operations without operationName", call{query: "query A { __typename } query B { __typename }"}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"variable does not coerce", call{query: "query($n: Int) { searchPackages(first: $n) { nodes { datasource } } }", vars: map[string]any{"n": "x"}}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"Int variable from a numeric string", call{query: "query($n: Int) { searchPackages(first: $n) { nodes { datasource } } }", vars: map[string]any{"n": "5"}}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"Int variable from a fraction", call{body: `{"query":"query($n: Int) { searchPackages(first: $n) { nodes { datasource } } }","variables":{"n":5.5}}`}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		// Int is a signed 32-bit integer (GraphQL input coercion): a variable
		// outside the range does not coerce, a literal outside it fails a rule
		// of the validation of the document, also as a default value.
		{"Int variable above 32 bits", call{query: "query($n: Int) { searchPackages(first: $n) { nodes { datasource } } }", vars: map[string]any{"n": int64(2147483648)}}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"Int variable below 32 bits", call{query: "query($n: Int) { searchPackages(first: $n) { nodes { datasource } } }", vars: map[string]any{"n": int64(-3000000000)}}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"Int variable of 64 bits", call{query: "query($n: Int) { searchPackages(first: $n) { nodes { datasource } } }", vars: map[string]any{"n": int64(9223372036854775807)}}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"Int literal above 32 bits", call{query: "{ searchPackages(first: 2147483648) { nodes { datasource } } }"}, "GRAPHQL_VALIDATION_FAILED", 200, "error", false},
		{"Int literal below 32 bits", call{query: "{ searchPackages(first: -2147483649) { nodes { datasource } } }"}, "GRAPHQL_VALIDATION_FAILED", 200, "error", false},
		{"Int default value above 32 bits", call{query: "query($n: Int = 3000000000) { searchPackages(first: $n) { nodes { datasource } } }"}, "GRAPHQL_VALIDATION_FAILED", 200, "error", false},
		{"String variable from a number", call{query: "query($p: String) { searchPackages(packageNameContains: $p) { nodes { datasource } } }", vars: map[string]any{"p": 12}}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"String variable from a boolean", call{query: "query($p: String) { searchPackages(packageNameContains: $p) { nodes { datasource } } }", vars: map[string]any{"p": true}}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"Boolean variable from a string", call{query: "query($d: Boolean) { searchPackages(deprecated: $d) { nodes { datasource } } }", vars: map[string]any{"d": "true"}}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"Boolean variable from a number", call{query: "query($d: Boolean) { searchPackages(deprecated: $d) { nodes { datasource } } }", vars: map[string]any{"d": 1}}, "GRAPHQL_VALIDATION_FAILED", 400, "error", false},
		{"body not an object", call{body: `[]`}, "BAD_REQUEST", 400, "error", false},
		{"body not JSON", call{body: `{"query":`}, "BAD_REQUEST", 400, "error", false},
		{"data after the object", call{body: `{"query":"{ __typename }"} {}`}, "BAD_REQUEST", 400, "error", false},
		{"unknown member", call{body: `{"query":"{ __typename }","foo":1}`}, "BAD_REQUEST", 400, "error", false},
		{"member in other case", call{body: `{"Query":"{ __typename }"}`}, "BAD_REQUEST", 400, "error", false},
		{"query missing", call{body: `{}`}, "BAD_REQUEST", 400, "error", false},
		{"query null", call{body: `{"query":null}`}, "BAD_REQUEST", 400, "error", false},
		{"query not a string", call{body: `{"query":1}`}, "BAD_REQUEST", 400, "error", false},
		{"variables not an object", call{body: `{"query":"{ __typename }","variables":[]}`}, "BAD_REQUEST", 400, "error", false},
		{"variables a string", call{body: `{"query":"{ __typename }","variables":"{}"}`}, "BAD_REQUEST", 400, "error", false},
		{"operationName not a string", call{body: `{"query":"{ __typename }","operationName":1}`}, "BAD_REQUEST", 400, "error", false},
		{"extensions not an object", call{body: `{"query":"{ __typename }","extensions":"x"}`}, "BAD_REQUEST", 400, "error", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, m := range []struct {
				mode, accept string
				want         int
			}{{"strict", "", 400}, {"strict", grj, 400}, {"ee", grj, 400}, {"ee", "", c.eeJSON}} {
				e := newEnv(t)
				cl := c.c
				cl.mode, cl.accept = m.mode, m.accept
				a := e.do(cl)
				e.checkShape(a)
				if a.code != m.want || a.code0() != c.code {
					t.Fatalf("%s %q: got %d %s, want %d %s", m.mode, m.accept, a.code, a.body, m.want, c.code)
				}
				if a.hasKey("data") {
					t.Fatalf("%s %q: data present: %s", m.mode, m.accept, a.body)
				}
				if e.store.calls != 0 {
					t.Fatalf("the store ran")
				}
				if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues(string(orSystem(cl.endpoint)), c.result)); n != 1 {
					t.Fatalf("metric result %s: %v", c.result, n)
				}
			}
		})
	}
}

// tokenDocument builds a valid query document of exactly n tokens (n at
// least 99): chains of 32 inline fragments without a type condition ("...
// {" and "}" are 3 tokens a level) around one __typename, then plain
// __typename fields to fill up. The document has fewer than 200 fields,
// costs one unit a field and has depth 1.
func tokenDocument(n int) string {
	const levels = 32
	chain := strings.Repeat("... { ", levels) + "__typename" + strings.Repeat(" }", levels) + " "
	const chainTokens = 3*levels + 1
	inner := n - 2 // "{" and "}"
	var b strings.Builder
	b.WriteString("{ ")
	b.WriteString(strings.Repeat(chain, inner/chainTokens))
	b.WriteString(strings.Repeat("__typename ", inner%chainTokens))
	b.WriteString("}")
	return b.String()
}

// countTokens counts the tokens of a document as the gqlparser lexer reads
// them, without the end of the input (the parser counts only the tokens it
// consumes).
func countTokens(t *testing.T, q string) int {
	t.Helper()
	l := lexer.New(&ast.Source{Input: q})
	n := 0
	for {
		tok, err := l.ReadToken()
		if err != nil {
			t.Fatal(err)
		}
		if tok.Kind == lexer.EOF {
			return n
		}
		n++
	}
}

// UT-14 (Spec 7.7 "Parser limit"): "A query document with more than 10000
// tokens ... gets the parse error (GRAPHQL_PARSE_FAILED)". The literal
// boundary: a valid document of 10000 tokens runs, one of 10001 tokens is
// refused with the parse error before any other check, in both modes.
func TestParserTokenBoundary(t *testing.T) {
	for _, c := range []struct {
		tokens int
		parse  bool
	}{{10000, false}, {10001, true}} {
		q := tokenDocument(c.tokens)
		if got := countTokens(t, q); got != c.tokens {
			t.Fatalf("the document has %d tokens, want %d", got, c.tokens)
		}
		for _, mode := range []string{"strict", "ee"} {
			e := newEnv(t)
			a := e.do(call{query: q, mode: mode, accept: "application/graphql-response+json"})
			if c.parse {
				if a.code != http.StatusBadRequest || a.code0() != "GRAPHQL_PARSE_FAILED" {
					t.Errorf("%s, %d tokens: got %d %.300s, want 400 GRAPHQL_PARSE_FAILED", mode, c.tokens, a.code, a.body)
				}
				continue
			}
			if a.code != http.StatusOK || len(a.errs) != 0 || !strings.HasPrefix(string(a.data), `{"__typename":"Query"`) {
				t.Errorf("%s, %d tokens: got %d %.300s, want 200 with data", mode, c.tokens, a.code, a.body)
			}
		}
	}
}

// UT-14 (Spec 7.7 "Request errors": a variable that does not coerce gets
// 400): the error names the variable in its path; values of the right JSON
// type pass and reach the store; null passes for a nullable variable.
func TestVariableCoercion(t *testing.T) {
	e := newEnv(t)
	a := e.do(call{query: "query($n: Int) { searchPackages(first: $n) { nodes { datasource } } }", vars: map[string]any{"n": "5"}})
	if a.code != 400 || len(a.errs) != 1 || fmt.Sprint(a.errs[0].Path) != "[variable n]" || strings.Contains(a.errs[0].Message, `"5"`) {
		t.Fatalf("%d %s", a.code, a.body)
	}
	for _, c := range []struct {
		name  string
		query string
		vars  map[string]any
		check func() bool
	}{
		{"Int from an integer", "query($n: Int) { searchUsages(first: $n) { nodes { packageName } } }", map[string]any{"n": 5},
			func() bool { return e.store.lastFirst == 5 }},
		{"Int null", "query($n: Int) { searchUsages(first: $n) { nodes { packageName } } }", map[string]any{"n": nil},
			func() bool { return e.store.lastFirst == 50 }},
		{"String from a numeric string", "query($p: String) { searchUsages(packageName: $p) { nodes { packageName } } }", map[string]any{"p": "12"},
			func() bool { return e.store.lastUFilter.PackageName != nil && *e.store.lastUFilter.PackageName == "12" }},
		{"Boolean from a boolean", "query($d: Boolean) { searchUsages(deprecated: $d) { nodes { packageName } } }", map[string]any{"d": true},
			func() bool { return e.store.lastUFilter.Deprecated != nil && *e.store.lastUFilter.Deprecated }},
	} {
		a := e.do(call{query: c.query, vars: c.vars})
		if a.code != 200 || len(a.errs) > 0 || !c.check() {
			t.Errorf("%s: %d %s", c.name, a.code, a.body)
		}
	}
}

// UT-14 (Spec 7.7 "Request errors"): the coercion rules of the built-in
// scalars and of list types, also for the types that the SDL does not use
// in an argument (Float, ID, lists).
func TestCoerces(t *testing.T) {
	named := func(n string) *ast.Type { return ast.NamedType(n, nil) }
	list := func(t *ast.Type) *ast.Type { return ast.ListType(t, nil) }
	for _, c := range []struct {
		typ *ast.Type
		v   any
		ok  bool
	}{
		{named("Int"), json.Number("5"), true},
		{named("Int"), json.Number("-5"), true},
		{named("Int"), json.Number("2147483647"), true},
		{named("Int"), json.Number("-2147483648"), true},
		{named("Int"), json.Number("2147483648"), false},
		{named("Int"), json.Number("-2147483649"), false},
		{named("Int"), json.Number("9223372036854775807"), false},
		{named("Int"), json.Number("5.5"), false},
		{named("Int"), "5", false},
		{named("Int"), true, false},
		{named("Float"), json.Number("5.5"), true},
		{named("Float"), json.Number("5"), true},
		{named("Float"), "5.5", false},
		{named("String"), "x", true},
		{named("String"), json.Number("12"), false},
		{named("String"), false, false},
		{named("String"), []any{"x"}, false},
		{named("String"), map[string]any{}, false},
		{named("Boolean"), true, true},
		{named("Boolean"), "true", false},
		{named("Boolean"), json.Number("1"), false},
		{named("ID"), "abc", true},
		{named("ID"), json.Number("7"), true},
		{named("Int"), nil, true},
		{list(named("Int")), []any{json.Number("1"), json.Number("2")}, true},
		{list(named("Int")), []any{json.Number("1"), "2"}, false},
		{list(named("Int")), []any{json.Number("1"), json.Number("2147483648")}, false},
		{list(named("Int")), json.Number("1"), true},
		{list(named("Int")), "1", false},
		{list(list(named("String"))), []any{[]any{"a"}, []any{json.Number("1")}}, false},
		{list(named("String")), []any{nil, "a"}, true},
	} {
		if got := coerces(c.typ, c.v) == ""; got != c.ok {
			t.Errorf("%s with %#v: ok %v, want %v", c.typ, c.v, got, c.ok)
		}
	}
}

// UT-14 (Spec 7.7 "Request errors": a failed rule of the validation of the
// document): validate refuses an Int literal outside the signed 32-bit
// range in each place of a value, also a default value, a list element and
// a field of an input object, and only for the type Int. A literal outside
// 64 bits gets only the error of ValuesOfCorrectType.
func TestIntRangeRule(t *testing.T) {
	schema := gqlparser.MustLoadSchema(&ast.Source{Input: `
type Query { f(i: Int, l: [Int], o: In, fl: Float, id: ID): Int }
input In { x: Int }`})
	for _, c := range []struct {
		query string
		errs  int
	}{
		{"{ f(i: 2147483647) }", 0},
		{"{ f(i: -2147483648) }", 0},
		{"{ f(i: 2147483648) }", 1},
		{"{ f(i: -2147483649) }", 1},
		{"{ f(i: 9223372036854775807) }", 1},
		{"{ f(i: 9223372036854775808) }", 1}, // ValuesOfCorrectType alone
		{"{ f(l: [1, 2147483648, -2147483649]) }", 2},
		{"{ f(o: {x: 3000000000}) }", 1},
		{"query($n: Int = 3000000000) { f(i: $n) }", 1},
		{"query($n: [Int] = [3000000000]) { f(l: $n) }", 1},
		{"{ f(fl: 3000000000, id: 3000000000) }", 0},
	} {
		doc, err := parser.ParseQuery(&ast.Source{Input: c.query})
		if err != nil {
			t.Fatal(err)
		}
		errs := validate(schema, doc)
		if len(errs) != c.errs {
			t.Errorf("%s: %d errors, want %d: %v", c.query, len(errs), c.errs, errs)
		}
		for _, e := range errs {
			if !strings.HasPrefix(e.Message, "Int cannot represent non 32-bit signed integer value: ") ||
				e.Extensions["code"] != "GRAPHQL_VALIDATION_FAILED" {
				t.Errorf("%s: %s %v", c.query, e.Message, e.Extensions)
			}
		}
	}
}

func orSystem(e pkgindex.Endpoint) pkgindex.Endpoint {
	if e == "" {
		return pkgindex.EndpointSystem
	}
	return e
}

// UT-14 (M5 C-14): variables and operationName may be null, extensions is an
// object or null and is ignored.
func TestNullMembersPass(t *testing.T) {
	e := newEnv(t)
	for _, body := range []string{
		`{"query":"{ __typename }","variables":null,"operationName":null,"extensions":null}`,
		`{"query":"{ __typename }","variables":{},"extensions":{"persistedQuery":{"version":1}}}`,
		`{"query":"query A { __typename }","operationName":"A"}`,
	} {
		a := e.do(call{body: body})
		if a.code != 200 || len(a.errs) > 0 || string(a.data) != `{"__typename":"Query"}` {
			t.Errorf("%s: %d %s", body, a.code, a.body)
		}
	}
}

// UT-14 (Spec 7.7 Usage and UpdateTarget field tables; M5 Q-18): the field
// mapping, and the update targets are read only when selected. A stored ""
// of depName and updateType stays "" and only nil is null (Spec 7.7
// "Index writes": an empty value is valid for a nullable field).
func TestUsageFields(t *testing.T) {
	e := newEnv(t)
	at := time.Date(2026, 12, 24, 10, 11, 12, 345678901, time.UTC)
	s := func(v string) *string { return &v }
	tr, pr := true, int64(42)
	e.store.usages = []pkgindex.Usage{
		{ID: 1, Repository: "coderpunch/a", PackageName: "lodash", Datasource: "npm", RegistryURL: "__unknown__", BaseBranch: "main",
			PackageFilePath: "package.json", Manager: "npm", DepType: "dependencies", DepName: s("lodash"), CurrentValue: s("^4.0.0"),
			LockedVersion: s("4.17.20"), Deprecated: &tr, DeprecationMessage: s("old"), ReplacementName: s("lodash-es"), IndexedAt: at,
			UpdateTargets: []pkgindex.UpdateTarget{{UpdateType: s("minor"), ToVersion: s("4.17.21"), BranchName: "renovate/lodash", PRNumber: &pr, State: "pr-created", IndexedAt: at}}},
		{ID: 2, Repository: "coderpunch/b", PackageName: "x", Datasource: "npm", RegistryURL: "https://r/", DepName: s(""), ReplacementName: s(""), IndexedAt: at,
			UpdateTargets: []pkgindex.UpdateTarget{{UpdateType: s(""), BranchName: "renovate/x", State: "unknown", IndexedAt: at},
				{BranchName: "renovate/y", State: "unknown", IndexedAt: at}}},
		{ID: 3, Repository: "coderpunch/c", PackageName: "y", Datasource: "npm", RegistryURL: "https://r/", IndexedAt: at},
	}
	const q = `{ searchUsages { nodes { repository { fullName } packageName depName currentValue lockedVersion deprecated abandoned
		replacement { newName } indexedAt ...T } } } fragment T on Usage { updateTargets { updateType toVersion updateState { branchName prNumber state indexedAt } } }`
	a := e.do(call{query: q})
	if !e.store.lastTargets {
		t.Fatal("updateTargets selected through a fragment, but not loaded")
	}
	want := `{"searchUsages":{"nodes":[` +
		`{"repository":{"fullName":"coderpunch/a"},"packageName":"lodash","depName":"lodash","currentValue":"^4.0.0","lockedVersion":"4.17.20","deprecated":true,"abandoned":null,"replacement":{"newName":"lodash-es"},"indexedAt":"2026-12-24T10:11:12.345Z","updateTargets":[{"updateType":"minor","toVersion":"4.17.21","updateState":{"branchName":"renovate/lodash","prNumber":42,"state":"pr-created","indexedAt":"2026-12-24T10:11:12.345Z"}}]},` +
		`{"repository":{"fullName":"coderpunch/b"},"packageName":"x","depName":"","currentValue":null,"lockedVersion":null,"deprecated":null,"abandoned":null,"replacement":{"newName":null},"indexedAt":"2026-12-24T10:11:12.345Z","updateTargets":[{"updateType":"","toVersion":null,"updateState":{"branchName":"renovate/x","prNumber":null,"state":"unknown","indexedAt":"2026-12-24T10:11:12.345Z"}},{"updateType":null,"toVersion":null,"updateState":{"branchName":"renovate/y","prNumber":null,"state":"unknown","indexedAt":"2026-12-24T10:11:12.345Z"}}]},` +
		`{"repository":{"fullName":"coderpunch/c"},"packageName":"y","depName":null,"currentValue":null,"lockedVersion":null,"deprecated":null,"abandoned":null,"replacement":null,"indexedAt":"2026-12-24T10:11:12.345Z","updateTargets":[]}]}}`
	if a.code != 200 || string(a.data) != want {
		t.Fatalf("got %d\n%s\nwant\n%s", a.code, a.data, want)
	}
	e.do(call{query: "{ searchUsages { nodes { packageName } } }"})
	if e.store.lastTargets {
		t.Fatal("updateTargets loaded without selection")
	}
}

// UT-14 (Spec 7.7 "Schema summary", Spec 7.2 rule 5; M5 Q-28): the scope
// comes from the call; an empty scope lists nothing without a query; the
// filters reach the store as given.
func TestScopeAndFilters(t *testing.T) {
	e := newEnv(t)
	scope := pkgindex.Scope{Kind: pkgindex.ScopeRepo, RepoID: 9}
	a := e.do(call{endpoint: pkgindex.EndpointRepo, scope: scope, query: `{ searchUsages(datasource: "npm", packageNameContains: "lo_d%", registryUrl: "", deprecated: false) { nodes { packageName } } }`})
	if a.code != 200 || e.store.lastScope != scope {
		t.Fatalf("%d %s scope %+v", a.code, a.body, e.store.lastScope)
	}
	f := e.store.lastUFilter
	if *f.Datasource != "npm" || *f.PackageNameContains != "lo_d%" || *f.RegistryURL != "" || *f.Deprecated || f.PackageName != nil || f.Abandoned != nil {
		t.Fatalf("filter %+v", f)
	}
	e.store.calls = 0
	a = e.do(call{scope: pkgindex.Scope{Kind: pkgindex.ScopeEmpty}, query: "{ searchUsages { nodes { packageName } } searchPackages { nodes { datasource } } }"})
	if want := `{"searchUsages":{"nodes":[]},"searchPackages":{"nodes":[]}}`; a.code != 200 || string(a.data) != want || e.store.calls != 0 {
		t.Fatalf("empty scope: %d %s calls %d", a.code, a.body, e.store.calls)
	}
}

// UT-14 (Spec 7.7 "Filter semantics", EE-161, and the filter table): each
// argument of searchUsages reaches its own member of pkgindex.UsageFilter,
// and every other member stays nil (absent), so that the store combines
// exactly the supplied filters with AND.
func TestUsageFilterArguments(t *testing.T) {
	str := func(v string) *string { return &v }
	b := func(v bool) *bool { return &v }
	for _, c := range []struct {
		arg  string
		want pkgindex.UsageFilter
	}{
		{`datasource: "npm"`, pkgindex.UsageFilter{Datasource: str("npm")}},
		{`packageName: "lodash"`, pkgindex.UsageFilter{PackageName: str("lodash")}},
		{`packageNameContains: "lod"`, pkgindex.UsageFilter{PackageNameContains: str("lod")}},
		{`registryUrl: "https://r/"`, pkgindex.UsageFilter{RegistryURL: str("https://r/")}},
		{`currentValue: "^4.0.0"`, pkgindex.UsageFilter{CurrentValue: str("^4.0.0")}},
		{`currentDigest: "sha256:a"`, pkgindex.UsageFilter{CurrentDigest: str("sha256:a")}},
		{`lockedVersion: "4.17.20"`, pkgindex.UsageFilter{LockedVersion: str("4.17.20")}},
		{`abandoned: true`, pkgindex.UsageFilter{Abandoned: b(true)}},
		{`abandoned: false`, pkgindex.UsageFilter{Abandoned: b(false)}},
		{`deprecated: true`, pkgindex.UsageFilter{Deprecated: b(true)}},
		{`replacementAvailable: true`, pkgindex.UsageFilter{ReplacementAvailable: b(true)}},
	} {
		for _, ep := range []pkgindex.Endpoint{pkgindex.EndpointSystem, pkgindex.EndpointRepo} {
			e := newEnv(t)
			a := e.do(call{endpoint: ep, query: "{ searchUsages(" + c.arg + ") { nodes { packageName } } }"})
			if a.code != 200 || len(a.errs) > 0 || e.store.calls != 1 {
				t.Fatalf("%s %s: %d %s", ep, c.arg, a.code, a.body)
			}
			if got := e.store.lastUFilter; !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s %s: filter %s, want %s", ep, c.arg, got.Canonical(), c.want.Canonical())
			}
		}
	}
}

// UT-14 (Spec 7.7 "Filter semantics", EE-161): each filter argument of
// searchPackages reaches its own member of pkgindex.PackageFilter, and
// every other member stays nil.
func TestPackageFilterArguments(t *testing.T) {
	str := func(v string) *string { return &v }
	b := func(v bool) *bool { return &v }
	for _, c := range []struct {
		arg  string
		want pkgindex.PackageFilter
	}{
		{`packageNameContains: "lod"`, pkgindex.PackageFilter{PackageNameContains: str("lod")}},
		{`registryUrl: "https://r/"`, pkgindex.PackageFilter{RegistryURL: str("https://r/")}},
		{`abandoned: true`, pkgindex.PackageFilter{Abandoned: b(true)}},
		{`abandoned: false`, pkgindex.PackageFilter{Abandoned: b(false)}},
		{`deprecated: true`, pkgindex.PackageFilter{Deprecated: b(true)}},
		{`replacementAvailable: true`, pkgindex.PackageFilter{ReplacementAvailable: b(true)}},
	} {
		e := newEnv(t)
		a := e.do(call{query: "{ searchPackages(" + c.arg + ") { nodes { datasource } } }"})
		if a.code != 200 || len(a.errs) > 0 || e.store.calls != 1 {
			t.Fatalf("%s: %d %s", c.arg, a.code, a.body)
		}
		if got := e.store.lastPFilter; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: filter %s, want %s", c.arg, got.Canonical(), c.want.Canonical())
		}
	}
}

// releaseCheckWriter is a ResponseWriter that records whether the database
// connection of the request was released before the first byte of the
// response.
type releaseCheckWriter struct {
	*httptest.ResponseRecorder
	released      *int
	releasedFirst bool
	wrote         bool
}

func (w *releaseCheckWriter) mark() {
	if !w.wrote {
		w.wrote = true
		w.releasedFirst = *w.released > 0
	}
}

func (w *releaseCheckWriter) WriteHeader(code int) { w.mark(); w.ResponseRecorder.WriteHeader(code) }

func (w *releaseCheckWriter) Write(b []byte) (int, error) {
	w.mark()
	return w.ResponseRecorder.Write(b)
}

// Spec 7.7 "Time limit" and Spec 9.2 database.maxConnections (the api
// pool of 16 connections is shared with the task workers, the inbox
// workers, the events lease and the publisher): the connection of a
// request goes back to the pool when the operation ends, before the
// response is written, so that a slow client does not hold it up to the
// write deadline; it is released exactly once.
func TestConnectionReleasedBeforeWrite(t *testing.T) {
	for _, q := range []string{"{ searchPackages { nodes { datasource } } }", "{ searchPackages { nodes { nope } } }"} {
		released := 0
		e := newEnv(t, func(o *Options) {
			o.Acquire = func(context.Context) (pkgindex.Querier, func(), error) {
				return nil, func() { released++ }, nil
			}
		})
		e.store.packages = []pkgindex.PackageSummary{{Datasource: "npm", PackageName: "a", RegistryURL: "__unknown__"}}
		w := &releaseCheckWriter{ResponseRecorder: httptest.NewRecorder(), released: &released}
		body := `{"query":"` + q + `"}`
		e.srv.Serve(w, httptest.NewRequest(http.MethodPost, "/", nil),
			pkgindex.GraphQLCall{Endpoint: pkgindex.EndpointSystem, Scope: pkgindex.Scope{Kind: pkgindex.ScopeSystem}, Body: []byte(body), Mode: "strict"})
		acquired := w.Code == http.StatusOK
		switch {
		case !w.wrote:
			t.Errorf("%s: no response", q)
		case acquired && !w.releasedFirst:
			t.Errorf("%s: the connection was released after the start of the response (%d %s)", q, w.Code, w.Body.String())
		case acquired && released != 1:
			t.Errorf("%s: the connection was released %d times, want 1", q, released)
		case !acquired && released != 0:
			t.Errorf("%s: a refused request released %d connections", q, released)
		}
	}
}

// Spec 7.7 "Faults" and "Time limit" (M5 Q-26, Q-27).
func TestFaults(t *testing.T) {
	const q = "{ searchPackages { nodes { datasource } } }"
	t.Run("no connection", func(t *testing.T) {
		e := newEnv(t, func(o *Options) {
			o.Acquire = func(context.Context) (pkgindex.Querier, func(), error) {
				return nil, nil, errors.New("dial tcp 10.0.0.1:5432: secret host")
			}
		})
		r := httptest.NewRequest(http.MethodPost, "/system/v1beta1/packages/graphql", nil)
		w := httptest.NewRecorder()
		e.srv.Serve(w, r, pkgindex.GraphQLCall{Endpoint: pkgindex.EndpointOrg, Scope: pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: 1}, Body: []byte(`{"query":"` + q + `"}`), Mode: "ee"})
		if w.Code != 500 || !strings.Contains(w.Body.String(), `"plumblineCode":"internal"`) || strings.Contains(w.Body.String(), "secret") ||
			w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues("org", "error")); n != 1 {
			t.Fatalf("metric %v", n)
		}
	})
	t.Run("time limit before the operation", func(t *testing.T) {
		e := newEnv(t, func(o *Options) {
			o.TimeLimit = 20 * time.Millisecond
			o.Acquire = func(ctx context.Context) (pkgindex.Querier, func(), error) {
				<-ctx.Done()
				return nil, func() {}, nil
			}
		})
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		w := httptest.NewRecorder()
		e.srv.Serve(w, r, pkgindex.GraphQLCall{Endpoint: pkgindex.EndpointSystem, Scope: pkgindex.Scope{Kind: pkgindex.ScopeSystem}, Body: []byte(`{"query":"` + q + `"}`), Mode: "strict"})
		if w.Code != 500 || !strings.Contains(w.Body.String(), `"plumblineCode":"internal"`) {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
	t.Run("time limit during the operation", func(t *testing.T) {
		e := newEnv(t, func(o *Options) { o.TimeLimit = 30 * time.Millisecond })
		e.store.block = true
		a := e.do(call{query: q})
		if a.code != 200 || a.code0() != CodeInternal || a.errs[0].Message != "time limit" || string(a.data) != "null" {
			t.Fatalf("%d %s", a.code, a.body)
		}
		if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues("system", "error")); n != 1 {
			t.Fatalf("metric %v", n)
		}
	})
	t.Run("time limit after the store", func(t *testing.T) {
		// The store answers after the end of the time limit: the fields
		// below the root field do not resolve ("null for the fields that
		// did not finish").
		e := newEnv(t, func(o *Options) { o.TimeLimit = 30 * time.Millisecond })
		e.store.blockOK = true
		e.store.usages = []pkgindex.Usage{{Repository: "acme/a", PackageName: "lodash"}}
		a := e.do(call{query: "{ searchUsages { nodes { packageName } } }"})
		e.checkShape(a)
		if a.code != 200 || len(a.errs) != 1 || a.code0() != CodeInternal || a.errs[0].Message != "time limit" || string(a.data) != "null" {
			t.Fatalf("%d %s", a.code, a.body)
		}
		if p := fmt.Sprint(a.errs[0].Path); p != "[searchUsages nodes]" {
			t.Fatalf("path %s", p)
		}
		if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues("system", "error")); n != 1 {
			t.Fatalf("metric %v", n)
		}
	})
	t.Run("store error", func(t *testing.T) {
		e := newEnv(t)
		e.store.err = errors.New(`ERROR: relation "x" (SQLSTATE 42P01) password=hunter2`)
		a := e.do(call{query: q})
		e.checkShape(a)
		if a.code != 200 || a.code0() != CodeInternal || a.errs[0].Message != "internal error" || string(a.data) != "null" ||
			strings.Contains(a.body, "hunter2") || strings.Contains(a.body, "SQLSTATE") {
			t.Fatalf("%d %s", a.code, a.body)
		}
		if len(a.errs[0].Path) != 1 || a.errs[0].Path[0] != "searchPackages" {
			t.Fatalf("path %v", a.errs[0].Path)
		}
	})
	t.Run("panic", func(t *testing.T) {
		e := newEnv(t)
		e.store.panicMsg = "boom secret"
		a := e.do(call{query: q})
		if a.code != 200 || a.code0() != CodeInternal || strings.Contains(a.body, "secret") {
			t.Fatalf("%d %s", a.code, a.body)
		}
	})
}

// Spec 7.2 (no database or driver text in a response) and Spec 7.7
// "Faults": the error presenter turns an error without an extensions.code
// into INTERNAL_SERVER_ERROR with a fixed message, also a GraphQL error
// without a code; an error with a code passes unchanged.
func TestPresentError(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	raw := `ERROR: relation "x" (SQLSTATE 42P01) password=hunter2`
	for _, err := range []error{errors.New(raw), &gqlerror.Error{Message: raw}, fmt.Errorf("wrapped: %w", &gqlerror.Error{Message: raw})} {
		ge := e.srv.presentError(ctx, err)
		if ge.Message != "internal error" || ge.Extensions["code"] != CodeInternal ||
			strings.Contains(ge.Message, "SQLSTATE") || strings.Contains(ge.Message, "hunter2") || len(ge.Extensions) != 1 {
			t.Errorf("%T: %+v", err, ge)
		}
	}
	coded := &gqlerror.Error{Message: "the cursor does not decode", Extensions: map[string]any{"code": CodeInvalidCursor}}
	if ge := e.srv.presentError(ctx, coded); ge.Message != coded.Message || ge.Extensions["code"] != CodeInvalidCursor {
		t.Errorf("coded error: %+v", ge)
	}
}

// Two root fields can resolve at the same time; the engine serializes the
// statements on the one connection (run with -race).
func TestConcurrentRootFields(t *testing.T) {
	e := newEnv(t)
	var mu sync.Mutex
	inside := 0
	q := &trackingQuerier{mu: &mu, inside: &inside, t: t}
	e = newEnv(t, func(o *Options) {
		o.Acquire = func(context.Context) (pkgindex.Querier, func(), error) { return q, func() {}, nil }
		o.Store = &serialStore{fakeStore: &fakeStore{}, q: q}
	})
	a := e.do(call{query: "{ a: searchPackages { nodes { datasource } } b: searchPackages { nodes { datasource } } c: searchUsages { nodes { packageName } } }"})
	if a.code != 200 || len(a.errs) > 0 {
		t.Fatalf("%d %s", a.code, a.body)
	}
}

type trackingQuerier struct {
	pkgindex.Querier
	mu     *sync.Mutex
	inside *int
	t      *testing.T
}

func (q *trackingQuerier) use() {
	q.mu.Lock()
	*q.inside++
	n := *q.inside
	q.mu.Unlock()
	if n > 1 {
		q.t.Error("two statements on one connection at the same time")
	}
	time.Sleep(5 * time.Millisecond)
	q.mu.Lock()
	*q.inside--
	q.mu.Unlock()
}

type serialStore struct {
	*fakeStore
	q *trackingQuerier
}

func (s *serialStore) SearchUsages(ctx context.Context, q pkgindex.Querier, sc pkgindex.Scope, f pkgindex.UsageFilter, a *pkgindex.UsageKey, n int, w bool) (pkgindex.Page[pkgindex.Usage], error) {
	q.(*trackingQuerier).use()
	return s.fakeStore.SearchUsages(ctx, q, sc, f, a, n, w)
}

func (s *serialStore) SearchPackages(ctx context.Context, q pkgindex.Querier, sc pkgindex.Scope, f pkgindex.PackageFilter, a *pkgindex.PackageKey, n int) (pkgindex.Page[pkgindex.PackageSummary], error) {
	q.(*trackingQuerier).use()
	return s.fakeStore.SearchPackages(ctx, q, sc, f, a, n)
}

// Spec 10.4.4 (M5 Q-31): one count per request with the endpoint label.
func TestMetricOK(t *testing.T) {
	e := newEnv(t)
	for _, ep := range []pkgindex.Endpoint{pkgindex.EndpointSystem, pkgindex.EndpointOrg, pkgindex.EndpointRepo} {
		if a := e.do(call{endpoint: ep, query: "{ searchUsages { nodes { packageName } } }"}); a.code != 200 {
			t.Fatalf("%s: %d %s", ep, a.code, a.body)
		}
		if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues(string(ep), "ok")); n != 1 {
			t.Errorf("%s ok: %v", ep, n)
		}
	}
	e.do(call{query: "{ searchPackages(first: 0) { nodes { datasource } } }"})
	if n := testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues("system", "error")); n != 1 {
		t.Errorf("error: %v", n)
	}
}

func TestNewOptions(t *testing.T) {
	acq := func(context.Context) (pkgindex.Querier, func(), error) { return nil, func() {}, nil }
	for _, o := range []Options{
		{Acquire: acq, MaxDepth: 1, MaxCost: 1},
		{Store: &fakeStore{}, MaxDepth: 1, MaxCost: 1},
		{Store: &fakeStore{}, Acquire: acq, MaxDepth: 0, MaxCost: 1},
		{Store: &fakeStore{}, Acquire: acq, MaxDepth: 1, MaxCost: 0},
	} {
		if _, err := New(o); err == nil {
			t.Errorf("New(%+v) accepted", o)
		}
	}
}

// The repository schema has no searchPackages and the root RepositoryQuery
// (Spec 7.7 "Schema summary").
func TestRepositorySchemaRoot(t *testing.T) {
	e := newEnv(t)
	a := e.do(call{endpoint: pkgindex.EndpointRepo, query: "{ __typename }"})
	if !bytes.Equal(a.data, []byte(`{"__typename":"RepositoryQuery"}`)) {
		t.Fatalf("%s", a.body)
	}
}
