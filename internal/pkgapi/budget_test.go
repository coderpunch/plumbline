package pkgapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	rtmetrics "runtime/metrics"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/99designs/gqlgen/graphql"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/gqlerror"
	"github.com/vektah/gqlparser/v2/parser"

	"github.com/coderpunch/plumbline/internal/conformance/gqlschema"
	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// bigStore is a Store with an endless index: each usage has values made
// with value and the given number of update targets, and a page ends as a
// page of pkgindex.PG. Each value has its own memory.
type bigStore struct {
	*fakeStore
	value   func() string
	targets int
	budget  atomic.Pointer[budget] // of the last request
}

func (s *bigStore) SearchUsages(ctx context.Context, _ pkgindex.Querier, _ pkgindex.Scope, _ pkgindex.UsageFilter, _ *pkgindex.UsageKey, first int, withTargets bool) (pkgindex.Page[pkgindex.Usage], error) {
	s.budget.Store(requestFrom(ctx).budget)
	page := pkgindex.Page[pkgindex.Usage]{HasNext: true}
	p := func() *string { v := s.value(); return &v }
	size := 0
	for i := range first {
		u := pkgindex.Usage{ID: int64(i + 1), Repository: strings.Repeat("r", 30), PackageName: strings.Repeat("p", 30),
			Datasource: strings.Repeat("d", 8), RegistryURL: strings.Repeat("u", 35), BaseBranch: "main" + strings.Repeat("b", 9),
			PackageFilePath: s.value(), Manager: strings.Repeat("m", 8), DepType: s.value(), DepName: p(), CurrentValue: p(),
			CurrentDigest: p(), LockedVersion: p(), SourceURL: p(), SkipReason: p(), DeprecationMessage: p(), ReplacementName: p(),
			IndexedAt: time.Now()}
		for range s.targets {
			if !withTargets {
				break
			}
			u.UpdateTargets = append(u.UpdateTargets, pkgindex.UpdateTarget{UpdateType: p(), ToVersion: p(), ToDigest: p(), ToValue: p(),
				BranchName: strings.Repeat("b", 30), State: "unknown", IndexedAt: time.Now()})
		}
		if size += u.Bytes(); size > pkgindex.MaxPageBytes && i > 0 {
			break
		}
		page.Items = append(page.Items, u)
	}
	return page, nil
}

func repeated(s string) func() string {
	n := max(1, pkgindex.MaxValueBytes/len(s))
	return func() string { return strings.Repeat(s, n) }
}

func short() string { return strings.Repeat("v", 20) }

// introspectionLists is a query within the depth, cost and selection limits
// whose lists of introspection give k times the fields of all types, for
// each of the k aliases.
func introspectionLists(k int) string {
	return aliasChain("{ __schema { types { $ } } }", k, []aliasStep{{"__Type", "fields(includeDeprecated: true)"}, {"__Field", "type"}}, "__Type")
}

// Spec 7.7 "Memory budget": 4 KiB for each unit of api.graphql.maxCost, at
// least the budget of the initial value. An operation can use all of it;
// after one byte more, it stays above.
func TestBudgetSpend(t *testing.T) {
	doc, err := parser.ParseQuery(&ast.Source{Input: "{ __typename }"})
	if err != nil {
		t.Fatal(err)
	}
	set := doc.Operations[0].SelectionSet
	for maxCost, want := range map[int]int64{1: 40960000, 10000: 40960000, 10001: 40964096, 50000: 204800000} {
		if b := newBudget(maxCost, doc); b.limit != want {
			t.Errorf("maxCost %d: budget %d, want %d", maxCost, b.limit, want)
		}
	}
	b := newBudget(10000, doc)
	if !b.spend(b.limit-1) || !b.spend(1) || !b.spend(0) || b.over.Load() {
		t.Fatal("above the budget at its limit")
	}
	if b.spend(1) || !b.over.Load() || b.spend(0) || b.spendValue(nil, nil) || b.spendObjects(0, set) {
		t.Fatal("not above the budget after one byte more")
	}
	for _, n := range []int64{b.limit + 1, math.MaxInt64} {
		if b := newBudget(10000, doc); b.spend(n) || !b.over.Load() {
			t.Errorf("%d bytes are within a budget of %d", n, b.limit)
		}
	}
	// No product and no sum wraps around.
	for _, maxCost := range []int{1, 10000, math.MaxInt} {
		b := newBudget(maxCost, doc)
		if b.limit <= 0 || b.spendObjects(math.MaxInt, set) || !b.over.Load() {
			t.Errorf("maxCost %d: limit %d, not above the budget", maxCost, b.limit)
		}
	}
}

