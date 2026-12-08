package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Spec 8.6 Queues and pools row (System): the queues with the declared
// flag and no change or delete controls for a declared queue, the pools
// with the state of the configuration check, every queue assignment with
// its declared flag (ListAssignments), and the assignment form of an
// organization or a repository (GET lookup, then a POST form; none for a
// declared assignment; an organization shows its queue, else main). A
// caller without system gets the 403 page.
func TestAdminQueuesScreen(t *testing.T) {
	svc := &screenServices{
		queues: []restapi.WorkerQueue{{Name: "main", Description: "declared"}, {Name: "<adhoc>", Description: "runtime", Jobs: restapi.WorkerQueueJobCounts{Pending: 3}}},
		pools:  []restapi.Pool{{Name: "default", Queues: []string{"main"}, Class: "kubernetes", ConfigCheck: restapi.ConfigCheck{State: "ok"}}},
		assigns: []restapi.QueueAssignment{{Kind: "org", Target: "acme", Queue: "bulk", Declared: true},
			{Kind: "org", Target: "initech", Queue: "<adhoc>"}, {Kind: "repo", Target: "globex/web", Queue: "main"}},
	}
	mod := func(c *config.Config) {
		c.Queues = []config.Queue{{Name: "main", Description: "declared", Locked: true}}
	}
	h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, mod, false)
	body := get(h, "/ui/admin/queues").Body.String()
	if n := strings.Count(body, `data-testid="queue-update-form"`); n != 1 {
		t.Errorf("%d change forms, want 1 (the declared queue has none)", n)
	}
	checkBody(t, "queues", body, []string{"<code>&lt;adhoc&gt;</code>", `action="/ui/admin/queues/%3Cadhoc%3E/delete"`,
		"declared in the configuration", `data-testid="pool-check"><span class="badge">ok</span>`,
		`<td>org</td><td><code>acme</code></td><td><code>bulk</code></td><td>yes</td>`,
		`<td>org</td><td><code>initech</code></td><td><code>&lt;adhoc&gt;</code></td><td>no</td>`,
		`<td>repo</td><td><code>globex/web</code></td><td><code>main</code></td><td>no</td>`},
		[]string{`data-testid="assignment-target"`})
	if n := strings.Count(body, `data-testid="assignment-row"`); n != 3 {
		t.Errorf("%d assignment rows, want 3", n)
	}

	for _, tc := range []struct {
		query  string
		want   []string
		absent []string
	}{
		{"?org=ACME", []string{`data-testid="assignment-declared"`, `data-testid="assignment-current"><code>bulk</code>`}, []string{`data-testid="assignment-form"`}},
		{"?org=initech", []string{`data-testid="assignment-current"><code>&lt;adhoc&gt;</code>`, `data-testid="assignment-form"`}, []string{`data-testid="assignment-declared"`}},
		{"?org=globex", []string{`action="/ui/admin/assignments/org/globex" data-testid="assignment-form"`, `<option value="main">`,
			`data-testid="assignment-current"><code>main</code>`}, nil},
		{"?repo=globex/a%20b", []string{`action="/ui/admin/assignments/repo/globex/a%20b" data-testid="assignment-form"`}, nil},
		{"?repo=globex", nil, []string{`data-testid="assignment-target"`}},
		{"?repo=globex/..", nil, []string{`data-testid="assignment-target"`}},
	} {
		h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, mod, false)
		checkBody(t, tc.query, get(h, "/ui/admin/queues"+tc.query).Body.String(), tc.want, tc.absent)
	}
	h, _ = screenUI(t, uiPrincipal(auth.RoleOperator), &screenServices{}, nil, false)
	if w := get(h, "/ui/admin/queues"); w.Code != http.StatusForbidden {
		t.Errorf("operator: %d", w.Code)
	}
	// A failed read of the assignments gives the error page.
	h, _ = screenUI(t, uiPrincipal(auth.RoleAdmin), &screenServices{assignErr: errors.New("db down")}, nil, false)
	if w := get(h, "/ui/admin/queues"); w.Code != http.StatusInternalServerError {
		t.Errorf("failed read of the assignments: %d", w.Code)
	}
}

