package ext

import (
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/conformance/openapi"
	"github.com/coderpunch/plumbline/internal/restapi"
)

// extOperations are the 15 operations of the contract file at M4 (Spec
// 7.4: version 1.3.0, 15 operations; M4 Q-41).
var extOperations = []string{"getPlumblineOpenAPI", "getJobDetail", "cancelJob", "getDepotStats", "purgeDepotHttp",
	"purgeDepotKv", "rollbackRepoCache", "deleteRepoCache", "getPostRunRepositoryInfo", "listPools", "listApiKeys",
	"createApiKey", "revokeApiKey", "listAuditLog", "streamJobLog"}

// scopedOperations are the scoped rows of Spec 7.4 (R or G repo:read,
// repo:write or org:write); the other rows except the OpenAPI file need G
// system.
var scopedOperations = []string{"getJobDetail", "cancelJob", "getPostRunRepositoryInfo", "streamJobLog"}

// systemOperations are the rows of Spec 7.4 that need G system.
var systemOperations = []string{"getDepotStats", "purgeDepotHttp", "purgeDepotKv", "rollbackRepoCache",
	"deleteRepoCache", "listPools", "listApiKeys", "createApiKey", "revokeApiKey", "listAuditLog"}

func pointer(path string) string {
	return strings.ReplaceAll(strings.ReplaceAll(path, "~", "~0"), "/", "~1")
}

// CT-05, Spec 7.4 and Spec 7.11: the paths, methods and operation IDs of
// the contract file are the extension routes of the server
// (restapi.Routes, M3 plan Q-5); version 1.3.0 with 15 operations; the
// three security schemes, githubRoleBasedAccessControl only on the scoped
// rows; the copies of PostRunRepositoryInfo and PostRunPullRequestSummary
// have the members of OA.
func TestCT05Contract(t *testing.T) {
	d := harness.ExtProfile(t, ctenv.Version).Doc
	if bad := d.UnsupportedKeywords(); len(bad) != 0 {
		t.Fatalf("keywords outside the validator subset: %v", bad)
	}
	if v, _ := d.Node("#/openapi"); v != "3.1.0" {
		t.Errorf("openapi %v, Spec 7.4 says OpenAPI 3.1", v)
	}
	if v, _ := d.Node("#/info/version"); v != "1.3.0" {
		t.Errorf("version %v, Spec 7.4 says 1.3.0 at M4", v)
	}
	var ids []string
	file := map[string]*openapi.Operation{}
	for _, op := range d.Operations() {
		ids = append(ids, op.ID)
		file[op.ID] = op
	}
	sort.Strings(ids)
	want := slices.Clone(extOperations)
	sort.Strings(want)
	if !slices.Equal(ids, want) {
		t.Errorf("operations of the file %v, Spec 7.4 has %v", ids, want)
	}
	routes := map[string]restapi.RouteInfo{}
	for _, r := range restapi.Routes() {
		if r.Ext {
			routes[r.Op] = r
		}
	}
	for id, op := range file {
		r, ok := routes[id]
		if !ok {
			t.Errorf("%s %s %s: no extension route of the server (Spec 7.4: the paths of the file are the routes)", id, op.Method, op.Path)
			continue
		}
		if r.Method != op.Method || r.Template != op.Path {
			t.Errorf("%s: route %s %s, the file has %s %s", id, r.Method, r.Template, op.Method, op.Path)
		}
		if want := slices.Contains(systemOperations, id); r.System != want {
			t.Errorf("%s: route System %v, Spec 7.4 says G system %v", id, r.System, want)
		}
	}
	for id, r := range routes {
		if file[id] == nil {
			t.Errorf("extension route %s %s (%s) is not in the file (Spec 7.4)", r.Method, r.Template, id)
		}
	}
	schemes, _ := d.Node("#/components/securitySchemes")
	sm, _ := schemes.(map[string]any)
	var names []string
	for k := range sm {
		names = append(names, k)
	}
	sort.Strings(names)
	if !slices.Equal(names, []string{"githubRoleBasedAccessControl", "plumblineApiKey", "serverApiSecret"}) {
		t.Errorf("security schemes %v, Spec 7.4 has serverApiSecret, plumblineApiKey and githubRoleBasedAccessControl", names)
	}
	if f, _ := d.Node("#/components/securitySchemes/plumblineApiKey/bearerFormat"); f != "plb_<id>_<secret>" {
		t.Errorf("plumblineApiKey bearerFormat %v, Spec 7.4 says plb_<id>_<secret>", f)
	}
	for id, op := range file {
		sec, err := d.Node("#/paths/" + pointer(op.Path) + "/" + strings.ToLower(op.Method) + "/security")
		if err != nil {
			sec, _ = d.Node("#/security")
		}
		has := false
		list, _ := sec.([]any)
		for _, req := range list {
			if m, ok := req.(map[string]any); ok {
				if _, ok := m["githubRoleBasedAccessControl"]; ok {
					has = true
				}
			}
		}
		if want := slices.Contains(scopedOperations, id); has != want {
			t.Errorf("%s: githubRoleBasedAccessControl %v, Spec 7.4: only the scoped rows list it (%v)", id, has, want)
		}
	}
	oa := harness.OAProfile(t, ctenv.Version).Doc
	for _, name := range []string{"PostRunRepositoryInfo", "PostRunPullRequestSummary"} {
		for _, part := range []string{"properties", "required"} {
			a, err1 := oa.Node("#/components/schemas/" + name + "/" + part)
			b, err2 := d.Node("#/components/schemas/" + name + "/" + part)
			if err1 != nil || err2 != nil || !sameMembers(a, b) {
				t.Errorf("%s.%s: the copy differs from OA (Spec 7.4): OA %v, file %v", name, part, a, b)
			}
		}
	}
}

