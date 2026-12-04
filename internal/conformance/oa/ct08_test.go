package oa

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/conformance/openapi"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// m1Operations are the operations of CT-08: the seven System operations
// that Spec 13.2 names, and enqueueRepoJobPublic, which M1 serves for the
// server API secret (Spec 7.3.1 row 19, "S in M1").
var m1Operations = []string{
	"getStatus", "requestAppSync", "enqueueRepoJob", "getTaskQueue", "getJobQueue", "downloadJobLogs",
	"getPrometheusMetrics", "enqueueRepoJobPublic",
}

const (
	testSecret  = "ct08-server-api-secret-0123456789abcdef" // 39 bytes (Spec 8.2)
	testVersion = "0.3.0-ct08"
	testDigest  = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	// limitedKey is a credential of the M3 seam without the system grant:
	// the caller of each 403 (Spec 8.1, EE-106).
	limitedKey = "Bearer ct08-api-key-without-grants"
)

var (
	authBearer = "Bearer " + testSecret
	authPlain  = testSecret
	authBad    = "Bearer ct08-server-api-secret-0123456789abcdeX"
)

// CT-08, Spec 7.11 step 1 and step 4: the copies of third_party/mend match
// SOURCE; the OA file is 3.1; the validator covers each schema keyword of
// the file; the M1 operations have the methods and paths of Spec 7.3.1; each
// operation of the table of Spec 7.11 exists in OA.
func TestCT08Contract(t *testing.T) {
	if err := openapi.VerifySource(mendDir); err != nil {
		t.Fatal(err)
	}
	d := loadOA(t)
	if bad := d.UnsupportedKeywords(); len(bad) != 0 {
		t.Fatalf("keywords outside the validator subset: %v", bad)
	}
	want := map[string]string{
		"getPrometheusMetrics": "GET /metrics",
		"requestAppSync":       "POST /system/v1/sync",
		"enqueueRepoJob":       "POST /system/v1/jobs/add",
		"getStatus":            "GET /system/v1/status",
		"getTaskQueue":         "GET /system/v1/tasks/queue",
		"getJobQueue":          "GET /system/v1/jobs/queue",
		"downloadJobLogs":      "GET /system/v1/jobs/logs/{jobId}",
		"enqueueRepoJobPublic": "POST /api/v1/repos/{orgRepo}/-/jobs/run",
	}
	for id, mp := range want {
		op, err := d.Operation(id)
		if err != nil {
			t.Fatal(err)
		}
		if got := op.Method + " " + op.Path; got != mp {
			t.Errorf("%s: OA has %s, Spec 7.3.1 has %s", id, got, mp)
		}
	}
	if n := len(d.Operations()); n != 35 {
		t.Errorf("OA has %d operations, Spec 7.3 has 35", n)
	}
	for _, row := range differences {
		for _, id := range row.ops {
			if _, err := d.Operation(id); err != nil {
				t.Errorf("row %s of Spec 7.11: %v", row.kind, err)
			}
		}
	}
	for name := range extensionFields {
		if _, err := d.Node("#/components/schemas/" + name); err != nil {
			t.Errorf("extension table of Spec 7.2: %v", err)
		}
	}
	for _, name := range closedSchemas {
		if ap, err := d.Node("#/components/schemas/" + name + "/additionalProperties"); err != nil || ap != false {
			t.Errorf("%s: additionalProperties %v, %v; Spec 7.2 says false", name, ap, err)
		}
	}
}

// CT-08, Spec 7.11 "Allowed differences", row Status: the test must show
// that license {} passes the schema (ADR-011, EE-250), alone and in a
// minimal Status.
func TestCT08LicenseEmptyObject(t *testing.T) {
	d := loadOA(t)
	lic, err := d.Node("#/components/schemas/Status/properties/license")
	if err != nil {
		t.Fatal(err)
	}
	if r := d.ValidateJSON(lic, []byte(`{}`)); !r.OK() {
		t.Fatalf("license {} fails OA: %v", r.Problems)
	}
	body := `{"bootTime":"2026-11-28T06:00:01.120Z","endpoint":"https://api.github.com/","app":{"repositoryCount":0,"organizationCount":0},
"scheduler":{"allJobs":{"cron":"30 0 1 * *","lastScheduling":null},"sync":{"cron":"0 */4 * * *","lastScheduling":null}},
"webhooks":{"lastValidWebhookReceived":null},"jobs":{"history":{"processed":0},"queue":{"size":0,"inProgress":[]}},
"renovateVersion":"45.3.2","license":{}}`
	if r := d.ValidateJSON(openapi.SchemaRef("Status"), []byte(body)); !r.OK() || len(r.Extensions) != 0 {
		t.Fatalf("a Status with license {} fails OA: %v %v", r.Problems, r.Extensions)
	}
}