// Spec 7.7 "Memory budget": the length of a value in the answer is never
// above the length that counts, for each byte and each kind of character;
// it is the same without control characters.
func TestJSONLen(t *testing.T) {
	values := []string{"", "\u20ac", "\u2028\u2029", "\U0001f600", `a"b\c`, "<&>", strings.Repeat("x", 5000)}
	for b := range 256 {
		values = append(values, "a"+string([]byte{byte(b)})+"b")
	}
	for _, s := range values {
		var w bytes.Buffer
		graphql.MarshalString(s).MarshalGQL(&w)
		if n := pkgindex.JSONLen(s); n < w.Len() || (n != w.Len() && !strings.ContainsAny(s, "\t\r\n")) {
			t.Errorf("%.20q: %d bytes, the answer has %d", s, n, w.Len())
		}
	}
}

// metricOf is the count of a metric result of the System endpoint.
func (e *env) metricOf(result string) float64 {
	return testutil.ToFloat64(e.api.GraphQLRequests.WithLabelValues("system", result))
}

// UT-14 (Spec 7.7 "Memory budget"; Spec 11.5.2 TM-11): a query within the
// depth, cost and selection limits whose answer needs too much memory stops:
// 200 with data null and one COMPLEXITY_LIMIT_EXCEEDED error, in both modes.
func TestMemoryBudget(t *testing.T) {
	for _, c := range []struct {
		name, query string
		value       func() string
		targets     int
	}{
		{"lists of introspection", introspectionLists(21), short, 0},
		{"long aliases", "{ __schema { a: types { ...T } b: types { ...T } c: types { ...T } d: types { ...T } } } fragment T on __Type { fields { ...F } } fragment F on __Field { " +
			longAliases(200, "__typename") + "}", short, 0},
		{"pages of large values", aliases(5, "searchUsages(first: 500) { nodes { manager } }"), repeated("v"), 0},
		{"a value many times", "{ searchUsages(first: 40) { nodes { " + longAliases(200, "sourceUrl") + "} } }", repeated("v"), 0},
		{"update targets", "{ searchUsages(first: 300) { nodes { updateTargets { " + longAliases(20, "toVersion") + "} } } }", short, 1000},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, mode := range []string{"strict", "ee"} {
				released := 0
				e := newEnv(t, func(o *Options) {
					o.Store = &bigStore{fakeStore: &fakeStore{}, value: c.value, targets: c.targets}
					o.Acquire = func(context.Context) (pkgindex.Querier, func(), error) { return nil, func() { released++ }, nil }
				})
				a := e.do(call{query: c.query, mode: mode})
				e.checkShape(a)
				if a.code != http.StatusOK || string(a.data) != "null" || len(a.errs) != 1 || a.code0() != CodeComplexityExceeded ||
					!strings.Contains(a.errs[0].Message, "memory budget") {
					t.Fatalf("%s: got %d %.300s", mode, a.code, a.body)
				}
				if e.metricOf("rejected-cost") != 1 || e.metricOf("error") != 0 || released != 1 {
					t.Errorf("%s: metric rejected-cost %v, error %v; released %d connections", mode, e.metricOf("rejected-cost"),
						e.metricOf("error"), released)
				}
				// The request gave its place back.
				if len(e.srv.slots) != 0 {
					t.Errorf("%s: %d places in use", mode, len(e.srv.slots))
				}
			}
		})
	}
}

func longAliases(n int, field string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s%03d: %s ", strings.Repeat("a", MaxNameLength-3), i, field)
	}
	return b.String()
}