// sameMembers compares the keys of two objects, or the items of two lists
// of strings.
func sameMembers(a, b any) bool {
	keys := func(v any) []string {
		var out []string
		switch x := v.(type) {
		case map[string]any:
			for k := range x {
				out = append(out, k)
			}
		case []any:
			for _, s := range x {
				out = append(out, s.(string))
			}
		}
		sort.Strings(out)
		return out
	}
	return slices.Equal(keys(a), keys(b))
}

// CT-05 (Spec 13.2, Spec 7.11 steps 2 to 5 and 7): each of the 15 extension
// operations, one time for each documented status code, in both compatibility
// modes, against the seeded database, through the real authentication
// chain with the fake GitHub, with the local fake DepotAdmin; the null rules
// of the tables of Spec 7.4; the critic additions C-5, C-6 and C-13 of the
// M3 plan.
func TestCT05Conformance(t *testing.T) {
	e := ctenv.New(t)
	// The running job has a Pod and a node (Spec 7.4 null rules of podName
	// and nodeName).
	e.Exec(t, `UPDATE plumbline.job SET pod_name = 'renovate-job-1', node_name = 'node-a' WHERE id = $1`, e.Seed.Running)
	e.Exec(t, `UPDATE plumbline.job_attempt SET pod_name = 'renovate-job-1', node_name = 'node-a', started_at = claimed_at
 WHERE job_id = $1`, e.Seed.Running)
	h := harness.New(harness.ExtProfile(t, ctenv.Version))
	for _, mode := range harness.Modes {
		s := &suite{h: h, e: e, mode: mode, hs: e.Handlers(t, mode)}
		s.dp = depotHandlers{
			OK:      e.Handler(t, ctenv.Options{Mode: mode, Mod: depotOn, Depot: fakeDepot{}, KnownDomains: knownDomains}),
			Partial: e.Handler(t, ctenv.Options{Mode: mode, Mod: depotOn, Depot: fakeDepot{fail: true}, KnownDomains: knownDomains}),
			Off:     e.Handler(t, ctenv.Options{Mode: mode, Mod: depotOff, Depot: fakeDepot{}, KnownDomains: knownDomains}),
			NoAdmin: e.Handler(t, ctenv.Options{Mode: mode, Mod: depotOn, KnownDomains: knownDomains}),
			Broken: e.Handler(t, ctenv.Options{Mode: mode, Mod: depotOn, Depot: fakeDepot{}, KnownDomains: knownDomains,
				Pool: ctenv.BrokenPool(t)}),
		}
		t.Run(string(mode), func(t *testing.T) {
			t.Run("getPlumblineOpenAPI", s.openAPICases)
			t.Run("getJobDetail", s.jobDetailCases)
			t.Run("cancelJob", s.cancelCases)
			t.Run("getPostRunRepositoryInfo", s.postRunCases)
			t.Run("streamJobLog", s.streamCases)
			t.Run("depot", s.depotCases)
			t.Run("repo-cache", s.repoCacheCases)
			t.Run("listPools", s.poolCases)
			t.Run("api-keys", s.keyCases)
			t.Run("listAuditLog", s.auditCases)
			t.Run("api-disabled", s.disabledCases)
			t.Run("platform-tokens", s.platformCases)
			t.Run("rbac-unavailable", s.unavailableCases)
			t.Run("body-too-large", s.bodyLimitCases)
		})
	}
	h.CheckCoverage(t, extOperations)
	h.CheckSchemes(t, scopedOperations, []string{harness.SchemeSecret, harness.SchemeSecretPlain, harness.SchemeRBAC, harness.SchemeGrant})
	h.CheckSchemes(t, systemOperations, []string{harness.SchemeSecret, harness.SchemeGrant})
}

// Spec 7.4: GET /plumbline/v1/openapi.yaml serves the contract file,
// without authentication.
func (s *suite) openAPICases(t *testing.T) {
	w := s.do(t, s.hs.OK, cred{}, harness.Request{Op: "getPlumblineOpenAPI", Valid: true, Expect: 200})
	want, err := os.ReadFile(harness.ContractFile(t))
	if err != nil {
		t.Fatal(err)
	}
	if w.Body.String() != string(want) {
		t.Errorf("GET /plumbline/v1/openapi.yaml does not serve api/plumbline-v1.yaml (Spec 7.4)")
	}
}

