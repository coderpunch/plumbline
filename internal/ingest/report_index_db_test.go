package ingest

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// captureIndexer records the input of step 8.
type captureIndexer struct{ got []pkgindex.IndexInput }

func (c *captureIndexer) Index(_ context.Context, _ pgx.Tx, in pkgindex.IndexInput) error {
	c.got = append(c.got, in)
	return nil
}

// Spec 7.6 step 8 and Spec 7.7 "Index writes" (plan F item 7): the
// ReportWriter calls the index writer in the transaction of step 4 with the
// facts of the attempt, the base branch of the report, the checked report
// branches and the report packageFiles.
func TestReportStep8Input(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	idx := &captureIndexer{}
	e.rw.packages = idx
	j := e.fixtureJob(t)
	if err := e.g.Run(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if len(idx.got) != 1 {
		t.Fatalf("%d index calls, want 1", len(idx.got))
	}
	in := idx.got[0]
	if in.RepoID != j.RepoID || in.JobID != j.ID || in.Attempt != 1 || in.Pool == "" || in.DryRun ||
		in.ExitCode == nil || *in.ExitCode != 0 || in.CLIResult == nil || *in.CLIResult != "done" || in.Now.IsZero() {
		t.Fatalf("index input %+v", in)
	}
	// The base branch is the first key of the cache scan with package
	// files (Spec 7.6 "Repository report"): main of {develop,main}.
	if in.BaseBranch != "main" {
		t.Errorf("base branch %q, want main", in.BaseBranch)
	}
	if b, ok := in.Branches["renovate/lodash-4.x"]; !ok || b.PRNumber == nil || *b.PRNumber != 40 || b.Result != "already-existed" {
		t.Errorf("branch renovate/lodash-4.x: %+v", b)
	}
	if len(in.Branches) == 0 {
		t.Error("no branches")
	}
	// The decoded report entry in the order of the document (Spec 10.2.5:
	// no copy of it as JSON text).
	files := map[string]any{}
	for _, mf := range in.PackageFiles {
		files[mf.Manager] = mf.Files
	}
	npm, _ := files["npm"].([]any)
	if len(npm) == 0 || files["dockerfile"] == nil {
		t.Fatalf("packageFiles %+v", in.PackageFiles)
	}
	if pf, ok := npm[0].(pkgindex.Object); !ok {
		t.Errorf("package file %T is not a pkgindex.Object", npm[0])
	} else if v, _ := pf.Get("packageFile"); v != "package.json" {
		t.Errorf("packageFile %v", v)
	}
}

// indexerConfig turns on the conditions of Spec 7.7 "Index writes" for the
// real index writer: api.enableReporting, api.betaPackagesEnabled and
// pools[].packageIndex of the pool default of the fixture job.
func indexerConfig() *config.Config {
	cfg := reportConfig()
	cfg.API = config.API{EnableReporting: true, BetaPackagesEnabled: true}
	cfg.Pools[0].PackageIndex = true
	return cfg
}

// usageJobs returns the job_id of each package_usage row of the repository
// and the number of rows of each.
func (e *renv) usageJobs(t *testing.T, repoID int64) map[uuid.UUID]int {
	t.Helper()
	rows, err := e.Admin.Query(context.Background(), `SELECT job_id, count(*) FROM plumbline.package_usage
 WHERE repo_id = $1 GROUP BY job_id`, repoID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[uuid.UUID]int{}
	for rows.Next() {
		var (
			id uuid.UUID
			n  int
		)
		if err := rows.Scan(&id, &n); err != nil {
			t.Fatal(err)
		}
		out[id] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Spec 7.7 "Index writes" (M5 C-15): "A dry-run attempt writes the index.
// Section 7.6 limits a dry-run attempt only for step 5 and the
// vulnerable_at clear." The ReportWriter calls step 8 for a dry-run attempt
// (job_attempt.dry_run) with the base branch and the packageFiles of the
// report, while step 5 writes no pull_request rows; the real index writer
// then stores the usages of the report.
func TestReportStep8DryRun(t *testing.T) {
	t.Run("index input", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		idx := &captureIndexer{}
		e.rw.packages = idx
		j := e.fixtureJob(t)
		e.Exec(t, `UPDATE plumbline.job_attempt SET dry_run = true WHERE job_id = $1`, j.ID)
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if len(idx.got) != 1 {
			t.Fatalf("%d index calls for a dry-run attempt, want 1", len(idx.got))
		}
		in := idx.got[0]
		if !in.DryRun || in.BaseBranch != "main" || in.PackageFiles == nil || in.JobID != j.ID {
			t.Errorf("index input of a dry-run attempt: dry run %v, base branch %q, packageFiles %d bytes, job %s",
				in.DryRun, in.BaseBranch, len(in.PackageFiles), in.JobID)
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.pull_request WHERE repo_id = $1`, j.RepoID); n != 0 {
			t.Errorf("step 5 of a dry-run attempt wrote %d pull_request rows", n)
		}
	})
	t.Run("real index writer", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		e.rw.packages = pkgindex.NewIndexer(pkgindex.Options{Config: indexerConfig(), Log: e.rw.log})
		j := e.fixtureJob(t)
		e.Exec(t, `UPDATE plumbline.job_attempt SET dry_run = true WHERE job_id = $1`, j.ID)
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		got := e.usageJobs(t, j.RepoID)
		if len(got) != 1 || got[j.ID] == 0 {
			t.Errorf("package_usage rows by job after a dry-run attempt: %v, want rows of %s (%s)", got, j.ID, e.logs)
		}
	})
}

// Spec 7.7 "Index writes": "Step 8 has the gate of steps 5 to 7 ... Thus a
// late ingest never replaces the index of a newer job" (Spec 7.6 "Ingest
// steps", ADR-039, M5 Q-14). An attempt that is not the newest attempt of
// its job, and an attempt older than a report of another job of the
// repository, do not call the index writer; without the newer report, the
// same attempt calls it once (the control).
func TestReportStep8Gate(t *testing.T) {
	t.Run("older attempt", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		idx := &captureIndexer{}
		e.rw.packages = idx
		j := e.fixtureJob(t)
		e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 2, $2, $3, 2, 'default', 'main', 'k2')`, j.ID, j.RepoID, j.ClaimedAt.Add(time.Hour))
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if len(idx.got) != 0 {
			t.Errorf("an older attempt called the index writer %d times", len(idx.got))
		}
	})
	t.Run("later job with a report", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		idx := &captureIndexer{}
		e.rw.packages = idx
		j := e.fixtureJob(t)
		later := e.laterJob(t, j)
		// Control: without a report, the later job does not gate.
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if len(idx.got) != 1 {
			t.Fatalf("%d index calls without a newer report, want 1", len(idx.got))
		}
		e.Exec(t, `UPDATE plumbline.job_result SET report_present = true WHERE job_id = $1`, later)
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if len(idx.got) != 1 {
			t.Errorf("an attempt older than a report of another job called the index writer (%d calls)", len(idx.got))
		}
	})
	t.Run("real index writer keeps the newer index", func(t *testing.T) {
		e := newReportEnv(t, reportConfig())
		e.rw.packages = pkgindex.NewIndexer(pkgindex.Options{Config: indexerConfig(), Log: e.rw.log})
		j := e.fixtureJob(t)
		later := e.laterJob(t, j)
		e.Exec(t, `UPDATE plumbline.job_result SET report_present = true WHERE job_id = $1`, later)
		for _, name := range []string{"newer-a", "newer-b"} {
			e.Exec(t, `INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name,
       datasource, registry_url) VALUES ($1, $2, 'main', 'package.json', 'npm', $3, 'npm', $4)`,
				j.RepoID, later, name, pkgindex.UnknownRegistry)
		}
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if got := e.usageJobs(t, j.RepoID); len(got) != 1 || got[later] != 2 {
			t.Errorf("a late ingest changed the index of the newer job: rows by job %v, want 2 of %s", got, later)
		}
		if n := e.Int(t, `SELECT count(*) FROM plumbline.package_usage WHERE repo_id = $1 AND package_name IN ('newer-a', 'newer-b')`,
			j.RepoID); n != 2 {
			t.Errorf("%d rows of the newer job are left, want 2", n)
		}
		// Control: without the newer report, the same ingest replaces the
		// rows with the usages of its report.
		e.Exec(t, `UPDATE plumbline.job_result SET report_present = false WHERE job_id = $1`, later)
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		if got := e.usageJobs(t, j.RepoID); len(got) != 1 || got[j.ID] == 0 {
			t.Errorf("rows by job after the control ingest: %v, want rows of %s only (%s)", got, j.ID, e.logs)
		}
	})
}

// laterJob adds a finished job of the repository of j with an attempt
// claimed one hour after j and a job_result row without a report. It
// returns the job id.
func (e *renv) laterJob(t *testing.T, j logstoretest.Job) uuid.UUID {
	t.Helper()
	later := uuid.New()
	e.Exec(t, `INSERT INTO plumbline.job_attempt (job_id, attempt, repo_id, claimed_at, claimed_epoch, pool, queue_name, log_key)
VALUES ($1, 1, $2, $3, 2, 'default', 'main', 'k3')`, later, j.RepoID, j.ClaimedAt.Add(time.Hour))
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, report_present) VALUES ($1, 1, $2, false)`,
		later, j.RepoID)
	// Each attempt belongs to a job of the table job or job_history.
	e.Exec(t, `INSERT INTO plumbline.job_history (id, repo_id, reason, priority, added_at, claimed_at, attempts, outcome, termination)
VALUES ($1, $2, 'hourly', 10, $3, $3, 1, 'success', 'success')`, later, j.RepoID, j.ClaimedAt.Add(time.Hour))
	return later
}

// Spec 7.7 "Index writes": "A report without packageFiles (absent, null,
// or above the limit of the ingest) writes nothing, and the rows stay. A
// packageFiles value that is not a JSON object also writes nothing, with a
// warning." Spec 10.2.5 and ADR-037: step 8 maps the decoded report entry
// without a copy of it as JSON text, so a packageFiles within a report of
// the limit always reaches step 8, also when its strings grow as JSON
// (each byte of invalid UTF-8 becomes U+FFFD, 3 bytes).
func TestReportStep8PackageFiles(t *testing.T) {
	const reportMax = 64 << 10
	// Four strings, so that no decoded string is above MaxStringBytes,
	// which the decoder cuts (Spec 7.6 step 2); 50000 bytes 0xff are
	// 150000 bytes as JSON, above two times the report limit.
	part := `"` + strings.Repeat("\xff", 50000/4) + `"`
	grown := `{"npm":[{"packageFile":"package.json","x":[` + strings.Join([]string{part, part, part, part}, ",") +
		`],"deps":[{"depName":"lodash","datasource":"npm"}]}]}`
	for _, c := range []struct {
		name         string
		packageFiles string
		given        bool
		warning      string
	}{
		{"strings that grow as JSON", grown, true, ""},
		{"not an object", `[{"packageFile":"package.json"}]`, false, "packageFiles of the report is not a JSON object"},
		{"a string", `"x"`, false, "packageFiles of the report is not a JSON object"},
		{"null", `null`, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newReportEnvWith(t, reportConfig(), func(o *Options) { o.ReportMaxBytes = reportMax })
			idx := &captureIndexer{}
			e.rw.packages = idx
			j := e.ActiveJob(t, fixtureRepo)
			e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported) VALUES ($1, 1, $2, 0)`,
				j.ID, j.RepoID)
			report := `{"repositories":{"` + fixtureRepo + `":{"status":"activated","packageFiles":` + c.packageFiles + `}}}`
			if len(report) > reportMax {
				t.Fatalf("the report has %d bytes, above the report limit %d", len(report), reportMax)
			}
			e.upload(t, j, logstore.KindReport, report)
			if err := e.g.Run(context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
			if len(idx.got) != 1 {
				t.Fatalf("%d index calls, want 1 (%s)", len(idx.got), e.logs)
			}
			if got := idx.got[0].PackageFiles != nil; got != c.given {
				t.Errorf("packageFiles given %v, want %v (%s)", got, c.given, e.logs)
			}
			if c.given && (len(idx.got[0].PackageFiles) != 1 || idx.got[0].PackageFiles[0].Manager != "npm") {
				t.Errorf("packageFiles %+v", idx.got[0].PackageFiles)
			}
			if c.warning != "" && !strings.Contains(e.logs.String(), c.warning) {
				t.Errorf("no warning %q (%s)", c.warning, e.logs)
			}
		})
	}
}

