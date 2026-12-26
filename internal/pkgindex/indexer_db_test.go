package pkgindex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
)

// indexConfig: both switches on, the pool default with packageIndex and the
// pool noindex without it.
func indexConfig() *config.Config {
	return &config.Config{
		API:   config.API{EnableReporting: true, BetaPackagesEnabled: true},
		Pools: []config.Pool{{Name: "default", PackageIndex: true}, {Name: "noindex", PackageIndex: false}},
	}
}

// logBuffer collects the log records of the Indexer.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// indexFiles is a report packageFiles with two npm dependencies (lodash
// with two update targets, express without) and one Dockerfile image.
const indexFiles = `{
  "npm": [{"packageFile": "package.json", "deps": [
     {"depName": "lodash", "datasource": "npm", "depType": "dependencies", "currentValue": "^4.17.0",
      "lockedVersion": "4.17.20", "registryUrls": ["https://user:secret@registry.example/npm/"],
      "updates": [{"updateType": "minor", "newVersion": "4.17.21", "branchName": "renovate/lodash-4.x"},
                  {"updateType": "replacement", "branchName": "renovate/replace-lodash"}]},
     {"depName": "express", "datasource": "npm", "deprecationMessage": "old", "isAbandoned": false}]}],
  "dockerfile": [{"packageFile": "Dockerfile", "deps": [
     {"depName": "node", "packageName": "docker.io/library/node", "datasource": "docker", "currentDigest": "sha256:abc"}]}]
}`

func (e *storeEnv) input(t *testing.T, repo string, files string) IndexInput {
	t.Helper()
	exit, result := int64(0), "done"
	pr := int64(12)
	return IndexInput{
		RepoID: e.repoID(t, repo), JobID: uuid.New(), Attempt: 1, Pool: "default",
		ExitCode: &exit, CLIResult: &result, BaseBranch: "main",
		Branches:     map[string]BranchState{"renovate/lodash-4.x": {PRNumber: &pr, Result: "pr-updated"}},
		PackageFiles: packageFiles(t, files),
		Now:          time.Date(2026, 12, 24, 8, 30, 0, 123000000, time.UTC),
	}
}

