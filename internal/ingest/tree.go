package ingest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
)

// Memory limits of the decoded JSON (Spec 7.6 step 2, Spec 11.5.3 TM-14).
//
// The values of a decoded JSON text take more memory than its bytes: in a
// list of numbers ([0,0,...]) each element of 2 bytes takes 16 bytes or
// more. The decoder therefore counts the memory of the values that it keeps
// and stops at a limit, whatever the shape of the JSON. (Design decision,
// ADR-037.)
const (
	// ReportMemoryFactor gives the memory limit of the decoded report
	// entry: ReportMemoryFactor times the report limit (64 MiB for the
	// initial 16 MiB).
	ReportMemoryFactor = 4
	// DecodeMaxMemory is the memory limit of the values of one Decode call
	// (a debug log line of up to maxLineBytes).
	//
	// Spec 7.6 step 2 (initial). Design decision, ADR-040: the values of a
	// log line are outside the report memory budget, together with the text
	// of the line (16 MiB). A JSON line of the CLI takes at most about 3
	// times its text, so a genuine line of 10 MiB still decodes.
	DecodeMaxMemory = 32 << 20
	// ReportBudgetEntries gives the report memory budget of one process
	// (Options.ReportMemoryBytes): the memory limit of ReportBudgetEntries
	// entries (128 MiB for the initial report limit of 16 MiB).
	ReportBudgetEntries = 2
)

// entryMemoryLimit is the memory limit of the decoded report entry for the
// report limit reportMax: ReportMemoryFactor times reportMax, at most
// math.MaxInt64.
func entryMemoryLimit(reportMax int64) int64 {
	return mulSat(max(reportMax, 1), ReportMemoryFactor)
}

