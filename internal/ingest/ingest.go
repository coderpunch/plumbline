// Package ingest is the task ingest of plumbline-api (Spec 7.6, I-08): it
// reads the uploads of one job (report, debug log, stdout chunks, stats),
// validates them as untrusted data, and writes the scalar columns of
// job_result that the finalize step of the controller reads.
//
// Milestone M1 writes step 4 of Spec 7.6 (the job_result row) from the
// report and the debug log. Steps 5 to 9 (pull requests, the repository
// report, the LibYears aggregate, the package index and the events) and
// the decode of the repository cache payload are milestone M3; Reporter is
// their seam and runs in the same transaction as step 4.
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/store"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// ReportMaxBytes is the load limit of the report: the upload limit of
// Spec 7.5 (initial 16 MiB). Options.ReportMaxBytes sets the configured value.
const ReportMaxBytes = 16 << 20

// Input is the checked data of one attempt that the steps after step 4 use.
type Input struct {
	JobID    uuid.UUID
	Attempt  int
	RepoID   int64
	FullName string
	// Report is the entry repositories["<org>/<repo>"] of the report with
	// the members of Spec 7.6 "Inputs" (reportFields), or nil.
	Report Object
	// Facts of the debug log; DebugLog is false when only stdout chunks or
	// nothing was there.
	DebugLog bool
	// Cache is the decoded repository cache payload of the attempt (Spec
	// 7.6 "Inputs"), or nil.
	Cache *Cache
	// DryRun is job_attempt.dry_run: the pool of the claim had dryRun full.
	// The ingest of such an attempt skips step 5 of Spec 7.6 and the
	// vulnerable_at clear (Spec 7.6 "Ingest steps", Spec 3.2.14).
	DryRun bool
	// LogBranchPrefix is config.branchPrefix of the debug line "Repository
	// config" or "package.json>renovate config", if the log has one with a
	// string value (Spec 7.6 "Branch prefix", rule 1); else "".
	LogBranchPrefix string
}

// PackageIndexer writes step 8 of Spec 7.6, the package index (Spec 7.7
// "Index writes"), in the transaction of step 4. The ReportWriter calls it
// before step 7, with the gate of steps 5 to 7 passed and the report entry
// of the repository present; the writer checks the switches, the result
// and the pool itself (package pkgindex).
type PackageIndexer interface {
	Index(ctx context.Context, tx pgx.Tx, in pkgindex.IndexInput) error
}

// Reporter writes steps 5 to 9 of Spec 7.6 in the transaction of step 4.
// It is milestone M3 (reports, dashboards, LibYears, package index,
// events). Each step replaces the rows of the job or of the repository, so
// a rerun gives the same rows.
type Reporter interface {
	Report(ctx context.Context, tx pgx.Tx, in Input) error
}

// Options are the dependencies of the Ingester.
type Options struct {
	DB             logstore.DB // the pool of plumbline-api
	Logs           *logstore.Reader
	ReportMaxBytes int64        // limits.uploads.reportMaxBytes; 0 means ReportMaxBytes
	Reporter       Reporter     // nil in M1
	Metrics        *metrics.API // optional
	Log            *slog.Logger
	// ReportMemoryBytes is the memory of the decoded report entries that
	// the Ingester holds at one time (reserveReport); 0 gives the memory
	// limit of ReportBudgetEntries entries, and a value below the memory
	// limit of one entry gives that limit, so that an entry at its limit
	// always fits (Spec 7.6 step 2). The api role makes one Ingester for
	// its task workers, so the bound holds for the process.
	ReportMemoryBytes int64
	// DepotHosts is depot.http.hosts, the depot-http allowlist. Its hosts,
	// api.github.com and github.com are the host and registry_host label
	// values (Spec 10.4.1). The ingest reads it also while depot.http.enabled
	// is false (M1).
	DepotHosts []config.DepotHost
	// Datasources are the datasource names of the pinned CLI, the datasource
	// label values (Spec 10.4.1). A name that is not in the list counts as
	// other; with no list, every datasource counts as other.
	Datasources []string
	// Config is the loaded configuration of the steps 5 to 7 (the
	// repository rules, the limits of the report data); nil in M1.
	Config *config.Config
	// Links builds the pull request URLs of the platform (Design choice:
	// M3 Q-61); nil in M1.
	Links platform.LinkBuilder
	// Packages is the package index writer of step 8 (Spec 7.7); nil
	// writes no index rows.
	Packages PackageIndexer
	// Events is the writer of step 9 (Spec 7.9: pr.created and pr.merged
	// of the ingest); nil writes no event_outbox rows.
	Events *events.Outbox
}

