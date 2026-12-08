package oa

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/conformance/openapi"
	"github.com/coderpunch/plumbline/internal/restapi"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// m3Operations are the 30 operations of CT-04 at M3: all operations of OA
// except the 5 package operations of M5 (Spec 7.11, Spec 13.2 CT-04).
func m3Operations(t *testing.T, d *openapi.Doc) []string {
	t.Helper()
	var out []string
	for _, op := range d.Operations() {
		if !slices.Contains(harness.PackageOperations, op.ID) {
			out = append(out, op.ID)
		}
	}
	return out
}

// m3Of returns the operations of list that exist at M3.
func m3Of(list []string) []string {
	var out []string
	for _, op := range list {
		if !slices.Contains(harness.PackageOperations, op) {
			out = append(out, op)
		}
	}
	return out
}

// CT-04, Spec 7.11 steps 1 and 3: the 30 operations of M3 are the OA
// operations without the 5 package operations; the server has one route
// for each of them with the OA method and path (restapi.Routes, Design
// choice: M3 Q-5), and no route for a package operation.
func TestCT04Contract(t *testing.T) {
	d := harness.OAProfile(t, ctenv.Version).Doc
	ops := m3Operations(t, d)
	if len(ops) != 30 {
		t.Fatalf("%d operations at M3, Spec 7.11 has 30: %v", len(ops), ops)
	}
	routes := map[string]restapi.RouteInfo{}
	for _, r := range restapi.Routes() {
		routes[r.Op] = r
	}
	for _, op := range d.Operations() {
		r, ok := routes[op.ID]
		if slices.Contains(harness.PackageOperations, op.ID) {
			if ok {
				t.Errorf("%s: a package operation has a route before M5 (Spec 7.11 step 3)", op.ID)
			}
			continue
		}
		if !ok {
			t.Errorf("%s: no route (Spec 7.3.1)", op.ID)
			continue
		}
		if r.Method != op.Method || r.Template != op.Path || r.Ext {
			t.Errorf("%s: route %s %s (ext %v), OA has %s %s", op.ID, r.Method, r.Template, r.Ext, op.Method, op.Path)
		}
		if want := slices.Contains(harness.SystemOperations, op.ID); r.System != want {
			t.Errorf("%s: route System %v, Spec 8.4 permission matrix says %v", op.ID, r.System, want)
		}
	}
}

// specGates is the gate of each route of port 8080 at M3, from the table
// "Necessary switches" of Spec 7.1 and the switch sentence of Spec 7.4:
// the 14 operations with tag System only and downloadJobLogs (U-43) need
// System; the 3 operations with tags API and Jobs need Jobs; the 11
// Reporting operations without the beta tag need Reporting;
// getPrometheusMetrics needs the metrics switch only; each extension path
// except the OpenAPI file needs Extension.
var specGates = map[string]string{
	// EE-114 to EE-116, EE-119 to EE-121, EE-123 to EE-130: master, System.
	"requestAppSync": "system", "purgeFailedJobs": "system", "enqueueRepoJob": "system", "getStatus": "system",
	"getTaskQueue": "system", "getJobQueue": "system", "listWorkerQueues": "system", "createWorkerQueue": "system",
	"updateWorkerQueue": "system", "deleteWorkerQueue": "system", "assignOrgQueue": "system", "clearOrgQueue": "system",
	"assignRepoQueue": "system", "clearRepoQueue": "system",
	// EE-122, tags System and Jobs: master, System (U-43).
	"downloadJobLogs": "system",
	// EE-131 to EE-133: master, Jobs.
	"enqueueRepoJobPublic": "jobs", "downloadJobLogsPublic": "jobs", "getRepoJobs": "jobs",
	// EE-134, EE-138 to EE-147: master, Reporting.
	"getOrgs": "reporting", "systemLibYears": "reporting", "orgLibYears": "reporting",
	"getOrgRateLimitSnapshots": "reporting", "getOrgRateLimitSnapshot": "reporting", "getOrgRepos": "reporting",
	"getOrgStats": "reporting", "repoLibYears": "reporting", "getPullRequests": "reporting",
	"getRepositoryStats": "reporting", "getRepositoryDashboard": "reporting",
	// EE-113: the metrics switch only.
	"getPrometheusMetrics": "metrics",
	// Spec 7.4: "All paths except the OpenAPI file need the master switch
	// and api.enableExtension".
	"getPlumblineOpenAPI": "none", "getJobDetail": "extension", "cancelJob": "extension",
	"getPostRunRepositoryInfo": "extension", "listPools": "extension", "getDepotStats": "extension",
	"purgeDepotHttp": "extension", "purgeDepotKv": "extension", "rollbackRepoCache": "extension",
	"deleteRepoCache": "extension", "listApiKeys": "extension", "createApiKey": "extension",
	"revokeApiKey": "extension", "listAuditLog": "extension",
	// Spec 7.4: the live log stream of M4 (M4 critic addition C-3).
	"streamJobLog": "extension",
}

