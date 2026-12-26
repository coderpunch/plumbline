package scan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
	"github.com/coderpunch/plumbline/internal/remediate/osv"
	"github.com/coderpunch/plumbline/internal/remediate/osvtest"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// fakeFetch serves the export of each ecosystem from memory.
type fakeFetch struct {
	mu      sync.Mutex
	exports map[string][]byte
	errs    map[string]error
	calls   []string
	// hook runs at the start of each fetch (outside the lock).
	hook func(ctx context.Context, eco string) error
}

func (f *fakeFetch) Fetch(ctx context.Context, eco string) (io.ReadCloser, int64, error) {
	if f.hook != nil {
		if err := f.hook(ctx, eco); err != nil {
			return nil, 0, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, eco)
	if err := f.errs[eco]; err != nil {
		return nil, 0, err
	}
	b, ok := f.exports[eco]
	if !ok {
		return nil, 0, fmt.Errorf("no export for %s", eco)
	}
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type env struct {
	e        *queuetest.Env
	cfg      *config.Config
	fetch    *fakeFetch
	m        *metrics.API
	enqueued *prometheus.CounterVec
	log      *syncBuf
	h        *Handler
	repos    map[string]int64
	orgs     map[string]int64
	delay    time.Duration
	limitsMu sync.Mutex
	limits   []time.Duration // the spread limits that the scan passed to Jitter
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := queuetest.New(t)
	cfg := config.Defaults()
	cfg.Schedulers.Remediate.Enabled = true
	cfg.Schedulers.Remediate.MinSeverity = "HIGH"
	cfg.Schedulers.Remediate.Spread = 10 * time.Minute
	off := false
	cfg.Tenants = []config.Tenant{
		{ID: "t1", Orgs: []string{"acme", "beta", "susp"}},
		{ID: "t2", Orgs: []string{"offt"}, Remediate: &config.TenantRemediate{Enabled: &off}},
	}
	cfg.Schedulers.Remediate.Orgs = map[string]config.RemediateOrg{"beta": {MinSeverity: "CRITICAL"}}
	cfg.RepositoryRules = []config.RepositoryRule{{Name: "web", Match: []string{"acme/web"}, PriorityOffset: new(3)}}
	m, err := metrics.NewAPI(prometheus.NewRegistry(), metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	v := &env{e: e, cfg: cfg, fetch: &fakeFetch{exports: map[string][]byte{}, errs: map[string]error{}}, m: m,
		enqueued: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "jobs_enqueued"}, []string{"reason", "result"}),
		log:      &syncBuf{}, repos: map[string]int64{}, orgs: map[string]int64{}, delay: 3 * time.Minute}
	v.handler(t)
	return v
}

func (v *env) handler(t *testing.T) {
	t.Helper()
	pool := v.e.Pool(dbtest.RoleAPI)
	h, err := New(Options{Pool: pool, Queue: queue.New(pool, nil), Config: v.cfg, Fetch: v.fetch, Store: pkgindex.New(),
		SpoolDir: t.TempDir(), Metrics: v.m, JobsEnqueued: v.enqueued,
		Log: slog.New(slog.NewTextHandler(v.log, nil)),
		Jitter: func(limit time.Duration) time.Duration {
			v.limitsMu.Lock()
			v.limits = append(v.limits, limit)
			v.limitsMu.Unlock()
			return min(v.delay, limit)
		}})
	if err != nil {
		t.Fatal(err)
	}
	v.h = h
}

func (v *env) org(name string) int64 {
	if id, ok := v.orgs[name]; ok {
		return id
	}
	id := v.e.Org("t", name)
	v.orgs[name] = id
	return id
}

// usage adds a repository (once) with one package usage.
func (v *env) usage(fullName, datasource, pkg, depType string) int64 {
	id, ok := v.repos[fullName]
	if !ok {
		id = v.e.Repo(v.org(strings.Split(fullName, "/")[0]), fullName)
		v.repos[fullName] = id
	}
	v.e.Exec(`INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, dep_type, package_name, datasource)
VALUES ($1, gen_random_uuid(), 'main', 'package.json', 'npm', $2, $3, $4)`, id, depType, pkg, datasource)
	return id
}

func (v *env) run(t *testing.T) error {
	t.Helper()
	return v.h.Handle(context.Background(), tasks.Run{Task: &queue.Task{}})
}

type job struct {
	repo, requestedBy, triggerRef string
	priority                      int
	notBefore                     time.Time
}

func (v *env) jobs(t *testing.T) map[string]job {
	t.Helper()
	// A re-drive entry (Spec 4.11.3 step 8) has no trigger_ref.
	rows, err := v.e.Admin.Query(context.Background(), `SELECT r.full_name, j.priority, coalesce(j.requested_by, ''),
       coalesce(j.trigger_ref, ''), j.not_before
  FROM plumbline.job j JOIN plumbline.repo r ON r.id = j.repo_id WHERE j.reason = 'remediate'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]job{}
	for rows.Next() {
		var j job
		if err := rows.Scan(&j.repo, &j.priority, &j.requestedBy, &j.triggerRef, &j.notBefore); err != nil {
			t.Fatal(err)
		}
		out[j.repo] = j
	}
	return out
}

// ecoLog returns the last "ecosystem scanned" line of the task log for eco.
func (v *env) ecoLog(eco string) string {
	var out string
	for _, l := range strings.Split(v.log.String(), "\n") {
		if strings.Contains(l, "ecosystem scanned") && strings.Contains(l, "ecosystem="+eco+" ") {
			out = l
		}
	}
	return out
}

func (v *env) scans(result string) float64 {
	return testutil.ToFloat64(v.m.RemediateScans.WithLabelValues(result))
}

func (v *env) setWatermark(eco string, wm, lastScan time.Time) {
	v.e.Exec(`INSERT INTO plumbline.remediate_ecosystem VALUES ($1, $2, $3)
ON CONFLICT (ecosystem) DO UPDATE SET last_modified_seen = $2, last_scan_at = $3`, eco, wm, lastScan)
}

// fixtureWatermark puts the fixture records (modified 2026-12-20) inside
// the window: since = watermark - 24 h = 2026-12-19T12:00Z.
var fixtureWatermark = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// seed adds the repositories of the main scan test.
func (v *env) seed() {
	v.usage("acme/web", "npm", "lodash", "dependencies")      // GHSA CVSS_V4 CRITICAL: match; rule offset 3
	v.usage("acme/web", "npm", "minimist", "dependencies")    // a second usage of the same repo
	v.usage("acme/min", "npm", "Minimist", "dependencies")    // MEDIUM < HIGH: no match
	v.usage("acme/ex", "npm", "express", "dependencies")      // GHSA MODERATE < HIGH: no match
	v.usage("acme/ax", "npm", "axios", "dependencies")        // GHSA HIGH: match
	v.usage("acme/lp", "npm", "LEFT-PAD", "dependencies")     // UNKNOWN meets HIGH: match, case ignored
	v.usage("acme/qs", "npm", "qs", "dependencies")           // withdrawn: no match
	v.usage("acme/us", "npm", "underscore", "dependencies")   // older than the window: no match
	v.usage("acme/py", "pypi", "foo.bar", "")                 // PEP 503: foo-bar = Foo_Bar, HIGH: match
	v.usage("acme/rs", "crate", "smallvec", "")               // RUSTSEC database_specific.cvss HIGH: match
	v.usage("acme/dis", "npm", "lodash", "dependencies")      // disabled repository: no match
	v.usage("susp/web", "npm", "lodash", "dependencies")      // suspended organization: no match
	v.usage("other/web", "npm", "lodash", "dependencies")     // organization in no tenant (Q-84): no match
	v.usage("offt/web", "npm", "lodash", "dependencies")      // tenant with remediate off: no match
	v.usage("beta/ax", "npm", "axios", "dependencies")        // org minimum CRITICAL > HIGH: no match
	v.usage("beta/web", "npm", "lodash", "dependencies")      // CRITICAL meets CRITICAL: match
	v.usage("acme/gotc", "golang-version", "go", "toolchain") // Go stdlib, toolchain: match (Q-76)
	v.usage("acme/godir", "golang-version", "go", "golang")   // the go directive: no match
	v.usage("acme/docker", "docker", "lodash", "")            // no ecosystem: never read
	v.e.Exec(`UPDATE plumbline.repo SET enabled = false, disabled_reason = 'archived' WHERE id = $1`, v.repos["acme/dis"])
	v.e.Exec(`UPDATE plumbline.org SET suspended = true WHERE id = $1`, v.orgs["susp"])
	v.fetch.exports["npm"] = osvtest.Load("npm").Zip()
	v.fetch.exports["PyPI"] = osvtest.Load("PyPI").Zip()
	v.fetch.exports["crates.io"] = osvtest.Load("crates.io").Zip()
	v.fetch.exports["Go"] = goExport().Zip()
}

func goExport() *osvtest.Export {
	return osvtest.New().AddRecord(map[string]any{
		"id": "GO-2026-0001-FIXTURE", "modified": "2026-12-20T00:00:00Z",
		"affected": []any{map[string]any{"package": map[string]any{"ecosystem": "Go", "name": "stdlib"},
			"database_specific": map[string]any{"cvss": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:N/A:N"}}},
	})
}

// TestScanFirstScan is Spec 4.11.3: the first scan of an ecosystem (no
// remediate_ecosystem row) sets its watermark to the current time and
// enqueues nothing; the result is first-scan (M5 Q-79); the export is not
// even read.
func TestScanFirstScan(t *testing.T) {
	v := newEnv(t)
	v.seed()
	before := time.Now().Add(-time.Minute)
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if n := v.e.Int(`SELECT count(*) FROM plumbline.remediate_ecosystem WHERE last_modified_seen > $1 AND last_scan_at > $1`, before); n != 4 {
		t.Errorf("watermark rows %d, want 4 (Go, PyPI, crates.io, npm)", n)
	}
	if j := v.jobs(t); len(j) != 0 || v.e.Int(`SELECT count(*) FROM plumbline.repo WHERE vulnerable_at IS NOT NULL`) != 0 {
		t.Errorf("a first scan enqueued %v", j)
	}
	if len(v.fetch.calls) != 0 || v.scans(ResultFirstScan) != 1 || v.scans(ResultSuccess) != 0 {
		t.Errorf("fetches %v, first-scan %v", v.fetch.calls, v.scans(ResultFirstScan))
	}
}

// TestScanMatches is Spec 4.11.3 steps 2 to 7 with the fixture of Spec
// 13.1.3: the severity rule (4.11.5), the minimum of each organization,
// the tenant filter (Q-84), the enabled repositories (7.7), the name rules
// (4.11.6), the fields of the enqueue (requested_by, trigger_ref,
// vulnerable_at, priority 85 plus the rule offset, the spread), the seen
// set and the metrics. A second run over the same export enqueues nothing
// (the seen set keeps the lookback overlap from a second enqueue); a newer
// modified time of an advisory enqueues again and moves the watermark.
func TestScanMatches(t *testing.T) {
	v := newEnv(t)
	v.seed()
	for _, eco := range []string{"npm", "PyPI", "crates.io", "Go"} {
		v.setWatermark(eco, fixtureWatermark, time.Now().Add(-time.Hour))
	}
	start := time.Now()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		prio int
		ref  string
	}{
		"acme/web": {88, "GHSA-crit-v4-FIXTURE"}, "acme/ax": {85, "GHSA-high-ghsa-FIXTURE"},
		"acme/lp": {85, "OSV-2026-unknown-FIXTURE"}, "acme/py": {85, "PYSEC-2026-1-FIXTURE"},
		"acme/rs": {85, "RUSTSEC-2026-0001-FIXTURE"}, "beta/web": {85, "GHSA-crit-v4-FIXTURE"},
		"acme/gotc": {85, "GO-2026-0001-FIXTURE"},
	}
	got := v.jobs(t)
	if len(got) != len(want) {
		t.Errorf("remediate jobs %v, want the repositories %v", got, want)
	}
	for repo, w := range want {
		j, ok := got[repo]
		if !ok {
			t.Errorf("no remediate job for %s", repo)
			continue
		}
		if j.priority != w.prio || j.triggerRef != w.ref || j.requestedBy != RequestedBy {
			t.Errorf("%s: %+v, want priority %d trigger_ref %s", repo, j, w.prio, w.ref)
		}
		if lo, hi := start.Add(v.delay-5*time.Second), time.Now().Add(v.delay+5*time.Second); j.notBefore.Before(lo) || j.notBefore.After(hi) {
			t.Errorf("%s: not_before %s, want now + the spread delay %s", repo, j.notBefore, v.delay)
		}
	}
	if n := v.e.Int(`SELECT count(*) FROM plumbline.repo WHERE vulnerable_at IS NOT NULL`); n != int64(len(want)) {
		t.Errorf("vulnerable_at set on %d repositories, want %d", n, len(want))
	}
	seen := map[string]int64{"npm": 5, "PyPI": 1, "crates.io": 1, "Go": 1}
	for eco, n := range seen {
		if got := v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen WHERE ecosystem = $1`, eco); got != n {
			t.Errorf("seen rows of %s: %d, want %d", eco, got, n)
		}
	}
	var wm time.Time
	v.e.Scan(`SELECT last_modified_seen FROM plumbline.remediate_ecosystem WHERE ecosystem = 'npm'`, nil, &wm)
	if !wm.Equal(fixtureWatermark) {
		t.Errorf("watermark %s: GREATEST must keep the stored value %s", wm, fixtureWatermark)
	}
	if v.scans(ResultSuccess) != 1 || testutil.ToFloat64(v.enqueued.WithLabelValues("remediate", "inserted")) != float64(len(want)) {
		t.Errorf("success %v, enqueued %v", v.scans(ResultSuccess), testutil.ToFloat64(v.enqueued.WithLabelValues("remediate", "inserted")))
	}
	// Spec 4.11.3: "The task log gets the counts of the read, skipped and
	// matched advisories." npm: three advisories match (lodash CRITICAL for
	// acme/web and beta/web, axios HIGH, left-pad UNKNOWN) on 4
	// repositories; the skip counts of the match rows name their unit.
	npm := v.ecoLog("npm")
	for _, s := range []string{"skippedWithdrawn=1", "skippedOld=1", "broken=1", "matchedAdvisories=3 ", "matchedRepositories=4 ",
		"skippedMatchesBelowMinimum=4 ", "skippedMatchesTenantOff=2 "} {
		if !strings.Contains(npm, s) {
			t.Errorf("task log of npm lacks %q: %s", s, npm)
		}
	}

	// Rerun over the same export: the seen set skips every advisory.
	v.e.Exec(`DELETE FROM plumbline.job`)
	v.e.Exec(`UPDATE plumbline.repo SET vulnerable_at = NULL`)
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if j := v.jobs(t); len(j) != 0 {
		t.Errorf("a rerun enqueued again: %v", j)
	}

	// A newer modified time of one advisory: a new enqueue for its
	// repositories, and the watermark moves to that time.
	newer := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	v.fetch.exports["npm"] = osvtest.Load("npm").SetModified(newer, "GHSA-crit-v4-FIXTURE").Zip()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if j := v.jobs(t); len(j) != 2 || j["acme/web"].priority != 88 || j["beta/web"].triggerRef != "GHSA-crit-v4-FIXTURE" {
		t.Errorf("after the change: %v, want acme/web and beta/web", j)
	}
	v.e.Scan(`SELECT last_modified_seen FROM plumbline.remediate_ecosystem WHERE ecosystem = 'npm'`, nil, &wm)
	if !wm.Equal(newer) {
		t.Errorf("watermark %s, want %s", wm, newer)
	}
	// The window is now newer-24h: the other fixture records are older;
	// their seen rows stay until the prune (seen_at is fresh).
	if v.scans(ResultSuccess) != 3 {
		t.Errorf("success %v, want 3", v.scans(ResultSuccess))
	}
}

