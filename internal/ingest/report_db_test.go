package ingest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform/github"
)

// syncBuffer collects the log lines of the ingest (the warnings of the
// value checks of Spec 7.6).
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// renv runs the ingest with the ReportWriter of steps 5 to 7 as the role
// plumbline_api (Spec 3.2.12).
type renv struct {
	*ienv
	logs *syncBuffer
	rw   *ReportWriter
}

// reportConfig has the pool default with branchPrefix pool/ (layer 2 of
// Spec 5.4.2) and the tenant default.
func reportConfig() *config.Config {
	return &config.Config{
		Pools:   []config.Pool{{Name: "default", Image: "renovate", RenovateConfig: config.RenovateConfig{"branchPrefix": "pool/"}}},
		Tenants: []config.Tenant{{ID: "default", Orgs: []string{"coderpunch"}}},
	}
}

func newReportEnv(t *testing.T, cfg *config.Config) *renv {
	t.Helper()
	return newReportEnvWith(t, cfg, nil)
}

// newReportEnvWith is newReportEnv; mod changes the Options before
// NewReporter.
func newReportEnvWith(t *testing.T, cfg *config.Config, mod func(*Options)) *renv {
	t.Helper()
	env := logstoretest.New(t)
	stores, err := logstore.NewStores(config.LogStore{}, env.API)
	if err != nil {
		t.Fatal(err)
	}
	m, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	links, err := github.NewLinkBuilder("https://api.github.com/")
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	o := Options{DB: env.API, Logs: logstore.NewReader(env.API, stores, 30), Metrics: m, Log: log,
		DepotHosts: []config.DepotHost{{Host: "registry.npmjs.org"}}, Datasources: []string{"npm"},
		Config: cfg, Links: links}
	if mod != nil {
		mod(&o)
	}
	rw, err := NewReporter(o)
	if err != nil {
		t.Fatal(err)
	}
	o.Reporter = rw
	return &renv{ienv: &ienv{Env: env, arts: logstore.NewArtifacts(stores, 30, nil), g: New(o), m: m}, logs: logs, rw: rw}
}

// storeCache inserts a repo_cache row of the repository (zstd of the CLI
// file, Spec 3.2.10) with the generation gen, uploaded by job.
func (e *renv) storeCache(t *testing.T, repoID int64, gen int, job uuid.UUID, file []byte) {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	data := enc.EncodeAll(file, nil)
	_ = enc.Close()
	sum := sha256.Sum256(file)
	e.Exec(t, `INSERT INTO plumbline.repo_cache (repo_id, generation, data, raw_size_bytes, size_bytes, sha256, job_id)
VALUES ($1, $2, $3, $4, $5, $6, $7)`, repoID, gen, data, len(file), len(data), sum[:], job)
}

// fixtureJob is an active job of the CT-07 repository with the generated
// report, debug log and repository cache of Spec 13.1.3, and the exit code
// 0 of the stats upload.
func (e *renv) fixtureJob(t *testing.T) logstoretest.Job {
	t.Helper()
	j := e.ActiveJob(t, fixtureRepo)
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported) VALUES ($1, 1, $2, 0)`,
		j.ID, j.RepoID)
	e.upload(t, j, logstore.KindReport, string(readFixture(t, "report.json")))
	e.upload(t, j, logstore.KindDebugLog, string(readFixture(t, "log.ndjson")))
	e.storeCache(t, j.RepoID, 1, j.ID, readFixture(t, "repo-cache.json"))
	return j
}

type prRow struct {
	title, branch, state, link string
	ignored                    bool
	created                    *time.Time
	updated                    time.Time
}

func (e *renv) prs(t *testing.T, repoID int64) map[int64]prRow {
	t.Helper()
	rows, err := e.Admin.Query(context.Background(), `SELECT number, title, branch, state, link, ignored, pr_created_at,
       updated_in_db FROM plumbline.pull_request WHERE repo_id = $1`, repoID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]prRow{}
	for rows.Next() {
		var (
			n int64
			r prRow
		)
		if err := rows.Scan(&n, &r.title, &r.branch, &r.state, &r.link, &r.ignored, &r.created, &r.updated); err != nil {
			t.Fatal(err)
		}
		out[n] = r
	}
	return out
}

// text returns one text value of a query as the superuser.
func (e *renv) text(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s *string
	if err := e.Admin.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
	if s == nil {
		return "<null>"
	}
	return *s
}

func (e *renv) truth(t *testing.T, sql string, args ...any) bool {
	t.Helper()
	var b bool
	if err := e.Admin.QueryRow(context.Background(), sql, args...).Scan(&b); err != nil {
		t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
	return b
}

func ts(s string) time.Time {
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return v
}

// TestReportSteps is IT-16 (Spec 13.2) for steps 5 to 7 of Spec 7.6 with the
// generated fixtures of Spec 13.1.3: the pull_request rows of the cache and
// the report, the repo columns and the repo_report row of "Repository
// report", the branch prefix of the debug log (rule 1), the organization
// aggregate of "LibYears" (the SQL sums, C-10) and a rerun that changes no
// row (Spec 7.6 "Ingest steps": a rerun keeps updated_in_db).
func TestReportSteps(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	ctx := context.Background()
	j := e.fixtureJob(t)
	// A row of a webhook before the run, older than the cache item.
	e.Exec(t, `INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, link, updated_in_db)
