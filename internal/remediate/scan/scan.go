// Package scan is the task remediate-scan of plumbline-api (Spec 4.11.3,
// EE-214, EE-217): it reads the OSV export of each ecosystem that the
// package index uses through the mirror path of depot-http, matches the
// new advisories against the index of the enabled repositories, and
// enqueues each matched repository with reason remediate (85). It enqueues
// again each marked repository whose mark no remediate job covers (the
// re-drive of step 8).
package scan

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/remediate"
	"github.com/coderpunch/plumbline/internal/remediate/osv"
	"github.com/coderpunch/plumbline/internal/store"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// Release constants of the scan (Spec 4.11.3; design decision, ADR-039).
const (
	// Lookback is subtracted from the watermark of an ecosystem: the scan
	// reads each advisory whose modified time is after watermark - Lookback.
	Lookback = 24 * time.Hour
	// SeenRetention: the scan deletes the rows of remediate_advisory_seen
	// whose seen_at is older than the lookback plus 1 day (Spec 3.6.2).
	SeenRetention = Lookback + 24*time.Hour
	// ResumeWarnAfter: a resume after more than 7 days writes one warning
	// with the ecosystem and the length of the window (Spec 4.11.3).
	ResumeWarnAfter = 7 * 24 * time.Hour
	// LockTimeout is the lock_timeout of each enqueue transaction (as a
	// fenced transaction, Spec 3.4.3: 2 s). A repository row that another
	// transaction holds (an ingest) gives 55P03; the scan retries it.
	LockTimeout = 2 * time.Second
	// LockAttempts is the number of tries of one enqueue transaction on
	// 55P03; LockBackoff is the first wait between them (it doubles).
	// Design choice: about 13 s in all; beyond, the ecosystem fails and the
	// task retries (Spec 4.10.3), without a watermark write.
	LockAttempts = 5
	LockBackoff  = 200 * time.Millisecond
	// StateWriteTimeout bounds the transaction of the last enqueue, which
	// also writes the seen set of the window (Spec 4.11.3 step 7). Design
	// choice: a catch-up window can hold many advisories, so it gets more
	// than queue.WriteTimeout, which bounds the other enqueue transactions.
	StateWriteTimeout = time.Minute
	// MatchBatch is the number of name keys of one index query (Spec
	// 4.11.3: "for example 1000 names for each query"; M5 Q-73).
	MatchBatch = 1000
	// MinSchema is the schema version of migration 0003 (Spec 3.2.15).
	MinSchema = 3
	// RequestedBy is job.requested_by of the remediate entries (Spec
	// 4.11.3 "Fields of the enqueue").
	RequestedBy = "system:remediate-scan"
	// MaxTriggerRefBytes is the cut of trigger_ref, the first matching
	// advisory ID. Design choice: job.trigger_ref is text without a CHECK;
	// the cut is the limit of remediate_advisory_seen.advisory_id (256
	// bytes), which every ID that the scan handles already meets.
	MaxTriggerRefBytes = osv.MaxIDBytes
	// ExportHost is the host of the OSV export (Spec 4.11.3 "Data source").
	ExportHost = "osv-vulnerabilities.storage.googleapis.com"
	// DefaultSpoolDir is the mount path of the emptyDir remediate-spool of
	// the plumbline-api Pod (Spec 10.2.3, 10.9.4). Design choice: the spec
	// fixes the volume, not the path; the chart mounts it here.
	DefaultSpoolDir = "/var/lib/plumbline/remediate-spool"
)

// Values of plumbline_remediate_scans_total{result} (Spec 10.4.4, 10.4.7).
const (
	ResultSuccess   = "success"
	ResultFirstScan = "first-scan"
	ResultFailed    = "failed"
)

// lockSQL is the session advisory lock of Spec 4.11.3 step 1. Design
// choice: the two-key form with the first key 1886155373 (the bytes
// "plrm"), apart from the keys of the other locks of Plumbline.
const (
	lockSQL   = `SELECT pg_advisory_lock(1886155373, 1)`
	unlockSQL = `SELECT pg_advisory_unlock(1886155373, 1)`
)

