package restapi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/apikey"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Test helpers and tests of the service layer of the Web UI (M4 G4, UI-01,
// UI-02; M3 critic addition C-11: each group has its own helpers).

// svcEnv is a Service on the database of e with cfg (nil: testConfig
// strict) and its options (for the metrics).
func svcEnv(t *testing.T, e *env, cfg *config.Config) (*Service, Options) {
	t.Helper()
	if cfg == nil {
		cfg = testConfig("strict")
	}
	o := testOptions(e.API, cfg)
	o.Keys = &apikey.Store{Pool: e.API, Now: func() time.Time { return g5Now }}
	return NewHandler(o).Service(), o
}

// uiUser is the principal of a UI session in the sign-in mode kind (the
// actor_kind of Spec 8.3) with grants.
func uiUser(kind string, system bool, grants ...auth.Grant) *auth.Principal {
	return &auth.Principal{Kind: auth.KindUISession, Subject: kind + ":alice", ActorKind: kind, System: system,
		Grants: grants}
}

// uiRole is the principal of a UI session with the grants of a UI role
// (Spec 8.4 "UI roles").
func uiRole(role string) *auth.Principal {
	system, grants := auth.RoleGrants(role)
	return uiUser(auth.ActorKindOIDC, system, grants...)
}

// counterValue is the value of one counter.
func counterValue(t *testing.T, m prometheus.Metric) float64 {
	t.Helper()
	var d dto.Metric
	if err := m.Write(&d); err != nil {
		t.Fatal(err)
	}
	return d.GetCounter().GetValue()
}

// counterSum is the sum of every series of cv.
func counterSum(t *testing.T, cv *prometheus.CounterVec) float64 {
	t.Helper()
	ch := make(chan prometheus.Metric, 256)
	cv.Collect(ch)
	close(ch)
	var sum float64
	for m := range ch {
		sum += counterValue(t, m)
	}
	return sum
}

