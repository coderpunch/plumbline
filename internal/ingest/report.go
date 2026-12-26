package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/ingest/dashboard"
	"github.com/coderpunch/plumbline/internal/ingest/pullreq"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/report/aggregate"
)

// ReportWriter implements Reporter: steps 5 to 9 of Spec 7.6 in the
// transaction of step 4. Step 5 writes the pull_request rows, step 6 the
// repo columns of the report and the repo_report row, step 7 the aggregate
// of the organization. Step 8 is the package index writer (PackageIndexer,
// Options.Packages) and step 9 the event writer (Options.Events, Spec
// 7.9); without them the ingest writes no package index rows and no
// event_outbox rows.
type ReportWriter struct {
	jobs     *jobconfig.Builder // the pool value of the branch prefix; nil without a configuration
	links    platform.LinkBuilder
	log      *slog.Logger
	packages PackageIndexer
	events   *events.Outbox
}

// NewReporter returns the Reporter of steps 5 to 9 with the configuration
// (Options.Config: the pools, the tenants and the repository rules of the
// branch prefix rule 3), the link builder (Options.Links), the index
// writer of step 8 (Options.Packages) and the event writer of step 9
// (Options.Events) of o. The api role passes it as Options.Reporter.
func NewReporter(o Options) (*ReportWriter, error) {
	w := &ReportWriter{links: o.Links, log: o.Log, packages: o.Packages, events: o.Events}
	if w.log == nil {
		w.log = slog.Default()
	}
	if o.Config != nil {
		b, err := jobconfig.New(o.Config, nil)
		if err != nil {
			return nil, err
		}
		w.jobs = b
	}
	return w, nil
}

// metaSQL reads, in the transaction of step 4, the facts of the attempt
// that steps 5 to 7 need: the pool of the claim, the organization and its
// tenant, the reason of the job (job, else job_history after the
// finalize), the job_result columns of step 4 and of the stats upload, and
// the gate of Spec 7.6 "Ingest steps" (design decision, ADR-037): only the
// newest attempt of the job writes steps 5 to 7, and only if no attempt of
// another job of the repository with a later claimed_at has a job_result
// row with report_present.
//
// Design choice: the gate finds the jobs of the repository in job (the
// partial indexes job_one_pending and job_one_active) and job_history
// (job_history_repo), then their attempts by the primary key of
// job_attempt, so it reads no attempt of another repository (job_attempt
// has no index on repo_id). The finalize, the cancel and the purges move a
// job from job to job_history in one statement (Spec 3.3.7, Spec 3.3.9), so
// each attempt has its job in one of the two tables; the retention deletes
// a job_history row only after the history TTL, long after any later
// attempt of the repository.
const metaSQL = `
SELECT a.pool, o.id, o.tenant_id,
       coalesce((SELECT j.reason FROM plumbline.job j WHERE j.id = a.job_id),
                (SELECT h.reason FROM plumbline.job_history h WHERE h.id = a.job_id), ''),
       res.exit_code_reported, res.cli_status, res.cli_result,
       a.attempt = (SELECT max(x.attempt) FROM plumbline.job_attempt x WHERE x.job_id = a.job_id)
       AND NOT EXISTS (SELECT 1
                         FROM (SELECT j.id FROM plumbline.job j WHERE j.repo_id = a.repo_id AND j.state = 'pending'
                               UNION ALL
                               SELECT j.id FROM plumbline.job j WHERE j.repo_id = a.repo_id AND j.state <> 'pending'
                               UNION ALL
                               SELECT h.id FROM plumbline.job_history h WHERE h.repo_id = a.repo_id) ids
                         JOIN plumbline.job_attempt b ON b.job_id = ids.id
                         JOIN plumbline.job_result br ON br.job_id = b.job_id AND br.attempt = b.attempt
                        WHERE ids.id <> a.job_id AND b.repo_id = a.repo_id
                          AND b.claimed_at > a.claimed_at AND br.report_present),
       a.claimed_at
  FROM plumbline.job_attempt a
  JOIN plumbline.repo r ON r.id = a.repo_id
  JOIN plumbline.org o ON o.id = r.org_id
  LEFT JOIN plumbline.job_result res ON res.job_id = a.job_id AND res.attempt = a.attempt
 WHERE a.job_id = $1 AND a.attempt = $2`

