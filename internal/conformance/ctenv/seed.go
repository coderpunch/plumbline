package ctenv

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/declared"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/report/aggregate"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// Seed holds the objects of Spec 7.11 step 2 that the cases name.
type Seed struct {
	Finished     uuid.UUID // a finished job of FinishedRepo with a stored debug log and stdout chunks
	FinishedRepo string
	Expired      uuid.UUID // a finished job whose log the retention deleted (coderpunch/expired)
	Running      uuid.UUID // an active job of coderpunch/running with a stored debug log and stdout chunks
	Pending      uuid.UUID // a pending job of coderpunch/pending
	// Reported is the repository with a report, a dashboard, LibYears, pull
	// requests in each state and more than one job (Spec 7.6).
	Reported     string
	ReportedJobs []uuid.UUID // its finished jobs, newest first
	// Matrix is a repository with a pending job: each enqueue answers 200.
	Matrix string
	// OrgNoSnapshot is an installed organization without a rate-limit
	// snapshot (the 204 of getOrgRateLimitSnapshot).
	OrgNoSnapshot string
	// PackageRepos are the enabled repositories of enabled organizations
	// with a usage of PackageDatasource/PackageName (Spec 7.7; M5 plan
	// M5API-06); the first has two base branches.
	PackageRepos []string
	// PackageFanoutTask is the ID of the seeded external package-fanout
	// task of coderpunch (Spec 4.10.4, Spec 7.7).
	PackageFanoutTask string
}

// The package of the package index seed (Spec 7.7).
const (
	PackageDatasource = "npm"
	PackageName       = "lodash"
)

// PagePlus is more than one page of 100 (Spec 7.3.2, OA:L332-L337, L351).
const PagePlus = 104

// The report data of the repository Reported. The JSON values pass the OA
// schemas LibYearsWithStatus and RenovateDashboard.
const (
	ReportedLibYears  = `{"libYears":{"total":2.5,"managers":{"npm":2.0,"dockerfile":0.5}},"dependencyStatus":{"outdated":3,"total":10}}`
	ReportedDashboard = `{"deps":{"npm":{"package.json":[{"packageFile":"package.json","deps":[{"datasource":"npm",` +
		`"depName":"lodash","packageName":"lodash","currentValue":"4.17.20","updates":[{"newValue":"4.17.21",` +
		`"newVersion":"4.17.21","updateType":"patch"}]}]}]}},"updates":{"open":[{"branchName":"renovate/lodash-4.x",` +
		`"prTitle":"Update dependency lodash to v4.17.21","prNo":12,"upgrades":[{"depName":"lodash","currentValue":"4.17.20",` +
		`"updates":[{"newValue":"4.17.21","updateType":"patch"}]}]}],"awaitingSchedule":[{"branchName":"renovate/react-19.x",` +
		`"prTitle":"Update react to v19","prNo":null}]}}`
	RateLimitSnapshot = `{"resources":{"core":{"limit":5000,"used":1200,"remaining":3800,"reset":1796000000},` +
		`"graphql":{"limit":5000,"used":10,"remaining":4990,"reset":1796000000}},` +
		`"rate":{"limit":5000,"used":1200,"remaining":3800,"reset":1796000000}}`
)