// index runs one write in its own transaction as plumbline_api and
// commits it.
func (e *storeEnv) index(t *testing.T, x *Indexer, in IndexInput) {
	t.Helper()
	tx, err := e.api.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.ctx) }()
	if err := x.Index(e.ctx, tx, in); err != nil {
		t.Fatal(err)
	}
	// A value of the report never stops the transaction (Spec 7.6).
	if _, err := tx.Exec(e.ctx, `SELECT 1`); err != nil {
		t.Fatalf("the transaction is aborted: %v", err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
}

func (e *storeEnv) count(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := e.admin.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *storeEnv) usagesOf(t *testing.T, repo string) int {
	t.Helper()
	return e.count(t, `SELECT count(*) FROM plumbline.package_usage u JOIN plumbline.repo r ON r.id = u.repo_id WHERE r.full_name = $1`, repo)
}

// Spec 7.7 "Index writes" (EE-156, U-30) and the Usage and UpdateTarget
// tables: the write stores the dependencies of the report with the base
// branch of the report, the job, the time of the write, the credential-free
// registry URL and the branch state of each update target; a second write
// replaces all rows of the repository and keeps the rows of the others.
func TestIndexWriteAndReplace(t *testing.T) {
	e := newStoreEnv(t)
	e.add(t, "other", fixtureUsage{repo: "acme/beta", name: "keep", ds: "npm"})
	logs := &logBuffer{}
	x := NewIndexer(Options{Config: indexConfig(), Log: slog.New(slog.NewTextHandler(logs, nil))})
	in := e.input(t, "acme/alpha", indexFiles)
	// Two base branches: the rows get only the base branch of the report
	// (Spec 7.6 "Repository report"; local evidence for SP-12).
	in.BaseBranch = "develop"
	e.index(t, x, in)

	page, err := New().SearchUsages(e.ctx, e.api, Scope{Kind: ScopeRepo, RepoID: in.RepoID}, UsageFilter{}, nil, 10, true)
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("%+v, %v", page.Items, err)
	}
	byName := map[string]Usage{}
	for _, u := range page.Items {
		byName[u.PackageName] = u
		if u.BaseBranch != "develop" || !u.IndexedAt.Equal(in.Now) || u.Repository != "acme/alpha" {
			t.Errorf("usage %s: base %q, indexedAt %v", u.PackageName, u.BaseBranch, u.IndexedAt)
		}
	}
	lodash, express, node := byName["lodash"], byName["express"], byName["docker.io/library/node"]
	if lodash.RegistryURL != "https://registry.example/npm/" || lodash.Manager != "npm" || lodash.PackageFilePath != "package.json" ||
		lodash.DepType != "dependencies" || deref(lodash.DepName) != "lodash" || deref(lodash.CurrentValue) != "^4.17.0" ||
		deref(lodash.LockedVersion) != "4.17.20" || lodash.ReplacementName == nil || *lodash.ReplacementName != "" ||
		lodash.Deprecated != nil || lodash.Abandoned != nil {
		t.Errorf("lodash %+v", lodash)
	}
	if len(lodash.UpdateTargets) != 2 {
		t.Fatalf("lodash targets %+v", lodash.UpdateTargets)
	}
	if t0 := lodash.UpdateTargets[0]; deref(t0.UpdateType) != "minor" || deref(t0.ToVersion) != "4.17.21" || t0.PRNumber == nil ||
		*t0.PRNumber != 12 || t0.State != "pr-updated" || !t0.IndexedAt.Equal(in.Now) {
		t.Errorf("target 0 %+v", t0)
	}
	if t1 := lodash.UpdateTargets[1]; t1.BranchName != "renovate/replace-lodash" || t1.State != StateUnknown || t1.PRNumber != nil {
		t.Errorf("target 1 %+v", t1)
	}
	if express.RegistryURL != UnknownRegistry || express.Deprecated == nil || !*express.Deprecated ||
		express.Abandoned == nil || *express.Abandoned || len(express.UpdateTargets) != 0 {
		t.Errorf("express %+v", express)
	}
	if node.Manager != "dockerfile" || deref(node.DepName) != "node" || deref(node.CurrentDigest) != "sha256:abc" {
		t.Errorf("node %+v", node)
	}
	if n := e.count(t, `SELECT count(*) FROM plumbline.package_usage WHERE job_id = $1`, in.JobID); n != 3 {
		t.Errorf("%d rows of the job", n)
	}
	if strings.Contains(logs.String(), "secret") {
		t.Fatalf("the log has the registry password: %s", logs.String())
	}

	// A rerun of another job replaces all rows of the repository.
	in2 := e.input(t, "acme/alpha", `{"npm": [{"packageFile": "package.json", "deps": [{"depName": "react", "datasource": "npm"}]}]}`)
	e.index(t, x, in2)
	if n := e.usagesOf(t, "acme/alpha"); n != 1 {
		t.Fatalf("%d usages after the replace", n)
	}
	if n := e.count(t, `SELECT count(*) FROM plumbline.package_update_target`); n != 0 {
		t.Fatalf("%d update targets after the replace", n)
	}
	if n := e.usagesOf(t, "acme/beta"); n != 1 {
		t.Fatalf("the rows of another repository: %d", n)
	}
	// An empty packageFiles deletes the rows.
	e.index(t, x, e.input(t, "acme/alpha", `{}`))
	if n := e.usagesOf(t, "acme/alpha"); n != 0 {
		t.Fatalf("%d usages after an empty packageFiles", n)
	}
}