// TestServiceOrgsForUI: Spec 8.4 "List filters" (U-34): the Organizations
// screen lists the organizations where the caller has any scope (org:read
// or org:write on it, or repo:read on one of its repositories); the status
// counts only with org:read or org:write; a principal without any grant
// gets 403. Spec 8.6: state installed by default, a filter for the other
// states. M4 Q-1: a Service call counts nothing in
// plumbline_auth_requests_total (G1's UI middleware counts the request).
func TestServiceOrgsForUI(t *testing.T) {
	e := newEnv(t)
	s, o := svcEnv(t, e, nil)
	ctx := context.Background()
	alpha := e.org(t, "alpha")
	e.org(t, "beta")
	e.org(t, "gamma")
	delta := e.org(t, "delta")
	e.Repo(t, "beta/app")
	e.Repo(t, "gamma/app")
	e.Exec(t, `UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, delta)
	e.aggregate(t, alpha, `{}`, `{"onboarded": 3, "disabled": 1}`, `{}`, `{}`, time.Now())

	p := uiUser(auth.ActorKindOIDC, false,
		auth.Grant{Scope: auth.ScopeOrgRead, Org: "alpha"},
		auth.Grant{Scope: auth.ScopeRepoRead, Org: "beta", Repo: "app"},
		auth.Grant{Scope: auth.ScopeOrgRead, Org: "delta"})
	page, err := s.OrgsForUI(ctx, p, OrgListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Next != "" || page.Items[0].Name != "alpha" || page.Items[1].Name != "beta" {
		t.Fatalf("orgs %+v", page)
	}
	if st := page.Items[0].Statuses; st == nil || st.Onboarded != 3 || st.Disabled != 1 {
		t.Fatalf("alpha statuses %+v", st)
	}
	if page.Items[1].Statuses != nil {
		t.Fatalf("beta has status counts without org:read: %+v", page.Items[1].Statuses)
	}
	// The state filter; an organization without an aggregate row has 0.
	page, err = s.OrgsForUI(ctx, p, OrgListQuery{State: "uninstalled"})
	if err != nil || len(page.Items) != 1 || page.Items[0].Name != "delta" || page.Items[0].Statuses == nil ||
		*page.Items[0].Statuses != (RenovateRepositoryStatuses{}) {
		t.Fatalf("uninstalled: %+v %v", page, err)
	}
	_, err = s.OrgsForUI(ctx, p, OrgListQuery{State: "removed"})
	wantAPIError(t, err, apierr.CodeInvalidParameter)
	// org:write also shows the counts (Spec 8.4).
	page, err = s.OrgsForUI(ctx, uiRole(auth.RoleOperator), OrgListQuery{})
	if err != nil || len(page.Items) != 3 || slices.ContainsFunc(page.Items, func(o UIOrg) bool { return o.Statuses == nil }) {
		t.Fatalf("operator: %+v %v", page, err)
	}
	// U-34: no grant and no system: 403; no principal: 401.
	if _, err := s.OrgsForUI(ctx, uiUser(auth.ActorKindOIDC, false), OrgListQuery{}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("no grant: %v", err)
	}
	if _, err := s.OrgsForUI(ctx, nil, OrgListQuery{}); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("no principal: %v", err)
	}
	if n := counterSum(t, o.Metrics.API.AuthRequests); n != 0 {
		t.Fatalf("plumbline_auth_requests_total counted %v Service calls", n)
	}
}

// TestServiceOrgsFilterBeforeCut: Spec 8.4 "List filters": the filter runs
// before the page cut, so each page but the last is full and the cursor
// continues after the last visible row (Spec 7.2 keyset).
func TestServiceOrgsFilterBeforeCut(t *testing.T) {
	e := newEnv(t)
	s, _ := svcEnv(t, e, nil)
	ctx := context.Background()
	var grants []auth.Grant
	var want []string
	for i := range 11 {
		name := "org" + strconv.Itoa(10+i)
		e.org(t, name)
		if i%2 == 0 {
			grants = append(grants, auth.Grant{Scope: auth.ScopeOrgRead, Org: name})
			want = append(want, name)
		}
	}
	p := uiUser(auth.ActorKindGateway, false, grants...)
	var got []string
	var sizes []int
	q := OrgListQuery{Limit: 2}
	for range 10 {
		page, err := s.OrgsForUI(ctx, p, q)
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, len(page.Items))
		for _, o := range page.Items {
			got = append(got, o.Name)
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	if !slices.Equal(got, want) || !slices.Equal(sizes, []int{2, 2, 2}) {
		t.Fatalf("pages %v of %v, want %v", sizes, got, want)
	}
	// Spec 7.2: a cursor of another state is invalid-cursor.
	_, err := s.OrgsForUI(ctx, p, OrgListQuery{State: "all", Cursor: q.Cursor})
	wantAPIError(t, err, apierr.CodeInvalidCursor)
}

// TestServiceReposAndPulls: Spec 8.4 "List filters" (repositories where the
// caller has repo:read), Spec 8.6 (the last job of each repository, the
// name filter, the pages of the pull request list) and the 404 rule of
// Spec 8.4: an unknown name is 404 only for a caller with a scope on every
// name, else 403 (a one-name grant).
func TestServiceReposAndPulls(t *testing.T) {
	e := newEnv(t)
	s, _ := svcEnv(t, e, nil)
	ctx := context.Background()
	e.org(t, "alpha")
	_, app := e.Repo(t, "alpha/app")
	e.Repo(t, "alpha/lib")
	e.Repo(t, "alpha/secret")
	at := time.Now().Add(-time.Hour)
	old := e.history(t, histJob{RepoID: app, Added: at.Add(-time.Hour), Completed: at.Add(-50 * time.Minute), Termination: "success"})
	last := e.history(t, histJob{RepoID: app, Added: at, Completed: at.Add(time.Minute), Termination: "success"})

	viewer := uiRole(auth.RoleViewer)
	page, err := s.OrgRepos(ctx, viewer, "alpha", RepoListQuery{})
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("viewer repos %+v %v", page, err)
	}
	if j := page.Items[0].LastJob; page.Items[0].FullName != "alpha/app" || j == nil || j.JobID != last.String() || j.JobID == old.String() {
		t.Fatalf("last job of alpha/app %+v", page.Items[0])
	}
	if page.Items[1].LastJob != nil {
		t.Fatalf("alpha/lib has a job %+v", page.Items[1].LastJob)
	}
	page, err = s.OrgRepos(ctx, viewer, "alpha", RepoListQuery{Q: "LI"})
	if err != nil || len(page.Items) != 1 || page.Items[0].FullName != "alpha/lib" {
		t.Fatalf("q=LI: %+v %v", page, err)
	}
	_, err = s.OrgRepos(ctx, viewer, "alpha", RepoListQuery{Status: "bogus"})
	wantAPIError(t, err, apierr.CodeInvalidParameter)
	_, err = s.OrgRepos(ctx, viewer, "a//b", RepoListQuery{})
	wantAPIError(t, err, apierr.CodeInvalidOrgRepo)

	// Spec 8.4: repo:read on one repository lists only that one.
	one := uiUser(auth.ActorKindOIDC, false, auth.Grant{Scope: auth.ScopeRepoRead, Org: "alpha", Repo: "app"})
	page, err = s.OrgRepos(ctx, one, "alpha", RepoListQuery{Limit: 1})
	if err != nil || len(page.Items) != 1 || page.Items[0].FullName != "alpha/app" || page.Next != "" {
		t.Fatalf("one grant: %+v %v", page, err)
	}
	// An unknown organization: an empty list for a scope on every name,
	// 403 for a one-name grant.
	if page, err := s.OrgRepos(ctx, viewer, "nosuch", RepoListQuery{}); err != nil || len(page.Items) != 0 {
		t.Fatalf("unknown org, viewer: %+v %v", page, err)
	}
	if _, err := s.OrgRepos(ctx, one, "nosuch", RepoListQuery{}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("unknown org, one-name grant: %v", err)
	}
	// Spec 8.4 "UI lists" (M4 Q-3, M4 round 1 M4R1-UI-02): the
	// Organizations screen lists an organization for any scope on it, so
	// org:read without repo:read on any of its repositories opens the
	// Repositories screen with an empty list, not 403. The repositories
	// stay filtered by repo:read. A caller without a scope on the
	// organization still gets 403.
	member := uiUser(auth.ActorKindGitHub, false, auth.Grant{Scope: auth.ScopeOrgRead, Org: "alpha"})
	orgs, err := s.OrgsForUI(ctx, member, OrgListQuery{})
	if err != nil || len(orgs.Items) != 1 || orgs.Items[0].Name != "alpha" {
		t.Fatalf("org:read member orgs %+v %v", orgs, err)
	}
	for _, q := range []RepoListQuery{{}, {Q: "app"}, {Status: "failed"}} {
		page, err := s.OrgRepos(ctx, member, "alpha", q)
		if err != nil || len(page.Items) != 0 || page.Next != "" {
			t.Fatalf("org:read member repos %+v: %+v %v", q, page, err)
		}
	}
	if _, err := s.OrgRepos(ctx, member, "ALPHA", RepoListQuery{}); err != nil {
		t.Fatalf("org:read member, other case: %v", err)
	}
	stranger := uiUser(auth.ActorKindGitHub, false, auth.Grant{Scope: auth.ScopeOrgRead, Org: "beta"})
	if _, err := s.OrgRepos(ctx, stranger, "alpha", RepoListQuery{}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("org:read on another organization: %v", err)
	}

	// Pull requests: number DESC, pages of 2 with the cursor of the UI.
	for n := 1; n <= 5; n++ {
		state := "open"
		if n%2 == 0 {
			state = "merged"
		}
		e.pull(t, app, n, state, false)
	}
	var numbers []int64
	q := PullQuery{Limit: 2}
	for range 10 {
		pp, err := s.PullRequests(ctx, viewer, "alpha/app", q)
		if err != nil {
			t.Fatal(err)
		}
		for _, pr := range pp.Items {
			numbers = append(numbers, pr.PRNumber)
		}
		if pp.Next == "" {
			break
		}
		q.Cursor = pp.Next
	}
	if !slices.Equal(numbers, []int64{5, 4, 3, 2, 1}) {
		t.Fatalf("pull pages %v", numbers)
	}
	pp, err := s.PullRequests(ctx, viewer, "alpha/app", PullQuery{State: "merged"})
	if err != nil || len(pp.Items) != 2 || pp.Items[0].PRNumber != 4 {
		t.Fatalf("merged %+v %v", pp, err)
	}
	_, err = s.PullRequests(ctx, viewer, "alpha/app", PullQuery{State: "merged", Cursor: q.Cursor})
	wantAPIError(t, err, apierr.CodeInvalidCursor)
	_, err = s.PullRequests(ctx, viewer, "alpha/ghost", PullQuery{})
	wantAPIError(t, err, apierr.CodeRepoNotInstalled)
	ghost := uiUser(auth.ActorKindOIDC, false, auth.Grant{Scope: auth.ScopeRepoRead, Org: "alpha", Repo: "ghost"})
	if _, err := s.PullRequests(ctx, ghost, "alpha/ghost", PullQuery{}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("unknown repo, one-name grant: %v", err)
	}
	if _, err := s.PullRequests(ctx, one, "alpha/lib", PullQuery{}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("no grant on the repository: %v", err)
	}

	// The job reads: a job of another repository is job-not-found (EE-132).
	jobs, err := s.RepoJobs(ctx, viewer, "alpha/app", "", 1)
	if err != nil || len(jobs.Items) != 1 || jobs.Items[0].JobID != last.String() || jobs.Next == "" {
		t.Fatalf("repo jobs %+v %v", jobs, err)
	}
	if d, err := s.JobDetailForRepo(ctx, viewer, "alpha/app", last); err != nil || d.JobID != last.String() {
		t.Fatalf("job detail %+v %v", d, err)
	}
	_, err = s.JobDetailForRepo(ctx, viewer, "alpha/lib", last)
	wantAPIError(t, err, apierr.CodeJobNotFound)
	_, err = s.OpenJobLog(ctx, viewer, "alpha/lib", last)
	wantAPIError(t, err, apierr.CodeJobNotFound)
	_, err = s.OpenJobLog(ctx, viewer, "alpha/app", last)
	wantAPIError(t, err, apierr.CodeLogNotFound)
}

// TestServiceEnqueueAndCancel: Spec 8.6 and FR-UI-008 (the Run job action
// enqueues with the reason web-ui), Spec 4.6 (web-ui has the priority 130),
// Spec 10.4.2 (plumbline_jobs_enqueued_total carries the reason), Spec 3.3.2
// (requested_by is the audit name of the caller), Spec 8.3 (a scoped
// action writes no audit row) and EE-132 (a job of another repository is
// job-not-found).
func TestServiceEnqueueAndCancel(t *testing.T) {
	e := newEnv(t)
	s, o := svcEnv(t, e, nil)
	ctx := context.Background()
	e.org(t, "alpha")
	_, app := e.Repo(t, "alpha/app")
	e.Repo(t, "alpha/lib")
	p := uiRole(auth.RoleOperator)

	res, err := s.Enqueue(ctx, p, "alpha/app", []string{"renovate/x"}, model.ReasonWebUI)
	if err != nil || res.Change != "inserted" || res.JobID == uuid.Nil {
		t.Fatalf("enqueue %+v %v", res, err)
	}
	var (
		prio      int
		reason    string
		by        string
		branches  []string
		repoOfJob int64
	)
	if err := e.Admin.QueryRow(ctx, `SELECT priority, reason, requested_by, checked_branches, repo_id FROM plumbline.job WHERE id = $1`,
		res.JobID).Scan(&prio, &reason, &by, &branches, &repoOfJob); err != nil {
		t.Fatal(err)
	}
	if prio != 130 || reason != "web-ui" || by != p.Subject || repoOfJob != app || !slices.Equal(branches, []string{"renovate/x"}) {
		t.Fatalf("job row %d %s %s %v %d", prio, reason, by, branches, repoOfJob)
	}
	if n := counterValue(t, o.Metrics.Common.JobsEnqueued.WithLabelValues("web-ui", "inserted")); n != 1 {
		t.Fatalf("jobs_enqueued{web-ui,inserted} = %v", n)
	}
	if n := counterValue(t, o.Metrics.Common.JobsEnqueued.WithLabelValues("api-request", "inserted")); n != 0 {
		t.Fatalf("jobs_enqueued{api-request,inserted} = %v", n)
	}
	// The same job again: unchanged.
	if res2, err := s.Enqueue(ctx, p, "ALPHA/app", nil, model.ReasonWebUI); err != nil || res2.Change != "unchanged" || res2.JobID != res.JobID {
		t.Fatalf("again %+v %v", res2, err)
	}
	// Spec 7.3.2: the bounds of checkedBranches.
	_, err = s.Enqueue(ctx, p, "alpha/app", []string{""}, model.ReasonWebUI)
	wantAPIError(t, err, apierr.CodeInvalidBody)
	_, err = s.Enqueue(ctx, p, "alpha/ghost", nil, model.ReasonWebUI)
	wantAPIError(t, err, apierr.CodeRepoNotInstalled)
	// Design choice: only web-ui and api-request.
	if _, err := s.Enqueue(ctx, p, "alpha/app", nil, model.ReasonHourly); err == nil {
		t.Fatal("reason hourly passed")
	}
	if _, err := s.Enqueue(ctx, uiRole(auth.RoleViewer), "alpha/app", nil, model.ReasonWebUI); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("viewer enqueue: %v", err)
	}

	// Cancel: a job of another repository is job-not-found; the job of
	// the repository is cancelled.
	_, err = s.CancelJob(ctx, p, "alpha/lib", res.JobID)
	wantAPIError(t, err, apierr.CodeJobNotFound)
	if _, err := s.CancelJob(ctx, uiRole(auth.RoleViewer), "alpha/app", res.JobID); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("viewer cancel: %v", err)
	}
	c, err := s.CancelJob(ctx, p, "alpha/app", res.JobID)
	if err != nil || c.JobID != res.JobID || c.State != CancelStateCancelled {
		t.Fatalf("cancel %+v %v", c, err)
	}

	// Spec 8.3: the scoped actions write no audit row, also when refused.
	if rows := g5Audits(t, e, ""); len(rows) != 0 {
		t.Fatalf("audit rows of scoped actions: %+v", rows)
	}
}

// TestServiceSystemAudit: Spec 8.3: the System actions of the UI write the
// audit rows of the REST operation, with the subject of the session as the
// actor and the sign-in mode as actor_kind (oidc, gateway, github); a
// refused action writes a denied row. Spec 7.3.3: a queue of the
// configuration file is declared-in-config.
func TestServiceSystemAudit(t *testing.T) {
	e := newEnv(t)
	cfg := declaredConfig("strict")
	cfg.Depot.HTTP.Enabled = false
	s, _ := svcEnv(t, e, cfg)
	ctx := context.Background()
	e.org(t, "alpha")
	e.queue(t, declQueue, "", false, true)

	for _, kind := range []string{auth.ActorKindOIDC, auth.ActorKindGateway, auth.ActorKindGitHub} {
		p := uiUser(kind, true)
		q, err := s.CreateQueue(ctx, p, QueueInput{Name: "q-" + kind, Description: "UI"})
		if err != nil || q.Name != "q-"+kind || q.Description != "UI" {
			t.Fatalf("%s: create %+v %v", kind, q, err)
		}
		a := e.lastAudit(t, "queue.create")
		if a.Result != "ok" || a.Actor != p.Subject || a.ActorKind != kind || a.target() != "queue:q-"+kind {
			t.Fatalf("%s: audit row %+v target %s", kind, a, a.target())
		}
	}
	gw := uiUser(auth.ActorKindGateway, true, auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any})
	// A new queue is locked (Spec 7.3.3); the delete needs locked false.
	if q, err := s.UpdateQueue(ctx, gw, "q-github", QueueUpdate{Locked: new(false), Description: new("x")}); err != nil ||
		q.Locked || q.Description != "x" {
		t.Fatalf("update %+v %v", q, err)
	}
	if a := e.lastAudit(t, "queue.update"); a.Result != "ok" || a.ActorKind != auth.ActorKindGateway {
		t.Fatalf("update row %+v", a)
	}
	if err := s.AssignOrg(ctx, gw, "alpha", "q-gateway"); err != nil {
		t.Fatal(err)
	}
	if a := e.lastAudit(t, "assignment.set"); a.Result != "ok" || a.target() != "org:alpha" || a.Details["queue"] != "q-gateway" {
		t.Fatalf("assign row %+v", a)
	}
	if err := s.ClearOrg(ctx, gw, "alpha"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteQueue(ctx, gw, "q-github"); err != nil {
		t.Fatal(err)
	}
	if a := e.lastAudit(t, "queue.delete"); a.Result != "ok" || a.target() != "queue:q-github" {
		t.Fatalf("delete row %+v", a)
	}

	// Spec 7.3.3: a declared queue is refused (409 declared-in-config),
	// with a failed row that has the code.
	_, err := s.UpdateQueue(ctx, gw, declQueue, QueueUpdate{Locked: new(false)})
	wantAPIError(t, err, apierr.CodeDeclaredInConfig)
	err = s.DeleteQueue(ctx, gw, declQueue)
	wantAPIError(t, err, apierr.CodeDeclaredInConfig)
	_, err = s.CreateQueue(ctx, gw, QueueInput{Name: execQueue})
	wantAPIError(t, err, apierr.CodeDeclaredInConfig)
	if a := e.lastAudit(t, "queue.create"); a.Result != "failed" || a.Details["code"] != "declared-in-config" {
		t.Fatalf("declared row %+v", a)
	}

	// Spec 8.3: a caller without system gets 403 and a denied row with the
	// target.
	op := uiRole(auth.RoleOperator)
	if err := s.DeleteQueue(ctx, op, "q-oidc"); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("operator delete: %v", err)
	}
	if a := e.lastAudit(t, "queue.delete"); a.Result != "denied" || a.Actor != op.Subject || a.target() != "queue:q-oidc" {
		t.Fatalf("denied row %+v target %s", a, a.target())
	}

	// API keys: create, list and revoke with the audit rows of Spec 8.3;
	// the secret is never in a row.
	key, err := s.CreateAPIKey(ctx, gw, APIKeyInput{Name: "ci", Scopes: []string{"org:write@alpha"}})
	if err != nil || key.Secret == "" {
		t.Fatalf("create key %+v %v", key, err)
	}
	if a := e.lastAudit(t, "api-key.create"); a.Result != "ok" || a.ActorKind != auth.ActorKindGateway {
		t.Fatalf("api-key.create row %+v", a)
	}
	keys, err := s.ListAPIKeys(ctx, gw)
	if err != nil || len(keys) != 1 || keys[0].ID != key.ID {
		t.Fatalf("keys %+v %v", keys, err)
	}
	if k, err := s.RevokeAPIKey(ctx, gw, key.ID); err != nil || k.ID != key.ID || k.RevokedAt == nil {
		t.Fatalf("revoke %+v %v", k, err)
	}
	for _, a := range g5Audits(t, e, "") {
		for _, v := range a.Details {
			if s, ok := v.(string); ok && strings.Contains(s, key.Secret) {
				t.Fatalf("audit row %+v holds the secret", a)
			}
		}
	}

	// The audit list of the UI (System): newest first, pages of 2.
	page, err := s.ListAudit(ctx, gw, AuditQuery{Action: "queue.create", Limit: 2})
	if err != nil || len(page.Items) != 2 || page.Next == "" {
		t.Fatalf("audit page %+v %v", page, err)
	}
	if _, err := s.ListAudit(ctx, op, AuditQuery{}); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("operator audit list: %v", err)
	}

	// Spec 6.6: purgeDepotHttp needs depot.http.enabled.
	_, err = s.PurgeDepot(ctx, gw, DepotPurgeInput{Host: "registry.npmjs.org"})
	wantAPIError(t, err, apierr.CodeDepotDisabled)
	if pools, err := s.ListPools(ctx, gw); err != nil || len(pools) != 3 {
		t.Fatalf("pools %+v %v", pools, err)
	}
}

// TestServiceHoldsAndPools: Spec 6.7 (org.rate_hold_until: a hold that has
// not ended) and Spec 8.6 (the Rate limits screen lists the held
// organizations for System; the About page shows each pool with its image
// digest and the CLI version of pool_state, "pending" while unknown).
func TestServiceHoldsAndPools(t *testing.T) {
	e := newEnv(t)
	s, _ := svcEnv(t, e, nil)
	ctx := context.Background()
	held := e.org(t, "Held")
	past := e.org(t, "past")
	e.org(t, "free")
	e.Exec(t, `UPDATE plumbline.org SET rate_hold_until = now() + interval '1 hour' WHERE id = $1`, held)
	e.Exec(t, `UPDATE plumbline.org SET rate_hold_until = now() - interval '1 minute' WHERE id = $1`, past)

	holds, err := s.OrgHolds(ctx, uiRole(auth.RoleAdmin))
	if err != nil || len(holds) != 1 || holds[0].Org != "Held" || !holds[0].Until.After(time.Now()) {
		t.Fatalf("holds %+v %v", holds, err)
	}
	if _, err := s.OrgHolds(ctx, uiRole(auth.RoleOperator)); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("operator holds: %v", err)
	}
	if rows := g5Audits(t, e, ""); len(rows) != 0 {
		t.Fatalf("a read wrote audit rows %+v", rows)
	}

	pools, err := s.PoolImages(ctx)
	if err != nil || len(pools) != 2 || pools[0].Name != "canary" || pools[1].Name != "default" ||
		pools[1].Digest != testDigest || pools[1].Image != testImage || pools[1].RenovateVersion != nil {
		t.Fatalf("pools before pool_state %+v %v", pools, err)
	}
	e.Exec(t, `INSERT INTO plumbline.pool_state (pool, config_checksum, image, renovate_version) VALUES ('default', 'c', $1, '45.3.2')`, testImage)
	pools, err = s.PoolImages(ctx)
	if err != nil || pools[1].RenovateVersion == nil || *pools[1].RenovateVersion != "45.3.2" || pools[0].RenovateVersion != nil {
		t.Fatalf("pools %+v %v", pools, err)
	}
}

// TestServiceRateSnapshotPages: Spec 8.6 rules ("ui.pageSize applies to each
// table with pages; the table uses the cursor of Section 7.2 with a Next
// link and a First link"; M4 Q-62, M4 round 1 M4R1-UI-05): the Rate limits
// screen reads getOrgRateLimitSnapshots in pages of limit (ui.pageSize)
// rows with the keyset cursor of Spec 7.2, so every organization is on a
// page. The list has only the installed organizations where the caller
// has org:read, filtered before the cut (Spec 8.4); the cursor is bound to
// the operation and its filter.
func TestServiceRateSnapshotPages(t *testing.T) {
	e := newEnv(t)
	s, _ := svcEnv(t, e, nil)
	ctx := context.Background()
	var want []string
	for i := range 45 {
		name := fmt.Sprintf("org%03d", i)
		e.snap(t, e.org(t, name), core(i, 5000), time.Minute, false)
		want = append(want, name)
	}
	gone := e.org(t, "zz-gone")
	e.snap(t, gone, core(1, 5000), time.Minute, false)
	e.Exec(t, `UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, gone)

	read := func(p *auth.Principal, limit int) ([]string, []int) {
		t.Helper()
		var got []string
		var sizes []int
		cursor := ""
		for range 200 {
			page, err := s.RateSnapshots(ctx, p, cursor, limit)
			if err != nil {
				t.Fatal(err)
			}
			sizes = append(sizes, len(page.Items))
			for _, r := range page.Items {
				got = append(got, r.Org)
			}
			if page.Next == "" {
				return got, sizes
			}
			cursor = page.Next
		}
		t.Fatal("no last page")
		return nil, nil
	}
	got, sizes := read(uiRole(auth.RoleViewer), 20)
	if !slices.Equal(got, want) || !slices.Equal(sizes, []int{20, 20, 5}) {
		t.Fatalf("viewer pages %v of %v, want %v", sizes, got, want)
	}
	// Spec 8.4: org:read filters before the cut.
	p := uiUser(auth.ActorKindOIDC, false,
		auth.Grant{Scope: auth.ScopeOrgRead, Org: "org003"}, auth.Grant{Scope: auth.ScopeOrgRead, Org: "org031"},
		auth.Grant{Scope: auth.ScopeOrgRead, Org: "org044"})
	got, sizes = read(p, 2)
	if !slices.Equal(got, []string{"org003", "org031", "org044"}) || !slices.Equal(sizes, []int{2, 1}) {
		t.Fatalf("org:read pages %v of %v", sizes, got)
	}
	// Spec 7.2: a cursor of another operation is invalid-cursor.
	orgs, err := s.OrgsForUI(ctx, uiRole(auth.RoleViewer), OrgListQuery{Limit: 1})
	if err != nil || orgs.Next == "" {
		t.Fatalf("orgs %+v %v", orgs, err)
	}
	_, err = s.RateSnapshots(ctx, uiRole(auth.RoleViewer), orgs.Next, 20)
	wantAPIError(t, err, apierr.CodeInvalidCursor)
	// U-34: no grant and no system: 403.
	if _, err := s.RateSnapshots(ctx, uiUser(auth.ActorKindOIDC, false), "", 20); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("no grant: %v", err)
	}
}