// seed writes the data set of Spec 7.11 step 2: organizations in every
// state and repositories with every status; jobs in every state, more than
// one page of them; finished jobs with each termination, a log that exists
// and a log that expired; more than one page of tasks; the scheduler state;
// queues that are locked, assigned and declared (the declared objects
// through the reconcile of Spec 9.6); reports, LibYears, dashboards and
// pull requests, and the organization aggregates of Spec 7.6; rate-limit
// snapshots; pool rows; more than one page of audit rows; the package
// index rows of Spec 7.7 and an external package-fanout task (M5, seedPackages).
func (e *Env) seed(t *testing.T, cfg *config.Config) {
	t.Helper()
	statuses := []string{"new", "activated", "disabled", "onboarded", "onboarding", "unknown", "failed",
		"resource-limit", "timeout", "kernel-out-of-memory"}
	for _, st := range statuses {
		_, id := e.Repo(t, "coderpunch/status-"+st)
		e.Exec(t, `UPDATE plumbline.repo SET status = $2, installed_at = now() - interval '20 days' WHERE id = $1`, id, st)
	}
	e.Exec(t, `UPDATE plumbline.org SET installed_at = now() - interval '30 days', repository_selection = 'all'
 WHERE name = 'coderpunch'`)
	suspOrg, _ := e.Repo(t, "susp/repo")
	e.Exec(t, `UPDATE plumbline.org SET suspended = true, repository_selection = 'selected', installed_at = now() - interval '9 days'
 WHERE id = $1`, suspOrg)
	goneOrg, goneRepo := e.Repo(t, "gone/repo")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, goneRepo)
	e.Exec(t, `UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, goneOrg)
	disOrg, _ := e.Repo(t, "disabled-org/repo")
	e.Exec(t, `UPDATE plumbline.org SET enabled = false WHERE id = $1`, disOrg)
	_, disRepo := e.Repo(t, "coderpunch/archived")
	e.Exec(t, `UPDATE plumbline.repo SET enabled = false, disabled_reason = 'archived', archived = true WHERE id = $1`, disRepo)
	_, pubRepo := e.Repo(t, "coderpunch/public")
	e.Exec(t, `UPDATE plumbline.repo SET private = false WHERE id = $1`, pubRepo)
	for _, r := range []string{"coderpunch/enq-strict", "coderpunch/enq-ee", "coderpunch/pub-strict", "coderpunch/pub-ee",
		RepoDeclared, "coderpunch/assign-strict", "coderpunch/assign-ee", OrgDeclared + "/repo"} {
		e.Repo(t, r)
	}
	e.Seed.OrgNoSnapshot = "nosnap"
	e.Repo(t, e.Seed.OrgNoSnapshot+"/repo")
	e.Exec(t, `UPDATE plumbline.org SET installed_at = now() - interval '3 days' WHERE name = $1`, e.Seed.OrgNoSnapshot)

	// Active jobs in each state that is not pending (Spec 3.3.6).
	run := e.ActiveJob(t, "coderpunch/running")
	e.Exec(t, `UPDATE plumbline.job SET last_alive = now() WHERE id = $1`, run.ID)
	e.Upload(t, run, "running job line\n")
	e.Chunk(t, run, 0, `{"level":30,"msg":"Repository started"}`, "a line that is not JSON", `{"level":20,"msg":"debug"}`)
	e.Seed.Running = run.ID
	for _, st := range []string{"claimed", "starting", "finishing"} {
		j := e.ActiveJob(t, "coderpunch/state-"+st)
		e.Exec(t, `UPDATE plumbline.job SET state = $2, started_at = CASE WHEN $2 = 'finishing' THEN started_at END
 WHERE id = $1`, j.ID, st)
	}
	_, pendRepo := e.Repo(t, "coderpunch/pending")
	e.Seed.Pending = uuid.New()
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority, requested_by) VALUES ($1, $2, 'api-request', 50, 'server-secret')`,
		e.Seed.Pending, pendRepo)
	e.Seed.Matrix = "coderpunch/matrix"
	_, matrixRepo := e.Repo(t, e.Seed.Matrix)
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority) VALUES ($1, $2, 'api-request', 50)`, uuid.New(), matrixRepo)

	// Pending jobs: more than one page, with each reason of the EE enum.
	reasons := []string{"automerge", "manual-pr-merge", "rebase-request", "dependency-dashboard", "onboarding-update",
		"main-commit", "renovate-config-commit", "pr-update", "manual-pr-close", "closed-pr-rename", "hourly",
		"schedule-all", "schedule-capped", "schedule-cold", "schedule-hot", "installed", "unsuspend",
		"repositories-added", "repositories-added-sync", "remediate", "api-request", "web-ui", "package-api-request"}
	for i := range PagePlus {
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
		e.Upload(t, j, `{"msg":"Repository finished","result":"done"}`+"\n")
		if term == "success" {
			e.Chunk(t, j, 0, `{"level":30,"msg":"Repository started"}`)
			e.Chunk(t, j, 1, `{"level":30,"msg":"Repository finished","result":"done"}`)
		}
		e.Finish(t, j, time.Duration(len(terms)-i)*time.Minute)
		e.finishedAs(t, j, term)
		if i == len(terms)-1 {
			e.Exec(t, `UPDATE plumbline.job_history SET error_name = 'purged', error_message = 'purged by the API' WHERE id = $1`, j.ID)
			e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, artifact_errors)
VALUES ($1, 1, $2, '{"renovate/lodash-4.x":[{"fileName":"package-lock.json","stderr":"npm ERR!"}]}')
ON CONFLICT (job_id, attempt) DO UPDATE SET artifact_errors = EXCLUDED.artifact_errors`, j.ID, j.RepoID)
		}
		if term == "success" {
			e.Seed.Finished, e.Seed.FinishedRepo = j.ID, j.FullName
		}
	}
	old := e.ActiveJob(t, "coderpunch/expired")
	e.Upload(t, old, "old line\n")
	e.Finish(t, old, 40*24*time.Hour)
	e.Exec(t, `UPDATE plumbline.job_artifact SET state = 'deleted' WHERE job_id = $1`, old.ID)
	e.Seed.Expired = old.ID

	// The reported repository: three finished jobs, a pending job, the
	// report row, pull requests in each state (Spec 7.6).
	e.Seed.Reported = "coderpunch/reported"
	repOrg, repID := e.Repo(t, e.Seed.Reported)
	for i := range 3 {
		j := e.jobOf(t, repOrg, repID, e.Seed.Reported, time.Duration(3-i)*time.Hour)
		e.Upload(t, j, `{"msg":"Repository finished","result":"done"}`+"\n")
		e.Finish(t, j, time.Duration(3-i)*time.Hour)
		e.finishedAs(t, j, "success")
		e.Seed.ReportedJobs = append([]uuid.UUID{j.ID}, e.Seed.ReportedJobs...)
	}
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority) VALUES ($1, $2, 'schedule-hot', 20)`, uuid.New(), repID)
	e.Exec(t, `UPDATE plumbline.repo SET status = 'onboarded', last_job_id = $2, last_completed_at = now() - interval '1 hour',
  installed_at = now() - interval '20 days', default_branch = 'main' WHERE id = $1`, repID, e.Seed.ReportedJobs[0])
	e.Exec(t, `INSERT INTO plumbline.repo_report (repo_id, job_id, status, result, dashboard, libyears, updated_at)