// ErrSchemaBehind ends a scan below schema 3 (Spec 4.11.3 step 1, C-1).
var ErrSchemaBehind = errors.New("remediate-scan: the database is below schema 3 (migration 0003)")

// Fetcher gets the export of one ecosystem. body is the response body;
// contentLength is its Content-Length, or -1 if unknown. A non-200 answer
// is an error.
type Fetcher interface {
	Fetch(ctx context.Context, ecosystem string) (body io.ReadCloser, contentLength int64, err error)
}

// HTTPFetcher gets GET <BaseURL>/m/osv-vulnerabilities.storage.googleapis.com/<ECOSYSTEM>/all.zip
// from depot-http (Spec 4.11.3 step 2, Spec 6.6): BaseURL is
// depot.http.url (port 8443) and Client trusts the internal CA. The api
// never calls the OSV host direct (ADR-013).
type HTTPFetcher struct {
	Client  *http.Client
	BaseURL string
}

// ExportURL is the mirror URL of the export of an ecosystem.
func ExportURL(baseURL, ecosystem string) string {
	return strings.TrimSuffix(baseURL, "/") + "/m/" + ExportHost + "/" + url.PathEscape(ecosystem) + "/all.zip"
}

// Fetch implements Fetcher.
func (f HTTPFetcher) Fetch(ctx context.Context, ecosystem string) (io.ReadCloser, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ExportURL(f.BaseURL, ecosystem), nil)
	if err != nil {
		return nil, 0, err
	}
	c := f.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("remediate-scan: depot-http request of the %s export: %w", ecosystem, err)
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("remediate-scan: depot-http answered %d for the %s export", resp.StatusCode, ecosystem)
	}
	return resp.Body, resp.ContentLength, nil
}

// Enqueuer is the part of queue.Queue that the scan uses (Spec 3.3.2).
type Enqueuer interface {
	Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error)
}

// Options are the dependencies of the Handler.
type Options struct {
	Pool   *pgxpool.Pool // the pool of plumbline-api
	Queue  Enqueuer
	Config *config.Config
	Fetch  Fetcher
	Store  pkgindex.Store
	// SpoolDir is the emptyDir remediate-spool; "" is DefaultSpoolDir.
	SpoolDir string
	// MaxArchiveBytes overrides remediateArchiveMaxBytes for tests; 0 is
	// osv.MaxArchiveBytes.
	MaxArchiveBytes int64
	// Metrics counts plumbline_remediate_scans_total (optional).
	Metrics *metrics.API
	// JobsEnqueued is plumbline_jobs_enqueued_total of metrics.Common,
	// curried with the role (labels reason, result). Optional.
	JobsEnqueued *prometheus.CounterVec
	Log          *slog.Logger
	// Now is the clock of the resume warning; Jitter returns a uniform
	// random duration in [0, limit] (the spread). Tests set them.
	Now    func() time.Time
	Jitter func(limit time.Duration) time.Duration
}

// Handler runs the task remediate-scan (tasks.Handler).
type Handler struct {
	o        Options
	resolver *rules.Resolver
	// The lock retry of the enqueue transactions (LockTimeout,
	// LockAttempts, LockBackoff); tests shorten them.
	lockTimeout, lockBackoff time.Duration
	lockAttempts             int
}

