package pkgindex

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// memQuerier is a Querier for the memory test of step 8: it answers the
// INSERTs of the write, keeps a buffer of the size of the values of the
// last statement (as pgx keeps the buffer of the statement it encoded) and
// records the largest statement, the most usages and targets of a
// statement, the bytes of the values of each target statement and, at each
// every-th statement (never for 0), the live heap.
type memQuerier struct {
	buf                   []byte
	usages, targets       int
	maxStmt, maxHeap      int
	maxUsages, maxTargets int
	statements, every     int
	targetStmts           []int
}

// argBytes is the number of bytes of the text values of a statement.
func argBytes(args []any) int {
	n := 0
	for _, a := range args {
		switch v := a.(type) {
		case string:
			n += len(v)
		case []string:
			for _, s := range v {
				n += len(s)
			}
		case []*string:
			for _, s := range v {
				if s != nil {
					n += len(*s)
				}
			}
		}
	}
	return n
}

func (q *memQuerier) measure(args []any) int {
	n := argBytes(args)
	q.maxStmt = max(q.maxStmt, n)
	q.buf = make([]byte, n)
	q.statements++
	if q.every > 0 && q.statements%q.every == 0 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		q.maxHeap = max(q.maxHeap, int(m.HeapAlloc))
	}
	return n
}

func (q *memQuerier) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	q.measure(args)
	n := len(args[4].([]string)) // the package files of the batch
	q.usages += n
	q.maxUsages = max(q.maxUsages, n)
	return &idRows{n: n, next: int64(q.usages - n)}, nil
}

func (q *memQuerier) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	q.targetStmts = append(q.targetStmts, q.measure(args))
	n := len(args[1].([]int64)) // the usages of the targets
	q.targets += n
	q.maxTargets = max(q.maxTargets, n)
	return pgconn.CommandTag{}, nil
}

func (q *memQuerier) QueryRow(context.Context, string, ...any) pgx.Row { return nil }

// idRows returns the IDs next+1 to next+n.
type idRows struct {
	n, i int
	next int64
}

func (r *idRows) Close()                                       {}
func (r *idRows) Err() error                                   { return nil }
func (r *idRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *idRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *idRows) Next() bool                                   { r.i++; return r.i <= r.n }
func (r *idRows) Values() ([]any, error)                       { return nil, nil }
func (r *idRows) RawValues() [][]byte                          { return nil }
func (r *idRows) Conn() *pgx.Conn                              { return nil }
func (r *idRows) Scan(dest ...any) error {
	*dest[0].(*int64) = r.next + int64(r.i)
	return nil
}

// step8MaxBytes is the bound of the memory of step 8 for one ingest worker
// beyond the report entry, which the ingest holds under its budget: the
// rows of one batch (at most usageBatch usages and fewer than targetBatch
// + MaxTargets targets, whose strings are those of the entry), their
// columns, and the statement of at most batchBytes of values and one row.
const step8MaxBytes = 8 << 20

