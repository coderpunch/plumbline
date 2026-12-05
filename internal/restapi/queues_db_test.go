package restapi

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// EE-123, Spec 7.3.3 listWorkerQueues, Spec 4.8.1: main first with locked
// true and description "" whatever its row holds (C-3), then the named
// queues by name; jobs.pending by the effective queue at request time,
// jobs.running by the queue at dequeue time; the repeated name filter, an
// unknown name gives no row, a bad name gets 400 invalid-parameter;
// description is always a string; a read writes no audit row (Spec 8.3).
func TestListWorkerQueues(t *testing.T) {
	e := newEnv(t)
	e.queue(t, "beta", "", false, false)
	e.queue(t, "alpha", "Large lock files", true, false)
	_, a := e.Repo(t, "coderpunch/a")
	_, b := e.Repo(t, "coderpunch/b")
	e.assignment(t, "repo", "coderpunch/a", "alpha", false)
	e.pendingJob(t, a, 10, time.Now())
	e.pendingJob(t, b, 10, time.Now())
	run := e.ActiveJob(t, "coderpunch/running") // queue at dequeue main
	run2 := e.ActiveJob(t, "coderpunch/running2")
	e.Exec(t, `UPDATE plumbline.job SET queue_at_dequeue = 'alpha' WHERE id = $1`, run2.ID)
	// U-24: the active job keeps its queue at dequeue after a new assignment.
	e.assignment(t, "repo", "coderpunch/running", "beta", false)
	_ = run

	want := []WorkerQueue{
		{Name: "main", Description: "", Locked: true, Jobs: WorkerQueueJobCounts{Pending: 1, Running: 1}},
		{Name: "alpha", Description: "Large lock files", Locked: true, Jobs: WorkerQueueJobCounts{Pending: 1, Running: 1}},
		{Name: "beta", Description: "", Locked: false, Jobs: WorkerQueueJobCounts{}},
	}
	for mode, h := range e.handlers() {
		w := do(h, "GET", "/system/v1/queues", "", authBearer)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", mode, w.Code, w.Body.String())
		}
		if got := decode[[]WorkerQueue](t, w); !slices.Equal(got, want) {
			t.Fatalf("%s: %+v, want %+v", mode, got, want)
		}
		if !strings.Contains(w.Body.String(), `"name":"beta","description":""`) {
			t.Fatalf("%s: description of beta is not a string: %s", mode, w.Body.String())
		}
		got := decode[[]WorkerQueue](t, do(h, "GET", "/system/v1/queues?name=beta&name=unknown&name=main", "", authBearer))
		if !slices.Equal(got, []WorkerQueue{want[0], want[2]}) {
			t.Fatalf("%s: filter: %+v", mode, got)
		}
		if got := decode[[]WorkerQueue](t, do(h, "GET", "/system/v1/queues?name=nothing", "", authBearer)); len(got) != 0 {
			t.Fatalf("%s: unknown name: %+v", mode, got)
		}
		for _, q := range []string{"name=Beta", "name=", "name=beta&name=a%20b", "name=" + strings.Repeat("a", 65)} {
			wantCode(t, mode, do(h, "GET", "/system/v1/queues?"+q, "", authBearer), 400, "invalid-parameter")
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log`); n != 0 {
		t.Fatalf("%d audit rows after reads", n)
	}
}

// EE-124, Spec 7.3.3 createWorkerQueue: the name and description rules, the
// new queue has locked true, 201 with Location and no body; a name that the
// file declares gets 409 declared-in-config (also a row with declared =
// true), else an existing queue 409 queue-exists; the 409 reason rule of
// Spec 7.2 in both modes; the audit rows ok and failed with target and code
// (Spec 8.3).
func TestCreateWorkerQueue(t *testing.T) {
	e := newEnv(t)
	e.queue(t, "rowdecl", "", true, true)
	hs := e.declaredHandlers()
	const path = "/system/v1/queues"
	desc1024 := "a\tb\n" + strings.Repeat("x", MaxQueueDescriptionBytes-4)
	bad := []struct {
		name, body string
		status     int
		code       string
		target     string
	}{
		{"main", `{"name":"main"}`, 400, "reserved-queue-name", "queue:main"},
		{"all", `{"name":"all"}`, 400, "reserved-queue-name", "queue:all"},
		{"null", `{"name":"null"}`, 400, "reserved-queue-name", "queue:null"},
		{"upper case", `{"name":"Large"}`, 400, "invalid-body", "NULL"},
		{"empty name", `{"name":""}`, 400, "invalid-body", "NULL"},
		{"long name", `{"name":"` + strings.Repeat("a", 65) + `"}`, 400, "invalid-body", "NULL"},
		{"no name", `{"description":"x"}`, 400, "invalid-body", "NULL"},
		{"null name", `{"name":null}`, 400, "invalid-body", "NULL"},
		{"null description", `{"name":"q1","description":null}`, 400, "invalid-body", "NULL"},
		{"unknown field", `{"name":"q1","locked":false}`, 400, "invalid-body", "NULL"},
		{"key case", `{"Name":"q1"}`, 400, "invalid-body", "NULL"},
		{"not an object", `["q1"]`, 400, "invalid-body", "NULL"},
		{"empty body", ``, 400, "invalid-body", "NULL"},
		{"description NUL", `{"name":"q1","description":"a\u0000"}`, 400, "invalid-body", "queue:q1"},
		{"description C0", `{"name":"q1","description":"a\u001b"}`, 400, "invalid-body", "queue:q1"},
		{"description C1", `{"name":"q1","description":"a\u0085"}`, 400, "invalid-body", "queue:q1"},
		{"description DEL", `{"name":"q1","description":"a\u007f"}`, 400, "invalid-body", "queue:q1"},
		{"description CR", `{"name":"q1","description":"a\rb"}`, 400, "invalid-body", "queue:q1"},
		{"description long", `{"name":"q1","description":"` + strings.Repeat("x", MaxQueueDescriptionBytes+1) + `"}`,
			400, "invalid-body", "queue:q1"},
		{"declared in file", `{"name":"declq"}`, 409, "declared-in-config", "queue:declq"},
		{"declared row", `{"name":"rowdecl"}`, 409, "declared-in-config", "queue:rowdecl"},
	}
	for mode, h := range hs {
		for _, tc := range bad {
			before := e.audits(t, "queue.create")
			wantCode(t, mode, do(h, "POST", path, tc.body, authBearer), tc.status, tc.code)
			rows := e.audits(t, "queue.create")
			if len(rows) != len(before)+1 {
				t.Fatalf("%s %s: %d audit rows", mode, tc.name, len(rows)-len(before))
			}
			if r := rows[len(rows)-1]; r.Result != "failed" || r.Details["code"] != tc.code || r.target() != tc.target {
				t.Fatalf("%s %s: audit row %+v target %s", mode, tc.name, r, r.target())
			}
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name NOT IN ('main', 'rowdecl')`); n != 0 {
		t.Fatalf("%d queues after refused creates", n)
	}

	w := do(hs["strict"], "POST", path, `{"name":"large","description":"`+strings.ReplaceAll(strings.ReplaceAll(desc1024, "\t", `\t`), "\n", `\n`)+`"}`, authBearer)
	if w.Code != http.StatusCreated || w.Body.Len() != 0 || w.Header().Get("Location") != "/system/v1/queues/large" {
		t.Fatalf("create: %d %q Location %q", w.Code, w.Body.String(), w.Header().Get("Location"))
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name = 'large' AND locked AND NOT declared
   AND description = $1`, desc1024); n != 1 {
		t.Fatal("the new queue row is not locked, or has another description")
	}
	r := e.lastAudit(t, "queue.create")
	if r.Result != "ok" || r.target() != "queue:large" || r.Actor != "server-secret" || r.Details["locked"] != true ||
		r.Details["description"] != desc1024 || len(r.Details) != 2 {
		t.Fatalf("ok row %+v", r)
	}
	if w := do(hs["ee"], "POST", path, `{"name":"small"}`, authPlain); w.Code != http.StatusCreated {
		t.Fatalf("create without description: %d %s", w.Code, w.Body.String())
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name = 'small' AND locked AND description = ''`); n != 1 {
		t.Fatal("small: row")
	}
	for mode, h := range hs {
		wantCode(t, mode, do(h, "POST", path, `{"name":"large"}`, authBearer), 409, "queue-exists")
	}
}

