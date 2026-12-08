package ui

import (
	"net/http"
	"slices"
	"strings"

	"github.com/coderpunch/plumbline/internal/restapi"
)

// managerYears is the LibYears of one package manager.
type managerYears struct {
	Manager string
	Years   float64
}

// libYearsData is the data of the LibYears screens: the total, the total
// of each manager (highest first) and the dependency counts (Spec 7.6
// "LibYears").
type libYearsData struct {
	Kind, Name, Path   string // Kind: org or repo
	Repo               *repoHead
	Total              float64
	Managers           []managerYears
	Outdated, DepTotal int64
}

// libYearsOf returns the view of v.
func libYearsOf(v *restapi.LibYearsWithStatus) libYearsData {
	d := libYearsData{Total: v.LibYears.Total, Outdated: v.DependencyStatus.Outdated, DepTotal: v.DependencyStatus.Total}
	for m, y := range v.LibYears.Managers {
		d.Managers = append(d.Managers, managerYears{Manager: m, Years: y})
	}
	slices.SortFunc(d.Managers, func(a, b managerYears) int {
		switch {
		case a.Years > b.Years:
			return -1
		case a.Years < b.Years:
			return 1
		}
		return strings.Compare(a.Manager, b.Manager)
	})
	return d
}

// orgLibYears is GET /ui/orgs/{org}/-/libyears: the LibYears of an
// organization (Spec 8.6 LibYears row, EE-141; org:write).
func (u *UI) orgLibYears(w http.ResponseWriter, r *http.Request, ps Params) {
	org, ok := param(ps, "org")
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	v, err := svc.OrgLibYears(r.Context(), u.principal(r), org)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := libYearsOf(v)
	d.Kind, d.Name, d.Path = "org", org, orgPath(org)
	u.render(w, r, http.StatusOK, "libyears", Page{Title: org + " LibYears", Data: d})
}

// repoLibYears is GET /ui/repos/{orgRepo}/-/libyears: the LibYears of a
// repository (Spec 8.6 LibYears row, EE-138; repo:read or org:write).
func (u *UI) repoLibYears(w http.ResponseWriter, r *http.Request, ps Params) {
	orgRepo, _, _, ok := orgRepoParam(ps)
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	v, err := svc.RepoLibYears(r.Context(), u.principal(r), orgRepo)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := libYearsOf(v)
	d.Kind, d.Name, d.Repo = "repo", orgRepo, u.repoHead(orgRepo, "libyears")
	u.render(w, r, http.StatusOK, "libyears", Page{Title: orgRepo + " LibYears", Data: d})
}