// Spec 7.7 "Index writes": each condition (the Reporting and the Packages
// switch, exit 0 with done, automerged or onboarding, pools[].packageIndex);
// api.enabled is not a condition; a false condition writes nothing and the
// rows of the last indexed scan stay; a pool that is not in the
// configuration writes nothing with a warning; a dry-run attempt writes
// (Design choice: M5 C-15); no base branch writes nothing (Q-15); the
// repository must be installed (Q-13), and a disabled installed repository
// gets its rows.
func TestIndexConditions(t *testing.T) {
	one := `{"npm": [{"packageFile": "package.json", "deps": [{"depName": "new-dep", "datasource": "npm"}]}]}`
	i64 := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name   string
		repo   string
		cfg    func(*config.Config) *config.Config
		in     func(*IndexInput)
		writes bool
		// deletes: the write deletes the old rows and stores none.
		deletes bool
		log     string
	}{
		{name: "all conditions true", writes: true},
		{name: "api.enabled false is not a condition", cfg: func(c *config.Config) *config.Config { c.API.Enabled = false; return c }, writes: true},
		{name: "Reporting switch off", cfg: func(c *config.Config) *config.Config { c.API.EnableReporting = false; return c }},
		{name: "Packages switch off", cfg: func(c *config.Config) *config.Config { c.API.BetaPackagesEnabled = false; return c }},
		{name: "no configuration", cfg: func(*config.Config) *config.Config { return nil }},
		{name: "exit code 1", in: func(in *IndexInput) { in.ExitCode = i64(1) }},
		{name: "no exit code", in: func(in *IndexInput) { in.ExitCode = nil }},
		{name: "cli_result automerged", in: func(in *IndexInput) { r := "automerged"; in.CLIResult = &r }, writes: true},
		{name: "cli_result onboarding", in: func(in *IndexInput) { r := "onboarding"; in.CLIResult = &r }, writes: true},
		{name: "cli_result failed", in: func(in *IndexInput) { r := "failed"; in.CLIResult = &r }},
		{name: "cli_result disabled", in: func(in *IndexInput) { r := "disabled"; in.CLIResult = &r }},
		{name: "no cli_result", in: func(in *IndexInput) { in.CLIResult = nil }},
		{name: "pool without packageIndex", in: func(in *IndexInput) { in.Pool = "noindex" }},
		{name: "pool not in the configuration", in: func(in *IndexInput) { in.Pool = "gone-pool" }, log: "not in the configuration"},
		{name: "dry-run attempt writes", in: func(in *IndexInput) { in.DryRun = true }, writes: true},
		{name: "no base branch", in: func(in *IndexInput) { in.BaseBranch = "" }, log: "no base branch"},
		{name: "invalid base branch", in: func(in *IndexInput) { in.BaseBranch = "bad..branch" }, log: "no base branch"},
		{name: "no packageFiles", in: func(in *IndexInput) { in.PackageFiles = nil }, log: "no packageFiles"},
		{name: "empty packageFiles deletes the rows", in: func(in *IndexInput) { in.PackageFiles = []ManagerFiles{} }, deletes: true},
		{name: "removed repository", repo: "acme/gone", log: "not installed"},
		{name: "disabled installed repository", repo: "acme/off", writes: true},
		{name: "repository of a suspended organization", repo: "sus/r", writes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newStoreEnv(t)
			repo := "acme/alpha"
			if tc.repo != "" {
				repo = tc.repo
			}
			e.add(t, "old", fixtureUsage{repo: repo, name: "old-dep", ds: "npm"})
			cfg := indexConfig()
			if tc.cfg != nil {
				cfg = tc.cfg(cfg)
			}
			logs := &logBuffer{}
			x := NewIndexer(Options{Config: cfg, Log: slog.New(slog.NewTextHandler(logs, nil))})
			in := e.input(t, repo, one)
			if tc.in != nil {
				tc.in(&in)
			}
			e.index(t, x, in)
			oldRows := e.count(t, `SELECT count(*) FROM plumbline.package_usage WHERE package_name = 'old-dep'`)
			newRows := e.count(t, `SELECT count(*) FROM plumbline.package_usage WHERE package_name = 'new-dep'`)
			if tc.deletes {
				if oldRows != 0 || newRows != 0 {
					t.Fatalf("old rows %d, new rows %d, want none", oldRows, newRows)
				}
				return
			}
			if tc.writes != (newRows == 1 && oldRows == 0) || (!tc.writes && (oldRows != 1 || newRows != 0)) {
				t.Fatalf("old rows %d, new rows %d, want writes=%v", oldRows, newRows, tc.writes)
			}
			if tc.log != "" && !strings.Contains(logs.String(), tc.log) {
				t.Fatalf("log %q has no %q", logs.String(), tc.log)
			}
		})
	}
}

