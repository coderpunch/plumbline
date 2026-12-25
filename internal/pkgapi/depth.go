package pkgapi

import "github.com/vektah/gqlparser/v2/ast"

// depths are the longest field paths below a selection set: data counts
// the paths outside introspection, intro the paths that enter a __schema
// or __type field (Spec 7.7 "Depth limit"; Design choice: M5 Q-21).
type depths struct{ data, intro int }

// operationDepth returns the depths of op in doc, counted from 1 for a root
// field. Fragment spreads and inline fragments add no level; their fields
// count at the level of the spread. It runs on the parsed document before
// the validation, so it does not trust the document: an unknown fragment
// adds nothing, and a fragment that spreads itself again on the same path
// adds nothing more (NoFragmentCycles refuses the document afterwards).
func operationDepth(doc *ast.QueryDocument, op *ast.OperationDefinition) (data, intro int) {
	w := depthWalker{doc: doc, memo: map[string]depths{}, active: map[string]bool{}}
	d := w.set(op.SelectionSet)
	return d.data, d.intro
}

type depthWalker struct {
	doc *ast.QueryDocument
	// memo holds the depths of each fragment that is done. The depths of a
	// fragment do not depend on the level of the spread, so each fragment
	// is walked one time (no exponential walk of nested spreads).
	memo   map[string]depths
	active map[string]bool
}

func (w *depthWalker) set(sel ast.SelectionSet) depths {
	var out depths
	for _, s := range sel {
		var d depths
		switch s := s.(type) {
		case *ast.Field:
			child := w.set(s.SelectionSet)
			if s.Name == "__schema" || s.Name == "__type" {
				// The whole subtree counts against the introspection limit.
				d.intro = 1 + max(child.data, child.intro)
			} else {
				d.data = 1 + child.data
				if child.intro > 0 {
					d.intro = 1 + child.intro
				}
			}
		case *ast.InlineFragment:
			d = w.set(s.SelectionSet)
		case *ast.FragmentSpread:
			d = w.fragment(s.Name)
		}
		out.data = max(out.data, d.data)
		out.intro = max(out.intro, d.intro)
	}
	return out
}

func (w *depthWalker) fragment(name string) depths {
	if d, ok := w.memo[name]; ok {
		return d
	}
	f := w.doc.Fragments.ForName(name)
	if f == nil || w.active[name] {
		return depths{}
	}
	w.active[name] = true
	d := w.set(f.SelectionSet)
	delete(w.active, name)
	w.memo[name] = d
	return d
}

// documentSelections counts the fields and the fragment spreads of doc as
// parsed, in every operation and every fragment definition. A spread counts
// once and is not expanded, so the count is linear in the document (Spec
// 7.7 "Parser limit"; see MaxSelections). An inline fragment does not
// count itself: the validation merges its fields into the fields of the
// enclosing selection set, and they count.
func documentSelections(doc *ast.QueryDocument) int {
	n := 0
	var count func(ast.SelectionSet)
	count = func(set ast.SelectionSet) {
		for _, sel := range set {
			switch s := sel.(type) {
			case *ast.Field:
				n++
				count(s.SelectionSet)
			case *ast.FragmentSpread:
				n++
			case *ast.InlineFragment:
				count(s.SelectionSet)
			}
		}
	}
	for _, op := range doc.Operations {
		count(op.SelectionSet)
	}
	for _, f := range doc.Fragments {
		count(f.SelectionSet)
	}
	return n
}
