package ui

import (
	"net/http"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi"
)

// repoHead is the head of the screens of one repository: the name, the
// link to the platform and the tabs of the repository screens, which all
// need repo:read or org:write (Spec 8.6).
type repoHead struct {
	Name, Link string
	Tabs       []NavItem
}

// repoTabs are the repository screens of Spec 8.6 in the order of the tabs.
var repoTabs = []struct{ id, label string }{
	{"jobs", "Jobs"}, {"dashboard", "Dependency Dashboard"}, {"pulls", "Pull requests"}, {"libyears", "LibYears"},
}

// repoHead returns the head of the screen active of orgRepo.
func (u *UI) repoHead(orgRepo, active string) *repoHead {
	h := &repoHead{Name: orgRepo, Link: u.repoLink(orgRepo)}
	for _, t := range repoTabs {
		h.Tabs = append(h.Tabs, NavItem{ID: t.id, Label: t.label, Path: repoScreen(orgRepo, t.id), Active: t.id == active})
	}
	return h
}

// jobRow is one row of the Jobs screen.
type jobRow struct {
	ID, Path, Status, Reason, Outcome string
	AddedAt, CompletedAt              time.Time
}

// jobsData is the data of the Jobs screen.
type jobsData struct {
	Repo  *repoHead
	Rows  []jobRow
	Pager Pager
	// RunJob: the form of Run job, shown only with ui.enableRunJob and
	// repo:write or org:write (Spec 8.6 Jobs row; the server checks both
	// again at the action).
	RunJob  bool
	RunPath string
}

// enqueueResults are the result values of Run job and Create/Rebase (Spec
// 8.6 "Dependency Dashboard action": the enqueue result inserted, updated
// or unchanged, EE-045) and of the cancel (Spec 7.4 cancelJob).
var enqueueResults = map[string]string{
	"inserted":         "The job is queued (inserted).",
	"updated":          "The pending job is updated (updated).",
	"unchanged":        "The repository already has this job (unchanged).",
	"cancelled":        "The job is cancelled.",
	"cancel-requested": "The cancel is requested; the job stops soon.",
}

// jobs is GET /ui/repos/{orgRepo}/-/jobs: the jobs of a repository (Spec
// 8.6 Jobs row, EE-185): job ID, status, reason, time added and time
// completed, ui.pageSize rows on each page (M4 Q-62); the Run job action
// with the reason web-ui (EE-186).
func (u *UI) jobs(w http.ResponseWriter, r *http.Request, ps Params) {
	orgRepo, org, repo, ok := orgRepoParam(ps)
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	page, err := svc.RepoJobs(r.Context(), u.principal(r), orgRepo, cursorOf(r), u.pageSize())
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := jobsData{
		Repo: u.repoHead(orgRepo, "jobs"), Pager: pagerFor(r, page.Next), Rows: []jobRow{},
		RunJob:  u.o.Config.UI.EnableRunJob && u.canRepoWrite(r, org, repo),
		RunPath: repoScreen(orgRepo, "jobs/run"),
	}
	for _, j := range page.Items {
		d.Rows = append(d.Rows, jobRowOf(orgRepo, j))
	}
	u.render(w, r, http.StatusOK, "jobs", Page{Title: orgRepo + " jobs", Flash: resultText(r, enqueueResults), Data: d})
}

// jobRowOf returns the row of the job j of orgRepo.
func jobRowOf(orgRepo string, j restapi.JobReport) jobRow {
	row := jobRow{
		ID: j.JobID, Path: repoScreen(orgRepo, "jobs/"+j.JobID), Status: j.Status, Reason: j.Reason,
		AddedAt: time.Time(j.AddedAt), CompletedAt: tm(j.CompletedAt),
	}
	if j.PlumblineOutcome != nil {
		row.Outcome = *j.PlumblineOutcome
	}
	return row
}