// UT-14 (Spec 7.7 "Memory budget"): a query with one root field that
// selects each field one time never reaches the budget, also for the
// largest values and the most update targets of the index, so no repository
// can stop a client that reads all pages. Nor do the standard introspection
// query and the largest legal pages of small rows. With a low maxCost, a
// query with first 1 still gets the largest usage of the index.
func TestMemoryBudgetPasses(t *testing.T) {
	const maxCost = 10000
	all := strings.Replace(fullUsageQuery, "searchUsages", "searchUsages(first: 285)", 1) // cost 9976
	one := strings.Replace(fullUsageQuery, "searchUsages", "searchUsages(first: 1)", 1)   // cost 36
	targetsOf1MiB := pkgindex.MaxTargetBytes / (4 * (pkgindex.MaxValueBytes + 10))
	for _, c := range []struct {
		name, query string
		maxCost     int
		value       func() string
		targets     int
	}{
		{"introspection", gqlschema.IntrospectionQuery, maxCost, short, 0},
		{"4999 rows", "{ searchUsages(first: 4999) { nodes { manager } } }", maxCost, short, 0},
		{"3333 rows with targets", "{ searchUsages(first: 3333) { nodes { updateTargets { toVersion } } } }", maxCost, short, 3},
		{"all fields", all, maxCost, short, 5},
		{"all fields, large values", all, maxCost, repeated("v"), 0},
		{"all fields, quotes", all, maxCost, repeated(`"`), 0},
		{"all fields, control characters", all, maxCost, repeated("\x01"), 0},
		{"all fields, characters of 3 bytes", all, maxCost, repeated("\u2028"), 0},
		{"all fields, large targets", all, maxCost, repeated("v"), targetsOf1MiB},
		{"all fields, large targets of quotes", all, maxCost, repeated(`"`), targetsOf1MiB},
		{"all fields, large targets of control characters", all, maxCost, repeated("\x01"), targetsOf1MiB},
		{"all fields, many targets", all, maxCost, short, pkgindex.MaxTargets},
		{"all fields, many empty targets", all, maxCost, func() string { return "" }, pkgindex.MaxTargets},
		{"low maxCost, large targets", one, 36, repeated("\x01"), targetsOf1MiB},
		{"low maxCost, many targets", one, 36, short, pkgindex.MaxTargets},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := &bigStore{fakeStore: &fakeStore{}, value: c.value, targets: c.targets}
			e := newEnv(t, func(o *Options) { o.Store, o.MaxCost = st, c.maxCost })
			a := e.do(call{query: c.query})
			if a.code != http.StatusOK || len(a.errs) != 0 {
				t.Fatalf("got %d %.300s", a.code, a.body)
			}
			if b := st.budget.Load(); b != nil {
				t.Logf("%d of %d bytes, answer %d bytes", b.used.Load(), b.limit, len(a.body))
			}
			if n := strings.Count(a.body, `"manager"`); c.query == one && n != 1 {
				t.Errorf("%d usages, want 1", n)
			}
		})
	}
}

// Spec 7.7 "Memory budget"; Spec 10.2.3 (the memory limit of the api): the
// weights of the budget are upper bounds of the live heap of an operation,
// and a list takes no goroutine for each element (worker_limit of the
// gqlgen configuration), because the budget does not count the stacks.
//
// The measure runs in a process of its own whose collections stop the world.
// A concurrent collection also counts as live what the operation makes in the
// meantime, so on a busy machine its number can be above the budget.
func TestBudgetCoversTheHeap(t *testing.T) {
	const stw = "gcstoptheworld=1"
	if os.Getenv("GODEBUG") != stw {
		cmd := exec.Command(os.Args[0], "-test.run=^TestBudgetCoversTheHeap$", "-test.v")
		cmd.Env = append(os.Environ(), "GODEBUG="+stw)
		out, err := cmd.CombinedOutput()
		t.Logf("%s", out)
		if err != nil {
			t.Error(err)
		}
		return
	}
	defer debug.SetGCPercent(debug.SetGCPercent(10)) // the live heap is measured at the end of each collection
	const heap, routines = "/gc/heap/live:bytes", "/sched/goroutines:goroutines"
	read := func() (uint64, uint64) {
		s := []rtmetrics.Sample{{Name: heap}, {Name: routines}}
		rtmetrics.Read(s)
		return s[0].Value.Uint64(), s[1].Value.Uint64()
	}
	for _, c := range []struct {
		name, query string
		value       func() string
		targets     int
	}{
		{"lists of introspection", introspectionLists(21), short, 0},
		{"rows", "{ searchUsages(first: 4999) { nodes { __typename } } }", short, 0},
		{"targets", "{ searchUsages(first: 3333) { nodes { updateTargets { __typename } } } }", short, 900},
		{"large values", "{ searchUsages(first: 300) { nodes { currentValue currentDigest lockedVersion } } }", repeated("v"), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			st := &bigStore{fakeStore: &fakeStore{}, value: c.value, targets: c.targets}
			e := newEnv(t, func(o *Options) { o.Store, o.TimeLimit = st, time.Minute })
			body, err := json.Marshal(map[string]any{"query": c.query})
			if err != nil {
				t.Fatal(err)
			}
			runtime.GC()
			baseHeap, baseRoutines := read()
			var maxHeap, maxRoutines uint64
			done, stopped := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(stopped)
				for {
					h, r := read()
					maxHeap, maxRoutines = max(maxHeap, h), max(maxRoutines, r)
					select {
					case <-done:
						return
					case <-time.After(time.Millisecond):
					}
				}
			}()
			w := httptest.NewRecorder()
			w.Body = nil // the recorder would keep a copy of the answer
			e.srv.Serve(w, httptest.NewRequest(http.MethodPost, "/", nil), pkgindex.GraphQLCall{Endpoint: pkgindex.EndpointSystem,
				Scope: pkgindex.Scope{Kind: pkgindex.ScopeSystem}, Body: body, Mode: "strict"})
			close(done)
			<-stopped
			if w.Code != http.StatusOK {
				t.Fatalf("status %d", w.Code)
			}
			used := int64(e.srv.o.MaxCost) * costBytes // the operation without a page ends at the limit
			if b := st.budget.Load(); b != nil {
				used = b.used.Load()
			}
			live := int64(maxHeap) - int64(baseHeap)
			t.Logf("live heap %d KiB of %d KiB, %d goroutines", live>>10, used>>10, maxRoutines-baseRoutines)
			if live > used {
				t.Errorf("the operation used %d bytes of the heap, above the %d of its budget", live, used)
			}
			if maxRoutines > baseRoutines+20 {
				t.Errorf("%d goroutines", maxRoutines-baseRoutines)
			}
		})
	}
}

