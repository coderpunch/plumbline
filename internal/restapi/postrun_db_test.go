package restapi

import (
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// postRunT is the PostRunRepositoryInfo body.
type postRunT struct {
	Status  string                     `json:"status"`
	Result  string                     `json:"result"`
	IsStale bool                       `json:"isStale"`
	PRStats *PostRunPullRequestSummary `json:"prStats"`
}

// RPT-12 = EXT-POSTRUN (R-09), EE-083, Spec 7.4 "Post-run repository
// information": status is the mapped status; result is repo_report.result
// ("" for null); prStats counts the pull_request rows at the request
// (total with the ignored rows) and is always present; isStale is true
// only above two intervals of the scheduler that selects the repository
// (U-10; rules 1 to 5, with the rule value of Spec 4.4.7); a repository
// without a finished job gets 404 job-not-found with the message "the
// repository has no finished job"; a removed repository is served; an
// unknown repository gets 404 repo-not-installed for the secret and 403
// for a caller with one name.
func TestPostRunRepositoryInfo(t *testing.T) {
	e := newEnv(t)
	now := time.Now()
	finished := func(repoID int64, age time.Duration) {
		e.history(t, histJob{RepoID: repoID, Added: now.Add(-age - time.Minute), Completed: now.Add(-age),
			Termination: "success"})
	}
	_, apps := e.Repo(t, "coderpunch/apps")
	e.Exec(t, `UPDATE plumbline.repo SET status = 'activated' WHERE id = $1`, apps)
	finished(apps, 5*time.Hour)
	finished(apps, time.Hour) // the last finished job: HOT hourly gives the limit 2 h
	e.report(t, apps, ptr("done"), nil, nil, now)
	e.pull(t, apps, 1, "open", false)
	e.pull(t, apps, 2, "merged", false)
	e.pull(t, apps, 3, "merged", false)
	e.pull(t, apps, 4, "closed", true)
	_, old := e.Repo(t, "coderpunch/old")
	e.Exec(t, `UPDATE plumbline.repo SET status = 'activated' WHERE id = $1`, old)
	finished(old, 3*time.Hour)
	_, oom := e.Repo(t, "coderpunch/oom")
	e.Exec(t, `UPDATE plumbline.repo SET status = 'kernel-out-of-memory' WHERE id = $1`, oom)
	finished(oom, 3*time.Hour) // CAPPED weekly: not stale
	_, gone := e.Repo(t, "coderpunch/gone")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now(), status = 'activated' WHERE id = $1`, gone)
	finished(gone, 48*time.Hour)
	_, off := e.Repo(t, "coderpunch/off")
	e.Exec(t, `UPDATE plumbline.repo SET enabled = false, disabled_reason = 'rule', status = 'activated' WHERE id = $1`, off)
	finished(off, 48*time.Hour)
	susp, frozen := e.Repo(t, "frozen/repo")
	e.Exec(t, `UPDATE plumbline.org SET suspended = true WHERE id = $1`, susp)
	e.Exec(t, `UPDATE plumbline.repo SET status = 'activated' WHERE id = $1`, frozen)
	finished(frozen, 48*time.Hour)
	e.Repo(t, "coderpunch/never")

	path := func(repo string) string { return "/plumbline/v1/repos/" + repo + "/-/post-run" }
	for mode, h := range e.handlers() {
		a := want200[postRunT](t, get(h, path("coderpunch/apps")))
		if a.Status != "activated" || a.Result != "done" || a.IsStale || a.PRStats == nil ||
			*a.PRStats != (PostRunPullRequestSummary{Merged: 2, Open: 1, Closed: 1, Total: 4}) {
			t.Fatalf("%s apps %+v", mode, a)
		}
		o := want200[postRunT](t, get(h, path("coderpunch/old")))
		if !o.IsStale || o.Result != "" || o.PRStats == nil || *o.PRStats != (PostRunPullRequestSummary{}) {
			t.Fatalf("%s old %+v", mode, o)
		}
		if r := want200[postRunT](t, get(h, path("coderpunch/oom"))); r.IsStale || r.Status != "resource-limit" {
			t.Fatalf("%s oom %+v", mode, r)
		}
		// Rule 1: no scheduler selects the repository.
		for _, repo := range []string{"coderpunch/gone", "coderpunch/off", "frozen/repo"} {
			if r := want200[postRunT](t, get(h, path(repo))); r.IsStale {
				t.Fatalf("%s %s is stale", mode, repo)
			}
		}
		b := wantError(t, get(h, path("coderpunch/never")), 404, "job-not-found")
		if b.Message != "the repository has no finished job" || b.Reason != "Not Found" {
			t.Fatalf("%s never: %+v (the extension API is strict)", mode, b)
		}
		wantError(t, get(h, path("coderpunch/none")), 404, "repo-not-installed")
		one := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "none"}), nil)
		wantError(t, get(one, path("coderpunch/none")), 403, "")
		wantError(t, get(one, path("coderpunch/apps")), 403, "")
		reader := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "apps"}), nil)
		want200[postRunT](t, get(reader, path("coderpunch/apps")))
		rbac := e.as(mode, ghUser(), rbacFake(func(req auth.Requirement) bool { return req.Repo == "apps" }))
		want200[postRunT](t, get(rbac, path("coderpunch/apps")))
		noRBAC := func(c *config.Config) { c.RBAC.Enabled = false }
		wantError(t, get(e.as(mode, ghUser(), rbacFake(func(auth.Requirement) bool { return true }), noRBAC),
			path("coderpunch/apps")), 403, "")
	}
	// Rule 2: the rule value replaces the global value (Spec 4.4.7).
	quiet := func(c *config.Config) {
		c.RepositoryRules = []config.RepositoryRule{{Name: "quiet", Match: []string{"coderpunch/old"},
			Schedule: &config.RuleSchedule{Hot: "off", All: "off"}}}
	}
	if r := want200[postRunT](t, get(e.as("strict", nil, nil, quiet), path("coderpunch/old"))); r.IsStale {
		t.Fatalf("rule off: %+v", r)
	}
	slow := func(c *config.Config) { c.Schedulers.Hot = "0 */4 * * *" }
	if r := want200[postRunT](t, get(e.as("strict", nil, nil, slow), path("coderpunch/old"))); r.IsStale {
		t.Fatalf("HOT every 4 h: %+v", r)
	}
	w := get(e.as("strict", ghUser(), rbacDown), path("coderpunch/apps"))
	wantError(t, w, 503, "rbac-unavailable")
}
