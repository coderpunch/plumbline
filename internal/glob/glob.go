// Package glob compiles one pattern of the CLI format of autodiscoverFilter
// (Spec 4.3.1): the function matchRegexOrGlob of
// renovate/lib/util/string-match.ts:L11-L106. A pattern is "*", a regular
// expression "/<re>/" or "/<re>/i", or a minimatch glob with the options
// dot: true and nocase: true. A "!" at the start makes a pattern negative.
//
// The repository filter and the repository rules (package
// internal/appsync/rules) and the configuration loader (Spec 9.8) both call
// Compile, so a pattern that the load accepts also compiles at the start of
// App Sync, the schedulers and the inbox. The package imports nothing from
// Plumbline.
package glob

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Pattern is one compiled pattern of the CLI format.
type Pattern struct {
	negative bool
	any      bool           // "*": matches each value
	none     bool           // a minimatch comment ("#..."): matches nothing
	re       *regexp.Regexp // the regular expression or the compiled glob
}

// Compile compiles one pattern (Spec 4.3.1 table). The error names the
// pattern.
func Compile(p string) (Pattern, error) {
	if p == "*" {
		return Pattern{any: true}, nil
	}
	if re, neg, ok, err := compileRegex(p); ok {
		return Pattern{negative: neg, re: re}, err
	}
	out := Pattern{}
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
		return Pattern{}, fmt.Errorf("glob %q: %w", p, err)
	}
	re, err := regexp.Compile("(?i)^(?:" + expr + ")$")
	if err != nil {
		return Pattern{}, fmt.Errorf("glob %q: %w", p, err)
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

// Match reports the result of matchRegexOrGlob for one value. For a
// negative pattern it is the negated match, as in the CLI.
func (p Pattern) Match(v string) bool {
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

// maxBraceRangeValues is the largest number of values of a numeric brace
// range (Spec 9.8).
const maxBraceRangeValues = 1000

var numericRange = regexp.MustCompile(`^(-?\d+)\.\.(-?\d+)$`)

// braceRegexp translates the inside of "{...}". ok is false for a brace
// without a comma and without a numeric range: minimatch keeps it literal.
func braceRegexp(in string) (string, bool, error) {
	if m := numericRange.FindStringSubmatch(in); m != nil {
		a, errA := strconv.Atoi(m[1])
		z, errZ := strconv.Atoi(m[2])
		if errA != nil || errZ != nil {
			return "", false, fmt.Errorf("a bound of brace range {%s} is out of range", in)
		}
		if a > z {
			a, z = z, a
		}
		// Spec 9.8: more than 1000 values stop the start. d < 0 means that
		// z-a overflowed, so the range is far larger than the limit.
		d := z - a
		if d < 0 || d >= maxBraceRangeValues {
			return "", false, fmt.Errorf("brace range {%s} is too large (more than %d values)", in, maxBraceRangeValues)
		}
		// A counted loop: a loop on n <= z never ends when z is MaxInt.
		alts := make([]string, 0, d+1)
		for i := 0; i <= d; i++ {
			alts = append(alts, strconv.Itoa(a+i))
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
