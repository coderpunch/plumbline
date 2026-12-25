package ui

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// queueRow is one worker queue of the Queues screen.
type queueRow struct {
	restapi.WorkerQueue
	Path string // the path prefix of its actions
	// Declared: the configuration file declares the queue (Spec 9.6). The
	// screen shows no control for it; the server refuses a change with 409
	// declared-in-config all the same.
	Declared bool
}

// assignmentTarget is an organization or repository that the screen offers
// to assign: the GET lookup ?org= or ?repo= gives its form, because the
// action path holds the name (Spec 8.6: POST
// /ui/admin/assignments/org/{org} and .../repo/{org}/{repo}).
type assignmentTarget struct {
	Kind, Name, Path string
	Declared         bool
	// Queue is the current queue: of a repository the effective queue (its
	// assignment, else the assignment of its organization, else main;
	// getRepositoryStats), of an organization its assignment, else main
	// (Spec 3.2.5). Unknown: Plumbline does not know the repository.
	// Unreadable: the caller cannot read the repository (no scope on it, or
	// GitHub did not answer); the forms stay.
	Queue               string
	Unknown, Unreadable bool
}

// queuesData is the data of the Queues and pools screen.
type queuesData struct {
	Queues      []queueRow
	QueueNames  []string
	Pools       []restapi.Pool
	Assignments []restapi.QueueAssignment
	Target      *assignmentTarget
	LookupOrg   string
	LookupRepo  string
}

// queueResults are the result values of the queue actions (Spec 8.6
// Post/Redirect/Get).
var queueResults = map[string]string{
	"queue-created":      "The queue is created.",
	"queue-updated":      "The queue is changed.",
	"queue-deleted":      "The queue is deleted.",
	"assignment-set":     "The queue assignment is set.",
	"assignment-cleared": "The queue assignment is cleared.",
}

const queuesPath = "/ui/admin/queues"

// declaredQueue reports whether the configuration declares the queue name.
func declaredQueue(cfg *config.Config, name string) bool {
	return slices.ContainsFunc(cfg.Declared().Queues, func(q config.DeclaredQueue) bool { return q.Name == name })
}

// assignmentOf returns the assignment of the target (lower case, Spec
// 3.2.5) of the kind "org" or "repo", or nil.
func assignmentOf(list []restapi.QueueAssignment, kind, target string) *restapi.QueueAssignment {
	t := strings.ToLower(target)
	if i := slices.IndexFunc(list, func(a restapi.QueueAssignment) bool { return a.Kind == kind && a.Target == t }); i >= 0 {
		return &list[i]
	}
	return nil
}

// adminQueues is GET /ui/admin/queues: the Queues and pools screen (Spec
// 8.6, System; EE-050 to EE-054, EE-123 to EE-130): the worker queues with
// their counts and the declared flag, the queue assignments with their
// declared flag, the pools
// with their caps and the configuration check state of each pool (Spec
// 5.16), and the forms of the queue and assignment actions. Declared
// objects show no control (Spec 9.6).
//
// Design choice: the declared flag of a queue comes from the loaded
// configuration, because WorkerQueue (the OA schema) has no declared
// field; the reconcile of Spec 9.6 makes the rows equal to the file. The
// assignments and their declared flag come from ListAssignments. The
// lookup of a repository shows its current effective queue
// (getRepositoryStats) when the caller can read it; the lookup of an
// organization shows its assignment, else main.
func (u *UI) adminQueues(w http.ResponseWriter, r *http.Request, _ Params) {
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	p := u.principal(r)
	queues, err := svc.ListQueues(r.Context(), p)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	pools, err := svc.ListPools(r.Context(), p)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	assigns, err := svc.ListAssignments(r.Context(), p)
	if err != nil {
		u.fail(w, r, err)
		return
	}
	cfg := u.o.Config
	d := queuesData{Pools: pools, Assignments: assigns, Queues: []queueRow{}}
	for _, q := range queues {
		d.Queues = append(d.Queues, queueRow{WorkerQueue: q, Path: queuesPath + "/" + url.PathEscape(q.Name), Declared: declaredQueue(cfg, q.Name)})
		d.QueueNames = append(d.QueueNames, q.Name)
	}
	qv := r.URL.Query()
	d.LookupOrg, d.LookupRepo = strings.TrimSpace(qv.Get("org")), strings.TrimSpace(qv.Get("repo"))
	switch {
	case d.LookupOrg != "" && validName(d.LookupOrg, 1):
		d.Target = &assignmentTarget{Kind: "org", Name: d.LookupOrg, Path: "/ui/admin/assignments/org/" + url.PathEscape(d.LookupOrg), Queue: "main"}
		if a := assignmentOf(assigns, "org", d.LookupOrg); a != nil {
			d.Target.Queue, d.Target.Declared = a.Queue, a.Declared
		}
	case d.LookupRepo != "" && validName(d.LookupRepo, 2):
		org, repo, _ := strings.Cut(d.LookupRepo, "/")
		d.Target = &assignmentTarget{Kind: "repo", Name: d.LookupRepo,
			Path: "/ui/admin/assignments/repo/" + url.PathEscape(org) + "/" + url.PathEscape(repo)}
		if a := assignmentOf(assigns, "repo", d.LookupRepo); a != nil {
			d.Target.Declared = a.Declared
		}
		// Spec 8.6 Queues and pools row ("assignments"): the current queue
		// of the repository.
		// The read is best effort: getRepositoryStats needs a scope on the
		// repository, but the assignment needs the system grant only (Spec
		// 8.6), and system gives no RBAC scope (Spec 8.4, EE-171). A caller
		// without the scope (also for a name that does not exist, Spec 8.4
		// list rule) or a GitHub fault keeps the screen and the forms.
		stats, err := svc.RepoStats(r.Context(), p, d.LookupRepo)
		ae, _ := errors.AsType[*apierr.Error](err)
		_, unavailable := errors.AsType[*auth.UnavailableError](err)
		switch {
		case err == nil && stats != nil:
			d.Target.Queue = stats.QueueName
		case ae != nil && ae.Code.Status(apierr.ModeStrict) == http.StatusNotFound:
			d.Target.Unknown = true
		case errors.Is(err, auth.ErrForbidden) || unavailable:
			d.Target.Unreadable = true
		case err != nil:
			u.fail(w, r, err)
			return
		}
	}
	u.render(w, r, http.StatusOK, "admin_queues", Page{Title: "Queues and pools", Flash: resultText(r, queueResults), Data: d})
}