// Spec 8.6 Queues and pools row ("assignments"): the lookup of a
// repository shows its current (effective) queue, read with
// getRepositoryStats, also after an assignment made on this screen; a
// repository that Plumbline does not know shows a note and keeps the forms.
// Spec 8.6 Queues and pools row (the assignment actions need the system
// grant only) and Spec 8.4 (system gives no RBAC scope, EE-171): a caller
// with system but without a scope on the repository (a mode github
// allowlist user; a repository that GitHub hides from the user, or a name
// that does not exist) and a GitHub fault keep the screen and the forms,
// with the note that the current queue is not readable.
func TestAdminQueuesCurrentQueue(t *testing.T) {
	systemOnly := scoped(true)
	for _, tc := range []struct {
		name         string
		p            *auth.Principal
		stats        *restapi.RepositoryStats
		err          error
		code         int
		want, absent []string
	}{
		{"system only, no scope on the repository", systemOnly, nil, auth.ErrForbidden, http.StatusOK,
			[]string{`data-testid="assignment-unreadable"`, `data-testid="assignment-form"`},
			[]string{`data-testid="assignment-current"`, `data-testid="assignment-unknown"`}},
		{"GitHub fault", systemOnly, nil, &auth.UnavailableError{}, http.StatusOK,
			[]string{`data-testid="assignment-unreadable"`, `data-testid="assignment-form"`}, []string{`data-testid="assignment-current"`}},
		{"assigned", nil, &restapi.RepositoryStats{FullName: "globex/web", QueueName: "bulk"}, nil, http.StatusOK,
			[]string{`data-testid="assignment-current"><code>bulk</code>`, `data-testid="assignment-form"`}, []string{`data-testid="assignment-unknown"`}},
		{"unknown", nil, nil, apierr.New(apierr.CodeRepoNotInstalled, "Repository not found"), http.StatusOK,
			[]string{`data-testid="assignment-unknown"`, `data-testid="assignment-form"`}, []string{`data-testid="assignment-current"`}},
		{"fault", nil, nil, errors.New("db down"), http.StatusInternalServerError, nil, []string{`data-testid="assignment-target"`}},
	} {
		svc := &screenServices{stats: tc.stats, statsErr: tc.err}
		p := tc.p
		if p == nil {
			p = uiPrincipal(auth.RoleAdmin)
		}
		h, _ := screenUI(t, p, svc, nil, false)
		w := get(h, "/ui/admin/queues?repo=globex/web")
		if w.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.code)
		}
		checkBody(t, tc.name, w.Body.String(), tc.want, tc.absent)
		if !slices.Contains(svc.calls, "RepoStats globex/web") {
			t.Errorf("%s: calls %v", tc.name, svc.calls)
		}
	}
}

