package ingest

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"math/rand"
	"net/url"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/ingest/dashboard"
	"github.com/coderpunch/plumbline/internal/ingest/pullreq"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
	"github.com/coderpunch/plumbline/internal/report/aggregate"
)

// liveHeap runs fn and gives the peak growth of the live heap: the bytes of
// the objects that a GC cycle marked. Unlike HeapAlloc (heapUse) it counts
// no garbage. A low GOGC starts a cycle after a growth of 10 %, and the
// goroutine reads the value of the last cycle each millisecond. An object
// that fn drops while a cycle runs can still count in this cycle: under CPU
// load the value was up to 20 % above the live heap, so each bound has a
// margin for it.
func liveHeap(fn func()) int64 { return liveHeapLess(func() int64 { return 0 }, fn) }

// liveHeapLess is liveHeap without the bytes that less gives at each time.
func liveHeapLess(less func() int64, fn func()) int64 {
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	live := func() int64 {
		s := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
		metrics.Read(s)
		return int64(s[0].Value.Uint64()) - less()
	}
	runtime.GC()
	base := live()
	stop, top := make(chan struct{}), make(chan int64)
	go func() {
		var peak int64
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				top <- max(peak, live())
				return
			case <-tick.C:
				peak = max(peak, live())
			}
		}
	}()
	fn()
	close(stop)
	return <-top - base
}