// CT-04, Spec 7.1 "API switches" (each operation group is gated by its own
// switch) and Spec 7.4: the gate of each of the 45 routes of port 8080 at
// M4 (30 EE operations, 15 extension operations) is the gate of the table
// "Necessary switches".
func TestCT04Gates(t *testing.T) {
	if len(specGates) != 45 {
		t.Fatalf("specGates has %d routes, want 30 EE + 15 extension", len(specGates))
	}
	seen := map[string]bool{}
	for _, r := range restapi.Routes() {
		seen[r.Op] = true
		want, ok := specGates[r.Op]
		if !ok {
			t.Errorf("%s: a route without a row in the Spec 7.1 switch table", r.Op)
			continue
		}
		if r.Gate != want {
			t.Errorf("%s: gate %q, Spec 7.1 says %q", r.Op, r.Gate, want)
		}
	}
	for op := range specGates {
		if !seen[op] {
			t.Errorf("%s: no route", op)
		}
	}
}

// CT-04 (Spec 13.2, Spec 7.11 steps 2 to 5 and 7): each of the 30
// operations of M3, one time for each documented status code, in the modes
// strict and ee, against the seeded database, through the real
// authentication chain with the fake GitHub; the scheme matrix of Spec 7.11
// step 3 (Design choice: M3 Q-6); the 404 of an unknown path for the 5
// package operations; the rows api-disabled and body-too-large of Spec 7.11.
func TestCT04Conformance(t *testing.T) {
	e := ctenv.New(t)
	h := harness.New(harness.OAProfile(t, ctenv.Version))
	for _, mode := range harness.Modes {
		s := &suite{h: h, e: e, mode: mode, hs: e.Handlers(t, mode)}
		t.Run(string(mode), func(t *testing.T) {
			t.Run("m1", s.m1Cases)
			t.Run("purgeFailedJobs", s.purgeCases)
			t.Run("queues", s.queueCases)
			t.Run("jobs", s.jobCases)
			t.Run("reporting", s.reportingCases)
			t.Run("schemes", s.schemeCases)
			t.Run("rbac-unavailable", s.unavailableCases)
			t.Run("api-disabled", s.disabledCases)
			t.Run("body-too-large", s.bodyLimitCases)
			t.Run("package-operations", s.packageCases)
		})
	}
	ops := m3Operations(t, h.P.Doc)
	h.CheckCoverage(t, ops)
	h.CheckSchemes(t, m3Of(harness.RBACOperations), []string{harness.SchemeSecret, harness.SchemeSecretPlain,
		harness.SchemeBypass, harness.SchemeRBAC, harness.SchemeGrant})
	h.CheckSchemes(t, m3Of(harness.SystemOperations), []string{harness.SchemeSecret, harness.SchemeAllowlist, harness.SchemeGrant})
}

