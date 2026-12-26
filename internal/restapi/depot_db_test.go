package restapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/jobapi"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// depotConfig is testConfig with the tenant coderpunch and a repository
// rule with hostRulesFiles, so that the known domains are coderpunch and
// coderpunch.cs<12 hex> (Spec 6.3, Spec 7.4).
func depotConfig() *config.Config {
	cfg := testConfig("strict")
	cfg.Tenants = []config.Tenant{{ID: "coderpunch", Orgs: []string{"coderpunch"}}}
	cfg.RepositoryRules = []config.RepositoryRule{{HostRulesFiles: []config.Path{"/etc/plumbline/tenants/extra.json"}}}
	return cfg
}

func newDepotHandler(t *testing.T, e *env, cfg *config.Config, f DepotAdmin) *Handler {
	t.Helper()
	o := testOptions(e.API, cfg)
	o.Depot = f
	return New(o).(*Handler)
}

// IT-13 (API part), Spec 7.4, Spec 8.3: the purge of one URL and of one
// host; 200 with exactly {"deleted": n}; one audit row depot.purge with
// the target depot-http:<host> and the details url without its query, or
// host, and deleted (C-4, C-6).
func TestDepotPurge(t *testing.T) {
	e := newEnv(t)
	f := &fakeDepot{purge: []depotwire.ReplicaResult{
		{Replica: "depot-http-0", Deleted: i64(3)}, {Replica: "depot-http-1", Deleted: i64(4)}}}
	h := newDepotHandler(t, e, depotConfig(), f)

	w := do(h, "POST", "/plumbline/v1/depot/purge", `{"url": "https://nodejs.org/dist/index.json?token=secret-value"}`, authBearer)
	if w.Code != 200 || w.Body.String() != `{"deleted":7}`+"\n" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	checkContract(t, opDepotPurge, w)
	if f.lastReq.URL != "https://nodejs.org/dist/index.json?token=secret-value" || f.lastReq.Host != "" {
		t.Fatalf("request to the replicas %+v", f.lastReq)
	}
	w = do(h, "POST", "/plumbline/v1/depot/purge", `{"host": "nodejs.org"}`, authBearer)
	if w.Code != 200 || w.Body.String() != `{"deleted":7}`+"\n" || f.lastReq.Host != "nodejs.org" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	rows := e.audits(t, "depot.purge")
	if len(rows) != 2 {
		t.Fatalf("audit rows %+v", rows)
	}
	for i, want := range []map[string]any{
		{"url": "https://nodejs.org/dist/index.json", "deleted": 7.0},
		{"host": "nodejs.org", "deleted": 7.0},
	} {
		r := rows[i]
		if r.Result != "ok" || r.Actor != "server-secret" || r.Target == nil || *r.Target != "depot-http:nodejs.org" ||
			!equalJSON(r.Details, want) {
			t.Fatalf("row %d: %+v %v", i, r, r.Details)
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log WHERE details::text LIKE '%secret-value%'`); n != 0 {
		t.Fatal("an audit row has the URL query")
	}
}

// cancelDepot is a fakeDepot whose Purge ends the request context after the
// fan-out, as a client that closes the connection at that moment.
type cancelDepot struct {
	*fakeDepot
	cancel context.CancelFunc
}

func (f cancelDepot) Purge(ctx context.Context, req depotwire.PurgeRequest) (int64, []depotwire.ReplicaResult, bool) {
	n, res, ok := f.fakeDepot.Purge(ctx, req)
	f.cancel()
	return n, res, ok
}

// Spec 8.3 (result ok: the action ran; failed: the action started and gave
// an error), Spec 7.4 (one audit row for each call): the replicas deleted
// their entries, so a request context that ends after the fan-out must not
// turn the row into failed. The row is ok with the deleted sum, and it is
// the only row.
func TestDepotPurgeClientGoneAfterFanOut(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := cancelDepot{fakeDepot: &fakeDepot{purge: []depotwire.ReplicaResult{
		{Replica: "depot-http-0", Deleted: i64(3)}, {Replica: "depot-http-1", Deleted: i64(4)}}}, cancel: cancel}
	h := newDepotHandler(t, e, depotConfig(), f)
	r := httptest.NewRequest("POST", "/plumbline/v1/depot/purge", strings.NewReader(`{"url": "https://nodejs.org/dist/index.json"}`))
	r.Host = "plumbline.lan.example"
	r.Header.Set("Authorization", authBearer)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(ctx))
	if w.Code != 200 || w.Body.String() != `{"deleted":7}`+"\n" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	rows := e.audits(t, "depot.purge")
	if len(rows) != 1 || rows[0].Result != "ok" || rows[0].Target == nil || *rows[0].Target != "depot-http:nodejs.org" ||
		!equalJSON(rows[0].Details, map[string]any{"url": "https://nodejs.org/dist/index.json", "deleted": 7.0}) {
		t.Fatalf("audit rows %+v", rows)
	}
}

// Spec 7.4, Spec 8.3 (design choice M2 Q-68): a replica that does not
// answer gives 502 depot-partial with replicas[].deleted and
// replicas[].error; the failed row has url or host, the sum of the
// replicas that answered and the code. A body that fails the checks gets
// 400 invalid-body and a failed row with the code.
func TestDepotPurgePartial(t *testing.T) {
	e := newEnv(t)
	f := &fakeDepot{purge: []depotwire.ReplicaResult{
		{Replica: "depot-http-0", Deleted: i64(3)}, {Replica: "depot-http-1", Error: depotwire.ErrTimeout}}}
	h := newDepotHandler(t, e, depotConfig(), f)
	w := do(h, "POST", "/plumbline/v1/depot/purge", `{"url": "https://nodejs.org/dist/index.json?x=1"}`, authBearer)
	b := wantError(t, w, 502, "depot-partial")
	checkContract(t, opDepotPurge, w)
	if b.Message != "1 of 2 depot-http replicas did not answer" {
		t.Fatalf("%+v", b)
	}
	var body struct {
		Replicas []any `json:"replicas"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !equalJSON(body.Replicas, []any{map[string]any{"replica": "depot-http-0", "deleted": 3.0},
		map[string]any{"replica": "depot-http-1", "error": "timeout"}}) {
		t.Fatalf("replicas %v", body.Replicas)
	}
	w = do(h, "POST", "/plumbline/v1/depot/purge", `{"url": "https://nodejs.org/", "host": "nodejs.org"}`, authBearer)
	wantError(t, w, 400, "invalid-body")
	checkContract(t, opDepotPurge, w)
	if f.count() != 1 {
		t.Fatalf("%d calls; a refused body must send none", f.count())
	}
	rows := e.audits(t, "depot.purge")
	if len(rows) != 2 || rows[0].Result != "failed" || *rows[0].Target != "depot-http:nodejs.org" ||
		!equalJSON(rows[0].Details, map[string]any{"url": "https://nodejs.org/dist/index.json", "deleted": 3.0, "code": "depot-partial"}) ||
		rows[1].Result != "failed" || rows[1].Target != nil || !equalJSON(rows[1].Details, map[string]any{"code": "invalid-body"}) {
		t.Fatalf("audit %+v", rows)
	}
}

// IT-13, Spec 7.4, Spec 4.10.2: the depot-kv purge inserts one task
// depot-kv-purge (executor controller, type internal, reason api-request,
// payload {"domain": ...}, dedup ID of the domain, priority 70); a second
// call while the task waits answers the same taskId and inserts no second
// task; a credential-set domain is known; each call writes one audit row
// depot.kv-purge with the taskId; an unknown domain gets 404 and a failed
// row.
func TestDepotKVPurge(t *testing.T) {
	e := newEnv(t)
	cfg := depotConfig()
	h := newDepotHandler(t, e, cfg, nil)
	var ids []string
	for range 2 {
		w := do(h, "POST", "/plumbline/v1/depot/kv/purge", `{"domain": "coderpunch"}`, authBearer)
		if w.Code != 202 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		checkContract(t, opDepotKVPurge, w)
		ids = append(ids, decode[TaskIDResponse](t, w).TaskID)
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("task IDs %v", ids)
	}
	var (
		executor, typ, action, reason, dedup string
		priority                             int
		payload                              map[string]any
	)
	if err := e.Admin.QueryRow(context.Background(), `SELECT executor, type, action, reason, dedup_key, priority, payload
  FROM plumbline.task WHERE id = $1`, ids[0]).Scan(&executor, &typ, &action, &reason, &dedup, &priority, &payload); err != nil {
		t.Fatal(err)
	}
	if executor != "controller" || typ != "internal" || action != "depot-kv-purge" || reason != "api-request" ||
		dedup != "depot-kv-purge:coderpunch" || priority != 70 || !equalJSON(payload, map[string]any{"domain": "coderpunch"}) {
		t.Fatalf("task %s %s %s %s %s %d %v", executor, typ, action, reason, dedup, priority, payload)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task`); n != 1 {
		t.Fatalf("%d tasks", n)
	}

	// A credential-set domain of the repository rule is known.
	var csDomain string
	for d := range jobconfig.KnownDomainIDs(cfg) {
		if strings.Contains(d, ".cs") {
			csDomain = d
		}
	}
	w := do(h, "POST", "/plumbline/v1/depot/kv/purge", `{"domain": "`+csDomain+`"}`, authBearer)
	if w.Code != 202 || csDomain == "" {
		t.Fatalf("%q: %d %s", csDomain, w.Code, w.Body.String())
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.task`); n != 2 {
		t.Fatalf("%d tasks", n)
	}
	wantError(t, do(h, "POST", "/plumbline/v1/depot/kv/purge", `{"domain": "other"}`, authBearer), 404, "domain-not-found")
	wantError(t, do(h, "POST", "/plumbline/v1/depot/kv/purge", `{"domain": "plb:*"}`, authBearer), 404, "domain-not-found")

	rows := e.audits(t, "depot.kv-purge")
	if len(rows) != 5 {
		t.Fatalf("audit rows %+v", rows)
	}
	for i := range 2 {
		if rows[i].Result != "ok" || *rows[i].Target != "depot-kv:coderpunch" || !equalJSON(rows[i].Details, map[string]any{"taskId": ids[0]}) {
			t.Fatalf("row %d %+v", i, rows[i])
		}
	}
	if *rows[2].Target != "depot-kv:"+csDomain || rows[3].Result != "failed" || *rows[3].Target != "depot-kv:other" ||
		!equalJSON(rows[3].Details, map[string]any{"code": "domain-not-found"}) || rows[4].Target != nil {
		t.Fatalf("rows %+v %+v %+v", rows[2], rows[3], rows[4])
	}
	// The waiting task is claimed: the next call inserts a new task.
	e.Exec(t, `UPDATE plumbline.task SET state = 'running', claimed_by = 'c', lease_until = now() + interval '1 minute' WHERE id = $1`, ids[0])
	w = do(h, "POST", "/plumbline/v1/depot/kv/purge", `{"domain": "coderpunch"}`, authBearer)
	if w.Code != 202 || decode[TaskIDResponse](t, w).TaskID == ids[0] {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

// IT-13, Spec 8.4, Spec 8.3: each of the five operations needs system; a
// principal without it gets 403; the four operations that change state
// write one denied row each, the stats read none. No action runs.
func TestDepotNeedsSystem(t *testing.T) {
	e := newEnv(t)
	_, repoID := e.Repo(t, "coderpunch/h3xinfra")
	e.Exec(t, `INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, 1, '\x00', 1, 1, $2, gen_random_uuid())`, repoID, bytes.Repeat([]byte{1}, 32))
	key := &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:3f9c0a7e5d1b2c48", ActorKind: "api-key",
		Grants: []auth.Grant{{Scope: auth.ScopeOrgWrite, Org: "coderpunch"}}}
	f := &fakeDepot{}
	o := testOptions(e.API, depotConfig())
	o.Authenticator = seamAuth{p: key}
	o.Depot = f
	h := New(o)
	for _, tc := range []struct{ method, path, body, action string }{
		{"GET", "/plumbline/v1/depot/stats", "", ""},
		{"POST", "/plumbline/v1/depot/purge", `{"host": "nodejs.org"}`, "depot.purge"},
		{"POST", "/plumbline/v1/depot/kv/purge", `{"domain": "coderpunch"}`, "depot.kv-purge"},
		{"POST", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache/rollback", "", "repo-cache.rollback"},
		{"DELETE", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache", "", "repo-cache.delete"},
	} {
		wantError(t, do(h, tc.method, tc.path, tc.body, "Bearer x"), 403, "")
		if tc.action == "" {
			continue
		}
		rows := e.audits(t, tc.action)
		if len(rows) != 1 || rows[0].Result != "denied" || rows[0].Actor != "api-key:3f9c0a7e5d1b2c48" {
			t.Fatalf("%s: %+v", tc.action, rows)
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log`); n != 4 {
		t.Fatalf("%d audit rows, want 4 (the stats read writes none)", n)
	}
	if f.count() != 0 || e.Int(t, `SELECT count(*) FROM plumbline.task`) != 0 ||
		e.Int(t, `SELECT count(*) FROM plumbline.repo_cache`) != 1 {
		t.Fatal("an operation ran without system")
	}
	// The stats read of a system caller writes no audit row either.
	f.stats = []depotwire.ReplicaResult{replicaStats("depot-http-0", map[string]depotwire.Counts{})}
	ho := newDepotHandler(t, e, depotConfig(), f)
	if w := do(ho, "GET", "/plumbline/v1/depot/stats", "", authBearer); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log`); n != 4 {
		t.Fatalf("%d audit rows after a stats read", n)
	}
}

// cacheBody is a repository cache file of the CLI format (Spec 7.5 check 6).
func cacheBody(repo string, rev int) []byte {
	return fmt.Appendf(nil, `{"revision":%d,"repository":%q,"fingerprint":"f","payload":"p%d","hash":"h"}`, rev, repo, rev)
}

func shaHex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// IT-13, Spec 7.4, Spec 6.2: the roll back deletes the newest generation;
// a following job API GET restores the previous copy; the next roll back
// leaves no copy (currentGeneration null); then 404 repo-cache-not-found.
// The delete deletes all generations, 200 also for 0. Each call writes one
// audit row with the stored full name (Spec 8.3).
func TestRepoCacheOperations(t *testing.T) {
	e := newEnv(t)
	job := e.ActiveJob(t, "CoderPunch/H3xinfra")
	stores, err := logstore.NewStores(config.LogStore{}, e.API)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := jobapi.NewService(jobapi.Options{Pool: e.API, Artifacts: logstore.NewArtifacts(stores, 30, log),
		Tasks: queue.NewTasks(e.API, nil), Limits: jobapi.LimitsFrom(config.Defaults()), Log: log})
	if err != nil {
		t.Fatal(err)
	}
	id := jobapi.JobIdentity{JobID: job.ID.String(), Attempt: 1, RepoID: job.RepoID, TenantID: "default", FullName: job.FullName}
	ctx := context.Background()
	for rev := 1; rev <= 3; rev++ {
		b := cacheBody(job.FullName, rev)
		if err := svc.PutRepoCache(ctx, id, bytes.NewReader(b), shaHex(b)); err != nil {
			t.Fatal(err)
		}
	}
	h := newDepotHandler(t, e, depotConfig(), nil)
	restore := func() string {
		rc, err := svc.GetRepoCache(ctx, id)
		if err != nil {
			return err.Error()
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		return string(b)
	}
	if got := restore(); got != string(cacheBody(job.FullName, 3)) {
		t.Fatalf("restore %s", got)
	}

	// Generations 2 and 3 are stored; the roll back deletes 3.
	w := do(h, "POST", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache/rollback", "", authBearer)
	if w.Code != 200 || w.Body.String() != `{"deletedGeneration":3,"currentGeneration":2}`+"\n" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	checkContract(t, opRollbackRC, w)
	if got := restore(); got != string(cacheBody(job.FullName, 2)) {
		t.Fatalf("restore after the roll back %s", got)
	}
	w = do(h, "POST", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache/rollback", "", authBearer)
	if w.Code != 200 || w.Body.String() != `{"deletedGeneration":2,"currentGeneration":null}`+"\n" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	checkContract(t, opRollbackRC, w)
	if got := restore(); got != jobapi.ErrNoCache.Error() {
		t.Fatalf("restore without a copy: %s", got)
	}
	w = do(h, "POST", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache/rollback", "", authBearer)
	wantError(t, w, 404, "repo-cache-not-found")
	checkContract(t, opRollbackRC, w)

	for rev := 4; rev <= 5; rev++ {
		b := cacheBody(job.FullName, rev)
		if err := svc.PutRepoCache(ctx, id, bytes.NewReader(b), shaHex(b)); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{`{"deleted":2}`, `{"deleted":0}`} {
		w = do(h, "DELETE", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache", "", authBearer)
		if w.Code != 200 || w.Body.String() != want+"\n" {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		checkContract(t, opDeleteRC, w)
	}
	w = do(h, "DELETE", "/plumbline/v1/repos/coderpunch/none/-/repo-cache", "", authBearer)
	wantError(t, w, 404, "repo-not-installed")
	checkContract(t, opDeleteRC, w)
	// Spec 8.3: a name that no repo row can have (Spec 3.2.4) gives the
	// target NULL.
	w = do(h, "DELETE", "/plumbline/v1/repos/coderpunch/b%20c/-/repo-cache", "", authBearer)
	wantError(t, w, 404, "repo-not-installed")

	rb := e.audits(t, "repo-cache.rollback")
	if len(rb) != 3 || !equalJSON(rb[0].Details, map[string]any{"deletedGeneration": 3.0}) ||
		!equalJSON(rb[1].Details, map[string]any{"deletedGeneration": 2.0}) || rb[2].Result != "failed" ||
		!equalJSON(rb[2].Details, map[string]any{"code": "repo-cache-not-found"}) {
		t.Fatalf("rollback rows %+v", rb)
	}
	// Spec 8.3 (ADR-036): every row of a repository that the database has
	// uses the stored full name, the 404 repo-cache-not-found row included;
	// only a name that the database does not have keeps the spelling of the
	// request (repo-not-installed below).
	for _, r := range rb {
		if *r.Target != "repo:CoderPunch/H3xinfra" {
			t.Fatalf("target %q, want the stored full name", *r.Target)
		}
	}
	del := e.audits(t, "repo-cache.delete")
	if len(del) != 4 || del[3].Result != "failed" || del[3].Target != nil ||
		!equalJSON(del[3].Details, map[string]any{"code": "repo-not-installed"}) {
		t.Fatalf("delete row of an unstorable name %+v", del)
	}
	if del[0].Result != "ok" || !equalJSON(del[0].Details, map[string]any{"deleted": 2.0}) ||
		!equalJSON(del[1].Details, map[string]any{"deleted": 0.0}) || *del[0].Target != "repo:CoderPunch/H3xinfra" ||
		del[2].Result != "failed" || *del[2].Target != "repo:coderpunch/none" ||
		!equalJSON(del[2].Details, map[string]any{"code": "repo-not-installed"}) {
		t.Fatalf("delete rows %+v", del)
	}
}

// Spec 7.4 (design decision ADR-036): the roll back and the delete accept
// a removed repository and a repository of a suspended installation.
func TestRepoCacheRemovedAndSuspended(t *testing.T) {
	e := newEnv(t)
	_, removed := e.Repo(t, "coderpunch/gone")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, removed)
	_, susp := e.Repo(t, "other/held")
	e.Exec(t, `UPDATE plumbline.org SET suspended = true WHERE name = 'other'`)
	for _, id := range []int64{removed, susp} {
		for g := 1; g <= 2; g++ {
			e.Exec(t, `INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, $2, '\x00', 1, 1, $3, gen_random_uuid())`, id, g, bytes.Repeat([]byte{1}, 32))
		}
	}
	h := newDepotHandler(t, e, depotConfig(), nil)
	w := do(h, "POST", "/plumbline/v1/repos/coderpunch/gone/-/repo-cache/rollback", "", authBearer)
	if w.Code != 200 || w.Body.String() != `{"deletedGeneration":2,"currentGeneration":1}`+"\n" {
		t.Fatalf("removed: %d %s", w.Code, w.Body.String())
	}
	w = do(h, "DELETE", "/plumbline/v1/repos/other/held/-/repo-cache", "", authBearer)
	if w.Code != 200 || w.Body.String() != `{"deleted":2}`+"\n" {
		t.Fatalf("suspended: %d %s", w.Code, w.Body.String())
	}
}

// Spec 3.8.4, Spec 7.4 (ADR-036): the roll back locks the repo row first.
// An upload transaction that inserted a generation holds FOR KEY SHARE on
// the row through the foreign key; the roll back waits for its commit and
// then deletes that new generation, so the two run one after the other.
func TestRollbackWaitsForUpload(t *testing.T) {
	e := newEnv(t)
	_, repoID := e.Repo(t, "coderpunch/h3xinfra")
	ins := `INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, $2, '\x00', 1, 1, $3, gen_random_uuid())`
	e.Exec(t, ins, repoID, 1, bytes.Repeat([]byte{1}, 32))
	ctx := context.Background()
	upload, err := e.API.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upload.Rollback(ctx) }()
	if _, err := upload.Exec(ctx, ins, repoID, 2, bytes.Repeat([]byte{2}, 32)); err != nil {
		t.Fatal(err)
	}
	h := newDepotHandler(t, e, depotConfig(), nil)
	done := make(chan string, 1)
	go func() {
		w := do(h, "POST", "/plumbline/v1/repos/coderpunch/h3xinfra/-/repo-cache/rollback", "", authBearer)
		done <- fmt.Sprintf("%d %s", w.Code, strings.TrimSpace(w.Body.String()))
	}()
	// The roll back waits on the row lock of the repo row.
	deadline := time.Now().Add(10 * time.Second)
	for e.Int(t, `SELECT count(*) FROM pg_stat_activity
 WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE '%FOR UPDATE%'`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the roll back does not wait for the upload")
		}
		select {
		case got := <-done:
			t.Fatalf("the roll back did not wait: %s", got)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err := upload.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got != `200 {"deletedGeneration":2,"currentGeneration":1}` {
		t.Fatalf("roll back %s", got)
	}
}