// Spec 8.6 "Post/Redirect/Get" and Queues and pools row: each queue and
// assignment action calls the service method of Spec 7.3.3 and answers 303
// to the screen with its result value; a form without the needed field
// gets the 400 page and no call; the service check of a caller without
// system gives the 403 page (the UI check of a POST System route is the
// service's, so the denied row is written, Spec 8.3).
func TestAdminQueueActions(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		form       url.Values
		svcErr     error
		code       int
		location   string
		call       string
	}{
		{"create", "/ui/admin/queues", url.Values{"name": {" q1 "}, "description": {"d"}}, nil, http.StatusSeeOther, "/ui/admin/queues?result=queue-created", "CreateQueue q1"},
		{"update", "/ui/admin/queues/q1/update", url.Values{"description": {"d2"}, "locked": {"true"}}, nil, http.StatusSeeOther, "/ui/admin/queues?result=queue-updated", "UpdateQueue q1"},
		{"delete", "/ui/admin/queues/q1/delete", url.Values{}, nil, http.StatusSeeOther, "/ui/admin/queues?result=queue-deleted", "DeleteQueue q1"},
		{"delete of a queue with jobs", "/ui/admin/queues/q1/delete", url.Values{}, apierr.New(apierr.CodeQueueInUse, "in use"), http.StatusConflict, "", "DeleteQueue q1"},
		{"assign org", "/ui/admin/assignments/org/acme", url.Values{"action": {"assign"}, "queue": {"q1"}}, nil, http.StatusSeeOther, "/ui/admin/queues?result=assignment-set", "AssignOrg acme q1"},
		{"clear org", "/ui/admin/assignments/org/acme", url.Values{"action": {"clear"}}, nil, http.StatusSeeOther, "/ui/admin/queues?result=assignment-cleared", "ClearOrg acme"},
		{"assign repo", "/ui/admin/assignments/repo/acme/web", url.Values{"action": {"assign"}, "queue": {"q1"}}, nil, http.StatusSeeOther, "/ui/admin/queues?result=assignment-set", "AssignRepo acme/web q1"},
		{"clear repo", "/ui/admin/assignments/repo/acme/web", url.Values{"action": {"clear"}}, nil, http.StatusSeeOther, "/ui/admin/queues?result=assignment-cleared", "ClearRepo acme/web"},
		{"assign without a queue", "/ui/admin/assignments/org/acme", url.Values{"action": {"assign"}}, nil, http.StatusBadRequest, "", ""},
		{"no action", "/ui/admin/assignments/org/acme", url.Values{}, nil, http.StatusBadRequest, "", ""},
		{"service denies", "/ui/admin/queues", url.Values{"name": {"q1"}}, auth.ErrForbidden, http.StatusForbidden, "", "CreateQueue q1"},
	} {
		svc := &screenServices{err: tc.svcErr}
		h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
		w := post(h, tc.path, tc.form)
		if w.Code != tc.code || w.Header().Get("Location") != tc.location {
			t.Errorf("%s: %d %q, want %d %q", tc.name, w.Code, w.Header().Get("Location"), tc.code, tc.location)
		}
		if got := strings.Join(svc.calls, ","); got != tc.call {
			t.Errorf("%s: calls %q, want %q", tc.name, got, tc.call)
		}
	}
	svc := &screenServices{}
	h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
	post(h, "/ui/admin/queues/q1/update", url.Values{"description": {"d2"}})
	if u, ok := svc.lastQuery.(restapi.QueueUpdate); !ok || *u.Description != "d2" || *u.Locked {
		t.Errorf("update without the checkbox: %+v", svc.lastQuery)
	}
}