// Spec 7.6 step 2 and 10.2.5 (step 8 "uses less than 8 MiB for each
// ingest", a part of the 100 MiB of an ingest outside the report budget)
// and ADR-037 ("Each part of the memory of the ingest has a
// bound"): step 8 maps the decoded report entry without a copy of it and
// writes in batches, so its live memory stays below step8MaxBytes for a
// report entry of the report limit, with many dependencies and targets or
// with long values that grow as JSON text (U+2028, quotes); each statement
// holds at most batchBytes of values plus one row.
func TestStep8Memory(t *testing.T) {
	for _, c := range append(step8Shapes(), step8ShortValues) {
		t.Run(c.name, func(t *testing.T) {
			files, size := c.files()
			if size < step8ReportMax*9/10 || size > 2*step8ReportMax {
				t.Fatalf("the entry has about %d bytes as JSON, want about the report limit %d", size, step8ReportMax)
			}
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			base := int(m.HeapAlloc)
			q := &memQuerier{every: c.every}
			b := &batch{ctx: context.Background(), q: q, repoID: 1, jobID: uuid.New(), base: "main", now: time.Now()}
			warns := 0
			if err := mapPackageFiles(files, nil, func(string, string) { warns++ }, b.add); err != nil {
				t.Fatal(err)
			}
			if err := b.flush(); err != nil {
				t.Fatal(err)
			}
			runtime.KeepAlive(files)
			if warns != 0 || q.usages == 0 || q.targets == 0 {
				t.Fatalf("%d usages, %d targets, %d warnings", q.usages, q.targets, warns)
			}
			growth := q.maxHeap - base
			t.Logf("%d usages, %d targets, %d statements: live heap growth %d KiB, largest statement %d KiB",
				q.usages, q.targets, q.statements, growth>>10, q.maxStmt>>10)
			if growth > step8MaxBytes {
				t.Errorf("step 8 grew the live heap by %d bytes, above %d", growth, step8MaxBytes)
			}
			// One row: 14 values of at most 4096 bytes, or one target.
			if q.maxStmt > batchBytes+14*MaxValueBytes {
				t.Errorf("a statement has %d bytes of values, above %d", q.maxStmt, batchBytes+14*MaxValueBytes)
			}
			if q.maxUsages > usageBatch || q.maxTargets > targetBatch {
				t.Errorf("a statement has %d usages or %d targets", q.maxUsages, q.maxTargets)
			}
		})
	}
}

const step8ReportMax = 16 << 20 // limits.uploads.reportMaxBytes, initial

// step8Shape is a report entry of the memory tests of step 8.
type step8Shape struct {
	name  string
	files func() ([]ManagerFiles, int) // the entry and its JSON size
	every int                          // measure at each every-th statement
}

// step8Shapes are the report entries of the memory tests of step 8, each
// about at the report limit.
func step8Shapes() []step8Shape {
	return []step8Shape{
		{"many dependencies and targets", func() ([]ManagerFiles, int) {
			deps := make([]any, MaxUsages)
			size := 0
			for i := range deps {
				ups := make([]any, 3)
				for j := range ups {
					ups[j] = testObject{{"updateType", "minor"}, {"newVersion", fmt.Sprintf("1.%d.%d", i, j)},
						{"branchName", fmt.Sprintf("renovate/dep-%d-%d", i, j)}}
				}
				deps[i] = testObject{{"depName", fmt.Sprintf("dep-%d", i)}, {"datasource", "npm"},
					{"currentValue", "^1.0.0"}, {"updates", ups}}
				size += 50 + 3*65
			}
			return []ManagerFiles{{Manager: "npm", Files: []any{testObject{{"packageFile", "package.json"}, {"deps", deps}}}}}, size
		}, 20},
		{"long escaped values", func() ([]ManagerFiles, int) {
			long := strings.Repeat("\u2028", 1365) // 4095 bytes, 8190 bytes as JSON
			quotes := strings.Repeat(`"`, 4096)    // 8192 bytes as JSON
			file := strings.Repeat("\u2028", 1365)
			deps := make([]any, 600)
			size := 0
			for i := range deps {
				ups := []any{testObject{{"newValue", quotes}, {"newDigest", long}, {"branchName", fmt.Sprintf("renovate/x-%d", i)}}}
				deps[i] = testObject{{"depName", fmt.Sprintf("x-%d", i)}, {"datasource", "npm"}, {"currentValue", long},
					{"sourceUrl", long}, {"deprecationMessage", quotes}, {"skipReason", long}, {"updates", ups}}
				size += 6 * 8192
			}
			return []ManagerFiles{{Manager: "npm", Files: []any{testObject{{"packageFile", file}, {"deps", deps}}}}}, size
		}, 1},
		{"long update targets", func() ([]ManagerFiles, int) {
			v := strings.Repeat("v", MaxValueBytes)
			deps := make([]any, 16)
			for i := range deps {
				ups := make([]any, 63)
				for j := range ups {
					ups[j] = testObject{{"updateType", v}, {"newVersion", v}, {"newDigest", v}, {"newValue", v},
						{"branchName", fmt.Sprintf("renovate/t-%d", j)}}
				}
				deps[i] = testObject{{"depName", fmt.Sprintf("big%d", i)}, {"datasource", "npm"}, {"updates", ups}}
			}
			return []ManagerFiles{{Manager: "npm", Files: []any{testObject{{"packageFile", "package.json"}, {"deps", deps}}}}}, 16 * 63 * 4 * MaxValueBytes
		}, 1},
	}
}

