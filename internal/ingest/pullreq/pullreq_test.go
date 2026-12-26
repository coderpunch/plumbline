package pullreq

import (
	"strings"
	"testing"
)

// TestValidBranch checks the branch check of Spec 7.6 "Ingest steps": 1 to
// 255 bytes without a control character, valid as a Git reference (git
// check-ref-format --branch).
func TestValidBranch(t *testing.T) {
	for s, want := range map[string]bool{
		"main":                   true,
		"renovate/lodash-4.x":    true,
		"feature/a.b":            true,
		strings.Repeat("a", 255): true,
		"":                       false,
		strings.Repeat("a", 256): false,
		"@":                      false,
		"a..b":                   false,
		"a@{b":                   false,
		"a//b":                   false,
		"/a":                     false,
		"-a":                     false,
		"a/":                     false,
		"a.":                     false,
		".a":                     false,
		"a/.b":                   false,
		"a.lock":                 false,
		"a/b.lock/c":             false,
		"a b":                    false,
		"a\tb":                   false,
		"a\x7fb":                 false,
		"a~b":                    false,
		"a^b":                    false,
		"a:b":                    false,
		"a?b":                    false,
		"a*b":                    false,
		"a[b":                    false,
		`a\b`:                    false,
		"a\xffb":                 false,
	} {
		if got := ValidBranch(s); got != want {
			t.Errorf("ValidBranch(%q) = %v, want %v", s, got, want)
		}
	}
}

// TestValidValues checks the number and title checks of Spec 7.6 "Ingest
// steps": a pull request number from 1 to 2147483647, a title of 1 to 1024
// characters (characters, not bytes).
func TestValidValues(t *testing.T) {
	for n, want := range map[int64]bool{0: false, 1: true, 2147483647: true, 2147483648: false, -1: false} {
		if ValidNumber(n) != want {
			t.Errorf("ValidNumber(%d)", n)
		}
	}
	for s, want := range map[string]bool{"": false, "t": true, strings.Repeat("ä", 1024): true,
		strings.Repeat("a", 1025): false, "\xff": false,
		// PostgreSQL refuses U+0000 in a text column (Spec 7.6 "Ingest steps":
		// a value that fails its check never stops the transaction).
		"t\x00t": false, "\x00": false, "tab\tok": true} {
		if ValidTitle(s) != want {
			t.Errorf("ValidTitle(%q)", s)
		}
	}
	// The title that Plumbline keeps has at most 256 characters.
	for in, want := range map[string]string{"": "", "t": "t", strings.Repeat("ä", 256): strings.Repeat("ä", 256),
		strings.Repeat("ä", 255) + "bc": strings.Repeat("ä", 255) + "b"} {
		if got := CutTitle(in); got != want {
			t.Errorf("CutTitle(%q) = %q", in, got)
		}
	}
	for s, want := range map[string]bool{"open": true, "merged": true, "closed": true, "draft": false} {
		if ValidState(s) != want {
			t.Errorf("ValidState(%q)", s)
		}
	}
	for _, c := range []struct {
		state  string
		merged bool
		want   string
	}{{"open", false, "open"}, {"closed", false, "closed"}, {"closed", true, "merged"}, {"weird", false, "open"}} {
		if got := WebhookState(c.state, c.merged); got != c.want {
			t.Errorf("WebhookState(%s, %v) = %s", c.state, c.merged, got)
		}
	}
}