// EE-125, Spec 7.3.3 updateWorkerQueue: the path rules (reserved-queue-name,
// invalid-parameter), the body needs description or locked, an empty
// description clears it, 404 queue-not-found, 409 declared-in-config for a
// declared row and for a name that the file declares (Spec 4.8.4); 204;
// the audit row ok holds only the changed fields, {} for a call that
// changes nothing (Spec 8.3).
func TestUpdateWorkerQueue(t *testing.T) {
	e := newEnv(t)
	e.queue(t, "q1", "old", true, false)
	e.queue(t, "rowdecl", "", true, true)
	e.queue(t, declQueue, "", true, false) // declared only in the file: the reconcile has not run
	hs := e.declaredHandlers()
	bad := []struct {
		name, path, body string
		status           int
		code, target     string
	}{
		{"main", "main", `{"locked":false}`, 400, "reserved-queue-name", "queue:main"},
		{"all", "all", `{"locked":false}`, 400, "reserved-queue-name", "queue:all"},
		{"null", "null", `{"locked":false}`, 400, "reserved-queue-name", "queue:null"},
		{"upper case", "Q1", `{"locked":false}`, 400, "invalid-parameter", "NULL"},
		{"space", "a%20b", `{"locked":false}`, 400, "invalid-parameter", "NULL"},
		{"long", strings.Repeat("a", 65), `{"locked":false}`, 400, "invalid-parameter", "NULL"},
		{"empty object", "q1", `{}`, 400, "invalid-body", "queue:q1"},
		{"unknown field", "q1", `{"name":"x"}`, 400, "invalid-body", "queue:q1"},
		{"null locked", "q1", `{"locked":null}`, 400, "invalid-body", "queue:q1"},
		{"string locked", "q1", `{"locked":"false"}`, 400, "invalid-body", "queue:q1"},
		{"control", "q1", `{"description":"a\u0007"}`, 400, "invalid-body", "queue:q1"},
		{"unknown queue", "nothing", `{"locked":false}`, 404, "queue-not-found", "queue:nothing"},
		{"declared row", "rowdecl", `{"locked":false}`, 409, "declared-in-config", "queue:rowdecl"},
		{"declared in file", declQueue, `{"description":"x"}`, 409, "declared-in-config", "queue:declq"},
	}
	for mode, h := range hs {
		for _, tc := range bad {
			wantCode(t, mode, do(h, "PATCH", "/system/v1/queues/"+tc.path, tc.body, authBearer), tc.status, tc.code)
			if r := e.lastAudit(t, "queue.update"); r.Result != "failed" || r.Details["code"] != tc.code || r.target() != tc.target {
				t.Fatalf("%s %s: audit row %+v target %s", mode, tc.name, r, r.target())
			}
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name = $1 AND locked AND description = ''`, declQueue); n != 1 {
		t.Fatal("a refused update changed the declared queue")
	}
	steps := []struct {
		body        string
		desc        string
		locked      bool
		wantDetails map[string]any
	}{
		{`{"description":"new"}`, "new", true, map[string]any{"description": "new"}},
		{`{"description":"new","locked":true}`, "new", true, map[string]any{}},
		{`{"locked":false}`, "new", false, map[string]any{"locked": false}},
		{`{"description":""}`, "", false, map[string]any{"description": ""}},
		{`{"description":"tab\tand\nline","locked":true}`, "tab\tand\nline", true,
			map[string]any{"description": "tab\tand\nline", "locked": true}},
	}
	for i, s := range steps {
		h := hs["strict"]
		if i%2 == 1 {
			h = hs["ee"]
		}
		w := do(h, "PATCH", "/system/v1/queues/q1", s.body, authBearer)
		if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("step %d: %d %s", i, w.Code, w.Body.String())
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name = 'q1' AND description = $1 AND locked = $2`,
			s.desc, s.locked); n != 1 {
			t.Fatalf("step %d: row", i)
		}
		r := e.lastAudit(t, "queue.update")
		if r.Result != "ok" || r.target() != "queue:q1" || len(r.Details) != len(s.wantDetails) {
			t.Fatalf("step %d: audit row %+v", i, r)
		}
		for k, v := range s.wantDetails {
			if r.Details[k] != v {
				t.Fatalf("step %d: details %v, want %v", i, r.Details, s.wantDetails)
			}
		}
	}
}