// New returns the Handler. It fails for repository rules that do not
// compile (the loader checked them before).
func New(o Options) (*Handler, error) {
	if o.Pool == nil || o.Queue == nil || o.Config == nil || o.Fetch == nil || o.Store == nil {
		return nil, errors.New("remediate-scan: Pool, Queue, Config, Fetch and Store are required")
	}
	if o.SpoolDir == "" {
		o.SpoolDir = DefaultSpoolDir
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Jitter == nil {
		o.Jitter = func(limit time.Duration) time.Duration {
			if limit <= 0 {
				return 0
			}
			return rand.N(limit + 1)
		}
	}
	res, err := rules.NewResolver(o.Config.RepositoryRules)
	if err != nil {
		return nil, err
	}
	return &Handler{o: o, resolver: res, lockTimeout: LockTimeout, lockBackoff: LockBackoff, lockAttempts: LockAttempts}, nil
}

var _ tasks.Handler = (*Handler)(nil)

// Handle implements tasks.Handler: the steps of Spec 4.11.3. An error
// fails the attempt (the retry of Spec 4.10.3); each failed attempt counts
// result failed (M5 Q-79), see countFailed.
func (h *Handler) Handle(ctx context.Context, r tasks.Run) error {
	log := h.o.Log.With("action", "remediate-scan")
	if r.Task != nil {
		log = log.With("task_id", r.Task.ID)
	}
	// Step 1: the schema check (C-1, Spec 3.2.14 pattern), then the lock.
	st, err := store.ReadSchemaState(ctx, h.o.Pool)
	if err != nil {
		h.countFailed(ctx)
		return err
	}
	if st.Version < MinSchema {
		log.Warn("remediate-scan: the database is below schema 3; the scan ends without an enqueue and without a watermark write",
			"schemaVersion", st.Version)
		h.countFailed(ctx)
		return tasks.Permanent(ErrSchemaBehind)
	}
	conn, err := h.o.Pool.Acquire(ctx)
	if err != nil {
		h.countFailed(ctx)
		return err
	}
	defer release(ctx, conn)
	if _, err := conn.Exec(ctx, lockSQL); err != nil {
		h.countFailed(ctx)
		return fmt.Errorf("remediate-scan: taking the scan lock: %w", err)
	}
	// Under the lock no other scan of this Pod spools, so each spool file in
	// the emptyDir is a leftover of a killed container (Spec 10.2.3, M5
	// Q-72). Design choice: a failed removal is a warning; the copy then
	// fails on the size limit if the space is short.
	if n, err := osv.RemoveSpool(h.o.SpoolDir); err != nil {
		log.Warn("remediate-scan: removing the leftover spool files failed", "removed", n, "error", err)
	} else if n > 0 {
		log.Warn("remediate-scan: removed the spool files of an earlier attempt", "removed", n)
	}
	if !h.o.Config.RemediateOn() {
		log.Info("remediate-scan: the remediate scheduler is off for all tenants; nothing to do")
		return nil
	}
	dss, err := h.o.Store.UsedDatasources(ctx, h.o.Pool)
	if err != nil {
		h.countFailed(ctx)
		return fmt.Errorf("remediate-scan: reading the datasources of the package index: %w", err)
	}
	ecos := remediate.Ecosystems(dss)
	var errs []error
	allFirst := len(ecos) > 0
	enqueued := map[int64]bool{} // the repositories that the steps 6 of this run enqueued
	for _, eco := range ecos {
		first, err := h.scanEcosystem(ctx, log.With("ecosystem", eco), eco, enqueued)
		if err != nil {
			log.Warn("remediate-scan: the scan of an ecosystem failed", "ecosystem", eco, "error", err)
			errs = append(errs, fmt.Errorf("ecosystem %s: %w", eco, err))
			continue
		}
		allFirst = allFirst && first
	}
	// Step 8: the re-drive of the marks that no remediate job covers. It
	// does not depend on the ecosystems, so it also runs after a failed one.
	if err := h.redrive(ctx, log, enqueued); err != nil {
		log.Warn("remediate-scan: the re-drive failed", "error", err)
		errs = append(errs, fmt.Errorf("re-drive: %w", err))
	}
	// Spec 3.6.2: the expired seen rows of the ecosystems that the index no
	// longer uses (no run reads them; an ecosystem in use prunes its own
	// rows in step 7, also one whose scan failed keeps them for its window).
	if _, err := h.o.Pool.Exec(ctx, pruneUnusedSQL, append([]string{}, ecos...), SeenRetention.Seconds()); err != nil {
		errs = append(errs, fmt.Errorf("pruning the seen set of unused ecosystems: %w", err))
	}
	if len(errs) > 0 {
		h.countFailed(ctx)
		return errors.Join(errs...)
	}
	// Spec 10.4.7: first-scan if each ecosystem of the run was a first
	// scan, so step 6 enqueued nothing; the re-drive of step 8 can still
	// enqueue (Spec 4.11.3). success for each other completed run, also a
	// run without an ecosystem in use (Spec 4.11.3).
	if allFirst {
		h.count(ResultFirstScan)
	} else {
		h.count(ResultSuccess)
	}
	return nil
}

// release unlocks and returns the connection; a failed unlock closes the
// session, which drops its locks.
func release(ctx context.Context, conn *pgxpool.Conn) {
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := conn.Exec(uctx, unlockSQL); err != nil {
		_ = conn.Hijack().Close(uctx)
		return
	}
	conn.Release()
}

// countFailed counts a failed attempt (M5 Q-79). An attempt that ends
// because its context ended is no failed attempt: the runner cancels the
// context at a stop of the process and at a lost lease, and records no
// failure for that attempt (Spec 4.10.3, tasks.Runner), so it is not
// counted.
func (h *Handler) countFailed(ctx context.Context) {
	if ctx.Err() == nil {
		h.count(ResultFailed)
	}
}

func (h *Handler) count(result string) {
	if h.o.Metrics != nil && h.o.Metrics.RemediateScans != nil {
		h.o.Metrics.RemediateScans.WithLabelValues(result).Inc()
	}
}

// advisory is one affected entry of a new advisory for one name key.
type advisory struct {
	order    int // position of the advisory in the archive: the first match wins
	id       string
	severity string
}

// counts are the counts of the task log (Spec 4.11.3).
type counts struct {
	read, old, withdrawn, seen, candidates int
	// belowMinimum and tenantOff count match rows (one repository and one
	// name), not advisories.
	belowMinimum, tenantOff int
	// matchedAdvisories: the advisories that match at least one repository
	// after the tenant and severity filters; matched: the repositories.
	matchedAdvisories, matched, enqueued int
}

// scanEcosystem runs steps 2 to 7 for one ecosystem. first is true for the
// first scan of the ecosystem (no remediate_ecosystem row): it sets the
// watermark to the current time and enqueues nothing. It adds each
// repository that it enqueues to enqueued.
func (h *Handler) scanEcosystem(ctx context.Context, log *slog.Logger, eco string, enqueued map[int64]bool) (first bool, err error) {
	var watermark, lastScan time.Time
	err = h.o.Pool.QueryRow(ctx, selectEcosystemSQL, eco).Scan(&watermark, &lastScan)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := h.o.Pool.Exec(ctx, insertEcosystemSQL, eco); err != nil {
			return false, fmt.Errorf("writing the first watermark: %w", err)
		}
		log.Info("remediate-scan: first scan of the ecosystem; the watermark is now, nothing is enqueued")
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the watermark: %w", err)
	}
	since := watermark.Add(-Lookback)
	if gap := h.o.Now().Sub(lastScan); gap > ResumeWarnAfter {
		log.Warn("remediate-scan: resume after a long pause; the scan reads all advisories of the window",
			"lastScanAt", lastScan, "window", h.o.Now().Sub(since).Round(time.Minute).String())
	}
	seen, err := h.loadSeen(ctx, eco)
	if err != nil {
		return false, err
	}
	body, length, err := h.o.Fetch.Fetch(ctx, eco)
	if err != nil {
		return false, err
	}
	defer func() { _ = body.Close() }()

	var (
		c      counts
		newest time.Time
		window = map[string]time.Time{} // the advisories of the window: the seen set write
		byKey  = map[pkgindex.NameKey][]advisory{}
		keys   []pkgindex.NameKey
		order  int
	)
	stats, err := osv.Read(ctx, body, length, osv.ReadOptions{Dir: h.o.SpoolDir, MaxArchiveBytes: h.o.MaxArchiveBytes}, func(rec *osv.Record) error {
		c.read++
		if rec.Modified.After(newest) {
			newest = rec.Modified
		}
		if !rec.Modified.After(since) {
			c.old++
			return nil
		}
		if rec.Withdrawn {
			c.withdrawn++
			return nil
		}
		if m, ok := window[rec.ID]; !ok || rec.Modified.After(m) {
			window[rec.ID] = rec.Modified
		}
		if m, ok := seen[rec.ID]; ok && m.Equal(rec.Modified) {
			c.seen++
			return nil
		}
		c.candidates++
		order++
		for _, a := range rec.Affected {
			if !remediate.InEcosystem(a.Ecosystem, eco) {
				continue
			}
			sev := remediate.AdvisorySeverity(rec, a)
			for _, k := range remediate.NameKeys(eco, a.Name) {
				if _, ok := byKey[k]; !ok {
					keys = append(keys, k)
				}
				byKey[k] = append(byKey[k], advisory{order: order, id: rec.ID, severity: sev})
			}
		}
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("reading the export: %w", err)
	}
	matches, err := h.match(ctx, keys, byKey, &c)
	if err != nil {
		return false, err
	}
	if err := h.enqueue(ctx, eco, matches, window, newest, watermark, &c, enqueued); err != nil {
		return false, err
	}
	log.Info("remediate-scan: ecosystem scanned",
		"entries", stats.Entries, "broken", stats.Broken, "oversize", stats.Oversize,
		"read", c.read, "skippedOld", c.old, "skippedWithdrawn", c.withdrawn, "skippedSeen", c.seen,
		"advisories", c.candidates, "skippedMatchesBelowMinimum", c.belowMinimum, "skippedMatchesTenantOff", c.tenantOff,
		"matchedAdvisories", c.matchedAdvisories, "matchedRepositories", c.matched, "enqueued", c.enqueued)
	return false, nil
}

const (
	selectEcosystemSQL = `SELECT last_modified_seen, last_scan_at FROM plumbline.remediate_ecosystem WHERE ecosystem = $1`
	// insertEcosystemSQL: the first scan sets the watermark to the current
	// time. A concurrent first scan (only possible without the lock) keeps
	// the stored row.
	insertEcosystemSQL = `INSERT INTO plumbline.remediate_ecosystem (ecosystem, last_modified_seen, last_scan_at)
VALUES ($1, now(), now()) ON CONFLICT (ecosystem) DO NOTHING`
	selectSeenSQL = `SELECT advisory_id, modified FROM plumbline.remediate_advisory_seen WHERE ecosystem = $1`
	// upsertSeenSQL writes the advisories of the window (Spec 4.11.3 step
	// 7). An advisory that is still in the window gets a new seen_at, so the
	// prune never drops a row that the next run can read again.
	upsertSeenSQL = `INSERT INTO plumbline.remediate_advisory_seen (ecosystem, advisory_id, modified, seen_at)
SELECT $1, t.id, t.m, now() FROM unnest($2::text[], $3::timestamptz[]) AS t(id, m)
ON CONFLICT (ecosystem, advisory_id) DO UPDATE SET modified = EXCLUDED.modified, seen_at = now()`
	// watermarkSQL: GREATEST of the stored and the new value (Spec 4.11.3
	// step 7, M5 Q-82). Design choice: the new value is at most now(), so a
	// record with a modified time in the future cannot move the watermark
	// past advisories that come later.
	watermarkSQL = `UPDATE plumbline.remediate_ecosystem
   SET last_modified_seen = GREATEST(last_modified_seen, LEAST($2::timestamptz, now())),
       last_scan_at = GREATEST(last_scan_at, now())
 WHERE ecosystem = $1`
	pruneSeenSQL = `DELETE FROM plumbline.remediate_advisory_seen
 WHERE ecosystem = $1 AND seen_at < now() - make_interval(secs => $2)`
	// pruneUnusedSQL deletes the expired rows of the ecosystems that are not
	// in use ($1: the ecosystems of the run).
	pruneUnusedSQL = `DELETE FROM plumbline.remediate_advisory_seen
 WHERE NOT (ecosystem = ANY($1::text[])) AND seen_at < now() - make_interval(secs => $2)`
	// eligibleSQL is the filter of MatchByName for the repository r of the
	// organization o: the enabled repositories of Spec 7.7 without a
	// suspended or removed organization.
	eligibleSQL = `r.enabled AND r.removed_at IS NULL AND o.enabled AND NOT o.suspended AND o.removed_at IS NULL`
	// markSQL sets vulnerable_at at a match (Spec 4.11.7) and reads the
	// full name. It checks eligibleSQL again, so a change after the match
	// gives no entry.
	markSQL = `UPDATE plumbline.repo r SET vulnerable_at = now()
  FROM plumbline.org o
 WHERE r.id = $1 AND o.id = r.org_id AND ` + eligibleSQL + `
RETURNING r.full_name`
	// coveredSQL is true when the mark of the repository r (r.vulnerable_at)
	// needs no re-drive (Spec 4.11.3 step 8): a remediate entry of the
	// repository is pending; or a remediate job of it was claimed at or
	// after the mark, whatever its result (it ran with the overlay of Spec
	// 4.11.4 after the scan had read the advisory: the clock of both values
	// is the database); or a pending remediate entry was cancelled at or
	// after the mark (a decision of a user, Spec 3.3.9; a purge is none).
	// The two job parts read the partial indexes job_one_pending and
	// job_one_active; a job claimed at or after the mark completed after
	// it, so the history part reads job_history_repo from the mark on.
	coveredSQL = `(EXISTS (SELECT 1 FROM plumbline.job j
                 WHERE j.repo_id = r.id AND j.state = 'pending' AND j.reason = 'remediate')
     OR EXISTS (SELECT 1 FROM plumbline.job j
                 WHERE j.repo_id = r.id AND j.state <> 'pending' AND j.reason = 'remediate'
                   AND j.claimed_at >= r.vulnerable_at)
     OR EXISTS (SELECT 1 FROM plumbline.job_history h
                 WHERE h.repo_id = r.id AND h.completed_at >= r.vulnerable_at AND h.reason = 'remediate'
                   AND (h.claimed_at >= r.vulnerable_at OR (h.claimed_at IS NULL AND h.outcome = 'cancelled'))))`
	// redriveSQL reads the marks of step 8: the eligible repositories with
	// vulnerable_at whose mark no remediate job covers, with the name of the
	// organization (the tenant switch of Spec 4.11.2).
	redriveSQL = `SELECT r.id, o.name
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.vulnerable_at IS NOT NULL AND ` + eligibleSQL + `
   AND NOT ` + coveredSQL + `
 ORDER BY r.id`
	// recheckSQL checks one repository of redriveSQL again in the
	// transaction of its enqueue, so a change after the read (a disabled
	// repository, a clear of vulnerable_at, a remediate entry) gives no
	// entry, and reads its full name.
	recheckSQL = `SELECT r.full_name
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
 WHERE r.id = $1 AND r.vulnerable_at IS NOT NULL AND ` + eligibleSQL + `
   AND NOT ` + coveredSQL
)

func (h *Handler) loadSeen(ctx context.Context, eco string) (map[string]time.Time, error) {
	rows, err := h.o.Pool.Query(ctx, selectSeenSQL, eco)
	if err != nil {
		return nil, fmt.Errorf("reading the seen set: %w", err)
	}
	out := map[string]time.Time{}
	var (
		id string
		m  time.Time
	)
	_, err = pgx.ForEachRow(rows, []any{&id, &m}, func() error {
		out[id] = m
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading the seen set: %w", err)
	}
	return out, nil
}

// match is one matched repository.
type match struct {
	repoID int64
	org    string
	first  advisory // the first advisory that meets the minimum
}

// match runs steps 4 and 5: the index match in batches of MatchBatch keys,
// the tenant switch of the organization of each repository (Q-84) and its
// minimum severity.
func (h *Handler) match(ctx context.Context, keys []pkgindex.NameKey, byKey map[pkgindex.NameKey][]advisory, c *counts) ([]match, error) {
	settings := map[string]config.RemediateSettings{}
	found := map[int64]*match{}
	matchedIDs := map[string]struct{}{}
	for start := 0; start < len(keys); start += MatchBatch {
		batch := keys[start:min(start+MatchBatch, len(keys))]
		ms, err := h.o.Store.MatchByName(ctx, h.o.Pool, batch)
		if err != nil {
			return nil, fmt.Errorf("matching the package index: %w", err)
		}
		for _, m := range ms {
			s, ok := settings[strings.ToLower(m.Org)]
			if !ok {
				s = h.o.Config.RemediateFor(m.Org)
				settings[strings.ToLower(m.Org)] = s
			}
			if !s.Enabled {
				c.tenantOff++
				continue
			}
			var best *advisory
			for _, a := range byKey[pkgindex.NameKey{Datasource: m.Datasource, Name: m.NameLower}] {
				if remediate.Meets(a.severity, s.MinSeverity) {
					if best == nil {
						best = &a
					}
					matchedIDs[a.id] = struct{}{}
				}
			}
			if best == nil {
				c.belowMinimum++
				continue
			}
			if cur, ok := found[m.RepoID]; !ok || best.order < cur.first.order {
				found[m.RepoID] = &match{repoID: m.RepoID, org: m.Org, first: *best}
			}
		}
	}
	out := make([]match, 0, len(found))
	for _, id := range slices.Sorted(maps.Keys(found)) {
		out = append(out, *found[id])
	}
	c.matched = len(out)
	c.matchedAdvisories = len(matchedIDs)
	return out, nil
}

// enqueue runs steps 6 and 7: each repository in its own short
// transaction (Spec 3.4.3 pattern: lock_timeout, a call timeout, a retry of
// 55P03), so a repository row that another transaction holds never keeps
// the rows of the other repositories locked; the transaction of the last
// repository (or the only one, without a match) also writes the seen set,
// the watermark and the prune. It adds each enqueued repository to
// enqueued.
func (h *Handler) enqueue(ctx context.Context, eco string, ms []match, window map[string]time.Time, newest, watermark time.Time,
	c *counts, enqueued map[int64]bool) error {
	if newest.IsZero() {
		newest = watermark
	}
	ids := slices.Sorted(maps.Keys(window))
	mods := make([]time.Time, len(ids))
	for i, id := range ids {
		mods[i] = window[id]
	}
	n := max(len(ms), 1)
	for i := range n {
		last := i == n-1
		timeout := queue.WriteTimeout
		if last {
			timeout = StateWriteTimeout
		}
		var change string
		err := h.shortTx(ctx, timeout, func(ctx context.Context, tx pgx.Tx) error {
			change = ""
			if i < len(ms) {
				ch, err := h.enqueueOne(ctx, tx, ms[i])
				if err != nil {
					return err
				}
				change = ch
			}
			if !last {
				return nil
			}
			if len(ids) > 0 {
				if _, err := tx.Exec(ctx, upsertSeenSQL, eco, ids, mods); err != nil {
					return fmt.Errorf("writing the seen set: %w", err)
				}
			}
			if _, err := tx.Exec(ctx, watermarkSQL, eco, newest); err != nil {
				return fmt.Errorf("writing the watermark: %w", err)
			}
			if _, err := tx.Exec(ctx, pruneSeenSQL, eco, SeenRetention.Seconds()); err != nil {
				return fmt.Errorf("pruning the seen set: %w", err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if change != "" {
			c.enqueued++
			enqueued[ms[i].repoID] = true
			h.countEnqueue(change)
		}
	}
	return nil
}

// countEnqueue counts one enqueue in plumbline_jobs_enqueued_total.
func (h *Handler) countEnqueue(change string) {
	if h.o.JobsEnqueued != nil {
		h.o.JobsEnqueued.WithLabelValues(string(model.ReasonRemediate), change).Inc()
	}
}

// enqueueOne marks one matched repository and enqueues it (steps 6). change
// is "" for a repository that is disabled, removed or suspended since the
// match.
func (h *Handler) enqueueOne(ctx context.Context, tx pgx.Tx, m match) (change string, err error) {
	var fullName string
	err = tx.QueryRow(ctx, markSQL, m.repoID).Scan(&fullName)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("setting vulnerable_at of repository %d: %w", m.repoID, err)
	}
	return h.enqueueRemediate(ctx, tx, m.repoID, m.org, fullName, cut(m.first.id, MaxTriggerRefBytes))
}

// enqueueRemediate enqueues a repository with reason remediate (Spec 4.11.3
// "Fields of the enqueue"): the priority of Spec 4.6 with the offset of the
// repository rules, the spread of the tenant as the delay, requested_by
// system:remediate-scan and triggerRef ("" is NULL). It returns the change
// of the upsert (Spec 3.3.2).
func (h *Handler) enqueueRemediate(ctx context.Context, tx pgx.Tx, repoID int64, org, fullName, triggerRef string) (string, error) {
	reason := model.ReasonRemediate
	res, err := h.o.Queue.Enqueue(ctx, tx, queue.EnqueueRequest{
		RepoID: repoID, Reason: string(reason),
		Priority:    rules.Priority(h.o.Config, reason, org, h.resolver.Resolve(fullName).PriorityOffset, true),
		Delay:       h.o.Jitter(h.o.Config.RemediateFor(org).Spread),
		RequestedBy: RequestedBy,
		TriggerRef:  triggerRef,
	})
	if err != nil {
		return "", fmt.Errorf("enqueue of repository %d: %w", repoID, err)
	}
	return res.Change, nil
}

// redrive runs step 8 (Spec 4.11.3, ADR-039). The upsert of Spec 3.3.2
// keeps the reason of a pending entry with a higher priority (with the
// table of Spec 4.6: pr-update, onboarding-update, dependency-dashboard,
// rebase-request, api-request and web-ui), whether that entry came before
// or after the enqueue of step 6, so that job runs without the overlay of
// Spec 4.11.4 and its ingest keeps vulnerable_at (Spec 7.6), and the seen
// set keeps the advisory from a second match. Thus redrive
// enqueues again with reason remediate each eligible repository with
// vulnerable_at whose tenant has the scheduler on and whose mark no
// remediate job covers (coveredSQL), each in its own short transaction
// that checks the repository again (recheckSQL). It keeps vulnerable_at.
// It skips the repositories in enqueued: their enqueue of this run is the
// newest one. Design choice: the entry has no trigger_ref, because the
// scan keeps no advisory of an earlier run.
func (h *Handler) redrive(ctx context.Context, log *slog.Logger, enqueued map[int64]bool) error {
	type mark struct {
		repoID int64
		org    string
	}
	rows, err := h.o.Pool.Query(ctx, redriveSQL)
	if err != nil {
		return fmt.Errorf("reading the marked repositories: %w", err)
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mark, error) {
		var m mark
		err := row.Scan(&m.repoID, &m.org)
		return m, err
	})
	if err != nil {
		return fmt.Errorf("reading the marked repositories: %w", err)
	}
	var candidates, tenantOff, n int
	for _, m := range marks {
		if enqueued[m.repoID] {
			continue
		}
		candidates++
		if !h.o.Config.RemediateFor(m.org).Enabled {
			tenantOff++
			continue
		}
		var change string
		err := h.shortTx(ctx, queue.WriteTimeout, func(ctx context.Context, tx pgx.Tx) error {
			change = ""
			var fullName string
			err := tx.QueryRow(ctx, recheckSQL, m.repoID).Scan(&fullName)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("checking repository %d: %w", m.repoID, err)
			}
			change, err = h.enqueueRemediate(ctx, tx, m.repoID, m.org, fullName, "")
			return err
		})
		if err != nil {
			return err
		}
		if change != "" {
			n++
			h.countEnqueue(change)
		}
	}
	log.Info("remediate-scan: re-drive of the marked repositories",
		"candidates", candidates, "skippedTenantOff", tenantOff, "enqueued", n)
	return nil
}

// shortTx runs fn in a transaction with SET LOCAL lock_timeout and a call
// timeout, and retries it with backoff while it fails with 55P03.
func (h *Handler) shortTx(ctx context.Context, timeout time.Duration, fn func(context.Context, pgx.Tx) error) error {
	backoff := h.lockBackoff
	for attempt := 1; ; attempt++ {
		err := func() error {
			tctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return pgx.BeginFunc(tctx, h.o.Pool, func(tx pgx.Tx) error {
				// SET takes no parameter; the value is a constant of the
				// handler.
				if _, err := tx.Exec(tctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", h.lockTimeout.Milliseconds())); err != nil {
					return err
				}
				return fn(tctx, tx)
			})
		}()
		var pe *pgconn.PgError
		if err == nil || !errors.As(err, &pe) || pe.Code != sqlstateLockNotAvailable || attempt >= h.lockAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
	}
}

// sqlstateLockNotAvailable is the SQLSTATE of a lock_timeout.
const sqlstateLockNotAvailable = "55P03"

// cut returns s cut to at most n bytes at a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