VALUES ($1, 41, 'old title', 'renovate/chalk-5.x', 'open', 'x', '2026-11-24T09:00:00Z')`, j.RepoID)
	// vulnerable_at stays after an hourly job (Spec 4.11).
	e.Exec(t, `UPDATE plumbline.repo SET vulnerable_at = '2026-11-01T00:00:00Z' WHERE id = $1`, j.RepoID)

	if err := e.g.Run(ctx, j.ID); err != nil {
		t.Fatal(err)
	}

	link := func(n string) string { return "https://github.com/" + fixtureRepo + "/pull/" + n }
	prs := e.prs(t, j.RepoID)
	want := map[int64]prRow{
		39: {title: "Update dependency left-pad to v2", branch: "renovate/left-pad-2.x", state: "merged", link: link("39")},
		40: {title: "Update dependency lodash to v4.18.1", branch: "renovate/lodash-4.x", state: "closed", link: link("40"), ignored: true},
		41: {title: "Update dependency chalk to v5", branch: "renovate/chalk-5.x", state: "open", link: link("41")},
		43: {title: "Update dependency debug to v4.4.1", branch: "renovate/debug-4.x", state: "open", link: link("43")},
		44: {title: "Update dependency typescript to v5.9.3", branch: "renovate/typescript-5.x", state: "open", link: link("44")},
		45: {title: "Update dependency uuid to v11", branch: "renovate/uuid-11.x", state: "open", link: link("45")},
	}
	if len(prs) != len(want) {
		t.Errorf("pull requests %v", prs)
	}
	for n, w := range want {
		g := prs[n]
		if g.title != w.title || g.branch != w.branch || g.state != w.state || g.link != w.link || g.ignored != w.ignored {
			t.Errorf("pull request %d: %+v, want %+v", n, g, w)
		}
	}
	// The cache rows hold createdAt and the updated_at of the cache item.
	if g := prs[41]; g.created == nil || !g.created.Equal(ts("2026-11-24T08:00:00Z")) || !g.updated.Equal(ts("2026-11-25T08:00:00Z")) {
		t.Errorf("pull request 41 times %v %v", g.created, g.updated)
	}

	// The repo columns of "Repository report".
	if got := e.text(t, `SELECT concat_ws('|', default_branch, effective_base_branches::text, effective_branch_prefix,
       config_file_name, dashboard_issue::text, package_files::text, (vulnerable_at IS NOT NULL)::text)
  FROM plumbline.repo WHERE id = $1`, j.RepoID); got != "main|{develop,main}|deps/|renovate.json|12|{Dockerfile,package.json,packages/web/package.json}|true" {
		t.Errorf("repo columns %s", got)
	}

	// The repo_report row.
	if got := e.text(t, `SELECT concat_ws('|', job_id::text, status, result, jsonb_array_length(problems)::text,
       pr_summary::text, automerge_branches::text)
  FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != j.ID.String()+`|activated|done|5|{"open": 4, "total": 6, "closed": 1, "merged": 1}|{renovate/patch-updates,renovate/semver-7.x}` {
		t.Errorf("repo_report %s", got)
	}
	if !e.truth(t, `SELECT libyears = '{"libYears": {"managers": {"npm": 7.5, "dockerfile": 0.25}, "total": 7.75},
       "dependencyStatus": {"outdated": 3, "total": 5}}'::jsonb FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID) {
		t.Errorf("libyears %s", e.text(t, `SELECT libyears::text FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID))
	}
	// The dashboard (Spec 7.6 "Dashboard model"; the lists themselves are UT-13).
	for _, c := range []struct{ path, want string }{
		{`jsonb_array_length(dashboard->'updates'->'pendingApproval')`, "2"},
		{`jsonb_array_length(dashboard->'updates'->'rateLimited')`, "1"},
		{`dashboard->'updates'->'editedOrBlocked'->0->>'prNo'`, "41"},
		{`dashboard->'updates'->'pendingStatusChecks'->0->>'branchName'`, "renovate/debug-4.x"},
		{`dashboard->'updates'->'pendingBranchAutomerge'->0->>'branchName'`, "renovate/patch-updates"},
		{`dashboard->'updates'->'ignoredOrBlocked'->0->>'branchName'`, "renovate/lodash-4.x"},
		{`dashboard->'updates'->'open'->0->>'branchName'`, "renovate/typescript-5.x"},
		// An updateType outside the OA enum is absent; currentValue null stays.
		{`(dashboard->'updates'->'open'->0->'upgrades'->1->'updates'->0 ? 'updateType')::text`, "false"},
		{`jsonb_typeof(dashboard->'updates'->'open'->0->'upgrades'->1->'currentValue')`, "null"},
		{`jsonb_array_length(dashboard->'notes'->'repoProblems')`, "3"},
		{`dashboard->'notes'->>'warningMessages'`, `["Failed to look up npm package left-pad", "Failed to look up docker package nginx"]`},
		{`jsonb_array_length(dashboard->'deps'->'main'->'npm')`, "2"},
		{`dashboard->'deps'->'main'->'dockerfile'->0->'deps'->0->>'depName'`, "nginx"},
	} {
		if got := e.text(t, `SELECT (`+c.path+`)::text FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != c.want {
			t.Errorf("dashboard %s = %s, want %s", c.path, got, c.want)
		}
	}

	// Step 7: the organization aggregate (sums of the SQL of Spec 7.6).
	if got := e.text(t, `SELECT concat_ws('|', repo_counts::text, status_counts::text, pr_counts::text,
       libyears->'libYears'->>'total', libyears->'libYears'->'managers'->>'npm', libyears->'dependencyStatus'::text)
  FROM plumbline.org_aggregate WHERE org_id = $1`, j.OrgID); got != `{"total": 1, "installed": 1, "uninstalled": 0}|{"total": 1, "unknown": 1}|{"open": 4, "total": 6, "merged": 1, "ignored": 1}|7.75|7.5|{"total": 5, "outdated": 3}` {
		t.Errorf("org_aggregate %s", got)
	}

	// Step 4 of the fixture log.
	r := e.row(t, j)
	if r.http["api.github.com"] != 9 || r.http["registry.npmjs.org"] != 4 || r.content == nil || *r.content != 1 {
		t.Errorf("job_result %+v", r)
	}

	// A rerun changes no row.
	stamp := func() string {
		return e.text(t, `SELECT concat_ws('|', (SELECT updated_at FROM plumbline.repo WHERE id = $1)::text,
       (SELECT updated_at FROM plumbline.repo_report WHERE repo_id = $1)::text,
       (SELECT string_agg(number || '@' || updated_in_db || '@' || created_in_db, ',' ORDER BY number)
          FROM plumbline.pull_request WHERE repo_id = $1))`, j.RepoID)
	}
	before := stamp()
	if err := e.g.Run(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if after := stamp(); after != before {
		t.Errorf("the rerun changed rows:\n%s\n%s", before, after)
	}
}

// TestReportWebhookNewer checks the order of Spec 7.6 "Pull requests"
// (Q-63): a row whose updated_in_db is newer than updated_at of the cache
// item keeps its state; the report never changes the state of a row that
// exists.
func TestReportWebhookNewer(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	j := e.fixtureJob(t)
	e.Exec(t, `INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, link, updated_in_db)
VALUES ($1, 41, 'Update dependency chalk to v5', 'renovate/chalk-5.x', 'merged', 'x', '2026-11-30T09:00:00Z'),
       ($1, 44, 'Update dependency typescript to v5.9.3', 'renovate/typescript-5.x', 'closed', 'y', '2026-11-30T09:00:00Z')`, j.RepoID)
	if err := e.g.Run(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	prs := e.prs(t, j.RepoID)
	if prs[41].state != "merged" || prs[41].link != "x" || !prs[41].updated.Equal(ts("2026-11-30T09:00:00Z")) {
		t.Errorf("pull request 41 %+v", prs[41])
	}
	if prs[44].state != "closed" || prs[44].link != "y" {
		t.Errorf("pull request 44 %+v", prs[44])
	}
}

// TestReportVulnerableAndDryRun checks Spec 7.6 "Repository report" and
// Spec 4.11.7 for repo.vulnerable_at: only a remediate job with exit code
// 0 and the result done or automerged clears it, and only when the mark is
// not after the claim of the attempt (a match during the run keeps it); a
// dry run (Q-57, job_attempt.dry_run) never clears it and writes no
// pull_request rows (step 5 is skipped), but writes the repository report.
func TestReportVulnerableAndDryRun(t *testing.T) {
	// The fixture attempt was claimed at 2026-11-28T10:30Z (ActiveJob).
	for _, c := range []struct {
		name    string
		reason  string
		exit    int
		dry     bool
		marked  string // vulnerable_at
		cleared bool
	}{
		{"remediate done", "remediate", 0, false, "2026-11-28T10:00:00Z", true},
		{"remediate done, marked at the claim", "remediate", 0, false, "2026-11-28T10:30:00Z", true},
		{"remediate done, marked during the run", "remediate", 0, false, "2026-11-28T10:31:00Z", false},
		{"remediate failed", "remediate", 1, false, "2026-11-28T10:00:00Z", false},
		{"hourly done", "hourly", 0, false, "2026-11-28T10:00:00Z", false},
		{"remediate dry run", "remediate", 0, true, "2026-11-28T10:00:00Z", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newReportEnv(t, reportConfig())
			j := e.fixtureJob(t)
			e.Exec(t, `UPDATE plumbline.job SET reason = $2 WHERE id = $1`, j.ID, c.reason)
			e.Exec(t, `UPDATE plumbline.job_result SET exit_code_reported = $2 WHERE job_id = $1`, j.ID, c.exit)
			e.Exec(t, `UPDATE plumbline.job_attempt SET dry_run = $2 WHERE job_id = $1`, j.ID, c.dry)
			e.Exec(t, `UPDATE plumbline.repo SET vulnerable_at = $2 WHERE id = $1`, j.RepoID, c.marked)
			if err := e.g.Run(context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
			if got := e.truth(t, `SELECT vulnerable_at IS NULL FROM plumbline.repo WHERE id = $1`, j.RepoID); got != c.cleared {
				t.Errorf("vulnerable_at cleared %v, want %v", got, c.cleared)
			}
			n := e.Int(t, `SELECT count(*) FROM plumbline.pull_request WHERE repo_id = $1`, j.RepoID)
			if c.dry != (n == 0) {
				t.Errorf("%d pull request rows (dry run %v)", n, c.dry)
			}
			if got := e.text(t, `SELECT default_branch FROM plumbline.repo WHERE id = $1`, j.RepoID); got != "main" {
				t.Errorf("default_branch %s", got)
			}
			if c.dry && e.text(t, `SELECT pr_summary::text FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID) !=
				`{"open": 0, "total": 0, "closed": 0, "merged": 0}` {
				t.Error("pr_summary of a dry run")
			}
		})
	}
}

// TestReportGate checks the gate of Spec 7.6 "Ingest steps" (Q-59): an
// attempt that is not the newest attempt of its job, and an attempt with a
// later attempt of another job of the repository that has a report, write
// only step 4.
func TestReportGate(t *testing.T) {
	t.Run("older attempt", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		j := e.fixtureJob(t)
		e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 2, $2, $3, 2, 'default', 'main', 'k2')`, j.ID, j.RepoID, j.ClaimedAt.Add(time.Hour))
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); n != 0 {
			t.Error("an older attempt wrote repo_report")
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.pull_request WHERE repo_id = $1`, j.RepoID); n != 0 {
			t.Error("an older attempt wrote pull_request rows")
		}
		if r := e.row(t, j); !r.report {
			t.Error("step 4 is missing")
		}
	})
	t.Run("later job with a report", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		j := e.fixtureJob(t)
		later := uuid.New()
		e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 1, $2, $3, 2, 'default', 'main', 'k3')`, later, j.RepoID, j.ClaimedAt.Add(time.Hour))
		e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, report_present) VALUES ($1, 1, $2, false)`,
			later, j.RepoID)
		// Each attempt belongs to a job of the table job or job_history (the
		// finalize and the purges move a job in one statement).
		e.Exec(t, `INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, claimed_at, attempts, outcome, termination)
VALUES ($1, $2, 'hourly', 10, $3, $3, 1, 'success', 'success')`, later, j.RepoID, j.ClaimedAt.Add(time.Hour))
		// Without a report, the later job does not gate.
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); n != 1 {
			t.Fatal("no repo_report")
		}
		e.Exec(t, `UPDATE plumbline.job_result SET report_present = true WHERE job_id = $1`, later)
		e.Exec(t, `UPDATE plumbline.repo SET default_branch = 'newer' WHERE id = $1`, j.RepoID)
		e.Exec(t, `UPDATE plumbline.repo_report SET status = 'newer' WHERE repo_id = $1`, j.RepoID)
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if got := e.text(t, `SELECT default_branch || '|' || (SELECT status FROM plumbline.repo_report WHERE repo_id = $1)
  FROM plumbline.repo WHERE id = $1`, j.RepoID); got != "newer|newer" {
			t.Errorf("an attempt older than a report wrote steps 5 to 7: %s", got)
		}
	})
}

