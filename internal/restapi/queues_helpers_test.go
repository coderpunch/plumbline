package restapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Test helpers of the G2 tests (worker queues, purge, row 19; M3 critic
// addition C-11: each group has its own helpers file).

// checkAuthz is an Authorizer of the M3 seam: check decides each Check; the
// filters are those of StaticAuthorizer.
type checkAuthz struct {
	auth.StaticAuthorizer
	check func(p *auth.Principal, req auth.Requirement) error
}

func (f checkAuthz) Check(_ context.Context, p *auth.Principal, req auth.Requirement) error {
	return f.check(p, req)
}

// The declared objects of the queue tests (Spec 4.8.4, Spec 9.6): the file
// declares the queues declq and execq, the organization assignment
// declorg -> declq and the repository assignment coderpunch/declrepo ->
// declq. The pool exec allows commands and serves execq (Spec 4.8.5, TM-23).
const (
	declQueue = "declq"
	execQueue = "execq"
)

// declaredConfig is testConfig(mode) with the declared objects above.
func declaredConfig(mode string) *config.Config {
	cfg := testConfig(mode)
	cfg.Queues = []config.Queue{{Name: declQueue, Locked: true}, {Name: execQueue, Locked: true}}
	cfg.Assignments = config.Assignments{
		Orgs:  map[string]string{"DeclOrg": declQueue},
		Repos: map[string]string{"coderpunch/DeclRepo": declQueue},
	}
	cfg.Pools = append(cfg.Pools, config.Pool{Name: "exec", Image: testImage, Queues: []string{execQueue},
		RenovateConfig: config.RenovateConfig{"allowedCommands": []any{"^make$"}}})
	return cfg
}

// declaredHandlers are the handlers of both modes with declaredConfig.
func (e *env) declaredHandlers() map[string]http.Handler {
	out := map[string]http.Handler{}
	for _, mode := range []string{"strict", "ee"} {
		out[mode] = New(testOptions(e.API, declaredConfig(mode)))
	}
	return out
}

// queue inserts a worker queue row.
func (e *env) queue(t *testing.T, name, desc string, locked, declared bool) {
	t.Helper()
	e.Exec(t, `INSERT INTO plumbline.worker_queue (name, description, locked, declared) VALUES ($1, $2, $3, $4)`,
		name, desc, locked, declared)
}

// assignment inserts a queue_assignment row (target in lower case).
func (e *env) assignment(t *testing.T, scope, target, queue string, declared bool) {
	t.Helper()
	e.Exec(t, `INSERT INTO plumbline.queue_assignment (scope, target, queue_name, declared) VALUES ($1, $2, $3, $4)`,
		scope, target, queue, declared)
}

// assignments returns the queue_assignment rows as "scope:target=queue".
func (e *env) assignments(t *testing.T) []string {
	t.Helper()
	rows, err := e.Admin.Query(context.Background(),
		`SELECT scope || ':' || target || '=' || queue_name FROM plumbline.queue_assignment ORDER BY scope, target`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// effectiveQueue is repo_effective_queue.queue_name of a repository.
func (e *env) effectiveQueue(t *testing.T, repoID int64) string {
	t.Helper()
	var q string
	if err := e.Admin.QueryRow(context.Background(),
		`SELECT queue_name FROM plumbline.repo_effective_queue WHERE repo_id = $1`, repoID).Scan(&q); err != nil {
		t.Fatal(err)
	}
	return q
}

// target returns the target of an audit row, "NULL" for none.
func (a auditRow) target() string {
	if a.Target == nil {
		return "NULL"
	}
	return *a.Target
}

// lastAudit returns the newest audit row of action.
func (e *env) lastAudit(t *testing.T, action string) auditRow {
	t.Helper()
	rows := e.audits(t, action)
	if len(rows) == 0 {
		t.Fatalf("no audit row %s", action)
	}
	return rows[len(rows)-1]
}

// wantCode checks the error answer of a queue operation in mode (Spec
// 7.2): status and plumblineCode; reason is the machine code for a 409 in
// strict mode, Conflict for a 409 in ee mode, else the HTTP reason phrase.
func wantCode(t *testing.T, mode string, w *httptest.ResponseRecorder, status int, code string) errBody {
	t.Helper()
	b := wantError(t, w, status, code)
	want := http.StatusText(status)
	if status == http.StatusConflict && mode == "strict" {
		want = code
	}
	if b.Reason != want {
		t.Fatalf("%s: reason %q, want %q", mode, b.Reason, want)
	}
	return b
}
