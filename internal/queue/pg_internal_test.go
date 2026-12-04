package queue

import (
	"strings"
	"testing"
)

// TestTruncateRunes: job_history.error_message holds at most 1024
// characters (Spec 5.9.5); the cut never splits a character.
func TestTruncateRunes(t *testing.T) {
	cases := []struct {
		in   string
		n    int
		want string
	}{
		{"", 3, ""},
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"äöüß", 2, "äö"},
		{strings.Repeat("x", 2000), maxErrMessage, strings.Repeat("x", maxErrMessage)},
	}
	for _, c := range cases {
		if got := truncateRunes(c.in, c.n); got != c.want {
			t.Errorf("truncateRunes(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}