// TestReportGateActiveJob checks the gate of Spec 7.6 "Ingest steps" (Q-59)
// for a later job that is still in the table job: the late ingest of a
// finalized job writes only step 4.
func TestReportGateActiveJob(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	j := e.fixtureJob(t)
	e.Finish(t, j, time.Minute)
	later := uuid.New()
	claimed := j.ClaimedAt.Add(time.Hour)
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch,
       pool, queue_at_dequeue, attempts, log_key, size_class, started_at)
VALUES ($1, $2, 'hourly', 10, 'running', $3, 2, 'default', 'main', 1, 'k-later', 'm', $3)`, later, j.RepoID, claimed)
	e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 1, $2, $3, 2, 'default', 'main', 'k-later')`, later, j.RepoID, claimed)
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, report_present) VALUES ($1, 1, $2, true)`,
		later, j.RepoID)
	if err := e.g.Run(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); n != 0 {
		t.Error("an ingest older than the report of an active job wrote repo_report")
	}
	if r := e.row(t, j); !r.report {
		t.Error("step 4 is missing")
	}
}

// TestReportGateConcurrent checks the gate of Spec 7.6 "Ingest steps"
// (ADR-037: "a late ingest does not replace the data of a newer job") for
// two ingests of one repository at the same time: the late ingest of the
// older job A starts while the ingest transaction of the newer job B has
// written its job_result row with report_present but has not committed.
// After B commits, A writes only step 4, and repo_report keeps the data of
// B.
func TestReportGateConcurrent(t *testing.T) {
	ctx := context.Background()
	e := newReportEnv(t, reportConfig())
	a := e.fixtureJob(t)
	e.Finish(t, a, time.Minute)
	b := uuid.New()
	claimed := a.ClaimedAt.Add(time.Hour)
	e.Exec(t, `INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, claimed_at, attempts, outcome, termination)
VALUES ($1, $2, 'hourly', 10, $3, $3, 1, 'success', 'success')`, b, a.RepoID, claimed)
	e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 1, $2, $3, 2, 'default', 'main', 'k-b')`, b, a.RepoID, claimed)

	// The ingest transaction of B: step 4 and steps 5 to 7, not committed.
	txB, err := e.API.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = txB.Rollback(ctx) }()
	if _, err := txB.Exec(ctx, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, cli_status, report_present)
VALUES ($1, 1, $2, 'activated', true)`, b, a.RepoID); err != nil {
		t.Fatal(err)
	}
	rep, err := Decode([]byte(`{"status":"activated","problems":[{"msg":"from B"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.rw.Report(ctx, txB, Input{JobID: b, Attempt: 1, RepoID: a.RepoID, FullName: a.FullName,
		Report: rep.(Object)}); err != nil {
		t.Fatal(err)
	}

	// The late ingest of A starts and waits for a lock of B.
	done := make(chan error, 1)
	go func() { done <- e.g.Run(ctx, a.ID) }()
	waiting := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if e.Int(t, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0 {
			waiting = true
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the ingest of A ended before B committed: %v", err)
		default:
		}
	}
	if !waiting {
		t.Fatal("the ingest of A does not wait for the transaction of B")
	}
	if err := txB.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := e.text(t, `SELECT job_id::text || '|' || problems::text FROM plumbline.repo_report WHERE repo_id = $1`, a.RepoID); got != b.String()+`|[{"msg": "from B"}]` {
		t.Errorf("the late ingest of the older job replaced the data of the newer job: %s", got)
	}
	if r := e.row(t, a); !r.report {
		t.Error("step 4 of A is missing")
	}
}

// TestReportGatePlan checks that the gate of Spec 7.6 "Ingest steps" reads
// only the jobs and attempts of the repository through indexes: it runs in
// the transaction of every report ingest, and job_history, job_attempt and
// job_result keep the jobs of the history TTL of all repositories (Spec
// 3.6).
func TestReportGatePlan(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	j := e.fixtureJob(t)
	e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
SELECT gen_random_uuid(), 1, $1 + 1 + g % 5000, $2::timestamptz + make_interval(secs => g), 1, 'default', 'main', 'k' || g
  FROM generate_series(1, 50000) g`, j.RepoID, j.ClaimedAt)
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, report_present)
SELECT job_id, attempt, repo_id, true FROM plumbline.job_attempt WHERE repo_id <> $1`, j.RepoID)
	// Other repositories of the organization, each with a pending job and
	// a history.
	e.Exec(t, `INSERT INTO plumbline.repo (org_id, platform_key, full_name, name)
SELECT $1, 'other/' || g, 'other/' || g, 'r' || g FROM generate_series(1, 2000) g`, j.OrgID)
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority)
SELECT gen_random_uuid(), id, 'hourly', 10 FROM plumbline.repo WHERE id <> $1`, j.RepoID)
	e.Exec(t, `INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, attempts, outcome, termination)