// Ingester runs the task ingest.
type Ingester struct {
	o       Options
	hosts   *labelCap
	sources *labelCap

	reportMem *semaphore.Weighted // the report memory budget (reserveReport)
	// reportMemUsed and reportMemPeak are the reserved bytes now and at
	// most (for the tests).
	reportMemUsed, reportMemPeak atomic.Int64
}

// New returns the Ingester.
func New(o Options) *Ingester {
	if o.ReportMaxBytes <= 0 {
		o.ReportMaxBytes = ReportMaxBytes
	}
	if entry := entryMemoryLimit(o.ReportMaxBytes); o.ReportMemoryBytes <= 0 {
		o.ReportMemoryBytes = mulSat(entry, ReportBudgetEntries)
	} else {
		o.ReportMemoryBytes = max(o.ReportMemoryBytes, entry)
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	hosts := []string{"api.github.com", "github.com"}
	for _, h := range o.DepotHosts {
		hosts = append(hosts, h.Host)
	}
	return &Ingester{o: o, hosts: newLabelCap(maxLabelValues, hosts), sources: newLabelCap(maxLabelValues, o.Datasources),
		reportMem: semaphore.NewWeighted(o.ReportMemoryBytes)}
}

// Handle implements tasks.Handler for the action ingest (Spec 4.10.2).
func (g *Ingester) Handle(ctx context.Context, r tasks.Run) error {
	var p Payload
	if err := tasks.Decode(r.Task.Payload, &p); err != nil {
		return tasks.Permanent(err)
	}
	id, err := uuid.Parse(p.JobID)
	if err != nil {
		return tasks.Permanent(fmt.Errorf("ingest: payload jobId %q is not a UUID", p.JobID))
	}
	// Spec 4.10.3: the runner claims a task at most TaskMaxAttempts times
	// (the api runner keeps the initial value); Attempts counts this claim.
	final := r.Task != nil && r.Task.Attempts >= queue.TaskMaxAttempts
	return g.run(ctx, id, final)
}

// The attempts of the job that have uploads.
const attemptsSQL = `
SELECT u.attempt, u.repo_id, r.full_name
  FROM (SELECT attempt, repo_id FROM plumbline.job_result WHERE job_id = $1
        UNION
        SELECT attempt, repo_id FROM plumbline.job_artifact WHERE job_id = $1) u
  JOIN plumbline.repo r ON r.id = u.repo_id
 ORDER BY u.attempt`

// Run ingests each attempt of the job that has an upload. A rerun gives the
// same rows (Spec 7.6). It is not the last attempt of the task: an error of
// the log store goes up, so that the task retries.
func (g *Ingester) Run(ctx context.Context, jobID uuid.UUID) error {
	return g.run(ctx, jobID, false)
}

// run ingests each attempt of the job. An attempt that fails does not stop
// the others: the newest attempt writes steps 5 to 7 (Spec 7.6), and an
// older attempt whose log cannot be read must not block it. The errors of
// all attempts go up together, so the task retries. final is the last
// attempt of the task (see loadLog).
func (g *Ingester) run(ctx context.Context, jobID uuid.UUID, final bool) error {
	rows, err := g.o.DB.Query(ctx, attemptsSQL, jobID)
	if err != nil {
		return err
	}
	type att struct {
		n    int
		repo int64
		name string
	}
	var list []att
	for rows.Next() {
		var a att
		if err := rows.Scan(&a.n, &a.repo, &a.name); err != nil {
			rows.Close()
			return err
		}
		list = append(list, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, a := range list {
		if err := g.attempt(ctx, Input{JobID: jobID, Attempt: a.n, RepoID: a.repo, FullName: a.name}, final); err != nil {
			errs = append(errs, fmt.Errorf("ingest: job %s attempt %d: %w", jobID, a.n, err))
		}
	}
	return errors.Join(errs...)
}

// result is the job_result row of Spec 7.6 "Job result (I-08)"; nil is NULL.
type result struct {
	cliStatus      *string
	cliResult      *string
	durationMS     *int64
	reportPresent  bool
	httpRequests   []byte
	contentCreated *int64
	artifactErrors []byte
}

const resultSQL = `
INSERT INTO plumbline.job_result
       (job_id, attempt, repo_id, cli_status, cli_result, duration_ms, report_present,
        http_requests, content_created, artifact_errors)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
ON CONFLICT (job_id, attempt) DO UPDATE
   SET cli_status      = EXCLUDED.cli_status,
       cli_result      = EXCLUDED.cli_result,
       duration_ms     = EXCLUDED.duration_ms,
       report_present  = EXCLUDED.report_present,
       http_requests   = EXCLUDED.http_requests,
       content_created = EXCLUDED.content_created,
       artifact_errors = EXCLUDED.artifact_errors`

// repoLockSQL is the first statement of the transaction of step 4. It
// serializes the gate of the ingests of one repository (Spec 7.6 "Ingest
// steps": a late ingest does not replace the data of a newer job). Without
// it, metaSQL of the Reporter (READ COMMITTED) does not see the job_result
// row of a newer ingest that is not committed yet; the older ingest then
// waits for the row locks of the newer one in step 6 and overwrites its
// data after the commit. With it, the ingest that takes the lock second
// reads the gate after the other one committed: the newer job writes, the
// older one writes only step 4.
//
// Design choice: the row lock of the repository, FOR NO KEY UPDATE, as the
// update of step 6 takes it. The lock order of the transaction is the repo
// row, then the job_result row of the attempt (step 4), then the rows of
// steps 5, 6 and 8, then the advisory lock of the organization (step 7). The
// repository cache upload of the job API locks the repo row (FOR SHARE,
// checkTenant) before it sets job_result.repo_cache_stored (Spec 7.5), and
// the finalize locks the repo row before the aggregate of step 7, so no
// two of them wait for each other in a cycle. The lock does not block the
// FOR KEY SHARE lock of a foreign key check, for example the insert of a
// job of the repository.
const repoLockSQL = `SELECT 1 FROM plumbline.repo WHERE id = $1 FOR NO KEY UPDATE`

// The row of the attempt, locked for the transaction of step 4, and
// whether an earlier ingest of the attempt read its debug log: only such an
// ingest writes content_created (Spec 7.6 "Job result (I-08)"). The insert
// waits for a concurrent ingest that inserts the same row, so two ingest
// tasks of the job see each other.
const (
	resultRowSQL = `
INSERT INTO plumbline.job_result (job_id, attempt, repo_id) VALUES ($1, $2, $3)
ON CONFLICT (job_id, attempt) DO NOTHING`
	resultCountedSQL = `
SELECT content_created IS NOT NULL FROM plumbline.job_result
 WHERE job_id = $1 AND attempt = $2
   FOR UPDATE`
)

func (g *Ingester) attempt(ctx context.Context, in Input, final bool) error {
	log := g.o.Log.With("job_id", in.JobID.String(), "attempt", in.Attempt)

	// Steps 1 to 3: the report.
	report, release, err := g.loadReport(ctx, in, log)
	if err != nil {
		return err
	}
	defer release()
	in.Report = report

	// Step 1: the debug log, else the stdout chunks.
	facts, debugLog, err := g.loadLog(ctx, in, final, log)
	if err != nil {
		return err
	}
	in.DebugLog = debugLog
	in.LogBranchPrefix = facts.branchPrefix
	facts.warnings.write(log)

	// Step 1: the repository cache, and the dry-run flag of the claim.
	if in.Cache, err = g.loadCache(ctx, in, log); err != nil {
		return err
	}
	if in.DryRun, err = g.dryRun(ctx, in); err != nil {
		return err
	}

	res := g.check(in, facts, log)

	// Step 4 and the seam of steps 5 to 9, in one transaction.
	tx, err := g.o.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer store.Rollback(ctx, tx)
	if _, err := tx.Exec(ctx, repoLockSQL, in.RepoID); err != nil {
		return fmt.Errorf("locking the repository: %w", err)
	}
	if _, err := tx.Exec(ctx, resultRowSQL, in.JobID, in.Attempt, in.RepoID); err != nil {
		return err
	}
	var counted bool
	if err := tx.QueryRow(ctx, resultCountedSQL, in.JobID, in.Attempt).Scan(&counted); err != nil {
		return err
	}
	if counted && facts.storeErr != nil {
		// An earlier ingest read the debug log of the attempt and wrote its
		// facts: keep them rather than replace them with the facts of the
		// stdout chunks.
		return facts.storeErr
	}
	if _, err := tx.Exec(ctx, resultSQL, in.JobID, in.Attempt, in.RepoID, res.cliStatus, res.cliResult,
		res.durationMS, res.reportPresent, res.httpRequests, res.contentCreated, res.artifactErrors); err != nil {
		return err
	}
	if g.o.Reporter != nil {
		if err := g.o.Reporter.Report(ctx, tx, in); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if debugLog && !counted {
		g.count(facts)
	}
	return nil
}

// dryRunSQL reads job_attempt.dry_run of migration 0002 (Spec 3.2.14).
const dryRunSQL = `SELECT dry_run FROM plumbline.job_attempt WHERE job_id = $1 AND attempt = $2`

// dryRun returns job_attempt.dry_run of the attempt. RequiredSchemaAPI stays
// 1 (Spec 3.7.3), so on a database of schema 1 the column does not exist and
// no attempt is a dry run; an attempt without a row (the retention deleted
// it) is not a dry run either.
func (g *Ingester) dryRun(ctx context.Context, in Input) (bool, error) {
	st, err := store.ReadSchemaState(ctx, g.o.DB)
	if err != nil {
		return false, err
	}
	if st.Version < 2 {
		return false, nil
	}
	var dry bool
	err = g.o.DB.QueryRow(ctx, dryRunSQL, in.JobID, in.Attempt).Scan(&dry)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return dry, err
}

// loadReport decodes the report and returns the entry of the job
// repository (Spec 7.6 steps 1 to 3). A report that is absent or does not
// decode gives nil and a warning.
//
// The decode reads the report as a stream and keeps only the entry
// (decodeReport). Before the decode it reserves the memory limit of the
// entry, ReportMemoryFactor times the report limit, from the report memory
// budget of the Ingester; after it, the reservation shrinks to the memory
// that the entry uses. release ends the reservation when the ingest of the
// attempt no longer holds the entry.
//
// Design choice: a deferred release covers every way out of the decode
// that does not hand the reservation to the caller, also a panic in the
// decoder or in the log store client. tasks.safeHandle recovers the panic
// and the process keeps running, so a lost reservation would stay taken
// for good, and the budget would block each later ingest.
func (g *Ingester) loadReport(ctx context.Context, in Input, log *slog.Logger) (Object, func(), error) {
	res, err := g.reserveReport(ctx, entryMemoryLimit(g.o.ReportMaxBytes))
	if err != nil {
		return nil, nil, err
	}
	handedOff := false
	defer func() {
		if !handedOff {
			res.release()
		}
	}()
	entry, err := g.decodeReport(ctx, in, res, log)
	if err != nil || entry == nil {
		return nil, func() {}, err
	}
	handedOff = true
	return entry, res.release, nil
}

func (g *Ingester) decodeReport(ctx context.Context, in Input, res *reportReservation, log *slog.Logger) (Object, error) {
	body, err := g.o.Logs.OpenArtifact(ctx, in.JobID, in.Attempt, logstore.KindReport)
	if errors.Is(err, logstore.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer body.Close()
	d, err := decodeReport(body, g.o.ReportMaxBytes, res.n, in.FullName)
	var readErr *reportReadError
	switch {
	case errors.As(err, &readErr):
		return nil, readErr.err
	case errors.Is(err, errReportTooLarge):
		log.Warn("ingest: the report is above the limit; not used")
		return nil, nil
	case errors.Is(err, errMemoryLimit):
		log.Warn("ingest: the report entry is above its memory limit; not used", "limit_bytes", res.n)
		return nil, nil
	case err != nil:
		log.Warn("ingest: the report does not decode; not used", "error", err.Error())
		return nil, nil
	}
	res.shrink(d.memory)
	if !d.repositories {
		log.Warn("ingest: the report has no object repositories")
		return nil, nil
	}
	if d.others > 0 {
		// Step 3: only the entry of the job repository counts. A hostile
		// report has millions of others, so they give one line (ADR-040).
		log.Warn("ingest: the report has entries of other repositories; ignored", "count", d.others)
	}
	if d.entry == nil {
		log.Warn("ingest: the report has no entry of the job repository")
	}
	return d.entry, nil
}

// reserveReport reserves n bytes of the report memory budget; a reservation
// above the budget is cut to the budget. New makes the budget at least the
// memory limit of one entry, so the cut never lowers that limit. It waits
// while the budget is used, until ctx ends.
//
// Design choice: the reservation is the limit of the entry, taken in one
// step before the decode, so two waiting ingests never hold parts of the
// budget each (as reserveMemory of the job API).
func (g *Ingester) reserveReport(ctx context.Context, n int64) (*reportReservation, error) {
	n = min(max(n, 1), g.o.ReportMemoryBytes)
	if err := g.reportMem.Acquire(ctx, n); err != nil {
		return nil, err
	}
	r := &reportReservation{g: g}
	r.add(n)
	return r, nil
}

// reportReservation is a part of the report memory budget. One goroutine
// uses it.
type reportReservation struct {
	g *Ingester
	n int64
}

func (r *reportReservation) add(n int64) {
	r.n += n
	used := r.g.reportMemUsed.Add(n)
	for {
		peak := r.g.reportMemPeak.Load()
		if used <= peak || r.g.reportMemPeak.CompareAndSwap(peak, used) {
			return
		}
	}
}

// shrink returns the part of the reservation above n bytes to the budget.
func (r *reportReservation) shrink(n int64) {
	if n = max(n, 1); n < r.n {
		over := r.n - n
		r.add(-over)
		r.g.reportMem.Release(over)
	}
}

// release ends the reservation; a second call does nothing.
func (r *reportReservation) release() {
	if n := r.n; n > 0 {
		r.add(-n)
		r.g.reportMem.Release(n)
	}
}

// loadLog scans the debug log of the attempt, else its stdout chunks for the
// line Repository finished only (Spec 7.6 "Inputs").
//
// A debug log that its store cannot serve (an s3 outage, a refused
// GetObject, a read error after the start) fails the attempt, so that the
// task tries again after the back-off of Spec 4.10.3. On the last attempt
// of the task (final) it counts as an absent debug log: the stdout chunks
// serve the log (Spec 10.1.2, row "The s3 log store is down"), so that step
// 4 and steps 5 to 7 are still written.
//
// Design choice: the fallback only on the last attempt keeps the debug log
// facts (content_created, the HTTP statistics) for a short outage, and does
// not lose the report data of the job for a long one.
func (g *Ingester) loadLog(ctx context.Context, in Input, final bool, log *slog.Logger) (*logFacts, bool, error) {
	f, err := g.scanDebugLog(ctx, in)
	var storeErr error
	switch {
	case err == nil:
		return f, true, nil
	case errors.Is(err, logstore.ErrNotFound):
	case !final || ctx.Err() != nil:
		return nil, false, err
	default:
		var se *logstore.S3Error
		if errors.As(err, &se) {
			// Spec 3.5.2: the code and the status only, never the message.
			log.Warn("ingest: the debug log store cannot serve the log on the last attempt; the stdout chunks serve it",
				"s3_code", se.Code, "http_status", se.Status, "network", se.Network)
		} else {
			log.Warn("ingest: the debug log store cannot serve the log on the last attempt; the stdout chunks serve it",
				"error", err.Error())
		}
		storeErr = err
	}
	f, err = g.scanChunks(ctx, in)
	if f != nil {
		f.storeErr = storeErr
	}
	return f, false, err
}

// scanChunks scans the stdout chunks of the attempt for the line Repository
// finished only; no chunks give empty facts.
func (g *Ingester) scanChunks(ctx context.Context, in Input) (*logFacts, error) {
	ok, err := logstore.HasChunks(ctx, g.o.DB, in.JobID, in.Attempt)
	if err != nil {
		return nil, err
	}
	if !ok {
		return newLogFacts(), nil
	}
	chunks, err := logstore.OpenChunks(ctx, g.o.DB, in.JobID, in.Attempt)
	if err != nil {
		return nil, err
	}
	defer chunks.Close()
	return scanLog(chunks, true)
}

// scanDebugLog scans the debug log of the attempt. It returns
// logstore.ErrNotFound when the attempt has none.
func (g *Ingester) scanDebugLog(ctx context.Context, in Input) (*logFacts, error) {
	body, err := g.o.Logs.OpenArtifact(ctx, in.JobID, in.Attempt, logstore.KindDebugLog)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return scanLog(body, false)
}

// cliStatuses are the values of cli_status (renovate/lib/workers/repository/result.ts:L20-L43).
var cliStatuses = map[string]bool{"disabled": true, "onboarded": true, "activated": true, "onboarding": true, "unknown": true}

// cliResultRe is the pattern of cli_result (Spec 3.2).
var cliResultRe = regexp.MustCompile(`^[a-z][a-z-]{0,39}$`)

// check applies the checks of the table "Job result (I-08)": a value that
// fails its check becomes NULL, with a warning in the log.
func (g *Ingester) check(in Input, f *logFacts, log *slog.Logger) result {
	var res result
	res.reportPresent = in.Report != nil

	var status any
	if f.finished != nil && f.finished.status != nil {
		status = f.finished.status
	} else if in.Report != nil {
		status, _ = in.Report.Get("status")
	}
	if s, ok := status.(string); ok && cliStatuses[s] {
		res.cliStatus = &s
	} else if status != nil {
		log.Warn("ingest: the CLI status fails its check; stored as NULL")
	}

	if f.finished != nil {
		if s, ok := f.finished.result.(string); ok && cliResultRe.MatchString(s) {
			res.cliResult = &s
		} else {
			log.Warn("ingest: the result of Repository finished fails its check; stored as NULL")
		}
		if f.finished.durationMs != nil {
			if d, ok := intIn(f.finished.durationMs, 0, MaxDurationMS); ok {
				res.durationMS = &d
			} else {
				log.Warn("ingest: durationMs fails its check; stored as NULL")
			}
		}
	}

	hosts := make(map[string]int64, len(f.httpRequests))
	for _, h := range f.httpRequests {
		hosts[h.host] = h.count
	}
	res.httpRequests, _ = json.Marshal(hosts)

	if in.DebugLog {
		n := f.contentCreated
		res.contentCreated = &n
	}
	if len(f.errorBranches) > 0 {
		m := make(map[string][]artifactError, len(f.errorBranches))
		for _, b := range f.errorBranches {
			items := f.artifactErrors[b]
			if items == nil {
				items = []artifactError{}
			}
			m[b] = items
		}
		res.artifactErrors, _ = json.Marshal(m)
	}
	return res
}

// count updates the counters of the CLI statistics (Spec 7.6, Spec 6.10).
// They have no repository label.
//
// Design choice: the counters count the debug log of each attempt once.
// Run ingests every attempt of the job, and Spec 7.5 starts a new ingest
// task for each later upload, so attempt counts only at the first commit
// that writes content_created of the attempt (the first ingest with the
// debug log; stdout chunks have no statistics). A process that stops
// between that commit and count leaves the attempt uncounted: the counters
// are for the depot measurement, not for billing.
func (g *Ingester) count(f *logFacts) {
	m := g.o.Metrics
	if m == nil {
		return
	}
	for _, h := range f.httpRequests {
		m.JobUpstreamRequests.WithLabelValues(g.hosts.label(h.host)).Add(float64(h.count))
	}
	for _, h := range f.revalidated {
		m.JobHTTPRevalidated.WithLabelValues(g.hosts.label(h.host)).Add(float64(h.count))
	}
	for _, d := range f.datasource {
		m.JobDatasourceCache.WithLabelValues(g.sources.label(d.datasource), g.hosts.label(d.registryHost), d.action).
			Add(float64(d.count))
	}
}

// maxLabelValues is the bound of distinct host values of each process
// (Spec 6.10: 100, initial); the others count as other. It is a backstop
// behind the allowlist of Spec 10.4.1.
const maxLabelValues = 100

// labelOther is the label value of a host or datasource outside the
// allowlist or the cap (Spec 10.4.1, Spec 6.10).
const labelOther = "other"

// labelCap gives the label value of a host or a datasource: the value
// itself only when the allowlist has it (Spec 10.4.1: "a job cannot add
// label values"), and at most n distinct values (Spec 6.10).
type labelCap struct {
	mu      sync.Mutex
	n       int
	allowed map[string]bool
	seen    map[string]bool
}

func newLabelCap(n int, allowed []string) *labelCap {
	c := &labelCap{n: n, allowed: map[string]bool{}, seen: map[string]bool{}}
	for _, v := range allowed {
		c.allowed[strings.ToLower(v)] = true
	}
	return c
}

func (c *labelCap) label(v string) string {
	if !c.allowed[v] {
		return labelOther
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen[v] {
		return v
	}
	if len(c.seen) >= c.n {
		return labelOther
	}
	c.seen[v] = true
	return v
}
