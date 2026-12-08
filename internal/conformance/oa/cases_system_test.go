package oa

import (
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
)

// m1Cases are the cases of the M1 operations of CT-08 (Spec 13.2): each
// documented status, in the mode of the suite, with S and a key without
// the grant. CT-04 runs them too.
func (s *suite) m1Cases(t *testing.T) {
	sec, plain, bad, _, _, _, _, _, _, limited := s.creds()
	ok, e, mode := s.hs.OK, s.e, string(s.mode)

	t.Run("getPrometheusMetrics", func(t *testing.T) {
		s.do(t, ok, cred{}, harness.Request{Op: "getPrometheusMetrics", Valid: true, Expect: 200})
		s.do(t, s.hs.MetricsOff, cred{}, harness.Request{Op: "getPrometheusMetrics", Valid: true, Expect: 404})
	})

	t.Run("requestAppSync", func(t *testing.T) {
		s.do(t, ok, sec, harness.Request{Op: "requestAppSync", Valid: true, Expect: 200})
		s.do(t, ok, plain, harness.Request{Op: "requestAppSync", Valid: true, Expect: 200})
		s.authCases(t, harness.Request{Op: "requestAppSync", Valid: true}, true)
	})

	t.Run("enqueueRepoJob", func(t *testing.T) {
		repo := "coderpunch/enq-" + mode
		body := `{"repository":"` + repo + `"}`
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJob", Body: body, Valid: true, Expect: 201})
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJob", Body: `{"repository":"` + repo + `","checkedBranches":["renovate/lodash-4.x"]}`,
			Valid: true, Expect: 200})
		s.do(t, ok, plain, harness.Request{Op: "enqueueRepoJob", Body: body, Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJob", Body: `{"checkedBranches":[]}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJob", Body: `{"repository":"` + repo + `","x":1}`, Expect: 400})
		for _, r := range []string{"coderpunch/nothing", "gone/repo", "susp/repo"} {
			s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJob", Body: `{"repository":"` + r + `"}`, Valid: true, Expect: 404})
		}
		s.authCases(t, harness.Request{Op: "enqueueRepoJob", Body: body, Valid: true}, true)
	})

	t.Run("getStatus", func(t *testing.T) {
		s.do(t, ok, sec, harness.Request{Op: "getStatus", Valid: true, Expect: 200})
		// Spec 7.11 row getStatus: 500 with ErrorResponse when the read
		// fails; OA documents no 500 (Design choice: M3 Q-9).
		s.authCases(t, harness.Request{Op: "getStatus", Valid: true}, true)
	})

	t.Run("getTaskQueue", func(t *testing.T) {
		w := s.do(t, ok, sec, harness.Request{Op: "getTaskQueue", Valid: true, Expect: 200})
		cur := header(w, "x-next-cursor")
		if cur == "" {
			t.Fatalf("no next page with %d tasks", ctenv.PagePlus+4)
		}
		s.do(t, ok, sec, harness.Request{Op: "getTaskQueue", Query: q("cursor", cur), Valid: true, Expect: 200})
		s.authCases(t, harness.Request{Op: "getTaskQueue", Valid: true}, true)
	})

	t.Run("getJobQueue", func(t *testing.T) {
		w := s.do(t, ok, sec, harness.Request{Op: "getJobQueue", Valid: true, Expect: 200})
		cur := header(w, "x-next-cursor")
		if cur == "" {
			t.Fatalf("no next page with %d jobs", ctenv.PagePlus+4)
		}
		s.do(t, ok, sec, harness.Request{Op: "getJobQueue", Query: q("cursor", cur), Valid: true, Expect: 200})
		s.authCases(t, harness.Request{Op: "getJobQueue", Valid: true}, true)
	})

	t.Run("downloadJobLogs", func(t *testing.T) {
		id := func(u uuid.UUID) map[string]string { return p("jobId", u.String()) }
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: id(e.Seed.Finished), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: id(e.Seed.Running), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: p("jobId", "latest"),
			Query: q("repository", e.Seed.FinishedRepo), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: p("jobId", ""), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: p("jobId", "latest"), Valid: true, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: p("jobId", "not-a-uuid"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: id(uuid.New()), Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: id(e.Seed.Expired), Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: p("jobId", "latest"),
			Query: q("repository", "coderpunch/status-new"), Valid: true, Expect: 404})
		// Spec 7.3.1 row 10: an unknown repository gets the 404 LogsNotFound
		// of OA, with latest and with a UUID.
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: p("jobId", "latest"),
			Query: q("repository", "coderpunch/nothing"), Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogs", Path: id(e.Seed.Finished),
			Query: q("repository", "coderpunch/nothing"), Valid: true, Expect: 404})
		s.authCases(t, harness.Request{Op: "downloadJobLogs", Path: id(e.Seed.Finished), Valid: true}, true)
	})

	t.Run("enqueueRepoJobPublic", func(t *testing.T) {
		path := p("orgRepo", "coderpunch/pub-"+mode)
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJobPublic", Path: path, Valid: true, Expect: 201})
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJobPublic", Path: path, Body: `{}`, Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJobPublic", Path: path, Body: `{"checkedBranches":["renovate/x"]}`,
			Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJobPublic", Path: path, Body: `{"x":1}`, Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJobPublic", Path: p("orgRepo", "coderpunch"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "enqueueRepoJobPublic", Path: p("orgRepo", "coderpunch/nothing"), Valid: true, Expect: 404})
		s.do(t, ok, cred{}, harness.Request{Op: "enqueueRepoJobPublic", Path: p("orgRepo", "coderpunch/nothing"), Expect: 401})
		s.do(t, ok, bad, harness.Request{Op: "enqueueRepoJobPublic", Path: path, Expect: 401})
		s.do(t, ok, limited, harness.Request{Op: "enqueueRepoJobPublic", Path: path, Expect: 403})
		s.do(t, s.hs.Broken, sec, harness.Request{Op: "enqueueRepoJobPublic", Path: path, Valid: true, Expect: 500})
	})
}

// purgeCases are the cases of purgeFailedJobs (Spec 7.3.2, EE-115): 200 for
// a new task and for a request that a waiting task absorbs (one task row).
func (s *suite) purgeCases(t *testing.T) {
	sec, plain, _, _, _, _, _, _, _, _ := s.creds()
	s.e.Exec(t, `DELETE FROM plumbline.task WHERE action = 'purge'`)
	s.do(t, s.hs.OK, sec, harness.Request{Op: "purgeFailedJobs", Valid: true, Expect: 200})
	w := s.do(t, s.hs.OK, plain, harness.Request{Op: "purgeFailedJobs", Valid: true, Expect: 200})
	if !contains(w, "purge failed jobs task successfully enqueued") {
		t.Errorf("purgeFailedJobs message %s (OA:L131-L135)", w.Body.String())
	}
	if n := s.e.Int(t, `SELECT count(*) FROM plumbline.task WHERE action = 'purge' AND state = 'pending'`); n != 1 {
		t.Errorf("purge tasks %d; a waiting task absorbs the second request (Spec 7.3.2)", n)
	}
	s.authCases(t, harness.Request{Op: "purgeFailedJobs", Valid: true}, true)
}