SELECT gen_random_uuid(), r.id, 'hourly', 10, now(), 1, 'success', 'success'
  FROM plumbline.repo r, generate_series(1, 20) g WHERE r.id <> $1`, j.RepoID)
	e.Exec(t, `ANALYZE plumbline.job_attempt, plumbline.job_result, plumbline.job, plumbline.job_history`)
	plan := e.text(t, `EXPLAIN (FORMAT JSON) `+metaSQL, j.ID, j.Attempt)
	var root []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(plan), &root); err != nil || len(root) != 1 {
		t.Fatalf("plan %s: %v", plan, err)
	}
	var walk func(n planNode)
	walk = func(n planNode) {
		if n.NodeType == "Seq Scan" && n.Relation != "repo" && n.Relation != "org" {
			t.Errorf("the gate scans the table %s: %s", n.Relation, plan)
		}
		for _, c := range n.Plans {
			walk(c)
		}
	}
	walk(root[0].Plan)
	// The gate still answers for the attempt.
	if err := e.g.Run(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); n != 1 {
		t.Error("the newest attempt wrote no repo_report")
	}
}

// planNode is a node of EXPLAIN (FORMAT JSON).
type planNode struct {
	NodeType string     `json:"Node Type"`
	Relation string     `json:"Relation Name"`
	Plans    []planNode `json:"Plans"`
}

// TestReportBranchPrefix checks the rules of Spec 7.6 "Branch prefix": the
// value of the debug log (rule 1), else the stored column (rule 2), else
// the merged admin value of the pool (rule 3), else NULL; a value that
// fails its check (1 to 100 characters, no white space) falls through.
func TestReportBranchPrefix(t *testing.T) {
	logWith := func(prefix string) string {
		line := `{"level":20,"repository":"` + fixtureRepo + `","config":{"branchPrefix":"` + prefix + `"},"msg":"Repository config"}` + "\n"
		if prefix == "" {
			line = ""
		}
		return line + `{"level":30,"repository":"` + fixtureRepo + `","durationMs":5,"status":"activated","result":"done","msg":"Repository finished"}` + "\n"
	}
	for _, c := range []struct {
		name, log string
		stored    *string
		cfg       *config.Config
		want      string
	}{
		{"log", logWith("log/"), ptr("stored/"), reportConfig(), "log/"},
		{"log with white space", logWith("bad prefix/"), ptr("stored/"), reportConfig(), "stored/"},
		{"stored", logWith(""), ptr("stored/"), reportConfig(), "stored/"},
		{"pool", logWith(""), nil, reportConfig(), "pool/"},
		{"invalid stored", logWith(""), ptr(strings.Repeat("x", 101)), reportConfig(), "pool/"},
		{"none", logWith(""), nil, nil, "<null>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newReportEnv(t, c.cfg)
			j := e.ActiveJob(t, fixtureRepo)
			e.Exec(t, `UPDATE plumbline.repo SET effective_branch_prefix = $2 WHERE id = $1`, j.RepoID, c.stored)
			e.upload(t, j, logstore.KindReport, `{"repositories":{"`+fixtureRepo+`":{"status":"activated","problems":[]}}}`)
			e.upload(t, j, logstore.KindDebugLog, c.log)
			if err := e.g.Run(context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
			if got := e.text(t, `SELECT effective_branch_prefix FROM plumbline.repo WHERE id = $1`, j.RepoID); got != c.want {
				t.Errorf("effective_branch_prefix %s, want %s", got, c.want)
			}
		})
	}
}

func ptr(s string) *string { return &s }

// TestReportCacheChoice checks the repository cache input of Spec 7.6
// ("Inputs", step 1): the copy of the job, else the newest generation; a
// copy whose envelope names another repository is a warning, and the
// ingest continues without the cache (the stored automerge list stays, the
// base branch comes from defaultBranch).
func TestReportCacheChoice(t *testing.T) {
	t.Run("newest generation", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		j := e.ActiveJob(t, fixtureRepo)
		e.upload(t, j, logstore.KindReport, string(readFixture(t, "report.json")))
		other := []byte(strings.Replace(string(readFixture(t, "repo-cache.json")), `"revision":13`, `"revision":14`, 1))
		e.storeCache(t, j.RepoID, 1, uuid.New(), []byte(`{"repository":"`+fixtureRepo+`","payload":"broken"}`))
		e.storeCache(t, j.RepoID, 2, uuid.New(), other)
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if got := e.text(t, `SELECT effective_base_branches::text FROM plumbline.repo WHERE id = $1`, j.RepoID); got != "{develop,main}" {
			t.Errorf("the newest generation is not used: %s (%s)", got, e.logs)
		}
	})
	t.Run("job copy before a newer generation", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		j := e.ActiveJob(t, fixtureRepo)
		e.upload(t, j, logstore.KindReport, string(readFixture(t, "report.json")))
		e.storeCache(t, j.RepoID, 1, j.ID, readFixture(t, "repo-cache.json"))
		e.storeCache(t, j.RepoID, 2, uuid.New(), []byte(`{"repository":"`+fixtureRepo+`","payload":"broken"}`))
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if got := e.text(t, `SELECT automerge_branches::text FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != "{renovate/patch-updates,renovate/semver-7.x}" {
			t.Errorf("the copy of the job is not used: %s", got)
		}
	})
	t.Run("foreign repository", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		j := e.ActiveJob(t, fixtureRepo)
		e.upload(t, j, logstore.KindReport, string(readFixture(t, "report.json")))
		foreign := strings.Replace(string(readFixture(t, "repo-cache.json")), fixtureRepo, "coderpunch/other", 1)
		e.storeCache(t, j.RepoID, 1, j.ID, []byte(foreign))
		e.Exec(t, `INSERT INTO plumbline.repo_report (repo_id, job_id, automerge_branches) VALUES ($1, $2, '{renovate/kept}')`,
			j.RepoID, uuid.New())
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(e.logs.String(), "the repository cache is not used") {
			t.Errorf("no warning: %s", e.logs)
		}
		if got := e.text(t, `SELECT effective_base_branches::text || '|' || (SELECT automerge_branches::text
  FROM plumbline.repo_report WHERE repo_id = $1) FROM plumbline.repo WHERE id = $1`, j.RepoID); got != "{main}|{renovate/kept}" {
			t.Errorf("without the cache: %s", got)
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.pull_request WHERE repo_id = $1 AND state <> 'open'`, j.RepoID); n != 0 {
			t.Errorf("%d rows from a foreign cache", n)
		}
	})
}

// TestReportCacheBomb is the ingest part of ST-14 (Spec 13.3, Spec 7.6
// step 1, Spec 11.5.3 TM-14) for a stored repository cache of a few KB
// whose payload is 24 MiB of JSON (a Brotli bomb): the task runs with a
// bounded allocation and uses the members that steps 5 and 6 read.
func TestReportCacheBomb(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	j := e.ActiveJob(t, fixtureRepo)
	e.upload(t, j, logstore.KindReport, string(readFixture(t, "report.json")))
	bomb := brotliEnvelope(t, fixtureRepo, lit(`{"x":[`), rep("[],", 8<<20),
		lit(`[]],"scan":{"trunk":{"packageFiles":{"npm":[1]}}},"branches":[{"automerge":true,"branchName":"renovate/bomb"}]}`))
	e.storeCache(t, j.RepoID, 1, j.ID, bomb)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := e.g.Run(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
		t.Errorf("the ingest allocates %d MiB for a cache of %d bytes", got>>20, len(bomb))
	}
	if got := e.text(t, `SELECT effective_base_branches::text || '|' || (SELECT automerge_branches::text
  FROM plumbline.repo_report WHERE repo_id = $1) FROM plumbline.repo WHERE id = $1`, j.RepoID); got != "{trunk}|{renovate/bomb}" {
		t.Errorf("the cache is not used: %s (%s)", got, e.logs)
	}
}

// uploadReport stores body as the report of the attempt, up to the report
// limit of Spec 7.5.
func (e *renv) uploadReport(t *testing.T, j logstoretest.Job, body []byte) {
	t.Helper()
	if _, err := e.arts.Put(context.Background(), e.API, logstore.PutRequest{JobID: j.ID, Attempt: j.Attempt,
		RepoID: j.RepoID, Kind: logstore.KindReport, LogKey: j.LogKey, Body: bytes.NewReader(body),
		Max: ReportMaxBytes}); err != nil {
		t.Fatal(err)
	}
}

// reportBombAlloc bounds the allocation of the ingest of one hostile report
// of 16 MiB: two times the memory limit of the entry (the arrays that
// double), plus the read of the stored report and the rest of the ingest.
const reportBombAlloc = 2*ReportMemoryFactor*ReportMaxBytes + 32<<20

// reportConvertHeap bounds the peak growth of the live heap of one ingest
// whose entry is in the decode limit (Spec 7.6 step 2): the entry (at most
// the memory limit of 64 MiB) and its conversion of at most MaxReportItems
// list elements (Spec 7.6 "Ingest steps").
const reportConvertHeap = ReportMemoryFactor*ReportMaxBytes + 64<<20

// reportConvertAlloc bounds the allocation of such an ingest: the decode
// (two times the memory limit of the entry) and the conversion of at most
// MaxReportItems elements with its copies and the dashboard JSON.
const reportConvertAlloc = 2*ReportMemoryFactor*ReportMaxBytes + 64<<20

// conversionShapes are the report shapes of 3 MiB whose entry is in the
// decode limit, with 2^20 empty list elements that the ingest converts for
// the dashboard and the pull requests: deps, branches, upgrades of one
// branch, updates of one dep, distinct warnings of one problem. Without MaxReportItems, the ingest allocated
// about 2 GiB for each, with a peak heap growth of 538 to 668 MiB. The
// shapes with cut false have MaxReportItems elements, the most that the
// ingest converts into a dashboard: branches that go into two lists of the
// dashboard each (a dashboard above 4 MiB as JSON, stored as NULL), and
// deps (a dashboard below 4 MiB).
func conversionShapes(fullName string) []struct {
	name string
	cut  bool
	body []byte
} {
	list := func(item string, n int) string { return strings.Repeat(item+",", n-1) + item }
	var warnings strings.Builder
	for i := range 1 << 20 {
		if i > 0 {
			warnings.WriteByte(',')
		}
		warnings.WriteString(`"` + strconv.FormatInt(int64(i), 36) + `"`)
	}
	head := `{"repositories":{"` + fullName + `":{"defaultBranch":"main",`
	const tail = `}}}`
	return []struct {
		name string
		cut  bool
		body []byte
	}{
		{"deps", true, []byte(head + `"packageFiles":{"npm":[{"packageFile":"a","deps":[` + list("{}", 1<<20) + `]}]}` + tail)},
		{"branches", true, []byte(head + `"branches":[` + list("{}", 1<<20) + `]` + tail)},
		{"upgrades", true, []byte(head + `"branches":[{"branchName":"renovate/a","upgrades":[` + list("{}", 1<<20) + `]}]` + tail)},
		{"updates", true, []byte(head + `"packageFiles":{"npm":[{"packageFile":"a","deps":[{"updates":[` +
			list("{}", 1<<20) + `]}]}]}` + tail)},
		{"warnings", true, []byte(head + `"problems":[{"level":40,"msg":"m","warnings":[` + warnings.String() + `]}]` + tail)},
		{"branches at the cap", false, []byte(head + `"branches":[` +
			list(`{"branchName":"renovate/a","result":"needs-approval","prBlockedBy":"BranchAutomerge"}`, MaxReportBranches) + `]` + tail)},
		{"deps at the cap", false, []byte(head + `"packageFiles":{"npm":[{"packageFile":"a","deps":[` +
			list(`{"depName":"a"}`, MaxReportItems-2) + `]}]}` + tail)},
		// No defaultBranch and no repository cache: no base branch, so the
		// dashboard has no deps and the deps do not count against the cap
		// (VR-NOBASE-01).
		{"deps without a base branch", false, []byte(`{"repositories":{"` + fullName + `":{` +
			`"packageFiles":{"npm":[{"packageFile":"a","deps":[` + list(`{"depName":"a"}`, 2*MaxReportItems) + `]}]}` + tail)},
	}
}

// TestReportItemsPullRequests checks step 5 with the cap of the list
// elements (Spec 7.6 "Ingest steps", VR-01): the upgrades of a branch that
// take all of the cap leave the fields of step 5 of the later branches, so
// a later branch with a pull request gets its row and a closed ignored row
// of a branch with the result already-existed stays ignored. Only branches
// above their own cap (MaxReportBranches, ADR-040) are left out; the ingest
// then keeps the ignored flags with a warning. Before, the upgrades used up
// the cap, the later branches had no row, and the closed row lost its
// ignored flag.
func TestReportItemsPullRequests(t *testing.T) {
	head := func(fullName string) string {
		return `{"repositories":{"` + fullName + `":{"defaultBranch":"main","branches":[`
	}
	const tail = `]}}}`
	late := `{"branchName":"renovate/late","prNo":8,"prTitle":"Late","result":"done"},` +
		`{"branchName":"renovate/closed","result":"already-existed"}`
	for _, c := range []struct {
		name     string
		branches string
		row8     bool
		warning  string // "" for a dashboard that is not NULL
	}{
		{"upgrades at the cap", `{"branchName":"renovate/big","upgrades":[` + strings.Repeat(`{},`, MaxReportItems) + `{}]},` + late,
			true, "list elements for the dashboard"},
		{"branches at the cap", strings.Repeat(`{},`, MaxReportBranches-2) + late, true, ""},
		{"branches above the cap", strings.Repeat(`{},`, MaxReportBranches) + `{"branchName":"renovate/other","result":"done"}`,
			false, "the report has more than 25000 branches; the other branches are ignored, the ignored flags of the pull requests stay"},
		// The last branch at the cap has the pull request, the branch above
		// it the result already-existed.
		{"one branch above the cap", strings.Repeat(`{},`, MaxReportBranches-1) + late, true, "list elements for the dashboard"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newReportEnv(t, reportConfig())
			j := e.ActiveJob(t, "coderpunch/items")
			e.Exec(t, `INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, link, updated_in_db, ignored)
VALUES ($1, 7, 'Closed', 'renovate/closed', 'closed', 'x', '2026-11-24T09:00:00Z', true)`, j.RepoID)
			e.uploadReport(t, j, []byte(head(j.FullName)+c.branches+tail))
			if err := e.g.Run(context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
			prs := e.prs(t, j.RepoID)
			if !prs[7].ignored {
				t.Errorf("the closed row lost its ignored flag: %+v", prs[7])
			}
			if r, ok := prs[8]; ok != c.row8 || ok && (r.state != "open" || r.title != "Late" || r.branch != "renovate/late") {
				t.Errorf("pull request 8 %+v (%v)", r, ok)
			}
			if !strings.Contains(e.logs.String(), c.warning) || c.warning == "" && e.logs.String() != "" {
				t.Errorf("no warning %q: %s", c.warning, e.logs)
			}
			if null := e.truth(t, `SELECT dashboard IS NULL FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); null != (c.warning != "") {
				t.Errorf("dashboard NULL %v", null)
			}
		})
	}
}