// env is the seeded database and the handlers of one mode.
type env struct {
	*logstoretest.Env
	arts *logstore.Artifacts
	seed seed
}

// modeHandlers are the handlers of one compatibility mode.
type modeHandlers struct {
	ok         http.Handler // every API switch on
	metricsOff http.Handler // api.enablePrometheusMetrics false
	broken     http.Handler // a database that does not answer: the 500 of Spec 7.2
}

// limitedAuth is the Authenticator seam of M3 (restapi.Options): the server
// API secret, and an API key without grants for the 403 cases.
type limitedAuth struct{ secret auth.APIAuthenticator }

func (a limitedAuth) AuthenticateAPI(ctx context.Context, r *http.Request) (*auth.Principal, error) {
	if r.Header.Get("Authorization") == limitedKey {
		return &auth.Principal{Kind: auth.KindAPIKey, Subject: "ct08-key", ActorKind: "api-key"}, nil
	}
	return a.secret.AuthenticateAPI(ctx, r)
}

func testConfig(mode Mode) *config.Config {
	cfg := config.Defaults()
	cfg.API.Enabled = true
	cfg.API.EnableSystem = true
	cfg.API.EnableJobs = true
	cfg.API.EnableReporting = true
	cfg.API.EnableExtension = true
	cfg.API.EnablePrometheusMetrics = true
	cfg.API.CompatMode = string(mode)
	cfg.Secrets.APIServerSecret = config.NewSecret(testSecret)
	cfg.Pools = []config.Pool{{Name: "default", Image: "ghcr.io/coderpunch/plumbline-job:45.3.2@" + testDigest}}
	return cfg
}

