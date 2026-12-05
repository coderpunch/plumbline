package oa

import (
	"encoding/json"
	"testing"

	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
)

// queueCases are the cases of the 8 worker queue operations (Spec 7.3.3,
// Spec 4.8; CT-04, M3 plan W9): each documented status, the 409 rows of
// Spec 7.11 (declared-in-config, exec-pool-queue, the machine code in
// reason in strict mode), and the state after each change: the effective
// queue of the view repo_effective_queue and the audit row (Spec 8.3).
func (s *suite) queueCases(t *testing.T) {
	sec, plain, _, _, _, _, _, _, _, _ := s.creds()
	ok, e, mode := s.hs.OK, s.e, string(s.mode)
	effective := func(t *testing.T, repo string) string {
		t.Helper()
		var qn string
		if err := e.Admin.QueryRow(t.Context(), `SELECT q.queue_name FROM plumbline.repo_effective_queue q
JOIN plumbline.repo r ON r.id = q.repo_id WHERE r.full_name = $1`, repo).Scan(&qn); err != nil {
			t.Fatal(err)
		}
		return qn
	}
	audits := func(t *testing.T, action, target string) int64 {
		t.Helper()
		return e.Int(t, `SELECT count(*) FROM plumbline.audit_log WHERE action = $1 AND target = $2 AND result = 'ok'`, action, target)
	}

	t.Run("listWorkerQueues", func(t *testing.T) {
		w := s.do(t, ok, sec, harness.Request{Op: "listWorkerQueues", Valid: true, Expect: 200})
		var list []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Locked      bool   `json:"locked"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		// Spec 4.8.1: main first with locked true and an empty description
		// (U-22, M3 critic addition C-3), then the names A to Z.
		if len(list) < 6 || list[0].Name != "main" || !list[0].Locked || list[0].Description != "" {
			t.Errorf("listWorkerQueues: %s", w.Body.String())
		}
		for i := 2; i < len(list); i++ {
			if list[i-1].Name > list[i].Name {
				t.Errorf("listWorkerQueues order: %q before %q (Spec 7.2: main first, then A to Z)", list[i-1].Name, list[i].Name)
			}
		}
		w = s.do(t, ok, plain, harness.Request{Op: "listWorkerQueues", Query: q("name", ctenv.QueueLocked, "name", "main"),
			Valid: true, Expect: 200})
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list) != 2 {
			t.Errorf("listWorkerQueues name filter: %s", w.Body.String())
		}
		s.do(t, ok, sec, harness.Request{Op: "listWorkerQueues", Query: q("name", "Bad Name!"), Expect: 400})
		s.authCases(t, harness.Request{Op: "listWorkerQueues", Valid: true}, true)
	})

	t.Run("createWorkerQueue", func(t *testing.T) {
		name := "ct-new-" + mode
		w := s.do(t, ok, sec, harness.Request{Op: "createWorkerQueue", Body: `{"name":"` + name + `","description":"made by CT-04"}`,
			Valid: true, Expect: 201})
		if header(w, "Location") == "" {
			t.Errorf("createWorkerQueue 201 without Location (Spec 7.3.1 row 12)")
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name = $1 AND locked AND NOT declared`, name); n != 1 {
			t.Errorf("the new queue must have locked true and declared false (Spec 7.3.1 row 12): %d rows", n)
		}
		if audits(t, "queue.create", "queue:"+name) != 1 {
			t.Errorf("no audit row queue.create for %s (Spec 8.3)", name)
		}
		s.do(t, ok, sec, harness.Request{Op: "createWorkerQueue", Body: `{"description":"x"}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "createWorkerQueue", Body: `{"name":"` + name + `","x":1}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "createWorkerQueue", Body: `{"name":"Bad Name"}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "createWorkerQueue", Body: `{"name":"` + ctenv.QueueLocked + `"}`, Valid: true, Expect: 409})
		s.do(t, ok, sec, harness.Request{Op: "createWorkerQueue", Body: `{"name":"` + ctenv.QueueDeclared + `"}`, Valid: true, Expect: 409})
		s.authCases(t, harness.Request{Op: "createWorkerQueue", Body: `{"name":"ct-auth-` + mode + `"}`, Valid: true}, true)
	})

	t.Run("updateWorkerQueue", func(t *testing.T) {
		qn := e.NewQueue(t, "ct-upd")
		s.do(t, ok, sec, harness.Request{Op: "updateWorkerQueue", Path: p("queueName", qn), Body: `{"description":"changed","locked":true}`,
			Valid: true, Expect: 204})
		if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name = $1 AND locked AND description = 'changed'`, qn); n != 1 {
			t.Errorf("updateWorkerQueue did not change %s", qn)
		}
		if audits(t, "queue.update", "queue:"+qn) != 1 {
			t.Errorf("no audit row queue.update for %s (Spec 8.3)", qn)
		}
		s.do(t, ok, sec, harness.Request{Op: "updateWorkerQueue", Path: p("queueName", qn), Body: `{}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "updateWorkerQueue", Path: p("queueName", qn), Body: `{"locked":"yes"}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "updateWorkerQueue", Path: p("queueName", "ct-missing"), Body: `{"locked":false}`,
			Valid: true, Expect: 404})
		// Spec 7.11: 409 declared-in-config for a declared queue (Both).
		s.do(t, ok, sec, harness.Request{Op: "updateWorkerQueue", Path: p("queueName", ctenv.QueueDeclared), Body: `{"locked":true}`,
			Valid: true, Expect: 409})
		s.authCases(t, harness.Request{Op: "updateWorkerQueue", Path: p("queueName", qn), Body: `{"locked":false}`, Valid: true}, true)
	})

	t.Run("deleteWorkerQueue", func(t *testing.T) {
		qn := e.NewQueue(t, "ct-del")
		s.do(t, ok, sec, harness.Request{Op: "deleteWorkerQueue", Path: p("queueName", qn), Valid: true, Expect: 204})
		if n := e.Int(t, `SELECT count(*) FROM plumbline.worker_queue WHERE name = $1`, qn); n != 0 {
			t.Errorf("deleteWorkerQueue left %s", qn)
		}
		if audits(t, "queue.delete", "queue:"+qn) != 1 {
			t.Errorf("no audit row queue.delete for %s (Spec 8.3)", qn)
		}
		s.do(t, ok, sec, harness.Request{Op: "deleteWorkerQueue", Path: p("queueName", "main"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "deleteWorkerQueue", Path: p("queueName", "ct-missing"), Valid: true, Expect: 404})
		// Spec 7.3.3 order: locked, assigned, in-use, declared (U-21).
		for qn, code := range map[string]string{ctenv.QueueLocked: "queue-locked", ctenv.QueueAssigned: "queue-assigned"} {
			w := s.do(t, ok, sec, harness.Request{Op: "deleteWorkerQueue", Path: p("queueName", qn), Valid: true, Expect: 409})
			if !contains(w, `"plumblineCode":"`+code+`"`) {
				t.Errorf("deleteWorkerQueue %s: %s, want %s", qn, w.Body.String(), code)
			}
		}
		s.authCases(t, harness.Request{Op: "deleteWorkerQueue", Path: p("queueName", ctenv.QueueOpen), Valid: true}, true)
	})

	t.Run("assignOrgQueue", func(t *testing.T) {
		s.do(t, ok, sec, harness.Request{Op: "assignOrgQueue", Path: p("org", "bulk"), Body: `{"queue":"` + ctenv.QueueOpen + `"}`,
			Valid: true, Expect: 204})
		if got := effective(t, "bulk/r000"); got != ctenv.QueueOpen {
			t.Errorf("effective queue of bulk/r000 after the org assignment: %q (Spec 4.8)", got)
		}
		if audits(t, "assignment.set", "org:bulk") < 1 {
			t.Errorf("no audit row assignment.set for org:bulk (Spec 8.3)")
		}
		s.do(t, ok, sec, harness.Request{Op: "assignOrgQueue", Path: p("org", "bulk"), Body: `{"queue":"` + ctenv.QueueOpen + `","x":1}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "assignOrgQueue", Path: p("org", "bulk"), Body: `{"queue":"main"}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "assignOrgQueue", Path: p("org", "-"), Body: `{"queue":"` + ctenv.QueueOpen + `"}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "assignOrgQueue", Path: p("org", "nope-org"), Body: `{"queue":"` + ctenv.QueueOpen + `"}`,
			Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "assignOrgQueue", Path: p("org", "bulk"), Body: `{"queue":"ct-missing"}`,
			Valid: true, Expect: 404})
		// Spec 7.11 rows: declared-in-config and exec-pool-queue (Both).
		s.do(t, ok, sec, harness.Request{Op: "assignOrgQueue", Path: p("org", ctenv.OrgDeclared), Body: `{"queue":"` + ctenv.QueueOpen + `"}`,
			Valid: true, Expect: 409})
		s.do(t, ok, sec, harness.Request{Op: "assignOrgQueue", Path: p("org", "bulk"), Body: `{"queue":"` + ctenv.QueueExec + `"}`,
			Valid: true, Expect: 409})
		s.authCases(t, harness.Request{Op: "assignOrgQueue", Path: p("org", "bulk"), Body: `{"queue":"` + ctenv.QueueOpen + `"}`, Valid: true}, true)
	})

	t.Run("clearOrgQueue", func(t *testing.T) {
		s.do(t, ok, sec, harness.Request{Op: "clearOrgQueue", Path: p("org", "bulk"), Valid: true, Expect: 204})
		if got := effective(t, "bulk/r000"); got != "main" {
			t.Errorf("effective queue of bulk/r000 after the clear: %q, want main (Spec 7.3.1 row 18)", got)
		}
		// Spec 7.3.1 row 16: 204 also without an assignment.
		s.do(t, ok, sec, harness.Request{Op: "clearOrgQueue", Path: p("org", "bulk"), Valid: true, Expect: 204})
		s.do(t, ok, sec, harness.Request{Op: "clearOrgQueue", Path: p("org", "-"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "clearOrgQueue", Path: p("org", "nope-org"), Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "clearOrgQueue", Path: p("org", ctenv.OrgDeclared), Valid: true, Expect: 409})
		s.authCases(t, harness.Request{Op: "clearOrgQueue", Path: p("org", "bulk"), Valid: true}, true)
	})

	t.Run("assignRepoQueue", func(t *testing.T) {
		repo := "coderpunch/assign-" + mode
		s.do(t, ok, sec, harness.Request{Op: "assignRepoQueue", Path: p("orgRepo", repo), Body: `{"queue":"` + ctenv.QueueOpen + `"}`,
			Valid: true, Expect: 204})
		if got := effective(t, repo); got != ctenv.QueueOpen {
			t.Errorf("effective queue of %s: %q", repo, got)
		}
		// Spec 7.3.1 row 17: main is a valid queue of a repository.
		s.do(t, ok, sec, harness.Request{Op: "assignRepoQueue", Path: p("orgRepo", repo), Body: `{"queue":"main"}`, Valid: true, Expect: 204})
		if audits(t, "assignment.set", "repo:"+repo) != 2 {
			t.Errorf("audit rows assignment.set for repo:%s (Spec 8.3)", repo)
		}
		s.do(t, ok, sec, harness.Request{Op: "assignRepoQueue", Path: p("orgRepo", repo), Body: `{}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "assignRepoQueue", Path: p("orgRepo", "coderpunch"), Body: `{"queue":"main"}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "assignRepoQueue", Path: p("orgRepo", "coderpunch/nothing"), Body: `{"queue":"main"}`,
			Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "assignRepoQueue", Path: p("orgRepo", ctenv.RepoDeclared), Body: `{"queue":"main"}`,
			Valid: true, Expect: 409})
		s.do(t, ok, sec, harness.Request{Op: "assignRepoQueue", Path: p("orgRepo", repo), Body: `{"queue":"` + ctenv.QueueExec + `"}`,
			Valid: true, Expect: 409})
		s.authCases(t, harness.Request{Op: "assignRepoQueue", Path: p("orgRepo", repo), Body: `{"queue":"main"}`, Valid: true}, true)
	})

	t.Run("clearRepoQueue", func(t *testing.T) {
		repo := "coderpunch/assign-" + mode
		s.do(t, ok, sec, harness.Request{Op: "clearRepoQueue", Path: p("orgRepo", repo), Valid: true, Expect: 204})
		if got := effective(t, repo); got != "main" {
			t.Errorf("effective queue of %s after the clear: %q, want main", repo, got)
		}
		if audits(t, "assignment.clear", "repo:"+repo) != 1 {
			t.Errorf("no audit row assignment.clear for repo:%s (Spec 8.3)", repo)
		}
		s.do(t, ok, sec, harness.Request{Op: "clearRepoQueue", Path: p("orgRepo", "coderpunch"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "clearRepoQueue", Path: p("orgRepo", "coderpunch/nothing"), Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "clearRepoQueue", Path: p("orgRepo", ctenv.RepoDeclared), Valid: true, Expect: 409})
		s.authCases(t, harness.Request{Op: "clearRepoQueue", Path: p("orgRepo", repo), Valid: true}, true)
	})
}