// TestScanWatermarkFuture: Design choice of watermarkSQL: a modified time in
// the future cannot move the watermark past now().
func TestScanWatermarkFuture(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/web", "npm", "lodash", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.Load("npm").SetModified(time.Now().Add(100*24*time.Hour), "GHSA-crit-v4-FIXTURE").Zip()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	var wm time.Time
	v.e.Scan(`SELECT last_modified_seen FROM plumbline.remediate_ecosystem WHERE ecosystem = 'npm'`, nil, &wm)
	if wm.After(time.Now().Add(time.Second)) {
		t.Errorf("watermark %s is in the future", wm)
	}
	if len(v.jobs(t)) != 1 {
		t.Error("the advisory must still match")
	}
}

// TestScanPrune is Spec 3.6.2: the scan deletes the seen rows whose seen_at
// is older than the lookback plus 1 day (48 h); younger rows stay.
func TestScanPrune(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/web", "npm", "nothing-matches", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.e.Exec(`INSERT INTO plumbline.remediate_advisory_seen VALUES ('npm', 'OLD-1', now() - interval '60 days', now() - interval '49 hours'),
  ('npm', 'YOUNG-1', now() - interval '60 days', now() - interval '47 hours')`)
	v.fetch.exports["npm"] = osvtest.Load("npm").Zip()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen WHERE advisory_id = 'OLD-1'`) != 0 ||
		v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen WHERE advisory_id = 'YOUNG-1'`) != 1 {
		t.Error("prune: the 49 h row must go, the 47 h row must stay")
	}
}

// TestScanFailures: Spec 4.11.3 and 4.10.3: a mirror error, a file that is
// not a zip archive and an archive above the cap fail the attempt (result
// failed, M5 Q-79) and write no watermark and no job. "A failed ecosystem
// does not stop the others": the other ecosystem of the run still
// completes, whether the failed one is scanned first (PyPI sorts before
// npm) or last.
func TestScanFailures(t *testing.T) {
	cases := []struct {
		name, failed string // failed: the ecosystem that fails ("" for both)
		setup        func(v *env)
		want         error
	}{
		{"npm mirror error", "npm", func(v *env) { v.fetch.errs["npm"] = errors.New("depot-http answered 502") }, nil},
		{"npm not a zip", "npm", func(v *env) { v.fetch.exports["npm"] = []byte("<html>") }, osv.ErrNotZip},
		{"PyPI mirror error", "PyPI", func(v *env) { v.fetch.errs["PyPI"] = errors.New("depot-http answered 502") }, nil},
		{"PyPI not a zip", "PyPI", func(v *env) { v.fetch.exports["PyPI"] = []byte("<html>") }, osv.ErrNotZip},
		{"above the cap", "", func(v *env) { v.h.o.MaxArchiveBytes = 100 }, osv.ErrTooLarge},
	}
	repoOf := map[string]string{"npm": "acme/web", "PyPI": "acme/py"}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newEnv(t)
			v.usage("acme/web", "npm", "lodash", "dependencies")
			v.usage("beta/web", "npm", "lodash", "dependencies")
			v.usage("acme/py", "pypi", "foo_bar", "")
			v.setWatermark("npm", fixtureWatermark, fixtureWatermark)
			v.setWatermark("PyPI", fixtureWatermark, fixtureWatermark)
			v.fetch.exports["npm"] = osvtest.Load("npm").Zip()
			v.fetch.exports["PyPI"] = osvtest.Load("PyPI").Zip()
			c.setup(v)
			err := v.run(t)
			if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			jobs := v.jobs(t)
			for eco, repo := range repoOf {
				var last time.Time
				v.e.Scan(`SELECT last_scan_at FROM plumbline.remediate_ecosystem WHERE ecosystem = $1`, []any{eco}, &last)
				failed := c.failed == "" || c.failed == eco
				if failed {
					if !last.Equal(fixtureWatermark) || v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen WHERE ecosystem = $1`, eco) != 0 {
						t.Errorf("the failed ecosystem %s wrote its state: last_scan_at %s", eco, last)
					}
					if _, ok := jobs[repo]; ok {
						t.Errorf("the failed ecosystem %s enqueued %s", eco, repo)
					}
					continue
				}
				if last.Equal(fixtureWatermark) {
					t.Errorf("the other ecosystem %s did not complete: last_scan_at %s", eco, last)
				}
				if _, ok := jobs[repo]; !ok {
					t.Errorf("the other ecosystem %s must still enqueue %s", eco, repo)
				}
				if eco == "npm" {
					if _, ok := jobs["beta/web"]; !ok {
						t.Error("the other ecosystem npm must still enqueue beta/web")
					}
				}
			}
			if v.scans(ResultFailed) != 1 || v.scans(ResultSuccess) != 0 || v.scans(ResultFirstScan) != 0 {
				t.Errorf("failed %v success %v", v.scans(ResultFailed), v.scans(ResultSuccess))
			}
		})
	}
}

