package ui

import (
	"net/http"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi"
)

// pullStates are the values of the state filter of the pull request list
// (Spec 7.3.5 getPullRequests); "" is all.
var pullStates = []string{"", "open", "merged", "closed"}

// pullRow is one pull request.
type pullRow struct {
	Number               int64
	Title, Branch, State string
	Link                 string
	CreatedAt, UpdatedAt time.Time
}

// pullsData is the data of the pull request screen.
type pullsData struct {
	Repo   *repoHead
	States []filterLink
	Rows   []pullRow
	Pager  Pager
}

// pulls is GET /ui/repos/{orgRepo}/-/pulls: the pull request report of a
// repository (Spec 8.6 Pull requests row, EE-145, EE-153), highest number
// first, with the state filter and ui.pageSize rows on each page (M4
// Q-62).
func (u *UI) pulls(w http.ResponseWriter, r *http.Request, ps Params) {
	orgRepo, _, _, ok := orgRepoParam(ps)
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	q := restapi.PullQuery{State: r.URL.Query().Get("state"), Cursor: cursorOf(r), Limit: u.pageSize()}
	page, err := svc.PullRequests(r.Context(), u.principal(r), orgRepo, q)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	d := pullsData{Repo: u.repoHead(orgRepo, "pulls"), States: filterLinks(r, "state", "", pullStates), Pager: pagerFor(r, page.Next), Rows: []pullRow{}}
	for _, p := range page.Items {
		d.Rows = append(d.Rows, pullRow{
			Number: p.PRNumber, Title: p.PRTitle, Branch: p.BranchName, State: p.State, Link: p.Link,
			CreatedAt: tm(p.PRCreatedAt), UpdatedAt: time.Time(p.UpdatedInDB),
		})
	}
	u.render(w, r, http.StatusOK, "pulls", Page{Title: orgRepo + " pull requests", Data: d})
}