// Spec 8.7 "Order of the UI checks" (step 8, the authorization, before
// step 9, the handler) and Spec 8.3 ("A System operation of the table that
// gets 403 writes one row with the result denied"): a caller without the
// system grant gets the 403 page on each POST System action, also with a
// form that the handler would refuse (400), and the service operation of
// the route runs so that it writes the denied row with its target. A caller
// with the system grant gets the checks of the handler (400, no call).
func TestAdminActionsDeniedFirst(t *testing.T) {
	for _, tc := range []struct {
		path string
		form url.Values
		call string // the service operation that writes the denied row
	}{
		{"/ui/admin/queues", url.Values{"name": {"q1"}}, "CreateQueue q1"},
		{"/ui/admin/queues/q1/update", url.Values{}, "UpdateQueue q1"},
		{"/ui/admin/queues/q1/delete", url.Values{}, "DeleteQueue q1"},
		{"/ui/admin/assignments/org/acme", url.Values{"action": {"assign"}, "queue": {""}}, "AssignOrg acme "},
		{"/ui/admin/assignments/org/acme", url.Values{}, "AssignOrg acme "},
		{"/ui/admin/assignments/org/acme", url.Values{"action": {"clear"}}, "ClearOrg acme"},
		{"/ui/admin/assignments/repo/acme/web", url.Values{"action": {"bogus"}}, "AssignRepo acme/web "},
		{"/ui/admin/assignments/repo/acme/web", url.Values{"action": {"clear"}}, "ClearRepo acme/web"},
		{"/ui/admin/limits/purge", url.Values{}, "PurgeDepot"},
		{"/ui/admin/api-keys", url.Values{}, "CreateAPIKey "},
		{"/ui/admin/api-keys/k1/revoke", url.Values{}, "RevokeAPIKey k1"},
	} {
		// The fake service denies like the real one: the system check
		// first, then the denied row (recorded as the call).
		svc := &screenServices{err: auth.ErrForbidden}
		h, _ := screenUI(t, uiPrincipal(auth.RoleViewer), svc, nil, false)
		w := post(h, tc.path, tc.form)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `data-testid="error"`) {
			t.Errorf("viewer %s %v: %d, want the 403 page", tc.path, tc.form, w.Code)
		}
		if got := strings.Join(svc.calls, ","); got != tc.call {
			t.Errorf("viewer %s %v: calls %q, want %q", tc.path, tc.form, got, tc.call)
		}
	}
	// The session delete: the uiauth service writes the denied row.
	a := &sessionsAuth{fakeAuth: &fakeAuth{p: uiPrincipal(auth.RoleViewer), s: &auth.Session{Mode: "oidc"}, csrf: "tok-1"}, err: auth.ErrForbidden}
	h, _, _ := newUI(t, Options{Auth: a, Services: &screenServices{}})
	if w := post(h, "/ui/admin/sessions/AQID/delete", url.Values{}); w.Code != http.StatusForbidden || !slices.Equal(a.deleted, []string{"AQID"}) {
		t.Errorf("viewer session delete: %d %v", w.Code, a.deleted)
	}
	// Each POST System route has its service operation in systemDenied.
	for i := range routes {
		rt := &routes[i]
		if rt.grant != GrantSystem || rt.method != http.MethodPost {
			continue
		}
		ps := Params{}
		for _, seg := range strings.Split(rt.template, "/") {
			if strings.HasPrefix(seg, "{") {
				ps[strings.Trim(seg, "{}")] = "x"
			}
		}
		svc := &screenServices{err: auth.ErrForbidden}
		a := &sessionsAuth{fakeAuth: &fakeAuth{p: uiPrincipal(auth.RoleViewer)}, err: auth.ErrForbidden}
		_, u, _ := newUI(t, Options{Auth: a, Services: svc})
		err := u.systemDenied(httptest.NewRequest(http.MethodPost, "/ui/x", nil), rt, ps)
		if !errors.Is(err, auth.ErrForbidden) || len(svc.calls)+len(a.deleted) != 1 {
			t.Errorf("%s: systemDenied %v, calls %v %v", rt.template, err, svc.calls, a.deleted)
		}
	}
	// An admin with a bad form: the handler's 400, no service call.
	svc := &screenServices{}
	h, _ = screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
	if w := post(h, "/ui/admin/assignments/org/acme", url.Values{"action": {"bogus"}}); w.Code != http.StatusBadRequest || len(svc.calls) != 0 {
		t.Errorf("admin, bad form: %d %v", w.Code, svc.calls)
	}
}

