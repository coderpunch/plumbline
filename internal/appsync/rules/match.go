// Package rules holds the repository filter and the repository rules that
// App Sync and the schedulers apply (Spec 4.3.1, Spec 4.3.2, Spec 4.4.7,
// Spec 9.2 repositoryRules).
//
// The pattern format is the CLI format of autodiscoverFilter: the function
// matchRegexOrGlobList of renovate/lib/util/string-match.ts:L11-L106. Each
// pattern is "*", a regular expression "/<re>/" or "/<re>/i", or a minimatch
// glob with the options dot: true and nocase: true. A "!" at the start makes
// a pattern negative.
package rules

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// pattern is one compiled pattern of the CLI format.
type pattern struct {
	negative bool
	any      bool           // "*": matches each value
	none     bool           // a minimatch comment ("#..."): matches nothing
	re       *regexp.Regexp // the regular expression or the compiled glob
}

// compile compiles one pattern (Spec 4.3.1 table).
func compile(p string) (pattern, error) {
	if p == "*" {
		return pattern{any: true}, nil
	}
	if re, neg, ok, err := compileRegex(p); ok {
		return pattern{negative: neg, re: re}, err
	}
	out := pattern{}
	s := p
	if strings.HasPrefix(s, "!") {
		out.negative = true
		s = s[1:]
	}
	if strings.HasPrefix(s, "#") {
		// minimatch: a pattern that starts with "#" is a comment and matches nothing.
		out.none = true
		return out, nil
	}
	expr, err := globRegexp(s)
	if err != nil {
		return pattern{}, fmt.Errorf("glob %q: %w", p, err)
	}
	re, err := regexp.Compile("(?i)^(?:" + expr + ")$")
	if err != nil {
		return pattern{}, fmt.Errorf("glob %q: %w", p, err)
	}
	out.re = re
	return out, nil
}

// compileRegex compiles the forms "/<re>/", "/<re>/i", "!/<re>/" and
// "!/<re>/i" (isRegexMatch and getRegexPredicate of
// renovate/lib/util/string-match.ts). ok is false for any other text.
// Go regexp is RE2, as EE documents (EE-018).
func compileRegex(p string) (re *regexp.Regexp, negative, ok bool, err error) {
	s := p
	if strings.HasPrefix(s, "!") {
		negative = true
		s = s[1:]
	}
	if len(s) < 2 || s[0] != '/' {
		return nil, false, false, nil
	}
	body, flags := "", ""
	switch {
	case strings.HasSuffix(s, "/i") && len(s) >= 3:
		body, flags = s[1:len(s)-2], "(?i)"
	case strings.HasSuffix(s, "/") && len(s) >= 2:
		body = s[1 : len(s)-1]
	default:
		return nil, false, false, nil
	}
	re, err = regexp.Compile(flags + body)
	if err != nil {
		return nil, negative, true, fmt.Errorf("regular expression %q: %w", p, err)
	}
	return re, negative, true, nil
}

// match reports the result of matchRegexOrGlob for one value. For a
// negative pattern it is the negated match, as in the CLI.
func (p pattern) match(v string) bool {
	var m bool
	switch {
	case p.any:
		return true
	case p.none:
		m = false
	default:
		m = p.re.MatchString(v)
	}
	if p.negative {
		return !m
	}
	return m
}

// List is a compiled pattern list (matchRegexOrGlobList).
type List struct {
	positive []pattern
	negative []pattern
}

