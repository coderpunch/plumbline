package ui

import (
	"net/http"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi"
)

// repoRow is one row of the Repositories screen.
type repoRow struct {
	Name, FullName, Path, Status, Queue, Link string
	InstalledAt                               time.Time
	Removed                                   bool
	LastJob                                   *lastJob
}

// lastJob is the last job of a repository: the job ID with the link to the
// job page, the status and the time it completed (or was added).
type lastJob struct {
	ID, Path, Status string
	At               time.Time
}

// reposData is the data of the Repositories screen.
type reposData struct {
	Org, Path, OrgLink, Query, Status string
	Avatar                            avatar
	Statuses                          []filterLink
	Rows                              []repoRow
	Pager                             Pager
	// OrgWrite: the principal has org:write on the organization, so the
	// screen links the Organization report and the LibYears of the
	// organization (Spec 8.6; EE-191).
	OrgWrite bool
}

// lastJobOf returns the view of the last job of the repository orgRepo.
func lastJobOf(orgRepo string, j *restapi.JobReport) *lastJob {
	if j == nil {
		return nil
	}
	at := tm(j.CompletedAt)
	if at.IsZero() {
		at = time.Time(j.AddedAt)
	}
	return &lastJob{ID: j.JobID, Path: repoScreen(orgRepo, "jobs/"+j.JobID), Status: j.Status, At: at}
}

// repos is GET /ui/orgs/{org}: the repositories of an organization that
// the principal can read (Spec 8.4 "List filters": repo:read; EE-191),
// with the name, the install time, the status, the effective queue, the
// last job and the link to the platform; the filters status and name are
// GET query parameters (Spec 8.6 Repositories row); ui.pageSize rows on
// each page (M4 Q-62).
func (u *UI) repos(w http.ResponseWriter, r *http.Request, ps Params) {
	org, ok := param(ps, "org")
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	qv := r.URL.Query()
	q := restapi.RepoListQuery{Status: qv.Get("status"), Q: qv.Get("q"), Cursor: cursorOf(r), Limit: u.pageSize()}
	page, err := svc.OrgRepos(r.Context(), u.principal(r), org, q)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := reposData{
		Org: org, Path: orgPath(org), OrgLink: u.orgLink(org), Query: q.Q, Status: q.Status, Avatar: u.avatarOf(org),
		Statuses: filterLinks(r, "status", "", append([]string{""}, repoStatuses...)),
		Pager:    pagerFor(r, page.Next), Rows: []repoRow{}, OrgWrite: u.canOrgWrite(r, org),
	}
	for _, it := range page.Items {
		d.Rows = append(d.Rows, repoRow{
			Name: it.Name, FullName: it.FullName, Path: repoScreen(it.FullName, "jobs"), Status: it.Status,
			Queue: it.QueueName, Link: u.repoLink(it.FullName), InstalledAt: tm(it.InstalledAt), Removed: it.RemovedAt != nil,
			LastJob: lastJobOf(it.FullName, it.LastJob),
		})
	}
	u.render(w, r, http.StatusOK, "org_repos", Page{Title: org, Data: d})
}
