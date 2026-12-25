package ui

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/model"
)

// The values of the form field action of POST .../jobs/run. The field
// tells the two actions apart, because an empty Create/Rebase selection
// sends no field branch, as Run job does (Spec 8.6, the action table and
// "Dependency Dashboard action").
const (
	actionRunJob = "run"
	actionRebase = "rebase"
)

// maxBranches is the bound of checkedBranches (Spec 7.3.2: "the list has at
// most 100 items"; Spec 8.6 "Dependency Dashboard action").
const maxBranches = 100

// runJobOff is the text of the 403 page of Run job while ui.enableRunJob is
// false (Spec 8.6 "Dependency Dashboard action").
const runJobOff = "Run job is turned off"

// postForm parses the form of a POST: a body above 1 MiB is a
// *http.MaxBytesError (the 400 page, Spec 8.7 "CSRF"), any other parse
// error is errBadForm (the 400 page).
func postForm(r *http.Request) (url.Values, error) {
	if err := r.ParseForm(); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return nil, err
		}
		return nil, errBadForm
	}
	return r.PostForm, nil
}

// failForm answers an error of postForm or of the form rules: the 400 page.
func (u *UI) failForm(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errBadForm) {
		u.errorPage(w, r, http.StatusBadRequest)
		return
	}
	u.fail(w, r, err)
}

// seeOther answers the Post/Redirect/Get of an action: 303 to path with
// the result value result from a fixed list (Spec 8.6).
func seeOther(w http.ResponseWriter, r *http.Request, path, result string) {
	http.Redirect(w, r, path+"?result="+url.QueryEscape(result), http.StatusSeeOther)
}

// dedupe returns the values in their first order without repeats.
func dedupe(vs []string) []string {
	out := make([]string, 0, len(vs))
	seen := make(map[string]bool, len(vs))
	for _, v := range vs {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// runJob is POST /ui/repos/{orgRepo}/-/jobs/run: Run job (form field action
// run, no branch) and Create/Rebase (action rebase, the repeated field
// branch) (Spec 8.6 "Dependency Dashboard action", EE-186, EE-188). The
// route needs repo:write or org:write. Both use the enqueue path of
// enqueueRepoJobPublic with the reason web-ui, the selected branch names as
// checkedBranches:
//   - Run job while ui.enableRunJob is false: the 403 page "Run job is
//     turned off"; Create/Rebase does not depend on the setting;
//   - Create/Rebase with an empty selection or more than 100 branch names
//     (after the removal of repeats): the 400 page, no enqueue;
//   - the service layer applies the bounds of Spec 7.3.2 to the names and
//     does not compare them with the last report.
//
// After the enqueue, 303 to the Jobs screen (Run job) or to the Dependency
// Dashboard (Create/Rebase) with the enqueue result inserted, updated or
// unchanged (EE-045).
func (u *UI) runJob(w http.ResponseWriter, r *http.Request, ps Params) {
	orgRepo, _, _, ok := orgRepoParam(ps)
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	form, err := postForm(r)
	if err != nil {
		u.failForm(w, r, err)
		return
	}
	branches := dedupe(form["branch"])
	var back string
	switch form.Get("action") {
	case actionRunJob:
		if !u.o.Config.UI.EnableRunJob {
			u.errorPageWith(w, r, http.StatusForbidden, runJobOff+".", "")
			return
		}
		if len(branches) > 0 {
			u.errorPage(w, r, http.StatusBadRequest)
			return
		}
		back = repoScreen(orgRepo, "jobs")
	case actionRebase:
		if len(branches) == 0 || len(branches) > maxBranches {
			u.errorPage(w, r, http.StatusBadRequest)
			return
		}
		back = repoScreen(orgRepo, "dashboard")
	default:
		u.errorPage(w, r, http.StatusBadRequest)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	res, err := svc.Enqueue(r.Context(), u.principal(r), orgRepo, branches, model.ReasonWebUI)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	seeOther(w, r, back, res.Change)
}

// jobIDParam returns the job ID of the path: a UUID in its 36-character
// form (Spec 7.2), else ok is false (the 404 page).
func jobIDParam(ps Params) (uuid.UUID, bool) {
	raw, ok := param(ps, "jobId")
	if !ok || len(raw) != 36 {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(raw)
	return id, err == nil
}

// cancelJob is POST /ui/repos/{orgRepo}/-/jobs/{jobId}/cancel: the cancel
// of the Job log screen (Spec 8.6 Job log row; repo:write or org:write;
// cancelJob of Spec 7.4, no audit row for this scoped action). A job of
// another repository gets the 404 page (EE-132). After the cancel, 303 to
// the job page with the cancel state (cancelled or cancel-requested) as
// the result value.
func (u *UI) cancelJob(w http.ResponseWriter, r *http.Request, ps Params) {
	orgRepo, _, _, ok := orgRepoParam(ps)
	id, idOK := jobIDParam(ps)
	if !ok || !idOK {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	if _, err := postForm(r); err != nil {
		u.failForm(w, r, err)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	res, err := svc.CancelJob(r.Context(), u.principal(r), orgRepo, id)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	seeOther(w, r, repoScreen(orgRepo, "jobs/"+id.String()), res.State)
}
