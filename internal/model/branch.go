package model

import (
	"strings"
	"unicode"
)

// The bounds of checkedBranches (EE-047): Spec 7.3.2 rule 1 and Spec 7.3.4
// for the API input, Spec 3.3.2 and Spec 3.3.8 for the stored list,
// Spec 5.4.1 for config.json of the job.
const (
	MaxCheckedBranches = 100 // items of one list
	MaxBranchBytes     = 255 // bytes of one item
)

// ValidCheckedBranch reports whether b is in the item bounds of Spec 7.3.2:
// a non-empty string of at most MaxBranchBytes bytes without a control
// character (U+0000 to U+001F or U+007F to U+009F, the set of
// unicode.IsControl).
func ValidCheckedBranch(b string) bool {
	return b != "" && len(b) <= MaxBranchBytes && !strings.ContainsFunc(b, unicode.IsControl)
}

// BoundCheckedBranches applies the rules of Spec 5.4.1 to a stored list:
// it keeps the items in their order, drops each item outside the item bounds
// of ValidCheckedBranch, and keeps the first MaxCheckedBranches of the
// remaining items. The result is never nil, so that it encodes as [].
func BoundCheckedBranches(branches []string) []string {
	out := make([]string, 0, min(len(branches), MaxCheckedBranches))
	for _, b := range branches {
		if len(out) == MaxCheckedBranches {
			break
		}
		if ValidCheckedBranch(b) {
			out = append(out, b)
		}
	}
	return out
}