// success returns a request of op that succeeds for a caller with the grant
// of the operation, with its status. A write operation gets fresh state on
// each call.
func (s *suite) success(t *testing.T, op string) harness.Request {
	t.Helper()
	e := s.e
	rep, cp := p("orgRepo", e.Seed.Reported), p("org", "coderpunch")
	switch op {
	case "requestAppSync", "purgeFailedJobs", "getStatus", "getTaskQueue", "getJobQueue", "listWorkerQueues":
		return harness.Request{Op: op, Valid: true, Expect: 200}
	case "enqueueRepoJob":
		return harness.Request{Op: op, Body: `{"repository":"` + e.Seed.Matrix + `"}`, Valid: true, Expect: 200}
	case "downloadJobLogs":
		return harness.Request{Op: op, Path: p("jobId", e.Seed.Finished.String()), Valid: true, Expect: 200}
	case "createWorkerQueue":
		return harness.Request{Op: op, Body: `{"name":"` + e.NewQueue(t, "ct-name") + `-n"}`, Valid: true, Expect: 201}
	case "updateWorkerQueue":
		return harness.Request{Op: op, Path: p("queueName", ctenv.QueueOpen), Body: `{"description":"matrix"}`, Valid: true, Expect: 204}
	case "deleteWorkerQueue":
		return harness.Request{Op: op, Path: p("queueName", e.NewQueue(t, "ct-mx")), Valid: true, Expect: 204}
	case "assignOrgQueue":
		return harness.Request{Op: op, Path: p("org", "bulk"), Body: `{"queue":"` + ctenv.QueueOpen + `"}`, Valid: true, Expect: 204}
	case "clearOrgQueue":
		return harness.Request{Op: op, Path: p("org", "bulk"), Valid: true, Expect: 204}
	case "assignRepoQueue":
		return harness.Request{Op: op, Path: p("orgRepo", e.Seed.Matrix), Body: `{"queue":"main"}`, Valid: true, Expect: 204}
	case "clearRepoQueue":
		return harness.Request{Op: op, Path: p("orgRepo", e.Seed.Matrix), Valid: true, Expect: 204}
	case "enqueueRepoJobPublic":
		return harness.Request{Op: op, Path: p("orgRepo", e.Seed.Matrix), Valid: true, Expect: 200}
	case "downloadJobLogsPublic":
		return harness.Request{Op: op, Path: p("orgRepo", e.Seed.FinishedRepo, "jobId", e.Seed.Finished.String()), Valid: true, Expect: 200}
	case "getRepoJobs", "repoLibYears", "getPullRequests", "getRepositoryStats", "getRepositoryDashboard":
		return harness.Request{Op: op, Path: rep, Valid: true, Expect: 200}
	case "systemLibYears", "getOrgRateLimitSnapshots", "getOrgs":
		return harness.Request{Op: op, Valid: true, Expect: 200}
	case "orgLibYears", "getOrgRateLimitSnapshot", "getOrgRepos", "getOrgStats":
		return harness.Request{Op: op, Path: cp, Valid: true, Expect: 200}
	case "getPrometheusMetrics":
		return harness.Request{Op: op, Valid: true, Expect: 200}
	}
	t.Fatalf("no success request for %s", op)
	return harness.Request{}
}