// EE-126, Spec 7.3.3 deleteWorkerQueue, Spec 4.8.3 (U-21): the four
// conditions in their order (locked, assigned, in use, declared), each a
// 409 with the reason rule of Spec 7.2; 404 queue-not-found; the reserved
// path; 204 and the audit row ok with details {}.
//
// The case queue-in-use cannot be seeded: the effective queue of a pending
// entry other than main comes from an assignment, which the check
// queue-assigned finds first (Spec 7.3.3; CT-04 does not seed it either).
func TestDeleteWorkerQueue(t *testing.T) {
	e := newEnv(t)
	_, repo := e.Repo(t, "coderpunch/a")
	e.queue(t, "all4", "", true, true) // locked, assigned, pending, declared
	e.assignment(t, "repo", "coderpunch/a", "all4", false)
	e.pendingJob(t, repo, 10, time.Now())
	e.queue(t, "assigned", "", false, true)
	e.assignment(t, "org", "coderpunch", "assigned", false)
	e.queue(t, "rowdecl", "", false, true)
	e.queue(t, declQueue, "", false, false)
	e.queue(t, "gone1", "", false, false)
	e.queue(t, "gone2", "", false, false)
	hs := e.declaredHandlers()
	bad := []struct {
		path   string
		status int
		code   string
	}{
		{"main", 400, "reserved-queue-name"},
		{"all", 400, "reserved-queue-name"},
		{"null", 400, "reserved-queue-name"},
		{"Bad", 400, "invalid-parameter"},
		{"nothing", 404, "queue-not-found"},
		{"all4", 409, "queue-locked"},
		{"assigned", 409, "queue-assigned"},
		{"rowdecl", 409, "declared-in-config"},
		{declQueue, 409, "declared-in-config"},
	}
	for mode, h := range hs {
		for _, tc := range bad {
			wantCode(t, mode, do(h, "DELETE", "/system/v1/queues/"+tc.path, "", authBearer), tc.status, tc.code)
			r := e.lastAudit(t, "queue.delete")
			if r.Result != "failed" || r.Details["code"] != tc.code || (tc.code != "invalid-parameter" && r.target() != "queue:"+tc.path) {
				t.Fatalf("%s %s: audit row %+v", mode, tc.path, r)
			}
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue`); n != 7 {
		t.Fatalf("%d queues after refused deletes", n)
	}
	for i, name := range []string{"gone1", "gone2"} {
		h := hs["strict"]
		if i == 1 {
			h = hs["ee"]
		}
		if w := do(h, "DELETE", "/system/v1/queues/"+name, "", authBearer); w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if r := e.lastAudit(t, "queue.delete"); r.Result != "ok" || r.target() != "queue:"+name || len(r.Details) != 0 {
			t.Fatalf("%s: audit row %+v", name, r)
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name IN ('gone1', 'gone2')`); n != 0 {
		t.Fatal("the deleted queues still exist")
	}
	wantCode(t, "strict", do(hs["strict"], "DELETE", "/system/v1/queues/gone1", "", authBearer), 404, "queue-not-found")
}

// EE-127 and EE-128, Spec 7.3.3 assignOrgQueue and clearOrgQueue, Spec
// 4.8.2: the check order (body, path, organization, queue, declared
// assignment, exec pool), the OA message of a refused queue value, a
// removed organization stays assignable, the org path forms of Spec 7.2,
// 204 also without an assignment, the routing fallback, the audit rows with
// the target org:<stored name> and queue only when it changed (Spec 8.3).
func TestOrgQueueAssignment(t *testing.T) {
	e := newEnv(t)
	orgID, repo := e.Repo(t, "CoderPunch/a")
	removedOrg, _ := e.Repo(t, "oldorg/x")
	e.Exec(t, `UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, removedOrg)
	e.Exec(t, `INSERT INTO plumbline.org (tenant_id, platform_key, name) VALUES ('default', 'g1', 'group/sub')`)
	e.Exec(t, `INSERT INTO plumbline.org (tenant_id, platform_key, name) VALUES ('default', 'd1', 'declorg')`)
	e.Exec(t, `INSERT INTO plumbline.org (tenant_id, platform_key, name) VALUES ('default', 'r1', 'rowdeclorg')`)
	e.queue(t, "large", "", true, false)
	e.queue(t, "small", "", true, false)
	e.queue(t, declQueue, "", true, true)
	e.queue(t, execQueue, "", true, true)
	e.assignment(t, "org", "rowdeclorg", "small", true)
	hs := e.declaredHandlers()
	_ = orgID

	bad := []struct {
		name, path, body string
		status           int
		code, msg        string
		target           string
	}{
		{"body first", "-", `{"queue":"main"}`, 400, "reserved-queue-name", MessageOrgQueueValue, "NULL"},
		{"main", "coderpunch", `{"queue":"main"}`, 400, "reserved-queue-name", MessageOrgQueueValue, "org:CoderPunch"},
		{"all", "coderpunch", `{"queue":"all"}`, 400, "reserved-queue-name", MessageOrgQueueValue, "org:CoderPunch"},
		{"null", "coderpunch", `{"queue":"null"}`, 400, "reserved-queue-name", MessageOrgQueueValue, "org:CoderPunch"},
		{"pattern", "coderpunch", `{"queue":"Large"}`, 400, "invalid-body", MessageOrgQueueValue, "org:CoderPunch"},
		{"no queue", "coderpunch", `{}`, 400, "invalid-body", MessageOrgQueueValue, "org:CoderPunch"},
		{"null queue", "coderpunch", `{"queue":null}`, 400, "invalid-body", "", "org:CoderPunch"},
		{"unknown field", "coderpunch", `{"queue":"large","x":1}`, 400, "invalid-body", "", "org:CoderPunch"},
		{"dash org", "-", `{"queue":"large"}`, 400, "invalid-org-repo", "", "NULL"},
		{"empty segment", "a//b", `{"queue":"large"}`, 400, "invalid-org-repo", "", "NULL"},
		{"unknown org", "nothing", `{"queue":"large"}`, 404, "org-not-found", "", "org:nothing"},
		{"unknown queue", "coderpunch", `{"queue":"nothing"}`, 404, "queue-not-found", "", "org:CoderPunch"},
		{"declared in file", "DECLORG", `{"queue":"large"}`, 409, "declared-in-config", "", "org:declorg"},
		{"declared row", "rowdeclorg", `{"queue":"large"}`, 409, "declared-in-config", "", "org:rowdeclorg"},
		{"exec pool", "coderpunch", `{"queue":"execq"}`, 409, "exec-pool-queue", "", "org:CoderPunch"},
	}
	for mode, h := range hs {
		for _, tc := range bad {
			b := wantCode(t, mode, do(h, "PATCH", "/system/v1/orgs/"+tc.path+"/queue", tc.body, authBearer), tc.status, tc.code)
			if tc.msg != "" && b.Message != tc.msg {
				t.Fatalf("%s %s: message %q", mode, tc.name, b.Message)
			}
			if r := e.lastAudit(t, "assignment.set"); r.Result != "failed" || r.Details["code"] != tc.code || r.target() != tc.target {
				t.Fatalf("%s %s: audit row %+v target %s", mode, tc.name, r, r.target())
			}
		}
	}
	if got := e.assignments(t); !slices.Equal(got, []string{"org:rowdeclorg=small"}) {
		t.Fatalf("assignments after refused calls: %v", got)
	}

	steps := []struct {
		method, path, body string
		assignments        []string
		action             string
		details            map[string]any
		target             string
	}{
		{"PATCH", "coderpunch", `{"queue":"large"}`, []string{"org:coderpunch=large", "org:rowdeclorg=small"},
			"assignment.set", map[string]any{"queue": "large"}, "org:CoderPunch"},
		{"PATCH", "CODERPUNCH", `{"queue":"large"}`, []string{"org:coderpunch=large", "org:rowdeclorg=small"},
			"assignment.set", map[string]any{}, "org:CoderPunch"},
		{"PATCH", "coderpunch", `{"queue":"small"}`, []string{"org:coderpunch=small", "org:rowdeclorg=small"},
			"assignment.set", map[string]any{"queue": "small"}, "org:CoderPunch"},
		{"PATCH", "oldorg", `{"queue":"large"}`, []string{"org:coderpunch=small", "org:oldorg=large", "org:rowdeclorg=small"},
			"assignment.set", map[string]any{"queue": "large"}, "org:oldorg"},
		// Spec 7.2 org rules 1 and 2: the %2F form and the literal form.
		{"PATCH", "group%2Fsub", `{"queue":"large"}`,
			[]string{"org:coderpunch=small", "org:group/sub=large", "org:oldorg=large", "org:rowdeclorg=small"},
			"assignment.set", map[string]any{"queue": "large"}, "org:group/sub"},
		{"DELETE", "group/sub", ``, []string{"org:coderpunch=small", "org:oldorg=large", "org:rowdeclorg=small"},
			"assignment.clear", map[string]any{"queue": "large"}, "org:group/sub"},
		{"DELETE", "group/sub", ``, []string{"org:coderpunch=small", "org:oldorg=large", "org:rowdeclorg=small"},
			"assignment.clear", map[string]any{}, "org:group/sub"},
		{"DELETE", "coderpunch", ``, []string{"org:oldorg=large", "org:rowdeclorg=small"},
			"assignment.clear", map[string]any{"queue": "small"}, "org:CoderPunch"},
	}
	for i, s := range steps {
		h := hs["strict"]
		if i%2 == 1 {
			h = hs["ee"]
		}
		w := do(h, s.method, "/system/v1/orgs/"+s.path+"/queue", s.body, authBearer)
		if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("step %d: %d %s", i, w.Code, w.Body.String())
		}
		if got := e.assignments(t); !slices.Equal(got, s.assignments) {
			t.Fatalf("step %d: assignments %v, want %v", i, got, s.assignments)
		}
		r := e.lastAudit(t, s.action)
		if r.Result != "ok" || r.target() != s.target || len(r.Details) != len(s.details) || (len(s.details) > 0 && r.Details["queue"] != s.details["queue"]) {
			t.Fatalf("step %d: audit row %+v target %s", i, r, r.target())
		}
		if i == 0 && e.effectiveQueue(t, repo) != "large" {
			t.Fatal("the organization assignment does not route the repository")
		}
	}
	if q := e.effectiveQueue(t, repo); q != "main" {
		t.Fatalf("after the clear the effective queue is %s, want main", q)
	}
	for mode, h := range hs {
		for _, tc := range []struct {
			path, code string
			status     int
		}{
			{"-", "invalid-org-repo", 400}, {"nothing", "org-not-found", 404},
			{"declorg", "declared-in-config", 409}, {"rowdeclorg", "declared-in-config", 409},
		} {
			wantCode(t, mode, do(h, "DELETE", "/system/v1/orgs/"+tc.path+"/queue", "", authBearer), tc.status, tc.code)
			if r := e.lastAudit(t, "assignment.clear"); r.Result != "failed" || r.Details["code"] != tc.code {
				t.Fatalf("%s clear %s: audit row %+v", mode, tc.path, r)
			}
		}
	}
	if got := e.assignments(t); !slices.Equal(got, []string{"org:oldorg=large", "org:rowdeclorg=small"}) {
		t.Fatalf("a refused clear changed the assignments: %v", got)
	}
}

// EE-129 and EE-130, Spec 7.3.3 assignRepoQueue and clearRepoQueue, Spec
// 4.8.2: main is an explicit assignment (not a clear), all and null get
// the OA message, a repository without a row or with removed_at gets 404
// repo-not-installed, the check order, the routing fallback to the
// organization assignment and then main, and the audit rows (Spec 8.3).
func TestRepoQueueAssignment(t *testing.T) {
	e := newEnv(t)
	_, repo := e.Repo(t, "coderpunch/H3xinfra")
	_, gone := e.Repo(t, "coderpunch/gone")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, gone)
	e.Repo(t, "coderpunch/declrepo")
	_, rowDecl := e.Repo(t, "coderpunch/rowdecl")
	e.queue(t, "large", "", true, false)
	e.queue(t, "orgq", "", true, false)
	e.queue(t, declQueue, "", true, true)
	e.queue(t, execQueue, "", true, true)
	e.assignment(t, "repo", "coderpunch/rowdecl", "large", true)
	e.assignment(t, "org", "coderpunch", "orgq", false)
	hs := e.declaredHandlers()
	_ = rowDecl

	bad := []struct {
		name, path, body string
		status           int
		code, msg        string
		target           string
	}{
		{"body first", "coderpunch", `{"queue":"all"}`, 400, "reserved-queue-name", repoQueueReserved("all"), "NULL"},
		{"all", "coderpunch/h3xinfra", `{"queue":"all"}`, 400, "reserved-queue-name", repoQueueReserved("all"),
			"repo:coderpunch/H3xinfra"},
		{"null", "coderpunch/h3xinfra", `{"queue":"null"}`, 400, "reserved-queue-name", repoQueueReserved("null"),
			"repo:coderpunch/H3xinfra"},
		{"pattern", "coderpunch/h3xinfra", `{"queue":"a b"}`, 400, "invalid-body", MessageRepoQueueValue,
			"repo:coderpunch/H3xinfra"},
		{"no queue", "coderpunch/h3xinfra", `{"other":"x"}`, 400, "invalid-body", "", "repo:coderpunch/H3xinfra"},
		{"one segment", "coderpunch", `{"queue":"large"}`, 400, "invalid-org-repo", "", "NULL"},
		{"dash segment", "coderpunch/-", `{"queue":"large"}`, 400, "invalid-org-repo", "", "NULL"},
		{"unknown repo", "coderpunch/nothing", `{"queue":"large"}`, 404, "repo-not-installed", "", "repo:coderpunch/nothing"},
		{"removed repo", "CODERPUNCH/GONE", `{"queue":"large"}`, 404, "repo-not-installed", "", "repo:coderpunch/gone"},
		{"unknown queue", "coderpunch/h3xinfra", `{"queue":"nothing"}`, 404, "queue-not-found", "", "repo:coderpunch/H3xinfra"},
		{"declared in file", "coderpunch/declrepo", `{"queue":"large"}`, 409, "declared-in-config", "", "repo:coderpunch/declrepo"},
		{"declared row", "coderpunch/rowdecl", `{"queue":"main"}`, 409, "declared-in-config", "", "repo:coderpunch/rowdecl"},
		{"exec pool", "coderpunch/h3xinfra", `{"queue":"execq"}`, 409, "exec-pool-queue", "", "repo:coderpunch/H3xinfra"},
	}
	for mode, h := range hs {
		for _, tc := range bad {
			b := wantCode(t, mode, do(h, "PATCH", "/system/v1/repos/"+tc.path+"/queue", tc.body, authBearer), tc.status, tc.code)
			if tc.msg != "" && b.Message != tc.msg {
				t.Fatalf("%s %s: message %q", mode, tc.name, b.Message)
			}
			if r := e.lastAudit(t, "assignment.set"); r.Result != "failed" || r.Details["code"] != tc.code || r.target() != tc.target {
				t.Fatalf("%s %s: audit row %+v target %s", mode, tc.name, r, r.target())
			}
		}
	}
	base := []string{"org:coderpunch=orgq", "repo:coderpunch/rowdecl=large"}
	if got := e.assignments(t); !slices.Equal(got, base) {
		t.Fatalf("assignments after refused calls: %v", got)
	}
	if q := e.effectiveQueue(t, repo); q != "orgq" {
		t.Fatalf("effective queue %s, want the organization assignment", q)
	}
	steps := []struct {
		method, body string
		effective    string
		action       string
		details      map[string]any
	}{
		{"PATCH", `{"queue":"main"}`, "main", "assignment.set", map[string]any{"queue": "main"}},
		{"PATCH", `{"queue":"large"}`, "large", "assignment.set", map[string]any{"queue": "large"}},
		{"PATCH", `{"queue":"large"}`, "large", "assignment.set", map[string]any{}},
		{"DELETE", ``, "orgq", "assignment.clear", map[string]any{"queue": "large"}},
		{"DELETE", ``, "orgq", "assignment.clear", map[string]any{}},
	}
	for i, s := range steps {
		h := hs["strict"]
		if i%2 == 1 {
			h = hs["ee"]
		}
		w := do(h, s.method, "/system/v1/repos/coderpunch/h3xinfra/queue", s.body, authBearer)
		if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
			t.Fatalf("step %d: %d %s", i, w.Code, w.Body.String())
		}
		if q := e.effectiveQueue(t, repo); q != s.effective {
			t.Fatalf("step %d: effective queue %s, want %s", i, q, s.effective)
		}
		r := e.lastAudit(t, s.action)
		if r.Result != "ok" || r.target() != "repo:coderpunch/H3xinfra" || len(r.Details) != len(s.details) ||
			(len(s.details) > 0 && r.Details["queue"] != s.details["queue"]) {
			t.Fatalf("step %d: audit row %+v", i, r)
		}
	}
	// The organization fallback goes too: then main.
	if w := do(hs["strict"], "DELETE", "/system/v1/orgs/coderpunch/queue", "", authBearer); w.Code != http.StatusNoContent {
		t.Fatalf("clear org: %d", w.Code)
	}
	if q := e.effectiveQueue(t, repo); q != "main" {
		t.Fatalf("effective queue %s, want main", q)
	}
	for mode, h := range hs {
		for _, tc := range []struct {
			path, code string
			status     int
		}{
			{"coderpunch", "invalid-org-repo", 400}, {"coderpunch/nothing", "repo-not-installed", 404},
			{"coderpunch/gone", "repo-not-installed", 404}, {"coderpunch/declrepo", "declared-in-config", 409},
			{"coderpunch/rowdecl", "declared-in-config", 409},
		} {
			wantCode(t, mode, do(h, "DELETE", "/system/v1/repos/"+tc.path+"/queue", "", authBearer), tc.status, tc.code)
		}
	}
	if got := e.assignments(t); !slices.Equal(got, []string{"repo:coderpunch/rowdecl=large"}) {
		t.Fatalf("a refused clear changed the assignments: %v", got)
	}
}

// ST-19 (Spec 13.2; FR-JOBCFG-003, FR-QUEUE-011), Spec 4.8.2, Spec 11.5
// TM-23: an API assignment of a repository or an organization to a queue
// of a pool that allows commands gets 409 exec-pool-queue (machine code in
// reason only in strict mode), the assignment table does not change, and
// the call writes one audit row failed with the code.
func TestST19ExecPoolAssignment(t *testing.T) {
	e := newEnv(t)
	_, repo := e.Repo(t, "coderpunch/h3xinfra")
	e.queue(t, execQueue, "", true, true)
	hs := e.declaredHandlers()
	for mode, h := range hs {
		for _, tc := range []struct{ path, target string }{
			{"/system/v1/repos/coderpunch/h3xinfra/queue", "repo:coderpunch/h3xinfra"},
			{"/system/v1/orgs/coderpunch/queue", "org:coderpunch"},
		} {
			before := len(e.audits(t, "assignment.set"))
			wantCode(t, mode, do(h, "PATCH", tc.path, `{"queue":"execq"}`, authBearer), 409, "exec-pool-queue")
			rows := e.audits(t, "assignment.set")
			if len(rows) != before+1 {
				t.Fatalf("%s %s: %d new audit rows", mode, tc.path, len(rows)-before)
			}
			if r := rows[len(rows)-1]; r.Result != "failed" || r.Details["code"] != "exec-pool-queue" || r.target() != tc.target ||
				r.Details["queue"] != execQueue {
				t.Fatalf("%s %s: audit row %+v", mode, tc.path, r)
			}
		}
	}
	if got := e.assignments(t); len(got) != 0 {
		t.Fatalf("assignments %v after refused exec-pool assignments", got)
	}
	if q := e.effectiveQueue(t, repo); q != "main" {
		t.Fatalf("effective queue %s", q)
	}
}

// IN-09 evidence (Spec 13.2; NFR-GITOPS-001), Spec 4.8.4, Spec 7.3.3: the
// API refuses the change of each declared queue and assignment with 409
// declared-in-config: update, delete, assign and clear. "Declared" holds
// for a row with declared = true (after the reconcile of Spec 9.6) and for
// a name that only the loaded file declares (before the reconcile): the API
// fails closed. Nothing changes in the database.
func TestIN09DeclaredObjectsRefused(t *testing.T) {
	for _, reconciled := range []bool{true, false} {
		e := newEnv(t)
		e.Repo(t, "coderpunch/declrepo")
		e.Exec(t, `INSERT INTO plumbline.org (tenant_id, platform_key, name) VALUES ('default', 'd1', 'declorg')`)
		// Unlocked, so that the delete reaches the declared check.
		e.queue(t, declQueue, "", false, reconciled)
		e.queue(t, "other", "", true, false)
		e.assignment(t, "org", "declorg", declQueue, reconciled)
		e.assignment(t, "repo", "coderpunch/declrepo", declQueue, reconciled)
		before := e.assignments(t)
		for mode, h := range e.declaredHandlers() {
			for _, tc := range []struct{ method, path, body string }{
				{"PATCH", "/system/v1/queues/declq", `{"description":"changed"}`},
				{"PATCH", "/system/v1/queues/declq", `{"locked":true}`},
				{"PATCH", "/system/v1/orgs/declorg/queue", `{"queue":"other"}`},
				{"DELETE", "/system/v1/orgs/declorg/queue", ``},
				{"PATCH", "/system/v1/repos/coderpunch/declrepo/queue", `{"queue":"other"}`},
				{"DELETE", "/system/v1/repos/coderpunch/declrepo/queue", ``},
			} {
				wantCode(t, mode, do(h, tc.method, tc.path, tc.body, authBearer), 409, "declared-in-config")
			}
			// The delete of a declared queue that no assignment names.
			e.Exec(t, `DELETE FROM plumbline.queue_assignment`)
			wantCode(t, mode, do(h, "DELETE", "/system/v1/queues/declq", "", authBearer), 409, "declared-in-config")
			e.assignment(t, "org", "declorg", declQueue, reconciled)
			e.assignment(t, "repo", "coderpunch/declrepo", declQueue, reconciled)
			wantCode(t, mode, do(h, "POST", "/system/v1/queues", `{"name":"declq"}`, authBearer), 409, "declared-in-config")
		}
		if got := e.assignments(t); !slices.Equal(got, before) {
			t.Fatalf("reconciled=%v: assignments %v, want %v", reconciled, got, before)
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name = 'declq' AND description = '' AND NOT locked`); n != 1 {
			t.Fatalf("reconciled=%v: the declared queue changed", reconciled)
		}
		for _, r := range append(e.audits(t, "queue.update"), e.audits(t, "assignment.set")...) {
			if r.Result != "failed" || r.Details["code"] != "declared-in-config" {
				t.Fatalf("reconciled=%v: audit row %+v", reconciled, r)
			}
		}
	}
}