// TestScanSchemaBehind is Spec 4.11.3 step 1 (C-1): below schema 3 the task
// ends with a warning and the result failed: no enqueue, no watermark.
func TestScanSchemaBehind(t *testing.T) {
	v := newEnv(t)
	v.seed()
	v.e.Exec(`DELETE FROM plumbline.schema_migrations WHERE version >= 3`)
	err := v.run(t)
	if !errors.Is(err, ErrSchemaBehind) {
		t.Fatalf("err = %v", err)
	}
	if reflect.TypeOf(err) != reflect.TypeOf(tasks.Permanent(ErrSchemaBehind)) {
		t.Errorf("the end below schema 3 must not retry: %T is not the error of tasks.Permanent", err)
	}
	if v.e.Int(`SELECT count(*) FROM plumbline.remediate_ecosystem`) != 0 || len(v.jobs(t)) != 0 || len(v.fetch.calls) != 0 {
		t.Error("the scan below schema 3 wrote state")
	}
	if v.scans(ResultFailed) != 1 || !strings.Contains(v.log.String(), "below schema 3") {
		t.Errorf("failed %v, log %s", v.scans(ResultFailed), v.log.String())
	}
}

// TestScanOff is Spec 4.11.3 step 1: a run that finds the scheduler off for
// all tenants ends without a count (M5 Q-79) and writes nothing.
func TestScanOff(t *testing.T) {
	v := newEnv(t)
	v.seed()
	v.cfg.Schedulers.Remediate.Enabled = false
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if v.e.Int(`SELECT count(*) FROM plumbline.remediate_ecosystem`) != 0 {
		t.Error("an off scan wrote a watermark")
	}
	for _, r := range metrics.RemediateScanResults {
		if v.scans(r) != 0 {
			t.Errorf("result %s counted", r)
		}
	}
}