// schemeCases are the scheme matrix of Spec 7.11 step 3: each operation
// with an RBAC scheme succeeds with S (with and without Bearer), B, R and G;
// each System operation with S, A and G system; R gets 403 on each System
// operation; B gets 403 on each operation when rbac.enabled is false (Spec
// 8.4 grants table).
func (s *suite) schemeCases(t *testing.T) {
	sec, plain, _, allow, bypass, reader, outsider, gsys, grbac, _ := s.creds()
	ok, off := s.hs.OK, s.hs.RBACOff
	for _, op := range m3Of(harness.RBACOperations) {
		t.Run(op, func(t *testing.T) {
			for _, c := range []cred{sec, plain, bypass, reader, grbac} {
				s.do(t, ok, c, s.success(t, op))
			}
			s.do(t, off, bypass, withExpect(s.success(t, op), 403, false))
			// Spec 8.4: a caller with system but without RBAC scopes gets
			// empty lists from /api and 403 on a named object. The list
			// body is checked, not only the status.
			for _, c := range []struct {
				h    http.Handler
				c    cred
				what string
			}{
				{ok, gsys, "an API key with system only"},
				{off, allow, "an allowlist user with RBAC off"},
			} {
				w := s.do(t, c.h, c.c, withExpect(s.emptyListRequest(t, op), statusWithoutScope(op), false))
				if statusWithoutScope(op) == 200 {
					if empty, why := emptyList(op, w.Body.Bytes()); !empty {
						t.Errorf("%s for %s: %s; Spec 8.4: a caller with system but without RBAC scopes gets empty lists (%s)",
							op, c.what, harness.Truncate(w.Body.String()), why)
					}
				}
			}
			// U-34: a GitHub user without a scope gets the filtered list
			// (it may hold a public repository, EE-172).
			s.do(t, ok, outsider, withExpect(s.success(t, op), statusWithoutScope(op), false))
			if statusWithoutScope(op) == 200 {
				// Control: the same request with S lists the seed, so the
				// empty-list check above can see a leak.
				w := s.do(t, ok, sec, s.emptyListRequest(t, op))
				if empty, _ := emptyList(op, w.Body.Bytes()); empty {
					t.Errorf("%s for S: %s; the seed must give a non-empty list, or the Spec 8.4 check cannot fail",
						op, harness.Truncate(w.Body.String()))
				}
			}
		})
	}
	for _, op := range m3Of(harness.SystemOperations) {
		t.Run(op, func(t *testing.T) {
			for _, c := range []cred{sec, plain, allow, gsys} {
				s.do(t, ok, c, s.success(t, op))
			}
			// Spec 8.4: with RBAC off an allowlist user has system only.
			s.do(t, off, allow, s.success(t, op))
			s.do(t, ok, reader, withExpect(s.success(t, op), 403, false))
			s.do(t, ok, bypass, withExpect(s.success(t, op), 403, false))
			s.do(t, ok, grbac, withExpect(s.success(t, op), 403, false))
		})
	}
	t.Run("lists-filtered", func(t *testing.T) {
		// U-34: the list holds only the items of the scope.
		w := s.do(t, ok, reader, harness.Request{Op: "getOrgs", Query: q("state", "all"), Valid: true, Expect: 200})
		var orgs []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &orgs); err != nil || len(orgs) != 1 || orgs[0].Name != "coderpunch" {
			t.Errorf("getOrgs for an admin of coderpunch: %s (U-34)", w.Body.String())
		}
		w = s.do(t, ok, outsider, harness.Request{Op: "getOrgs", Valid: true, Expect: 200})
		if strings.TrimSpace(w.Body.String()) != "[]" {
			t.Errorf("getOrgs for a caller without a scope: %s, want []", w.Body.String())
		}
		// Spec 8.4: a caller without scope on a name gets 403, also for a
		// name that does not exist.
		s.do(t, ok, reader, harness.Request{Op: "getOrgStats", Path: p("org", "nope-org"), Valid: true, Expect: 403})
		// Spec 7.2 rule 5 and Spec 8.4: a caller with only the system grant
		// has no RBAC scope, so a reporting read of an unknown organization
		// gets 403, not 404 org-not-found.
		s.do(t, ok, gsys, harness.Request{Op: "getOrgStats", Path: p("org", "nope-org"), Valid: true, Expect: 403})
		s.do(t, ok, cred{s.e.Creds.Revoked, harness.SchemeInvalid}, harness.Request{Op: "getOrgs", Expect: 401})
	})
}

// emptyListRequest is the success request of op, with details=true for
// systemLibYears so that the organizations it adds are in the body.
func (s *suite) emptyListRequest(t *testing.T, op string) harness.Request {
	t.Helper()
	rq := s.success(t, op)
	if op == "systemLibYears" {
		rq.Query = q("details", "true")
	}
	return rq
}

