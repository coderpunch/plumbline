package ingest

import (
	"context"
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
	// The decoded report entry in the order of the document (Spec 10.2.3:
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
// warning." Spec 10.2.3 and ADR-037: step 8 maps the decoded report entry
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