// Spec 8.6 Rate limits and depot row (System; EE-139, EE-140): the core
// snapshot of each organization, the holds, the depot ratio of each host
// and the total, the replica errors, and the purge (url or host) with 303.
func TestAdminLimitsScreen(t *testing.T) {
	snap := restapi.OrgRateLimitSnapshotItem{Org: "acme", OrgRateLimitSnapshot: restapi.OrgRateLimitSnapshot{IsStale: true,
		Snapshot: restapi.GitHubRateLimitSnapshot{Resources: map[string]restapi.RateLimit{"core": {Limit: 5000, Remaining: 120, Used: 4880, Reset: t0.Unix()}}}}}
	svc := &screenServices{
		rates: []restapi.OrgRateLimitSnapshotItem{snap},
		holds: []restapi.OrgHold{{Org: "acme", Until: t0}},
		depot: &restapi.DepotStatsResponse{
			Total:    depotwire.Stats{Hosts: map[string]depotwire.Counts{"registry.npmjs.org": {Hit: 3, Miss: 1}, "a.example": {}}, Total: depotwire.Counts{Hit: 3, Miss: 1}},
			Replicas: []depotwire.ReplicaResult{{Replica: "depot-0", Stats: &depotwire.Stats{}}},
		},
	}
	h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
	body := get(h, "/ui/admin/limits").Body.String()
	checkBody(t, "limits", body, []string{"acme", "4880", "120", "75.0 %", "—", "depot-0", `data-testid="hold-row"`, `action="/ui/admin/limits/purge"`},
		[]string{`data-testid="depot-partial"`, `data-testid="depot-off"`})
	if strings.Index(body, "a.example") > strings.Index(body, "registry.npmjs.org") {
		t.Error("depot hosts are not sorted")
	}
	// The snapshot table has pages of ui.pageSize rows (Spec 8.6 rules).
	svc.ratesNext = "c2"
	body = get(h, "/ui/admin/limits?cursor=c1").Body.String()
	if q, _ := svc.lastQuery.([]any); len(q) != 2 || q[0] != "c1" || q[1] != defaultPageSize {
		t.Errorf("rate query %v", svc.lastQuery)
	}
	checkBody(t, "rate pages", body, []string{`href="/ui/admin/limits?cursor=c2" data-testid="page-next"`, `href="/ui/admin/limits" data-testid="page-first"`}, nil)
	w := post(h, "/ui/admin/limits/purge", url.Values{"host": {" registry.npmjs.org "}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ui/admin/limits?result=purged" {
		t.Errorf("purge: %d %q", w.Code, w.Header().Get("Location"))
	}
	if in, _ := svc.lastQuery.(restapi.DepotPurgeInput); in != (restapi.DepotPurgeInput{Host: "registry.npmjs.org"}) {
		t.Errorf("purge input %+v", svc.lastQuery)
	}
	svc = &screenServices{err: apierr.New(apierr.CodeDepotDisabled, "depot.http.enabled is false")}
	h, _ = screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
	if w := post(h, "/ui/admin/limits/purge", url.Values{"url": {"https://x"}}); w.Code == http.StatusSeeOther {
		t.Errorf("purge with the depot off: %d", w.Code)
	}
}

// Spec 8.6 Rate limits and depot row and Spec 7.4: depot-disabled and
// depot-partial are answers of the depot operation only. The screen keeps
// the GitHub snapshots and the holds: with the depot off it shows a note
// and no purge form; with a replica that did not answer (the 502
// depot-partial error of the service, with its list replicas) it shows the
// replica errors and the sum of the replicas that answered. Any other
// error gives the error page.
func TestAdminLimitsDepotErrors(t *testing.T) {
	snap := restapi.OrgRateLimitSnapshotItem{Org: "acme", OrgRateLimitSnapshot: restapi.OrgRateLimitSnapshot{
		Snapshot: restapi.GitHubRateLimitSnapshot{Resources: map[string]restapi.RateLimit{"core": {Limit: 5000, Remaining: 120, Used: 4880}}}}}
	partial := &apierr.Error{
		Code: apierr.CodeDepotPartial, Message: "1 of 2 depot-http replicas did not answer",
		Replicas: []depotwire.ReplicaResult{
			{Replica: "depot-http-0", Stats: &depotwire.Stats{Hosts: map[string]depotwire.Counts{"registry.npmjs.org": {Hit: 9, Miss: 1}}, Total: depotwire.Counts{Hit: 9, Miss: 1}}},
			{Replica: "depot-http-1", Error: "timeout"},
		},
	}
	rates := []string{`data-testid="rate-row"`, "4880", `data-testid="hold-row"`}
	for _, tc := range []struct {
		name         string
		err          error
		code         int
		want, absent []string
	}{
		{"depot off", apierr.New(apierr.CodeDepotDisabled, "depot.http.enabled is false"), http.StatusOK,
			append([]string{`data-testid="depot-off"`}, rates...), []string{`data-testid="purge-form"`, `data-testid="depot-table"`}},
		{"depot partial", partial, http.StatusOK,
			append([]string{`data-testid="depot-partial"`, "depot-http-1", "timeout", "registry.npmjs.org", "90.0 %", `data-testid="purge-form"`}, rates...), []string{`data-testid="depot-off"`}},
		{"other error", apierr.New(apierr.CodeInvalidBody, "x"), http.StatusBadRequest, nil, []string{`data-testid="rate-row"`}},
	} {
		svc := &screenServices{rates: []restapi.OrgRateLimitSnapshotItem{snap}, holds: []restapi.OrgHold{{Org: "acme", Until: t0}}, depotErr: tc.err}
		h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
		w := get(h, "/ui/admin/limits")
		if w.Code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.code)
		}
		checkBody(t, tc.name, w.Body.String(), tc.want, tc.absent)
	}
}

