package ui

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

func rt(t time.Time) *restapi.Time { v := restapi.Time(t); return &v }

var t0 = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

// Spec 8.6 Organizations row and rules (M4 Q-3, Q-62, Q-64, Q-69): the
// screen shows the name with the link to the platform and the avatar, the
// install date in a <time> element, the state, and the status counts or a
// dash without org:read or org:write; the state filter is a GET query
// (installed by default), the page has ui.pageSize rows and the Next/First
// links keep the filter.
func TestOrgsScreen(t *testing.T) {
	svc := &screenServices{orgs: restapi.Page[restapi.UIOrg]{
		Items: []restapi.UIOrg{
			{OrgMeta: restapi.OrgMeta{Name: "acme", QueueName: "main", InstalledAt: rt(t0)},
				Statuses: &restapi.RenovateRepositoryStatuses{Activated: 3, Failed: 1, Total: 4}},
			{OrgMeta: restapi.OrgMeta{Name: "beta", Suspended: true}},
		},
		Next: "c2",
	}}
	h, _ := screenUI(t, uiPrincipal(auth.RoleViewer), svc, func(c *config.Config) { c.UI.PageSize = 7 }, true)
	w := get(h, "/ui/?state=suspended&cursor=c1")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if q := svc.lastQuery.(restapi.OrgListQuery); q != (restapi.OrgListQuery{State: "suspended", Cursor: "c1", Limit: 7}) {
		t.Errorf("query %+v", q)
	}
	checkBody(t, "orgs", w.Body.String(), []string{
		`href="/ui/orgs/acme" data-testid="org-link">acme<`, `src="https://github.com/acme.png"`,
		`href="https://github.com/acme"`, `<time datetime="2026-12-01T09:30:00Z">`, "activated 3", "failed 1", "total 4",
		`<span class="badge">suspended</span>`, `<td data-testid="org-counts">—</td>`,
		`href="/ui/?cursor=c2&amp;state=suspended" data-testid="page-next"`, `href="/ui/?state=suspended" data-testid="page-first"`,
		`href="/ui/" data-testid="org-state-installed"`, `data-testid="org-state-suspended" aria-current="true"`,
	}, []string{"onboarded 0"})

	// ui.enableAlternativeAvatars: initials, no image (EE-192).
	h, _ = screenUI(t, uiPrincipal(auth.RoleViewer), svc, func(c *config.Config) { c.UI.EnableAlternativeAvatars = true }, true)
	checkBody(t, "initials", get(h, "/ui/").Body.String(), []string{`data-testid="initials">AC<`}, []string{".png"})
}

// Spec 8.6 Repositories row (EE-184, EE-191): the repositories with the
// status, the queue, the last job and the platform link; the filters status
// and name are GET query parameters that the links and the form keep; the
// Organization report and LibYears links show only with org:write (a
// hidden link is not the control: TestHiddenScreens).
func TestReposScreen(t *testing.T) {
	outcome := "ok"
	svc := &screenServices{repos: restapi.Page[restapi.UIRepo]{Items: []restapi.UIRepo{
		{RepositoryInfo: restapi.RepositoryInfo{Name: "web", FullName: "acme/web", QueueName: "main", Status: "activated", InstalledAt: rt(t0)},
			LastJob: &restapi.JobReport{JobID: "0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b", Status: "success", AddedAt: restapi.Time(t0), CompletedAt: rt(t0.Add(time.Minute)), PlumblineOutcome: &outcome}},
		{RepositoryInfo: restapi.RepositoryInfo{Name: "old", FullName: "acme/old", Status: "unknown", RemovedAt: rt(t0)}},
	}}}
	for _, tc := range []struct {
		name   string
		p      *auth.Principal
		want   []string
		absent []string
	}{
		{"viewer", uiPrincipal(auth.RoleViewer), []string{
			`href="/ui/repos/acme/web/-/jobs" data-testid="repo-link">web<`,
			`href="/ui/repos/acme/web/-/jobs/0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b" data-testid="last-job">success<`,
			`<time datetime="2026-12-01T09:31:00Z">`, `href="https://github.com/acme/web"`, `<span class="badge">removed</span>`,
			`name="q" value="x y"`, `<input type="hidden" name="status" value="failed">`, `method="get" action="/ui/orgs/acme"`,
			`href="/ui/orgs/acme?q=x&#43;y" data-testid="repo-status-all"`, `data-testid="repo-status-failed" aria-current="true"`,
		}, []string{"org-report-link", "org-libyears-link", "org-packages-link"}},
		// Spec 8.6 (M5 Q-37): org:write users reach the Packages screen of
		// the organization from the Repositories screen.
		{"operator", uiPrincipal(auth.RoleOperator), []string{
			`href="/ui/orgs/acme/-/report" data-testid="org-report-link"`, `href="/ui/orgs/acme/-/libyears" data-testid="org-libyears-link"`,
			`href="/ui/orgs/acme/-/packages" data-testid="org-packages-link"`,
		}, nil},
	} {
		h, _ := screenUI(t, tc.p, svc, nil, true)
		w := get(h, "/ui/orgs/acme?status=failed&q=x+y")
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", tc.name, w.Code)
		}
		if q := svc.lastQuery.(restapi.RepoListQuery); q != (restapi.RepoListQuery{Status: "failed", Q: "x y", Limit: defaultPageSize}) {
			t.Errorf("%s: query %+v", tc.name, q)
		}
		checkBody(t, tc.name, w.Body.String(), tc.want, tc.absent)
	}
}