// Compile compiles a pattern list. It returns an error that names the first
// pattern that does not compile.
func Compile(patterns []string) (*List, error) {
	l := &List{}
	for _, s := range patterns {
		p, err := compile(s)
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
			if p.match(v) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	for _, p := range l.negative {
		if !p.match(v) {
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

// globRegexp translates a minimatch glob with dot: true into a regular
// expression body (no anchors, no flags). It supports "*", "**" as a whole
// path segment (globstar), "?", "[...]" with "!" or "^" negation, "{a,b}"
// alternatives, "{1..3}" numeric ranges and the escape "\".
//
// Design choice: the extglob forms "+(...)", "@(...)" and similar are not
// supported; their characters match literally. Neither EE nor the M1 test
// vectors use them.
func globRegexp(g string) (string, error) {
	segs := strings.Split(g, "/")
	if len(segs) == 1 && segs[0] == "**" {
		return ".*", nil
	}
	var b strings.Builder
	for i, seg := range segs {
		last := i == len(segs)-1
		if seg == "**" {
			// "**/" matches zero or more whole segments.
			b.WriteString("(?:[^/]*/)*")
			continue
		}
		body, err := segmentRegexp(seg)
		if err != nil {
			return "", err
		}
		b.WriteString(body)
		switch {
		case last:
		case i+1 == len(segs)-1 && segs[i+1] == "**":
			// "a/**" matches "a" and everything below it.
			b.WriteString("(?:/.*)?")
			return b.String(), nil
		default:
			b.WriteString("/")
		}
	}
	return b.String(), nil
}

// segmentRegexp translates one path segment of a glob.
func segmentRegexp(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			if i+1 < len(s) {
				i++
				b.WriteString(regexp.QuoteMeta(string(s[i])))
			} else {
				b.WriteString(`\\`)
			}
		case '*':
			for i+1 < len(s) && s[i+1] == '*' {
				i++ // "**" inside a segment is a plain "*"
			}
			b.WriteString(`[^/]*`)
		case '?':
			b.WriteString(`[^/]`)
		case '[':
			end := classEnd(s, i)
			if end < 0 {
				b.WriteString(`\[`)
				continue
			}
			b.WriteString(classRegexp(s[i+1 : end]))
			i = end
		case '{':
			end := braceEnd(s, i)
			if end < 0 {
				b.WriteString(`\{`)
				continue
			}
			alt, ok, err := braceRegexp(s[i+1 : end])
			if err != nil {
				return "", err
			}
			if !ok {
				b.WriteString(regexp.QuoteMeta(s[i : end+1]))
			} else {
				b.WriteString(alt)
			}
			i = end
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return b.String(), nil
}

// classEnd returns the index of the "]" that closes the class at i, or -1.
func classEnd(s string, i int) int {
	j := i + 1
	if j < len(s) && (s[j] == '!' || s[j] == '^') {
		j++
	}
	if j < len(s) && s[j] == ']' {
		j++ // a "]" first in the class is a literal
	}
	for ; j < len(s); j++ {
		if s[j] == '\\' {
			j++
			continue
		}
		if s[j] == ']' {
			return j
		}
	}
	return -1
}

// classRegexp translates the inside of a glob class into a regexp class
// that never matches "/".
func classRegexp(in string) string {
	var b strings.Builder
	b.WriteString("[")
	if strings.HasPrefix(in, "!") || strings.HasPrefix(in, "^") {
		b.WriteString("^/")
		in = in[1:]
	}
	for i := 0; i < len(in); i++ {
		c := in[i]
		switch {
		case c == '\\' && i+1 < len(in):
			i++
			b.WriteString(regexp.QuoteMeta(string(in[i])))
		case c == '-':
			b.WriteByte('-')
		case c == '[' || c == ']' || c == '^' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteString("]")
	return b.String()
}

// braceEnd returns the index of the "}" that closes the brace at i, or -1.
func braceEnd(s string, i int) int {
	depth := 0
	for j := i; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

var numericRange = regexp.MustCompile(`^(-?\d+)\.\.(-?\d+)$`)

// braceRegexp translates the inside of "{...}". ok is false for a brace
// without a comma and without a numeric range: minimatch keeps it literal.
func braceRegexp(in string) (string, bool, error) {
	if m := numericRange.FindStringSubmatch(in); m != nil {
		a, _ := strconv.Atoi(m[1])
		z, _ := strconv.Atoi(m[2])
		if a > z {
			a, z = z, a
		}
		if z-a > 1000 {
			return "", false, fmt.Errorf("brace range {%s} is too large", in)
		}
		alts := make([]string, 0, z-a+1)
		for n := a; n <= z; n++ {
			alts = append(alts, strconv.Itoa(n))
		}
		return "(?:" + strings.Join(alts, "|") + ")", true, nil
	}
	parts := splitTopLevel(in)
	if len(parts) < 2 {
		return "", false, nil
	}
	alts := make([]string, 0, len(parts))
	for _, p := range parts {
		r, err := segmentRegexp(p)
		if err != nil {
			return "", false, err
		}
		alts = append(alts, r)
	}
	return "(?:" + strings.Join(alts, "|") + ")", true, nil
}

// splitTopLevel splits at the commas that are not inside a nested brace.
func splitTopLevel(s string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '{':
			depth++
		case '}':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}