// storedShapes are reports whose entry is in the decode limit, with
// objects of many members or, at the report limit of 16 MiB, with strings
// of invalid UTF-8 (bytes 0xFF) in the values that the ingest stores as
// they are. The decoder replaces each such
// byte with U+FFFD (3 bytes), so the JSON text of the values is about 3
// times the report text. Before MaxStoredJSONBytes, the ingest stored about
// 48 MiB of problems or LibYears with a peak heap growth of 212 to 270 MiB.
// warning is the warning of the value above its limit; problems keeps the
// stored value ([] for a new repository), libYearsWithStatus becomes NULL.
// The notes of the problems stop at the 4 MiB of the dashboard, which is
// then NULL (dashboardNull).
func storedShapes(fullName string) []struct {
	name, warning string
	dashboardNull bool
	body          []byte
} {
	ff := func(n int) string { return string(bytes.Repeat([]byte{0xff}, n)) }
	// fill writes items until the report is at the report limit.
	fill := func(head, tail string, item func(i int) string) []byte {
		var b bytes.Buffer
		b.WriteString(head)
		for i := 0; ; i++ {
			it := item(i)
			if b.Len()+len(it)+1+len(tail) > ReportMaxBytes {
				break
			}
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(it)
		}
		b.WriteString(tail)
		return b.Bytes()
	}
	head := `{"repositories":{"` + fullName + `":{"defaultBranch":"main",`
	return []struct {
		name, warning string
		dashboardNull bool
		body          []byte
	}{
		{"problems of invalid UTF-8", "problems is above 4 MiB as JSON", true,
			fill(head+`"problems":[`, `]}}}`, func(i int) string {
				return `{"level":40,"msg":"` + strconv.Itoa(i) + ff(17<<10) + `"}`
			})},
		{"problem fields of invalid UTF-8", "problems is above 4 MiB as JSON", true,
			fill(head+`"problems":[`, `]}}}`, func(i int) string {
				return `{"level":40,"msg":"` + strconv.Itoa(i) + ff(21840) + `","depName":"` + ff(21840) +
					`","packageFile":"` + ff(21840) + `"}`
			})},
		{"libYearsWithStatus of invalid UTF-8", "libYearsWithStatus is above 4 MiB as JSON", false,
			fill(head+`"libYearsWithStatus":{"libYears":{"managers":{"npm":1},"total":1},`+
				`"dependencyStatus":{"outdated":0,"total":1},"x":[`, `]}}}}`, func(int) string {
				return `"` + ff(21840) + `"`
			})},
		// Objects with many members (MEM-1): above the limit of the JSON
		// text, so the key check of storable never runs on them. Before,
		// the key check made a map with room for all members first: 53
		// MiB for the problems, and a peak of 79 MiB for the nested
		// LibYears, outside the budget.
		{"problems with many keys", "problems is above 4 MiB as JSON", false,
			[]byte(head + `"problems":[{` + strings.Repeat(`"a":0,`, 1<<20-1) + `"a":0}]}}}`)},
		{"nested libYearsWithStatus with many keys", "libYearsWithStatus is above 4 MiB as JSON", false,
			[]byte(head + `"libYearsWithStatus":{"x":{` + strings.Repeat(`"a":0,`, 1<<20-1) + `"a":0},` +
				strings.Repeat(`"a":0,`, 1<<19-2) + `"a":0}}}}`)},
	}
}

// heapUseGOGC is the GOGC of heapUse: the heap can grow by this percent of
// the live heap before a GC cycle starts.
const heapUseGOGC = 20

// heapUse runs fn and gives the peak growth of the live heap and the
// allocation in all. A low GOGC keeps the garbage small, so that the heap
// shows the live values (the soft memory limit of Spec 10.2.3 does this in
// a replica); a goroutine reads the heap every 2 ms.
func heapUse(fn func()) (peak int64, alloc uint64) {
	defer debug.SetGCPercent(debug.SetGCPercent(heapUseGOGC))
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	stop := make(chan struct{})
	top := make(chan uint64)
	go func() {
		var m runtime.MemStats
		var heap uint64
		tick := time.NewTicker(2 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				top <- heap
				return
			case <-tick.C:
				runtime.ReadMemStats(&m)
				heap = max(heap, m.HeapAlloc)
			}
		}
	}()
	fn()
	close(stop)
	heap := <-top
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	return max(int64(heap), int64(after.HeapAlloc)) - int64(base.HeapAlloc), after.TotalAlloc - base.TotalAlloc
}

