// Derived from mogenius/renovate-operator, commit b8be46c,
// file src/webhook/renovateCheckbox.go. Copyright (c) 2025 mogenius. MIT License.
// See THIRD_PARTY_NOTICES.md.

package github

import "strings"

// Checkbox change detection (Spec 2.8.5; mog:src/webhook/renovateCheckbox.go:L9-L60).
//
// Changes of the port (Spec 4.5.3 terms "Checkbox change" and "Renovate marker"):
//   - The marker strings are list D of Spec 4.5.3, split into the pull
//     request markers and the issue markers. The match is an exact substring
//     match with the case as written.
//   - A checkbox change needs more checked boxes ("- [x]" or "- [X]") in the
//     new body than in changes.body.from, not only one checked box.

// PRMarkers are the Renovate markers of a pull request body (Spec 4.5.3 list D).
var PRMarkers = []string{
	"<!-- rebase-check -->",
	"<!--renovate-debug:",
}

// issueBranchMarkerNames are the <name> values of the issue marker
// "<!-- <name>-branch=" (Spec 4.5.3 list D).
var issueBranchMarkerNames = []string{
	"approve", "approveGroup", "unschedule", "unlimit", "retry", "approvePr", "rebase", "unpend", "other", "recreate",
}

// IssueMarkers are the Renovate markers of an issue body (Spec 4.5.3 list D).
var IssueMarkers = func() []string {
	m := []string{
		"<!-- approve-all-pending-prs -->",
		"<!-- create-all-awaiting-schedule-prs -->",
		"<!-- create-all-rate-limited-prs -->",
		"<!-- rebase-all-open-prs -->",
		"<!-- create-config-migration-pr -->",
	}
	for _, n := range issueBranchMarkerNames {
		m = append(m, "<!-- "+n+"-branch=")
	}
	return m
}()

// hasMarker reports whether body has one of the markers.
func hasMarker(body string, markers []string) bool {
	if body == "" {
		return false
	}
	for _, m := range markers {
		if strings.Contains(body, m) {
			return true
		}
	}
	return false
}

// checkedBoxes counts the checked boxes of a body.
func checkedBoxes(body string) int {
	return strings.Count(body, "- [x]") + strings.Count(body, "- [X]")
}

// checkboxChange reports a checkbox change (Spec 4.5.3): the body changed
// (from is not nil), the new body has more checked boxes than from, and it
// has one of the markers.
func checkboxChange(body string, from *string, markers []string) bool {
	if from == nil || !hasMarker(body, markers) {
		return false
	}
	return checkedBoxes(body) > checkedBoxes(*from)
}