// Spec 8.3 audit catalogue, rule list: the target org:<org> uses the
// stored organization name when the row exists, the target
// repo:<org>/<repo> the stored repo.full_name, and the target is set
// before the error check, so that the denied row (403 before the handler)
// and the failed row of a body error (400 before the lookup) carry the
// stored name, as the ok row does. Without a row the target has the
// spelling of the request (M3 review finding SW-01).
func TestAssignmentTargetStoredName(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "CoderPunch/A")
	key := &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:3f9c0a7e5d1b2c48", ActorKind: "api-key",
		Grants: []auth.Grant{{Scope: auth.ScopeOrgWrite, Org: auth.Any}}}
	o := testOptions(e.API, testConfig("strict"))
	o.Authenticator = seamAuth{p: key}
	denied := New(o)
	for _, tc := range []struct{ method, path, action, target string }{
		{"PATCH", "/system/v1/orgs/coderpunch/queue", "assignment.set", "org:CoderPunch"},
		{"DELETE", "/system/v1/orgs/CODERPUNCH/queue", "assignment.clear", "org:CoderPunch"},
		{"PATCH", "/system/v1/orgs/nothing/queue", "assignment.set", "org:nothing"},
		{"PATCH", "/system/v1/repos/coderpunch/a/queue", "assignment.set", "repo:CoderPunch/A"},
		{"DELETE", "/system/v1/repos/CODERPUNCH/A/queue", "assignment.clear", "repo:CoderPunch/A"},
		{"DELETE", "/system/v1/repos/coderpunch/nothing/queue", "assignment.clear", "repo:coderpunch/nothing"},
	} {
		wantError(t, do(denied, tc.method, tc.path, `{"queue":"large"}`, "Bearer x"), 403, "")
		if r := e.lastAudit(t, tc.action); r.Result != "denied" || r.target() != tc.target {
			t.Fatalf("denied %s %s: audit row %+v target %s", tc.method, tc.path, r, r.target())
		}
	}
	for mode, h := range e.handlers() {
		for _, tc := range []struct{ path, body, code, target string }{
			{"/system/v1/orgs/coderpunch/queue", `{"queue":"main"}`, "reserved-queue-name", "org:CoderPunch"},
			{"/system/v1/orgs/CoderPunch/queue", `{"x":1}`, "invalid-body", "org:CoderPunch"},
			{"/system/v1/orgs/nothing/queue", `{"queue":"main"}`, "reserved-queue-name", "org:nothing"},
			{"/system/v1/repos/coderpunch/a/queue", `{"queue":"all"}`, "reserved-queue-name", "repo:CoderPunch/A"},
			{"/system/v1/repos/CODERPUNCH/A/queue", `{}`, "invalid-body", "repo:CoderPunch/A"},
			{"/system/v1/repos/coderpunch/nothing/queue", `{}`, "invalid-body", "repo:coderpunch/nothing"},
		} {
			wantCode(t, mode, do(h, "PATCH", tc.path, tc.body, authBearer), 400, tc.code)
			if r := e.lastAudit(t, "assignment.set"); r.Result != "failed" || r.Details["code"] != tc.code || r.target() != tc.target {
				t.Fatalf("%s %s: audit row %+v target %s", mode, tc.path, r, r.target())
			}
		}
	}
}
