package e2e

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// libSnapshot is the stored report data of coderpunch/lib: the report
// columns of its repo row, its repo_report row, its pull requests and its
// cache generations (Spec 7.6 ingest steps 1 to 7, Spec 6.2).
func (f *fleet) libSnapshot() string {
	f.t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT row(default_branch, effective_base_branches, effective_branch_prefix, config_file_name, dashboard_issue,
       package_files, vulnerable_at)::text FROM plumbline.repo WHERE id = $1`,
		`SELECT t::text FROM plumbline.repo_report t WHERE repo_id = $1`,
		`SELECT t::text FROM plumbline.pull_request t WHERE repo_id = $1 ORDER BY number`,
		`SELECT row(generation, data, created_at)::text FROM plumbline.repo_cache WHERE repo_id = $1 ORDER BY generation`,
	} {
		rows, err := f.admin.Query(context.Background(), q, f.repoID(repoLib))
		if err != nil {
			f.t.Fatal(err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				f.t.Fatal(err)
			}
			b.WriteString(s + "\n")
		}
		rows.Close()
		b.WriteString("--\n")
	}
	return b.String()
}

// TestHostileReportUpload is the upload part of ST-14 (Spec 7.5, Spec 7.6,
// Spec 11.10; FR-RPT-001, NFR-SEC-001). The ingest cases of ST-14 are in
// internal/ingest (TestReportHostile). Job B of coderpunch/lib stores its
// report and its cache. Job A of coderpunch/app then:
//   - uploads a report that is not JSON: 400 invalid-body;
//   - uploads a repository cache that names coderpunch/lib: 400
//     invalid-body, and the generations of lib stay;
//   - uploads a report with wrong types for app and with data for lib.
//
// The ingest of job A ends (its task succeeds: a value that fails its check
// does not stop the transaction), and the stored data of coderpunch/lib
// does not change.
func TestHostileReportUpload(t *testing.T) {
	t.Parallel()
	f := newFleet(t, fleetOptions{})
	_, api, hook := f.startAll()
	f.waitPoolCheck()
	ctx := context.Background()

	idB, _ := f.pushJob(hook, repoLibID, repoLib, "st14-b", script{})
	if h := f.historyOf(idB, 90*time.Second); h.Outcome != "success" {
		t.Fatalf("job of lib: outcome %s", h.Outcome)
	}
	f.waitIngested(idB, 60*time.Second)
	libID := f.repoID(repoLib)
	if n := f.count(`SELECT count(*) FROM plumbline.repo_report WHERE repo_id = $1`, libID); n != 1 {
		t.Fatalf("lib has %d repo_report rows after its job", n)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.repo_cache WHERE repo_id = $1`, libID); n != 1 {
		t.Fatalf("lib has %d cache generations after its job", n)
	}
	before := f.libSnapshot()

	hold := make(chan struct{})
	idA, runA := f.pushJob(hook, repoAppID, repoApp, "st14-a", script{NoUploads: true, Hold: hold})
	w, err := newWrapper(runA.Secret, api.addr("job-api"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, path string
		body       []byte
		code       int
		reason     string
	}{
		{"report that is not JSON", "/job/v1/report", []byte(`{"repositories": not json`), http.StatusBadRequest, "invalid-body"},
		{"cache of another repository", "/job/v1/repo-cache", cacheFile(repoLib, "aG9zdGlsZQ=="), http.StatusBadRequest, "invalid-body"},
		{"report with wrong types and another repository", "/job/v1/report", fmt.Appendf(nil,
			`{"repositories":{%q:{"status":123,"defaultBranch":["x"],"problems":"none","packageFiles":"bad","libYears":"many",`+
				`"branches":7,"onboardingBranch":{}},%q:{"status":"activated","defaultBranch":"hijacked","problems":[],`+
				`"packageFiles":{"npm":[{"packageFile":"package.json","deps":[]}]},"libYears":{"total":99}}}}`, repoApp, repoLib),
			http.StatusNoContent, ""},
		{"stats", "/job/v1/stats", []byte(`{"exitCode":0,"sigterm":false,"disks":[]}`), http.StatusNoContent, ""},
		{"debug log", "/job/v1/log", []byte(`{"level":30,"msg":"Repository finished","result":"done","status":"activated","durationMs":5}` + "\n"),
			http.StatusNoContent, ""},
	} {
		u, err := w.call(ctx, http.MethodPut, c.path, c.body, true, true)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if u.Code != c.code || !strings.Contains(u.Body, c.reason) {
			t.Errorf("%s: %d %s, want %d %s", c.name, u.Code, u.Body, c.code, c.reason)
		}
	}
	if got := f.libSnapshot(); got != before {
		t.Errorf("the refused uploads changed the data of lib:\nbefore %s\nafter %s", before, got)
	}
	close(hold)
	f.historyOf(idA, 90*time.Second)
	f.waitIngested(idA, 60*time.Second)
	if got := f.libSnapshot(); got != before {
		t.Errorf("the ingest of the job of app changed the data of lib:\nbefore %s\nafter %s", before, got)
	}
}

// repoID is repo.id of a repository (not its platform ID).
func (f *fleet) repoID(fullName string) int64 {
	f.t.Helper()
	id, ok := f.scalar(`SELECT id FROM plumbline.repo WHERE full_name = $1`, fullName).(int64)
	if !ok {
		f.t.Fatalf("no repo row of %s", fullName)
	}
	return id
}

// waitIngested waits until the job has no open ingest task and at least
// one ingest task of the job ended with success (Spec 4.10.2: each upload
// adds the task ingest of the job).
func (f *fleet) waitIngested(jobID string, limit time.Duration) {
	f.t.Helper()
	eventually(f.t, limit, "ingest of "+jobID, func() bool {
		return f.count(`SELECT count(*) FROM plumbline.task WHERE action = 'ingest' AND payload->>'jobId' = $1`, jobID) == 0 &&
			f.count(`SELECT count(*) FROM plumbline.task_history WHERE action = 'ingest' AND payload->>'jobId' = $1 AND result = 'success'`, jobID) > 0
	})
}
