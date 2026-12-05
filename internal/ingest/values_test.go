package ingest

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func decodeObject(t *testing.T, s string) any {
	t.Helper()
	v, err := Decode([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestLibYears checks repo_report.libyears of Spec 7.6 "LibYears" (C-8):
// the CLI value without change, byte for byte (member order and number
// literals), when it passes its check; else NULL.
func TestLibYears(t *testing.T) {
	valid := `{"libYears":{"managers":{"npm":7.50,"dockerfile":0.25},"total":7.75},"dependencyStatus":{"outdated":3,"total":5}}`
	v := decodeObject(t, valid)
	if !checkLibYears(v) {
		t.Fatal("valid libYearsWithStatus fails")
	}
	b, err := Marshal(v)
	if err != nil || string(b) != valid {
		t.Errorf("Marshal = %s, %v; want the CLI bytes %s", b, err, valid)
	}
	// Spec 7.6 "LibYears": the bound itself passes.
	if !checkLibYears(decodeObject(t, `{"libYears":{"total":1e9,"managers":{"npm":1000000000}},"dependencyStatus":{"outdated":0,"total":0}}`)) {
		t.Error("a total and a manager value of 1000000000 fail the check")
	}
	keys := make([]string, 201)
	for i := range keys {
		keys[i] = `"m` + strconv.Itoa(i) + `":1`
	}
	many := `{"libYears":{"managers":{` + strings.Join(keys, ",") + `},"total":1},"dependencyStatus":{"outdated":0,"total":0}}`
	for name, s := range map[string]string{
		"not an object":        `[]`,
		"no libYears":          `{"dependencyStatus":{"outdated":0,"total":0}}`,
		"negative total":       `{"libYears":{"total":-1},"dependencyStatus":{"outdated":0,"total":0}}`,
		"total a string":       `{"libYears":{"total":"1"},"dependencyStatus":{"outdated":0,"total":0}}`,
		"negative manager":     `{"libYears":{"total":1,"managers":{"npm":-0.5}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"managers a list":      `{"libYears":{"total":1,"managers":[]},"dependencyStatus":{"outdated":0,"total":0}}`,
		"long manager key":     `{"libYears":{"total":1,"managers":{"` + strings.Repeat("k", 101) + `":1}},"dependencyStatus":{"outdated":0,"total":0}}`,
		"201 managers":         many,
		"no dependencyStatus":  `{"libYears":{"total":1}}`,
		"outdated above total": `{"libYears":{"total":1},"dependencyStatus":{"outdated":6,"total":5}}`,
		"fraction":             `{"libYears":{"total":1},"dependencyStatus":{"outdated":0.5,"total":5}}`,
		"above int32":          `{"libYears":{"total":1},"dependencyStatus":{"outdated":0,"total":2147483648}}`,
		// Spec 7.6 "LibYears" (ST-14): the checked value is the stored value.
		// PostgreSQL jsonb keeps the last member of a duplicated key, the
		// check would read the first one, so a duplicated key fails the
		// check at every depth.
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
		if checkLibYears(decodeObject(t, s)) {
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
	got := branches(list, warn)
	if len(got) != 3 || got[0].name != "renovate/a" || got[0].prNo != 3 || got[0].title != "t" || got[0].result != "done" {
		t.Fatalf("branches %+v", got)
	}
	if got[1].name != "" || got[1].prNo != 0 || got[1].title != "" || got[2].prNo != 0 || got[2].title != "" || got[2].result != "" {
		t.Errorf("unchecked values %+v %+v", got[1], got[2])
	}
	if len(warnings) != 6 {
		t.Errorf("warnings %v", warnings)
	}
}

// TestReportPackageFiles checks repo.package_files of Spec 7.6 "Repository
// report": the sorted packageFile values without duplicates; a package file
// above 4096 bytes fails the check.
func TestReportPackageFiles(t *testing.T) {
	_, names, ok := packageFiles(decodeObject(t, `{"npm":[{"packageFile":"package.json"},{"packageFile":"a/package.json"}],
  "dockerfile":[{"packageFile":"Dockerfile"},{"packageFile":"package.json"}]}`))
	if !ok || strings.Join(names, ",") != "Dockerfile,a/package.json,package.json" {
		t.Errorf("names %v %v", names, ok)
	}
	if _, _, ok := packageFiles(decodeObject(t, `{"npm":[{"packageFile":"`+strings.Repeat("a", 4097)+`"}]}`)); ok {
		t.Error("a package file of 4097 bytes passes")
	}
	if _, _, ok := packageFiles(decodeObject(t, `[]`)); ok {
		t.Error("a list passes")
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
