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
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/metrics"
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
	// Report is the entry repositories["<org>/<repo>"] of the report, or nil.
	Report Object
	// Facts of the debug log; DebugLog is false when only stdout chunks or
	// nothing was there.
	DebugLog bool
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
	// DepotHosts is depot.http.hosts, the depot-http allowlist. Its hosts,
	// api.github.com and github.com are the host and registry_host label
	// values (Spec 10.4.1). The ingest reads it also while depot.http.enabled
	// is false (M1).
	DepotHosts []config.DepotHost
	// Datasources are the datasource names of the pinned CLI, the datasource
	// label values (Spec 10.4.1). A name that is not in the list counts as
	// other; with no list, every datasource counts as other.
	Datasources []string
}

// Ingester runs the task ingest.
type Ingester struct {
	o       Options
	hosts   *labelCap
	sources *labelCap
}

// New returns the Ingester.
func New(o Options) *Ingester {
	if o.ReportMaxBytes <= 0 {
		o.ReportMaxBytes = ReportMaxBytes
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	hosts := []string{"api.github.com", "github.com"}
	for _, h := range o.DepotHosts {
		hosts = append(hosts, h.Host)
	}
	return &Ingester{o: o, hosts: newLabelCap(maxLabelValues, hosts), sources: newLabelCap(maxLabelValues, o.Datasources)}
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
	return g.Run(ctx, id)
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
// same rows (Spec 7.6).
func (g *Ingester) Run(ctx context.Context, jobID uuid.UUID) error {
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
	for _, a := range list {
		if err := g.attempt(ctx, Input{JobID: jobID, Attempt: a.n, RepoID: a.repo, FullName: a.name}); err != nil {
			return fmt.Errorf("ingest: job %s attempt %d: %w", jobID, a.n, err)
		}
	}
	return nil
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

func (g *Ingester) attempt(ctx context.Context, in Input) error {
	log := g.o.Log.With("job_id", in.JobID.String(), "attempt", in.Attempt)

	// Steps 1 to 3: the report.
	report, err := g.loadReport(ctx, in, log)
	if err != nil {
		return err
	}
	in.Report = report

	// Step 1: the debug log, else the stdout chunks.
	facts, debugLog, err := g.loadLog(ctx, in)
	if err != nil {
		return err
	}
	in.DebugLog = debugLog
	for _, w := range facts.warnings {
		log.Warn("ingest: " + w)
	}

	res := g.check(in, facts, log)

	// Step 4 and the seam of steps 5 to 9, in one transaction.
	tx, err := g.o.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, resultRowSQL, in.JobID, in.Attempt, in.RepoID); err != nil {
		return err
	}
	var counted bool
	if err := tx.QueryRow(ctx, resultCountedSQL, in.JobID, in.Attempt).Scan(&counted); err != nil {
		return err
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

// loadReport decodes the report and returns the entry of the job
// repository (Spec 7.6 steps 1 to 3). A report that is absent or does not
// decode gives nil and a warning.
func (g *Ingester) loadReport(ctx context.Context, in Input, log *slog.Logger) (Object, error) {
	body, err := g.o.Logs.OpenArtifact(ctx, in.JobID, in.Attempt, logstore.KindReport)
	if errors.Is(err, logstore.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, g.o.ReportMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > g.o.ReportMaxBytes {
		log.Warn("ingest: the report is above the limit; not used")
		return nil, nil
	}
	v, err := Decode(data)
	if err != nil {
		log.Warn("ingest: the report does not decode; not used", "error", err.Error())
		return nil, nil
	}
	root, _ := v.(Object)
	repos, ok := root.Object("repositories")
	if !ok {
		log.Warn("ingest: the report has no object repositories")
		return nil, nil
	}
	var entry Object
	for _, m := range repos {
		obj, isObj := m.Value.(Object)
		switch {
		case entry == nil && isObj && strings.EqualFold(m.Key, in.FullName):
			entry = obj
		default:
			// Step 3: only the entry of the job repository counts.
			log.Warn("ingest: the report has an entry of another repository; ignored")
		}
	}
	if entry == nil {
		log.Warn("ingest: the report has no entry of the job repository")
	}
	return entry, nil
}

// loadLog scans the debug log of the attempt, else its stdout chunks for the
// line Repository finished only (Spec 7.6 "Inputs").
func (g *Ingester) loadLog(ctx context.Context, in Input) (*logFacts, bool, error) {
	body, err := g.o.Logs.OpenArtifact(ctx, in.JobID, in.Attempt, logstore.KindDebugLog)
	switch {
	case err == nil:
		defer body.Close()
		f, err := scanLog(body, false)
		return f, true, err
	case !errors.Is(err, logstore.ErrNotFound):
		return nil, false, err
	}
	ok, err := logstore.HasChunks(ctx, g.o.DB, in.JobID, in.Attempt)
	if err != nil {
		return nil, false, err
	}
	if !ok {
		return &logFacts{artifactErrors: map[string][]artifactError{}}, false, nil
	}
	chunks, err := logstore.OpenChunks(ctx, g.o.DB, in.JobID, in.Attempt)
	if err != nil {
		return nil, false, err
	}
	defer chunks.Close()
	f, err := scanLog(chunks, true)
	return f, false, err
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