// EE-191 and Spec 8.6 "Screens" ("The server checks each grant. A hidden
// button is not the control"; M4 plan Section 4 G6: hidden link + direct
// URL 403): a viewer who opens the Organization report, the organization
// LibYears or an admin screen by its URL gets the 403 page, and the screen
// does not read its data; a principal without a role gets 303 to the
// Account page on /ui/ and 403 elsewhere (Spec 8.6 rules).
func TestHiddenScreens(t *testing.T) {
	for _, tc := range []struct {
		p    *auth.Principal
		path string
		code int
	}{
		{uiPrincipal(auth.RoleViewer), "/ui/orgs/acme/-/report", http.StatusForbidden},
		{uiPrincipal(auth.RoleViewer), "/ui/orgs/acme/-/libyears", http.StatusForbidden},
		{uiPrincipal(auth.RoleViewer), "/ui/admin/queues", http.StatusForbidden},
		{uiPrincipal(auth.RoleOperator), "/ui/admin/audit", http.StatusForbidden},
		{uiPrincipal(auth.RoleOperator), "/ui/admin/api-keys", http.StatusForbidden},
		{uiPrincipal(auth.RoleOperator), "/ui/admin/limits", http.StatusForbidden},
		{uiPrincipal(auth.RoleOperator), "/ui/admin/sessions", http.StatusForbidden},
		{scoped(false, auth.Grant{Scope: auth.ScopeRepoRead, Org: "acme", Repo: "web"}), "/ui/repos/acme/api/-/jobs", http.StatusForbidden},
		{scoped(false, auth.Grant{Scope: auth.ScopeRepoRead, Org: "acme", Repo: "web"}), "/ui/repos/acme/web/-/dashboard", http.StatusOK},
		{uiPrincipal(""), "/ui/", http.StatusSeeOther},
		{uiPrincipal(""), "/ui/orgs/acme", http.StatusForbidden},
		{uiPrincipal(""), "/ui/repos/acme/web/-/pulls", http.StatusForbidden},
	} {
		svc := &screenServices{dash: &restapi.RenovateDashboard{}}
		h, _ := screenUI(t, tc.p, svc, nil, false)
		w := get(h, tc.path)
		if w.Code != tc.code {
			t.Errorf("%s %v: %d, want %d", tc.path, tc.p.Grants, w.Code, tc.code)
		}
		if tc.code != http.StatusOK && len(svc.calls) > 0 {
			t.Errorf("%s: the screen read %v", tc.path, svc.calls)
		}
	}
}

// Spec 8.6 Organization report row (EE-144, EE-151) and LibYears row
// (EE-138, EE-141): the counts of getOrgStats; the LibYears total, the
// managers (highest first) and the dependency counts.
func TestReportAndLibYears(t *testing.T) {
	svc := &screenServices{
		report: &restapi.OrgReport{OrgMeta: restapi.OrgMeta{Name: "acme"},
			Repositories:     restapi.OrgInstallationStatusCounts{Installed: 5, Uninstalled: 2, Total: 7},
			RenovateStatuses: restapi.RenovateRepositoryStatuses{Onboarding: 2, Timeout: 3, Total: 5},
			PullRequests:     restapi.PullRequestSummary{Merged: 9, Open: 4, Ignored: 1, Total: 14}},
		libyears: &restapi.LibYearsWithStatus{
			LibYears:         restapi.LibYears{Total: 12.345, Managers: map[string]float64{"npm": 2.5, "gomod": 9.845}},
			DependencyStatus: restapi.DependencyStatus{Outdated: 6, Total: 40}},
	}
	h, _ := screenUI(t, uiPrincipal(auth.RoleOperator), svc, nil, true)
	checkBody(t, "report", get(h, "/ui/orgs/acme/-/report").Body.String(), []string{
		`data-testid="repos-installed">5<`, `data-testid="repos-total">7<`, `data-testid="pulls-merged">9<`,
		`data-testid="status-onboarding">2<`, `data-testid="status-timeout">3<`, `data-testid="status-total">5<`,
	}, nil)
	for path, want := range map[string][]string{
		"/ui/orgs/acme/-/libyears":      {"LibYears: <a href=\"/ui/orgs/acme\">acme</a>"},
		"/ui/repos/acme/web/-/libyears": {`data-testid="repo-tab-libyears" aria-current="page"`},
	} {
		body := get(h, path).Body.String()
		checkBody(t, path, body, append(want, `data-testid="libyears-total">12.35<`, "6 of 40"), nil)
		if i, j := strings.Index(body, "gomod"), strings.Index(body, "npm"); i < 0 || j < i {
			t.Errorf("%s: managers not highest first", path)
		}
	}
	if !slices.Equal(svc.calls, []string{"OrgReport acme", "OrgLibYears acme", "RepoLibYears acme/web"}) &&
		!slices.Equal(svc.calls, []string{"OrgReport acme", "RepoLibYears acme/web", "OrgLibYears acme"}) {
		t.Errorf("calls %v", svc.calls)
	}
}