type meta struct {
	pool, tenant, reason string
	orgID                int64
	exitCode             *int64
	cliStatus, cliResult *string
	writes               bool
	claimedAt            time.Time // job_attempt.claimed_at: the vulnerable_at clear (Spec 7.6)
}

// Report implements Reporter.
func (w *ReportWriter) Report(ctx context.Context, tx pgx.Tx, in Input) error {
	log := w.log.With("job_id", in.JobID.String(), "attempt", in.Attempt)
	// The ingest took this lock as the first statement of the transaction
	// (repoLockSQL in attempt); Report takes it again so that the gate
	// holds for any caller. A second lock of a row that the transaction
	// holds does not wait.
	if _, err := tx.Exec(ctx, repoLockSQL, in.RepoID); err != nil {
		return fmt.Errorf("locking the repository: %w", err)
	}
	var m meta
	err := tx.QueryRow(ctx, metaSQL, in.JobID, in.Attempt).Scan(&m.pool, &m.orgID, &m.tenant, &m.reason,
		&m.exitCode, &m.cliStatus, &m.cliResult, &m.writes, &m.claimedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		log.Warn("ingest: the attempt has no job_attempt row; only step 4 is written")
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the attempt: %w", err)
	}
	if !m.writes {
		log.Info("ingest: a newer attempt or a newer job of the repository has a report; only step 4 is written")
		return nil
	}
	// Design choice: an attempt without the report entry of its
	// repository writes no steps 5 to 7, so that it keeps the data of the
	// last report.
	if in.Report == nil {
		return nil
	}
	warn := func(msg string) { log.Warn("ingest: " + msg) }
	// The list elements that the ingest converts (MaxReportItems):
	// branches first, for step 5, then packageFiles.
	items := newItemCap()
	brs, allBranches := branches(listOf(in.Report, "branches", warn), items, warn)

	// Step 5 (skipped for a dry run, Spec 7.6). It collects the pull
	// request events of step 9.
	var prEvents []prEvent
	if !in.DryRun {
		if prEvents, err = w.pullRequests(ctx, tx, in, brs, allBranches, warn); err != nil {
			return fmt.Errorf("step 5: %w", err)
		}
	}
	// Step 6.
	if err := w.repository(ctx, tx, in, m, brs, items, warn); err != nil {
		return fmt.Errorf("step 6: %w", err)
	}
	// Step 7.
	if err := aggregate.RecomputeOrg(ctx, tx, m.orgID); err != nil {
		return fmt.Errorf("step 7: %w", err)
	}
	// Step 8 (Spec 7.7 "Index writes").
	if w.packages != nil {
		idx := indexInput(in, m, indexBaseBranch(in.Cache, in.Report), brs, warn)
		if err := w.packages.Index(ctx, tx, idx); err != nil {
			return fmt.Errorf("step 8: %w", err)
		}
	}
	// Step 9 (Spec 7.9 "Writers of the outbox": pr.created and pr.merged
	// of the ingest, with the jobId of the job).
	for _, e := range prEvents {
		if err := w.events.WriteForRepo(ctx, tx, e.typ, in.RepoID, &in.JobID, e.data); err != nil {
			return fmt.Errorf("step 9: %w", err)
		}
	}
	return nil
}

// prEvent is one typed event of step 9 that step 5 collected.
type prEvent struct {
	typ  string
	data any
}