// TestIndexInputManagers checks the cap of the managers that step 8 reads
// (Spec 7.7 "Index writes", ADR-040). Their list is outside the report
// memory budget: an entry in its limit of 64 MiB can have 1048576 members in
// packageFiles, which gave a list of 32 MiB.
func TestIndexInputManagers(t *testing.T) {
	for _, n := range []int{0, pkgindex.MaxManagers, pkgindex.MaxManagers + 1, 1 << 20} {
		managers := make(Object, n)
		for i := range managers {
			managers[i] = Member{Key: "m"}
		}
		if n > 1000 {
			managers[999].Key, managers[1000].Key = "last", "above"
		}
		var ws warnings
		before := heapAlloc()
		idx := indexInput(Input{Report: Object{{Key: "packageFiles", Value: managers}}}, meta{}, "main", nil, ws.add)
		size := heapAlloc() - before
		t.Logf("%d managers: a list of %d, %d KiB", n, len(idx.PackageFiles), size>>10)
		if want := min(n, 1000); idx.PackageFiles == nil || len(idx.PackageFiles) != want {
			t.Errorf("%d managers: a list of %d, want %d", n, len(idx.PackageFiles), want)
		}
		if n > 1000 && idx.PackageFiles[999].Manager != "last" {
			t.Errorf("the last manager is %q", idx.PackageFiles[999].Manager)
		}
		if above := n > 1000; len(ws.kinds) != 0 != above {
			t.Errorf("%d managers: warnings %q", n, ws.kinds)
		}
		if size > 128<<10 {
			t.Errorf("%d managers: the index input has %d KiB outside the budget", n, size>>10)
		}
		runtime.KeepAlive(managers)
		runtime.KeepAlive(idx)
	}
}