// gate is a place where requests wait: each one enters and stays until open
// is closed.
type gate struct {
	entered chan struct{}
	open    chan struct{}
}

func newGate() gate { return gate{make(chan struct{}, 100), make(chan struct{})} }

func (g gate) pass() {
	g.entered <- struct{}{}
	<-g.open
}

type gateStore struct {
	*fakeStore
	gate
}

func (s gateStore) SearchPackages(context.Context, pkgindex.Querier, pkgindex.Scope, pkgindex.PackageFilter, *pkgindex.PackageKey, int) (pkgindex.Page[pkgindex.PackageSummary], error) {
	s.pass()
	return pkgindex.Page[pkgindex.PackageSummary]{}, nil
}

// gateWriter is a client that does not read its response.
type gateWriter struct {
	*httptest.ResponseRecorder
	gate
	once *sync.Once
}

func (w gateWriter) Write(b []byte) (int, error) {
	w.once.Do(w.pass)
	return w.ResponseRecorder.Write(b)
}

// UT-14 (Spec 7.7 "Memory budget"): a replica serves at most MaxOperations
// GraphQL requests at the same time, from the parse to the end of the write
// of the response. A further request waits within its time limit, before it
// takes a database connection, then it gets 500 internal; with a free place
// it runs.
func TestMaxOperations(t *testing.T) {
	const q = `{"query":"{ searchPackages { nodes { datasource } } }"}`
	for _, c := range []struct {
		name  string
		write bool
	}{{"during the operation", false}, {"during the write", true}} {
		t.Run(c.name, func(t *testing.T) {
			g := newGate()
			var acquired atomic.Int64
			e := newEnv(t, func(o *Options) {
				o.TimeLimit = time.Minute
				o.Acquire = func(context.Context) (pkgindex.Querier, func(), error) { acquired.Add(1); return nil, func() {}, nil }
				if !c.write {
					o.Store = gateStore{&fakeStore{}, g}
				}
			})
			serve := func(w http.ResponseWriter, ctx context.Context, body string) {
				e.srv.Serve(w, httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx), pkgindex.GraphQLCall{
					Endpoint: pkgindex.EndpointSystem, Scope: pkgindex.Scope{Kind: pkgindex.ScopeSystem}, Body: []byte(body), Mode: "strict"})
			}
			var wg sync.WaitGroup
			first := make([]*httptest.ResponseRecorder, MaxOperations)
			for i := range first {
				first[i] = httptest.NewRecorder()
				var w http.ResponseWriter = first[i]
				if c.write {
					w = gateWriter{first[i], g, new(sync.Once)}
				}
				wg.Go(func() { serve(w, context.Background(), q) })
			}
			for range first {
				<-g.entered
			}
			// All places are in use: also a request that does not parse waits.
			for _, body := range []string{q, "{"} {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
				w := httptest.NewRecorder()
				serve(w, ctx, body)
				cancel()
				if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), `"plumblineCode":"internal"`) {
					t.Errorf("%s: got %d %s", body, w.Code, w.Body)
				}
			}
			if n := acquired.Load(); n != MaxOperations {
				t.Errorf("%d database connections, want %d", n, MaxOperations)
			}
			if n := e.metricOf("error"); n != 2 {
				t.Errorf("metric result error %v, want 2", n)
			}
			last := httptest.NewRecorder()
			waiting := make(chan struct{})
			go func() {
				defer close(waiting)
				serve(last, context.Background(), `{"query":"{ __typename }"}`)
			}()
			close(g.open)
			<-waiting
			wg.Wait()
			for i, w := range append(first, last) {
				if w.Code != http.StatusOK || !strings.HasSuffix(w.Body.String(), "}\n") {
					t.Errorf("request %d: got %d %s", i, w.Code, w.Body)
				}
			}
		})
	}
}

