package pkgapi

import (
	"context"
	"math"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/ast"
)

// operationCost is the cost of op under the complexity limit of Spec 7.7
// ("Complexity limit"): the rule of gqlgen (complexity.Calculate of
// gqlgen v0.17.98) with the complexity functions of es, on the validated
// document and the coerced variables.
//
// Spec 7.7 "Complexity limit" (ADR-039) and Spec 11 TM-11: the gqlgen
// walker expands each fragment spread again for each place where it
// occurs and does not read the context, so a chain of n fragments that
// each spread the next one twice takes 2^n steps, and neither the time
// limit nor the client stops it. This walker gives the same cost (it
// copies the rule: a field whose type is __Schema costs nothing; a scalar
// or enum field costs 1; an object, interface or union field costs 1 plus
// its children, or the complexity function of the field when it gives at
// least 1; a field of an interface costs the maximum over the
// implementations; every sum saturates at the largest int), but it walks
// each named fragment once: the cost of a fragment does not depend on the
// place of the spread, because the validation binds the fields of a
// fragment to its type condition. So it refuses exactly the documents that
// gqlgen refuses, in a time linear in the document. Serve runs it before
// the executor; the gqlgen limit then walks only documents whose expanded
// form has at most maxCost fields.
func operationCost(ctx context.Context, es graphql.ExecutableSchema, op *ast.OperationDefinition, vars map[string]any) int {
	w := costWalker{ctx: ctx, es: es, schema: es.Schema(), vars: vars, memo: map[string]int{}}
	return w.selectionSet(op.SelectionSet)
}

type costWalker struct {
	ctx    context.Context
	es     graphql.ExecutableSchema
	schema *ast.Schema
	vars   map[string]any
	// memo is the cost of each named fragment that is done. The validation
	// (NoFragmentCycles, KnownFragmentNames) ran before, so a spread always
	// has its definition and no fragment spreads itself.
	memo map[string]int
}

func (w *costWalker) selectionSet(set ast.SelectionSet) int {
	var cost int
	for _, sel := range set {
		switch s := sel.(type) {
		case *ast.Field:
			def := w.schema.Types[s.Definition.Type.Name()]
			if def.Name == "__Schema" {
				continue
			}
			var child int
			switch def.Kind {
			case ast.Object, ast.Interface, ast.Union:
				child = w.selectionSet(s.SelectionSet)
			}
			args := s.ArgumentMap(w.vars)
			var fc int
			if s.ObjectDefinition.Kind == ast.Interface {
				for _, t := range w.schema.GetPossibleTypes(s.ObjectDefinition) {
					fc = max(fc, w.field(t, def.Kind, s.Name, child, args))
				}
			} else {
				fc = w.field(s.ObjectDefinition, def.Kind, s.Name, child, args)
			}
			cost = safeAdd(cost, fc)
		case *ast.FragmentSpread:
			c, ok := w.memo[s.Name]
			if !ok {
				c = w.selectionSet(s.Definition.SelectionSet)
				w.memo[s.Name] = c
			}
			cost = safeAdd(cost, c)
		case *ast.InlineFragment:
			cost = safeAdd(cost, w.selectionSet(s.SelectionSet))
		}
	}
	return cost
}

// field is the cost of one field of the object type def: the complexity
// function of the field if it gives at least 1, else 1 plus the cost of
// the children.
func (w *costWalker) field(def *ast.Definition, kind ast.DefinitionKind, name string, child int, args map[string]any) int {
	if c, ok := w.es.Complexity(w.ctx, def.Name, name, child, args); ok && c >= 1 {
		return c
	}
	return safeAdd(1, child)
}

// safeAdd is the saturating sum of gqlgen (complexity.safeAdd): a negative
// operand is ignored, and a sum above the largest int is the largest int.
func safeAdd(a, b int) int {
	if a < 0 {
		if b < 0 {
			return 1
		}
		return b
	} else if b < 0 {
		return a
	}
	c := a + b
	if c < a {
		return math.MaxInt
	}
	return c
}