// indexJob adds an active job of the fixture repository with exit code 0,
// the debug log of the fixtures (cli_result done) and a report whose entry
// has the members of entry. cache is the payload of the stored repository
// cache, or "" for none.
func (e *renv) indexJob(t *testing.T, entry, cache string) logstoretest.Job {
	t.Helper()
	j := e.ActiveJob(t, fixtureRepo)
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported) VALUES ($1, 1, $2, 0)`,
		j.ID, j.RepoID)
	e.upload(t, j, logstore.KindReport, `{"repositories":{"`+fixtureRepo+`":{"status":"activated"`+entry+`}}}`)
	e.upload(t, j, logstore.KindDebugLog, string(readFixture(t, "log.ndjson")))
	if cache != "" {
		e.storeCache(t, j.RepoID, 1, j.ID, generateCache(t, []byte(cache)))
	}
	return j
}

// Spec 7.7 "Index writes" (M5 Q-15): "Without a base branch (no valid cache
// scan key and no valid report defaultBranch), the writer writes nothing",
// and "A base branch that fails the branch check of Section 7.6 counts as no
// base branch". The base branch of the index is the base branch of the
// report of Spec 7.6 (the first scan key with package files) if it passes
// the branch check. If no scan key has package files, it is the first scan
// key that passes the check, else the valid report defaultBranch. A scan
// key that fails the check, and more than MaxBaseBranches keys, fail only
// the list of repo.effective_base_branches. Steps 6 and 7 keep the reading
// of Spec 7.6: the deps of the dashboard have the base branch of the report
// only when the list of the scan keys passes its check.
func TestReportStep8BaseBranch(t *testing.T) {
	filled := `{"packageFiles":{"npm":[{"packageFile":"package.json"}]}}`
	emptyKeys := func(n int) string {
		keys := make([]string, n)
		for i := range keys {
			keys[i] = fmt.Sprintf(`"b%d":{"packageFiles":{}}`, i)
		}
		return strings.Join(keys, ",")
	}
	for _, c := range []struct {
		name          string
		cache         string // payload of the repository cache; "" is none
		defaultBranch string // JSON value of the report defaultBranch; "" is absent
		want          string // IndexInput.BaseBranch
		dashboard     string // the keys of the dashboard deps (Spec 7.6, unchanged)
	}{
		{"no repository cache", "", `"main"`, "main", "main"},
		{"cache without scan", `{"branches":[]}`, `"main"`, "main", "main"},
		{"first scan key with package files", `{"scan":{"develop":{"packageFiles":{}},"main":` + filled + `}}`, `"trunk"`, "main", "main"},
		{"scan keys without package files", `{"scan":{"main":{"packageFiles":{}}}}`, `"main"`, "main", ""},
		{"scan keys without package files, no defaultBranch", `{"scan":{"main":{"packageFiles":{}}}}`, "", "main", ""},
		{"first valid scan key before defaultBranch", `{"scan":{"release":{"packageFiles":{}},"main":{}}}`, `"main"`, "release", ""},
		{"scan without keys", `{"scan":{}}`, `"main"`, "main", ""},
		{"scan key without package files fails the branch check", `{"scan":{"bad..x":{"packageFiles":{}},"main":{}}}`, "", "main", ""},
		{"later scan key fails the branch check", `{"scan":{"main":` + filled + `,"bad..x":{}}}`, `"trunk"`, "main", ""},
		{"base branch of the report fails the branch check", `{"scan":{"bad..x":` + filled + `,"main":{}}}`, `"main"`, "", ""},
		{"base branch of the report is the empty key", `{"scan":{"":` + filled + `,"main":` + filled + `}}`, `"main"`, "", ""},
		{"more than 100 keys, package files in the cap", `{"scan":{"first":` + filled + `,` + emptyKeys(150) + `}}`, `"main"`, "first", ""},
		{"more than 100 keys, package files above the cap", `{"scan":{` + emptyKeys(MaxBaseBranches+1) + `,"late":` + filled + `}}`, `"main"`, "late", ""},
		{"no valid scan key and no defaultBranch", `{"scan":{"bad..x":{}}}`, "", "", ""},
		{"no repository cache, defaultBranch fails the branch check", "", `"bad..x"`, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newReportEnv(t, reportConfig())
			idx := &captureIndexer{}
			e.rw.packages = idx
			entry := `,"packageFiles":{"npm":[{"packageFile":"package.json","deps":[{"depName":"lodash","datasource":"npm"}]}]}`
			if c.defaultBranch != "" {
				entry += `,"defaultBranch":` + c.defaultBranch
			}
			j := e.indexJob(t, entry, c.cache)
			if err := e.g.Run(context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
			if len(idx.got) != 1 {
				t.Fatalf("%d index calls, want 1 (%s)", len(idx.got), e.logs)
			}
			if got := idx.got[0].BaseBranch; got != c.want {
				t.Errorf("base branch of the index %q, want %q (%s)", got, c.want, e.logs)
			}
			if got := e.text(t, `SELECT coalesce(string_agg(k, ',' ORDER BY k), '') FROM plumbline.repo_report rr,
       jsonb_object_keys(rr.dashboard->'deps') AS k WHERE rr.repo_id = $1`, j.RepoID); got != c.dashboard {
				t.Errorf("deps of the dashboard have the base branches %q, want %q", got, c.dashboard)
			}
		})
	}
}

// Spec 7.7 "Index writes": "An empty object deletes the rows of the
// repository." The owner removes the last manifest of a repository: the
// next job has a repository cache whose scan keys all have an empty
// packageFiles, and a report packageFiles {}. A valid scan key, or a valid
// report defaultBranch, is a base branch (M5 Q-15), so the write deletes
// the rows of the last indexed scan; without a valid one the rows stay.
func TestReportStep8EmptyPackageFiles(t *testing.T) {
	for _, c := range []struct {
		name, entry, cache string
		left               int64
	}{
		{"scan keys without package files", `,"defaultBranch":"main","packageFiles":{}`,
			`{"scan":{"main":{"packageFiles":{}}}}`, 0},
		{"scan keys without package files, no defaultBranch", `,"packageFiles":{}`,
			`{"scan":{"develop":{"packageFiles":{}},"main":{"packageFiles":{}}}}`, 0},
		{"scan without keys", `,"defaultBranch":"main","packageFiles":{}`, `{"scan":{}}`, 0},
		{"no base branch", `,"packageFiles":{}`, `{"scan":{"bad..x":{"packageFiles":{}}}}`, 1},
		// Spec 7.6: the first scan key with package files is the base
		// branch of the report, also the key "", which fails the branch
		// check (Spec 7.7). The later valid key does not count.
		{"base branch of the report is the empty key", `,"defaultBranch":"main","packageFiles":{}`,
			`{"scan":{"":{"packageFiles":{"npm":[{}]}},"main":{"packageFiles":{}}}}`, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newReportEnv(t, reportConfig())
			e.rw.packages = pkgindex.NewIndexer(pkgindex.Options{Config: indexerConfig(), Log: e.rw.log})
			j := e.indexJob(t, c.entry, c.cache)
			e.Exec(t, `INSERT INTO plumbline.package_usage (repo_id, job_id, base_branch, package_file, manager, package_name,
       datasource, registry_url) VALUES ($1, $2, 'main', 'package.json', 'npm', 'lodash', 'npm', $3)`,
				j.RepoID, uuid.New(), pkgindex.UnknownRegistry)
			if err := e.g.Run(context.Background(), j.ID); err != nil {
				t.Fatal(err)
			}
			if n := e.Int(t, `SELECT count(*) FROM plumbline.package_usage WHERE repo_id = $1`, j.RepoID); n != c.left {
				t.Errorf("%d package_usage rows after the ingest, want %d (%s)", n, c.left, e.logs)
			}
			if c.left > 0 && !strings.Contains(e.logs.String(), "the report has no base branch") {
				t.Errorf("no warning about the base branch (%s)", e.logs)
			}
		})
	}
}