// TestReportBomb is the ingest part of ST-14 (Spec 13.3, Spec 7.6 step 2,
// Spec 11.5.3 TM-14) for hostile reports at the report limit of 16 MiB:
// a list of numbers, a list of empty lists, an object with many keys and
// lists nested to the depth limit, each in a member that the ingest reads,
// and a list of numbers in a member that it does not read. The old decoder
// held 143 to 319 MiB of each in memory and allocated up to 1.7 GiB. The
// ingest now allocates at most reportBombAlloc; an entry above its memory
// limit is not used (report_present is false, with a warning), and the
// member that the ingest does not read costs no memory. The task succeeds.
//
// The conversion shapes have an entry in the decode limit with 2^20 list
// elements: the ingest uses the report, converts at most MaxReportItems
// elements, stores the dashboard as NULL with a warning, and its live heap
// grows by at most reportConvertHeap. The stored shapes have an entry in
// the decode limit with strings of invalid UTF-8 in problems and
// libYearsWithStatus: the ingest uses the report, the value above
// MaxStoredJSONBytes fails its check with a warning, and the live heap
// grows by at most reportConvertHeap.
func TestReportBomb(t *testing.T) {
	for _, h := range hostileShapes() {
		t.Run(h.name, func(t *testing.T) {
			e := newReportEnv(t, reportConfig())
			j := e.ActiveJob(t, "coderpunch/bomb")
			e.uploadReport(t, j, hostileReport(ReportMaxBytes, j.FullName, h.key, h.prefix, h.item, h.sep, h.suffix))
			var err error
			peak, alloc := heapUse(func() { err = e.g.Run(context.Background(), j.ID) })
			if err != nil {
				t.Fatal(err)
			}
			if alloc > reportBombAlloc {
				t.Errorf("the ingest allocates %d MiB for a report of 16 MiB", alloc>>20)
			}
			if peak > reportConvertHeap {
				t.Errorf("the heap grows by %d MiB", peak>>20)
			}
			t.Logf("%s: %d MiB allocated, peak heap growth %d MiB", h.name, alloc>>20, peak>>20)
			unread := h.key == "x"
			if got := e.row(t, j).report; got != unread {
				t.Errorf("report_present %v", got)
			}
			if warned := strings.Contains(e.logs.String(), "above its memory limit"); warned == unread {
				t.Errorf("memory limit warning %v: %s", warned, e.logs)
			}
			if e.g.reportMemUsed.Load() != 0 {
				t.Errorf("%d bytes of the report memory budget are still reserved", e.g.reportMemUsed.Load())
			}
		})
	}
	for _, h := range conversionShapes("coderpunch/bomb") {
		t.Run(h.name, func(t *testing.T) {
			e := newReportEnv(t, reportConfig())
			j := e.ActiveJob(t, "coderpunch/bomb")
			e.uploadReport(t, j, h.body)
			var err error
			peak, alloc := heapUse(func() { err = e.g.Run(context.Background(), j.ID) })
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %d bytes, %d MiB allocated, peak heap growth %d MiB", h.name, len(h.body), alloc>>20, peak>>20)
			if peak > reportConvertHeap {
				t.Errorf("the heap grows by %d MiB", peak>>20)
			}
			if alloc > reportConvertAlloc {
				t.Errorf("the ingest allocates %d MiB", alloc>>20)
			}
			if !e.row(t, j).report {
				t.Error("the report entry in the decode limit is not used")
			}
			if warned := strings.Contains(e.logs.String(), "list elements for the dashboard"); warned != h.cut {
				t.Errorf("warning for the cap of the list elements %v: %s", warned, e.logs)
			}
			tooLarge := strings.Contains(e.logs.String(), "the dashboard is above 4 MiB as JSON")
			if null := e.truth(t, `SELECT dashboard IS NULL FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); null != (h.cut || tooLarge) {
				t.Errorf("dashboard NULL %v, above 4 MiB %v", null, tooLarge)
			}
			if wantLarge := h.name == "branches at the cap"; tooLarge != wantLarge {
				t.Errorf("dashboard above 4 MiB %v", tooLarge)
			}
			if h.name == "deps without a base branch" {
				if got := e.text(t, `SELECT array_to_string(package_files, ',') || '|' || (r.dashboard->'deps')::text
 FROM plumbline.repo JOIN plumbline.repo_report r ON r.repo_id = repo.id WHERE repo.id = $1`, j.RepoID); got != "a|{}" {
					t.Errorf("package files and dashboard deps %q", got)
				}
			}
			if e.g.reportMemUsed.Load() != 0 {
				t.Errorf("%d bytes of the report memory budget are still reserved", e.g.reportMemUsed.Load())
			}
		})
	}
	for _, h := range storedShapes("coderpunch/bomb") {
		t.Run(h.name, func(t *testing.T) {
			e := newReportEnv(t, reportConfig())
			j := e.ActiveJob(t, "coderpunch/bomb")
			e.uploadReport(t, j, h.body)
			var err error
			peak, alloc := heapUse(func() { err = e.g.Run(context.Background(), j.ID) })
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %d bytes, %d MiB allocated, peak heap growth %d MiB", h.name, len(h.body), alloc>>20, peak>>20)
			if peak > reportConvertHeap {
				t.Errorf("the heap grows by %d MiB", peak>>20)
			}
			if alloc > reportConvertAlloc {
				t.Errorf("the ingest allocates %d MiB", alloc>>20)
			}
			if !e.row(t, j).report {
				t.Fatalf("the report entry in the decode limit is not used: %s", e.logs)
			}
			if !strings.Contains(e.logs.String(), h.warning) {
				t.Errorf("no warning %q: %s", h.warning, e.logs)
			}
			if got := e.text(t, `SELECT problems::text || '|' || (libyears IS NULL)::text FROM plumbline.repo_report
 WHERE repo_id = $1`, j.RepoID); got != "[]|true" {
				t.Errorf("problems and libyears IS NULL: %.100s", got)
			}
			tooLarge := strings.Contains(e.logs.String(), "the dashboard is above 4 MiB as JSON")
			if null := e.truth(t, `SELECT dashboard IS NULL FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); null != h.dashboardNull || tooLarge != h.dashboardNull {
				t.Errorf("dashboard NULL %v, above 4 MiB %v", null, tooLarge)
			}
			if e.g.reportMemUsed.Load() != 0 {
				t.Errorf("%d bytes of the report memory budget are still reserved", e.g.reportMemUsed.Load())
			}
		})
	}
}

// TestReportBombConcurrent checks the report memory budget of a process
// (Spec 7.6 step 2) with the task workers of a plumbline-api replica (Spec
// 10.2.3): ingests of hostile reports of 16 MiB, of the conversion shapes,
// of reports of 16 MiB with invalid UTF-8 in problems and
// libYearsWithStatus (storedShapes, ST-14) and of the fixture report run
// at the same time. The reservations never pass the budget, so the decoded
// entries in memory stay below it; the conversion of each ingest is in the
// cap of MaxReportItems and the stored values stop at MaxStoredJSONBytes,
// so the heap grows by at most the budget and reportConvertHeap for each
// ingest that converts or stores. Each ingest finishes, the fixture report
// is used.
func TestReportBombConcurrent(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	o := e.g.o
	o.ReportMemoryBytes = ReportMemoryFactor * ReportMaxBytes // one entry at its limit
	g := New(o)
	var hostile, convert, stored, valid []logstoretest.Job
	for i := range 4 {
		j := e.ActiveJob(t, fmt.Sprintf("coderpunch/bomb%d", i))
		h := hostileShapes()[i]
		e.uploadReport(t, j, hostileReport(ReportMaxBytes, j.FullName, h.key, h.prefix, h.item, h.sep, h.suffix))
		hostile = append(hostile, j)
	}
	for i := range 4 {
		j := e.ActiveJob(t, fmt.Sprintf("coderpunch/convert%d", i))
		e.uploadReport(t, j, conversionShapes(j.FullName)[i].body)
		convert = append(convert, j)
	}
	for i, name := range []string{"problems of invalid UTF-8", "libYearsWithStatus of invalid UTF-8"} {
		j := e.ActiveJob(t, fmt.Sprintf("coderpunch/stored%d", i))
		for _, h := range storedShapes(j.FullName) {
			if h.name == name {
				e.uploadReport(t, j, h.body)
				stored = append(stored, j)
			}
		}
	}
	if len(stored) != 2 {
		t.Fatalf("%d stored shapes", len(stored))
	}
	for i := range 2 {
		j := e.ActiveJob(t, fmt.Sprintf("coderpunch/valid%d", i))
		e.upload(t, j, logstore.KindReport, strings.ReplaceAll(string(readFixture(t, "report.json")), fixtureRepo, j.FullName))
		valid = append(valid, j)
	}
	var wg sync.WaitGroup
	errs := make(chan error, len(hostile)+len(convert)+len(stored)+len(valid))
	growth, _ := heapUse(func() {
		for _, j := range slices.Concat(hostile, convert, stored, valid) {
			wg.Go(func() { errs <- g.Run(context.Background(), j.ID) })
		}
		wg.Wait()
	})
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if got := g.reportMemPeak.Load(); got > o.ReportMemoryBytes {
		t.Errorf("the reservations reached %d bytes, the budget is %d", got, o.ReportMemoryBytes)
	}
	if g.reportMemUsed.Load() != 0 {
		t.Errorf("%d bytes are still reserved", g.reportMemUsed.Load())
	}
	t.Logf("peak heap growth %d MiB with a budget of %d MiB", growth>>20, o.ReportMemoryBytes>>20)
	if bound := 3*o.ReportMemoryBytes + int64(len(convert)+len(stored))*(reportConvertHeap-ReportMemoryFactor*ReportMaxBytes); growth > bound {
		t.Errorf("the heap grew by %d MiB, above %d MiB", growth>>20, bound>>20)
	}
	for _, j := range hostile[:3] {
		if e.row(t, j).report {
			t.Errorf("job %s: a hostile report was used", j.FullName)
		}
	}
	for _, j := range slices.Concat(convert, stored, valid) {
		if !e.row(t, j).report {
			t.Errorf("job %s: the report was not used", j.FullName)
		}
	}
	// The values above MaxStoredJSONBytes are not stored: problems keeps
	// the stored value, libYearsWithStatus is NULL.
	for _, j := range stored {
		if got := e.text(t, `SELECT problems::text || '|' || (libyears IS NULL)::text FROM plumbline.repo_report
 WHERE repo_id = $1`, j.RepoID); got != "[]|true" {
			t.Errorf("job %s: problems and libyears IS NULL: %.100s", j.FullName, got)
		}
	}
}

