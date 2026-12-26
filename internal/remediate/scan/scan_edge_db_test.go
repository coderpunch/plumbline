package scan

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/remediate/osvtest"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// record returns an npm advisory of one or more affected entries
// (ecosystem, name pairs) with the GHSA severity sev.
func record(id, modified, sev string, affected ...[2]string) map[string]any {
	var aff []any
	for _, a := range affected {
		aff = append(aff, map[string]any{"package": map[string]any{"ecosystem": a[0], "name": a[1]}})
	}
	return map[string]any{"id": id, "modified": modified, "affected": aff, "database_specific": map[string]any{"severity": sev}}
}

const inWindow = "2026-12-20T00:00:00Z" // after fixtureWatermark - 24 h

// TestScanLeftoverSpool is Spec 10.2.3 / 4.11.3 (M5 Q-72: the file is
// removed on each path): a spool file that a killed container left in the
// emptyDir remediate-spool (it survives a container restart) is removed
// before the scan spools, and the scan still succeeds.
func TestScanLeftoverSpool(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/web", "npm", "lodash", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.Load("npm").Zip()
	left := filepath.Join(v.h.o.SpoolDir, "osv-12345.zip")
	if err := os.WriteFile(left, make([]byte, 1024), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the leftover spool file is still there: %v", err)
	}
	if _, ok := v.jobs(t)["acme/web"]; !ok || v.scans(ResultSuccess) != 1 {
		t.Errorf("the scan must still succeed: jobs %v", v.jobs(t))
	}
	if ents, _ := os.ReadDir(v.h.o.SpoolDir); len(ents) != 0 {
		t.Errorf("spool directory not empty: %v", ents)
	}
}

