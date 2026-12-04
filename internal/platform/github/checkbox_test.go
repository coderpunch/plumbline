package github

import "testing"

// TestCheckboxChange: the term "Checkbox change" of Spec 4.5.3: more checked
// boxes than changes.body.from and a Renovate marker of list D.
func TestCheckboxChange(t *testing.T) {
	sp := func(s string) *string { return &s }
	cases := []struct {
		name    string
		body    string
		from    *string
		markers []string
		want    bool
	}{
		{"pr box checked", " - [x] <!-- rebase-check -->", sp(" - [ ] <!-- rebase-check -->"), PRMarkers, true},
		{"pr box checked upper case", " - [X] <!-- rebase-check -->", sp(" - [ ] <!-- rebase-check -->"), PRMarkers, true},
		{"pr debug marker", "- [x] retry <!--renovate-debug:abc-->", sp("- [ ] retry <!--renovate-debug:abc-->"), PRMarkers, true},
		{"box unchecked", " - [ ] <!-- rebase-check -->", sp(" - [x] <!-- rebase-check -->"), PRMarkers, false},
		{"same count", " - [x] <!-- rebase-check -->", sp(" - [x] <!-- rebase-check -->"), PRMarkers, false},
		{"body not changed", " - [x] <!-- rebase-check -->", nil, PRMarkers, false},
		{"no marker", " - [x] do it", sp(" - [ ] do it"), PRMarkers, false},
		{"marker case as written", " - [x] <!-- REBASE-CHECK -->", sp(" - [ ] <!-- REBASE-CHECK -->"), PRMarkers, false},
		{"issue marker in a pr body", " - [x] <!-- approve-all-pending-prs -->", sp(" - [ ] <!-- approve-all-pending-prs -->"), PRMarkers, false},
		{"issue approve-all", " - [x] <!-- approve-all-pending-prs -->", sp(" - [ ] <!-- approve-all-pending-prs -->"), IssueMarkers, true},
		{"issue approveGroup branch", " - [x] <!-- approveGroup-branch=g -->", sp(" - [ ] <!-- approveGroup-branch=g -->"), IssueMarkers, true},
		{"issue create-config-migration-pr", "- [x] <!-- create-config-migration-pr -->", sp("- [ ] <!-- create-config-migration-pr -->"), IssueMarkers, true},
		{"pr marker in an issue body", " - [x] <!-- rebase-check -->", sp(" - [ ] <!-- rebase-check -->"), IssueMarkers, false},
		{"empty body", "", sp(""), IssueMarkers, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := checkboxChange(c.body, c.from, c.markers); got != c.want {
				t.Errorf("checkboxChange = %v, want %v", got, c.want)
			}
		})
	}
}

// TestIssueMarkers: list D of Spec 4.5.3 has 5 fixed issue markers and 10
// branch markers.
func TestIssueMarkers(t *testing.T) {
	want := []string{
		"<!-- approve-all-pending-prs -->", "<!-- create-all-awaiting-schedule-prs -->", "<!-- create-all-rate-limited-prs -->",
		"<!-- rebase-all-open-prs -->", "<!-- create-config-migration-pr -->",
		"<!-- approve-branch=", "<!-- approveGroup-branch=", "<!-- unschedule-branch=", "<!-- unlimit-branch=",
		"<!-- retry-branch=", "<!-- approvePr-branch=", "<!-- rebase-branch=", "<!-- unpend-branch=",
		"<!-- other-branch=", "<!-- recreate-branch=",
	}
	if len(IssueMarkers) != len(want) {
		t.Fatalf("got %d markers", len(IssueMarkers))
	}
	for i := range want {
		if IssueMarkers[i] != want[i] {
			t.Errorf("marker %d = %q, want %q", i, IssueMarkers[i], want[i])
		}
	}
}