VALUES ($1, $2, 'onboarded', 'done', $3::jsonb, $4::jsonb, now() - interval '1 hour')`,
		repID, e.Seed.ReportedJobs[0], ReportedDashboard, ReportedLibYears)
	for i, st := range []string{"open", "open", "merged", "closed", "merged"} {
		e.Exec(t, `INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, ignored, pr_created_at, link)
VALUES ($1, $2::int, 'Update dependency x' || $2::int, 'renovate/x-' || $2::int, $3, $4, now() - interval '2 days',
        'https://github.com/coderpunch/reported/pull/' || $2::int)`, repID, 10+i, st, i == 3)
	}
	_, suspRepo := e.Repo(t, "susp/reported")
	e.Exec(t, `INSERT INTO plumbline.repo_report (repo_id, job_id, result, libyears)
VALUES ($1, gen_random_uuid(), 'done', '{"libYears":{"total":1.25,"managers":{"npm":1.25}},"dependencyStatus":{"outdated":1,"total":4}}')`,
		suspRepo)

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
SELECT 'api', 'internal', 'log-expire', 'cron', 10, now() - make_interval(secs => g) FROM generate_series(1, $1::int) g`, PagePlus)
	e.Exec(t, `INSERT INTO plumbline.task (executor, type, action, reason, priority, state, claimed_by, lease_until)
VALUES ('api', 'internal', 'ingest', 'job-end', 90, 'running', 'api-0', now() + interval '1 minute')`)

	// The scheduler state (Spec 4.4) and the webhook time (Spec 7.3.8).
	e.Exec(t, `INSERT INTO plumbline.scheduler_state (name, cron, last_scheduling) VALUES
  ('schedule-hot', '5 * * * *', now() - interval '5 minutes'), ('schedule-all', 'off', NULL),
  ('schedule-cold', 'always', now()), ('app-sync', '0 */4 * * *', NULL)`)
	e.Exec(t, `UPDATE plumbline.platform SET last_valid_webhook_at = now() - interval '1 minute'`)

	// Queues (Spec 4.8): the declared queues and assignments through the
	// reconcile of Spec 9.6, then the API-managed queues.
	e.reconcile(t, cfg)
	e.Exec(t, `INSERT INTO plumbline.worker_queue (name, description, locked) VALUES
  ($1, 'Locked by an operator', true), ($2, 'Assigned', false), ($3, '', false)`, QueueLocked, QueueAssigned, QueueOpen)
	e.Exec(t, `INSERT INTO plumbline.queue_assignment (scope, target, queue_name) VALUES ('repo', 'coderpunch/status-new', $1)`,
		QueueAssigned)

	// Rate-limit snapshots (Spec 4.9): coderpunch and susp; nosnap has none.
	for _, org := range []string{"coderpunch", "susp", "bulk"} {
		e.Exec(t, `INSERT INTO plumbline.rate_limit_snapshot (org_id, installation_id, snapshot, updated_at)
SELECT id, installation_id, $2::jsonb, now() - interval '2 minutes' FROM plumbline.org WHERE name = $1`, org, RateLimitSnapshot)
	}

	// Pools (Spec 7.4 "Pools"): a pool_state row and a passed check for
	// default; a failed check without a pool_state row for exec; nothing for
	// spare. An active job of default.
	e.Exec(t, `INSERT INTO plumbline.pool_state (pool, config_checksum, image, renovate_version, image_state)
VALUES ($1, 'c0ffee01', $2, '45.3.2', 'usable')`, PoolDefault, Image)
	e.Exec(t, `INSERT INTO plumbline.pool_check (pool, config_checksum, state, attempts, exit_code, message, started_at, finished_at)
VALUES ($1, 'c0ffee01', 'passed', 1, 0, NULL, now() - interval '1 hour', now() - interval '59 minutes'),
       ($2, 'deadbeef', 'failed', 1, 1, 'invalid configuration option: x', now() - interval '1 hour', now() - interval '59 minutes')`,
		PoolDefault, PoolExec)

	// Audit rows: more than one page, each result (Spec 8.3); a larger
	// row ID is a newer row, as with the inserts of the server.
	e.Exec(t, `INSERT INTO plumbline.audit_log (at, actor, actor_kind, action, target, result, details)
SELECT now() - make_interval(secs => $1::int + 1 - g), CASE WHEN g % 2 = 0 THEN 'server-secret' ELSE 'api-key:0123456789abcdef' END,
       CASE WHEN g % 2 = 0 THEN 'server-secret' ELSE 'api-key' END,
       CASE g % 3 WHEN 0 THEN 'job.enqueue' WHEN 1 THEN 'queue.create' ELSE 'sync.request' END,
       CASE g % 3 WHEN 0 THEN 'repo:coderpunch/status-new' WHEN 1 THEN 'queue:q-' || g ELSE NULL END,
       CASE WHEN g % 10 = 0 THEN 'denied' WHEN g % 10 = 1 THEN 'failed' ELSE 'ok' END,
       CASE WHEN g % 10 = 1 THEN '{"code":"internal"}'::jsonb ELSE '{}'::jsonb END
  FROM generate_series(1, $1::int) g`, PagePlus)

	e.seedPackages(t)

	// The organization aggregates with the query of Spec 7.6.
	ids, err := aggregate.OrgIDs(context.Background(), e.Admin)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := aggregate.RecomputeOrg(context.Background(), e.Admin, id); err != nil {
			t.Fatal(err)
		}
	}
}