// Spec 8.6 API keys row and Spec 8.3 (System): the list has no secret;
// the create answers with the page that shows the key one time (200, no
// redirect, never in a URL) and Cache-Control: no-store; the revoke 303.
func TestAdminKeys(t *testing.T) {
	const secret = "plb_k1_s3cr3tvalue"
	svc := &screenServices{
		keys:    []restapi.APIKey{{ID: "k1", Name: "ci", Scopes: []string{"jobs:write"}, CreatedBy: "oidc:x#1", CreatedAt: restapi.Time(t0), ExpiresAt: restapi.Time(t0.AddDate(0, 0, 90))}},
		created: &restapi.APIKeyCreated{APIKey: restapi.APIKey{ID: "k2", Name: "new", Scopes: []string{"repo:read", "jobs:write"}}, Secret: secret},
	}
	h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
	checkBody(t, "list", get(h, "/ui/admin/api-keys").Body.String(), []string{"ci", "jobs:write", `action="/ui/admin/api-keys/k1/revoke"`}, nil)
	w := post(h, "/ui/admin/api-keys", url.Values{"name": {"new"}, "scopes": {"repo:read  jobs:write"}})
	if w.Code != http.StatusOK || w.Header().Get("Location") != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("create: %d %q %q", w.Code, w.Header().Get("Location"), w.Header().Get("Cache-Control"))
	}
	checkBody(t, "created", w.Body.String(), []string{`data-testid="key-secret">` + secret + "<"}, nil)
	if in, _ := svc.lastQuery.(restapi.APIKeyInput); in.Name != "new" || !slices.Equal(in.Scopes, []string{"repo:read", "jobs:write"}) {
		t.Errorf("create input %+v", svc.lastQuery)
	}
	if strings.Contains(get(h, "/ui/admin/api-keys").Body.String(), secret) {
		t.Error("the list shows the secret")
	}
	w = post(h, "/ui/admin/api-keys/k1/revoke", url.Values{})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/ui/admin/api-keys?result=revoked" {
		t.Errorf("revoke: %d %q", w.Code, w.Header().Get("Location"))
	}
	h, _ = screenUI(t, uiPrincipal(auth.RoleAdmin), &screenServices{err: auth.ErrForbidden}, nil, false)
	if w := post(h, "/ui/admin/api-keys", url.Values{"name": {"x"}}); w.Code != http.StatusForbidden {
		t.Errorf("service denies: %d", w.Code)
	}
}