// validName reports a name of segs segments ("<org>" or "<org>/<repo>")
// without an empty segment or a segment "." , ".." or "-", which the path
// of the action could not carry (Spec 7.2 rules 4 and 5, Spec 8.7 step 3).
func validName(name string, segs int) bool {
	parts := strings.Split(name, "/")
	if len(parts) != segs {
		return false
	}
	for _, s := range parts {
		if s == "" || s == "." || s == ".." || s == "-" || strings.ContainsAny(s, "\\") {
			return false
		}
	}
	return true
}

// createQueue is POST /ui/admin/queues: createWorkerQueue (System; Spec
// 7.3.3) with the fields name and description.
func (u *UI) createQueue(w http.ResponseWriter, r *http.Request, _ Params) {
	form, err := postForm(r)
	if err != nil {
		u.failForm(w, r, err)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	in := restapi.QueueInput{Name: strings.TrimSpace(form.Get("name")), Description: form.Get("description")}
	if _, err := svc.CreateQueue(r.Context(), u.principal(r), in); err != nil {
		u.fail(w, r, err)
		return
	}
	seeOther(w, r, queuesPath, "queue-created")
}

// updateQueue is POST /ui/admin/queues/{name}/update: updateWorkerQueue
// (System; Spec 7.3.3) with the fields description and locked (a
// checkbox: present is true).
func (u *UI) updateQueue(w http.ResponseWriter, r *http.Request, ps Params) {
	name, ok := param(ps, "name")
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	form, err := postForm(r)
	if err != nil {
		u.failForm(w, r, err)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	desc, locked := form.Get("description"), form.Get("locked") != ""
	if _, err := svc.UpdateQueue(r.Context(), u.principal(r), name, restapi.QueueUpdate{Description: &desc, Locked: &locked}); err != nil {
		u.fail(w, r, err)
		return
	}
	seeOther(w, r, queuesPath, "queue-updated")
}

// deleteQueue is POST /ui/admin/queues/{name}/delete: deleteWorkerQueue
// (System; Spec 7.3.3).
func (u *UI) deleteQueue(w http.ResponseWriter, r *http.Request, ps Params) {
	name, ok := param(ps, "name")
	if !ok {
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
	if err := svc.DeleteQueue(r.Context(), u.principal(r), name); err != nil {
		u.fail(w, r, err)
		return
	}
	seeOther(w, r, queuesPath, "queue-deleted")
}

// assignment reads the form of an assignment action: the field action is
// assign (with the field queue) or clear.
func assignment(r *http.Request) (clear bool, queue string, err error) {
	form, err := postForm(r)
	if err != nil {
		return false, "", err
	}
	switch form.Get("action") {
	case "assign":
		queue = strings.TrimSpace(form.Get("queue"))
		if queue == "" {
			return false, "", errBadForm
		}
		return false, queue, nil
	case "clear":
		return true, "", nil
	}
	return false, "", errBadForm
}

// assignOrg is POST /ui/admin/assignments/org/{org}: assignOrgQueue or
// clearOrgQueue (System; Spec 7.3.3, EE-127, EE-128).
func (u *UI) assignOrg(w http.ResponseWriter, r *http.Request, ps Params) {
	org, ok := param(ps, "org")
	if !ok {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	clear, queue, err := assignment(r)
	if err != nil {
		u.failForm(w, r, err)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	if clear {
		err = svc.ClearOrg(r.Context(), u.principal(r), org)
	} else {
		err = svc.AssignOrg(r.Context(), u.principal(r), org, queue)
	}
	u.assigned(w, r, clear, err)
}

// assignRepo is POST /ui/admin/assignments/repo/{org}/{repo}:
// assignRepoQueue or clearRepoQueue (System; Spec 7.3.3, EE-129, EE-130).
func (u *UI) assignRepo(w http.ResponseWriter, r *http.Request, ps Params) {
	org, ok1 := param(ps, "org")
	repo, ok2 := param(ps, "repo")
	if !ok1 || !ok2 {
		u.errorPage(w, r, http.StatusNotFound)
		return
	}
	clear, queue, err := assignment(r)
	if err != nil {
		u.failForm(w, r, err)
		return
	}
	svc, ok := u.services(w, r)
	if !ok {
		return
	}
	if clear {
		err = svc.ClearRepo(r.Context(), u.principal(r), org+"/"+repo)
	} else {
		err = svc.AssignRepo(r.Context(), u.principal(r), org+"/"+repo, queue)
	}
	u.assigned(w, r, clear, err)
}

// assigned answers an assignment action.
func (u *UI) assigned(w http.ResponseWriter, r *http.Request, clear bool, err error) {
	switch {
	case err != nil:
		u.fail(w, r, err)
	case clear:
		seeOther(w, r, queuesPath, "assignment-cleared")
	default:
		seeOther(w, r, queuesPath, "assignment-set")
	}
}
