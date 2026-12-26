package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// referenceDecode is the strict decoder of Spec 7.6 step 2 on the tokens
// of encoding/json, as Decode was before the memory limit: the reference of
// TestDecodeReference.
func referenceDecode(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	v, err := referenceValue(d, 0)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the JSON value")
	}
	return v, nil
}

func referenceValue(d *json.Decoder, depth int) (any, error) {
	tok, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		if depth+1 > MaxDepth {
			return nil, errTooDeep
		}
		switch t {
		case '{':
			obj := Object{}
			for d.More() {
				kt, err := d.Token()
				if err != nil {
					return nil, err
				}
				key, ok := kt.(string)
				if !ok {
					return nil, fmt.Errorf("object key is %T", kt)
				}
				v, err := referenceValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				obj = append(obj, Member{Key: cut(key), Value: v})
			}
			_, err := d.Token()
			return obj, err
		case '[':
			arr := []any{}
			for d.More() {
				v, err := referenceValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			_, err := d.Token()
			return arr, err
		}
		return nil, fmt.Errorf("unexpected %v", t)
	case string:
		return cut(t), nil
	}
	return tok, nil
}

// decodeCases are valid and invalid JSON texts for the reference tests.
func decodeCases() []string {
	long := strings.Repeat("é", MaxStringBytes)
	return []string{
		`{}`, `[]`, `0`, `-0`, `1.5e+10`, `-12.0E-3`, `true`, `false`, `null`, `"x"`, ` [ 1 , 2 ] `,
		`{"a":1,"a":2,"b":[{},[],"s",null,true]}`,
		`{"k\u0000":"v\u0000","😀":"\ud800","x":"\ud800A","y":"\udc00\ud800"}`,
		"\"bad \xff utf8 \xc3\"", "{\"\xff\":1}", `"\"\\\/\b\f\n\r\t"`,
		`"` + long + `"`, `{"` + long + `":1}`, `1` + strings.Repeat("0", 70000),
		`"` + strings.Repeat("a", MaxStringBytes) + `é"`,
		strings.Repeat("[", 64) + strings.Repeat("]", 64),
		strings.Repeat(`{"a":`, 63) + `1` + strings.Repeat("}", 63),
		// Invalid.
		``, ` `, `{"a":1,}`, `[1,]`, `01`, `1.`, `-`, `+1`, `.5`, `1e`, `[1 2]`, `{"a" 1}`, `{1:2}`, `tru`,
		`nul`, `{}x`, `{} {}`, `"abc`, "\"\x01\"", `"\q"`, `"\u12"`, `{"a":`, `[`, `]`, `{"a":1}}`,
		strings.Repeat("[", 65) + strings.Repeat("]", 65), "\ufeff{}",
	}
}

// TestDecodeReference checks that Decode, the streaming decoder with the
// memory limit (Spec 7.6 step 2), gives the values and the errors of the
// decoder on the tokens of encoding/json.
func TestDecodeReference(t *testing.T) {
	cases := append(decodeCases(), string(readFixture(t, "report.json")))
	for i, c := range cases {
		want, wantErr := referenceDecode([]byte(c))
		got, err := Decode([]byte(c))
		if (err != nil) != (wantErr != nil) {
			t.Errorf("case %d %.40q: error %v, reference %v", i, c, err, wantErr)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("case %d %.40q: %.200v, reference %.200v", i, c, got, want)
		}
	}
}

// FuzzDecodeReference compares Decode with the reference decoder.
func FuzzDecodeReference(f *testing.F) {
	for _, c := range decodeCases() {
		f.Add([]byte(c))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		want, wantErr := referenceDecode(data)
		got, err := Decode(data)
		if (err != nil) != (wantErr != nil) || err == nil && !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: %v %v, reference %v %v", data, got, err, want, wantErr)
		}
	})
}

// referenceReport is the report read of loadReport before the stream:
// the decoded report, the first member repositories, its entry of
// fullName, with the members of reportFields.
func referenceReport(data []byte, fullName string) (*reportData, error) {
	v, err := referenceDecode(data)
	if err != nil {
		return nil, err
	}
	root, _ := v.(Object)
	repos, ok := root.Object("repositories")
	d := &reportData{repositories: ok}
	for _, m := range repos {
		obj, isObj := m.Value.(Object)
		if d.entry == nil && isObj && strings.EqualFold(m.Key, fullName) {
			d.entry = Object{}
			for _, f := range obj {
				if _, dup := d.entry.Get(f.Key); slices.Contains(reportFields, f.Key) && !dup {
					d.entry = append(d.entry, f)
				}
			}
			continue
		}
		d.others++
	}
	return d, nil
}