// TestReportHostile is the ingest part of ST-14 (Spec 13.3): a hostile
// report with wrong types and an entry of another repository. The other
// repository keeps its rows byte for byte; each value that fails its check
// keeps the stored value, or becomes NULL for repo_report.libyears (C-8);
// the task succeeds.
func TestReportHostile(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/target")
	_, victim := e.Repo(t, "coderpunch/victim")
	e.Exec(t, `INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, link)
VALUES ($1, 7, 'victim pr', 'renovate/x', 'open', 'https://github.com/coderpunch/victim/pull/7')`, victim)
	e.Exec(t, `INSERT INTO plumbline.repo_report (repo_id, job_id, status) VALUES ($1, $2, 'activated')`, victim, uuid.New())
	e.Exec(t, `UPDATE plumbline.repo SET default_branch = 'trunk', dashboard_issue = 9 WHERE id = $1`, victim)
	e.Exec(t, `UPDATE plumbline.repo SET default_branch = 'stable', dashboard_issue = 7, package_files = '{old.json}',
       config_file_name = 'old.json' WHERE id = $1`, j.RepoID)
	e.Exec(t, `INSERT INTO plumbline.repo_report (repo_id, job_id, problems, automerge_branches)
VALUES ($1, $2, '[{"msg":"kept"}]', '{renovate/kept}')`, j.RepoID, uuid.New())
	victimRows := func() string {
		return e.text(t, `SELECT concat_ws('|', (SELECT row_to_json(r)::text FROM plumbline.repo r WHERE id = $1),
       (SELECT row_to_json(rr)::text FROM plumbline.repo_report rr WHERE repo_id = $1),
       (SELECT string_agg(row_to_json(p)::text, ',') FROM plumbline.pull_request p WHERE repo_id = $1),
       (SELECT count(*)::text FROM plumbline.pull_request WHERE repo_id = $1))`, victim)
	}
	before := victimRows()
	e.upload(t, j, logstore.KindReport, `{"repositories":{
  "coderpunch/victim":{"status":"disabled","defaultBranch":"evil","dependencyDashboardIssue":1,
    "branches":[{"branchName":"renovate/evil","prNo":7,"prTitle":"evil","result":"done"},
                {"branchName":"renovate/evil2","prNo":8,"prTitle":"evil","result":"done"}]},
  "coderpunch/target":{"status":"activated","defaultBranch":5,"dependencyDashboardIssue":"12",
    "packageFiles":3,"configFileName":"bad\u0007name","problems":{"msg":"x"},
    "libYearsWithStatus":{"libYears":{"total":-1}},
    "branches":[{"branchName":"bad..name","prNo":3,"prTitle":"t","result":"done"},
                {"branchName":"renovate/ok","prNo":2147483648,"prTitle":"t","result":"done"},
                {"branchName":"renovate/ok2","prNo":5,"prTitle":7,"result":"done"},
                "not an object"]}}}`)
	if err := e.g.Run(ctx, j.ID); err != nil {
		t.Fatalf("a hostile report failed the task: %v", err)
	}
	if after := victimRows(); after != before {
		t.Errorf("the other repository changed:\n%s\n%s", before, after)
	}
	if got := e.text(t, `SELECT concat_ws('|', default_branch, dashboard_issue::text, package_files::text, config_file_name)
  FROM plumbline.repo WHERE id = $1`, j.RepoID); got != "stable|7|{old.json}|old.json" {
		t.Errorf("stored values %s", got)
	}
	if got := e.text(t, `SELECT concat_ws('|', problems::text, coalesce(libyears::text, 'NULL'), automerge_branches::text)
  FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != `[{"msg": "kept"}]|NULL|{renovate/kept}` {
		t.Errorf("repo_report %s", got)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.pull_request WHERE repo_id = $1`, j.RepoID); n != 0 {
		t.Errorf("%d pull request rows of invalid branches", n)
	}
	if !strings.Contains(e.logs.String(), "fails its check") {
		t.Errorf("no warning: %s", e.logs)
	}
}