func (s *suite) jobDetailCases(t *testing.T) {
	c, e := s.creds(), s.e
	job := func(id uuid.UUID) harness.Request {
		return harness.Request{Op: "getJobDetail", Path: p("jobId", id.String()), Valid: true, Expect: 200}
	}
	// Spec 7.4 "Job detail": an active job with a Pod, for a caller with
	// system and for a caller without it.
	run := object(t, s.do(t, s.hs.OK, c.sec, job(e.Seed.Running)))
	for _, f := range []string{"jobId", "repository", "organizationName", "state", "status", "reason", "priority",
		"checkedBranches", "addedAt", "attempts", "cancelRequested", "attemptList", "flags", "claimedAt", "pool", "logLocation",
		"podName", "nodeName", "queueName"} {
		nullRule(t, "running job", run, f, false)
	}
	for _, f := range []string{"plumblineOutcome", "completedAt", "durationMs", "repositoryStatusAfter", "peakMemoryBytes"} {
		nullRule(t, "running job", run, f, true)
	}
	if fl, _ := run["flags"].([]any); fl == nil || len(fl) != 0 {
		t.Errorf("running job: flags %v, Spec 7.4: an active job has []", run["flags"])
	}
	for _, other := range []cred{c.reader, c.grbac, c.plain} {
		m := object(t, s.do(t, s.hs.OK, other, job(e.Seed.Running)))
		wantNull := other.scheme != harness.SchemeSecretPlain
		nullRule(t, "running job, scheme "+other.scheme, m, "podName", wantNull)
		nullRule(t, "running job, scheme "+other.scheme, m, "nodeName", wantNull)
		if al, _ := m["attemptList"].([]any); len(al) == 1 {
			nullRule(t, "attempt, scheme "+other.scheme, al[0].(map[string]any), "podName", wantNull)
			nullRule(t, "attempt, scheme "+other.scheme, al[0].(map[string]any), "nodeName", wantNull)
		} else {
			t.Errorf("running job: attemptList %v, want one entry", m["attemptList"])
		}
	}
	// A pending job before the first claim.
	pend := object(t, s.do(t, s.hs.OK, c.grbac, job(e.Seed.Pending)))
	for _, f := range []string{"claimedAt", "startedAt", "pool", "sizeClass", "imageDigest", "renovateVersion", "podName",
		"nodeName", "logLocation", "plumblineOutcome", "completedAt", "durationMs", "exitCode", "error", "result"} {
		nullRule(t, "pending job", pend, f, true)
	}
	nullRule(t, "pending job", pend, "notBefore", false)
	nullRule(t, "pending job", pend, "requestedBy", false)
	if al, _ := pend["attemptList"].([]any); al == nil || len(al) != 0 || pend["state"] != "pending" {
		t.Errorf("pending job: state %v attemptList %v, Spec 7.4: [] before the first claim", pend["state"], pend["attemptList"])
	}
	// A finished job.
	fin := object(t, s.do(t, s.hs.OK, c.sec, job(e.Seed.Finished)))
	if fin["state"] != "finished" {
		t.Errorf("finished job: state %v", fin["state"])
	}
	for _, f := range []string{"plumblineOutcome", "completedAt", "durationMs", "queueName"} {
		nullRule(t, "finished job", fin, f, false)
	}
	nullRule(t, "finished job", fin, "notBefore", true)
	nullRule(t, "finished job", fin, "peakMemoryBytes", true)
	for _, banned := range []string{"valkeyUser", "valkey_user", "tokenExpiresAt", "claimedEpoch", "token"} {
		if _, ok := fin[banned]; ok {
			t.Errorf("finished job has %s; Spec 7.4 forbids it", banned)
		}
	}
	// The finished job with an error and artifact errors (the seed:
	// coderpunch/done-purged).
	var purged uuid.UUID
	if err := e.Admin.QueryRow(t.Context(), `SELECT h.id FROM plumbline.job_history h JOIN plumbline.repo r ON r.id = h.repo_id
 WHERE r.full_name = 'coderpunch/done-purged'`).Scan(&purged); err != nil {
		t.Fatal(err)
	}
	pm := object(t, s.do(t, s.hs.OK, c.sec, job(purged)))
	nullRule(t, "job with errors", pm, "error", false)
	nullRule(t, "job with errors", pm, "artifactErrors", false)
	nullRule(t, "job with errors", pm, "result", false)
	if res, ok := pm["result"].(map[string]any); ok {
		if hr, ok := res["httpRequests"].(map[string]any); !ok || hr == nil {
			t.Errorf("result.httpRequests %v; Spec 7.4: never null, {} if empty", res["httpRequests"])
		}
	}
	s.do(t, s.hs.OK, c.sec, harness.Request{Op: "getJobDetail", Path: p("jobId", "not-a-uuid"), Expect: 400})
	w := s.do(t, s.hs.OK, c.sec, harness.Request{Op: "getJobDetail", Path: p("jobId", uuid.NewString()), Valid: true, Expect: 404})
	code(t, w, "job-not-found")
	s.do(t, s.hs.OK, c.outsider, withExpect(job(e.Seed.Running), 403, true))
	// Spec 8.4: system gives no RBAC scope; a named object gets 403.
	s.do(t, s.hs.OK, c.gsys, withExpect(job(e.Seed.Running), 403, true))
	s.authCases(t, job(e.Seed.Running), s.hs.Broken)
}