// mulSat is a*b for a, b > 0, at most math.MaxInt64.
func mulSat(a, b int64) int64 {
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

// errMemoryLimit is the memory limit of a decode.
var errMemoryLimit = errors.New("ingest: the decoded JSON is above its memory limit")

// The memory that the tree counts for each value (64-bit Go): an element of
// a []any or the box of a string or a json.Number is 16 bytes, a Member 32
// bytes, the box of an Object or a []any 24 bytes. A string and the text of
// a number count their bytes too, rounded up to the size class of the Go
// allocator (allocSize). A slice counts the array of its capacity
// (arraySize), and while it grows also the old array (grow).
const (
	sizeAny    = 16
	sizeMember = 32
	sizeSlice  = 24
)

// sizeClasses are the object sizes of the Go allocator up to 32 KiB
// (internal/runtime/gc/sizeclasses.go of Go 1.26). An object of n bytes
// takes the first size that is not below n; a larger object takes whole
// pages of 8 KiB.
var sizeClasses = [...]int64{8, 16, 24, 32, 48, 64, 80, 96, 112, 128, 144, 160, 176, 192, 208, 224, 240, 256, 288,
	320, 352, 384, 416, 448, 480, 512, 576, 640, 704, 768, 896, 1024, 1152, 1280, 1408, 1536, 1792, 2048, 2304, 2688,
	3072, 3200, 3456, 4096, 4864, 5376, 6144, 6528, 6784, 6912, 8192, 9472, 9728, 10240, 10880, 12288, 13568, 14336,
	16384, 18432, 19072, 20480, 21760, 24576, 27264, 28672, 32768}

// allocSize is the memory that the Go allocator takes for the n bytes of a
// string: n rounded up to its size class (33 bytes take 48). The tree
// counts this size, not n, so that the count of an entry is not below its
// memory (Spec 7.6 step 2). A string below 16 bytes counts 16 bytes: the
// tiny allocator puts it in a block of 16 bytes with other small objects,
// and without that allocator (the race detector) it takes 16 bytes.
func allocSize(n int) int64 {
	if n <= 0 {
		return 0
	}
	if n < 16 {
		return 16
	}
	const page = 8 << 10
	if m := int64(n); m > sizeClasses[len(sizeClasses)-1] {
		return (m + page - 1) / page * page
	}
	i, _ := slices.BinarySearch(sizeClasses[:], int64(n))
	return sizeClasses[i]
}

// arraySize is the memory that the Go allocator takes for an array of n
// bytes with pointers: above 512 bytes, it puts a header of 8 bytes in
// front of the array, so 64 elements of 16 bytes (1024 bytes) take the size
// class of 1152 bytes. An array of whole pages has no header.
//
// Spec 7.6 step 2. Design decision, ADR-040: without the header, a count of
// 64 MiB was up to 76 MiB of memory.
func arraySize(n int64) int64 {
	if n > 512 && n <= sizeClasses[len(sizeClasses)-1]-8 {
		n += 8
	}
	return allocSize(int(n))
}

// The tree interns short keys, strings and numbers: a report repeats the
// same keys and values (depName, "npm", 0) many times, and one copy of each
// keeps the memory of a valid report low. Each map has at most internMax
// entries of at most internMaxLen bytes.
const (
	internMax    = 1024
	internMaxLen = 32
)

// tree builds the values of a JSON text with the strict decoder of Spec 7.6
// step 2 (jsonScanner: depth MaxDepth, strings cut at MaxStringBytes) and
// counts their memory: more than limit bytes give errMemoryLimit. The values
// are those of Decode: Object, []any, string, json.Number, bool and nil.
type tree struct {
	s           *jsonScanner
	used, limit int64

	keys map[string]string
	strs map[string]any
	nums map[string]any

	// objs and arrs are the stacks of the objects and lists that the tree
	// builds; member and elem add a value to the top one. Two functions
	// for the whole tree, so that a value allocates only what it keeps.
	objs   []Object
	arrs   [][]any
	member func(key string, depth int) error
	elem   func(depth int) error
}

func newTree(s *jsonScanner, limit int64) *tree {
	t := &tree{s: s, limit: limit, keys: map[string]string{}, strs: map[string]any{}, nums: map[string]any{}}
	t.member = func(key string, depth int) error {
		v, err := t.value(depth)
		if err != nil {
			return err
		}
		top := &t.objs[len(t.objs)-1]
		if *top, err = grow(t, *top, sizeMember); err != nil {
			return err
		}
		*top = append(*top, Member{Key: key, Value: v})
		return nil
	}
	t.elem = func(depth int) error {
		v, err := t.value(depth)
		if err != nil {
			return err
		}
		top := &t.arrs[len(t.arrs)-1]
		if *top, err = grow(t, *top, sizeAny); err != nil {
			return err
		}
		*top = append(*top, v)
		return nil
	}
	return t
}

// grow makes room for one more element of size bytes in a full slice: it
// doubles the capacity. It counts the new array before it allocates it, and
// the old array until its elements are in the new one: both live during the
// copy (ADR-040). Thus the arrays of the tree never use more than the
// count, and their allocations in all are at most about two times the
// highest count.
func grow[T any](t *tree, s []T, size int64) ([]T, error) {
	if len(s) < cap(s) {
		return s, nil
	}
	n := max(4, 2*len(s))
	if err := t.charge(arraySize(int64(n) * size)); err != nil {
		return s, err
	}
	grown := make([]T, len(s), n)
	copy(grown, s)
	t.used -= arraySize(int64(len(s)) * size)
	return grown, nil
}

// charge counts n bytes of kept values.
func (t *tree) charge(n int64) error {
	t.used += n
	if t.used > t.limit {
		return errMemoryLimit
	}
	return nil
}

// value reads one value at depth and keeps it.
func (t *tree) value(depth int) (any, error) {
	s := t.s
	b, err := s.peek()
	if err != nil {
		return nil, unexpectedEOF(err)
	}
	switch {
	case b == '{':
		t.objs = append(t.objs, Object{})
		err := s.object(depth, t.member)
		n := len(t.objs) - 1
		obj := t.objs[n]
		t.objs[n] = nil
		t.objs = t.objs[:n]
		if err != nil {
			return nil, err
		}
		return obj, t.charge(sizeSlice)
	case b == '[':
		t.arrs = append(t.arrs, []any{})
		err := s.array(depth, t.elem)
		n := len(t.arrs) - 1
		arr := t.arrs[n]
		t.arrs[n] = nil
		t.arrs = t.arrs[:n]
		if err != nil {
			return nil, err
		}
		return arr, t.charge(sizeSlice)
	case b == '"':
		s.buf = s.buf[:0]
		if err := s.strInto(true); err != nil {
			return nil, err
		}
		return t.intern(t.strs, false)
	case b == '-' || b >= '0' && b <= '9':
		s.whole = true
		err := s.numberInto(true)
		s.whole = false
		if err == nil {
			err = s.memErr // the buffer of the number (keepByte)
		}
		s.memErr = nil
		if err != nil {
			return nil, err
		}
		return t.intern(t.nums, true)
	}
	return s.value(depth, true) // true, false, null or a syntax error
}

// intern returns the string or number of s.buf as a boxed value; a short
// value comes from the map m if it is there. A string is cut at
// MaxStringBytes, a number is kept whole.
func (t *tree) intern(m map[string]any, number bool) (any, error) {
	buf := t.s.buf
	if len(buf) <= internMaxLen {
		if v, ok := m[string(buf)]; ok {
			return v, nil
		}
	}
	// Count before the allocation; a cut string counts the bytes of buf
	// (string(buf) allocates them all), rounded up to their size class.
	if err := t.charge(sizeAny + allocSize(len(buf))); err != nil {
		return nil, err
	}
	var v any
	if number {
		v = json.Number(string(buf))
	} else {
		v = cut(string(buf))
	}
	if len(buf) <= internMaxLen && len(m) < internMax {
		m[string(buf)] = v
	}
	return v, nil
}

// key returns the key of a member, interned if it is short.
func (t *tree) key(buf []byte) (string, error) {
	if len(buf) <= internMaxLen {
		if k, ok := t.keys[string(buf)]; ok {
			return k, nil
		}
	}
	if err := t.charge(allocSize(len(buf))); err != nil {
		return "", err
	}
	k := cut(string(buf))
	if len(buf) <= internMaxLen && len(t.keys) < internMax {
		t.keys[k] = k
	}
	return k, nil
}

// end checks that no data comes after the JSON value.
func (t *tree) end() error {
	if _, err := t.s.peek(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("ingest: data after the JSON value")
		}
		return err
	}
	return nil
}

