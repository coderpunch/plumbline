package uiauth

import (
	"strings"
	"testing"
)

// Spec 8.7 "Return path": only a path under /ui/ with an optional query
// passes; every other value gives /ui/ (no open redirect, Spec 8.5 mode
// oidc step 6).
func TestSafeReturn(t *testing.T) {
	long := "/ui/" + strings.Repeat("a", 2044)
	for _, tc := range []struct {
		in string
		ok bool
	}{
		{"/ui/", true},
		{"/ui/orgs/acme", true},
		{"/ui/repos/acme/app/-/jobs?cursor=abc&level=warn", true},
		{"/ui/repos/acme/app/-/jobs/%7Bx%7D", true},
		{long, true},
		{long + "a", false}, // 2049 bytes
		{"", false},
		{"/", false},
		{"/ui", false},
		{"/uix/", false},
		{"/api/v1/orgs", false},
		{"https://evil.example/ui/", false},
		{"//evil.example/ui/", false},
		{"/ui//evil.example", false},
		{"/ui/x?next=https://evil", false}, // // in the query
		{"/\\evil.example", false},
		{"/ui/\\evil", false},
		{"/ui/a#frag", false},
		{"/ui/a b", false},
		{"/ui/a\tb", false},
		{"/ui/a\nLocation: x", false},
		{"/ui/a\x00", false},
		{"/ui/a\x7f", false},
		{"/ui/é", false},
		{"/ui/../api", false},
		{"/ui/./x", false},
		{"/ui/a/..", false},
		{"/ui/%2e%2e/api", false},
		{"/ui/%2E%2e/api", false},
		{"/ui/.%2e/api", false},
		{"/ui/%2e/x", false},
		{"/ui/a%2fb", false},
		{"/ui/a%2Fb", false},
		{"/ui/a%5cb", false},
		{"/ui/a%5Cb", false},
		{"/ui/a%zz", false},
		{"/ui/a%2", false},
		{"/ui/...", true}, // three dots are a name, not a dot segment
		{"/ui/x?a=..", true},
		{"javascript:alert(1)", false},
		{"/ui/@evil.example", true}, // a path segment, not a user part
	} {
		want := "/ui/"
		if tc.ok {
			want = tc.in
		}
		if got := SafeReturn(tc.in); got != want {
			t.Errorf("SafeReturn(%q) = %q, want %q", tc.in, got, want)
		}
	}
}
