package ui

import (
	"net/http"

	"github.com/coderpunch/plumbline/internal/restapi"
)

// orgReportData is the data of the Organization report.
type orgReportData struct {
	Org, Path, Link string
	Report          *restapi.OrgReport
	Counts          []statusCount
}

// orgReport is GET /ui/orgs/{org}/-/report: the Organization report (Spec
// 8.6 Organization report row, EE-144, EE-151): the repository counts, the
// counts of each RepositoryStatus and the pull request counts of
// getOrgStats. The route needs org:write (Spec 8.6).
func (u *UI) orgReport(w http.ResponseWriter, r *http.Request, ps Params) {
	org, ok := param(ps, "org")
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	rep, err := svc.OrgReport(r.Context(), u.principal(r), org)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := orgReportData{Org: org, Path: orgPath(org), Link: u.orgLink(org), Report: rep, Counts: countsOf(&rep.RenovateStatuses)}
	u.render(w, r, http.StatusOK, "org_report", Page{Title: org + " report", Data: d})
}