// TestDecodeReportReference checks the stream read of the report (Spec 7.6
// steps 2 and 3) against the read of the whole decoded report: the same
// entry with the members of "Inputs", the same count of other entries, the
// same errors.
func TestDecodeReportReference(t *testing.T) {
	fixture := string(readFixture(t, "report.json"))
	cases := []string{
		fixture,
		strings.Replace(fixture, fixtureRepo, strings.ToUpper(fixtureRepo), 1),
		`{"repositories":{"a/b":{"status":"activated","x":[0,0],"status":"disabled","problems":[{"a":1,"a":2}]}}}`,
		`{"repositories":{"a/b":5,"o/p":{},"A/B":{"defaultBranch":"main"},"a/b":{"status":"x"}}}`,
		`{"repositories":{"a/b":{}}}`, `{"repositories":{}}`, `{"repositories":[]}`, `[]`, `5`,
		`{"repositories":5,"repositories":{"a/b":{}}}`, `{"x":{"repositories":{"a/b":{}}}}`,
		`{"repositories":{"a/b":{"packageFiles":{"npm":[{"deps":[{"currentValue":1` + strings.Repeat("0", 70000) + `}]}]}}}}`,
		`{"repositories":{"a/b":{"status":"activated"}}} x`, `{"repositories":{"a/b":{"status":"activated"}}`,
		`{"repositories":{"o/p":` + strings.Repeat("[", 63) + strings.Repeat("]", 63) + `}}`,
		`{"repositories":{"o/p":` + strings.Repeat("[", 64) + strings.Repeat("]", 64) + `}}`,
	}
	for i, c := range cases {
		for _, name := range []string{fixtureRepo, "a/b"} {
			want, wantErr := referenceReport([]byte(c), name)
			got, err := decodeReport(strings.NewReader(c), ReportMaxBytes, DecodeMaxMemory, name)
			if (err != nil) != (wantErr != nil) {
				t.Errorf("case %d %s: error %v, reference %v", i, name, err, wantErr)
				continue
			}
			if err != nil {
				continue
			}
			if got.memory <= 0 && got.entry != nil {
				t.Errorf("case %d %s: no memory counted", i, name)
			}
			got.memory = 0
			if !reflect.DeepEqual(got, want) {
				t.Errorf("case %d %s: %+v, reference %+v", i, name, got, want)
			}
		}
	}
}