// emptyList reports whether body is the answer of the list operation op for
// a caller without a scope on any item (Spec 8.4 "List filters", U-34,
// U-53): [] for getOrgs, getOrgRepos and getOrgRateLimitSnapshots; for
// systemLibYears (with details=true) the value 0 for all totals and counts
// and empty details (Spec 7.6 "LibYears": "A system response without any
// organization has the value 0 for all totals and counts").
func emptyList(op string, body []byte) (bool, string) {
	if op != "systemLibYears" {
		var items []json.RawMessage
		if err := json.Unmarshal(body, &items); err != nil {
			return false, "not a JSON array: " + err.Error()
		}
		if len(items) != 0 {
			return false, "want []"
		}
		return true, ""
	}
	// The fields of LibYearsWithContext (OA:L2934-L2975) that the check
	// reads.
	var v struct {
		LibYears         restapi.LibYears         `json:"libYears"`
		DependencyStatus restapi.DependencyStatus `json:"dependencyStatus"`
		Details          *[]json.RawMessage       `json:"details"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return false, "not LibYearsWithContext: " + err.Error()
	}
	switch {
	case v.LibYears.Total != 0 || len(v.LibYears.Managers) != 0:
		return false, "want libYears total 0 without managers"
	case v.DependencyStatus.Total != 0 || v.DependencyStatus.Outdated != 0:
		return false, "want dependencyStatus 0"
	case v.Details == nil:
		return false, "want details [] with details=true"
	case len(*v.Details) != 0:
		return false, "want details []"
	}
	return true, ""
}

// statusWithoutScope is the answer for a valid caller without a scope on
// the object of op (Spec 8.4 "List filters", U-34): a list operation
// answers 200 with the filtered list; an operation that names one object
// answers 403.
func statusWithoutScope(op string) int {
	switch op {
	case "getOrgs", "systemLibYears", "getOrgRateLimitSnapshots", "getOrgRepos":
		return 200
	}
	return 403
}

// statusWithoutAnyScope is statusWithoutScope for an API key without
// system and without a scope on the organization of the seed or on one of
// its repositories: getOrgRepos names one organization, so it answers 403,
// as for a name without a row (Spec 8.4 "List filters"; M3 round 3
// R3-AUTH-2).
func statusWithoutAnyScope(op string) int {
	if op == "getOrgRepos" {
		return 403
	}
	return statusWithoutScope(op)
}

// unavailableCases: Spec 7.11 step 3 and Spec 8.4: with a GitHub that does
// not answer, each operation answers 503 in strict mode and 500 in ee mode
// with Retry-After, for each caller that needs the platform lookup (R on
// the RBAC operations, each platform token on the System operations);
// callers without the lookup are not affected; no cache keeps the failure.
func (s *suite) unavailableCases(t *testing.T) {
	sec, _, _, allow, bypass, reader, outsider, gsys, _, _ := s.creds()
	want := 503
	if s.mode == harness.ModeEE {
		want = 500
	}
	retry := func(t *testing.T, w *httptest.ResponseRecorder, v string) {
		t.Helper()
		if header(w, "Retry-After") != v {
			t.Errorf("Retry-After %q, want %q (Spec 8.4)", header(w, "Retry-After"), v)
		}
		if !contains(w, `"plumblineCode":"rbac-unavailable"`) {
			t.Errorf("body %s without rbac-unavailable (Spec 7.2)", w.Body.String())
		}
	}
	for _, op := range m3Of(harness.RBACOperations) {
		w := s.do(t, s.hs.Down, reader, withExpect(s.success(t, op), want, false))
		retry(t, w, "60")
	}
	// Each platform token needs the identity lookup on a System operation,
	// not only one of the allowlist (Spec 7.11 "Allowed differences").
	for _, c := range []cred{allow, bypass, outsider} {
		for _, op := range m3Of(harness.SystemOperations) {
			w := s.do(t, s.hs.Down, c, withExpect(s.success(t, op), want, false))
			retry(t, w, "60")
		}
	}
	s.do(t, s.hs.Down, sec, s.success(t, "getStatus"))
	s.do(t, s.hs.Down, gsys, s.success(t, "getStatus"))
	s.do(t, s.hs.Down, sec, s.success(t, "getOrgStats"))

	gh := s.e.GitHub
	t.Run("identity-not-cached", func(t *testing.T) {
		h := s.e.Handler(t, ctenv.Options{Mode: s.mode})
		before := gh.UserCalls(strings.TrimPrefix(allow.auth, "Bearer "), "GET /user")
		gh.FailNextWith("GET /user", ghfake.Failure{Status: http.StatusTooManyRequests, Header: map[string]string{"Retry-After": "9"}})
		retry(t, s.do(t, h, allow, withExpect(s.success(t, "getStatus"), want, false)), "9")
		s.do(t, h, allow, s.success(t, "getStatus"))
		if n := gh.UserCalls(strings.TrimPrefix(allow.auth, "Bearer "), "GET /user") - before; n != 2 {
			t.Errorf("GET /user calls %d, want 2: no cache keeps the failure (Spec 8.4)", n)
		}
	})
	t.Run("scope-not-cached", func(t *testing.T) {
		h := s.e.Handler(t, ctenv.Options{Mode: s.mode})
		tok := s.e.Creds.ReaderToken
		before := gh.UserCalls(tok, "GET /user/memberships/orgs")
		gh.FailNextWith("GET /user/memberships/orgs", ghfake.Failure{Status: http.StatusBadGateway, Header: map[string]string{"Retry-After": "17"}})
		retry(t, s.do(t, h, reader, withExpect(s.success(t, "getOrgStats"), want, false)), "17")
		s.do(t, h, reader, s.success(t, "getOrgStats"))
		if n := gh.UserCalls(tok, "GET /user/memberships/orgs") - before; n != 2 {
			t.Errorf("membership calls %d, want 2: no cache keeps the failure (Spec 8.4)", n)
		}
	})
}

// disabledCases: Spec 7.1 and the row api-disabled of Spec 7.11: each
// operation except getPrometheusMetrics answers 404 api-disabled when its
// switch or the master switch is off. Each operation group is gated by its
// own switch (Spec 7.1 "Necessary switches"): with one switch off, the
// operations of that switch answer 404 api-disabled and the operations of
// the other switches keep their success answer (downloadJobLogs follows
// System, not Jobs: U-43).
func (s *suite) disabledCases(t *testing.T) {
	sec, _, _, _, _, _, _, _, _, _ := s.creds()
	ops := m3Operations(t, s.h.P.Doc)
	disabled := func(t *testing.T, h http.Handler, op string) {
		t.Helper()
		w := s.do(t, h, sec, withExpect(s.success(t, op), 404, false))
		if !contains(w, `"plumblineCode":"api-disabled"`) {
			t.Errorf("%s: %s, want api-disabled (Spec 7.1)", op, w.Body.String())
		}
	}
	for _, op := range ops {
		if op == "getPrometheusMetrics" {
			continue
		}
		for _, h := range []http.Handler{s.hs.Off, s.hs.MasterOff} {
			disabled(t, h, op)
		}
	}
	for _, sw := range []struct {
		gate string
		off  func(*config.Config)
	}{
		{"system", func(c *config.Config) { c.API.EnableSystem = false }},
		{"jobs", func(c *config.Config) { c.API.EnableJobs = false }},
		{"reporting", func(c *config.Config) { c.API.EnableReporting = false }},
		{"extension", func(c *config.Config) { c.API.EnableExtension = false }},
	} {
		t.Run(sw.gate+"-off", func(t *testing.T) {
			h := s.e.Handler(t, ctenv.Options{Mode: s.mode, Mod: sw.off})
			for _, op := range ops {
				if specGates[op] == sw.gate {
					disabled(t, h, op)
				} else {
					s.do(t, h, sec, s.success(t, op))
				}
			}
		})
	}
}

// bodyLimitCases: Spec 7.1 "HTTP server limits" and the row body-too-large
// of Spec 7.11: a body above the limit gets 400 on each operation, also on
// an operation without a request body.
func (s *suite) bodyLimitCases(t *testing.T) {
	sec, _, _, _, _, _, _, _, _, _ := s.creds()
	big := `{"pad":"` + strings.Repeat("x", int(restapi.BodyLimit)) + `"}`
	for _, op := range m3Operations(t, s.h.P.Doc) {
		rq := withExpect(s.success(t, op), 400, false)
		rq.Body = big
		w := s.do(t, s.hs.OK, sec, rq)
		if !contains(w, `"plumblineCode":"body-too-large"`) {
			t.Errorf("%s: %s, want body-too-large", op, harness.Truncate(w.Body.String()))
		}
	}
}

// packageCases: Spec 7.11 step 3: until M5 the 5 package operations have no
// route; each gets the 404 of an unknown path, not api-disabled.
func (s *suite) packageCases(t *testing.T) {
	values := map[string]string{"datasource": "npm", "packageName": "lodash", "org": "coderpunch", "orgRepo": "coderpunch/status-new"}
	for _, id := range harness.PackageOperations {
		op, err := s.h.P.Doc.Operation(id)
		if err != nil {
			t.Fatal(err)
		}
		path := op.Path
		for k, v := range values {
			path = strings.ReplaceAll(path, "{"+k+"}", v)
		}
		r := httptest.NewRequest(op.Method, path, strings.NewReader(`{"query":"{ __typename }"}`))
		r.Header.Set("Authorization", s.e.Creds.Secret)
		w := httptest.NewRecorder()
		s.hs.OK.ServeHTTP(w, r)
		if w.Code != http.StatusNotFound || contains(w, "api-disabled") || contains(w, "plumblineCode") {
			t.Errorf("%s %s: %d %s; want the 404 of an unknown path without a machine code (Spec 7.11 step 3)",
				op.Method, path, w.Code, w.Body.String())
		}
	}
}