// TestScanResumeWarning is Spec 4.11.3 (M5 Q-70 override): a resume after
// more than 7 days writes one warning with the ecosystem and the window,
// and still reads from the stored watermark (no re-baseline). A resume
// after 6 days writes no warning.
func TestScanResumeWarning(t *testing.T) {
	for _, c := range []struct {
		name     string
		lastScan time.Duration
		warnings int
	}{{"8 days", 8 * 24 * time.Hour, 1}, {"6 days", 6 * 24 * time.Hour, 0}} {
		t.Run(c.name, func(t *testing.T) {
			v := newEnv(t)
			v.usage("acme/web", "npm", "lodash", "dependencies")
			v.setWatermark("npm", fixtureWatermark, time.Now().Add(-c.lastScan))
			v.fetch.exports["npm"] = osvtest.Load("npm").Zip()
			if err := v.run(t); err != nil {
				t.Fatal(err)
			}
			log := v.log.String()
			if n := strings.Count(log, "resume after a long pause"); n != c.warnings {
				t.Errorf("%d resume warnings, want %d: %s", n, c.warnings, log)
			}
			if c.warnings > 0 && (!strings.Contains(log, "ecosystem=npm") || !strings.Contains(log, "window=")) {
				t.Errorf("the warning lacks the ecosystem or the window: %s", log)
			}
			if _, ok := v.jobs(t)["acme/web"]; !ok {
				t.Error("a resume must enqueue the advisories of the window")
			}
		})
	}
}