// Spec 7.7 "Index writes": the writer itself locks the repo row (FOR NO
// KEY UPDATE, the ingest repository lock) until its transaction ends, so
// that the write is serialized with the removal of App Sync. A probe from
// another connection with NOWAIT gets lock_not_available (55P03) while the
// write is open; after a transaction with a plain SELECT it gets the row.
func TestIndexLocksRepoRow(t *testing.T) {
	e := newStoreEnv(t)
	x := NewIndexer(Options{Config: indexConfig()})
	in := e.input(t, "acme/alpha", indexFiles)
	const probe = `SELECT 1 FROM plumbline.repo WHERE id = $1 FOR NO KEY UPDATE NOWAIT`
	for _, tc := range []struct {
		name   string
		run    func(pgx.Tx) error
		locked bool
	}{
		{"index write", func(tx pgx.Tx) error { return x.Index(e.ctx, tx, in) }, true},
		{"plain select (control)", func(tx pgx.Tx) error {
			_, err := tx.Exec(e.ctx, `SELECT state FROM plumbline.repo WHERE id = $1`, in.RepoID)
			return err
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := e.api.Begin(e.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(e.ctx) }()
			if err := tc.run(tx); err != nil {
				t.Fatal(err)
			}
			_, err = e.admin.Exec(e.ctx, probe, in.RepoID)
			var pgErr *pgconn.PgError
			if locked := errors.As(err, &pgErr) && pgErr.Code == "55P03"; locked != tc.locked || (!tc.locked && err != nil) {
				t.Fatalf("probe: %v, want locked=%v", err, tc.locked)
			}
		})
	}
	if n := e.usagesOf(t, "acme/alpha"); n != 0 {
		t.Fatalf("%d usages after the rollback", n)
	}
}