// TestDecodeReportLimits checks the size limit of the report (Spec 7.5)
// and the memory limit of the entry (Spec 7.6 step 2): a report above the
// size limit gives errReportTooLarge whatever its content, an entry above
// the memory limit gives errMemoryLimit, an error of the store goes up.
func TestDecodeReportLimits(t *testing.T) {
	// The string at the end is above the memory of the smaller arrays of the
	// list (TestDecodeReportGrowth), so the last count is the highest.
	report := `{"repositories":{"a/b":{"problems":[` + strings.Repeat(`0,`, 1000) + `"` + strings.Repeat("x", 60000) + `"]}}}`
	if _, err := decodeReport(strings.NewReader(report), int64(len(report))-1, DecodeMaxMemory, "a/b"); !errors.Is(err, errReportTooLarge) {
		t.Errorf("above the size limit: %v", err)
	}
	if _, err := decodeReport(strings.NewReader(report+"x"), int64(len(report))+1, DecodeMaxMemory, "a/b"); errors.Is(err, errReportTooLarge) || err == nil {
		t.Errorf("data after the value at the size limit: %v", err)
	}
	if _, err := decodeReport(strings.NewReader(`[`+report), int64(len(report)), DecodeMaxMemory, "a/b"); !errors.Is(err, errReportTooLarge) {
		t.Errorf("invalid and above the size limit: %v", err)
	}
	d, err := decodeReport(strings.NewReader(report), int64(len(report)), DecodeMaxMemory, "a/b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeReport(strings.NewReader(report), int64(len(report)), d.memory-1, "a/b"); !errors.Is(err, errMemoryLimit) {
		t.Errorf("above the memory limit: %v", err)
	}
	if _, err := decodeReport(strings.NewReader(report), int64(len(report)), d.memory, "a/b"); err != nil {
		t.Errorf("at the memory limit: %v", err)
	}
	// The members that the ingest does not read and the other entries use
	// no memory.
	other := `{"repositories":{"o/p":{"problems":[` + strings.Repeat(`0,`, 1000) + `0]},"a/b":{"x":[` +
		strings.Repeat(`0,`, 1000) + `0]}}}`
	if _, err := decodeReport(strings.NewReader(other), ReportMaxBytes, 64, "a/b"); err != nil {
		t.Errorf("dropped values count: %v", err)
	}
	deep := string(hostileReport(1000, "a/b", "branches", "[", deepItem, ",", "]"))
	if _, err := decodeReport(strings.NewReader(deep), ReportMaxBytes, DecodeMaxMemory, "a/b"); err != nil {
		t.Errorf("at the depth limit: %v", err)
	}
	deeper := strings.Replace(deep, deepItem, "["+deepItem+"]", 1)
	if _, err := decodeReport(strings.NewReader(deeper), ReportMaxBytes, DecodeMaxMemory, "a/b"); !errors.Is(err, errTooDeep) {
		t.Errorf("above the depth limit: %v", err)
	}
	storeErr := errors.New("store down")
	_, err = decodeReport(io.MultiReader(strings.NewReader(`{"repositories":`), iotestErr{storeErr}), ReportMaxBytes, DecodeMaxMemory, "a/b")
	var re *reportReadError
	if !errors.As(err, &re) || !errors.Is(err, storeErr) {
		t.Errorf("store error: %v", err)
	}
}

type iotestErr struct{ err error }

func (e iotestErr) Read([]byte) (int, error) { return 0, e.err }

// hostileReport returns a report of size bytes whose entry of fullName has
// the member key with the value prefix, item repeated with sep, suffix.
func hostileReport(size int, fullName, key, prefix, item, sep, suffix string) []byte {
	head := `{"repositories":{"` + fullName + `":{"` + key + `":` + prefix
	tail := suffix + `}}}`
	n := (size - len(head) - len(tail) + len(sep)) / (len(item) + len(sep))
	var b bytes.Buffer
	b.Grow(size)
	b.WriteString(head)
	b.WriteString(strings.Repeat(item+sep, n-1))
	b.WriteString(item)
	b.WriteString(tail)
	return b.Bytes()
}

// deepItem is a list nested to the depth limit of 64 levels: the report,
// repositories, the entry and the list of the member are 4 levels, each
// item adds 60.
var deepItem = strings.Repeat("[", 60) + "0" + strings.Repeat("]", 60)

// hostileShapes are the report shapes of ST-14 (Spec 13.3) that the old
// decoder held at 13 to 19 times their size in memory.
func hostileShapes() []struct {
	name                           string
	key, prefix, item, sep, suffix string
} {
	return []struct {
		name                           string
		key, prefix, item, sep, suffix string
	}{
		{"numbers", "problems", "[", "0", ",", "]"},
		{"lists", "packageFiles", "[", "[]", ",", "]"},
		{"keys", "libYearsWithStatus", "{", `"a":0`, ",", "}"},
		{"deep", "branches", "[", deepItem, ",", "]"},
		{"unknown member", "x", "[", "0", ",", "]"},
	}
}