// indexInput builds the input of the index writer (step 8) from the facts
// of the attempt (meta), the base branch of the index (indexBaseBranch, ""
// without one), the checked report branches and the report packageFiles.
func indexInput(in Input, m meta, base string, brs []branch, warn warnf) pkgindex.IndexInput {
	idx := pkgindex.IndexInput{
		RepoID:     in.RepoID,
		JobID:      in.JobID,
		Attempt:    in.Attempt,
		Pool:       m.pool,
		ExitCode:   m.exitCode,
		CLIResult:  m.cliResult,
		DryRun:     in.DryRun,
		BaseBranch: base,
		Branches:   make(map[string]pkgindex.BranchState, len(brs)),
		Now:        time.Now().UTC(),
	}
	// A branch name that is absent or fails its check is "" (branches);
	// the first branch of a name wins.
	for _, b := range brs {
		if b.name == "" {
			continue
		}
		if _, dup := idx.Branches[b.name]; dup {
			continue
		}
		st := pkgindex.BranchState{Result: b.result}
		if b.prNo > 0 {
			n := b.prNo
			st.PRNumber = &n
		}
		idx.Branches[b.name] = st
	}
	// The writer maps the decoded report entry, which the ingest holds
	// under its budget, without a copy of it (Spec 10.2.3, ADR-037).
	if v, ok := in.Report.Get("packageFiles"); ok && v != nil {
		if obj, isObj := v.(Object); isObj {
			idx.PackageFiles = make([]pkgindex.ManagerFiles, 0, len(obj))
			for _, mf := range obj {
				idx.PackageFiles = append(idx.PackageFiles, pkgindex.ManagerFiles{Manager: mf.Key, Files: mf.Value})
			}
		} else {
			warn("packageFiles of the report is not a JSON object; the package index is not written")
		}
	}
	return idx
}

var _ pkgindex.Object = Object(nil)

// listOf returns the member key of o as a list; another type is a warning
// and gives nil.
func listOf(o Object, key string, warn warnf) []any {
	v, ok := o.Get(key)
	if !ok || v == nil {
		return nil
	}
	list, isList := v.([]any)
	if !isList {
		warn(key + " of the report is not a list; not used")
	}
	return list
}

func (w *ReportWriter) link(fullName string, n int64) string {
	if w.links == nil {
		return ""
	}
	return w.links.PullRequestLink(fullName, int(n))
}

// pullRequests is step 5 (Spec 7.6 "Pull requests"): the bot pull requests
// of the repository cache, the report branches with a pull request, and the
// ignored flag of the closed rows whose branch has the result
// already-existed in this report. When the cap of the list elements left
// out branches (allBranches false), the ignored flags stay: the names of
// the other branches are not known (Spec 7.6 "Ingest steps").
//
// It returns the events of step 9 (Spec 7.9): pr.created for the first
// insert of a row, pr.merged when the state of a row changed to merged,
// with mergedAt = updated_in_db of the row (Spec 7.9 row layout). Without
// an event writer it collects none.
func (w *ReportWriter) pullRequests(ctx context.Context, tx pgx.Tx, in Input, brs []branch, allBranches bool,
	warn warnf) ([]prEvent, error) {
	var evs []prEvent
	add := func(typ string, data any) {
		if w.events.Enabled() {
			evs = append(evs, prEvent{typ, data})
		}
	}
	for _, p := range cachePullRequests(in.Cache, warn) {
		link := w.link(in.FullName, p.number)
		c, err := pullreq.Upsert(ctx, tx, pullreq.Row{RepoID: in.RepoID, Number: p.number, Title: p.title,
			Branch: p.branch, State: p.state, CreatedAt: p.created, Link: link, UpdatedAt: p.updated})
		if err != nil {
			return nil, err
		}
		if c.Inserted {
			add(events.TypePRCreated, events.PRCreated{PRNumber: int(p.number), PRTitle: p.title, BranchName: p.branch, Link: link})
		}
		if c.MergedNow {
			add(events.TypePRMerged, events.PRMerged{PRNumber: int(p.number), BranchName: p.branch, Link: link,
				MergedAt: events.Timestamp(c.UpdatedInDB)})
		}
	}
	byNumber := slices.Clone(brs)
	slices.SortStableFunc(byNumber, func(a, b branch) int { return int(a.prNo - b.prNo) })
	var existed []string
	for _, b := range byNumber {
		if b.result == "already-existed" && b.name != "" {
			existed = append(existed, b.name)
		}
		if b.prNo == 0 {
			continue
		}
		if b.name == "" || b.title == "" {
			warn("a report branch with a pull request has no valid name or title; no row inserted")
			continue
		}
		link := w.link(in.FullName, b.prNo)
		inserted, err := pullreq.InsertOpen(ctx, tx, in.RepoID, b.prNo, b.title, b.name, link)
		if err != nil {
			return nil, err
		}
		if inserted {
			add(events.TypePRCreated, events.PRCreated{PRNumber: int(b.prNo), PRTitle: b.title, BranchName: b.name, Link: link})
		}
	}
	if !allBranches {
		warn(fmt.Sprintf("the report has more than %d branches; the other branches are ignored, "+
			"the ignored flags of the pull requests stay", MaxReportItems))
		return evs, nil
	}
	return evs, pullreq.SetIgnored(ctx, tx, in.RepoID, existed)
}