// Spec 7.6 and Spec 7.7 "Index writes" (Design choice: M5 Q-11): a hostile
// report (U+0000, long strings, values of the wrong type, objects in the
// place of lists, more targets than the cap) never stops the transaction;
// the valid dependencies are written; the warnings name no value. The log has
// one line for each rule, with the number of the values and the place of
// the first one (ADR-040).
func TestIndexHostileReport(t *testing.T) {
	e := newStoreEnv(t)
	logs := &logBuffer{}
	x := NewIndexer(Options{Config: indexConfig(), Log: slog.New(slog.NewTextHandler(logs, nil))})
	targets := make([]string, MaxTargets+1)
	for i := range targets {
		targets[i] = fmt.Sprintf(`{"branchName": "renovate/t-%d", "newVersion": "1.%d"}`, i, i)
	}
	bad := make([]string, 150)
	for i := range bad {
		bad[i] = `{"depName": "hostile-\u0000-value", "datasource": "npm"}`
	}
	long := strings.Repeat("x", 70000)
	files := `{
  "npm": [{"packageFile": "package.json", "deps": [
     {"depName": "nul-values", "datasource": "npm", "currentValue": "1\u0000", "sourceUrl": "` + long + `",
      "deprecationMessage": "` + long + `", "registryUrls": ["https://r.example/\u0000"]},
     {"depName": "many-targets", "datasource": "npm", "updates": [` + strings.Join(targets, ",") + `]},
     "not-an-object", 17, null, [],
     {"depName": "` + long + `", "datasource": "npm"},
     {"depName": "wrong-types", "datasource": "npm", "currentValue": 1, "isAbandoned": "x", "updates": {"a": 1}},
     ` + strings.Join(bad, ",") + `]}],
  "gomod": {"packageFile": "go.mod"},
  "pip": [{"packageFile": "a\u0000b", "deps": [{"depName": "x", "datasource": "pypi"}]}]
}`
	in := e.input(t, "acme/alpha", files)
	e.index(t, x, in)
	page, err := New().SearchUsages(e.ctx, e.api, Scope{Kind: ScopeRepo, RepoID: in.RepoID}, UsageFilter{}, nil, 10, true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Usage{}
	for _, u := range page.Items {
		got[u.PackageName] = u
	}
	if len(got) != 3 {
		t.Fatalf("usages %v", e.keys(page.Items))
	}
	if u := got["nul-values"]; u.CurrentValue != nil || u.SourceURL != nil || u.DeprecationMessage != nil ||
		u.Deprecated == nil || !*u.Deprecated || u.RegistryURL != UnknownRegistry {
		t.Errorf("nul-values %+v", u)
	}
	if u := got["many-targets"]; len(u.UpdateTargets) != MaxTargets || u.UpdateTargets[MaxTargets-1].BranchName != "renovate/t-999" {
		t.Errorf("many-targets: %d targets", len(u.UpdateTargets))
	}
	if u := got["wrong-types"]; u.CurrentValue != nil || u.Abandoned != nil {
		t.Errorf("wrong-types %+v", u)
	}
	out := logs.String()
	if strings.Contains(out, "hostile") || strings.Contains(out, "xxxx") {
		t.Fatal("a warning has a value of the report")
	}
	for _, want := range []string{
		`the dependency is not an object; skipped" job_id=` + in.JobID.String() + ` attempt=1 repo_id=` + fmt.Sprint(in.RepoID) +
			` count=4 first="manager #1 file #1 dep #3"`,
		`packageName and depName are absent or fail their check; dependency skipped" job_id=` + in.JobID.String() +
			` attempt=1 repo_id=` + fmt.Sprint(in.RepoID) + ` count=151 first="manager #1 file #1 dep #7"`,
	} {
		if strings.Count(out, want) != 1 {
			t.Errorf("no line %q", want)
		}
	}
	if n := strings.Count(out, "level=WARN"); n != 12 {
		t.Errorf("%d warning lines:\n%s", n, out)
	}
}

// Spec 7.7 "Index writes" and Spec 7.6 step 2 ("batches of at most 1000
// usages, 5000 update targets and 1.5 MiB of values"): the write uses
// batched INSERTs ... RETURNING id; each update target belongs to its usage
// and keeps its ordinal also across the batch boundaries of the usages
// (1000 usages, 5000 targets, batchBytes) and of the targets (5000 targets,
// batchBytes).
func TestIndexBatches(t *testing.T) {
	e := newStoreEnv(t)
	x := NewIndexer(Options{Config: indexConfig(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))})
	const n = 2*usageBatch + 500
	deps := make([]string, n)
	for i := range deps {
		deps[i] = fmt.Sprintf(`{"depName": "d%d", "datasource": "npm", "updates": [
			{"branchName": "renovate/d%d-0"}, {"branchName": "renovate/d%d-1"}, {"branchName": "renovate/d%d-2"}]}`, i, i, i, i)
	}
	e.index(t, x, e.input(t, "acme/alpha", `{"npm": [{"packageFile": "package.json", "deps": [`+strings.Join(deps, ",")+`]}]}`))
	if got := e.usagesOf(t, "acme/alpha"); got != n {
		t.Fatalf("%d usages, want %d", got, n)
	}
	if got := e.count(t, `SELECT count(*) FROM plumbline.package_update_target`); got != 3*n {
		t.Fatalf("%d targets, want %d", got, 3*n)
	}
	if bad := e.count(t, `
SELECT count(*) FROM plumbline.package_update_target t JOIN plumbline.package_usage u ON u.id = t.usage_id
 WHERE t.branch_name <> 'renovate/' || u.package_name || '-' || t.ordinal`); bad != 0 {
		t.Fatalf("%d update targets of the wrong usage or ordinal", bad)
	}
	// The usages keep the order of the report in their IDs.
	if bad := e.count(t, `
SELECT count(*) FROM (SELECT package_name, row_number() OVER (ORDER BY id) - 1 AS i FROM plumbline.package_usage) s
 WHERE s.package_name <> 'd' || s.i`); bad != 0 {
		t.Fatalf("%d usages out of the order of the report", bad)
	}

	// A batch of usages also ends at batchBytes of values: with a package
	// file and a newValue of 4000 bytes each, a usage and its target have
	// about 8040 bytes of values, so a batch ends after about 520 usages
	// (and not at usageBatch); the targets still belong to their usages.
	file := strings.Repeat("f", 4000)
	val := strings.Repeat("v", 4000)
	big := make([]string, 1200)
	for i := range big {
		big[i] = fmt.Sprintf(`{"depName": "d%d", "datasource": "npm", "updates": [{"branchName": "renovate/x/%d", "newValue": %q}]}`, i, i, val)
	}
	e.index(t, x, e.input(t, "acme/alpha", `{"npm": [{"packageFile": "`+file+`", "deps": [`+strings.Join(big, ",")+`]}]}`))
	if got := e.usagesOf(t, "acme/alpha"); got != len(big) {
		t.Fatalf("%d usages, want %d", got, len(big))
	}
	if got := e.count(t, `SELECT count(*) FROM plumbline.package_update_target`); got != len(big) {
		t.Fatalf("%d targets, want %d", got, len(big))
	}
	if bad := e.count(t, `
SELECT count(*) FROM plumbline.package_update_target t JOIN plumbline.package_usage u ON u.id = t.usage_id
 WHERE split_part(t.branch_name, '/', 3) <> substr(u.package_name, 2) OR t.ordinal <> 0
    OR length(t.to_value) IS DISTINCT FROM 4000 OR length(u.package_file) <> 4000`); bad != 0 {
		t.Fatalf("%d update targets of the wrong usage or value", bad)
	}

	// A batch of targets also ends at batchBytes of values within the
	// targets of a usage (TestTargetBatchBytes counts the statements): five
	// usages with 63 targets of 4 values of MaxValueBytes each keep all
	// their targets, with the ordinals 0 to 62.
	const targets = 63 // just below MaxTargetBytes
	v := strings.Repeat("v", MaxValueBytes)
	ups := make([]string, targets)
	for i := range ups {
		ups[i] = fmt.Sprintf(`{"updateType": %q, "newVersion": %q, "newDigest": %q, "newValue": %q, "branchName": "renovate/t-%d"}`, v, v, v, v, i)
	}
	big = make([]string, 5)
	for i := range big {
		big[i] = fmt.Sprintf(`{"depName": "big%d", "datasource": "npm", "updates": [%s]}`, i, strings.Join(ups, ","))
	}
	e.index(t, x, e.input(t, "acme/alpha", `{"npm": [{"packageFile": "package.json", "deps": [`+strings.Join(big, ",")+`]}]}`))
	if got := e.usagesOf(t, "acme/alpha"); got != len(big) {
		t.Fatalf("%d usages, want %d", got, len(big))
	}
	if got := e.count(t, `
SELECT count(*) FROM (SELECT usage_id FROM plumbline.package_update_target GROUP BY usage_id HAVING count(DISTINCT ordinal) = $1) s`,
		targets); got != len(big) {
		t.Fatalf("%d usages with %d targets, want %d", got, targets, len(big))
	}
	if bad := e.count(t, `
SELECT count(*) FROM plumbline.package_update_target
 WHERE branch_name <> 'renovate/t-' || ordinal OR ordinal NOT BETWEEN 0 AND $1
    OR length(update_type) IS DISTINCT FROM $2 OR length(to_version) IS DISTINCT FROM $2
    OR length(to_digest) IS DISTINCT FROM $2 OR length(to_value) IS DISTINCT FROM $2`, targets-1, MaxValueBytes); bad != 0 {
		t.Fatalf("%d update targets of the wrong ordinal or value", bad)
	}
}

