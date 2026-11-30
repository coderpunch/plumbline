package model

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// TestCheckedBranchBoundsMatchSpec: the bounds of the code are the numbers
// of the rule sentence of Spec 7.3.2 rule 1 and Spec 7.3.4, and of the
// builder rules of Spec 5.4.1.
func TestCheckedBranchBoundsMatchSpec(t *testing.T) {
	rule := fmt.Sprintf("Each `checkedBranches` item is a non-empty string of at most %d bytes without a control "+
		"character (U+0000 to U+001F or U+007F to U+009F), and the list has at most %d items; else `400` `invalid-body`.",
		MaxBranchBytes, MaxCheckedBranches)
	for _, tc := range []struct {
		file  string
		want  []string
		count int
	}{
		{"07-api-reporting-events.md", []string{rule}, 2}, // 7.3.2 and 7.3.4
		{"05-execution.md", []string{
			fmt.Sprintf("that is longer than %d bytes, or that has a control character (U+0000 to U+001F or U+007F to U+009F)", MaxBranchBytes),
			fmt.Sprintf("3. Keep the first %d of the remaining items and drop the rest.", MaxCheckedBranches),
		}, 1},
		{"03-data-model.md", []string{fmt.Sprintf("ORDER BY b LIMIT %d)", MaxCheckedBranches)}, 2}, // 3.3.2 and 3.3.8
	} {
		b, err := os.ReadFile("../../docs/specification/" + tc.file)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range tc.want {
			if n := strings.Count(string(b), w); n != tc.count {
				t.Errorf("%s has %q %d times, want %d", tc.file, w, n, tc.count)
			}
		}
	}
}

// TestValidCheckedBranch: the item bounds of Spec 7.3.2 rule 1.
func TestValidCheckedBranch(t *testing.T) {
	for _, tc := range []struct {
		b    string
		want bool
	}{
		{"main", true},
		{"renovate/lodash-4.x", true},
		{"zweig/ä", true},
		{strings.Repeat("b", MaxBranchBytes), true},
		{strings.Repeat("ä", MaxBranchBytes/2) + "b", true}, // 255 bytes
		{"", false},
		{strings.Repeat("b", MaxBranchBytes+1), false},
		{strings.Repeat("ä", MaxBranchBytes/2+1), false}, // 256 bytes
		{"a\x00b", false},
		{"a\nb", false},
		{"a\x1fb", false},
		{"a\x7fb", false},
		{"a\u0080b", false},
		{"a\u009fb", false},
		{"a b", true}, // no-break space is not a control character
	} {
		if got := ValidCheckedBranch(tc.b); got != tc.want {
			t.Errorf("ValidCheckedBranch(%q) = %v, want %v", tc.b, got, tc.want)
		}
	}
}

// TestBoundCheckedBranches: the rules 1 to 4 of the job config builder of
// Spec 5.4.1: the stored order stays, an item out of bounds is dropped, the
// first 100 of the remaining items stay, and an empty result is [] (not nil).
func TestBoundCheckedBranches(t *testing.T) {
	many := func(from, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("b-%03d", from+i)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		in   []string
		want []string
	}{
		{"nil", nil, []string{}},
		{"empty", []string{}, []string{}},
		{"stored order", []string{"z", "a", "m"}, []string{"z", "a", "m"}},
		{"all out of bounds", []string{"", "a\x00", strings.Repeat("b", MaxBranchBytes+1)}, []string{}},
		{"out of bounds dropped", []string{"a", "", "b\n", "c", "d\u0085"}, []string{"a", "c"}},
		{"exactly 100", many(0, 100), many(0, 100)},
		{"first 100 stay", many(0, 150), many(0, 100)},
		{"drop before the cut", append([]string{"", "x\x01"}, many(0, 101)...), many(0, 100)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := slices.Clone(tc.in)
			got := BoundCheckedBranches(tc.in)
			if got == nil || !slices.Equal(got, tc.want) {
				t.Errorf("BoundCheckedBranches = %q, want %q", got, tc.want)
			}
			if !slices.Equal(tc.in, in) {
				t.Errorf("the input changed: %q", tc.in)
			}
		})
	}
}