// runEntry ingests a report whose entry of the repository has the members
// entry (JSON without the braces).
func (e *renv) runEntry(t *testing.T, repo, entry string) (repoID int64) {
	t.Helper()
	j := e.ActiveJob(t, repo)
	e.uploadReport(t, j, []byte(`{"repositories":{"`+j.FullName+`":{`+entry+`}}}`))
	if err := e.g.Run(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	return j.RepoID
}

// TestReportNumberBomb checks the limit of a stored value for numbers with
// many digits (Spec 7.6 "Ingest steps", ADR-040): PostgreSQL gives a jsonb
// number back with all its digits, so the 500 numbers 1e131000 of a report
// of 4 KiB give 65 MB of text. The value fails its check with a warning. An
// unknown member of libYearsWithStatus is not stored at all, and a manager
// value below the smallest float64 is stored as 0, also in the aggregate of
// the organization. The largest LibYears that pass their check stay below 28
// KiB of text, and the aggregate of them below 30 KiB.
func TestReportNumberBomb(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	bomb := strings.Repeat("1e131000,", 499) + "1e131000"
	var managers strings.Builder
	for i := range MaxManagerKeys {
		fmt.Fprintf(&managers, `,"m%d":1e-16383`, i)
	}
	id := e.runEntry(t, "coderpunch/numbers", `"problems":[[`+bomb+`]],"libYearsWithStatus":{"libYears":{"total":1,"managers":{`+
		managers.String()[1:]+`}},"dependencyStatus":{"outdated":0,"total":0},"x":[`+bomb+`]}`)
	if n := e.Int(t, `SELECT octet_length(problems::text) FROM plumbline.repo_report WHERE repo_id = $1`, id); n != 2 {
		t.Errorf("the stored problems have %d bytes of text, want [] as before", n)
	}
	if !strings.Contains(e.logs.String(), "problems is above 4 MiB as JSON and fails its check; the stored problems stay") {
		t.Errorf("no warning: %s", e.logs)
	}
	const (
		repoSize = `SELECT octet_length(libyears::text) FROM plumbline.repo_report WHERE repo_id = $1`
		orgSize  = `SELECT octet_length(a.libyears::text) FROM plumbline.org_aggregate a JOIN plumbline.repo r ON r.org_id = a.org_id WHERE r.id = $1`
	)
	for _, sql := range []string{repoSize, orgSize} {
		if n := e.Int(t, sql, id); n > 4<<10 {
			t.Errorf("the stored LibYears have %d bytes of text: %s", n, sql)
		}
	}
	if got := e.text(t, `SELECT (libyears - 'libYears')::text FROM plumbline.repo_report WHERE repo_id = $1`, id); got != `{"dependencyStatus": {"total": 0, "outdated": 0}}` {
		t.Errorf("the stored LibYears hold another member: %.200s", got)
	}

	// 200 names of 100 characters with the longest numbers in jsonb: the
	// first one has 30 characters, and the second one had 326.
	for i, v := range []string{"1.2345678901234567e-12", "1.2345678901234567e-308", "999999999.9999999"} {
		managers.Reset()
		for m := range MaxManagerKeys {
			fmt.Fprintf(&managers, `,"%0100d":%s`, m, v)
		}
		id = e.runEntry(t, fmt.Sprintf("coderpunch/longest%d", i), `"libYearsWithStatus":{"libYears":{"total":`+v+
			`,"managers":{`+managers.String()[1:]+`}},"dependencyStatus":{"outdated":0,"total":0}}`)
		n := e.Int(t, repoSize, id)
		t.Logf("200 managers with the value %s: %d bytes of text", v, n)
		if n < 20<<10 || n > 28<<10 {
			t.Errorf("the stored LibYears with the numbers %s have %d bytes of text", v, n)
		}
	}
	n := e.Int(t, orgSize, id)
	t.Logf("the organization: %d bytes of text", n)
	if n < 28<<10 || n > 30<<10 {
		t.Errorf("the LibYears of the organization have %d bytes of text", n)
	}
}

// TestReportDashboardText checks that the limit of the dashboard is the
// size of the text that PostgreSQL gives back (Spec 7.6 "Ingest steps",
// ADR-040): the largest dashboard in the limit is stored. With one
// dependency more, the dashboard as JSON is still far below 4 MiB, but its
// stored text has a space after each colon and each comma and is above.
func TestReportDashboardText(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	text := func(deps int) int64 {
		t.Helper()
		const dep = `{"datasource":"npm","depName":"a","currentValue":"1"},`
		id := e.runEntry(t, fmt.Sprintf("coderpunch/d%d", deps), `"defaultBranch":"main","packageFiles":{"npm":[{"packageFile":"p","deps":[`+
			strings.TrimSuffix(strings.Repeat(dep, deps), ",")+`]}]}`)
		return e.Int(t, `SELECT coalesce(octet_length(dashboard::text), 0) FROM plumbline.repo_report WHERE repo_id = $1`, id)
	}
	one, two := text(1), text(2)
	most := int((MaxDashboardBytes-one)/(two-one)) + 1
	if n := text(most); n > MaxDashboardBytes || n < MaxDashboardBytes-(two-one) || e.logs.String() != "" {
		t.Errorf("%d dependencies: a dashboard of %d bytes: %s", most, n, e.logs)
	}
	if n := text(most + 1); n != 0 {
		t.Errorf("%d dependencies: a dashboard of %d bytes", most+1, n)
	}
	if !strings.Contains(e.logs.String(), "the dashboard is above 4 MiB as JSON; stored as NULL") {
		t.Errorf("no warning: %s", e.logs)
	}
}

// TestReportStoredNotRead checks that the ingest does not read a stored
// value only to write it back (Spec 7.6 "Ingest steps", ADR-040): a report
// without packageFiles and with problems that fail their check keeps the
// stored package files and the stored problems, and the memory of the
// ingest does not grow with them. Before, the ingest read both, and each
// took two copies in the driver.
func TestReportStoredNotRead(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/stored")
	name := strings.Repeat("n", 4000)
	e.Exec(t, `UPDATE plumbline.repo SET default_branch = 'stable', effective_base_branches = '{stable,next}',
       package_files = (SELECT array_agg($2 || i ORDER BY i) FROM generate_series(1, 5000) i) WHERE id = $1`, j.RepoID, name)
	e.Exec(t, `INSERT INTO plumbline.repo_report (repo_id, job_id, problems, automerge_branches)
VALUES ($1, $2, (SELECT jsonb_agg($3 || i) FROM generate_series(1, 5000) i), '{renovate/kept}')`, j.RepoID, uuid.New(), name)
	sums := func() string {
		return e.text(t, `SELECT concat_ws('|', r.default_branch, r.effective_base_branches::text, md5(r.package_files::text),
       cardinality(r.package_files), md5(rr.problems::text), jsonb_array_length(rr.problems), rr.automerge_branches::text)
  FROM plumbline.repo r JOIN plumbline.repo_report rr ON rr.repo_id = r.id WHERE r.id = $1`, j.RepoID)
	}
	before := sums()
	if !strings.HasPrefix(before, "stable|{stable,next}|") || !strings.HasSuffix(before, "|5000|{renovate/kept}") {
		t.Fatalf("the stored values: %s", before)
	}
	e.uploadReport(t, j, []byte(`{"repositories":{"`+j.FullName+`":{"status":"activated","problems":5}}}`))
	var err error
	live := liveHeap(func() { err = e.g.Run(ctx, j.ID) })
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("live heap growth %d KiB with 40 MB of stored values", live>>10)
	if live > 8<<20 {
		t.Errorf("the live heap grows by %d MiB", live>>20)
	}
	if after := sums(); after != before {
		t.Errorf("the stored values changed:\n%s\n%s", before, after)
	}
	if got := e.text(t, `SELECT status FROM plumbline.repo_report WHERE repo_id = $1`, j.RepoID); got != "activated" {
		t.Errorf("the ingest did not write the report: status %s", got)
	}
}

// randomJSON gives a JSON text of nested values with each kind of number and
// string that the ingest can store.
func randomJSON(r *rand.Rand, depth int) string {
	numbers := []string{"0", "-0", "-0.00", "0e5", "0.0e3", "-0e-3", "7.75", "1.50e1", "1E+3", "-1.5e-3", "10e-1", "0.1e1", "100e-2",
		"0.00123e2", "12.345e1", "12.345e4", "1e100", "-1e-100", "1e-0000000000000000000005", "0.001e5", "9007199254740993"}
	text := []rune("aZ09 \"\\/\b\f\n\r\t\x01\x1f\x7f<>&'éß\u2028\u2029\ufffd\u0085😀:,{}[]")
	str := func() string {
		s := make([]rune, r.Intn(12))
		for i := range s {
			s[i] = text[r.Intn(len(text))]
		}
		b, _ := Marshal(string(s))
		return string(b)
	}
	switch n := r.Intn(8); {
	case n < 2 && depth > 0:
		items := make([]string, r.Intn(5))
		for i := range items {
			items[i] = randomJSON(r, depth-1)
		}
		return "[" + strings.Join(items, ",") + "]"
	case n < 4 && depth > 0:
		items := make([]string, r.Intn(5))
		for i := range items {
			items[i] = fmt.Sprintf(`"%d%s:%s`, i, str()[1:], randomJSON(r, depth-1))
		}
		return "{" + strings.Join(items, ",") + "}"
	case n < 6:
		return numbers[r.Intn(len(numbers))]
	case n < 7:
		return str()
	}
	return []string{"null", "true", "false"}[r.Intn(3)]
}

// utf8DB is a connection to an empty database with the encoding UTF8. An
// instance can have another default encoding, and jsonb then refuses the
// escape \u2028 of the JSON text.
func utf8DB(t *testing.T) *pgx.Conn {
	t.Helper()
	ctx := context.Background()
	base := dbtest.BaseURL(t)
	admin := dbtest.Conn(t, base)
	name := "plumbline_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+name+` TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // before the cleanup of dbtest.Conn closes admin
		if _, err := admin.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`); err != nil {
			t.Log(err)
		}
	})
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return dbtest.Conn(t, u.String())
}

// TestJSONBTextSizePostgres compares the size that the ingest counts for a
// stored value (jsonbTextSize, Spec 7.6 "Ingest steps", ADR-040) with the
// text that PostgreSQL gives back: each number of numericCases, the largest
// numbers, random values with each kind of number and string, and the
// dashboard of encoding/json.
func TestJSONBTextSizePostgres(t *testing.T) {
	db := utf8DB(t)
	values := []string{`[1e131071,-1e131071,1e-16383,-1e-16383,0.1e131072]`}
	for _, c := range numericCases {
		if c.ok {
			values = append(values, c.lit, `[`+c.lit+`,{"a":`+c.lit+`}]`)
		}
	}
	r := rand.New(rand.NewSource(1))
	for range 3000 {
		values = append(values, randomJSON(r, 4))
	}
	for _, name := range []string{"a<b>&\u2028", "\x01\b\t\"\\", "\ufffd é"} {
		d, _ := dashboard.Build(dashboard.Input{BaseBranch: name, PackageFiles: []dashboard.ManagerFiles{{Manager: name,
			Files: []dashboard.PackageFile{{PackageFile: name, Deps: []dashboard.Dependency{{DepName: dashboard.S(name)}}}}}},
			Branches: []dashboard.Branch{{BranchName: dashboard.S(name), PrNo: 12}}})
		b, ok, err := dashboard.MarshalLimit(d, MaxDashboardBytes)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		values = append(values, string(b))
	}
	rows, err := db.Query(context.Background(),
		`SELECT octet_length(v::jsonb::text) FROM unnest($1::text[]) WITH ORDINALITY AS t (v, n) ORDER BY n`, values)
	if err != nil {
		t.Fatal(err)
	}
	sizes, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(sizes) != len(values) {
		t.Fatalf("%d sizes for %d values: %v", len(sizes), len(values), err)
	}
	for i, v := range values {
		if got := jsonbTextSize([]byte(v)); got != sizes[i] {
			t.Errorf("%.200s: counted %d bytes, PostgreSQL gives %d", v, got, sizes[i])
		}
	}
}

// packageFilesOf gives the member packageFiles of a report entry with n
// names that have text bytes in all. Each name is two times in the report:
// the second one takes nothing of the limits.
func packageFilesOf(n, text int) string {
	var b strings.Builder
	b.WriteString(`"packageFiles":{"npm":[`)
	for i := range n {
		size := text / n
		if i < text%n {
			size++
		}
		name := fmt.Sprintf("%05d", i)
		name += strings.Repeat("n", size-len(name))
		fmt.Fprintf(&b, `{"packageFile":"%s"},{"packageFile":"%s"},`, name, name)
	}
	return strings.TrimSuffix(b.String(), ",") + `]}`
}

// TestReportPackageFilesText checks the limits of repo.package_files (Spec
// 7.6 "Ingest steps", ADR-040): 10000 names with 2 MiB in all are stored.
// Above a limit, the ingest stores the entry for each path, so that each
// push starts a run (Spec 4.5.3 list C). The list of an older report does
// not stay: it does not have the new package files. Before, 10000 names of
// 4094 bytes gave 39 MiB.
func TestReportPackageFilesText(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	const warning = "packageFiles has more than 10000 package files or 2097152 bytes of names; each push starts a run"
	for i, c := range []struct {
		name, stored string
		n, text      int
		want         string
	}{
		{"at the limits", "{old}", MaxPackageFiles, 2 << 20, "10000 names, 2097152 bytes"},
		{"one byte more", "{old}", MaxPackageFiles, 2<<20 + 1, platform.AnyPath},
		{"one name more", "{old}", MaxPackageFiles + 1, 10 * (MaxPackageFiles + 1), platform.AnyPath},
		{"a small list again", "{*}", 2, 20, "2 names, 20 bytes"},
	} {
		old := len(e.logs.String())
		j := e.ActiveJob(t, fmt.Sprintf("coderpunch/files%d", i))
		e.Exec(t, `UPDATE plumbline.repo SET package_files = $2 WHERE id = $1`, j.RepoID, c.stored)
		e.uploadReport(t, j, []byte(`{"repositories":{"`+j.FullName+`":{`+packageFilesOf(c.n, c.text)+`}}}`))
		if err := e.g.Run(context.Background(), j.ID); err != nil {
			t.Fatal(err)
		}
		got := e.text(t, `SELECT CASE WHEN package_files = '{*}' THEN '*' ELSE cardinality(package_files) || ' names, ' ||
       octet_length(array_to_string(package_files, '')) || ' bytes' END FROM plumbline.repo WHERE id = $1`, j.RepoID)
		if got != c.want {
			t.Errorf("%s: stored %s, want %s", c.name, got, c.want)
		}
		logs := e.logs.String()[old:]
		if c.want == platform.AnyPath && !strings.Contains(logs, warning) || c.want != platform.AnyPath && logs != "" {
			t.Errorf("%s: the log is %q", c.name, logs)
		}
	}
}

// outboxCount is a PackageIndexer that counts the rows of event_outbox at
// step 8 in the transaction of the ingest.
type outboxCount struct{ rows int }

func (c *outboxCount) Index(ctx context.Context, tx pgx.Tx, _ pkgindex.IndexInput) error {
	return tx.QueryRow(ctx, `SELECT count(*) FROM plumbline.event_outbox`).Scan(&c.rows)
}

// TestReportEventsAtOnce checks that step 5 writes the event of a pull
// request together with its row (Spec 7.6 "Ingest steps", Spec 7.9
// "Writers of the outbox", ADR-040): the events of one report have up to 30
// MiB of values, so the ingest does not keep them until step 9. The order
// of the rows stays the order of the changes.
func TestReportEventsAtOnce(t *testing.T) {
	var c outboxCount
	e := newReportEnvWith(t, reportConfig(), func(o *Options) {
		o.Events = events.NewOutbox(config.Events{Sinks: []string{"http"}, Typed: true})
		o.Packages = &c
	})
	e.runEntry(t, "coderpunch/events", `"branches":[{"branchName":"b/3","prNo":3,"prTitle":"t"},{"branchName":"b/1","prNo":1,"prTitle":"t"},`+
		`{"branchName":"b/2","prNo":2,"prTitle":"t"},{"branchName":"b/2b","prNo":2,"prTitle":"t"}]`)
	if c.rows != 3 {
		t.Errorf("%d events in the outbox at step 8, want the 3 of step 5", c.rows)
	}
	if got := e.text(t, `SELECT string_agg(payload#>>'{data,prNumber}' || ' ' || (payload#>>'{data,branchName}'), ', ' ORDER BY id) FROM plumbline.event_outbox`); got != "1 b/1, 2 b/2, 3 b/3" {
		t.Errorf("events in the order of the rows: %s", got)
	}
}

// otherWriter is a PackageIndexer that recomputes the aggregate of the
// organization at step 8 in a transaction of its own, as the finalize of
// another job does (Spec 3.3.7).
type otherWriter struct {
	db    logstore.DB
	calls int
	err   error
}

func (w *otherWriter) Index(ctx context.Context, _ pgx.Tx, in pkgindex.IndexInput) error {
	w.calls++
	w.err = pgx.BeginFunc(ctx, w.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '1s'`); err != nil {
			return err
		}
		var org int64
		if err := tx.QueryRow(ctx, `SELECT org_id FROM plumbline.repo WHERE id = $1`, in.RepoID).Scan(&org); err != nil {
			return err
		}
		return aggregate.RecomputeOrg(ctx, tx, org)
	})
	return nil
}

// TestReportOrgLockAfterIndex checks that another writer of the
// organization does not wait for step 8 (Spec 7.6 "Ingest steps", ADR-040):
// the index write of one report took 3.2 s, and a finalize has 10 s for the
// lock. Step 7 runs after step 8, with the data of the report.
func TestReportOrgLockAfterIndex(t *testing.T) {
	var w otherWriter
	e := newReportEnvWith(t, reportConfig(), func(o *Options) { o.Packages, w.db = &w, o.DB })
	id := e.runEntry(t, "coderpunch/lock", `"libYearsWithStatus":{"libYears":{"total":7,"managers":{"npm":7}},"dependencyStatus":{"outdated":1,"total":2}}`)
	if w.calls != 1 || w.err != nil {
		t.Errorf("%d index calls; the other writer: %v", w.calls, w.err)
	}
	if got := e.text(t, `SELECT libyears#>>'{libYears,total}' FROM plumbline.org_aggregate WHERE org_id = (SELECT org_id FROM plumbline.repo WHERE id = $1)`, id); got != "7" {
		t.Errorf("the aggregate after the ingest has the LibYears %q, want 7", got)
	}
}

// TestReportWarningOnce checks that the ingest logs one line for each kind
// of warning with its count (Spec 7.6 "Ingest steps", ADR-040), also for
// the entries of other repositories. Before, a report of 16 MiB gave 3.3
// million lines.
func TestReportWarningOnce(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/warnings")
	e.uploadReport(t, j, []byte(`{"repositories":{`+strings.Repeat(`"coderpunch/other":0,`, 5000)+`"`+j.FullName+`":{"defaultBranch":"main","branches":[`+
		strings.Repeat(`{"branchName":"bad..name","prNo":-1,"upgrades":[{"updateType":"x"}]},0,`, 5000)+`0]}}}`))
	if err := e.g.Run(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	logs := e.logs.String()
	for msg, n := range map[string]int{
		"the report has entries of other repositories; ignored":        5000,
		"a report branch is not an object; ignored":                    5001,
		"a report branch name fails its check; left out":               5000,
		"a report pull request number fails its check; left out":       5000,
		"an updateType is not a value of RenovateUpdateType; left out": 5000,
	} {
		if strings.Count(logs, msg) != 1 || !strings.Contains(logs, fmt.Sprintf(`msg="ingest: %s"`, msg)) {
			t.Errorf("%d lines %q", strings.Count(logs, msg), msg)
		}
		i := strings.Index(logs, msg)
		if line, _, _ := strings.Cut(logs[max(i, 0):], "\n"); !strings.HasSuffix(line, fmt.Sprintf(" count=%d", n)) {
			t.Errorf("the line of %q: %.300s; want count=%d", msg, line, n)
		}
	}
	if n := strings.Count(logs, "\n"); n != 5 {
		t.Errorf("%d lines in the log", n)
	}
}

// noise gives n bytes of a JSON string that zstd cannot make smaller: random
// bytes without a control character, '"' and '\\'. They are not UTF-8.
func noise(n int) []byte {
	r := rand.New(rand.NewSource(2))
	b := make([]byte, n)
	r.Read(b)
	for i, c := range b {
		if c < 0x20 || c == '"' || c == '\\' {
			b[i] = c | 0x80
		}
	}
	return b
}

// TestLoadCacheMemory checks the read of a stored repository cache copy that
// zstd cannot make smaller (Spec 7.6 step 2, ADR-040): the ingest holds the
// copy and the envelope, and no buffer of the driver of the size of the
// copy. Before, the driver read the copy into one more buffer, and the
// connection kept it after the read, also when it was idle in the pool.
func TestLoadCacheMemory(t *testing.T) {
	const size = 32 << 20 // depot.state.maxBytes (initial)
	e := newReportEnv(t, reportConfig())
	ctx := context.Background()
	j := e.ActiveJob(t, "coderpunch/noise")
	member := noise(size - 1<<10)
	e.storeCache(t, j.RepoID, 1, uuid.New(), slices.Concat([]byte(`{"repository":"coderpunch/noise","x":"`), member, []byte(`","payload":"AAAA"}`)))
	member = nil
	if n := e.Int(t, `SELECT octet_length(data) FROM plumbline.repo_cache`); n < 31<<20 {
		t.Fatalf("the stored copy has %d bytes", n)
	}
	if err := e.API.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	before := heapAlloc()
	var err error
	live := liveHeap(func() {
		_, err = e.g.loadCache(ctx, Input{RepoID: j.RepoID, JobID: j.ID, FullName: j.FullName}, slog.Default())
	})
	if err != nil {
		t.Fatal(err)
	}
	kept := heapAlloc() - before
	t.Logf("a stored copy of 32 MiB: live heap growth %d KiB, %d KiB stay on the connection", live>>10, kept>>10)
	// 24 MiB: the parts, and the margin of liveHeap. The zstd decoder of the
	// first pass has a buffer of 8 MiB, and a GC cycle that runs across the
	// end of this pass counts it together with the envelope.
	if live > 2*size+24<<20 {
		t.Errorf("the read of the repository cache grows the live heap by %d MiB", live>>20)
	}
	if kept > 4<<20 {
		t.Errorf("%d MiB stay on the connection", kept>>20)
	}
}

// TestPullRequestTitleCut checks the title that the ingest writes (Spec 7.6
// "Pull requests", ADR-040): the first 256 characters of a title of the
// repository cache and of the report, in the row and in its event.
func TestPullRequestTitleCut(t *testing.T) {
	e := newReportEnvWith(t, reportConfig(), func(o *Options) {
		o.Events = events.NewOutbox(config.Events{Sinks: []string{"http"}, Typed: true})
	})
	j := e.ActiveJob(t, fixtureRepo)
	title := strings.Repeat("ü", pullreq.MaxTitleChars)
	e.storeCache(t, j.RepoID, 1, j.ID, generateCache(t, []byte(`{"platform":{"github":{"pullRequestsCache":{"items":{
  "1":{"number":1,"title":"`+title+`","sourceBranch":"renovate/a","state":"open"}}}}}}`)))
	e.upload(t, j, logstore.KindReport, `{"repositories":{"`+fixtureRepo+`":{"branches":[
  {"branchName":"renovate/b","prNo":2,"prTitle":"`+title+`","result":"done"}]}}}`)
	if err := e.g.Run(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("ü", 256)
	if prs := e.prs(t, j.RepoID); len(prs) != 2 || prs[1].title != want || prs[2].title != want {
		t.Errorf("pull requests %+v", prs)
	}
	evs := queuetest.Events(t, e.Admin)
	if len(evs) != 2 || evs[0].Data["prTitle"] != want || evs[1].Data["prTitle"] != want {
		t.Errorf("events %+v", evs)
	}
}

// step6DB measures what the ingest holds before the statement of
// repo_report, the last one of step 6.
type step6DB struct {
	logstore.DB
	probe func()
}

type step6Tx struct {
	pgx.Tx
	probe func()
}

func (d step6DB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := d.DB.Begin(ctx)
	return step6Tx{tx, d.probe}, err
}

func (x step6Tx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if sql == reportSQL {
		x.probe()
	}
	return x.Tx.Exec(ctx, sql, args...)
}

// heapAlloc gives the bytes of the live objects after GC cycles.
func heapAlloc() int64 {
	for range 3 { // a sync.Pool keeps a value for two cycles
		runtime.GC()
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// ingestOutsideBudget bounds the memory of one ingest outside the report
// memory budget (Spec 7.6 step 2, ADR-040): the live heap without the
// decoded report entry, which the budget counts.
const ingestOutsideBudget = 100 << 20

// TestIngestMemory runs the ingest with the largest input of each kind at
// the same time: an envelope of 32 MiB that zstd cannot make smaller, with
// more pull requests than the ingest keeps and with the longest titles,
// artifact errors of 4 MiB, and a report at the limits of the conversion and
// of the stored values. The pull requests of the cache are free after step
// 5: at the end of step 6, the ingest holds less than 32 MiB outside the
// budget. The longest line of a debug log comes before all of them
// (TestScanLogLineLimit).
func TestIngestMemory(t *testing.T) {
	const repo = "coderpunch/memory"
	ctx := context.Background()
	var e *renv
	var step6 int64
	reserved := func() int64 { return e.g.reportMemUsed.Load() }
	e = newReportEnvWith(t, reportConfig(), func(o *Options) {
		o.DB = step6DB{o.DB, func() { step6 = heapAlloc() - reserved() }}
		o.Events = events.NewOutbox(config.Events{Sinks: []string{"http"}, Typed: true})
		o.Packages = pkgindex.NewIndexer(pkgindex.Options{Config: indexerConfig(), Log: o.Log})
	})
	j := e.ActiveJob(t, repo)
	e.Exec(t, `INSERT INTO plumbline.job_result (job_id, attempt, repo_id, exit_code_reported) VALUES ($1, 1, $2, 0)`, j.ID, j.RepoID)

	// The Brotli window of 16 MiB, and a member of the envelope that zstd
	// cannot make smaller up to its 32 MiB.
	var z bytes.Buffer
	w := brotli.NewWriterOptions(&z, brotli.WriterOptions{Quality: 2, LGWin: 24})
	write := func(format string, args ...any) {
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"platform":{"github":{"pullRequestsCache":{"items":{`)
	title, name := strings.Repeat("\U0001F600", pullreq.MaxTitleChars), strings.Repeat("n", 249)
	for i := range MaxCachePullRequests + 4000 {
		write(`"%d":{"number":%d,"title":"%s","sourceBranch":"%s/%05d","state":"open"},`, i+1, i+1, title, name, i)
	}
	write(`"x":{}}}}}}`)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	head := `{"repository":"` + repo + `","payload":"` + base64.StdEncoding.EncodeToString(z.Bytes()) + `","x":"`
	e.storeCache(t, j.RepoID, 1, uuid.New(), slices.Concat([]byte(head), noise(32<<20-len(head)-2), []byte(`"}`)))

	// Problems, libYearsWithStatus and a dashboard just below 4 MiB each.
	var b strings.Builder
	long := strings.Repeat(`"`+strings.Repeat("s", 65_500)+`",`, 63) + `""`
	b.WriteString(`{"repositories":{"` + repo + `":{"defaultBranch":"main","status":"activated","problems":[[` + long + `]],` +
		`"libYearsWithStatus":{"libYears":{"managers":{},"total":0},"dependencyStatus":{"outdated":0,"total":0},"x":[` + long + `]},"branches":[`)
	for i := range MaxReportBranches - 1 {
		fmt.Fprintf(&b, `{"branchName":"%d","result":"already-existed","upgrades":[{"depName":"a"},{"depName":"b"}]},`, i)
	}
	b.WriteString(`{}]}}}`)
	e.uploadReport(t, j, []byte(b.String()))

	// 4 MiB of artifact errors, 72 of 64 KiB.
	b.Reset()
	for i := range 9 {
		fmt.Fprintf(&b, `{"msg":"artifactErrors","branch":"b%d","artifactErrors":[%s{}]}`+"\n", i,
			strings.Repeat(`{"stderr":"`+strings.Repeat("e", 64<<10)+`"},`, 8))
	}
	if _, err := e.arts.Put(ctx, e.API, logstore.PutRequest{JobID: j.ID, Attempt: j.Attempt, RepoID: j.RepoID,
		Kind: logstore.KindDebugLog, LogKey: j.LogKey, Body: strings.NewReader(b.String()), Max: 64 << 20}); err != nil {
		t.Fatal(err)
	}
	z, b, head, long = bytes.Buffer{}, strings.Builder{}, "", ""

	before := heapAlloc()
	var err error
	outside := liveHeapLess(reserved, func() { err = e.g.Run(ctx, j.ID) })
	if err != nil {
		t.Fatal(err)
	}
	step6 -= before
	t.Logf("live heap growth %d MiB outside the report budget, %d MiB at the end of step 6", outside>>20, step6>>20)
	if outside > ingestOutsideBudget {
		t.Errorf("the ingest holds %d MiB outside the report memory budget", outside>>20)
	}
	if step6 > 32<<20 {
		t.Errorf("the ingest holds %d MiB outside the report memory budget at the end of step 6", step6>>20)
	}
	// Each input came to its place.
	if n := e.Int(t, `SELECT count(*) FROM plumbline.pull_request WHERE repo_id = $1`, j.RepoID); n != MaxCachePullRequests {
		t.Errorf("%d pull requests", n)
	}
	if n := e.Int(t, `SELECT least(octet_length(j.artifact_errors::text), octet_length(r.problems::text), coalesce(octet_length(r.dashboard::text), 0))
  FROM plumbline.job_result j JOIN plumbline.repo_report r USING (repo_id) WHERE j.job_id = $1`, j.ID); n < 4<<20*9/10 {
		t.Errorf("the artifact errors, the problems or the dashboard have only %d bytes", n)
	}
}
