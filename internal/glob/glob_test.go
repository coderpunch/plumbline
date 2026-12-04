package glob

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestCompile: the pattern forms of Spec 4.3.1 (matchRegexOrGlob, EE-018)
// and the brace range bound. The configuration loader refuses the same
// patterns (Spec 9.8), because it calls this function.
func TestCompile(t *testing.T) {
	cases := []struct {
		pattern string
		match   []string
		noMatch []string
	}{
		{"*", []string{"a/b", ""}, nil},
		{"coderpunch/*", []string{"coderpunch/x", "CODERPUNCH/.dot"}, []string{"coderpunch/x/y", "other/x"}},
		{"!coderpunch/legacy-*", []string{"coderpunch/app"}, []string{"coderpunch/legacy-a"}},
		{"coderpunch/repo-{1..3}", []string{"coderpunch/repo-2"}, []string{"coderpunch/repo-4"}},
		{"coderpunch/repo-{1..1000}", []string{"coderpunch/repo-1000"}, []string{"coderpunch/repo-1001"}},
		{"coderpunch/repo-{-499..500}", []string{"coderpunch/repo--499", "coderpunch/repo-500"}, []string{"coderpunch/repo-501"}},
		{"coderpunch/{a,b}", []string{"coderpunch/b"}, []string{"coderpunch/c"}},
		{"/^coderpunch\\/a$/", []string{"coderpunch/a"}, []string{"CODERPUNCH/a"}},
		{"/^coderpunch\\/a$/i", []string{"CODERPUNCH/a"}, nil},
		{"#comment", nil, []string{"#comment"}},
		{"**", []string{"a/b/c"}, nil},
	}
	for _, c := range cases {
		p, err := Compile(c.pattern)
		if err != nil {
			t.Errorf("Compile(%q): %v", c.pattern, err)
			continue
		}
		for _, v := range c.match {
			if !p.Match(v) {
				t.Errorf("%q does not match %q", c.pattern, v)
			}
		}
		for _, v := range c.noMatch {
			if p.Match(v) {
				t.Errorf("%q matches %q", c.pattern, v)
			}
		}
	}
	for p, want := range map[string]string{
		"coderpunch/repo-{1..2000}": "brace range {1..2000} is too large",
		"!coderpunch/{1..1002}":     "brace range {1..1002} is too large",
		"coderpunch/repo-{1..1001}": "brace range {1..1001} is too large",
		"coderpunch/repo-{0..1000}": "brace range {0..1000} is too large",
		"coderpunch/{a,{0..5000}}":  "brace range {0..5000} is too large",
		"/(/":                       "regular expression",
	} {
		_, err := Compile(p)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), p) {
			t.Errorf("Compile(%q) = %v, want an error that names the pattern and %q", p, err, want)
		}
	}
}

// TestCompileBraceRangeLimits: Spec 9.8 says that a numeric brace range of
// more than 1000 values stops the start, and the load reports it as a
// problem. Bounds at or past the int64 limits must give a result, not a
// panic (makeslice) or an endless loop (a counter that wraps at MaxInt64).
// A small range at the int64 limits is valid and matches its values.
func TestCompileBraceRangeLimits(t *testing.T) {
	cases := []struct {
		pattern string
		refused bool
		match   []string
	}{
		{"acme/{-9000000000000000000..9000000000000000000}", true, nil},
		{"acme/{1..99999999999999999999}", true, nil},
		{"acme/{99999999999999999999..99999999999999999998}", true, nil},
		{"acme/{-99999999999999999999..-99999999999999999998}", true, nil},
		{"acme/{a,{0..9223372036854775807}}", true, nil},
		{"acme/{9223372036854775800..9223372036854775807}", false, []string{"acme/9223372036854775807", "acme/9223372036854775800"}},
		{"acme/{-9223372036854775808..-9223372036854775800}", false, []string{"acme/-9223372036854775808"}},
	}
	for _, c := range cases {
		type result struct {
			p   Pattern
			err error
		}
		done := make(chan result, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					done <- result{err: fmt.Errorf("panic: %v", r)}
				}
			}()
			p, err := Compile(c.pattern)
			done <- result{p, err}
		}()
		var r result
		select {
		case r = <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("Compile(%q) did not return within 5 s", c.pattern)
		}
		switch {
		case r.err != nil && strings.HasPrefix(r.err.Error(), "panic: "):
			t.Errorf("Compile(%q) panics: %v", c.pattern, r.err)
		case c.refused && (r.err == nil || !strings.Contains(r.err.Error(), c.pattern)):
			t.Errorf("Compile(%q) = %v, want an error that names the pattern", c.pattern, r.err)
		case !c.refused && r.err != nil:
			t.Errorf("Compile(%q): %v", c.pattern, r.err)
		}
		for _, v := range c.match {
			if r.err == nil && !r.p.Match(v) {
				t.Errorf("%q does not match %q", c.pattern, v)
			}
		}
	}
}
