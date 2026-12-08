// Package pathglob compiles the path glob of depot.http.hosts[].rules
// (Spec 6.6 "Allowlist"): "In a glob, * matches inside one path segment and
// ** matches any number of segments." The configuration check CHK-23 and
// the depot-http role (internal/depot/httpcache) both call Compile, so a
// rule that the start accepts also compiles in depot-http. The package
// imports nothing from Plumbline.
package pathglob

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Matcher is one compiled rule path. The zero value matches nothing.
type Matcher struct {
	re *regexp.Regexp
}

// Compile compiles a rule path (Spec 6.6): '*' matches zero or more
// characters inside one segment, and a segment "**" matches any number of
// segments, also none. Every other character is literal and compares byte
// for byte with the escaped path (depot-http keeps the escaped path, Spec
// 6.6 "Listeners and paths"). Compile refuses an empty pattern, a pattern
// that does not start with '/', and "**" that is not a whole segment.
//
// Design choice: Spec 6.6 names only '*' and '**', so '?', '[' and '{' are
// literal characters. '*' also matches an empty segment part, as in
// "/dist/v*" for "/dist/v".
func Compile(pattern string) (Matcher, error) {
	if pattern == "" {
		return Matcher{}, errors.New("the path glob is empty")
	}
	if !strings.HasPrefix(pattern, "/") {
		return Matcher{}, fmt.Errorf("the path glob %q must start with /", pattern)
	}
	var b strings.Builder
	b.WriteString("^")
	for _, seg := range strings.Split(pattern[1:], "/") {
		if seg == "**" {
			// Zero or more whole segments, each with its leading '/'.
			b.WriteString("(?:/[^/]*)*")
			continue
		}
		if strings.Contains(seg, "**") {
			return Matcher{}, fmt.Errorf("the path glob %q has ** inside a segment; ** must be a whole segment", pattern)
		}
		b.WriteString("/")
		parts := strings.Split(seg, "*")
		for i, p := range parts {
			if i > 0 {
				b.WriteString("[^/]*")
			}
			b.WriteString(regexp.QuoteMeta(p))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return Matcher{}, fmt.Errorf("the path glob %q: %w", pattern, err)
	}
	return Matcher{re: re}, nil
}

// Match reports whether escapedPath (URL.EscapedPath(), never the decoded
// path) matches the rule.
func (m Matcher) Match(escapedPath string) bool {
	return m.re != nil && m.re.MatchString(escapedPath)
}