// TestScanGroups: Spec 4.11.3 step 6/7: 1001 repositories that match one
// advisory are all enqueued. The task log counts 1 matched advisory and
// 1001 matched repositories (Spec 4.11.3: the counts of the matched
// advisories).
func TestScanGroups(t *testing.T) {
	v := newEnv(t)
	acme := v.org("acme")
	v.e.Exec(`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name)
SELECT $1, 'repo:acme/r' || g, 'acme/r' || g, 'r' || g FROM generate_series(1, 1001) g`, acme)
	v.e.Exec(`INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource)
SELECT id, gen_random_uuid(), 'main', 'package.json', 'npm', 'lodash', 'npm' FROM plumbline.repo WHERE org_id = $1`, acme)
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.Load("npm").Zip()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if n := v.e.Int(`SELECT count(*) FROM plumbline.job WHERE reason = 'remediate'`); n != 1001 {
		t.Errorf("remediate jobs %d, want 1001", n)
	}
	if l := v.ecoLog("npm"); !strings.Contains(l, "matchedAdvisories=1 ") || !strings.Contains(l, "matchedRepositories=1001 ") {
		t.Errorf("task log %s, want 1 matched advisory over 1001 repositories", l)
	}
}

// TestScanConcurrent is Spec 4.11.3 step 1 (M5 Q-82): two scans at once
// (a webhook task during a cron scan) run one after the other under the
// session advisory lock; the second runs on the new state and enqueues
// nothing again.
func TestScanConcurrent(t *testing.T) {
	v := newEnv(t)
	v.seed()
	for _, eco := range []string{"npm", "PyPI", "crates.io", "Go"} {
		v.setWatermark(eco, fixtureWatermark, time.Now())
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Go(func() { errs[i] = v.run(t) })
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	if got := testutil.ToFloat64(v.enqueued.WithLabelValues(string(model.ReasonRemediate), "inserted")); got != 7 {
		t.Errorf("inserted %v, want 7", got)
	}
	if got := testutil.ToFloat64(v.enqueued.WithLabelValues(string(model.ReasonRemediate), "unchanged")) +
		testutil.ToFloat64(v.enqueued.WithLabelValues(string(model.ReasonRemediate), "updated")); got != 0 {
		t.Errorf("the second scan enqueued again (%v)", got)
	}
	if v.scans(ResultSuccess) != 2 {
		t.Errorf("success %v", v.scans(ResultSuccess))
	}
}
