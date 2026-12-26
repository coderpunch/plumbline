package pkgapi

import (
	"errors"
	"math"
	"reflect"
	"sync/atomic"

	"github.com/vektah/gqlparser/v2/ast"

	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// MaxOperations is the largest number of GraphQL requests that a replica
// serves at the same time (Spec 7.7 "Memory budget", initial 4). A request
// takes its place before it is parsed and keeps it until its response is
// written, so the memory of all requests stays below MaxOperations budgets.
const MaxOperations = 4

// The memory budget of an operation (Spec 7.7 "Memory budget"): 4 KiB for
// each unit of api.graphql.maxCost, and at least the budget of the initial
// maxCost, about 39 MiB. A lower maxCost bounds the cost, but not the
// memory that one usage with large values needs, so a query with first 1
// still gets its answer.
const (
	costBytes     = 4 << 10
	minBudgetCost = 10000
)

// The weights of the memory budget in bytes. Design choice: Spec 7.7 names
// what counts, not the numbers. They are upper bounds of the live heap that
// was measured with gqlgen v0.17.98 on amd64 (TestBudgetCoversTheHeap).
const (
	objectWeight = 160 // one object of the answer: its field set
	fieldWeight  = 112 // one selected field of an object: the collected field, its value and its punctuation
	inlineWeight = 16  // one inline fragment that the collection of the fields of an object walks
	// answerCopies is the number of copies of the bytes of the answer: the
	// buffer of the answer doubles when it is full, and the old and the new
	// one exist at the same time.
	answerCopies = 3
)

// errOverBudget ends a field of an operation that is above its memory
// budget. It never reaches the client: Serve answers such an operation with
// one COMPLEXITY_LIMIT_EXCEEDED error.
var errOverBudget = errors.New("pkgapi: the operation is above its memory budget")

// budget is the memory budget of one operation (Spec 7.7 "Memory budget",
// ADR-039; Spec 11.5.2 TM-11). The cost limit counts a selected field once
// for each node of first. It does not see the length of the response keys
// (an alias), the elements of the lists of introspection and of
// updateTargets, and the size of the stored values. The budget counts them
// while the operation runs: the pages of the index when they are read, the
// objects of a field with their selected fields before they are made, and
// the strings of the answer.
type budget struct {
	limit int64
	used  atomic.Int64
	over  atomic.Bool
	// fragments is the weight of the selections of each named fragment. It
	// is complete before the operation starts and does not change after it.
	fragments map[string]int64
}

// newBudget returns the budget of an operation of doc, which is validated:
// no fragment spreads itself, and each spread has its definition.
func newBudget(maxCost int, doc *ast.QueryDocument) *budget {
	b := &budget{limit: max(minBudgetCost, min(int64(maxCost), math.MaxInt64>>24/costBytes)) * costBytes, fragments: map[string]int64{}}
	for _, f := range doc.Fragments {
		b.fragment(f)
	}
	return b
}

// fragment is the weight of the selections of a named fragment. A fragment
// that a selection set spreads more than one time counts each time, which
// is above the memory that it uses (gqlgen collects it once).
func (b *budget) fragment(f *ast.FragmentDefinition) int64 {
	w, ok := b.fragments[f.Name]
	if !ok {
		w = b.selections(f.SelectionSet)
		b.fragments[f.Name] = w
	}
	return w
}

// selections is the weight of the fields that a selection set gives to one
// object, not of their values. It stops above the limit, so it cannot wrap
// around.
func (b *budget) selections(set ast.SelectionSet) int64 {
	var w int64
	for _, sel := range set {
		switch s := sel.(type) {
		case *ast.Field:
			w += fieldWeight + answerCopies*int64(len(s.Alias))
		case *ast.FragmentSpread:
			w += b.fragment(s.Definition)
		case *ast.InlineFragment:
			w += inlineWeight + b.selections(s.SelectionSet)
		}
		if w > b.limit {
			return b.limit + 1
		}
	}
	return w
}

// spend takes n bytes from the budget. It returns false when the operation
// is above its budget, also for each later call.
func (b *budget) spend(n int64) bool {
	if b.over.Load() {
		return false
	}
	if n > b.limit || b.used.Add(n) > b.limit {
		b.over.Store(true)
		return false
	}
	return true
}

// spendObjects takes the weight of n objects with the selections set.
func (b *budget) spendObjects(n int, set ast.SelectionSet) bool {
	if n == 0 {
		return !b.over.Load()
	}
	w := objectWeight + b.selections(set)
	if w > b.limit/int64(n) {
		w = b.limit + 1
		n = 1
	}
	return b.spend(int64(n) * w)
}

// spendValue takes the weight of the value of a field with the selections
// set (empty for a scalar): the string of a scalar, or the objects of an
// object or a list with their selected fields, before gqlgen makes them.
// The weight of the field holds a number, a boolean and a null.
func (b *budget) spendValue(set ast.SelectionSet, v any) bool {
	switch v := v.(type) {
	case nil, bool, *bool, int, *int:
		return !b.over.Load()
	case string:
		return b.spend(answerCopies * int64(pkgindex.JSONLen(v)))
	case *string:
		if v == nil {
			return !b.over.Load()
		}
		return b.spend(answerCopies * int64(pkgindex.JSONLen(*v)))
	}
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Slice:
		return b.spendObjects(rv.Len(), set)
	case reflect.Pointer:
		if rv.IsNil() {
			return !b.over.Load()
		}
	}
	return b.spendObjects(1, set)
}
