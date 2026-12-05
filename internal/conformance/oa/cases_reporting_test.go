package oa

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/restapi"
)

// jobCases are the cases of the repository job reads (Spec 7.3.4; CT-04,
// M3 plan CT04-RBAC-JOBS): downloadJobLogsPublic and getRepoJobs.
func (s *suite) jobCases(t *testing.T) {
	sec, plain, _, _, _, _, _, _, _, _ := s.creds()
	ok, e := s.hs.OK, s.e
	repo := p("orgRepo", e.Seed.FinishedRepo)

	t.Run("downloadJobLogsPublic", func(t *testing.T) {
		job := func(r string, id string) map[string]string { return p("orgRepo", r, "jobId", id) }
		w := s.do(t, ok, sec, harness.Request{Op: "downloadJobLogsPublic", Path: job(e.Seed.FinishedRepo, e.Seed.Finished.String()),
			Valid: true, Expect: 200})
		if !contains(w, "Repository finished") {
			t.Errorf("downloadJobLogsPublic body %q", w.Body.String())
		}
		s.do(t, ok, plain, harness.Request{Op: "downloadJobLogsPublic", Path: job(e.Seed.FinishedRepo, "latest"), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogsPublic", Path: job("coderpunch/running", e.Seed.Running.String()),
			Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogsPublic", Path: job(e.Seed.FinishedRepo, "not-a-uuid"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogsPublic", Path: job("coderpunch", e.Seed.Finished.String()), Expect: 400})
		// Spec 7.3.4: an empty jobId or orgRepo gives 400 with the EE message.
		for _, path := range []map[string]string{job(e.Seed.FinishedRepo, ""), job("", e.Seed.Finished.String())} {
			w := s.do(t, ok, sec, harness.Request{Op: "downloadJobLogsPublic", Path: path, Expect: 400})
			if !contains(w, restapi.MessageMissingJobLogParams) {
				t.Errorf("downloadJobLogsPublic %v: body %q, want the message %q (Spec 7.3.4)", path, w.Body.String(), restapi.MessageMissingJobLogParams)
			}
		}
		// Spec 7.3.1 row 20: the job must belong to orgRepo.
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogsPublic", Path: job("coderpunch/running", e.Seed.Finished.String()),
			Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogsPublic", Path: job(e.Seed.FinishedRepo, uuid.NewString()), Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogsPublic", Path: job("coderpunch/expired", e.Seed.Expired.String()),
			Valid: true, Expect: 404})
		s.do(t, ok, sec, harness.Request{Op: "downloadJobLogsPublic", Path: job("coderpunch/nothing", "latest"), Valid: true, Expect: 404})
		s.authCases(t, harness.Request{Op: "downloadJobLogsPublic", Path: job(e.Seed.FinishedRepo, e.Seed.Finished.String()), Valid: true}, true)
	})

	t.Run("getRepoJobs", func(t *testing.T) {
		rep := p("orgRepo", e.Seed.Reported)
		w := s.do(t, ok, sec, harness.Request{Op: "getRepoJobs", Path: rep, Valid: true, Expect: 200})
		var jobs []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &jobs); err != nil || len(jobs) != 4 {
			t.Errorf("getRepoJobs of %s: %s; want the 3 finished jobs and the pending job (Spec 7.3.1 row 21)", e.Seed.Reported, w.Body.String())
		}
		w = s.do(t, ok, plain, harness.Request{Op: "getRepoJobs", Path: rep, Query: q("limit", "1"), Valid: true, Expect: 200})
		cur := header(w, "x-next-cursor")
		if cur == "" {
			t.Fatal("getRepoJobs limit=1: no next page")
		}
		s.do(t, ok, sec, harness.Request{Op: "getRepoJobs", Path: rep, Query: q("limit", "1", "cursor", cur), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "getRepoJobs", Path: rep, Query: q("limit", "0"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "getRepoJobs", Path: rep, Query: q("cursor", "bm90LWEtY3Vyc29y"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "getRepoJobs", Path: p("orgRepo", "coderpunch/nothing"), Valid: true, Expect: 404})
		s.authCases(t, harness.Request{Op: "getRepoJobs", Path: repo, Valid: true}, true)
	})
}