// heapConn measures the live heap at each every-th large write to
// PostgreSQL: pgx then holds the statement in full.
type heapConn struct {
	net.Conn
	writes, every, max int
}

func (c *heapConn) Write(p []byte) (int, error) {
	if len(p) > 16<<10 {
		if c.writes++; c.writes%c.every == 0 {
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			c.max = max(c.max, int(m.HeapAlloc))
		}
	}
	return c.Conn.Write(p)
}

// TestStep8MemoryPostgres is TestStep8Memory with the driver and PostgreSQL
// (Spec 7.6 step 2, ADR-040): pgx holds a statement two times when it sends
// it, next to the columns of the batch. Before, with batches of 4 MiB of
// values, step 8 took up to 21 MiB.
func TestStep8MemoryPostgres(t *testing.T) {
	e := newStoreEnv(t)
	cfg, err := pgx.ParseConfig(dbtest.URLAs(t, e.url, dbtest.RoleAPI))
	if err != nil {
		t.Fatal(err)
	}
	var heap *heapConn
	dial := cfg.DialFunc
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		heap = &heapConn{Conn: c, every: 1}
		return heap, err
	}
	if e.api, err = pgx.ConnectConfig(e.ctx, cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.api.Close(context.Background()) })
	x := NewIndexer(Options{Config: indexConfig(), Log: slog.New(slog.DiscardHandler)})
	for _, c := range step8Shapes() {
		t.Run(c.name, func(t *testing.T) {
			in := e.input(t, "acme/alpha", `{}`)
			in.PackageFiles, _ = c.files()
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			heap.writes, heap.every, heap.max = 0, c.every, 0
			e.index(t, x, in)
			runtime.KeepAlive(in)
			growth := heap.max - int(m.HeapAlloc)
			t.Logf("%d usages, %d large writes: live heap growth %d KiB", e.usagesOf(t, "acme/alpha"), heap.writes, growth>>10)
			if heap.writes < c.every {
				t.Errorf("%d large writes", heap.writes)
			}
			if growth > step8MaxBytes {
				t.Errorf("step 8 grew the live heap by %d KiB, above %d", growth>>10, step8MaxBytes>>10)
			}
		})
	}
}