// sessionsAuth is the Auth fake with the sessions of the Sessions screen.
type sessionsAuth struct {
	*fakeAuth
	list    []auth.Session
	deleted []string
	err     error
}

func (a *sessionsAuth) ListSessions(context.Context, string, int) ([]auth.Session, string, error) {
	return a.list, "next-1", nil
}

func (a *sessionsAuth) DeleteSession(_ context.Context, _ *auth.Principal, handle string) error {
	a.deleted = append(a.deleted, handle)
	return a.err
}

// Spec 8.6 Sessions row and Spec 8.5 (System): the active sessions with
// the subject, the mode and the times, ui.pageSize rows with the pager;
// the delete action names the base64url form of id_hash, never the cookie
// value; a handle without a session gets the 404 page.
func TestAdminSessions(t *testing.T) {
	hash := []byte{0xfb, 0xff, 0x01, 0x02}
	for _, tc := range []struct {
		name string
		err  error
		code int
	}{
		{"deleted", nil, http.StatusSeeOther},
		{"no session (the Auth contract: ErrNotFound)", ErrNotFound, http.StatusNotFound},
	} {
		cfg := config.Defaults()
		cfg.UI.SignInModes = []string{"oidc"}
		p := uiPrincipal(auth.RoleAdmin)
		a := &sessionsAuth{fakeAuth: &fakeAuth{p: p, s: &auth.Session{Mode: "oidc"}, csrf: "tok-1"}, err: tc.err,
			list: []auth.Session{{IDHash: hash, Mode: "github", Subject: "github:42", DisplayName: "<octo>", CreatedAt: t0, LastSeenAt: t0, ExpiresAt: t0.Add(time.Hour)}}}
		h, _, _ := newUI(t, Options{Config: cfg, Auth: a, Services: &screenServices{}})
		body := get(h, "/ui/admin/sessions").Body.String()
		checkBody(t, tc.name, body, []string{"github:42", "&lt;octo&gt;", `action="/ui/admin/sessions/-_8BAg/delete"`, "cursor=next-1"}, nil)
		w := post(h, "/ui/admin/sessions/-_8BAg/delete", url.Values{})
		if w.Code != tc.code || !slices.Equal(a.deleted, []string{"-_8BAg"}) {
			t.Errorf("%s: %d %v", tc.name, w.Code, a.deleted)
		}
	}
}

// Spec 8.6 Audit row and Spec 7.4 listAuditLog (System): the filters
// actor, action, from and to (RFC 3339; another form gets the 400 page),
// ui.pageSize rows, and the details as escaped text.
func TestAdminAudit(t *testing.T) {
	target := "acme/web"
	svc := &screenServices{audit: restapi.Page[restapi.AuditItem]{Items: []restapi.AuditItem{{ID: "1", At: restapi.Time(t0), Actor: "oidc:x#1",
		ActorKind: "ui-session", Action: "job.enqueue", Target: &target, Result: "ok", Details: json.RawMessage(`{"b":"<script>"}`)}}, Next: "c2"}}
	h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, func(c *config.Config) { c.UI.PageSize = 7 }, false)
	body := get(h, "/ui/admin/audit?actor=oidc:x%231&action=job.enqueue&from=2026-12-01T00:00:00Z").Body.String()
	checkBody(t, "audit", body, []string{"job.enqueue", "acme/web", "&lt;script&gt;", `name="actor" value="oidc:x#1"`, "cursor=c2"}, []string{"<script>"})
	q, _ := svc.lastQuery.(restapi.AuditQuery)
	if q.Actor != "oidc:x#1" || q.Action != "job.enqueue" || !q.From.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !q.To.IsZero() || q.Limit != 7 {
		t.Errorf("query %+v", q)
	}
	if w := get(h, "/ui/admin/audit?from=yesterday"); w.Code != http.StatusBadRequest {
		t.Errorf("bad from: %d", w.Code)
	}
}