// reportingCases are the cases of the 11 reporting operations of M3 (Spec
// 7.3.5; CT-04, M3 plan CT04-REPORTING): pages and filters, the counts
// against the seed, the 404 rules of Spec 7.2 and the ee/strict difference
// of getPullRequests.
func (s *suite) reportingCases(t *testing.T) {
	sec, plain, _, _, _, _, _, _, _, _ := s.creds()
	ok, e := s.hs.OK, s.e
	rep := p("orgRepo", e.Seed.Reported)
	cp := p("org", "coderpunch")

	t.Run("getOrgs", func(t *testing.T) {
		w := s.do(t, ok, sec, harness.Request{Op: "getOrgs", Query: q("state", "all"), Valid: true, Expect: 200})
		var orgs []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &orgs); err != nil {
			t.Fatal(err)
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.org`); int64(len(orgs)) != n {
			t.Errorf("getOrgs state=all: %d organizations, the seed has %d", len(orgs), n)
		}
		w = s.do(t, ok, plain, harness.Request{Op: "getOrgs", Query: q("limit", "1"), Valid: true, Expect: 200})
		cur := header(w, "x-next-cursor")
		if cur == "" {
			t.Fatal("getOrgs limit=1: no next page")
		}
		s.do(t, ok, sec, harness.Request{Op: "getOrgs", Query: q("limit", "1", "cursor", cur), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "getOrgs", Query: q("q", "code", "state", "installed"), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "getOrgs", Query: q("limit", "0"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "getOrgs", Query: q("state", "bogus"), Expect: 400})
		// Spec 7.2: a cursor of other filters gets 400.
		s.do(t, ok, sec, harness.Request{Op: "getOrgs", Query: q("limit", "1", "state", "all", "cursor", cur), Expect: 400})
		s.authCases(t, harness.Request{Op: "getOrgs", Valid: true}, true)
	})

	t.Run("systemLibYears", func(t *testing.T) {
		w := s.do(t, ok, sec, harness.Request{Op: "systemLibYears", Valid: true, Expect: 200})
		if !contains(w, `"total":3.75`) {
			t.Errorf("systemLibYears: %s; want the sum 2.5 + 1.25 over the organizations (U-28)", w.Body.String())
		}
		s.do(t, ok, plain, harness.Request{Op: "systemLibYears", Query: q("details", "true", "limit", "1", "state", "active"), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "systemLibYears", Query: q("limit", "x"), Expect: 400})
		s.authCases(t, harness.Request{Op: "systemLibYears", Valid: true}, true)
	})

	t.Run("getOrgRateLimitSnapshots", func(t *testing.T) {
		s.do(t, ok, sec, harness.Request{Op: "getOrgRateLimitSnapshots", Valid: true, Expect: 200})
		w := s.do(t, ok, plain, harness.Request{Op: "getOrgRateLimitSnapshots", Query: q("limit", "1", "sort", "usage"), Valid: true, Expect: 200})
		cur := header(w, "x-next-cursor")
		if cur == "" {
			t.Fatal("getOrgRateLimitSnapshots limit=1: no next page")
		}
		s.do(t, ok, sec, harness.Request{Op: "getOrgRateLimitSnapshots", Query: q("limit", "1", "sort", "usage", "cursor", cur),
			Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "getOrgRateLimitSnapshots", Query: q("usagePercentage", "10", "stale", "false", "q", "coder"),
			Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "getOrgRateLimitSnapshots", Query: q("sort", "bogus"), Expect: 400})
		s.authCases(t, harness.Request{Op: "getOrgRateLimitSnapshots", Valid: true}, true)
	})

	t.Run("orgLibYears", func(t *testing.T) {
		s.do(t, ok, sec, harness.Request{Op: "orgLibYears", Path: cp, Valid: true, Expect: 200})
		s.do(t, ok, plain, harness.Request{Op: "orgLibYears", Path: cp, Query: q("details", "true", "limit", "1"), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "orgLibYears", Path: cp, Query: q("limit", "0"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "orgLibYears", Path: p("org", "-"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "orgLibYears", Path: p("org", "nope-org"), Valid: true, Expect: 404})
		s.authCases(t, harness.Request{Op: "orgLibYears", Path: cp, Valid: true}, true)
	})

	t.Run("getOrgRateLimitSnapshot", func(t *testing.T) {
		s.do(t, ok, sec, harness.Request{Op: "getOrgRateLimitSnapshot", Path: cp, Valid: true, Expect: 200})
		s.do(t, ok, plain, harness.Request{Op: "getOrgRateLimitSnapshot", Path: p("org", e.Seed.OrgNoSnapshot), Valid: true, Expect: 204})
		s.do(t, ok, sec, harness.Request{Op: "getOrgRateLimitSnapshot", Path: p("org", "-"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "getOrgRateLimitSnapshot", Path: p("org", "nope-org"), Valid: true, Expect: 404})
		s.authCases(t, harness.Request{Op: "getOrgRateLimitSnapshot", Path: cp, Valid: true}, true)
	})

	t.Run("getOrgRepos", func(t *testing.T) {
		w := s.do(t, ok, sec, harness.Request{Op: "getOrgRepos", Path: cp, Query: q("state", "all", "limit", "1000"), Valid: true, Expect: 200})
		var repos []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &repos); err != nil {
			t.Fatal(err)
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.repo r JOIN plumbline.org o ON o.id = r.org_id WHERE o.name = 'coderpunch'`); int64(len(repos)) != n {
			t.Errorf("getOrgRepos state=all: %d repositories, the seed has %d", len(repos), n)
		}
		w = s.do(t, ok, plain, harness.Request{Op: "getOrgRepos", Path: cp, Query: q("limit", "1"), Valid: true, Expect: 200})
		cur := header(w, "x-next-cursor")
		if cur == "" {
			t.Fatal("getOrgRepos limit=1: no next page")
		}
		s.do(t, ok, sec, harness.Request{Op: "getOrgRepos", Path: cp, Query: q("limit", "1", "cursor", cur), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "getOrgRepos", Path: cp, Query: q("status", "onboarded", "q", "rep"), Valid: true, Expect: 200})
		// Spec 7.2 org rule 5: no 404 in OA, so an unknown organization gives [].
		w = s.do(t, ok, sec, harness.Request{Op: "getOrgRepos", Path: p("org", "nope-org"), Valid: true, Expect: 200})
		if w.Body.String() != "[]" && w.Body.String() != "[]\n" {
			t.Errorf("getOrgRepos of an unknown organization: %q, want [] (Spec 7.2 org rule 5)", w.Body.String())
		}
		s.do(t, ok, sec, harness.Request{Op: "getOrgRepos", Path: cp, Query: q("status", "bogus"), Expect: 400})
		s.authCases(t, harness.Request{Op: "getOrgRepos", Path: cp, Valid: true}, true)
	})

	t.Run("getOrgStats", func(t *testing.T) {
		s.do(t, ok, sec, harness.Request{Op: "getOrgStats", Path: cp, Valid: true, Expect: 200})
		s.do(t, ok, plain, harness.Request{Op: "getOrgStats", Path: p("org", e.Seed.OrgNoSnapshot), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "getOrgStats", Path: p("org", "a/-"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "getOrgStats", Path: p("org", "nope-org"), Valid: true, Expect: 404})
		s.authCases(t, harness.Request{Op: "getOrgStats", Path: cp, Valid: true}, true)
	})

	t.Run("repoLibYears", func(t *testing.T) {
		w := s.do(t, ok, sec, harness.Request{Op: "repoLibYears", Path: rep, Valid: true, Expect: 200})
		if !contains(w, `"total":2.5`) {
			t.Errorf("repoLibYears: %s; want the CLI value of the report (Spec 7.6)", w.Body.String())
		}
		s.do(t, ok, plain, harness.Request{Op: "repoLibYears", Path: p("orgRepo", "coderpunch/status-new"), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "repoLibYears", Path: p("orgRepo", "coderpunch"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "repoLibYears", Path: p("orgRepo", "coderpunch/nothing"), Valid: true, Expect: 404})
		s.authCases(t, harness.Request{Op: "repoLibYears", Path: rep, Valid: true}, true)
	})

	t.Run("getPullRequests", func(t *testing.T) {
		w := s.do(t, ok, sec, harness.Request{Op: "getPullRequests", Path: rep, Query: q("limit", "100"), Valid: true, Expect: 200})
		var prs []struct {
			Number int `json:"prNumber"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &prs); err != nil {
			t.Fatal(err)
		}
		for i := 1; i < len(prs); i++ {
			if prs[i-1].Number < prs[i].Number {
				t.Errorf("getPullRequests order: %d before %d (Spec 7.2: prNumber, highest first)", prs[i-1].Number, prs[i].Number)
			}
		}
		// OA:L2023-L2031 (PullRequestStateExtended) is an allOf of the enum
		// merged, closed, open and the enum all, which no value meets; thus
		// a case with state is not valid for the file (Spec 7.11 "Allowed
		// differences", ADR-037). The server takes each of the four values.
		w = s.do(t, ok, plain, harness.Request{Op: "getPullRequests", Path: rep, Query: q("state", "open", "limit", "1"), Expect: 200})
		if strings.Count(w.Body.String(), `"prNumber"`) != 1 || !contains(w, `"state":"open"`) {
			t.Errorf("getPullRequests state=open limit=1: %s", harness.Truncate(w.Body.String()))
		}
		s.do(t, ok, sec, harness.Request{Op: "getPullRequests", Path: rep, Query: q("state", "all"), Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "getPullRequests", Path: rep, Query: q("state", "bogus"), Expect: 400})
		// Spec 7.2 "Compatibility modes": an unknown repository gets 404 in
		// strict mode and 200 with [] in ee mode.
		if s.mode == harness.ModeStrict {
			s.do(t, ok, sec, harness.Request{Op: "getPullRequests", Path: p("orgRepo", "coderpunch/nothing"), Valid: true, Expect: 404})
		} else {
			w := s.do(t, ok, sec, harness.Request{Op: "getPullRequests", Path: p("orgRepo", "coderpunch/nothing"), Valid: true, Expect: 200})
			if w.Body.String() != "[]" && w.Body.String() != "[]\n" {
				t.Errorf("getPullRequests ee of an unknown repository: %q, want []", w.Body.String())
			}
		}
		s.authCases(t, harness.Request{Op: "getPullRequests", Path: rep, Valid: true}, true)
	})

	t.Run("getRepositoryStats", func(t *testing.T) {
		s.do(t, ok, sec, harness.Request{Op: "getRepositoryStats", Path: rep, Valid: true, Expect: 200})
		s.do(t, ok, plain, harness.Request{Op: "getRepositoryStats", Path: p("orgRepo", "gone/repo"), Query: q("limit", "5"), Valid: true, Expect: 200})
		s.do(t, ok, sec, harness.Request{Op: "getRepositoryStats", Path: p("orgRepo", "coderpunch"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "getRepositoryStats", Path: p("orgRepo", "coderpunch/nothing"), Valid: true, Expect: 404})
		s.authCases(t, harness.Request{Op: "getRepositoryStats", Path: rep, Valid: true}, true)
	})

	t.Run("getRepositoryDashboard", func(t *testing.T) {
		w := s.do(t, ok, sec, harness.Request{Op: "getRepositoryDashboard", Path: rep, Valid: true, Expect: 200})
		if !contains(w, "renovate/lodash-4.x") {
			t.Errorf("getRepositoryDashboard: %s", w.Body.String())
		}
		s.do(t, ok, sec, harness.Request{Op: "getRepositoryDashboard", Path: p("orgRepo", "coderpunch"), Expect: 400})
		s.do(t, ok, sec, harness.Request{Op: "getRepositoryDashboard", Path: p("orgRepo", "coderpunch/nothing"), Valid: true, Expect: 404})
		s.authCases(t, harness.Request{Op: "getRepositoryDashboard", Path: rep, Valid: true}, true)
	})
}