// step8ShortValues has values of one byte: the number of the rows ends the
// batches, not the bytes of their values. Its statements are small, so it
// has no part in the test with PostgreSQL.
var step8ShortValues = step8Shape{"short values", func() ([]ManagerFiles, int) {
	// Not MaxTargets: a statement then ends within the targets of a usage.
	ups := make([]any, MaxTargets-1)
	for i := range ups {
		ups[i] = testObject{{"branchName", "b"}}
	}
	const full = 640 // the last usages have these targets
	deps := make([]any, MaxUsages)
	for i := range deps {
		deps[i] = testObject{{"depName", "d"}, {"datasource", "n"}}
		if i >= MaxUsages-full {
			deps[i] = testObject{{"depName", "d"}, {"datasource", "n"}, {"updates", ups}}
		}
	}
	return []ManagerFiles{{Manager: "m", Files: []any{testObject{{"packageFile", "p"}, {"deps", deps}}}}},
		33*MaxUsages + full*19*len(ups)
}, 20}

// Spec 7.6 step 2 ("writes the index in batches of at most 1000 usages,
// 5000 update targets and 1.5 MiB of values") and Spec 7.7 "Index writes": a
// batch of update targets also ends at batchBytes of values, within the
// targets of a usage. A batch of five usages with 63 targets each, with
// updateType, newVersion, newDigest and newValue of MaxValueBytes, has
// about 5 MiB of target values (each usage just below MaxTargetBytes): they
// go in more than one statement, and each statement holds at most
// batchBytes of values plus one target.
func TestTargetBatchBytes(t *testing.T) {
	v := strings.Repeat("v", MaxValueBytes)
	ups := make([]any, 63)
	for i := range ups {
		ups[i] = testObject{{"updateType", v}, {"newVersion", v}, {"newDigest", v}, {"newValue", v},
			{"branchName", fmt.Sprintf("renovate/t-%d", i)}}
	}
	deps := make([]any, 5)
	for i := range deps {
		deps[i] = testObject{{"depName", fmt.Sprintf("big%d", i)}, {"datasource", "npm"}, {"updates", ups}}
	}
	files := []ManagerFiles{{Manager: "npm", Files: []any{testObject{{"packageFile", "package.json"}, {"deps", deps}}}}}
	q := &memQuerier{}
	b := &batch{ctx: context.Background(), q: q, repoID: 1, jobID: uuid.New(), base: "main", now: time.Now()}
	var warns []string
	if err := mapPackageFiles(files, nil, func(where, rule string) { warns = append(warns, where+": "+rule) }, b.add); err != nil {
		t.Fatal(err)
	}
	if err := b.flush(); err != nil {
		t.Fatal(err)
	}
	// All targets are written: no value fails its check.
	if len(warns) != 0 || q.usages != len(deps) || q.targets != len(deps)*len(ups) {
		t.Fatalf("%d usages, %d targets, warnings %q", q.usages, q.targets, warns)
	}
	one := 4*MaxValueBytes + len("renovate/t-62") + len(StateUnknown)
	if len(q.targetStmts) < 2 {
		t.Fatalf("%d target statements for %d bytes of target values, want more than 1", len(q.targetStmts), q.targets*one)
	}
	for i, n := range q.targetStmts {
		if n > batchBytes+one {
			t.Errorf("target statement %d has %d bytes of values, above %d", i, n, batchBytes+one)
		}
	}
}
