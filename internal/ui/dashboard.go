package ui

import (
	"net/http"
	"strings"

	"github.com/coderpunch/plumbline/internal/restapi"
)

// dashboardList is one of the 11 lists of the Dependency Dashboard.
type dashboardList struct {
	ID, Heading string
	Entries     []dashboardEntry
}

// dashboardEntry is one branch of a list. Selectable is false without a
// branch name: the checkbox cannot be selected (Spec 8.6 "Dependency
// Dashboard action").
type dashboardEntry struct {
	Branch, Title, Result string
	PRNo                  int64
	HasPR, Selectable     bool
	Upgrades              []string
}

// dashboardData is the data of the Dependency Dashboard screen.
type dashboardData struct {
	Repo                              *repoHead
	Problems, Warnings, AffectedFiles []string
	Lists                             []dashboardList
	Empty                             bool // the repository has no report yet
	// Rebase: the principal has repo:write or org:write, so the screen
	// shows the checkboxes and the Create/Rebase button (Spec 8.6; the
	// server checks the grant again).
	Rebase  bool
	RunPath string
}

// dashboardLists are the 11 lists of BranchUpdates in the order of the
// table of Spec 7.6 "Dashboard model", with the headings of the CLI
// sections.
var dashboardLists = []struct {
	id, heading string
	get         func(*restapi.BranchUpdates) []restapi.DashboardUpdate
}{
	{"pendingApproval", "Pending Approval", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.PendingApproval }},
	{"awaitingSchedule", "Awaiting Schedule", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.AwaitingSchedule }},
	{"rateLimited", "Rate-Limited", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.RateLimited }},
	{"errored", "Errored", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.Errored }},
	{"prCreationApprovalRequired", "PR Creation Approval Required", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.PRCreationApprovalRequired }},
	{"editedOrBlocked", "PR Edited (Blocked)", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.EditedOrBlocked }},
	{"pendingStatusChecks", "Pending Status Checks", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.PendingStatusChecks }},
	{"pendingBranchAutomerge", "Pending Branch Automerge", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.PendingBranchAutomerge }},
	{"otherBranches", "Other Branches", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.OtherBranches }},
	{"open", "Open", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.Open }},
	{"ignoredOrBlocked", "PR Closed (Blocked)", func(b *restapi.BranchUpdates) []restapi.DashboardUpdate { return b.IgnoredOrBlocked }},
}

// str is the value of an optional text.
func str(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// upgradeText is one upgrade of a branch: "<depName> <current> → <new>".
func upgradeText(up restapi.DashboardBranchUpgrade) string {
	name := str(up.DepName)
	if name == "" {
		name = str(up.PackageName)
	}
	parts := []string{name}
	if up.CurrentValue.Set && !up.CurrentValue.Null {
		parts = append(parts, up.CurrentValue.V)
	}
	for _, n := range up.Updates {
		to := str(n.NewVersion)
		if to == "" {
			to = str(n.NewValue)
		}
		if to != "" {
			parts = append(parts, "→ "+to)
		}
		if n.UpdateType != nil {
			parts = append(parts, "("+*n.UpdateType+")")
		}
	}
	return strings.Join(parts, " ")
}

// dashboardOf returns the view of the dashboard d.
func dashboardOf(d *restapi.RenovateDashboard) dashboardData {
	var out dashboardData
	if d.Notes != nil {
		out.Problems, out.Warnings, out.AffectedFiles = d.Notes.RepoProblems, d.Notes.WarningMessages, d.Notes.WarningAffectedFiles
	}
	out.Empty = d.Notes == nil && d.Updates == nil && len(d.Deps) == 0
	updates := d.Updates
	if updates == nil {
		updates = &restapi.BranchUpdates{}
	}
	for _, l := range dashboardLists {
		list := dashboardList{ID: l.id, Heading: l.heading, Entries: []dashboardEntry{}}
		for _, e := range l.get(updates) {
			de := dashboardEntry{Branch: str(e.BranchName), Title: str(e.PRTitle), Result: str(e.PlumblineResult)}
			de.Selectable = de.Branch != ""
			if e.PRNo != nil {
				de.HasPR, de.PRNo = true, *e.PRNo
			}
			for _, up := range e.Upgrades {
				de.Upgrades = append(de.Upgrades, upgradeText(up))
			}
			list.Entries = append(list.Entries, de)
		}
		out.Lists = append(out.Lists, list)
	}
	return out
}

// dashboard is GET /ui/repos/{orgRepo}/-/dashboard: the Dependency
// Dashboard (Spec 8.6 Dependency Dashboard row, EE-188): the notes and
// the 11 lists of the last report (Spec 7.6) with a checkbox for each
// entry; an entry without a branch name has a checkbox that the user cannot
// select. Create/Rebase is a POST form to .../jobs/run with the repeated
// field branch; the TypeScript module dashboard.ts adds select all/none
// and the count, the native form submit works without it.
func (u *UI) dashboard(w http.ResponseWriter, r *http.Request, ps Params) {
	orgRepo, org, repo, ok := orgRepoParam(ps)
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	dash, err := svc.Dashboard(r.Context(), u.principal(r), orgRepo)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := dashboardOf(dash)
	d.Repo = u.repoHead(orgRepo, "dashboard")
	d.Rebase = u.canRepoWrite(r, org, repo)
	d.RunPath = repoScreen(orgRepo, "jobs/run")
	u.render(w, r, http.StatusOK, "dashboard", Page{Title: orgRepo + " Dependency Dashboard", Flash: resultText(r, enqueueResults), Data: d})
}