// TestScanCancelNotFailed is M5 Q-79 ("failed counts each failed
// attempt") with Spec 4.10.3: an attempt that ends because its context
// ended (a stop of the process, or a lost lease: the runner cancels the
// context and records no failure) does not count failed. An error with a
// live context counts failed (TestScanFailures).
func TestScanCancelNotFailed(t *testing.T) {
	t.Run("waiting on the scan lock", func(t *testing.T) {
		v := newEnv(t)
		v.seed()
		holder := dbtest.Conn(t, v.e.URL)
		if _, err := holder.Exec(context.Background(), lockSQL); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if err := v.h.Handle(ctx, tasks.Run{Task: &queue.Task{}}); err == nil {
			t.Fatal("a cancelled wait on the lock must end the attempt with an error")
		}
		if v.scans(ResultFailed) != 0 {
			t.Errorf("failed %v, want 0 for a cancelled attempt", v.scans(ResultFailed))
		}
	})
	t.Run("during the fetch", func(t *testing.T) {
		v := newEnv(t)
		v.seed()
		for _, eco := range []string{"npm", "PyPI", "crates.io", "Go"} {
			v.setWatermark(eco, fixtureWatermark, time.Now())
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		v.fetch.hook = func(ctx context.Context, _ string) error {
			cancel()
			return ctx.Err()
		}
		if err := v.h.Handle(ctx, tasks.Run{Task: &queue.Task{}}); err == nil {
			t.Fatal("a cancelled fetch must end the attempt with an error")
		}
		if v.scans(ResultFailed) != 0 || v.scans(ResultSuccess) != 0 {
			t.Errorf("failed %v success %v, want no count for a cancelled attempt", v.scans(ResultFailed), v.scans(ResultSuccess))
		}
	})
}

// TestScanRowLock is Spec 3.4.3 (short transactions, lock_timeout 2 s) and
// 3.3.12 with M5 Q-82: each repository is marked and enqueued in its own
// short transaction with a lock_timeout, so a repository row that another
// transaction holds (an ingest) never keeps the rows of the other matched
// repositories locked; a lock timeout (55P03) is retried with backoff.
func TestScanRowLock(t *testing.T) {
	setup := func(t *testing.T) (*env, pgx.Tx) {
		v := newEnv(t)
		v.usage("acme/a", "npm", "lodash", "dependencies")
		v.usage("acme/b", "npm", "lodash", "dependencies")
		v.setWatermark("npm", fixtureWatermark, time.Now())
		v.fetch.exports["npm"] = osvtest.Load("npm").Zip()
		v.h.lockTimeout = 200 * time.Millisecond
		v.h.lockBackoff = 50 * time.Millisecond
		holder := dbtest.Conn(t, v.e.URL)
		tx, err := holder.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(context.Background(), `SELECT 1 FROM plumbline.repo WHERE id = $1 FOR UPDATE`, v.repos["acme/b"]); err != nil {
			t.Fatal(err)
		}
		return v, tx
	}
	t.Run("released during the retries", func(t *testing.T) {
		v, held := setup(t)
		v.h.lockAttempts = 40
		done := make(chan error, 1)
		go func() { done <- v.runFor(20 * time.Second) }()
		other := dbtest.Conn(t, v.e.URL)
		deadline := time.Now().Add(10 * time.Second)
		for v.countJobs(t, other, "acme/a") == 0 {
			if time.Now().After(deadline) {
				t.Fatal("the job of acme/a is not committed while the scan waits on acme/b: one transaction holds both")
			}
			time.Sleep(20 * time.Millisecond)
		}
		// The row of acme/a is free while the scan waits on acme/b.
		tx, err := other.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(context.Background(), `SET LOCAL lock_timeout = '100ms'`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(context.Background(), `SELECT 1 FROM plumbline.repo WHERE id = $1 FOR UPDATE`, v.repos["acme/a"]); err != nil {
			t.Errorf("the scan holds the row of acme/a while it waits on acme/b: %v", err)
		}
		_ = tx.Rollback(context.Background())
		_ = held.Rollback(context.Background())
		if err := <-done; err != nil {
			t.Fatalf("the scan must retry the lock timeout and succeed: %v", err)
		}
		if j := v.jobs(t); len(j) != 2 || v.scans(ResultSuccess) != 1 {
			t.Errorf("jobs %v, success %v", j, v.scans(ResultSuccess))
		}
	})
	t.Run("held beyond the retries", func(t *testing.T) {
		v, held := setup(t)
		defer func() { _ = held.Rollback(context.Background()) }()
		v.h.lockAttempts = 3
		err := v.runFor(20 * time.Second)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "55P03" {
			t.Fatalf("err = %v, want the lock timeout 55P03 after the retries", err)
		}
		var last time.Time
		v.e.Scan(`SELECT last_modified_seen FROM plumbline.remediate_ecosystem WHERE ecosystem = 'npm'`, nil, &last)
		if !last.Equal(fixtureWatermark) || v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen`) != 0 {
			t.Errorf("the failed ecosystem wrote its state: watermark %s", last)
		}
		if j := v.jobs(t); len(j) != 1 || j["acme/a"].repo == "" || v.scans(ResultFailed) != 1 {
			t.Errorf("jobs %v (want acme/a only), failed %v", j, v.scans(ResultFailed))
		}
	})
}

// runFor runs the scan with a deadline, so that a scan that waits on a
// row lock without a lock_timeout fails the test instead of hanging.
func (v *env) runFor(d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return v.h.Handle(ctx, tasks.Run{Task: &queue.Task{}})
}

func (v *env) countJobs(t *testing.T, c *pgx.Conn, repo string) int {
	t.Helper()
	var n int
	if err := c.QueryRow(context.Background(), `SELECT count(*) FROM plumbline.job WHERE repo_id = $1`, v.repos[repo]).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestScanModifiedNanoseconds is Spec 4.11.3 step 3 ("Skip an advisory
// whose ID and modified time are in remediate_advisory_seen") and 3.2.15
// ("the overlap never enqueues twice"): a modified time with nanoseconds
// is compared at the stored precision (microseconds), so a second run over
// the same export enqueues nothing and counts the record as seen.
func TestScanModifiedNanoseconds(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/web", "npm", "lodash", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.New().AddRecord(record("GHSA-nano-FIXTURE", "2026-12-20T00:00:00.123456789Z", "CRITICAL", [2]string{"npm", "lodash"})).Zip()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if _, ok := v.jobs(t)["acme/web"]; !ok {
		t.Fatal("the first run must enqueue acme/web")
	}
	// The remediate job ran and its ingest cleared the mark (Spec 7.6), so
	// the re-drive of step 8 has nothing to enqueue; a second match would.
	v.e.Exec(`DELETE FROM plumbline.job`)
	v.e.Exec(`UPDATE plumbline.repo SET vulnerable_at = NULL`)
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if j := v.jobs(t); len(j) != 0 {
		t.Errorf("the second run over the same export enqueued again: %v", j)
	}
	if l := v.ecoLog("npm"); !strings.Contains(l, "skippedSeen=1 ") {
		t.Errorf("the record must count as seen: %s", l)
	}
}

// TestScanNULRecord is Spec 4.11.3 "Data source" ("It skips a record that
// it cannot parse and counts it"; "A failed ecosystem does not stop the
// others"; ADR-013): a record with U+0000 in its ID is skipped and counted;
// the matching record of the same export still enqueues, and the seen set
// and the watermark are written.
func TestScanNULRecord(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/web", "npm", "lodash", "dependencies")
	v.setWatermark("npm", fixtureWatermark, fixtureWatermark)
	v.fetch.exports["npm"] = osvtest.New().
		AddRecord(record("X\x00Y", inWindow, "CRITICAL", [2]string{"npm", "lodash"})).
		AddRecord(record("GHSA-crit-FIXTURE", inWindow, "CRITICAL", [2]string{"npm", "lodash"})).Zip()
	if err := v.run(t); err != nil {
		t.Fatalf("a NUL id must not fail the ecosystem: %v", err)
	}
	if j, ok := v.jobs(t)["acme/web"]; !ok || j.triggerRef != "GHSA-crit-FIXTURE" {
		t.Errorf("jobs %v, want acme/web by GHSA-crit-FIXTURE", v.jobs(t))
	}
	var last time.Time
	v.e.Scan(`SELECT last_scan_at FROM plumbline.remediate_ecosystem WHERE ecosystem = 'npm'`, nil, &last)
	if last.Equal(fixtureWatermark) || v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen WHERE ecosystem = 'npm'`) != 1 {
		t.Errorf("the state of npm is not written: last_scan_at %s", last)
	}
	if l := v.ecoLog("npm"); !strings.Contains(l, "broken=1 ") {
		t.Errorf("the broken record must be counted: %s", l)
	}
}

// TestScanSeenPruneUnused is Spec 3.6.2 (remediate_advisory_seen rows older
// than the lookback plus 1 day are deleted) and 4.11.3 step 7 ("the delete
// never removes a row that a later run reads"): the expired rows of an
// ecosystem that the index no longer uses are deleted too; an in-use
// ecosystem that failed in the run keeps its rows (its next window reads
// them); younger rows stay.
func TestScanSeenPruneUnused(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/web", "npm", "lodash", "dependencies")
	v.usage("acme/py", "pypi", "foo_bar", "")
	for _, eco := range []string{"npm", "PyPI", "Maven"} {
		v.setWatermark(eco, fixtureWatermark, time.Now())
	}
	v.e.Exec(`INSERT INTO plumbline.remediate_advisory_seen VALUES
  ('Maven', 'MVN-OLD', now() - interval '60 days', now() - interval '30 days'),
  ('Maven', 'MVN-YOUNG', now() - interval '60 days', now() - interval '1 hour'),
  ('npm', 'NPM-OLD', now() - interval '60 days', now() - interval '30 days')`)
	v.fetch.exports["PyPI"] = osvtest.Load("PyPI").Zip()
	v.fetch.errs["npm"] = errors.New("depot-http answered 502")
	if err := v.run(t); err == nil {
		t.Fatal("the npm failure must fail the run")
	}
	for id, want := range map[string]int64{"MVN-OLD": 0, "MVN-YOUNG": 1, "NPM-OLD": 1} {
		if n := v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen WHERE advisory_id = $1`, id); n != want {
			t.Errorf("%s: %d rows, want %d", id, n, want)
		}
	}
}

// TestScanSeenRefresh is Spec 4.11.3 step 7: "Each advisory of the window
// gets a new seen time, so the delete never removes a row that a later run
// reads." An ecosystem whose watermark stands still (no newer advisory for
// more than 48 h, for example Hex or Hackage) keeps the same advisories in
// its window on each run. Their seen rows must get a new seen_at on each
// run, also when the run skips them as seen; else the prune of Spec 3.6.2
// deletes them, and the next run enqueues each matching repository again.
func TestScanSeenRefresh(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/web", "npm", "lodash", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.New().AddRecord(record("GHSA-seen-FIXTURE", inWindow, "CRITICAL", [2]string{"npm", "lodash"})).Zip()
	v.e.Exec(`INSERT INTO plumbline.remediate_advisory_seen VALUES ('npm', 'GHSA-seen-FIXTURE', $1::timestamptz, now() - interval '47 hours')`, inWindow)
	fresh := func(step string) {
		t.Helper()
		if n := v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen
 WHERE advisory_id = 'GHSA-seen-FIXTURE' AND modified = $1::timestamptz AND seen_at > now() - interval '1 minute'`, inWindow); n != 1 {
			t.Errorf("%s: the seen row of the advisory in the window has no new seen_at (rows with a fresh seen_at: %d, rows: %d)",
				step, n, v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen WHERE advisory_id = 'GHSA-seen-FIXTURE'`))
		}
	}
	noJob := func(step string) {
		t.Helper()
		if j := v.jobs(t); len(j) != 0 {
			t.Errorf("%s: the seen advisory enqueued again: %v", step, j)
		}
	}
	// Run 1: the advisory is seen (no job), and its row gets a new seen_at.
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	noJob("run 1")
	fresh("run 1")
	if l := v.ecoLog("npm"); !strings.Contains(l, "skippedSeen=1 ") {
		t.Errorf("run 1 must skip the advisory as seen: %s", l)
	}
	// Run 2 with the row older than the retention (48 h): the run reads it
	// as seen, and its refresh comes before the prune of the same
	// transaction, so the row stays.
	v.e.Exec(`UPDATE plumbline.remediate_advisory_seen SET seen_at = now() - interval '49 hours' WHERE advisory_id = 'GHSA-seen-FIXTURE'`)
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	noJob("run 2")
	fresh("run 2")
	// Run 3: the advisory is still seen; no second enqueue.
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	noJob("run 3")
	if v.scans(ResultSuccess) != 3 {
		t.Errorf("success %v, want 3", v.scans(ResultSuccess))
	}
}

// changingStore is the package index of the scan with one change of the
// database right after the first MatchByName call that returns a usage of
// datasource npm: the change falls between the match (step 5) and the
// enqueue (step 6) of the ecosystem npm. The ecosystems are scanned in byte
// order (Go, PyPI, crates.io, npm): a change at an earlier call would land
// before the npm match, and the match would already leave the repository
// out.
type changingStore struct {
	pkgindex.Store
	once   sync.Once
	change func()
}

func (s *changingStore) MatchByName(ctx context.Context, q pkgindex.Querier, keys []pkgindex.NameKey) ([]pkgindex.NameMatch, error) {
	ms, err := s.Store.MatchByName(ctx, q, keys)
	if err == nil && slices.ContainsFunc(ms, func(m pkgindex.NameMatch) bool { return m.Datasource == "npm" }) {
		s.once.Do(s.change)
	}
	return ms, err
}

// TestScanEligibilityRecheck is Spec 4.11.3 step 5 ("Skip a repository of a
// suspended or removed organization (Section 7.7)") with Spec 4.7.2 (an
// enqueue needs an enabled repository in an organization that is not
// suspended): the queue upsert checks nothing, so the enqueue transaction
// checks the filter of the match again (markSQL). A repository whose state
// changes between the match and its enqueue (for example App Sync during a
// long catch-up) gets no job and no vulnerable_at. Each case changes one
// item of the filter; the other matched repositories, also those of the
// ecosystem PyPI that the scan reads before npm, are still enqueued.
func TestScanEligibilityRecheck(t *testing.T) {
	cases := []struct{ name, repo, change string }{
		{"repository disabled", "acme/ax", `UPDATE plumbline.repo SET enabled = false, disabled_reason = 'filter' WHERE full_name = 'acme/ax'`},
		{"repository removed", "acme/ax", `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE full_name = 'acme/ax'`},
		{"organization suspended", "beta/web", `UPDATE plumbline.org SET suspended = true WHERE name = 'beta'`},
		{"organization disabled", "beta/web", `UPDATE plumbline.org SET enabled = false WHERE name = 'beta'`},
		{"organization removed", "beta/web", `UPDATE plumbline.org SET removed_at = now() WHERE name = 'beta'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := newEnv(t)
			v.usage("acme/web", "npm", "lodash", "dependencies") // CRITICAL
			v.usage("acme/ax", "npm", "axios", "dependencies")   // HIGH
			v.usage("beta/web", "npm", "lodash", "dependencies") // CRITICAL meets the CRITICAL of beta
			v.usage("acme/py", "pypi", "foo_bar", "")            // PyPI HIGH, scanned before npm
			for _, eco := range []string{"npm", "PyPI"} {
				v.setWatermark(eco, fixtureWatermark, time.Now())
				v.fetch.exports[eco] = osvtest.Load(eco).Zip()
			}
			changed := false
			v.h.o.Store = &changingStore{Store: v.h.o.Store, change: func() { v.e.Exec(c.change); changed = true }}
			if err := v.run(t); err != nil {
				t.Fatal(err)
			}
			if !changed {
				t.Fatal("the change after the npm match did not run")
			}
			jobs := v.jobs(t)
			for _, repo := range []string{"acme/web", "acme/ax", "beta/web", "acme/py"} {
				_, job := jobs[repo]
				marked := v.e.Int(`SELECT count(*) FROM plumbline.repo WHERE full_name = $1 AND vulnerable_at IS NOT NULL`, repo) == 1
				if repo == c.repo {
					if job || marked {
						t.Errorf("%s changed after the match: job %v, vulnerable_at set %v; want neither", repo, job, marked)
					}
					continue
				}
				if !job || !marked {
					t.Errorf("%s: job %v, vulnerable_at set %v; want both", repo, job, marked)
				}
			}
		})
	}
}

// TestScanResults is Spec 4.11.3 ("A run with no ecosystem in use counts
// as success"; "A first scan does not fetch the export") and Spec 10.4 /
// M5 Q-79 (success covers a mix of first and normal scans; first-scan only
// if each scanned ecosystem was a first scan).
func TestScanResults(t *testing.T) {
	t.Run("no ecosystem in use", func(t *testing.T) {
		for _, docker := range []bool{false, true} {
			v := newEnv(t)
			if docker {
				v.usage("acme/docker", "docker", "lodash", "")
			}
			if err := v.run(t); err != nil {
				t.Fatal(err)
			}
			if v.scans(ResultSuccess) != 1 || v.scans(ResultFirstScan) != 0 || len(v.fetch.calls) != 0 ||
				v.e.Int(`SELECT count(*) FROM plumbline.remediate_ecosystem`) != 0 {
				t.Errorf("docker %v: success %v first-scan %v fetches %v", docker, v.scans(ResultSuccess), v.scans(ResultFirstScan), v.fetch.calls)
			}
		}
	})
	for _, c := range []struct{ normal, first string }{{"npm", "PyPI"}, {"PyPI", "npm"}} {
		t.Run(c.normal+" normal, "+c.first+" first", func(t *testing.T) {
			v := newEnv(t)
			v.usage("acme/web", "npm", "lodash", "dependencies")
			v.usage("acme/py", "pypi", "foo_bar", "")
			v.setWatermark(c.normal, fixtureWatermark, time.Now())
			v.fetch.exports[c.normal] = osvtest.Load(c.normal).Zip()
			if err := v.run(t); err != nil {
				t.Fatal(err)
			}
			if v.scans(ResultSuccess) != 1 || v.scans(ResultFirstScan) != 0 {
				t.Errorf("success %v first-scan %v, want success for a mixed run", v.scans(ResultSuccess), v.scans(ResultFirstScan))
			}
			if v.e.Int(`SELECT count(*) FROM plumbline.remediate_ecosystem WHERE ecosystem = $1`, c.first) != 1 {
				t.Errorf("no watermark row for the first scan of %s", c.first)
			}
			if strings.Join(v.fetch.calls, ",") != c.normal {
				t.Errorf("fetches %v, want only %s", v.fetch.calls, c.normal)
			}
		})
	}
}

// failingQueue fails the enqueue call number failAt (1-based) while on.
type failingQueue struct {
	inner  Enqueuer
	mu     sync.Mutex
	calls  int
	failAt int
}

func (f *failingQueue) Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error) {
	f.mu.Lock()
	f.calls++
	fail := f.calls == f.failAt
	f.mu.Unlock()
	if fail {
		return queue.EnqueueResult{}, errors.New("injected enqueue failure")
	}
	return f.inner.Enqueue(ctx, tx, r)
}

// TestScanStateInLastTransaction is Spec 4.11.3 step 7: the seen set and
// the watermark are written in the transaction of the last enqueue. When
// the enqueue of repository 501 of 1001 fails, the watermark keeps its
// stored value and the seen set stays empty, so the retry reads the same
// window and enqueues every repository.
func TestScanStateInLastTransaction(t *testing.T) {
	v := newEnv(t)
	acme := v.org("acme")
	v.e.Exec(`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name)
SELECT $1, 'repo:acme/r' || g, 'acme/r' || g, 'r' || g FROM generate_series(1, 1001) g`, acme)
	v.e.Exec(`INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource)
SELECT id, gen_random_uuid(), 'main', 'package.json', 'npm', 'lodash', 'npm' FROM plumbline.repo WHERE org_id = $1`, acme)
	v.setWatermark("npm", fixtureWatermark, fixtureWatermark)
	v.fetch.exports["npm"] = osvtest.Load("npm").Zip()
	fq := &failingQueue{inner: v.h.o.Queue, failAt: 501}
	v.h.o.Queue = fq
	if err := v.run(t); err == nil {
		t.Fatal("the injected failure must fail the run")
	}
	var wm, last time.Time
	v.e.Scan(`SELECT last_modified_seen, last_scan_at FROM plumbline.remediate_ecosystem WHERE ecosystem = 'npm'`, nil, &wm, &last)
	if !wm.Equal(fixtureWatermark) || !last.Equal(fixtureWatermark) || v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen`) != 0 {
		t.Fatalf("a failed enqueue wrote the state: watermark %s, last_scan_at %s", wm, last)
	}
	fq.failAt = 0
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if n := v.e.Int(`SELECT count(*) FROM plumbline.job WHERE reason = 'remediate'`); n != 1001 {
		t.Errorf("remediate jobs %d, want 1001", n)
	}
	v.e.Scan(`SELECT last_scan_at FROM plumbline.remediate_ecosystem WHERE ecosystem = 'npm'`, nil, &last)
	if last.Equal(fixtureWatermark) || v.e.Int(`SELECT count(*) FROM plumbline.remediate_advisory_seen`) == 0 {
		t.Error("the retry must write the state")
	}
}

// TestScanMatchBatches is Spec 4.11.3 ("The match queries the index in
// batches ..., so a large window never drops a name"; M5 Q-73): a window
// with more distinct names than MatchBatch enqueues the repository of each
// name.
func TestScanMatchBatches(t *testing.T) {
	const n = MatchBatch + 100
	v := newEnv(t)
	acme := v.org("acme")
	v.e.Exec(`INSERT INTO plumbline.repo (org_id, platform_key, full_name, name)
SELECT $1, 'repo:acme/n' || g, 'acme/n' || g, 'n' || g FROM generate_series(1, $2::int) g`, acme, n)
	v.e.Exec(`INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name, datasource)
SELECT id, gen_random_uuid(), 'main', 'package.json', 'npm', 'pkg-' || substr(name, 2), 'npm' FROM plumbline.repo WHERE org_id = $1`, acme)
	v.setWatermark("npm", fixtureWatermark, time.Now())
	exp := osvtest.New()
	for i := 1; i <= n; i++ {
		exp.AddRecord(record(fmt.Sprintf("GHSA-batch-%04d", i), inWindow, "CRITICAL", [2]string{"npm", fmt.Sprintf("pkg-%d", i)}))
	}
	v.fetch.exports["npm"] = exp.Zip()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	if got := v.e.Int(`SELECT count(*) FROM plumbline.job WHERE reason = 'remediate'`); got != n {
		t.Errorf("remediate jobs %d, want %d (one for each name)", got, n)
	}
}

// TestScanTenantSpread is Spec 4.11.2 ("The spread of a tenant replaces
// the global spread as the enqueue delay of the repositories of that
// tenant"; plan RM-4): the delay limit is the spread of the tenant of the
// organization, else the global spread.
func TestScanTenantSpread(t *testing.T) {
	v := newEnv(t)
	v.delay = 24 * time.Hour // Jitter returns the limit itself
	spread := time.Minute
	v.cfg.Tenants[0].Remediate = &config.TenantRemediate{Spread: &spread}
	v.cfg.Tenants = append(v.cfg.Tenants, config.Tenant{ID: "t3", Orgs: []string{"gam"}})
	v.usage("acme/web", "npm", "lodash", "dependencies")
	v.usage("gam/web", "npm", "lodash", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.Load("npm").Zip()
	start := time.Now()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	j := v.jobs(t)
	for repo, want := range map[string]time.Duration{"acme/web": time.Minute, "gam/web": 10 * time.Minute} {
		nb := j[repo].notBefore
		if nb.Before(start.Add(want-5*time.Second)) || nb.After(time.Now().Add(want+5*time.Second)) {
			t.Errorf("%s: not_before %s, want now + %s", repo, nb, want)
		}
	}
	if len(v.limits) != 2 || !((v.limits[0] == time.Minute && v.limits[1] == 10*time.Minute) || (v.limits[1] == time.Minute && v.limits[0] == 10*time.Minute)) {
		t.Errorf("spread limits %v, want 1m (tenant t1) and 10m (global)", v.limits)
	}
}

// TestScanTriggerRef is Spec 4.11.3 "Fields of the enqueue" (M5 Q-80):
// trigger_ref is the ID of the first matching advisory in archive order,
// across the packages of a repository and among the advisories of one
// package (an advisory below the minimum does not count); each repository
// gets one job.
func TestScanTriggerRef(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/two", "npm", "p1", "dependencies")
	v.usage("acme/two", "npm", "p2", "dependencies")
	v.usage("acme/one", "npm", "p3", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.New().
		AddRecord(record("GHSA-ref-1", inWindow, "HIGH", [2]string{"npm", "p2"})).
		AddRecord(record("GHSA-ref-2", inWindow, "CRITICAL", [2]string{"npm", "p1"})).
		AddRecord(record("GHSA-ref-3m", inWindow, "MODERATE", [2]string{"npm", "p3"})).
		AddRecord(record("GHSA-ref-4", inWindow, "HIGH", [2]string{"npm", "p3"})).
		AddRecord(record("GHSA-ref-5", inWindow, "CRITICAL", [2]string{"npm", "p3"})).Zip()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	j := v.jobs(t)
	if j["acme/two"].triggerRef != "GHSA-ref-1" || j["acme/one"].triggerRef != "GHSA-ref-4" {
		t.Errorf("trigger_ref acme/two %q (want GHSA-ref-1), acme/one %q (want GHSA-ref-4)", j["acme/two"].triggerRef, j["acme/one"].triggerRef)
	}
	if n := v.e.Int(`SELECT count(*) FROM plumbline.job WHERE reason = 'remediate'`); n != 2 {
		t.Errorf("%d jobs, want one for each repository", n)
	}
}

// TestScanEcosystemFilter is Spec 4.11.3 step 5 and 4.11.6 (M5 Q-76): the
// scan matches affected[].package.ecosystem: an entry of the ecosystem of
// the export or of a sub-ecosystem (<ECOSYSTEM>:sub) matches; an entry of
// another ecosystem in the same record does not.
func TestScanEcosystemFilter(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/req", "npm", "requests", "dependencies")
	v.usage("acme/foo", "npm", "foo", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	v.fetch.exports["npm"] = osvtest.New().
		AddRecord(record("GHSA-eco-1", inWindow, "CRITICAL", [2]string{"PyPI", "requests"}, [2]string{"npm:sub", "foo"})).Zip()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	j := v.jobs(t)
	if _, ok := j["acme/foo"]; !ok {
		t.Error("the sub-ecosystem entry npm:sub must match acme/foo")
	}
	if _, ok := j["acme/req"]; ok {
		t.Error("the PyPI entry of an npm record must not match acme/req")
	}
}

// TestScanWithdrawnFalsy is Spec 4.11.3 step 3 ("Skip `withdrawn`
// advisories") with the rule of the CLI (vulnerabilities.ts L252, the
// JavaScript truth of the value) and Spec 4.11.5 ("a miss is not" safe): an
// advisory whose withdrawn member is false or 0 is live for the CLI, so the
// scan matches and enqueues it; an advisory with a withdrawn time is
// skipped and counted.
func TestScanWithdrawnFalsy(t *testing.T) {
	v := newEnv(t)
	v.usage("acme/qs", "npm", "qs", "dependencies")
	v.usage("acme/zero", "npm", "zero", "dependencies")
	v.usage("acme/gone", "npm", "gone", "dependencies")
	v.setWatermark("npm", fixtureWatermark, time.Now())
	falsy := record("GHSA-aaaa-bbbb-cccc", inWindow, "HIGH", [2]string{"npm", "qs"})
	falsy["withdrawn"] = false
	zero := record("GHSA-aaaa-bbbb-dddd", inWindow, "HIGH", [2]string{"npm", "zero"})
	zero["withdrawn"] = 0
	gone := record("GHSA-aaaa-bbbb-eeee", inWindow, "HIGH", [2]string{"npm", "gone"})
	gone["withdrawn"] = "2026-12-21T00:00:00Z"
	v.fetch.exports["npm"] = osvtest.New().AddRecord(falsy).AddRecord(zero).AddRecord(gone).Zip()
	if err := v.run(t); err != nil {
		t.Fatal(err)
	}
	j := v.jobs(t)
	if j["acme/qs"].triggerRef != "GHSA-aaaa-bbbb-cccc" || j["acme/zero"].triggerRef != "GHSA-aaaa-bbbb-dddd" {
		t.Errorf("jobs %v: withdrawn false and 0 are falsy, so both advisories must enqueue", j)
	}
	if _, ok := j["acme/gone"]; ok {
		t.Errorf("jobs %v: the advisory with a withdrawn time must be skipped", j)
	}
	if l := v.ecoLog("npm"); !strings.Contains(l, "skippedWithdrawn=1 ") {
		t.Errorf("task log %q: want skippedWithdrawn=1", l)
	}
}