// measure runs fn and gives its allocation in all.
func measure(fn func()) uint64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestDecodeReportMemory is the decoder part of ST-14 (Spec 13.3, Spec 7.6
// step 2, Spec 11.5.3 TM-14): the hostile report shapes at the report limit
// of 16 MiB allocate at most two times the memory limit of the entry plus
// the read buffers, whatever their shape; a valid report of 15 MiB is in
// the limit. The old decoder allocated 375 MiB to 1.7 GiB for these shapes.
func TestDecodeReportMemory(t *testing.T) {
	const limit = ReportMemoryFactor * ReportMaxBytes
	for _, h := range hostileShapes() {
		data := hostileReport(ReportMaxBytes, "a/b", h.key, h.prefix, h.item, h.sep, h.suffix)
		var err error
		alloc := measure(func() { _, err = decodeReport(bytes.NewReader(data), ReportMaxBytes, limit, "a/b") })
		if h.key == "x" {
			if err != nil {
				t.Errorf("%s: %v", h.name, err)
			}
		} else if !errors.Is(err, errMemoryLimit) {
			t.Errorf("%s: %v, want the memory limit", h.name, err)
		}
		if alloc > 2*limit+8<<20 {
			t.Errorf("%s: the decode of %d bytes allocates %d MiB", h.name, len(data), alloc>>20)
		}
		t.Logf("%s: %d bytes, %d MiB allocated, %v", h.name, len(data), alloc>>20, err)
	}

	data := validReport(15 << 20)
	var d *reportData
	var err error
	alloc := measure(func() { d, err = decodeReport(bytes.NewReader(data), ReportMaxBytes, limit, fixtureRepo) })
	if err != nil {
		t.Fatalf("a valid report of %d bytes: %v", len(data), err)
	}
	if d.memory > 3*int64(len(data)) || alloc > uint64(2*d.memory)+8<<20 {
		t.Errorf("a valid report of %d bytes uses %d bytes and allocates %d bytes", len(data), d.memory, alloc)
	}
	t.Logf("valid: %d bytes, memory %d (%.2f times), %d MiB allocated", len(data), d.memory,
		float64(d.memory)/float64(len(data)), alloc>>20)
}

// validReport is the fixture report with package files of distinct
// dependencies up to size bytes (compact JSON, the worst case of a valid
// report for the memory).
func validReport(size int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"repositories":{"` + fixtureRepo + `":{"status":"activated","defaultBranch":"main","packageFiles":{"npm":[`)
	for i := 0; b.Len() < size-200; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"packageFile":"packages/p%d/package.json","deps":[`, i)
		for j := range 40 {
			if j > 0 {
				b.WriteByte(',')
			}
			n := fmt.Sprintf("pkg-%d-%d", i, j)
			fmt.Fprintf(&b, `{"depType":"dependencies","depName":%q,"currentValue":"%d.%d.%d","datasource":"npm",`+
				`"packageName":%q,"sourceUrl":"https://github.com/org%d/%s","mostRecentTimestamp":"2026-04-01T21:01:20.458Z",`+
				`"isAbandoned":false,"updates":[{"newVersion":"4.18.1","newValue":"4.18.1","updateType":"minor",`+
				`"branchName":"renovate/%s-4.x"}]}`, n, i%20, j, i%99, n, i, n, n)
		}
		b.WriteString(`]}`)
	}
	b.WriteString(`]}}}}`)
	return b.Bytes()
}

// TestReportReservation checks the report memory budget of the Ingester
// (Spec 7.6 step 2): a reservation waits while the budget is used, a
// reservation above the budget is cut to it, shrink and release give the
// memory back.
func TestReportReservation(t *testing.T) {
	g := New(Options{ReportMaxBytes: 1 << 20, ReportMemoryBytes: 8 << 20})
	ctx := context.Background()
	a, err := g.reserveReport(ctx, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.reserveReport(ctx, 4<<20)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := g.reserveReport(short, 1); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a reservation above the budget: %v", err)
	}
	a.shrink(1 << 20)
	c, err := g.reserveReport(ctx, 3<<20)
	if err != nil {
		t.Fatal(err)
	}
	a.release()
	a.release()
	b.release()
	c.release()
	if g.reportMemUsed.Load() != 0 || g.reportMemPeak.Load() != 8<<20 {
		t.Errorf("used %d, peak %d", g.reportMemUsed.Load(), g.reportMemPeak.Load())
	}
	big, err := g.reserveReport(ctx, 1<<30)
	if err != nil || big.n != 8<<20 {
		t.Fatalf("a reservation above the budget is %d: %v", big.n, err)
	}
	big.release()
}

// TestReportItemsValid checks that the cap of the converted list elements
// (MaxReportItems, Spec 7.6 "Ingest steps") does not cut a valid report at
// the report limit of 16 MiB: the fixture report with package files of
// distinct dependencies (validReport) has fewer elements.
func TestReportItemsValid(t *testing.T) {
	d, err := decodeReport(bytes.NewReader(validReport(ReportMaxBytes-32<<10)), ReportMaxBytes,
		entryMemoryLimit(ReportMaxBytes), fixtureRepo)
	if err != nil || d.entry == nil {
		t.Fatalf("a valid report of 16 MiB: %v", err)
	}
	v, _ := d.entry.Get("packageFiles")
	items := newItemCap()
	mf, names, ok := packageFiles(v, items, func(string) {})
	if !ok || items.cut || len(mf) != 1 || len(names) == 0 {
		t.Fatalf("the valid report is cut: ok %v, cut %v", ok, items.cut)
	}
	t.Logf("%d package files, %d of %d list elements", len(names), MaxReportItems-items.left, MaxReportItems)
}

// TestDecodeLongNumber checks that the decode counts the buffer of a long
// number (Spec 7.6 step 2): a number has no cut, so its buffer grows with
// it, and a number above the memory limit gives errMemoryLimit.
func TestDecodeLongNumber(t *testing.T) {
	digits := strings.Repeat("1", 1<<20)
	report := `{"repositories":{"a/b":{"onboardingPrNumber":` + digits + `}}}`
	d, err := decodeReport(strings.NewReader(report), ReportMaxBytes, 8<<20, "a/b")
	if err != nil {
		t.Fatal(err)
	}
	// The number (1 MiB) and the buffer (about 2 MiB of doubled arrays).
	if d.memory < 2<<20 {
		t.Errorf("a number of 1 MiB counts %d bytes", d.memory)
	}
	if v, _ := d.entry.Get("onboardingPrNumber"); v != json.Number(digits) {
		t.Error("the number is not kept whole")
	}
	if _, err := decodeReport(strings.NewReader(report), ReportMaxBytes, 2<<20, "a/b"); !errors.Is(err, errMemoryLimit) {
		t.Errorf("a number above the memory limit: %v", err)
	}
	// The buffer of 1 MiB lives until its digits are in the one of 2 MiB,
	// and the buffer of 2 MiB while the number of 1 MiB is made. Both are
	// more than 3 MiB by the 64 bytes of each growth.
	digits = digits + "1"
	report = `{"repositories":{"a/b":{"onboardingPrNumber":` + digits + `}}}`
	if _, err := decodeReport(strings.NewReader(report), ReportMaxBytes, 3<<20, "a/b"); !errors.Is(err, errMemoryLimit) {
		t.Errorf("a number and its buffer above the memory limit: %v", err)
	}
	if _, err := decodeReport(strings.NewReader(report), ReportMaxBytes, 3<<20+64<<10, "a/b"); err != nil {
		t.Errorf("a number and its buffer: %v", err)
	}
	if _, err := Decode([]byte(strings.Repeat("1", DecodeMaxMemory/2))); !errors.Is(err, errMemoryLimit) {
		t.Errorf("Decode of a number of half the limit: %v", err)
	}
	// While the buffer grows, the old one counts too, before the new one is
	// made (ADR-040): 2 MiB and 4 MiB are above a limit of 5 MiB.
	report = `{"repositories":{"a/b":{"onboardingPrNumber":` + strings.Repeat("1", 8<<20) + `}}}`
	alloc := measure(func() { _, err = decodeReport(strings.NewReader(report), ReportMaxBytes, 5<<20, "a/b") })
	if !errors.Is(err, errMemoryLimit) || alloc > 5<<20 {
		t.Errorf("a number of 8 MiB with a limit of 5 MiB allocates %d KiB: %v", alloc>>10, err)
	}
}

// TestReportMemoryBudget checks the size of the report memory budget (Spec
// 7.6 step 2): two times the memory limit of the entry, and at least that
// limit, so that the limit of 4 times limits.uploads.reportMaxBytes is the
// decode limit also above a report limit of 32 MiB.
func TestReportMemoryBudget(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		reportMax, budget, want int64
	}{
		{0, 0, 128 << 20},
		{64 << 20, 0, 512 << 20},
		{64 << 20, 1 << 20, 256 << 20},
		{64 << 20, 1 << 30, 1 << 30},
		{math.MaxInt64 / 2, 0, math.MaxInt64},
	} {
		g := New(Options{ReportMaxBytes: c.reportMax, ReportMemoryBytes: c.budget})
		if g.o.ReportMemoryBytes != c.want {
			t.Errorf("report limit %d, budget %d: budget %d, want %d", c.reportMax, c.budget, g.o.ReportMemoryBytes, c.want)
		}
		// loadReport reserves the limit of the entry and decodes with the
		// reservation as the memory limit.
		limit := entryMemoryLimit(g.o.ReportMaxBytes)
		res, err := g.reserveReport(ctx, limit)
		if err != nil || res.n != limit || limit != mulSat(g.o.ReportMaxBytes, ReportMemoryFactor) {
			t.Errorf("report limit %d: the decode limit is %d of %d: %v", c.reportMax, res.n, limit, err)
		}
		res.release()
	}
	if got := entryMemoryLimit(64 << 20); got != 256<<20 {
		t.Errorf("the entry limit for a report limit of 64 MiB is %d", got)
	}
}

// TestDecodeReportCountsLiveMemory checks that the memory count of the
// decoded entry is not below its live memory (Spec 7.6 step 2): the count
// rounds the bytes of each string, number and key up to the size class of
// the Go allocator (allocSize). Before, an entry of distinct strings of 9
// or 33 bytes with empty lists counted about 10 % less than it used.
func TestDecodeReportCountsLiveMemory(t *testing.T) {
	type shape struct {
		name string
		n    int
		item func(i int) string
	}
	var shapes []shape
	for _, n := range []int{1, 9, 17, 33, 100, 1000} {
		shapes = append(shapes, shape{fmt.Sprintf("strings of %d bytes", n), 4 << 20 / (n + 8), func(i int) string {
			s := strconv.Itoa(i)
			return `"` + s + strings.Repeat("x", max(0, n-len(s))) + `",[]`
		}})
	}
	// The allocator puts a header in front of an array with pointers above
	// 512 bytes, and the array then takes the next size class: 1152 bytes
	// for 64 elements of 16 bytes. Before, 64 MiB of the count were 76 MiB.
	for _, n := range []int{32, 33, 64, 128, 256, 512, 1024, 2048} {
		shapes = append(shapes,
			shape{fmt.Sprintf("lists of %d elements", n), 1 << 18 / n, func(int) string { return "[" + strings.Repeat("0,", n-1) + "0]" }},
			shape{fmt.Sprintf("objects of %d members", n), 1 << 17 / n, func(int) string { return "{" + strings.Repeat(`"a":0,`, n-1) + `"a":0}` }})
	}
	for _, sh := range shapes {
		var b strings.Builder
		b.WriteString(`{"repositories":{"a/b":{"problems":[`)
		for i := range sh.n {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(sh.item(i))
		}
		b.WriteString(`]}}}`)
		data := b.String()
		var d *reportData
		live := retained(func() any {
			var err error
			d, err = decodeReport(strings.NewReader(data), ReportMaxBytes, ReportMemoryFactor*ReportMaxBytes, "a/b")
			if err != nil {
				t.Fatal(err)
			}
			return d
		})
		runtime.KeepAlive(data)
		t.Logf("%s: counted %d KiB, live %d KiB", sh.name, d.memory>>10, live>>10)
		// 256 KiB for allocations of the runtime and the test in the
		// measure; the old count was more than 1 MiB below for strings of 9,
		// 17 and 33 bytes.
		if live > d.memory+256<<10 {
			t.Errorf("%s: the entry counts %d bytes and uses %d", sh.name, d.memory, live)
		}
	}
	for n, want := range map[int]int64{0: 0, 1: 16, 8: 16, 9: 16, 17: 24, 33: 48, 32768: 32768, 32769: 40960, 65536: 65536} {
		if got := allocSize(n); got != want {
			t.Errorf("allocSize(%d) = %d, want %d", n, got, want)
		}
	}
}

// TestLoadReportPanic checks that the reservation of the report memory
// budget (Spec 7.6 step 2) ends when the decode panics: the task runner
// recovers the panic and the process keeps running, so a lost reservation
// would block each later ingest. A nil log store panics in OpenArtifact.
func TestLoadReportPanic(t *testing.T) {
	g := New(Options{ReportMaxBytes: 1 << 20})
	for range ReportBudgetEntries + 1 {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("the decode did not panic")
				}
			}()
			_, _, _ = g.loadReport(context.Background(), Input{FullName: "a/b"}, g.o.Log)
		}()
		if used := g.reportMemUsed.Load(); used != 0 {
			t.Fatalf("%d bytes are still reserved after a panic", used)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := g.reserveReport(ctx, g.o.ReportMemoryBytes)
	if err != nil {
		t.Fatalf("the budget is not free after the panics: %v", err)
	}
	res.release()
}

// TestDecodeReportGrowth checks that the memory count is the real size also
// while a list grows (Spec 7.6 step 2, ADR-040): the old array lives until
// its elements are in the new one, so the live heap of the decode of a
// hostile report stays at the limit. Before, a count of 64 MiB was up to 86
// MiB of live heap. The hostile reports have a quarter of the initial
// limits.
func TestDecodeReportGrowth(t *testing.T) {
	const size, limit = ReportMaxBytes / 4, ReportMemoryFactor * ReportMaxBytes / 4
	list := func(n int) []byte {
		return []byte(`{"repositories":{"a/b":{"problems":[` + strings.Repeat("0,", n-1) + `0]}}}`)
	}
	// 2^20 elements have an array of 16 MiB. One more takes an array of 32
	// MiB, together with the old one.
	for _, c := range []struct {
		n, limit int
		ok       bool
	}{{1 << 20, 24<<20 + 1<<10, true}, {1 << 20, 24 << 20, false}, {1<<20 + 1, 48<<20 + 1<<10, true}, {1<<20 + 1, 48 << 20, false}} {
		d, err := decodeReport(bytes.NewReader(list(c.n)), ReportMaxBytes, int64(c.limit), "a/b")
		if ok := err == nil; ok != c.ok || !ok && !errors.Is(err, errMemoryLimit) {
			t.Errorf("%d elements with the limit %d: %v", c.n, c.limit, err)
		}
		if want := int64(c.n+1<<20-1) >> 20 << 20 * sizeAny; c.ok && (d.memory < want || d.memory > want+1<<10) {
			t.Errorf("%d elements: the count of the kept values is %d, want %d", c.n, d.memory, want)
		}
	}
	// distinct gives a report of size bytes with other text in each item.
	distinct := func(prefix, item, suffix string) []byte {
		var b bytes.Buffer
		b.WriteString(`{"repositories":{"a/b":{"problems":` + prefix)
		for i := 0; b.Len() < size-64; i++ {
			fmt.Fprintf(&b, item, i)
		}
		b.WriteString(suffix + `}}}`)
		return b.Bytes()
	}
	for _, sh := range []struct {
		name string
		data []byte
	}{
		{"one list", list(size/2 - 64)},
		// The maps of the interned values (internMax) are not in the count.
		{"distinct short strings", distinct("[", `"%d",`, "0]")},
		{"distinct short numbers", distinct("[", `%d,`, "0]")},
		{"distinct short keys", distinct("{", `"%d":0,`, `"a":0}`)},
		{"a large list after others", []byte(`{"repositories":{"a/b":{"problems":[[` + strings.Repeat("0,", 1<<18-1) + "0],[" +
			strings.Repeat("0,", 1<<17-1) + "0],[" + strings.Repeat("0,", 1<<16-1) + "0],[" + strings.Repeat("0,", 1<<15-1) +
			"0],[" + strings.Repeat("0,", 1<<18) + `0]]}}}`)},
		{"lists of 64 elements", hostileReport(size, "a/b", "problems", "[", "["+strings.Repeat("0,", 63)+"0]", ",", "]")},
		{"a list of 64 elements at the front", hostileReport(size, "a/b", "problems", "[["+strings.Repeat("0,", 63)+"0],", "0", ",", "]")},
		{"one object", hostileReport(size, "a/b", "problems", "{", `"a":0`, ",", "}")},
	} {
		var err error
		live := liveHeap(func() { _, err = decodeReport(bytes.NewReader(sh.data), size, limit, "a/b") })
		t.Logf("%s: live heap growth %d KiB, %v", sh.name, live>>10, err)
		if !errors.Is(err, errMemoryLimit) {
			t.Errorf("%s: %v, want the memory limit", sh.name, err)
		}
		if live > limit*3/2 { // with the margin of liveHeap
			t.Errorf("%s: the live heap grows by %d KiB with a limit of %d KiB", sh.name, live>>10, limit>>10)
		}
	}
}
