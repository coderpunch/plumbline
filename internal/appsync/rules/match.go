// Package rules holds the repository filter and the repository rules that
// App Sync and the schedulers apply (Spec 4.3.1, Spec 4.3.2, Spec 4.4.7,
// Spec 9.2 repositoryRules).
//
// The pattern format is the CLI format of autodiscoverFilter: the function
// matchRegexOrGlobList of renovate/lib/util/string-match.ts:L11-L106. Each
// pattern is "*", a regular expression "/<re>/" or "/<re>/i", or a minimatch
// glob with the options dot: true and nocase: true. A "!" at the start makes
// a pattern negative. Package internal/glob compiles one pattern; the
// configuration loader calls it too (Spec 9.8).
package rules

import (
	"strings"

	"github.com/coderpunch/plumbline/internal/glob"
)

// List is a compiled pattern list (matchRegexOrGlobList).
type List struct {
	positive []glob.Pattern
	negative []glob.Pattern
}

// Compile compiles a pattern list. It returns an error that names the first
// pattern that does not compile.
func Compile(patterns []string) (*List, error) {
	l := &List{}
	for _, s := range patterns {
		p, err := glob.Compile(s)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(s, "!") {
			l.negative = append(l.negative, p)
		} else {
			l.positive = append(l.positive, p)
		}
	}
	return l, nil
}

// Empty reports a list without patterns.
func (l *List) Empty() bool { return len(l.positive)+len(l.negative) == 0 }

// Match is matchRegexOrGlobList (Spec 4.3.1): an empty list matches nothing;
// at least one positive pattern must match if the list has positive
// patterns; each negative pattern must hold.
func (l *List) Match(v string) bool {
	if l.Empty() {
		return false
	}
	if len(l.positive) > 0 {
		hit := false
		for _, p := range l.positive {
			if p.Match(v) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	for _, p := range l.negative {
		if !p.Match(v) {
			return false
		}
	}
	return true
}

// Filter is the repository filter sync.autodiscoverFilter (Spec 4.3.1,
// EE-018). An empty filter selects all repositories of all installations.
type Filter struct{ list *List }

// NewFilter compiles the filter.
func NewFilter(patterns []string) (*Filter, error) {
	l, err := Compile(patterns)
	if err != nil {
		return nil, err
	}
	return &Filter{list: l}, nil
}

// Selects reports whether the filter selects the repository fullName.
func (f *Filter) Selects(fullName string) bool {
	if f == nil || f.list.Empty() {
		return true
	}
	return f.list.Match(fullName)
}