// newHandler builds restapi.New as the role wiring does (internal/roles/apirole).
func newHandler(t *testing.T, pool *pgxpool.Pool, cfg *config.Config) http.Handler {
	t.Helper()
	reg := prometheus.NewRegistry()
	common, err := metrics.NewCommon(reg, metrics.Info{Role: "api", Version: testVersion})
	if err != nil {
		t.Fatal(err)
	}
	api, err := metrics.NewAPI(reg, metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	stores, err := logstore.NewStores(cfg.LogStore, pool)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := auth.NewServerSecret(cfg.Secrets.APIServerSecret.Lines())
	if err != nil {
		t.Fatal(err)
	}
	return restapi.New(restapi.Options{
		Pool: pool, Queue: queue.New(pool, nil), Tasks: queue.NewTasks(pool, nil),
		Logs: logstore.NewReader(pool, stores, cfg.Retention.JobLogDays), Config: cfg,
		Metrics: &restapi.Metrics{Common: common, API: api, Gatherer: reg},
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		Version: testVersion, Revision: "0123abc", BootTime: time.Now().Add(-time.Hour),
		Authenticator: limitedAuth{secret: auth.APIAuthenticator{Secret: secret}},
	})
}

// brokenPool is a pool of a server that refuses each connection.
func brokenPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.New(context.Background(), "postgres://plumbline_api:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func (e *env) handlers(t *testing.T, mode Mode) modeHandlers {
	off := testConfig(mode)
	off.API.EnablePrometheusMetrics = false
	return modeHandlers{
		ok:         newHandler(t, e.API, testConfig(mode)),
		metricsOff: newHandler(t, e.API, off),
		broken:     newHandler(t, brokenPool(t), testConfig(mode)),
	}
}

// seed holds the objects of Spec 7.11 step 2 that the cases name.
type seed struct {
	finished     uuid.UUID // a finished job with a stored debug log
	finishedRepo string
	expired      uuid.UUID // a finished job whose log the retention deleted
	running      uuid.UUID // an active job with a stored debug log
}

// pagePlus is more than one page of 100 (Spec 7.3.2, OA:L332-L337, L351).
const pagePlus = 104

// newEnv seeds the database of Spec 7.11 step 2 for the M1 operations:
// organizations installed, suspended and removed; repositories with each
// status; jobs in each state, more than one page of them; finished jobs
// with each termination, a log that exists and a log that expired; more
// than one page of tasks, external and internal; the scheduler state and
// the webhook time of the platform row.
func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{Env: logstoretest.New(t)}
	stores, err := logstore.NewStores(config.LogStore{}, e.API)
	if err != nil {
		t.Fatal(err)
	}
	e.arts = logstore.NewArtifacts(stores, 30, nil)

	statuses := []string{"new", "activated", "disabled", "onboarded", "onboarding", "unknown", "failed",
		"resource-limit", "timeout", "kernel-out-of-memory"}
	for _, st := range statuses {
		_, id := e.Repo(t, "coderpunch/status-"+st)
		e.Exec(t, `UPDATE plumbline.repo SET status = $2 WHERE id = $1`, id, st)
	}
	e.Exec(t, `UPDATE plumbline.org SET installed_at = now() - interval '30 days', repository_selection = 'all'
 WHERE name = 'coderpunch'`)
	suspOrg, _ := e.Repo(t, "susp/repo")
	e.Exec(t, `UPDATE plumbline.org SET suspended = true, repository_selection = 'selected' WHERE id = $1`, suspOrg)
	goneOrg, goneRepo := e.Repo(t, "gone/repo")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, goneRepo)
	e.Exec(t, `UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, goneOrg)
	e.Repo(t, "coderpunch/enq-strict")
	e.Repo(t, "coderpunch/enq-ee")
	e.Repo(t, "coderpunch/pub-strict")
	e.Repo(t, "coderpunch/pub-ee")

	// Active jobs in each state that is not pending (Spec 3.3.6).
	run := e.ActiveJob(t, "coderpunch/running")
	e.Exec(t, `UPDATE plumbline.job SET last_alive = now() WHERE id = $1`, run.ID)
	e.upload(t, run, "running job line\n")
	e.seed.running = run.ID
	for _, st := range []string{"claimed", "starting", "finishing"} {
		j := e.ActiveJob(t, "coderpunch/state-"+st)
		e.Exec(t, `UPDATE plumbline.job SET state = $2, started_at = CASE WHEN $2 = 'finishing' THEN started_at END
 WHERE id = $1`, j.ID, st)
	}

	// Pending jobs: more than one page, with each reason of the EE enum.
	reasons := []string{"automerge", "manual-pr-merge", "rebase-request", "dependency-dashboard", "onboarding-update",
		"main-commit", "renovate-config-commit", "pr-update", "manual-pr-close", "closed-pr-rename", "hourly",
		"schedule-all", "schedule-capped", "schedule-cold", "schedule-hot", "installed", "unsuspend",
		"repositories-added", "repositories-added-sync", "remediate", "api-request", "web-ui", "package-api-request"}
	for i := range pagePlus {
		_, id := e.Repo(t, fmt.Sprintf("bulk/r%03d", i))
		e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority, added_at, order_at, not_before)
VALUES ($1, $2, $3, $4, now() - make_interval(secs => $5), now() - make_interval(secs => $5), now())`,
			uuid.New(), id, reasons[i%len(reasons)], 10+i%3, i)
	}

	// Finished jobs with each termination of job_history (Spec 3.2.6) and
	// a log; the newest has an error and artifact errors (lastFinished).
	terms := []string{"success", "cli-error", "unknown-error", "timeout", "worker-failure", "access-token-error", "purged"}
	for i, term := range terms {
		j := e.ActiveJob(t, "coderpunch/done-"+term)
		e.upload(t, j, `{"msg":"Repository finished","result":"done"}`+"\n")
		e.Finish(t, j, time.Duration(len(terms)-i)*time.Minute)
		e.Exec(t, `UPDATE plumbline.job_history SET termination = $2,
  outcome = CASE WHEN $2 = 'worker-failure' THEN 'infra-failure' ELSE $2 END,
  queue_at_dequeue = 'main', started_at = completed_at - interval '1 minute', last_alive = completed_at
 WHERE id = $1`, j.ID, term)
		if i == len(terms)-1 {
			e.Exec(t, `UPDATE plumbline.job_history SET error_name = 'purged', error_message = 'purged by the API' WHERE id = $1`, j.ID)
			e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, artifact_errors)
VALUES ($1, 1, $2, '{"renovate/lodash-4.x":[{"fileName":"package-lock.json","stderr":"npm ERR!"}]}')
ON CONFLICT (job_id, attempt) DO UPDATE SET artifact_errors = EXCLUDED.artifact_errors`, j.ID, j.RepoID)
		}
		if term == "success" {
			e.seed.finished, e.seed.finishedRepo = j.ID, j.FullName
		}
	}
	old := e.ActiveJob(t, "coderpunch/expired")
	e.upload(t, old, "old line\n")
	e.Finish(t, old, 40*24*time.Hour)
	e.Exec(t, `UPDATE plumbline.job_artifact SET state = 'deleted' WHERE job_id = $1`, old.ID)
	e.seed.expired = old.ID

	// Tasks: external with an organization, internal without one; more than
	// one page (Spec 4.10.4).
	orgID := e.Int(t, `SELECT id FROM plumbline.org WHERE name = 'coderpunch'`)
	e.Exec(t, `INSERT INTO plumbline.task (executor, type, action, reason, priority, org_id, repositories)
VALUES ('controller', 'external', 'app-sync', 'webhook', 80, $1, '{coderpunch/status-new}')`, orgID)
	e.Exec(t, `INSERT INTO plumbline.task (executor, type, action, reason, priority, org_id)
VALUES ('controller', 'internal', 'app-sync', 'api-request', 70, $1)`, orgID)
	// An external app-sync task of a new installation, with no org row
	// yet (Spec 4.2.2); it must still match OA Task (Spec 4.10.4).
	e.Exec(t, `INSERT INTO plumbline.task (executor, type, action, reason, priority, repositories, payload)
VALUES ('controller', 'external', 'app-sync', 'webhook', 75, '{}', '{"installationId":9,"fromWebhook":true}')`)
	e.Exec(t, `INSERT INTO plumbline.task (executor, type, action, reason, priority, added_at)
SELECT 'api', 'internal', 'log-expire', 'cron', 10, now() - make_interval(secs => g) FROM generate_series(1, $1::int) g`, pagePlus)
	e.Exec(t, `INSERT INTO plumbline.task (executor, type, action, reason, priority, state, claimed_by, lease_until)
VALUES ('api', 'internal', 'ingest', 'job-end', 90, 'running', 'api-0', now() + interval '1 minute')`)

	// The scheduler state (Spec 4.4) and the webhook time (Spec 7.3.8).
	e.Exec(t, `INSERT INTO plumbline.scheduler_state (name, cron, last_scheduling) VALUES
  ('schedule-hot', '5 * * * *', now() - interval '5 minutes'), ('schedule-all', 'off', NULL),
  ('schedule-cold', 'always', now()), ('app-sync', '0 */4 * * *', NULL)`)
	e.Exec(t, `UPDATE plumbline.platform SET last_valid_webhook_at = now() - interval '1 minute'`)
	return e
}

// upload stores a debug log of the attempt of j (Spec 3.5).
func (e *env) upload(t *testing.T, j logstoretest.Job, body string) {
	t.Helper()
	if _, err := e.arts.Put(context.Background(), e.API, logstore.PutRequest{JobID: j.ID, Attempt: j.Attempt,
		RepoID: j.RepoID, Kind: logstore.KindDebugLog, LogKey: j.LogKey, Body: strings.NewReader(body), Max: 1 << 20}); err != nil {
		t.Fatal(err)
	}
}

// CT-08 (Spec 13.2, Spec 7.11 steps 2 to 5 and 7): each M1 operation, one
// time for each documented status code, in the modes strict and ee.
func TestCT08Conformance(t *testing.T) {
	e := newEnv(t)
	h := newHarness(t, testVersion)
	for _, mode := range Modes {
		hs := e.handlers(t, mode)
		t.Run(string(mode), func(t *testing.T) {
			runCases(t, h, e, mode, hs)
		})
	}
	h.checkCoverage(t, m1Operations)
}

// runCases calls the cases of one mode.
func runCases(t *testing.T, h *harness, e *env, mode Mode, hs modeHandlers) {
	do := func(t *testing.T, handler http.Handler, rq Request) {
		t.Helper()
		rq.Mode = mode
		h.Do(t, handler, rq)
	}
	q := func(kv ...string) url.Values {
		v := url.Values{}
		for i := 0; i+1 < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}

	// The cases shared by each System operation: 401 without and with a
	// bad credential, 403 for a credential without the system grant, and
	// 500 for a database fault where OA documents it.
	auth := func(t *testing.T, op string, path map[string]string, query url.Values, body string, with500 bool) {
		t.Helper()
		do(t, hs.ok, Request{Op: op, Path: path, Query: query, Body: body, Expect: 401})
		do(t, hs.ok, Request{Op: op, Path: path, Query: query, Body: body, Auth: authBad, Expect: 401})
		do(t, hs.ok, Request{Op: op, Path: path, Query: query, Body: body, Auth: limitedKey, Expect: 403})
		if with500 {
			do(t, hs.broken, Request{Op: op, Path: path, Query: query, Body: body, Auth: authBearer, Valid: true, Expect: 500})
		}
	}

	t.Run("getPrometheusMetrics", func(t *testing.T) {
		do(t, hs.ok, Request{Op: "getPrometheusMetrics", Valid: true, Expect: 200})
		do(t, hs.metricsOff, Request{Op: "getPrometheusMetrics", Valid: true, Expect: 404})
	})

	t.Run("requestAppSync", func(t *testing.T) {
		do(t, hs.ok, Request{Op: "requestAppSync", Auth: authBearer, Valid: true, Expect: 200})
		do(t, hs.ok, Request{Op: "requestAppSync", Auth: authPlain, Valid: true, Expect: 200})
		auth(t, "requestAppSync", nil, nil, "", true)
	})

	t.Run("enqueueRepoJob", func(t *testing.T) {
		repo := "coderpunch/enq-" + string(mode)
		body := `{"repository":"` + repo + `"}`
		do(t, hs.ok, Request{Op: "enqueueRepoJob", Body: body, Auth: authBearer, Valid: true, Expect: 201})
		do(t, hs.ok, Request{Op: "enqueueRepoJob", Body: `{"repository":"` + repo + `","checkedBranches":["renovate/lodash-4.x"]}`,
			Auth: authBearer, Valid: true, Expect: 200})
		do(t, hs.ok, Request{Op: "enqueueRepoJob", Body: body, Auth: authPlain, Valid: true, Expect: 200})
		do(t, hs.ok, Request{Op: "enqueueRepoJob", Body: `{"checkedBranches":[]}`, Auth: authBearer, Expect: 400})
		do(t, hs.ok, Request{Op: "enqueueRepoJob", Body: `{"repository":"` + repo + `","x":1}`, Auth: authBearer, Expect: 400})
		do(t, hs.ok, Request{Op: "enqueueRepoJob", Body: `{"repository":"coderpunch/nothing"}`, Auth: authBearer, Valid: true, Expect: 404})
		do(t, hs.ok, Request{Op: "enqueueRepoJob", Body: `{"repository":"gone/repo"}`, Auth: authBearer, Valid: true, Expect: 404})
		do(t, hs.ok, Request{Op: "enqueueRepoJob", Body: `{"repository":"susp/repo"}`, Auth: authBearer, Valid: true, Expect: 404})
		auth(t, "enqueueRepoJob", nil, nil, body, true)
	})

	t.Run("getStatus", func(t *testing.T) {
		do(t, hs.ok, Request{Op: "getStatus", Auth: authBearer, Valid: true, Expect: 200})
		auth(t, "getStatus", nil, nil, "", false) // OA documents no 500 for getStatus
	})

	t.Run("getTaskQueue", func(t *testing.T) {
		w := h.Do(t, hs.ok, Request{Op: "getTaskQueue", Mode: mode, Auth: authBearer, Valid: true, Expect: 200})
		cur := w.Header().Get("x-next-cursor")
		if cur == "" {
			t.Fatalf("no next page with %d tasks", pagePlus+4)
		}
		do(t, hs.ok, Request{Op: "getTaskQueue", Query: q("cursor", cur), Auth: authBearer, Valid: true, Expect: 200})
		auth(t, "getTaskQueue", nil, nil, "", true)
	})

	t.Run("getJobQueue", func(t *testing.T) {
		w := h.Do(t, hs.ok, Request{Op: "getJobQueue", Mode: mode, Auth: authBearer, Valid: true, Expect: 200})
		cur := w.Header().Get("x-next-cursor")
		if cur == "" {
			t.Fatalf("no next page with %d jobs", pagePlus+4)
		}
		do(t, hs.ok, Request{Op: "getJobQueue", Query: q("cursor", cur), Auth: authBearer, Valid: true, Expect: 200})
		auth(t, "getJobQueue", nil, nil, "", true)
	})

	t.Run("downloadJobLogs", func(t *testing.T) {
		id := func(u uuid.UUID) map[string]string { return map[string]string{"jobId": u.String()} }
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: id(e.seed.finished), Auth: authBearer, Valid: true, Expect: 200})
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: id(e.seed.running), Auth: authBearer, Valid: true, Expect: 200})
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: map[string]string{"jobId": "latest"},
			Query: q("repository", e.seed.finishedRepo), Auth: authBearer, Valid: true, Expect: 200})
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: map[string]string{"jobId": ""}, Auth: authBearer, Expect: 400})
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: map[string]string{"jobId": "latest"}, Auth: authBearer, Valid: true, Expect: 400})
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: map[string]string{"jobId": "not-a-uuid"}, Auth: authBearer, Expect: 400})
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: id(uuid.New()), Auth: authBearer, Valid: true, Expect: 404})
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: id(e.seed.expired), Auth: authBearer, Valid: true, Expect: 404})
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: map[string]string{"jobId": "latest"},
			Query: q("repository", "coderpunch/status-new"), Auth: authBearer, Valid: true, Expect: 404})
		// Spec 7.3.1 row 10: an unknown repository gets the 404 LogsNotFound
		// of OA, with latest and with a UUID.
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: map[string]string{"jobId": "latest"},
			Query: q("repository", "coderpunch/nothing"), Auth: authBearer, Valid: true, Expect: 404})
		do(t, hs.ok, Request{Op: "downloadJobLogs", Path: id(e.seed.finished),
			Query: q("repository", "coderpunch/nothing"), Auth: authBearer, Valid: true, Expect: 404})
		auth(t, "downloadJobLogs", id(e.seed.finished), nil, "", true)
	})

	t.Run("enqueueRepoJobPublic", func(t *testing.T) {
		path := map[string]string{"orgRepo": "coderpunch/pub-" + string(mode)}
		do(t, hs.ok, Request{Op: "enqueueRepoJobPublic", Path: path, Auth: authBearer, Valid: true, Expect: 201})
		do(t, hs.ok, Request{Op: "enqueueRepoJobPublic", Path: path, Body: `{}`, Auth: authBearer, Valid: true, Expect: 200})
		do(t, hs.ok, Request{Op: "enqueueRepoJobPublic", Path: path, Body: `{"checkedBranches":["renovate/x"]}`,
			Auth: authBearer, Valid: true, Expect: 200})
		do(t, hs.ok, Request{Op: "enqueueRepoJobPublic", Path: path, Body: `{"x":1}`, Auth: authBearer, Expect: 400})
		do(t, hs.ok, Request{Op: "enqueueRepoJobPublic", Path: map[string]string{"orgRepo": "coderpunch"},
			Auth: authBearer, Expect: 400})
		do(t, hs.ok, Request{Op: "enqueueRepoJobPublic", Path: map[string]string{"orgRepo": "coderpunch/nothing"},
			Auth: authBearer, Valid: true, Expect: 404})
		do(t, hs.ok, Request{Op: "enqueueRepoJobPublic", Path: map[string]string{"orgRepo": "coderpunch/nothing"}, Expect: 401})
		do(t, hs.ok, Request{Op: "enqueueRepoJobPublic", Path: path, Auth: authBad, Expect: 401})
		do(t, hs.ok, Request{Op: "enqueueRepoJobPublic", Path: path, Auth: limitedKey, Expect: 403})
		do(t, hs.broken, Request{Op: "enqueueRepoJobPublic", Path: path, Auth: authBearer, Valid: true, Expect: 500})
	})
}