// The stored values of the repository that a failed check keeps (Spec 7.6
// "Ingest steps").
const storedSQL = `
SELECT r.default_branch, r.effective_base_branches, r.effective_branch_prefix, r.config_file_name,
       r.dashboard_issue, r.package_files, rr.problems, rr.automerge_branches
  FROM plumbline.repo r
  LEFT JOIN plumbline.repo_report rr ON rr.repo_id = r.id
 WHERE r.id = $1`

// repoSQL writes the repo columns of Spec 7.6 "Repository report". It
// writes only when a value changes (IS DISTINCT FROM), so a rerun changes
// no row.
const repoSQL = `
UPDATE plumbline.repo
   SET default_branch = $2::text, effective_base_branches = $3::text[], effective_branch_prefix = $4::text,
       config_file_name = $5::text, dashboard_issue = $6::integer, package_files = $7::text[],
       vulnerable_at = CASE WHEN $8::boolean AND vulnerable_at <= $9::timestamptz THEN NULL ELSE vulnerable_at END,
       updated_at = now()
 WHERE id = $1
   AND (default_branch, effective_base_branches, effective_branch_prefix, config_file_name, dashboard_issue,
        package_files, vulnerable_at)
       IS DISTINCT FROM
       ($2::text, $3::text[], $4::text, $5::text, $6::integer, $7::text[],
        CASE WHEN $8::boolean AND vulnerable_at <= $9::timestamptz THEN NULL ELSE vulnerable_at END)`

// reportSQL writes the repo_report row of Spec 7.6 "Repository report"; an
// update writes only when a value changes.
const reportSQL = `
INSERT INTO plumbline.repo_report AS rr
       (repo_id, job_id, status, result, problems, dashboard, libyears, pr_summary, automerge_branches)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (repo_id) DO UPDATE
   SET job_id = EXCLUDED.job_id, status = EXCLUDED.status, result = EXCLUDED.result,
       problems = EXCLUDED.problems, dashboard = EXCLUDED.dashboard, libyears = EXCLUDED.libyears,
       pr_summary = EXCLUDED.pr_summary, automerge_branches = EXCLUDED.automerge_branches, updated_at = now()
 WHERE (rr.job_id, rr.status, rr.result, rr.problems, rr.dashboard, rr.libyears, rr.pr_summary, rr.automerge_branches)
       IS DISTINCT FROM
       (EXCLUDED.job_id, EXCLUDED.status, EXCLUDED.result, EXCLUDED.problems, EXCLUDED.dashboard,
        EXCLUDED.libyears, EXCLUDED.pr_summary, EXCLUDED.automerge_branches)`

type stored struct {
	defaultBranch, prefix, configFile *string
	baseBranches, packageFiles        []string
	dashboardIssue                    *int64
	problems                          []byte
	automerge                         []string
}