// TestServiceListAssignments: Spec 8.6 Queues and pools row ("assignments",
// System) and Spec 3.2.5 (queue_assignment): every assignment of an
// organization or a repository, in the order of kind and target, with the
// declared flag (Spec 9.6). A caller without system gets ErrForbidden; the
// read writes no audit row.
func TestServiceListAssignments(t *testing.T) {
	e := newEnv(t)
	s, _ := svcEnv(t, e, nil)
	ctx := context.Background()
	got, err := s.ListAssignments(ctx, uiRole(auth.RoleAdmin))
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("no assignment: %+v %v", got, err)
	}
	e.queue(t, "bulk", "", false, false)
	e.assignment(t, "repo", "zeta/web", "main", false)
	e.assignment(t, "org", "beta", "bulk", true)
	e.assignment(t, "org", "alpha", "bulk", false)
	got, err = s.ListAssignments(ctx, uiRole(auth.RoleAdmin))
	want := []QueueAssignment{{Kind: "org", Target: "alpha", Queue: "bulk"}, {Kind: "org", Target: "beta", Queue: "bulk", Declared: true},
		{Kind: "repo", Target: "zeta/web", Queue: "main"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("assignments %+v %v, want %+v", got, err, want)
	}
	for _, role := range []string{auth.RoleOperator, auth.RoleViewer} {
		if _, err := s.ListAssignments(ctx, uiRole(role)); !errors.Is(err, auth.ErrForbidden) {
			t.Fatalf("%s: %v", role, err)
		}
	}
	if rows := g5Audits(t, e, ""); len(rows) != 0 {
		t.Fatalf("a read wrote audit rows %+v", rows)
	}
}