// seedPackages writes the package index rows of Spec 7.7 (Spec 3.2
// package_usage, package_update_target; M5 plan M5API-06): lodash in two
// coderpunch repositories, one of them with two base branches; usages with
// the registry __unknown__ and with a registry URL; a deprecated, an
// abandoned and a replacement usage;
// update targets with and without a pull request number; one lodash usage
// each in a disabled repository, a repository of a disabled organization
// and a removed repository, which the queries leave out. Then one external
// package-fanout task of coderpunch (Spec 4.10.4: payload repoIds and
// requestedBy, repositories empty).
func (e *Env) seedPackages(t *testing.T) {
	t.Helper()
	usage := func(repo, base, file, manager, name, datasource, registry string, extra string) int64 {
		t.Helper()
		var id int64
		if err := e.Admin.QueryRow(context.Background(), `INSERT INTO plumbline.package_usage
       (repo_id, job_id, base_branch, package_file, manager, dep_type, dep_name, package_name, datasource, registry_url,
        current_value, locked_version, source_url, indexed_at)
SELECT r.id, gen_random_uuid(), $2, $3, $4, 'dependencies', $5, $5, $6, $7, '^4.17.20', '4.17.20',
       'https://github.com/lodash/lodash', now() - interval '1 hour'
  FROM plumbline.repo r WHERE r.full_name = $1
RETURNING id`, repo, base, file, manager, name, datasource, registry).Scan(&id); err != nil {
			t.Fatalf("package usage %s %s: %v", repo, name, err)
		}
		if extra != "" {
			e.Exec(t, `UPDATE plumbline.package_usage SET `+extra+` WHERE id = $1`, id)
		}
		return id
	}
	target := func(usageID int64, ordinal int, updateType, branch, state string, pr *int) {
		t.Helper()
		e.Exec(t, `INSERT INTO plumbline.package_update_target
       (usage_id, ordinal, update_type, to_version, to_value, branch_name, pr_number, branch_state, indexed_at)
VALUES ($1, $2, $3, '4.17.21', '^4.17.21', $4, $5, $6, now() - interval '1 hour')`, usageID, ordinal, updateType, branch, pr, state)
	}
	pr := 12
	first, second := e.Seed.Reported, "coderpunch/status-activated"
	e.Seed.PackageRepos = []string{first, second}
	const unknown = "__unknown__"
	main := usage(first, "main", "package.json", "npm", PackageName, PackageDatasource, unknown, "")
	target(main, 0, "patch", "renovate/lodash-4.x", "pr-edited", &pr)
	target(main, 1, "major", "renovate/major-lodash", "pending", nil)
	usage(first, "develop", "package.json", "npm", PackageName, PackageDatasource, unknown, "")
	usage(second, "main", "web/package.json", "npm", PackageName, PackageDatasource, "https://registry.npmjs.org", "")
	usage(first, "main", "package.json", "npm", "request", PackageDatasource, unknown,
		"deprecated = true, deprecation_message = 'request has been deprecated'")
	usage(second, "main", "web/package.json", "npm", "left-pad", PackageDatasource, unknown, "abandoned = true")
	usage(first, "main", "package.json", "npm", "node-sass", PackageDatasource, unknown, "replacement_name = 'sass'")
	usage(second, "main", "Dockerfile", "dockerfile", "nginx", "docker", unknown, "")
	// Left out by the filter of the queries (Spec 7.7 "Filter semantics").
	for _, repo := range []string{"coderpunch/archived", "disabled-org/repo", "gone/repo"} {
		usage(repo, "main", "package.json", "npm", PackageName, PackageDatasource, unknown, "")
	}

	orgID := e.Int(t, `SELECT id FROM plumbline.org WHERE name = 'coderpunch'`)
	var repoIDs []int64
	for _, r := range e.Seed.PackageRepos {
		repoIDs = append(repoIDs, e.Int(t, `SELECT id FROM plumbline.repo WHERE full_name = $1`, r))
	}
	payload, err := json.Marshal(tasks.PackageFanoutPayload{RepoIDs: repoIDs, RequestedBy: "server-secret"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Admin.QueryRow(context.Background(), `INSERT INTO plumbline.task
       (executor, type, action, reason, priority, org_id, payload, dedup_key)
VALUES ('api', 'external', 'package-fanout', 'api-request', 40, $1, $2::jsonb, $3)
RETURNING id`, orgID, string(payload), tasks.PackageFanoutKey("ct-seed-request")).Scan(&e.Seed.PackageFanoutTask); err != nil {
		t.Fatal(err)
	}
}

// finishedAs sets the termination and the outcome of a finished job.
func (e *Env) finishedAs(t *testing.T, j logstoretest.Job, term string) {
	t.Helper()
	e.Exec(t, `UPDATE plumbline.job_history SET termination = $2,
  outcome = CASE WHEN $2 = 'worker-failure' THEN 'infra-failure' ELSE $2 END,
  queue_at_dequeue = 'main', started_at = completed_at - interval '1 minute', last_alive = completed_at,
  duration_ms = 60000
 WHERE id = $1`, j.ID, term)
}

// jobOf inserts an active job of an existing repository as
// logstoretest.ActiveJob does: state running, attempt 1, its job_attempt row
// and a job_token row; claimed age before now.
func (e *Env) jobOf(t *testing.T, orgID, repoID int64, fullName string, age time.Duration) logstoretest.Job {
	t.Helper()
	j := logstoretest.Job{ID: uuid.New(), OrgID: orgID, RepoID: repoID, FullName: fullName, Attempt: 1,
		ClaimedAt: time.Now().Add(-age - time.Minute).UTC().Truncate(time.Second)}
	j.LogKey = fullName + "/" + j.ClaimedAt.Format("20060102_150405") + "_" + j.ID.String() + ".log"
	e.Exec(t, `INSERT INTO plumbline.job (id, repo_id, reason, priority, state, claimed_at, claimed_epoch,
       pool, queue_at_dequeue, attempts, log_key, size_class, started_at, added_at)
VALUES ($1, $2, 'schedule-hot', 20, 'running', $3, 1, 'default', 'main', 1, $4, 'm', $3, $3)`, j.ID, repoID, j.ClaimedAt, j.LogKey)
	e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 1, $2, $3, 1, 'default', 'main', $4)`, j.ID, repoID, j.ClaimedAt, j.LogKey)
	j.Token, j.TokenHash = e.AddToken(t, j, time.Hour)
	return j
}

// reconcile runs the reconcile of Spec 9.6 as the controller leader.
func (e *Env) reconcile(t *testing.T, cfg *config.Config) {
	t.Helper()
	ctx := context.Background()
	h, err := leader.NewHolder("ct-controller-0")
	if err != nil {
		t.Fatal(err)
	}
	tk, err := leader.NewStore(e.Controller).Take(ctx, leader.LeaseController, h, time.Minute)
	if err != nil || tk == nil {
		t.Fatalf("take of the controller lease: %v, %v", tk, err)
	}
	if _, err := declared.Reconcile(ctx, leader.PoolFencer{Pool: e.Controller}, tk.Fence, cfg, discard()); err != nil {
		t.Fatal(err)
	}
}

// Upload stores a debug log of the attempt of j (Spec 3.5).
func (e *Env) Upload(t *testing.T, j logstoretest.Job, body string) {
	t.Helper()
	if _, err := e.Arts.Put(context.Background(), e.API, logstore.PutRequest{JobID: j.ID, Attempt: j.Attempt,
		RepoID: j.RepoID, Kind: logstore.KindDebugLog, LogKey: j.LogKey, Body: strings.NewReader(body), Max: 1 << 20}); err != nil {
		t.Fatal(err)
	}
}

// Chunk stores the lines as the stdout chunk seq of the attempt of j, as
// plumbline_controller (Spec 5.11.1): the source of the live log stream
// (Spec 7.4).
func (e *Env) Chunk(t *testing.T, j logstoretest.Job, seq int, lines ...string) {
	t.Helper()
	w, err := logstore.NewChunkWriter(logstore.ChunkWriterConfig{JobID: j.ID, Attempt: j.Attempt, NextSeq: seq})
	if err != nil {
		t.Fatal(err)
	}
	at := j.ClaimedAt.Add(time.Duration(seq) * time.Second)
	for _, l := range lines {
		w.WriteLine(at, []byte(l))
	}
	c, _ := w.Flush()
	for _, r := range c.Rows {
		if _, err := e.Controller.Exec(context.Background(), `INSERT INTO plumbline.job_log_chunk
       (job_id, attempt, seq, data, raw_bytes, line_count, first_time, last_time)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, c.JobID, c.Attempt, r.Seq, r.Data, r.RawBytes, r.LineCount, r.FirstTime, r.LastTime); err != nil {
			t.Fatal(err)
		}
	}
}

// NewQueue inserts an API-managed queue that is not locked and returns its
// name, for a case that deletes or changes it.
func (e *Env) NewQueue(t *testing.T, prefix string) string {
	t.Helper()
	name := prefix + "-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	e.Exec(t, `INSERT INTO plumbline.worker_queue (name, locked) VALUES ($1, false)`, name)
	return name
}