// UT-14 (Spec 7.7 "Parser limit"): the validation of a small document keeps
// no more than 100 messages of at most 1000 bytes. The value of a fragment
// is in the message of each operation that spreads it, and one conflict of
// two fields joins the conflicts of all their subfields.
func TestValidationMessages(t *testing.T) {
	alias := strings.Repeat("a", MaxNameLength)
	manyOps := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "query q%d { ...F } ", i)
		}
		return b.String()
	}
	for _, c := range []struct {
		name, query string
		errs        int
		msg         string
	}{
		{"one value in many operations", manyOps(140) + `fragment F on Query { searchUsages(first: "` + strings.Repeat("\u20ac", 100000) + `") { __typename } }`,
			MaxResponseErrors, "Int cannot represent non-integer value"},
		{"conflicts of subfields", "{ x: searchUsages { nodes { " + strings.Repeat(alias+": manager ", 140) + "} } x: searchUsages { nodes { " +
			strings.Repeat(alias+": depType ", 140) + "} } }", 1, `Fields "x" conflict because`},
		// The other rules come first: no conflict of 140 x 140 pairs of
		// unknown names.
		{"conflicts of unknown fields", "{ x: searchUsages { " + strings.Repeat("a: "+alias+" ", 140) + "} x: searchUsages { " +
			strings.Repeat("a: "+alias[1:]+" ", 140) + "} }", MaxResponseErrors, "Cannot query field"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			a := e.do(call{query: c.query, opName: map[bool]string{true: "q0"}[strings.HasPrefix(c.query, "query q0")]})
			runtime.ReadMemStats(&after)
			e.checkShape(a)
			if a.code != http.StatusBadRequest || a.code0() != "GRAPHQL_VALIDATION_FAILED" || len(a.errs) != c.errs {
				t.Fatalf("got %d, %d errors: %.300s", a.code, len(a.errs), a.body)
			}
			for _, ge := range a.errs {
				if !strings.Contains(ge.Message, c.msg) || len(ge.Message) > MaxMessageBytes+len("...") || !utf8.ValidString(ge.Message) ||
					ge.Extensions["code"] != "GRAPHQL_VALIDATION_FAILED" {
					t.Fatalf("%d bytes, code %v: %.200q", len(ge.Message), ge.Extensions["code"], ge.Message)
				}
			}
			t.Logf("%d MiB allocated", (after.TotalAlloc-before.TotalAlloc)>>20)
		})
	}
}

// UT-14 (Spec 7.7 "Parser limit"): a name has at most 255 bytes; a string
// value is no name.
func TestNameLimit(t *testing.T) {
	name := strings.Repeat("n", MaxNameLength)
	for _, c := range []struct{ name, query string }{
		{"alias", "{ %s: __typename }"},
		{"operation", "query %s { __typename }"},
		{"variable", "query($%[1]s: Int) { searchUsages(first: $%[1]s) { __typename } }"},
		{"fragment", "{ ...%[1]s } fragment %[1]s on Query { __typename }"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, mode := range []string{"strict", "ee"} {
				e := newEnv(t)
				if a := e.do(call{query: fmt.Sprintf(c.query, name), mode: mode}); a.code != http.StatusOK || len(a.errs) != 0 {
					t.Errorf("%s: 255 bytes: got %d %.300s", mode, a.code, a.body)
				}
				a := e.do(call{query: fmt.Sprintf(c.query, name+"n"), mode: mode})
				e.checkShape(a)
				if a.code != http.StatusBadRequest || a.code0() != "GRAPHQL_VALIDATION_FAILED" || len(a.errs) != 1 ||
					!strings.Contains(a.errs[0].Message, "a name of 256 bytes, above the limit of 255") {
					t.Errorf("%s: 256 bytes: got %d %.300s", mode, a.code, a.body)
				}
			}
		})
	}
	e := newEnv(t)
	if a := e.do(call{query: `{ searchUsages(packageName: "` + name + name + `") { __typename } }`}); a.code != http.StatusOK || len(a.errs) != 0 {
		t.Errorf("a value of 510 bytes: got %d %.300s", a.code, a.body)
	}
}