// Decode decodes one JSON value with the strict decoder of Spec 7.6 step 2:
// at most MaxDepth levels, unknown fields are kept (the caller ignores
// them), each string is cut at MaxStringBytes. Data after the value is an
// error. The values are Object, []any, string, json.Number, bool and nil.
// The values use at most DecodeMaxMemory bytes, else the decode fails.
func Decode(data []byte) (any, error) {
	s := &jsonScanner{r: bufio.NewReaderSize(bytes.NewReader(data), min(max(len(data), 16), 64<<10))}
	t := newTree(s, DecodeMaxMemory)
	s.tree = t
	v, err := t.value(0)
	if err != nil {
		return nil, err
	}
	if err := t.end(); err != nil {
		return nil, err
	}
	return v, nil
}

// reportFields are the members of the report entry that the ingest reads
// (Spec 7.6 "Inputs"); the decode drops the others.
var reportFields = []string{"problems", "branches", "packageFiles", "libYearsWithStatus", "platform",
	"defaultBranch", "dependencyDashboardIssue", "configFileName", "status", "onboardingPrNumber"}

// errReportTooLarge is the report limit of Spec 7.5 (step 1 of Spec 7.6).
var errReportTooLarge = errors.New("ingest: the report is above the limit")

// reportReadError is an error of the log store while the decode reads the
// report: the task retries, the report is not "not used".
type reportReadError struct{ err error }

func (e *reportReadError) Error() string { return "reading the report: " + e.err.Error() }
func (e *reportReadError) Unwrap() error { return e.err }

// reportData is what the ingest reads of a report (Spec 7.6 steps 2 and 3).
type reportData struct {
	// repositories is true when the first member repositories of the
	// report is an object.
	repositories bool
	// entry is the first member of repositories whose key is the job
	// repository (without case) and whose value is an object, with only
	// the first member of each name of reportFields; nil if there is none.
	entry Object
	// others counts the other members of repositories.
	others int
	// memory is the memory that the values of entry use (counted).
	memory int64
}

// decodeReport reads the report from r as a stream with the strict decoder
// of Spec 7.6 step 2 and at most limit bytes (Spec 7.5), and keeps only the
// entry of the repository fullName (step 3) with the members of
// reportFields. The values of the entry use at most memLimit bytes, else
// the decode fails with errMemoryLimit. The other values are checked (the
// syntax, the depth) and dropped, so they use no memory.
func decodeReport(r io.Reader, limit, memLimit int64, fullName string) (*reportData, error) {
	er := &errReader{r: r}
	cr := &countReader{r: er, limit: limit}
	s := &jsonScanner{r: bufio.NewReaderSize(cr, 64<<10)}
	t := newTree(s, memLimit)
	d, err := t.report(fullName)
	if err != nil {
		// Read the rest up to the limit, so that a report above the limit
		// gives errReportTooLarge whatever its content.
		_, _ = io.Copy(io.Discard, cr)
	}
	switch {
	case er.err != nil:
		return nil, &reportReadError{err: er.err}
	case cr.n > limit:
		return nil, errReportTooLarge
	case err != nil:
		return nil, err
	}
	return d, nil
}

// report reads the report: the object repositories and in it the entry of
// fullName.
func (t *tree) report(fullName string) (*reportData, error) {
	s := t.s
	d := &reportData{}
	b, err := s.peek()
	if err != nil {
		return nil, unexpectedEOF(err)
	}
	if b != '{' {
		err = s.skip(0)
	} else {
		seen, found := false, false
		err = s.object(0, func(key string, depth int) error {
			if key != "repositories" || seen {
				return s.skip(depth)
			}
			seen = true
			if b, err := s.peek(); err != nil || b != '{' {
				return s.skip(depth)
			}
			d.repositories = true
			return s.object(depth, func(key string, depth int) error {
				if b, err := s.peek(); err == nil && b == '{' && !found && strings.EqualFold(key, fullName) {
					found = true
					var err error
					d.entry, err = t.entry(depth)
					return err
				}
				d.others++
				return s.skip(depth)
			})
		})
	}
	if err != nil {
		return nil, err
	}
	if err := t.end(); err != nil {
		return nil, err
	}
	d.memory = t.used
	return d, nil
}

// entry reads the report entry of the job repository and keeps the first
// member of each name of reportFields.
func (t *tree) entry(depth int) (Object, error) {
	s := t.s
	s.tree = t
	defer func() { s.tree = nil }()
	entry := Object{}
	err := s.object(depth, func(key string, depth int) error {
		if !slices.Contains(reportFields, key) || slices.ContainsFunc(entry, func(m Member) bool { return m.Key == key }) {
			return s.skip(depth)
		}
		v, err := t.value(depth)
		if err != nil {
			return err
		}
		if entry, err = grow(t, entry, sizeMember); err != nil {
			return err
		}
		entry = append(entry, Member{Key: key, Value: v})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entry, t.charge(sizeSlice)
}