// repository is step 6: the repo columns of the report and the repo_report
// row (Spec 7.6 "Repository report"), with the value checks of Spec 7.6. A
// value that fails its check keeps the stored value of the repository, or
// becomes NULL (a nullable repo_report column), with a warning; it never
// stops the transaction. The base branch of the report of this step is the
// input of the dashboard only; step 8 reads the base branch of the index
// (indexBaseBranch, Spec 7.7 "Index writes").
func (w *ReportWriter) repository(ctx context.Context, tx pgx.Tx, in Input, m meta, brs []branch, items *itemCap,
	warn warnf) error {
	var s stored
	if err := tx.QueryRow(ctx, storedSQL, in.RepoID).Scan(&s.defaultBranch, &s.baseBranches, &s.prefix, &s.configFile,
		&s.dashboardIssue, &s.packageFiles, &s.problems, &s.automerge); err != nil {
		return fmt.Errorf("reading the repository: %w", err)
	}
	rep := in.Report

	// repo.default_branch: the report defaultBranch.
	defaultBranch := s.defaultBranch
	if v, ok := rep.Get("defaultBranch"); ok && v != nil {
		if b, isStr := v.(string); isStr && pullreq.ValidBranch(b) {
			defaultBranch = &b
		} else {
			warn("defaultBranch fails its check; the stored value stays")
		}
	}

	// repo.effective_base_branches and the base branch of the report, the
	// input of the dashboard (step 8 reads indexBaseBranch).
	baseBranches, base := s.baseBranches, ""
	if keys, first, ok := scanBranches(in.Cache); ok {
		valid := len(keys) <= MaxBaseBranches
		for _, k := range keys {
			valid = valid && pullreq.ValidBranch(k)
		}
		if valid {
			baseBranches, base = keys, first
		} else {
			warn("the base branches of the repository cache fail their check; the stored value stays")
		}
	} else if v, ok := rep.String("defaultBranch"); ok && pullreq.ValidBranch(v) {
		baseBranches, base = []string{v}, v
	}

	// repo.effective_branch_prefix (Spec 7.6 "Branch prefix").
	var prefix *string
	switch {
	case validBranchPrefix(in.LogBranchPrefix):
		v := in.LogBranchPrefix
		prefix = &v
	case s.prefix != nil && validBranchPrefix(*s.prefix):
		prefix = s.prefix
	case w.jobs != nil:
		if v, ok := w.jobs.BranchPrefix(m.pool, m.tenant, in.FullName); ok && validBranchPrefix(v) {
			prefix = &v
		}
	}

	// repo.config_file_name: the report, else the repository cache; neither
	// gives NULL.
	var configFile *string
	cfgSource, ok := rep.Get("configFileName")
	if !ok && in.Cache != nil {
		cfgSource, ok = in.Cache.ConfigFileName, in.Cache.HasConfigFileName
	}
	if ok && cfgSource != nil {
		if v, isStr := cfgSource.(string); isStr && validPath(v) {
			configFile = &v
		} else {
			warn("configFileName fails its check; the stored value stays")
			configFile = s.configFile
		}
	}

	// repo.dashboard_issue: null or absent gives NULL.
	var issue *int64
	if v, ok := rep.Get("dependencyDashboardIssue"); ok && v != nil {
		if n, valid := number(v, 1, pullreq.MaxNumber); valid {
			issue = &n
		} else {
			warn("dependencyDashboardIssue fails its check; the stored value stays")
			issue = s.dashboardIssue
		}
	}

	// repo.package_files and the deps of the dashboard. Without a base
	// branch the dashboard has no deps (dashboard.Build), so the ingest
	// reads only the names, and the deps do not count against the cap of
	// the list elements (MaxReportItems).
	pkgNames := s.packageFiles
	var managerFiles []dashboard.ManagerFiles
	if v, ok := rep.Get("packageFiles"); ok {
		depItems := items
		if base == "" {
			depItems = nil
		}
		mf, names, valid := packageFiles(v, depItems)
		managerFiles = mf
		if valid {
			pkgNames = names
		} else {
			warn("packageFiles fails its check; the stored package files stay")
		}
	}

	// repo.vulnerable_at (Spec 4.11.7): cleared after a remediate job that
	// passed; never by a dry run (Spec 7.6). repoSQL clears it only when
	// the mark is not after the claim of the attempt, so a match during
	// the run keeps it for step 8 of Spec 4.11.3.
	clearVulnerable := !in.DryRun && m.reason == "remediate" && m.exitCode != nil && *m.exitCode == 0 &&
		m.cliResult != nil && (*m.cliResult == "done" || *m.cliResult == "automerged")

	if _, err := tx.Exec(ctx, repoSQL, in.RepoID, defaultBranch, baseBranches, prefix, configFile, issue,
		pkgNames, clearVulnerable, m.claimedAt); err != nil {
		return fmt.Errorf("writing the repository: %w", err)
	}

	// repo_report.problems.
	problemsJSON := s.problems
	if problemsJSON == nil {
		problemsJSON = []byte("[]")
	}
	var problemList []any
	if v, ok := rep.Get("problems"); !ok || v == nil {
		problemsJSON = []byte("[]")
	} else if list, isList := v.([]any); !isList || len(list) > MaxProblems {
		warn("problems fails its check; the stored problems stay")
	} else {
		// The limit of the JSON text comes before storable: it bounds the
		// memory of the key check (storable).
		b, fits, err := MarshalLimit(list, MaxStoredJSONBytes)
		switch {
		case err != nil:
			return err
		case !fits:
			// Design choice: the limit of the JSON text is a check of the
			// stored value only. The notes of the dashboard read the
			// problems with the limits of the dashboard (MaxReportItems,
			// the 4 MiB of MarshalLimit).
			problemList = list
			warn("problems is above 4 MiB as JSON and fails its check; the stored problems stay")
		case !storable(list):
			warn("problems fails its check; the stored problems stay")
		default:
			problemList, problemsJSON = list, b
		}
	}

	// repo_report.dashboard: NULL when the conversion ignored list
	// elements (MaxReportItems), or when the JSON text is above
	// MaxDashboardBytes (MarshalLimit stops there).
	var dashboardJSON []byte
	probs := problems(problemList, items)
	if items.cut {
		warn(fmt.Sprintf("the report has more than %d list elements for the dashboard and the pull requests; "+
			"the rest is ignored, the dashboard is stored as NULL", MaxReportItems))
	} else {
		d, dw := dashboard.Build(dashboard.Input{Problems: probs, Branches: dashboardBranches(brs),
			PackageFiles: managerFiles, BaseBranch: base, Limit: MaxDashboardBytes})
		for _, x := range dw {
			warn(x)
		}
		b, fits, err := dashboard.MarshalLimit(d, MaxDashboardBytes)
		if err != nil {
			return err
		}
		dashboardJSON = b
		if !fits {
			warn("the dashboard is above 4 MiB as JSON; stored as NULL")
		}
	}
	switch {
	case dashboardJSON == nil:
	case escapesNUL(dashboardJSON):
		// Design choice: PostgreSQL refuses U+0000 in jsonb (ST-14); a
		// report string with U+0000 in the dashboard fails the check of the
		// dashboard, as the size limit does.
		warn("a string of the dashboard holds U+0000 and fails its check; stored as NULL")
		dashboardJSON = nil
	}

	// repo_report.libyears: the CLI value without change, if it passes its
	// check (with at most MaxStoredJSONBytes as JSON); else NULL.
	var libyearsJSON []byte
	if v, ok := rep.Get("libYearsWithStatus"); ok && v != nil {
		// The limit of the JSON text comes before the check: it bounds the
		// memory of the key check (storable).
		b, fits, err := MarshalLimit(v, MaxStoredJSONBytes)
		switch {
		case err != nil:
			return err
		case !fits:
			warn("libYearsWithStatus is above 4 MiB as JSON and fails its check; stored as NULL")
		case !checkLibYears(v):
			warn("libYearsWithStatus fails its check; stored as NULL")
		default:
			libyearsJSON = b
		}
	}

	// repo_report.pr_summary: PostRunPullRequestSummary of the rows.
	sum, err := pullreq.ReadSummary(ctx, tx, in.RepoID)
	if err != nil {
		return err
	}
	sumJSON, _ := json.Marshal(sum)

	// repo_report.automerge_branches.
	automerge := s.automerge
	if names, ok := automergeBranches(in.Cache); ok {
		automerge = names
	} else if in.Cache != nil {
		warn("the automerge branches of the repository cache fail their check; the stored list stays")
	}
	if automerge == nil {
		automerge = []string{}
	}

	if _, err := tx.Exec(ctx, reportSQL, in.RepoID, in.JobID, m.cliStatus, m.cliResult, problemsJSON,
		dashboardJSON, libyearsJSON, sumJSON, automerge); err != nil {
		return fmt.Errorf("writing repo_report: %w", err)
	}
	return nil
}

func dashboardBranches(brs []branch) []dashboard.Branch {
	out := make([]dashboard.Branch, len(brs))
	for i, b := range brs {
		out[i] = b.d
	}
	return out
}