// endingCtx is a context whose time limit ends after n checks of the
// engine.
type endingCtx struct {
	context.Context
	n    atomic.Int64
	done chan struct{}
}

func (c *endingCtx) Done() <-chan struct{} { return c.done }

func (c *endingCtx) Err() error {
	switch n := c.n.Add(-1); {
	case n == 0:
		close(c.done)
		fallthrough
	case n < 0:
		return context.DeadlineExceeded
	}
	return nil
}

// UT-14 (Spec 7.7 "Time limit"): when the time limit ends within a list,
// gqlgen stops the list with the error of the context; the answer has the
// message "time limit", as for a field, and at most 100 errors.
func TestTimeLimitInList(t *testing.T) {
	e := newEnv(t)
	st := &bigStore{fakeStore: &fakeStore{}, value: short}
	e.srv.o.Store = st
	for _, checks := range []int64{3, 50, 1000} {
		ctx := &endingCtx{Context: graphql.StartOperationTrace(context.Background()), done: make(chan struct{})}
		ctx.n.Store(checks)
		doc, err := parser.ParseQuery(&ast.Source{Input: "{ searchUsages(first: 2000) { nodes { packageName skipReason } } }"})
		if err != nil {
			t.Fatal(err)
		}
		rctx := context.WithValue(ctx, requestKey{}, &request{scope: pkgindex.Scope{Kind: pkgindex.ScopeSystem}, budget: newBudget(10000, doc)})
		opCtx, errs := e.srv.packages.exec.CreateOperationContext(graphql.StartOperationTrace(context.Background()),
			&graphql.RawParams{Query: "{ searchUsages(first: 2000) { nodes { packageName skipReason } } }"})
		if errs != nil {
			t.Fatal(errs)
		}
		handler, hctx := e.srv.packages.exec.DispatchOperation(rctx, opCtx)
		resp := handler(hctx)
		if resp == nil || string(resp.Data) != "null" || len(resp.Errors) == 0 || len(resp.Errors) > MaxResponseErrors {
			t.Fatalf("%d checks: response %+v", checks, resp)
		}
		for _, ge := range resp.Errors {
			if ge.Message != "time limit" || ge.Extensions["code"] != CodeInternal {
				t.Fatalf("%d checks: error %+v", checks, ge)
			}
		}
	}
}

// writeResponse gives the same body as encoding/json for the members errors
// and data (Spec 7.7: "GraphqlResponse itself gets no extension field").
func TestWriteResponse(t *testing.T) {
	ge := codedError("X", "<a> & \"b\"\n\u2028")
	for _, c := range []struct {
		errs []string
		data string
		want string
	}{
		{nil, `{"a":1}`, `{"data":{"a":1}}`},
		{[]string{"x"}, `null`, `{"errors":[%s],"data":null}`},
		{[]string{"x"}, ``, `{"errors":[%s]}`},
	} {
		var data json.RawMessage
		if c.data != "" {
			data = json.RawMessage(c.data)
		}
		w := httptest.NewRecorder()
		if c.errs == nil {
			writeResponse(w, httptest.NewRequest(http.MethodPost, "/", nil), 200, nil, data)
		} else {
			writeResponse(w, httptest.NewRequest(http.MethodPost, "/", nil), 200, gqlerror.List{ge}, data)
		}
		want := c.want
		if c.errs != nil {
			var b bytes.Buffer
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(ge); err != nil {
				t.Fatal(err)
			}
			want = fmt.Sprintf(want, strings.TrimSuffix(b.String(), "\n"))
		}
		if got := w.Body.String(); got != want+"\n" || !json.Valid(w.Body.Bytes()) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
