package pathglob

import "testing"

// TestMatch: Spec 6.6 "Allowlist": '*' matches inside one path segment,
// '**' any number of segments. The patterns are those of the release list
// of Spec 6.6. The match works on the escaped path: %2F is not a segment
// separator (Spec 6.6 "Listeners and paths").
func TestMatch(t *testing.T) {
	cases := []struct {
		pattern string
		match   []string
		noMatch []string
	}{
		{"/renovatebot/osv-offline/releases/latest/download/osv-offline.zip",
			[]string{"/renovatebot/osv-offline/releases/latest/download/osv-offline.zip"},
			[]string{"/renovatebot/osv-offline/releases/latest/download/osv-offline.zipx", "/renovatebot/osv-offline/releases/latest/download"}},
		{"/*/*/releases/download/**",
			[]string{"/a/b/releases/download/v1/x.tgz", "/a/b/releases/download", "/a/b/releases/download/"},
			[]string{"/a/releases/download/x", "/a/b/c/releases/download/x", "/a%2Fb/releases/download/x"}},
		{"/**", []string{"/", "/a", "/a/b/c", ""}, nil},
		{"/dist/index.json", []string{"/dist/index.json"}, []string{"/dist/index.jsonx", "/dist/index%2Ejson", "/DIST/index.json"}},
		{"/dist/v*/**", []string{"/dist/v20.1.0/node.tar.gz", "/dist/v/x"}, []string{"/dist/latest/x", "/dist/x/v1/y"}},
		{"/*/all.zip", []string{"/npm/all.zip", "/PyPI/all.zip"}, []string{"/a/b/all.zip", "/all.zip"}},
		{"/a/**/b", []string{"/a/b", "/a/x/y/b"}, []string{"/a/x/c", "/ab"}},
		{"/a.b+c", []string{"/a.b+c"}, []string{"/aXb+c", "/a.bbc"}},
	}
	for _, c := range cases {
		m, err := Compile(c.pattern)
		if err != nil {
			t.Fatalf("Compile(%q): %v", c.pattern, err)
		}
		for _, p := range c.match {
			if !m.Match(p) {
				t.Errorf("%q should match %q", c.pattern, p)
			}
		}
		for _, p := range c.noMatch {
			if m.Match(p) {
				t.Errorf("%q should not match %q", c.pattern, p)
			}
		}
	}
}

// TestCompileRefuses: a rule path that is empty, does not start with '/'
// (the pattern of depot.http.hosts[].rules[].path in Spec 9.2) or has '**'
// inside a segment does not compile (CHK-23, design choice M2 plan 2.4).
func TestCompileRefuses(t *testing.T) {
	for _, p := range []string{"", "dist/x", "/a**", "/***", "/a/**b/c"} {
		if _, err := Compile(p); err == nil {
			t.Errorf("Compile(%q) should fail", p)
		}
	}
	var zero Matcher
	if zero.Match("/") {
		t.Error("the zero Matcher should match nothing")
	}
}