func (s *suite) cancelCases(t *testing.T) {
	c, e := s.creds(), s.e
	cancel := func(id uuid.UUID, status int) harness.Request {
		return harness.Request{Op: "cancelJob", Path: p("jobId", id.String()), Valid: true, Expect: status}
	}
	n := 0
	pending := func() uuid.UUID {
		n++
		_, repo := e.Repo(t, "coderpunch/cancel-"+string(s.mode)+"-"+uuid.NewString()[:8])
		id := uuid.New()
		e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority) VALUES ($1, $2, 'api-request', 50)`, id, repo)
		return id
	}
	// Spec 7.4 "Cancel": a pending job moves into the history with outcome
	// cancelled and EE status purged.
	id := pending()
	w := s.do(t, s.hs.OK, c.sec, cancel(id, 200))
	if m := object(t, w); m["state"] != "cancelled" || m["jobId"] != id.String() {
		t.Errorf("cancel of a pending job: %s", w.Body.String())
	}
	if e.Int(t, `SELECT count(*) FROM plumbline.job_history WHERE id = $1 AND outcome = 'cancelled'`, id) != 1 ||
		e.Int(t, `SELECT count(*) FROM plumbline.job WHERE id = $1`, id) != 0 {
		t.Errorf("cancel of a pending job: no history row with outcome cancelled (Spec 7.4)")
	}
	s.do(t, s.hs.OK, c.reader, cancel(pending(), 200))
	s.do(t, s.hs.OK, c.grbac, cancel(pending(), 200))
	s.do(t, s.hs.OK, c.plain, cancel(pending(), 200))
	// An active job gets a job_cancel row.
	act := e.ActiveJob(t, "coderpunch/cancel-active-"+string(s.mode))
	w = s.do(t, s.hs.OK, c.sec, cancel(act.ID, 202))
	if m := object(t, w); m["state"] != "cancel-requested" {
		t.Errorf("cancel of an active job: %s", w.Body.String())
	}
	if e.Int(t, `SELECT count(*) FROM plumbline.job_cancel WHERE job_id = $1`, act.ID) != 1 {
		t.Errorf("cancel of an active job: no job_cancel row (Spec 7.4)")
	}
	w = s.do(t, s.hs.OK, c.sec, cancel(e.Seed.Finished, 409))
	code(t, w, "job-finished")
	if !contains(w, `"reason":"job-finished"`) {
		t.Errorf("409 of the extension API in mode %s: %s; Spec 7.2: always strict, the machine code in reason", s.mode, w.Body.String())
	}
	code(t, s.do(t, s.hs.OK, c.sec, cancel(uuid.New(), 404)), "job-not-found")
	s.do(t, s.hs.OK, c.sec, harness.Request{Op: "cancelJob", Path: p("jobId", "x"), Expect: 400})
	s.do(t, s.hs.OK, c.outsider, withExpect(cancel(pending(), 403), 403, false))
	s.authCases(t, cancel(pending(), 0), s.hs.Broken)
}

func (s *suite) postRunCases(t *testing.T) {
	c, e := s.creds(), s.e
	pr := func(repo string, status int) harness.Request {
		return harness.Request{Op: "getPostRunRepositoryInfo", Path: p("orgRepo", repo), Valid: true, Expect: status}
	}
	w := s.do(t, s.hs.OK, c.sec, pr(e.Seed.Reported, 200))
	m := object(t, w)
	if m["status"] != "onboarded" || m["result"] != "done" {
		t.Errorf("post-run: %s; Spec 7.4: the mapped status and the CLI result", w.Body.String())
	}
	st, ok := m["prStats"].(map[string]any)
	if !ok {
		t.Fatalf("post-run without prStats: %s; Spec 7.4: always present", w.Body.String())
	}
	// The seed has 2 open, 2 merged, 1 closed (ignored) pull requests.
	if st["open"] != 2.0 || st["merged"] != 2.0 || st["closed"] != 1.0 || st["total"] != 5.0 {
		t.Errorf("post-run prStats %v; want open 2, merged 2, closed 1, total 5 with the ignored row (Spec 7.4)", st)
	}
	for _, cr := range []cred{c.plain, c.reader, c.grbac} {
		s.do(t, s.hs.OK, cr, pr(e.Seed.Reported, 200))
	}
	s.do(t, s.hs.OK, c.gsys, pr(e.Seed.Reported, 403)) // Spec 8.4: system gives no RBAC scope
	w = s.do(t, s.hs.OK, c.sec, pr("coderpunch/status-new", 404))
	code(t, w, "job-not-found")
	if !contains(w, "the repository has no finished job") {
		t.Errorf("post-run without a finished job: %s (Spec 7.4 message)", w.Body.String())
	}
	code(t, s.do(t, s.hs.OK, c.sec, pr("coderpunch/nothing", 404)), "repo-not-installed")
	s.do(t, s.hs.OK, c.sec, harness.Request{Op: "getPostRunRepositoryInfo", Path: p("orgRepo", "coderpunch"), Expect: 400})
	s.do(t, s.hs.OK, c.outsider, pr(e.Seed.Reported, 403))
	s.authCases(t, pr(e.Seed.Reported, 0), s.hs.Broken)
}

func (s *suite) depotCases(t *testing.T) {
	c := s.creds()
	t.Run("getDepotStats", func(t *testing.T) {
		rq := harness.Request{Op: "getDepotStats", Valid: true, Expect: 200}
		m := object(t, s.do(t, s.dp.OK, c.sec, rq))
		total, _ := m["total"].(map[string]any)
		tt, _ := total["total"].(map[string]any)
		if tt["entries"] != 6.0 || tt["bytes"] != 200.0 {
			t.Errorf("getDepotStats total %v; Spec 7.4: the sum over the replicas at total.total", total)
		}
		if reps, _ := m["replicas"].([]any); len(reps) != 2 {
			t.Errorf("getDepotStats replicas %v, want one entry for each replica", m["replicas"])
		}
		s.do(t, s.dp.OK, c.gsys, rq)
		s.do(t, s.dp.OK, c.plain, rq)
		w := s.do(t, s.dp.Partial, c.sec, withExpect(rq, 502, true))
		code(t, w, "depot-partial")
		if pm := object(t, w); pm["total"] != nil {
			t.Errorf("the 502 body has total: %s (Spec 7.4: no total)", w.Body.String())
		}
		code(t, s.do(t, s.dp.Off, c.sec, withExpect(rq, 404, true)), "depot-disabled")
		s.do(t, s.dp.OK, cred{}, withExpect(rq, 401, false))
		s.do(t, s.dp.OK, c.bad, withExpect(rq, 401, false))
		s.do(t, s.dp.OK, c.limited, withExpect(rq, 403, false))
		s.do(t, s.dp.NoAdmin, c.sec, withExpect(rq, 500, true))
	})
	t.Run("purgeDepotHttp", func(t *testing.T) {
		rq := harness.Request{Op: "purgeDepotHttp", Body: `{"host":"nodejs.org"}`, Valid: true, Expect: 200}
		before := s.auditCount(t, "depot.purge")
		w := s.do(t, s.dp.OK, c.sec, rq)
		if strings.TrimSpace(w.Body.String()) != `{"deleted":3}` {
			t.Errorf("purge: %s; Spec 7.4: exactly {\"deleted\": n}, the sum over the replicas", w.Body.String())
		}
		if n := s.auditCount(t, "depot.purge") - before; n != 1 {
			t.Errorf("purge: %d audit rows depot.purge, want 1 (Spec 7.4)", n)
		}
		s.do(t, s.dp.OK, c.gsys, harness.Request{Op: "purgeDepotHttp", Body: `{"url":"https://nodejs.org/dist/index.json"}`,
			Valid: true, Expect: 200})
		w = s.do(t, s.dp.Partial, c.sec, withExpect(rq, 502, true))
		code(t, w, "depot-partial")
		if !contains(w, `"deleted":3`) || !contains(w, `"error":"timeout"`) {
			t.Errorf("purge 502: %s; Spec 7.4: replicas[].deleted and replicas[].error", w.Body.String())
		}
		for _, bad := range []string{`{"url":"https://a.example/x","host":"a.example"}`, `{"url":"http://a.example/"}`,
			`{"host":"Nodejs.org"}`, `{"host":"10.0.0.1"}`, `{"url":"https://u:p@a.example/"}`, `{}`, `not json`} {
			code(t, s.do(t, s.dp.OK, c.sec, harness.Request{Op: "purgeDepotHttp", Body: bad, Expect: 400}), "invalid-body")
		}
		code(t, s.do(t, s.dp.Off, c.sec, withExpect(rq, 404, true)), "depot-disabled")
		s.do(t, s.dp.OK, cred{}, withExpect(rq, 401, false))
		s.do(t, s.dp.OK, c.bad, withExpect(rq, 401, false))
		s.do(t, s.dp.OK, c.limited, withExpect(rq, 403, false))
		s.do(t, s.dp.Broken, c.sec, withExpect(rq, 500, true))
	})
	t.Run("purgeDepotKv", func(t *testing.T) {
		s.e.Exec(t, `DELETE FROM plumbline.task WHERE action = 'depot-kv-purge'`)
		rq := harness.Request{Op: "purgeDepotKv", Body: `{"domain":"coderpunch"}`, Valid: true, Expect: 202}
		before := s.auditCount(t, "depot.kv-purge")
		first := object(t, s.do(t, s.dp.OK, c.sec, rq))["taskId"]
		second := object(t, s.do(t, s.dp.OK, c.gsys, rq))["taskId"]
		if first == nil || first != second {
			t.Errorf("kv purge: task %v then %v; Spec 7.4: an equal waiting task absorbs the call", first, second)
		}
		if n := s.e.Int(t, `SELECT count(*) FROM plumbline.task WHERE action = 'depot-kv-purge' AND state = 'pending'`); n != 1 {
			t.Errorf("kv purge: %d waiting tasks, want 1 (Spec 4.10 dedup)", n)
		}
		if n := s.auditCount(t, "depot.kv-purge") - before; n != 2 {
			t.Errorf("kv purge: %d audit rows, want one for each call (Spec 7.4)", n)
		}
		code(t, s.do(t, s.dp.OK, c.sec, harness.Request{Op: "purgeDepotKv", Body: `{"domain":"nope"}`, Valid: true, Expect: 404}),
			"domain-not-found")
		code(t, s.do(t, s.dp.OK, c.sec, harness.Request{Op: "purgeDepotKv", Body: `{"domain":"Bad Domain!"}`, Valid: true, Expect: 404}),
			"domain-not-found")
		code(t, s.do(t, s.dp.OK, c.sec, harness.Request{Op: "purgeDepotKv", Body: `{"domain":1}`, Expect: 400}), "invalid-body")
		code(t, s.do(t, s.dp.OK, c.sec, harness.Request{Op: "purgeDepotKv", Body: `{}`, Expect: 400}), "invalid-body")
		code(t, s.do(t, s.dp.Off, c.sec, withExpect(rq, 404, true)), "depot-disabled")
		s.do(t, s.dp.OK, cred{}, withExpect(rq, 401, false))
		s.do(t, s.dp.OK, c.bad, withExpect(rq, 401, false))
		s.do(t, s.dp.OK, c.limited, withExpect(rq, 403, false))
		s.do(t, s.dp.Broken, c.sec, withExpect(rq, 500, true))
	})
}

func (s *suite) repoCacheCases(t *testing.T) {
	c, e := s.creds(), s.e
	repo := "coderpunch/cache-" + string(s.mode)
	_, repoID := e.Repo(t, repo)
	gens := func(n int) {
		for g := 1; g <= n; g++ {
			e.Exec(t, `INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, $2, '\x28b52ffd', 10, 4, sha256('x'::bytea), gen_random_uuid())`, repoID, g)
		}
	}
	t.Run("rollbackRepoCache", func(t *testing.T) {
		gens(2)
		rq := harness.Request{Op: "rollbackRepoCache", Path: p("orgRepo", repo), Valid: true, Expect: 200}
		before := s.auditCount(t, "repo-cache.rollback")
		m := object(t, s.do(t, s.hs.OK, c.sec, rq))
		if m["deletedGeneration"] != 2.0 || m["currentGeneration"] != 1.0 {
			t.Errorf("roll back: %v; want deletedGeneration 2, currentGeneration 1 (Spec 7.4)", m)
		}
		m = object(t, s.do(t, s.hs.OK, c.gsys, rq))
		if m["deletedGeneration"] != 1.0 || m["currentGeneration"] != nil {
			t.Errorf("roll back of the last copy: %v; want currentGeneration null (Spec 7.4)", m)
		}
		if n := s.auditCount(t, "repo-cache.rollback") - before; n != 2 {
			t.Errorf("roll back: %d audit rows, want 2 (Spec 7.4)", n)
		}
		code(t, s.do(t, s.hs.OK, c.sec, withExpect(rq, 404, true)), "repo-cache-not-found")
		code(t, s.do(t, s.hs.OK, c.sec, harness.Request{Op: "rollbackRepoCache", Path: p("orgRepo", "coderpunch/nothing"),
			Valid: true, Expect: 404}), "repo-not-installed")
		s.do(t, s.hs.OK, c.sec, harness.Request{Op: "rollbackRepoCache", Path: p("orgRepo", "coderpunch"), Expect: 400})
		gens(1)
		s.do(t, s.hs.OK, c.plain, rq)
		s.authCases(t, rq, s.hs.Broken)
	})
	t.Run("deleteRepoCache", func(t *testing.T) {
		gens(3)
		rq := harness.Request{Op: "deleteRepoCache", Path: p("orgRepo", repo), Valid: true, Expect: 200}
		before := s.auditCount(t, "repo-cache.delete")
		if w := s.do(t, s.hs.OK, c.sec, rq); strings.TrimSpace(w.Body.String()) != `{"deleted":3}` {
			t.Errorf("delete: %s, want {\"deleted\":3}", w.Body.String())
		}
		if w := s.do(t, s.hs.OK, c.gsys, rq); strings.TrimSpace(w.Body.String()) != `{"deleted":0}` {
			t.Errorf("delete without a copy: %s; Spec 7.4: 200 also for 0", w.Body.String())
		}
		if n := s.auditCount(t, "repo-cache.delete") - before; n != 2 {
			t.Errorf("delete: %d audit rows, want 2 (Spec 7.4)", n)
		}
		// Spec 7.4: a removed repository is accepted.
		s.do(t, s.hs.OK, c.plain, harness.Request{Op: "deleteRepoCache", Path: p("orgRepo", "gone/repo"), Valid: true, Expect: 200})
		code(t, s.do(t, s.hs.OK, c.sec, harness.Request{Op: "deleteRepoCache", Path: p("orgRepo", "coderpunch/nothing"),
			Valid: true, Expect: 404}), "repo-not-installed")
		s.do(t, s.hs.OK, c.sec, harness.Request{Op: "deleteRepoCache", Path: p("orgRepo", "-/x"), Expect: 400})
		s.authCases(t, rq, s.hs.Broken)
	})
}

// poolCases: Spec 7.4 "Pools" and M3 critic addition C-13: one object for
// each pool in the order of the file; configCheck.configChecksum is never
// null, also without a pool_state row and without any row.
func (s *suite) poolCases(t *testing.T) {
	c := s.creds()
	rq := harness.Request{Op: "listPools", Valid: true, Expect: 200}
	pools := array(t, s.do(t, s.hs.OK, c.sec, rq))
	var names []string
	for _, pl := range pools {
		names = append(names, pl["name"].(string))
	}
	if !slices.Equal(names, []string{ctenv.PoolDefault, ctenv.PoolExec, ctenv.PoolSpare}) {
		t.Fatalf("listPools order %v, Spec 7.4: the order of the YAML file", names)
	}
	check := func(i int) map[string]any { cc, _ := pools[i]["configCheck"].(map[string]any); return cc }
	if pools[0]["renovateVersion"] != "45.3.2" || check(0)["state"] != "passed" || check(0)["configChecksum"] != "c0ffee01" {
		t.Errorf("pool default: %v", pools[0])
	}
	nullRule(t, "pool default configCheck", check(0), "finishedAt", false)
	if pools[1]["exec"] != true || pools[0]["exec"] != false {
		t.Errorf("exec flags %v %v, Spec 7.4: true for a pool that allows commands", pools[0]["exec"], pools[1]["exec"])
	}
	nullRule(t, "pool exec", pools[1], "renovateVersion", true)
	if check(1)["configChecksum"] != "deadbeef" || check(1)["state"] != "failed" || check(1)["message"] == nil {
		t.Errorf("pool exec configCheck %v; Spec 7.4: without a pool_state row the newest pool_check row", check(1))
	}
	if cs, ok := check(2)["configChecksum"]; !ok || cs != "" || check(2)["state"] != "pending" {
		t.Errorf("pool spare configCheck %v; Spec 7.4 and C-13: configChecksum \"\" and state pending, never null", check(2))
	}
	nullRule(t, "pool spare configCheck", check(2), "message", true)
	nullRule(t, "pool spare configCheck", check(2), "finishedAt", true)
	for _, pl := range pools {
		if aj, ok := pl["activeJobs"].([]any); !ok || aj == nil {
			t.Errorf("pool %v: activeJobs %v; Spec 7.4: never null, [] if empty", pl["name"], pl["activeJobs"])
		}
	}
	if aj, _ := pools[0]["activeJobs"].([]any); len(aj) == 0 {
		t.Errorf("pool default has no active job; the seed has jobs claimed by default")
	}
	s.do(t, s.hs.OK, c.gsys, rq)
	s.do(t, s.hs.OK, c.plain, rq)
	s.authCases(t, rq, s.hs.Broken)
}

// keyCases: Spec 7.4 "API keys" and Spec 8.3.
func (s *suite) keyCases(t *testing.T) {
	c, e := s.creds(), s.e
	list := harness.Request{Op: "listApiKeys", Valid: true, Expect: 200}
	keys := array(t, s.do(t, s.hs.OK, c.sec, list))
	if len(keys) < 3 {
		t.Fatalf("listApiKeys: %d keys, the seed has 3", len(keys))
	}
	for i, k := range keys {
		for _, banned := range []string{"secret", "secretHash", "hash", "secret_hash"} {
			if _, ok := k[banned]; ok {
				t.Errorf("listApiKeys item has %s; Spec 7.4: never the secret, never the hash", banned)
			}
		}
		if i > 0 && k["createdAt"].(string) > keys[i-1]["createdAt"].(string) {
			t.Errorf("listApiKeys order: %v before %v; Spec 7.4: newest createdAt first", keys[i-1]["createdAt"], k["createdAt"])
		}
	}
	s.do(t, s.hs.OK, c.gsys, list)
	s.do(t, s.hs.OK, c.plain, list)
	s.authCases(t, list, s.hs.Broken)

	create := func(body string, status int, valid bool) harness.Request {
		return harness.Request{Op: "createApiKey", Body: body, Valid: valid, Expect: status}
	}
	before := s.auditCount(t, "api-key.create")
	w := s.do(t, s.hs.OK, c.sec, create(`{"name":"ct reader","scopes":["repo:read@coderpunch/reported","repo:read@coderpunch/reported","org:read@coderpunch"]}`, 201, true))
	m := object(t, w)
	secret, _ := m["secret"].(string)
	if !strings.HasPrefix(secret, "plb_"+m["id"].(string)+"_") {
		t.Fatalf("createApiKey: the secret is not plb_<id>_<secret> (Spec 7.4)")
	}
	if sc, _ := m["scopes"].([]any); len(sc) != 2 || sc[0] != "repo:read@coderpunch/reported" || sc[1] != "org:read@coderpunch" {
		t.Errorf("createApiKey scopes %v; Spec 7.4: a duplicate goes, the order of the first occurrences stays", m["scopes"])
	}
	nullRule(t, "new key", m, "lastUsedAt", true)
	nullRule(t, "new key", m, "revokedAt", true)
	if n := s.auditCount(t, "api-key.create") - before; n != 1 {
		t.Errorf("createApiKey: %d audit rows, want 1 (Spec 7.4)", n)
	}
	for _, k := range array(t, s.do(t, s.hs.OK, c.sec, list)) {
		if k["id"] == m["id"] {
			if _, ok := k["secret"]; ok {
				t.Errorf("listApiKeys shows the secret of a new key")
			}
		}
	}
	// The new key works on its scope (Spec 8.3).
	newKey := cred{"Bearer " + secret, harness.SchemeGrant}
	s.do(t, s.hs.OK, newKey, harness.Request{Op: "getPostRunRepositoryInfo", Path: p("orgRepo", s.e.Seed.Reported), Valid: true, Expect: 200})
	s.do(t, s.hs.OK, c.gsys, create(`{"name":"ct short","scopes":["system"],"expiresIn":"1h"}`, 201, true))
	s.do(t, s.hs.OK, c.plain, create(`{"name":"ct plain","scopes":["org:read@coderpunch"]}`, 201, true))
	for _, bad := range []string{
		`{"name":"` + strings.Repeat("n", 101) + `","scopes":["system"]}`,
		`{"name":"tab\u0009name","scopes":["system"]}`,
		`{"name":"x","scopes":["no such scope"]}`,
		`{"name":"x","scopes":["system"],"expiresIn":"-1h"}`,
		`{"name":"x","scopes":["system"],"expiresIn":"876000h"}`,
		`{"name":"x","scopes":["system"],"extra":1}`,
		`{"name":"x","scopes":[]}`,
		`not json`,
	} {
		code(t, s.do(t, s.hs.OK, c.sec, create(bad, 400, false)), "invalid-body")
	}
	// Spec 8.3: a scope that the caller does not hold gets 403.
	s.do(t, s.hs.OK, c.grbac, create(`{"name":"x","scopes":["org:write@coderpunch","system"]}`, 403, true))
	s.authCases(t, create(`{"name":"ct auth","scopes":["org:read@coderpunch"]}`, 0, true), s.hs.Broken)

	revoke := func(id string, status int) harness.Request {
		return harness.Request{Op: "revokeApiKey", Path: p("id", id), Valid: true, Expect: status}
	}
	before = s.auditCount(t, "api-key.revoke")
	s.do(t, s.hs.OK, c.sec, revoke(m["id"].(string), 204))
	s.do(t, s.hs.OK, c.gsys, revoke(m["id"].(string), 204)) // Spec 7.4: 204 also for a revoked key
	if n := s.auditCount(t, "api-key.revoke") - before; n != 2 {
		t.Errorf("revokeApiKey: %d audit rows, want 2 (Spec 7.4)", n)
	}
	if e.Int(t, `SELECT count(*) FROM plumbline.api_key WHERE id = $1 AND revoked_at IS NOT NULL`, m["id"]) != 1 {
		t.Errorf("revokeApiKey: revoked_at is not set")
	}
	s.do(t, s.hs.OK, newKey, harness.Request{Op: "getPostRunRepositoryInfo", Path: p("orgRepo", s.e.Seed.Reported), Expect: 401})
	s.do(t, s.hs.OK, c.plain, revoke(m["id"].(string), 204))
	code(t, s.do(t, s.hs.OK, c.sec, revoke("zzzzzzzz", 404)), "api-key-not-found")
	s.authCases(t, revoke(m["id"].(string), 0), s.hs.Broken)
}

// auditCases: Spec 7.4 "Audit log".
func (s *suite) auditCases(t *testing.T) {
	c := s.creds()
	rq := func(query ...string) harness.Request {
		return harness.Request{Op: "listAuditLog", Query: q(query...), Valid: true, Expect: 200}
	}
	w := s.do(t, s.hs.OK, c.sec, rq())
	items := array(t, w)
	if len(items) != 100 || w.Header().Get("x-next-cursor") == "" {
		t.Fatalf("listAuditLog: %d items, cursor %q; the seed has more than one page of 100", len(items), w.Header().Get("x-next-cursor"))
	}
	for i, it := range items {
		if i > 0 && it["at"].(string) > items[i-1]["at"].(string) {
			t.Errorf("listAuditLog order: %v before %v; Spec 7.4: newest first", items[i-1]["at"], it["at"])
		}
		if d, ok := it["details"].(map[string]any); !ok || d == nil {
			t.Errorf("audit item details %v; Spec 7.4: never null, {} if empty", it["details"])
		}
		nullRule(t, "audit item", it, "actor", false)
	}
	cur := w.Header().Get("x-next-cursor")
	page2 := array(t, s.do(t, s.hs.OK, c.gsys, rq("cursor", cur)))
	if len(page2) == 0 || page2[0]["id"] == items[len(items)-1]["id"] {
		t.Errorf("listAuditLog page 2: %d items; the cursor repeats or loses items", len(page2))
	}
	for _, it := range array(t, s.do(t, s.hs.OK, c.plain, rq("actor", "server-secret", "action", "job.enqueue", "limit", "1000"))) {
		if it["actor"] != "server-secret" || it["action"] != "job.enqueue" {
			t.Errorf("listAuditLog actor and action filters: %v", it)
		}
	}
	if got := array(t, s.do(t, s.hs.OK, c.sec, rq("from", "2026-12-01T00:00:00Z", "to", "2026-11-01T00:00:00+01:00"))); len(got) != 0 {
		t.Errorf("listAuditLog from after to: %d items; Spec 7.4: an empty list", len(got))
	}
	s.do(t, s.hs.OK, c.sec, rq("from", "2020-01-01T00:00:00.5+02:00", "to", "2999-01-01T00:00:00Z", "limit", "1"))
	for _, bad := range [][]string{{"from", "yesterday"}, {"to", "2026-13-01"}, {"actor", strings.Repeat("a", 257)},
		{"action", strings.Repeat("b", 257)}, {"limit", "0"}, {"cursor", "bogus"}} {
		s.do(t, s.hs.OK, c.sec, withExpect(rq(bad...), 400, false))
	}
	s.authCases(t, rq(), s.hs.Broken)
}

// disabledCases: Spec 7.4 and Spec 7.1: every path except the OpenAPI file
// needs the master switch and api.enableExtension; with a switch off the
// answer is 404 api-disabled. Q-52: no Renovate-EE-Version (the harness
// checks each answer).
func (s *suite) disabledCases(t *testing.T) {
	c := s.creds()
	for _, op := range extOperations[1:] {
		rq, _ := s.success(t, op)
		for _, h := range []http.Handler{s.hs.Off, s.hs.MasterOff} {
			code(t, s.do(t, h, c.sec, withExpect(rq, 404, rq.Valid)), "api-disabled")
		}
	}
	s.do(t, s.hs.MasterOff, cred{}, harness.Request{Op: "getPlumblineOpenAPI", Valid: true, Expect: 200})
}