// TestReportHostileValues is the ingest part of ST-14 (Spec 13.3) for the
// values that PostgreSQL would refuse or read in another way than the
// check (Spec 7.6 "Ingest steps": a value of the report or of the
// repository cache that fails its check never stops the transaction; Spec
// 7.6 "LibYears": a value that passes is stored without change, so the
// aggregate reads only checked values). A duplicated key of
// libYearsWithStatus (jsonb keeps the last member) and a U+0000 in a
// string (refused in jsonb and in text) each fail their check: the task
// succeeds, job_result is written, the stored value stays or becomes NULL,
// and a warning is logged.
func TestReportHostileValues(t *testing.T) {
	keptProblems := func(t *testing.T, e *renv, j logstoretest.Job) {
		if got := e.text(t, `SELECT problems::text FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != `[{"msg": "kept"}]` {
			t.Errorf("problems %s", got)
		}
	}
	const okLY = `{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":1}}`
	for _, c := range []struct {
		name, report, log string
		cache             string // the cache payload; "" for none
		check             func(t *testing.T, e *renv, j logstoretest.Job)
	}{
		{name: "duplicate non-numeric status total",
			report: `"libYearsWithStatus":{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":1,"total":"x"}}`},
		{name: "duplicate outdated above total",
			report: `"libYearsWithStatus":{"libYears":{"total":1},"dependencyStatus":{"outdated":1,"total":2,"outdated":5}}`},
		{name: "duplicate total out of range",
			report: `"libYearsWithStatus":{"libYears":{"total":1,"total":-1e300},"dependencyStatus":{"outdated":0,"total":1}}`},
		{name: "duplicate libYears",
			report: `"libYearsWithStatus":{"libYears":{"total":1},"libYears":{"total":"x"},"dependencyStatus":{"outdated":0,"total":1}}`},
		{name: "NUL in a manager key",
			report: `"libYearsWithStatus":{"libYears":{"total":1,"managers":{"n\u0000pm":1}},"dependencyStatus":{"outdated":0,"total":1}}`},
		// A number that PostgreSQL numeric cannot hold (jsonb refuses it
		// with SQLSTATE 22003) fails the check of the stored value.
		{name: "libYears total below 1e-16383",
			report: `"libYearsWithStatus":{"libYears":{"total":1e-20000},"dependencyStatus":{"outdated":0,"total":1}}`},
		{name: "libYears total above 131072 digits",
			report: `"libYearsWithStatus":{"libYears":{"total":1e131072},"dependencyStatus":{"outdated":0,"total":1}}`},
		{name: "libYears total with 20000 decimals",
			report: `"libYearsWithStatus":{"libYears":{"total":0.` + strings.Repeat("1", 20000) + `},"dependencyStatus":{"outdated":0,"total":1}}`},
		{name: "libYears manager below 1e-16383",
			report: `"libYearsWithStatus":{"libYears":{"total":1,"managers":{"npm":1e-20000}},"dependencyStatus":{"outdated":0,"total":1}}`},
		{name: "libYears manager with 20000 decimals",
			report: `"libYearsWithStatus":{"libYears":{"total":1,"managers":{"npm":1.` + strings.Repeat("0", 20000) + `}},"dependencyStatus":{"outdated":0,"total":1}}`},
		{name: "libYears extra number above 131072 digits",
			report: `"libYearsWithStatus":{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":1},"x":[1e131072]}`},
		{name: "problem number below 1e-16383",
			report: `"libYearsWithStatus":` + okLY + `,"problems":[{"level":40,"message":"m","x":1e-20000}]`,
			check:  keptProblems},
		{name: "problem number above 131072 digits",
			report: `"problems":[{"level":40,"msg":"m","x":1e131072}]`,
			check:  keptProblems},
		{name: "problem number with 20000 decimals",
			report: `"problems":[{"level":40,"msg":"m","x":0.` + strings.Repeat("0", 19999) + `1}]`,
			check:  keptProblems},
		{name: "more than 1000 problems",
			report: `"problems":[` + strings.Repeat(`{"level":40,"msg":"m"},`, 1000) + `{"level":40,"msg":"m"}]`,
			check:  keptProblems},
		{name: "NUL in a problem msg",
			report: `"libYearsWithStatus":` + okLY + `,"problems":[{"level":40,"msg":"a\u0000b"}]`,
			check: func(t *testing.T, e *renv, j logstoretest.Job) {
				if got := e.text(t, `SELECT problems::text || '|' || coalesce(libyears::text, 'NULL') FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != `[{"msg": "kept"}]|`+
					`{"libYears": {"total": 1}, "dependencyStatus": {"total": 1, "outdated": 0}}` {
					t.Errorf("repo_report %s", got)
				}
			}},
		{name: "duplicate key in a problem",
			report: `"problems":[{"level":40,"msg":"a","msg":"b"}]`,
			check: func(t *testing.T, e *renv, j logstoretest.Job) {
				if got := e.text(t, `SELECT problems::text FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != `[{"msg": "kept"}]` {
					t.Errorf("problems %s", got)
				}
			}},
		{name: "NUL in a report pull request title",
			report: `"branches":[{"branchName":"renovate/a","prNo":5,"prTitle":"t\u0000t","result":"done"},
                {"branchName":"renovate/b","prNo":6,"prTitle":"ok","result":"done"}]`,
			check: func(t *testing.T, e *renv, j logstoretest.Job) {
				if prs := e.prs(t, j.RepoID); len(prs) != 1 || prs[6].title != "ok" {
					t.Errorf("pull requests %+v", prs)
				}
			}},
		{name: "NUL in a cache pull request title",
			cache: `{"platform":{"github":{"pullRequestsCache":{"items":{
  "5":{"number":5,"title":"t\u0000","sourceBranch":"renovate/a","state":"open"},
  "6":{"number":6,"title":"ok","sourceBranch":"renovate/b","state":"open"}}}}}}`,
			check: func(t *testing.T, e *renv, j logstoretest.Job) {
				if prs := e.prs(t, j.RepoID); len(prs) != 1 || prs[6].title != "ok" {
					t.Errorf("pull requests %+v", prs)
				}
			}},
		{name: "NUL in a dashboard string",
			report: `"libYearsWithStatus":` + okLY + `,"packageFiles":{"npm":[{"packageFile":"package.json","deps":[{"depName":"a\u0000"}]}]},
    "branches":[{"branchName":"renovate/c","result":"done","prBlockedBy":"x\u0000",
                 "upgrades":[{"depName":"d\u0000","updateType":"major"}]}]`,
			check: func(t *testing.T, e *renv, j logstoretest.Job) {
				if got := e.text(t, `SELECT coalesce(rr.dashboard::text, 'NULL') || '|' || r.package_files::text
  FROM plumbline.repo_report rr JOIN plumbline.repo r ON r.id = rr.repo_id WHERE rr.repo_id = $1`, j.RepoID); got != "NULL|{package.json}" {
					t.Errorf("dashboard and package files %s", got)
				}
			}},
		{name: "NUL in an artifact error",
			report: `"libYearsWithStatus":` + okLY,
			log: `{"msg":"artifactErrors","branch":"renovate/a","artifactErrors":[{"fileName":"f\u0000","stderr":"a\u0000b"}]}
{"msg":"artifactErrors","branch":"renovate/\u0000","artifactErrors":[{"fileName":"g","stderr":"c"}]}`,
			check: func(t *testing.T, e *renv, j logstoretest.Job) {
				if got := e.text(t, `SELECT artifact_errors::text FROM plumbline.job_result WHERE job_id = $1`, j.ID); got != `{"renovate/a": [{"stderr": "a`+"�"+`b", "fileName": "f`+"�"+`"}]}` {
					t.Errorf("artifact_errors %s", got)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newReportEnv(t, reportConfig())
			j := e.ActiveJob(t, fixtureRepo)
			e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported) VALUES ($1, 1, $2, 0)`,
				j.ID, j.RepoID)
			e.Exec(t, `INSERT INTO plumbline.repo_report (repo_id, job_id, problems) VALUES ($1, $2, '[{"msg":"kept"}]')`,
				j.RepoID, uuid.New())
			report := `{"repositories":{"` + fixtureRepo + `":{"status":"activated"`
			if c.report != "" {
				report += "," + c.report
			}
			e.upload(t, j, logstore.KindReport, report+`}}}`)
			if c.log != "" {
				e.upload(t, j, logstore.KindDebugLog, c.log+"\n")
			}
			if c.cache != "" {
				e.storeCache(t, j.RepoID, 1, j.ID, generateCache(t, []byte(c.cache)))
			}
			if err := e.g.Run(context.Background(), j.ID); err != nil {
				t.Fatalf("the hostile value failed the task: %v", err)
			}
			if n := e.Int(t, `SELECT count(*) FROM plumbline.job_result WHERE job_id = $1 AND report_present`, j.ID); n != 1 {
				t.Errorf("job_result rows with the report: %d", n)
			}
			if !strings.Contains(e.logs.String(), "fails its check") {
				t.Errorf("no warning: %s", e.logs)
			}
			if c.check != nil {
				c.check(t, e, j)
				return
			}
			// The libYearsWithStatus cases: NULL, and the aggregate of the
			// organization reads no unchecked value.
			if got := e.text(t, `SELECT coalesce(libyears::text, 'NULL') FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != "NULL" {
				t.Errorf("libyears %s", got)
			}
			if got := e.text(t, `SELECT a.libyears::text FROM plumbline.org_aggregate a JOIN plumbline.repo r ON r.org_id = a.org_id
 WHERE r.id = $1`, j.RepoID); got != `{"libYears": {"total": 0, "managers": {}}, "dependencyStatus": {"total": 0, "outdated": 0}}` {
				t.Errorf("org_aggregate libyears %s", got)
			}
		})
	}
}

// TestNumericStorablePostgres checks that numericStorable (Spec 7.6
// "Ingest steps", ST-14: a value that the ingest stores as it is must be
// storable) gives the answer of PostgreSQL jsonb for each literal of
// numericCases, so that a number which passes the check never stops the
// transaction.
func TestNumericStorablePostgres(t *testing.T) {
	env := logstoretest.New(t)
	for _, c := range numericCases {
		_, err := env.Admin.Exec(context.Background(), `SELECT $1::text::jsonb`, c.lit)
		if pg := err == nil; pg != c.ok || numericStorable(json.Number(c.lit)) != pg {
			t.Errorf("%.40s: PostgreSQL accepts %v (%v), table %v, numericStorable %v", c.lit, pg, err, c.ok,
				numericStorable(json.Number(c.lit)))
		}
	}
}

// The statements of the repository cache upload of the job API
// (internal/jobapi/service.go putRepoCache, Spec 7.5): checkTenant locks the
// repo row FOR SHARE (cacheRepoLockSQL), the copy is written, then
// cacheStoredSQL sets job_result.repo_cache_stored on the row of the
// attempt. The copies keep the test free of the job API package.
const (
	testCacheRepoLockSQL = `SELECT org_id FROM plumbline.repo WHERE id = $1 FOR SHARE`
	testCacheStoredSQL   = `
INSERT INTO plumbline.job_result (job_id, attempt, repo_id, repo_cache_stored)
VALUES ($1, $2, $3, true)
ON CONFLICT (job_id, attempt) DO UPDATE SET repo_cache_stored = true`
)

// TestIngestCacheUploadLockOrder checks the lock order of Spec 7.6 "Ingest
// steps" (steps 4 to 9 in one transaction, with the gate of a late ingest)
// against the repository cache upload of Spec 7.5 (the copy and
// job_result.repo_cache_stored in one transaction): the ingest of the job
// starts while the upload transaction of the same attempt holds the repo
// row between checkTenant and cacheStoredSQL. Both take the repo row
// before the job_result row, so neither fails with deadlock_detected
// (40P01) and both commit.
func TestIngestCacheUploadLockOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	e := newReportEnv(t, reportConfig())
	j := e.fixtureJob(t)

	// The upload transaction, after checkTenant.
	txC, err := e.API.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = txC.Rollback(context.Background()) }()
	var org int64
	if err := txC.QueryRow(ctx, testCacheRepoLockSQL, j.RepoID).Scan(&org); err != nil {
		t.Fatal(err)
	}

	// The ingest of the job starts and waits for a lock of the upload.
	done := make(chan error, 1)
	go func() { done <- e.g.Run(ctx, j.ID) }()
	waiting := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if e.Int(t, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0 {
			waiting = true
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the ingest ended while the upload held the repo row: %v", err)
		default:
		}
	}
	if !waiting {
		t.Fatal("the ingest does not wait for the repo row of the upload")
	}

	// The upload goes on: cacheStoredSQL and the commit.
	if _, err := txC.Exec(ctx, testCacheStoredSQL, j.ID, j.Attempt, j.RepoID); err != nil {
		t.Fatalf("the upload failed (40P01 is a lock order cycle with the ingest): %v", err)
	}
	if err := txC.Commit(ctx); err != nil {
		t.Fatalf("the upload commit: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the ingest failed (40P01 is a lock order cycle with the upload): %v", err)
	}
	if !e.truth(t, `SELECT repo_cache_stored AND report_present FROM plumbline.job_result WHERE job_id = $1 AND attempt = $2`, j.ID, j.Attempt) {
		t.Error("the job_result row lacks the upload or step 4")
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); n != 1 {
		t.Error("the ingest wrote no repo_report")
	}
}