// Spec 8.6 Pull requests row (EE-145, EE-153) and M4 Q-62: the pull
// requests with the platform link, the state filter, ui.pageSize and the
// cursor.
func TestPullsScreen(t *testing.T) {
	svc := &screenServices{pulls: restapi.Page[restapi.PullRequestStats]{Items: []restapi.PullRequestStats{
		{PRNumber: 42, PRTitle: "Update <b>x</b>", BranchName: "renovate/x", State: "open", Link: "https://github.com/acme/web/pull/42",
			PRCreatedAt: rt(t0), UpdatedInDB: restapi.Time(t0)},
		{PRNumber: 41, PRTitle: "y", Link: "javascript:alert(1)"},
	}, Next: "n2"}}
	h, _ := screenUI(t, uiPrincipal(auth.RoleViewer), svc, nil, true)
	w := get(h, "/ui/repos/acme/web/-/pulls?state=open")
	checkBody(t, "pulls", w.Body.String(), []string{
		`<a href="https://github.com/acme/web/pull/42" rel="noreferrer">#42</a>`, "Update &lt;b&gt;x&lt;/b&gt;",
		`data-testid="pull-state-open" aria-current="true"`, `href="/ui/repos/acme/web/-/pulls?cursor=n2&amp;state=open"`,
		`href="#ZgotmplZ"`,
	}, []string{"javascript:"})
	if q := svc.lastQuery.(restapi.PullQuery); q != (restapi.PullQuery{State: "open", Limit: defaultPageSize}) {
		t.Errorf("query %+v", q)
	}
}

// Spec 8.6 Jobs row (EE-185, EE-186) and "Dependency Dashboard action":
// the jobs with the link to the job page; the Run job form shows only with
// ui.enableRunJob and repo:write or org:write, and it is a POST form with
// the CSRF token; the result value comes from a fixed list.
func TestJobsScreen(t *testing.T) {
	svc := &screenServices{jobs: restapi.Page[restapi.JobReport]{Items: []restapi.JobReport{
		{JobID: "0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b", Status: "running", Reason: "web-ui", AddedAt: restapi.Time(t0)},
	}}}
	writer := scoped(false, auth.Grant{Scope: auth.ScopeRepoWrite, Org: "acme", Repo: "web"})
	for _, tc := range []struct {
		name   string
		p      *auth.Principal
		runJob bool
		form   bool
	}{
		{"viewer", uiPrincipal(auth.RoleViewer), true, false},
		{"repo writer", writer, true, true},
		{"operator", uiPrincipal(auth.RoleOperator), true, true},
		{"operator, Run job off", uiPrincipal(auth.RoleOperator), false, false},
	} {
		h, _ := screenUI(t, tc.p, svc, func(c *config.Config) { c.UI.EnableRunJob = tc.runJob }, false)
		body := get(h, "/ui/repos/acme/web/-/jobs?result=inserted").Body.String()
		checkBody(t, tc.name, body, []string{
			`href="/ui/repos/acme/web/-/jobs/0193c5a4-7b6e-7c3d-9a0f-2b1d4e5f6a7b" data-testid="job-link"`,
			`data-testid="flash">The job is queued (inserted).<`, "web-ui",
		}, nil)
		if got := strings.Contains(body, `action="/ui/repos/acme/web/-/jobs/run" data-testid="run-job-form"`); got != tc.form {
			t.Errorf("%s: Run job form %v, want %v", tc.name, got, tc.form)
		}
	}
}

// Spec 8.6 and Spec 7.2: the errors of the service layer give their pages:
// 403, 404, 503 rbac-unavailable with Retry-After; any other error the 500
// page without its text (Spec 8.7 "Errors").
func TestScreenErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{
		{auth.ErrForbidden, http.StatusForbidden},
		{&auth.UnavailableError{}, http.StatusServiceUnavailable},
		{errors.New("pq: relation does not exist"), http.StatusInternalServerError},
	} {
		svc := &screenServices{err: tc.err}
		h, _ := screenUI(t, uiPrincipal(auth.RoleViewer), svc, nil, false)
		w := get(h, "/ui/repos/acme/web/-/jobs")
		if w.Code != tc.code {
			t.Errorf("%v: %d, want %d", tc.err, w.Code, tc.code)
		}
		if strings.Contains(w.Body.String(), "relation") {
			t.Errorf("%v: the page shows the error text", tc.err)
		}
	}
}
