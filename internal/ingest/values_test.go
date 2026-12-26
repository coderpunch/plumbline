package ingest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/ingest/dashboard"
	"github.com/coderpunch/plumbline/internal/platform"
)

// decodeObject decodes the value s of a report entry, with the memory limit
// of the entry.
func decodeObject(t *testing.T, s string) any {
	t.Helper()
	sc := &jsonScanner{r: bufio.NewReader(strings.NewReader(s))}
	sc.tree = newTree(sc, entryMemoryLimit(ReportMaxBytes))
	v, err := sc.tree.value(0)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestLibYears checks repo_report.libyears of Spec 7.6 "LibYears" (C-8,
// ADR-040): the known members of the CLI value with their values, when it
// passes its check; else NULL.
func TestLibYears(t *testing.T) {
	for in, want := range map[string]string{
		`{"libYears":{"managers":{"npm":7.50,"dockerfile":0.25},"total":7.75},"dependencyStatus":{"outdated":3,"total":5}}`: `{"libYears":{"total":7.75,"managers":{"dockerfile":0.25,"npm":7.5}},"dependencyStatus":{"outdated":3,"total":5}}`,
		// The numbers of JSON.stringify stay as they are.
		`{"libYears":{"managers":{"npm":0.08767123287671233,"custom.regex":1e-7},"total":123456789.12345679},"dependencyStatus":{"outdated":0,"total":2147483647}}`: `{"libYears":{"total":123456789.12345679,"managers":{"custom.regex":1e-7,"npm":0.08767123287671233}},"dependencyStatus":{"outdated":0,"total":2147483647}}`,
		// 1 ms is 3e-11 years. A value below 1e-12 is 0.
		`{"libYears":{"managers":{"a":3.1709791983764586e-11,"b":1e-12,"c":9.9e-13,"d":-0},"total":5e-324},"dependencyStatus":{"outdated":0,"total":0}}`: `{"libYears":{"total":0,"managers":{"a":3.1709791983764586e-11,"b":1e-12,"c":0,"d":0}},"dependencyStatus":{"outdated":0,"total":0}}`,
		// No managers stay absent, no names stay an empty object.
		`{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":0}}`:               `{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":0}}`,
		`{"libYears":{"total":0,"managers":{}},"dependencyStatus":{"outdated":0,"total":0}}`: `{"libYears":{"total":0,"managers":{}},"dependencyStatus":{"outdated":0,"total":0}}`,
		// Another member is not stored, at no depth, and a number has at
		// most the digits of a float64.
		`{"x":[1e131000],"libYears":{"y":{"z":1},"total":1e-16383,"managers":{"npm":0.` + strings.Repeat("3", 9000) + `}},"dependencyStatus":{"outdated":0,"total":0,"w":"v"}}`: `{"libYears":{"total":0,"managers":{"npm":0.3333333333333333}},"dependencyStatus":{"outdated":0,"total":0}}`,
	} {
		ly, ok := checkLibYears(decodeObject(t, in))
		if !ok {
			t.Errorf("%.200s fails the check", in)
			continue
		}
		if b, err := json.Marshal(ly); err != nil || string(b) != want {
			t.Errorf("stored LibYears = %s, %v; want %s", b, err, want)
		}
	}
	// The stored text has no HTML escapes (as JSON.stringify of the CLI):
	// it stays about the size of the report text (Spec 7.6 step 2).
	if b, err := Marshal(decodeObject(t, `{"a<b>&":["<\u2028>","\u0000\n"]}`)); err != nil ||
		string(b) != `{"a<b>&":["<\u2028>","\u0000\n"]}` {
		t.Errorf("Marshal = %s, %v", b, err)
	}
	// Spec 7.6 "LibYears": the bound itself passes.
	if _, ok := checkLibYears(decodeObject(t, `{"libYears":{"total":1e9,"managers":{"npm":1000000000}},"dependencyStatus":{"outdated":0,"total":0}}`)); !ok {
		t.Error("a total and a manager value of 1000000000 fail the check")
	}
	keys := make([]string, 201)
	for i := range keys {
		keys[i] = `"m` + strconv.Itoa(i) + `":1`
	}
	many := `{"libYears":{"managers":{` + strings.Join(keys, ",") + `},"total":1},"dependencyStatus":{"outdated":0,"total":0}}`
	for name, s := range map[string]string{
		"not an object":    `[]`,
		"no libYears":      `{"dependencyStatus":{"outdated":0,"total":0}}`,
		"negative total":   `{"libYears":{"total":-1},"dependencyStatus":{"outdated":0,"total":0}}`,
		"total a string":   `{"libYears":{"total":"1"},"dependencyStatus":{"outdated":0,"total":0}}`,
		"negative manager": `{"libYears":{"total":1,"managers":{"npm":-0.5}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"managers a list":  `{"libYears":{"total":1,"managers":[]},"dependencyStatus":{"outdated":0,"total":0}}`,
		"long manager key": `{"libYears":{"total":1,"managers":{"` + strings.Repeat("k", 101) + `":1}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"201 managers":     many,
		// Spec 7.6 "LibYears" (ADR-040): the characters of a manager name.
		"empty manager name":     `{"libYears":{"total":1,"managers":{"":1}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"manager with a space":   `{"libYears":{"total":1,"managers":{"a b":1}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"manager with a line":    `{"libYears":{"total":1,"managers":{"npm\n":1}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"manager of other bytes": `{"libYears":{"total":1,"managers":{"€":1}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"no dependencyStatus":    `{"libYears":{"total":1}}`,
		"outdated above total":   `{"libYears":{"total":1},"dependencyStatus":{"outdated":6,"total":5}}`,
		"fraction":               `{"libYears":{"total":1},"dependencyStatus":{"outdated":0.5,"total":5}}`,
		"above int32":            `{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":2147483648}}`,
		// Spec 7.6 "LibYears" (ST-14): the ingest reads the first member of
		// a duplicated key and PostgreSQL jsonb keeps the last one, so a
		// duplicated key fails the check at every depth.
		"duplicate total":            `{"libYears":{"total":1,"total":-5},"dependencyStatus":{"outdated":0,"total":0}}`,
		"duplicate total, same":      `{"libYears":{"total":1,"total":1},"dependencyStatus":{"outdated":0,"total":0}}`,
		"duplicate outdated":         `{"libYears":{"total":1},"dependencyStatus":{"outdated":1,"total":2,"outdated":"x"}}`,
		"duplicate status total":     `{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":1,"total":"x"}}`,
		"duplicate libYears":         `{"libYears":{"total":1},"libYears":{"total":"x"},"dependencyStatus":{"outdated":0,"total":0}}`,
		"duplicate dependencyStatus": `{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":0},"dependencyStatus":{"outdated":9,"total":1}}`,
		"duplicate managers":         `{"libYears":{"total":1,"managers":{"npm":1},"managers":{"npm":"x"}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"duplicate in an extra":      `{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":0},"x":[{"a":1,"a":2}]}`,
		// U+0000 cannot be stored in jsonb (Spec 7.6 "Ingest steps": a value
		// that fails its check never stops the transaction).
		"NUL in a manager key": `{"libYears":{"total":1,"managers":{"n\u0000pm":1}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"NUL in an extra":      `{"libYears":{"total":1,"x":"a\u0000"},"dependencyStatus":{"outdated":0,"total":0}}`,
		"NUL in an extra key":  `{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":0},"\u0000":1}`,
		// A number that PostgreSQL numeric cannot hold cannot be stored in
		// jsonb (Spec 7.6 "Ingest steps"). strconv.ParseFloat reads
		// 1e-20000 as 0 without an error.
		"total below 1e-16383":      `{"libYears":{"total":1e-20000},"dependencyStatus":{"outdated":0,"total":0}}`,
		"total with 20000 decimals": `{"libYears":{"total":0.` + strings.Repeat("1", 20000) + `},"dependencyStatus":{"outdated":0,"total":0}}`,
		"manager below 1e-16383":    `{"libYears":{"total":1,"managers":{"npm":1e-20000}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"extra number too large":    `{"libYears":{"total":1,"x":1e131072},"dependencyStatus":{"outdated":0,"total":0}}`,
		// Spec 7.6 "LibYears" (M3 round 4 R4-FP-02): a value above
		// 1000000000 fails, so the organization and system sums stay finite
		// and decodable (U-28; a hostile job writes false data for its own
		// repository only).
		"total above the bound":   `{"libYears":{"total":1000000000.5},"dependencyStatus":{"outdated":0,"total":0}}`,
		"total 1e308":             `{"libYears":{"total":1e308,"managers":{}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"manager above the bound": `{"libYears":{"total":1,"managers":{"npm":1e10}},"dependencyStatus":{"outdated":0,"total":0}}`,
	} {
		if _, ok := checkLibYears(decodeObject(t, s)); ok {
			t.Errorf("%s passes the check", name)
		}
	}
}

// TestBranchPrefixCheck checks the branch prefix candidate check of Spec 7.6
// "Branch prefix": 1 to 100 characters, no white space.
func TestBranchPrefixCheck(t *testing.T) {
	for s, want := range map[string]bool{"renovate/": true, "deps-": true, strings.Repeat("ü", 100): true,
		"": false, strings.Repeat("a", 101): false, "a b": false, "a\tb": false, "a b": false, "a\x01": false} {
		if got := validBranchPrefix(s); got != want {
			t.Errorf("validBranchPrefix(%q) = %v", s, got)
		}
	}
}

// TestReportBranches checks the value checks of the report branches (Spec
// 7.6 "Ingest steps"): a value that fails its check is left out with a
// warning; the branch stays for the dashboard.
func TestReportBranches(t *testing.T) {
	var warnings []string
	warn := func(m string) { warnings = append(warnings, m) }
	list := decodeObject(t, `[{"branchName":"renovate/a","prNo":3,"prTitle":"t","result":"done"},
  {"branchName":"bad..name","prNo":0,"prTitle":"","result":"done"},
  {"branchName":"renovate/b","prNo":2147483648,"prTitle":7,"result":"BAD"},
  "x"]`).([]any)
	got, all := branches(list, newItemCap(), warn)
	if !all || len(got) != 3 || got[0].name != "renovate/a" || got[0].prNo != 3 || got[0].title != "t" || got[0].result != "done" {
		t.Fatalf("branches %+v", got)
	}
	if got[1].name != "" || got[1].prNo != 0 || got[1].title != "" || got[2].prNo != 0 || got[2].title != "" || got[2].result != "" {
		t.Errorf("unchecked values %+v %+v", got[1], got[2])
	}
	if len(warnings) != 6 {
		t.Errorf("warnings %v", warnings)
	}
}

// TestReportItemsBranches checks the order of the cap of the list elements
// for the branches (Spec 7.6 "Ingest steps", VR-01): the upgrades of the
// branches, which only the dashboard reads, never take the elements of the
// later branches, which step 5 reads. Before, the upgrades of the first
// branches used up the cap, and the later branches had no pull request row
// and lost their ignored flag. Only branches above the cap are left out;
// all is then false, and step 5 keeps the stored ignored flags.
func TestReportItemsBranches(t *testing.T) {
	var b strings.Builder
	b.WriteString(`[{"branchName":"renovate/a","upgrades":[`)
	b.WriteString(strings.Repeat(`{"depName":"d"},`, 20))
	b.WriteString(`{}]}`)
	for i := range 5 {
		fmt.Fprintf(&b, `,{"branchName":"renovate/b%d","prNo":%d,"prTitle":"t","result":"already-existed"}`, i, i+1)
	}
	b.WriteString(`]`)
	list := decodeObject(t, b.String()).([]any)
	items := &itemCap{left: 10}
	brs, all := branches(list, items, func(string) {})
	if !all || len(brs) != 6 || !items.cut {
		t.Fatalf("%d branches, all %v, cut %v", len(brs), all, items.cut)
	}
	if last := brs[5]; last.name != "renovate/b4" || last.prNo != 5 || last.result != "already-existed" {
		t.Errorf("the last branch %+v", last)
	}
	if n := len(brs[0].d.Upgrades); n != 4 {
		t.Errorf("%d upgrades in the 4 elements that the branches leave", n)
	}
	items = &itemCap{left: 3}
	brs, all = branches(list, items, func(string) {})
	if all || len(brs) != 3 || !items.cut || brs[0].d.Upgrades != nil {
		t.Errorf("3 elements: %d branches, all %v, cut %v", len(brs), all, items.cut)
	}
}

// TestReportPackageFiles checks repo.package_files of Spec 7.6 "Repository
// report": the sorted packageFile values without duplicates; a package file
// above 4096 bytes fails the check.
func TestReportPackageFiles(t *testing.T) {
	_, names, ok := packageFiles(decodeObject(t, `{"npm":[{"packageFile":"package.json"},{"packageFile":"a/package.json"}],
  "dockerfile":[{"packageFile":"Dockerfile"},{"packageFile":"package.json"}]}`), newItemCap(), func(string) {})
	if !ok || strings.Join(names, ",") != "Dockerfile,a/package.json,package.json" {
		t.Errorf("names %v %v", names, ok)
	}
	if _, _, ok := packageFiles(decodeObject(t, `{"npm":[{"packageFile":"`+strings.Repeat("a", 4097)+`"}]}`), newItemCap(), func(string) {}); ok {
		t.Error("a package file of 4097 bytes passes")
	}
	if _, _, ok := packageFiles(decodeObject(t, `[]`), newItemCap(), func(string) {}); ok {
		t.Error("a list passes")
	}
}

// TestEncodeString checks that Marshal writes a string as encoding/json
// does with SetEscapeHTML(false): each byte, invalid UTF-8, U+2028, U+2029.
func TestEncodeString(t *testing.T) {
	cases := []string{"", "plain", "a<b>&c", "\u2028\u2029x", "\xff\xfe", "é€😀", "\"\\/"}
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	cases = append(cases, string(all))
	for _, c := range cases {
		var want bytes.Buffer
		enc := json.NewEncoder(&want)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(c); err != nil {
			t.Fatal(err)
		}
		got := &encBuf{limit: math.MaxInt}
		encodeString(got, c)
		if string(got.b)+"\n" != want.String() {
			t.Errorf("encodeString(%q) = %s, want %s", c, got.b, want.String())
		}
	}
}

// TestReportItems checks the cap of the list elements that the ingest
// converts (MaxReportItems, Spec 7.6 "Ingest steps"): each element of
// branches, upgrades, packageFiles, the package files, deps and updates
// counts, and after the cap the conversion ignores the elements. The names
// of the package files (repo.package_files) do not depend on the cap.
func TestReportItems(t *testing.T) {
	items := &itemCap{left: 5}
	brs, all := branches(decodeObject(t, `[{"upgrades":[{},{},"x"]},"y",{}]`).([]any), items, func(string) {})
	// The 3 branches first, then 2 of the 3 upgrades are 5 elements.
	if !all || len(brs) != 2 || len(brs[0].d.Upgrades) != 2 || !items.cut {
		t.Errorf("branches %+v, all %v, cut %v", brs, all, items.cut)
	}
	pf := decodeObject(t, `{"npm":[{"packageFile":"p","deps":[{"updates":[{},{}]},{}]},{"packageFile":"q"}],
  "docker":[{"packageFile":"Dockerfile"}]}`)
	// npm, 2 package files, 2 deps, 2 updates, docker and 1 package file
	// are 9 elements.
	items = &itemCap{left: 9}
	mf, names, ok := packageFiles(pf, items, func(string) {})
	if !ok || items.cut || len(mf) != 2 || len(mf[0].Files[0].Deps) != 2 || len(mf[0].Files[0].Deps[0].Updates) != 2 {
		t.Errorf("9 elements: %+v %v %v", mf, ok, items.cut)
	}
	for left, files := range map[int]int{5: 1, 0: 0} {
		items = &itemCap{left: left}
		mf, names, ok = packageFiles(pf, items, func(string) {})
		if !ok || !items.cut || strings.Join(names, ",") != "Dockerfile,p,q" {
			t.Errorf("%d elements: names %v, ok %v, cut %v", left, names, ok, items.cut)
		}
		n := 0
		for _, m := range mf {
			n += len(m.Files)
		}
		if n != files {
			t.Errorf("%d elements: %d package files converted, want %d", left, n, files)
		}
	}
	// The first name above 10000 gives the entry for each path (Spec 7.6
	// "Ingest steps", ADR-040), also with a name that fails its check. The
	// list of the names stops there, so 200000 names take no more memory than
	// 10001 (about 1.3 MiB of allocations).
	var b strings.Builder
	b.WriteString(`{"npm":[{"packageFile":7},{"packageFile":"p"}`)
	for i := range 200_000 {
		fmt.Fprintf(&b, `,{"packageFile":"p%d"}`, i)
	}
	b.WriteString(`]}`)
	v, warnings := decodeObject(t, b.String()), 0
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, names, ok = packageFiles(v, nil, func(string) { warnings++ })
	runtime.ReadMemStats(&after)
	if !ok || !slices.Equal(names, []string{platform.AnyPath}) || warnings != 1 {
		t.Errorf("200001 package files: names %.100q, ok %v, %d warnings", names, ok, warnings)
	}
	n := after.TotalAlloc - before.TotalAlloc
	t.Logf("200001 package files: %d KiB of allocations", n>>10)
	if n > 3<<20 {
		t.Error("the names above the limit take memory")
	}
}

// TestStorable checks the check of a report value that the ingest stores as
// it is (Spec 7.6 "Ingest steps", ST-14): no duplicated key in any object
// at any depth (jsonb keeps the last member, the checks read the first)
// and no U+0000 in any key or string (PostgreSQL refuses it in jsonb).
func TestStorable(t *testing.T) {
	for s, want := range map[string]bool{
		`{"a":[{"b":1},{"b":2}],"c":"\\u0000"}`: true, // a backslash, not U+0000
		`[]`:                                    true,
		`{"a":1,"a":1}`:                         false,
		`[{"b":{"c":1,"c":2}}]`:                 false,
		`["x\u0000"]`:                           false,
		`[{"k\u0000":1}]`:                       false,
		`{"a":{"b":["\u0000"]}}`:                false,
		`{"a":{"b":["\u0001"]}}`:                true,
		// A number that PostgreSQL numeric cannot hold (more than 131072
		// digits before the decimal point or 16383 after it).
		`[1e-16383, 0.5, -2, 1e131071]`:           true,
		`[{"x":1e-20000}]`:                        false,
		`{"a":[1e131072]}`:                        false,
		`[0.` + strings.Repeat("0", 20000) + `1]`: false,
	} {
		if got := storable(decodeObject(t, s)); got != want {
			t.Errorf("storable(%s) = %v", s, got)
		}
	}
}

// TestNumericStorable checks the number part of the check of a value that
// the ingest stores as it is (Spec 7.6 "Ingest steps", ST-14): PostgreSQL
// jsonb keeps a number as numeric, which holds at most 131072 digits
// before the decimal point and at most 16383 digits after it (the scale:
// the digits after the point of the literal minus its exponent), and an
// exponent of at most 1073741823. TestNumericStorablePostgres runs the
// same table against PostgreSQL.
func TestNumericStorable(t *testing.T) {
	for _, c := range numericCases {
		if got := numericStorable(json.Number(c.lit)); got != c.ok {
			t.Errorf("numericStorable(%.40s) = %v, want %v", c.lit, got, c.ok)
		}
	}
}

// numericCases are JSON number literals with whether PostgreSQL 18 jsonb
// accepts them.
var numericCases = []struct {
	lit string
	ok  bool
}{
	{"0", true}, {"-0", true}, {"7.75", true}, {"-1.5e3", true}, {"1E+2", true},
	{"1e-16383", true}, {"1e-16384", false}, {"1e-20000", false}, {"-1e-16384", false},
	{"1.5e-16382", true}, {"1.5e-16383", false},
	{"123.456e-16380", true}, {"123.456e-16381", false},
	{"0e-16383", true}, {"0e-16384", false}, {"0e-20000", false}, {"0.0e-16383", false}, {"0.00e-16381", true},
	{"0." + strings.Repeat("1", 16383), true}, {"0." + strings.Repeat("1", 16384), false},
	{"0." + strings.Repeat("0", 20000) + "1", false}, {"1." + strings.Repeat("0", 20000), false},
	{"1e131071", true}, {"9.9e131071", true}, {"1e131072", false}, {"10e131071", false}, {"0.1e131072", true},
	{"0.001e131074", true}, {"0.001e131075", false},
	{strings.Repeat("9", 131072), true}, {strings.Repeat("9", 131073), false},
	{"1e1001", true}, {"1e-1001", true}, {"1e-0000000000000000000005", true},
	{"0e200000", true}, {"0e1073741823", true}, {"0e1073741824", false}, {"0e2000000000", false},
	{"0e99999999999999999999", false}, {"1e1073741823", false},
}

// TestEscapesNUL checks the check of the dashboard JSON (Spec 7.6 "Ingest
// steps"): a JSON text whose strings hold U+0000 fails; the six characters
// \u0000 of a string do not.
func TestEscapesNUL(t *testing.T) {
	for s, want := range map[string]bool{
		`{"a":"\u0000"}`:   true,
		`{"a":"x\u0000y"}`: true,
		`{"a":"\\u0000"}`:  false,
		`{"a":"\\\u0000"}`: true,
		`{"a":"\u00000"}`:  true,
		`{"a":"\u0001"}`:   false,
		`{"\u0000":1}`:     true,
	} {
		if got := escapesNUL([]byte(s)); got != want {
			t.Errorf("escapesNUL(%s) = %v", s, got)
		}
	}
}

// TestMarshalLimit checks the limit of the JSON text of a stored value
// (MaxStoredJSONBytes, Spec 7.6 step 2): MarshalLimit writes what Marshal
// writes up to the limit, and nothing above it. A byte of invalid UTF-8
// decodes as U+FFFD, 3 bytes, so the JSON text is 3 times the report text.
func TestMarshalLimit(t *testing.T) {
	v := decodeObject(t, `["`+strings.Repeat("\xff", 1000)+`"]`)
	full, err := Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if len(full) != 3004 {
		t.Errorf("the JSON text of 1000 bytes of invalid UTF-8 has %d bytes, want 3004", len(full))
	}
	for _, limit := range []int{0, 1, 3003} {
		if b, ok, err := MarshalLimit(v, limit); err != nil || ok || b != nil {
			t.Errorf("limit %d: %d bytes, ok %v, %v", limit, len(b), ok, err)
		}
	}
	for _, limit := range []int{3004, 4 << 20} {
		if b, ok, err := MarshalLimit(v, limit); err != nil || !ok || string(b) != string(full) {
			t.Errorf("limit %d: %d bytes, ok %v, %v", limit, len(b), ok, err)
		}
	}
	const text = `{"a":[1,{"b":"c"}],"d":null}`
	obj := decodeObject(t, text)
	if b, ok, _ := MarshalLimit(obj, len(text)); !ok || string(b) != text {
		t.Errorf("at the limit: %s %v", b, ok)
	}
	if _, ok, _ := MarshalLimit(obj, len(text)-1); ok {
		t.Error("one byte above the limit fits")
	}
}

// TestReportItemsRealistic checks the reason of MaxReportItems (Spec 7.6
// "Ingest steps"): MaxReportItems of the smallest dependencies that the CLI
// writes, at the cap and not cut, give a dashboard above MaxDashboardBytes.
// Thus the cap makes NULL only a dashboard that the limit of 4 MiB also
// makes NULL. A dependency with only a depName is smaller; with that form,
// a report above the cap loses a dashboard below 4 MiB (the shape "deps at
// the cap" of conversionShapes). A report with no base branch has no deps
// in the dashboard, so its deps do not count against the cap.
func TestReportItemsRealistic(t *testing.T) {
	for _, dep := range []string{
		`{"depName":"a","currentValue":"1","datasource":"go"}`,
		`{"depName":"a","currentValue":"1","skipReason":"local"}`,
	} {
		// The manager, the package file and the deps: MaxReportItems
		// elements.
		v := decodeObject(t, `{"gomod":[{"packageFile":"go.mod","deps":[`+
			strings.Repeat(dep+",", MaxReportItems-3)+dep+`]}]}`)
		items := newItemCap()
		mf, _, ok := packageFiles(v, items, func(string) {})
		if !ok || items.cut || items.left != 0 {
			t.Fatalf("%s: ok %v, cut %v, %d elements left", dep, ok, items.cut, items.left)
		}
		d, _ := dashboard.Build(dashboard.Input{PackageFiles: mf, BaseBranch: "main", Limit: MaxDashboardBytes})
		if _, fits, err := dashboard.MarshalLimit(d, MaxDashboardBytes); err != nil || fits {
			t.Errorf("%s: %d deps give a dashboard in 4 MiB (%v)", dep, MaxReportItems-2, err)
		}

		// Without a base branch (BaseBranch ""), the dashboard has no
		// deps, so the ingest reads only the names (a nil cap): the deps
		// above the cap do not count, and the dashboard stays in 4 MiB
		// (VR-NOBASE-01).
		v = decodeObject(t, `{"gomod":[{"packageFile":"go.mod","deps":[`+
			strings.Repeat(dep+",", MaxReportItems)+dep+`]}]}`)
		mf, names, ok := packageFiles(v, nil, func(string) {})
		if !ok || mf != nil || !slices.Equal(names, []string{"go.mod"}) {
			t.Fatalf("%s: no base branch: ok %v, %d managers converted, names %v", dep, ok, len(mf), names)
		}
		d, _ = dashboard.Build(dashboard.Input{PackageFiles: mf, BaseBranch: "", Limit: MaxDashboardBytes})
		if b, fits, err := dashboard.MarshalLimit(d, MaxDashboardBytes); err != nil || !fits || len(d.Deps) != 0 {
			t.Errorf("%s: no base branch: a dashboard of %d bytes, fits %v, %d deps (%v)", dep, len(b), fits, len(d.Deps), err)
		}
	}
}

// TestStorableMemory checks the memory of the key check of the values that
// the ingest stores as they are (Spec 7.6 step 2, MEM-1): the ingest checks
// the limit of the JSON text (MaxStoredJSONBytes) before storable, and the
// key check uses at most 16 bytes for each member, so at most 4 times that
// text. Before, storable made a map with room for all members of an object
// before it read one: an object of 2^20 members "a":0 (a report of 6 MiB)
// allocated 53 MiB, and the outer and the inner map of a nested object were
// live at one time.
func TestStorableMemory(t *testing.T) {
	members := func(n int, key func(i int) string) string {
		var b strings.Builder
		for i := range n {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`"` + key(i) + `":0`)
		}
		return b.String()
	}
	same := func(int) string { return "a" }
	distinct := func(i int) string { return strconv.FormatInt(int64(i), 36) }
	// An object of 2^20 members is above the limit of the JSON text, so
	// the ingest never runs storable on it.
	dup := decodeObject(t, `[{`+members(1<<20, same)+`}]`)
	if _, fits, err := MarshalLimit(dup, MaxStoredJSONBytes); fits || err != nil {
		t.Fatalf("2^20 members fit in the limit of the JSON text (%v)", err)
	}
	// The most distinct members in the limit, in one object and nested.
	const n = 450_000
	for name, text := range map[string]string{
		"flat":             `[{` + members(n, distinct) + `}]`,
		"nested":           `{"x":{` + members(n/2, distinct) + `},` + members(n/2-1, func(i int) string { return "y" + distinct(i) }) + `}`,
		"duplicate at end": `[{` + members(n-1, distinct) + `,"0":1}]`,
	} {
		v := decodeObject(t, text)
		if _, fits, err := MarshalLimit(v, MaxStoredJSONBytes); !fits || err != nil {
			t.Fatalf("%s: %d bytes are above the limit of the JSON text (%v)", name, len(text), err)
		}
		var ok bool
		alloc := measure(func() { ok = storable(v) })
		t.Logf("%s: %d KiB of JSON, storable allocates %d KiB", name, len(text)>>10, alloc>>10)
		if want := name != "duplicate at end"; ok != want {
			t.Errorf("%s: storable %v", name, ok)
		}
		if bound := uint64(16*n + 1<<20); alloc > bound {
			t.Errorf("%s: storable allocates %d KiB, above %d KiB", name, alloc>>10, bound>>10)
		}
	}
}

// TestIndexBaseBranch is the base branch of the package index for a decoded
// repository cache and report (Spec 7.7 "Index writes", M5 Q-15): "Without a
// base branch (no valid cache scan key and no valid report defaultBranch)",
// and "A base branch that fails the branch check of Section 7.6 counts as no
// base branch". The base branch of the report (Spec 7.6: the first scan key
// with package files) comes first; with no scan key with package files, the
// first scan key that passes the branch check, then the report
// defaultBranch.
func TestIndexBaseBranch(t *testing.T) {
	filled := `{"packageFiles":{"npm":[{}]}}`
	cut := strings.Repeat(`"k":{"packageFiles":{}},`, MaxBaseBranches+1)
	long := strings.Repeat("b", 256)
	for _, c := range []struct{ name, cache, report, want string }{
		{"no cache", "", `{"defaultBranch":"main"}`, "main"},
		{"no cache, no defaultBranch", "", `{}`, ""},
		{"no cache, defaultBranch not a string", "", `{"defaultBranch":7}`, ""},
		{"no cache, defaultBranch null", "", `{"defaultBranch":null}`, ""},
		{"no cache, defaultBranch fails the branch check", "", `{"defaultBranch":"a..b"}`, ""},
		{"scan not an object", `{"scan":[]}`, `{"defaultBranch":"main"}`, "main"},
		{"base branch of the report", `{"scan":{"develop":{"packageFiles":{}},"main":` + filled + `}}`, `{"defaultBranch":"trunk"}`, "main"},
		{"base branch of the report fails the branch check", `{"scan":{"` + long + `":` + filled + `,"main":{}}}`, `{"defaultBranch":"main"}`, ""},
		{"later key fails the branch check", `{"scan":{"main":` + filled + `,"a..b":{}}}`, `{}`, "main"},
		{"no package files: first valid key", `{"scan":{"a..b":{},"release":{"packageFiles":{}},"main":{}}}`, `{"defaultBranch":"main"}`, "release"},
		{"no package files: packageFiles not an object", `{"scan":{"main":{"packageFiles":[1]}}}`, `{}`, "main"},
		{"no package files, no valid key: defaultBranch", `{"scan":{"a..b":{"packageFiles":{}}}}`, `{"defaultBranch":"main"}`, "main"},
		{"no keys: defaultBranch", `{"scan":{}}`, `{"defaultBranch":"main"}`, "main"},
		{"no keys, no defaultBranch", `{"scan":{}}`, `{}`, ""},
		{"package files after the cap of the keys", `{"scan":{` + cut + `"late":` + filled + `}}`, `{"defaultBranch":"main"}`, "late"},
		{"no package files, more keys than the cap", `{"scan":{` + cut + `"late":{}}}`, `{"defaultBranch":"main"}`, "k"},
		{"no package files: the first valid key after the cap", `{"scan":{` + strings.Repeat(`"a..b":{},`, MaxBaseBranches+1) +
			`"late":{},"later":{}}}`, `{"defaultBranch":"main"}`, "late"},
		// The key "" is a key of the scan map too. As the first key with
		// package files it is the base branch of the report (Spec 7.6), and
		// it fails the branch check: no base branch, whatever comes later.
		{"base branch of the report is the empty key", `{"scan":{"":` + filled + `,"main":` + filled + `}}`, `{"defaultBranch":"main"}`, ""},
		{"base branch of the report is the empty key, later valid key", `{"scan":{"":` + filled + `,"main":{"packageFiles":{}}}}`,
			`{"defaultBranch":"main"}`, ""},
		{"base branch of the report is the only key, the empty key", `{"scan":{"":` + filled + `}}`, `{"defaultBranch":"main"}`, ""},
		{"empty key without package files", `{"scan":{"":{"packageFiles":{}},"main":` + filled + `}}`, `{"defaultBranch":"trunk"}`, "main"},
		{"empty key, no package files: first valid key", `{"scan":{"":{},"release":{}}}`, `{"defaultBranch":"main"}`, "release"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var cache *Cache
			if c.cache != "" {
				var err error
				if cache, err = decodeCachePayload(strings.NewReader(c.cache), CachePayloadMaxBytes); err != nil {
					t.Fatal(err)
				}
			}
			rep, ok := decodeObject(t, c.report).(Object)
			if !ok {
				t.Fatalf("report %s is not an object", c.report)
			}
			if got := indexBaseBranch(cache, rep); got != c.want {
				t.Errorf("indexBaseBranch = %q, want %q", got, c.want)
			}
		})
	}
}

// TestJSONBTextSize checks the size of a stored value (Spec 7.6 "Ingest
// steps", ADR-040) against texts that PostgreSQL 18 gave back;
// TestJSONBTextSizePostgres compares it with the database.
func TestJSONBTextSize(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":[1,{"b":"c:d,e"}],"d":null}`: `{"a": [1, {"b": "c:d,e"}], "d": null}`,
		`[]`:                               `[]`,
		`[-0,-0.0,0e5,-0e-3,1.50e1,1e-5,10e-1,1E+3,-1.5e-3,12.345e4,0.001e5]`:            `[0, 0.0, 0, 0.000, 15.0, 0.00001, 1.0, 1000, -0.0015, 123450, 100]`,
		`["\"\\\b\f\n\r\t\u0001\u001f","\u2028\u2029\ufffd\u003c\u003e\u0026","<>&'é😀"]`: "[\"\\\"\\\\\\b\\f\\n\\r\\t\\u0001\\u001f\", \"\u2028\u2029\ufffd<>&\", \"<>&'é😀\"]",
	} {
		if got := jsonbTextSize([]byte(in)); got != int64(len(want)) {
			t.Errorf("%s: %d bytes, want %d", in, got, len(want))
		}
	}
	if got := jsonbTextSize([]byte(`[1e131000,1e-16383,-1e131071]`)); got != 131001+16385+131073+6 {
		t.Errorf("numbers of many digits: %d bytes", got)
	}
	if got := jsonbTextSize([]byte(`[1e131072]`)); got != math.MaxInt64 {
		t.Errorf("a number that numeric cannot hold: %d bytes", got)
	}
}
