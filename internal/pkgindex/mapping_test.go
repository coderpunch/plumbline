package pkgindex

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/restapi/cursor"
)

func ptr[T any](v T) *T { return &v }

func deref(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// mapOne maps the report packageFiles {"<manager>": [{"packageFile":
// "<file>", "deps": [dep]}]} and returns the rows and the warnings.
func mapOne(t *testing.T, manager, file string, deps ...string) ([]usageRow, []string) {
	t.Helper()
	m, _ := json.Marshal(manager)
	f, _ := json.Marshal(file)
	raw := fmt.Sprintf(`{%s: [{"packageFile": %s, "deps": [%s]}]}`, m, f, strings.Join(deps, ","))
	var warns []string
	rows := mapRows(t, packageFiles(t, raw), map[string]BranchState{
		"renovate/lodash-4.x":   {PRNumber: ptr[int64](40), Result: "already-existed"},
		"renovate/major-lodash": {Result: "pr-created"},
	}, func(where, rule string) { warns = append(warns, where+": "+rule) })
	return rows, warns
}

// Spec 7.7 Usage and UpdateTarget tables: each field of a dependency maps
// to its column, row by row.
func TestMapDependencyTable(t *testing.T) {
	rows, warns := mapOne(t, "npm", "package.json", `{
		"depName": "lodash-dep", "packageName": "lodash", "datasource": "npm", "depType": "dependencies",
		"currentValue": "^4.17.0", "currentDigest": "sha256:abc", "lockedVersion": "4.17.20",
		"sourceUrl": "https://github.com/lodash/lodash", "skipReason": "internal-package",
		"deprecationMessage": "use lodash-es", "isAbandoned": true,
		"registryUrls": ["https://other.example/"],
		"updates": [
			{"updateType": "minor", "newVersion": "4.17.21", "newValue": "^4.17.21", "branchName": "renovate/lodash-4.x",
			 "registryUrl": "https://registry.npmjs.org/"},
			{"updateType": "major", "newVersion": "5.0.0", "newDigest": "sha256:def", "branchName": "renovate/major-lodash"},
			{"updateType": "replacement", "newName": "lodash-es", "branchName": "renovate/replace-lodash"},
			{"updateType": "pin"}
		]}`)
	if len(warns) != 0 || len(rows) != 1 {
		t.Fatalf("rows %d, warnings %v", len(rows), warns)
	}
	r := rows[0]
	for _, c := range []struct{ name, got, want string }{
		{"manager", r.manager, "npm"},
		{"packageFile", r.packageFile, "package.json"},
		{"packageName", r.packageName, "lodash"},
		{"datasource", r.datasource, "npm"},
		{"depType", r.depType, "dependencies"},
		{"registryUrl (updates[0])", r.registryURL, "https://registry.npmjs.org/"},
		{"depName", deref(r.depName), "lodash-dep"},
		{"currentValue", deref(r.currentValue), "^4.17.0"},
		{"currentDigest", deref(r.currentDigest), "sha256:abc"},
		{"lockedVersion", deref(r.lockedVersion), "4.17.20"},
		{"sourceUrl", deref(r.sourceURL), "https://github.com/lodash/lodash"},
		{"skipReason", deref(r.skipReason), "internal-package"},
		{"deprecationMessage", deref(r.deprecationMessage), "use lodash-es"},
		{"replacement", deref(r.replacement), "lodash-es"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if r.abandoned == nil || !*r.abandoned || r.deprecated == nil || !*r.deprecated {
		t.Errorf("abandoned %v, deprecated %v", r.abandoned, r.deprecated)
	}
	// One target for each update with a branchName; the state and the
	// pull request come from the report branch of that name.
	if len(r.targets) != 3 {
		t.Fatalf("%d targets, want 3", len(r.targets))
	}
	t0, t1, t2 := r.targets[0], r.targets[1], r.targets[2]
	if deref(t0.updateType) != "minor" || deref(t0.toVersion) != "4.17.21" || deref(t0.toValue) != "^4.17.21" ||
		t0.toDigest != nil || t0.branchName != "renovate/lodash-4.x" || t0.prNumber == nil || *t0.prNumber != 40 ||
		t0.state != "already-existed" {
		t.Errorf("target 0: %+v", t0)
	}
	if deref(t1.toDigest) != "sha256:def" || t1.prNumber != nil || t1.state != "pr-created" {
		t.Errorf("target 1: %+v", t1)
	}
	if t2.branchName != "renovate/replace-lodash" || t2.state != StateUnknown || t2.prNumber != nil {
		t.Errorf("target 2 (no report branch): %+v", t2)
	}
}

// Spec 7.7 Usage table: packageName, else depName; registryUrls[0] when
// updates[0] has no registryUrl; __unknown__ without both; depType is ""
// if absent; abandoned, deprecated and replacement are null if absent.
func TestMapDefaults(t *testing.T) {
	rows, warns := mapOne(t, "pip_requirements", "requirements.txt",
		`{"depName": "Django", "datasource": "pypi", "registryUrls": ["https://pypi.example/simple/"], "updates": [{"newVersion": "5.0"}]}`,
		`{"depName": "flask", "packageName": "", "datasource": "pypi"}`,
		`{"depName": "x", "datasource": "pypi", "deprecationMessage": ""}`)
	if len(warns) != 0 || len(rows) != 3 {
		t.Fatalf("rows %d, warnings %v", len(rows), warns)
	}
	if rows[0].packageName != "Django" || rows[0].registryURL != "https://pypi.example/simple/" || rows[0].depType != "" ||
		rows[0].abandoned != nil || rows[0].deprecated != nil || rows[0].replacement != nil || len(rows[0].targets) != 0 {
		t.Errorf("row 0: %+v", rows[0])
	}
	if rows[1].packageName != "flask" || rows[1].registryURL != UnknownRegistry {
		t.Errorf("row 1: %+v", rows[1])
	}
	if rows[2].deprecated != nil || deref(rows[2].deprecationMessage) != "" {
		t.Errorf("row 2: an empty deprecationMessage is not deprecated: %+v", rows[2])
	}
}

// Spec 7.7 Usage table: registryUrl is updates[0].registryUrl, else
// registryUrls[0]; the registryUrl of a later update is not used, also
// when updates[0] has none or is not an object.
func TestMapRegistryURLFirstUpdate(t *testing.T) {
	for _, tc := range []struct {
		name, dep, want string
		warns           int
	}{
		{"updates[0] without registryUrl",
			`"registryUrls": ["https://registry.npmjs.org/"], "updates": [{"branchName": "a"}, {"registryUrl": "https://mirror.example/"}]`,
			"https://registry.npmjs.org/", 0},
		{"updates[0] not an object",
			`"registryUrls": ["https://registry.npmjs.org/"], "updates": ["x", {"registryUrl": "https://mirror.example/"}]`,
			"https://registry.npmjs.org/", 1},
		{"no registryUrls",
			`"updates": [{"branchName": "a"}, {"registryUrl": "https://mirror.example/"}]`,
			UnknownRegistry, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, warns := mapOne(t, "npm", "package.json", `{"depName": "lodash", "datasource": "npm", `+tc.dep+`}`)
			if len(rows) != 1 || len(warns) != tc.warns {
				t.Fatalf("rows %d, warnings %v", len(rows), warns)
			}
			if tc.warns == 1 && !strings.Contains(warns[0], "not an object") {
				t.Errorf("warning %q", warns[0])
			}
			if rows[0].registryURL != tc.want {
				t.Fatalf("registryUrl %q, want %q", rows[0].registryURL, tc.want)
			}
		})
	}
}

// Spec 7.7 "Index writes" (ADR-039, Design choice: M5 Q-18): a replacement
// update without newName, or with a newName that fails its check, is
// stored as replacement_name = ”; without a replacement update the column
// is NULL. The first replacement update wins.
func TestMapReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, updates string
		want          *string
		warns         int
	}{
		{"no replacement update", `[{"updateType": "major", "newName": "x"}]`, nil, 0},
		{"with newName", `[{"updateType": "replacement", "newName": "new-pkg"}, {"updateType": "replacement", "newName": "second"}]`, ptr("new-pkg"), 0},
		{"without newName", `[{"updateType": "replacement"}]`, ptr(""), 0},
		{"newName null", `[{"updateType": "replacement", "newName": null}]`, ptr(""), 0},
		{"newName with U+0000", `[{"updateType": "replacement", "newName": "a\u0000b"}]`, ptr(""), 1},
		{"newName not a string", `[{"updateType": "replacement", "newName": 7}]`, ptr(""), 1},
		{"newName above 4096 bytes", `[{"updateType": "replacement", "newName": "` + strings.Repeat("n", 4097) + `"}]`, ptr(""), 1},
		{"empty newName", `[{"updateType": "replacement", "newName": ""}]`, ptr(""), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, warns := mapOne(t, "npm", "package.json", `{"depName": "old-pkg", "datasource": "npm", "updates": `+tc.updates+`}`)
			if len(rows) != 1 || len(warns) != tc.warns {
				t.Fatalf("rows %d, warnings %v", len(rows), warns)
			}
			if (rows[0].replacement == nil) != (tc.want == nil) || (tc.want != nil && *rows[0].replacement != *tc.want) {
				t.Fatalf("replacement %q, want %q", deref(rows[0].replacement), deref(tc.want))
			}
		})
	}
}

// Spec 7.7 "Index writes" (Design choice: M5 Q-11): a required field that
// fails its check skips the dependency with a warning; a nullable field
// that fails its check is NULL with a warning and the usage stays;
// deprecated comes from the reported message also when the stored message
// is NULL; registryUrl falls back to __unknown__.
func TestMapChecks(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	for _, tc := range []struct {
		name     string
		manager  string
		file     string
		dep      string
		keep     bool
		check    func(usageRow) bool
		minWarns int
	}{
		{name: "datasource absent", dep: `{"depName": "a"}`},
		{name: "datasource not a string", dep: `{"depName": "a", "datasource": 3}`},
		{name: "datasource empty", dep: `{"depName": "a", "datasource": ""}`},
		{name: "datasource 64 bytes", dep: `{"depName": "a", "datasource": "` + long(64) + `"}`, keep: true},
		{name: "datasource 65 bytes", dep: `{"depName": "a", "datasource": "` + long(65) + `"}`},
		{name: "datasource control character", dep: `{"depName": "a", "datasource": "np\tm"}`},
		{name: "datasource U+0000", dep: `{"depName": "a", "datasource": "np\u0000m"}`},
		{name: "no packageName and no depName", dep: `{"datasource": "npm"}`},
		{name: "packageName 300 bytes", dep: `{"packageName": "` + long(300) + `", "datasource": "npm"}`, keep: true},
		{name: "packageName 301 bytes", dep: `{"packageName": "` + long(301) + `", "datasource": "npm"}`},
		{name: "packageName control character", dep: `{"packageName": "a\u0085b", "datasource": "npm"}`},
		{name: "packageName not a string", dep: `{"packageName": ["a"], "depName": "a", "datasource": "npm"}`},
		{name: "depName fallback fails", dep: `{"depName": "a\u0000", "datasource": "npm"}`},
		{name: "manager 100 bytes", manager: long(100), dep: `{"depName": "a", "datasource": "npm"}`, keep: true},
		{name: "manager 101 bytes", manager: long(101), dep: `{"depName": "a", "datasource": "npm"}`},
		{name: "packageFile empty", file: "-", dep: `{"depName": "a", "datasource": "npm"}`},
		{name: "packageFile 4097 bytes", file: long(4097), dep: `{"depName": "a", "datasource": "npm"}`},
		{name: "currentValue U+0000 is NULL", dep: `{"depName": "a", "datasource": "npm", "currentValue": "1\u0000"}`, keep: true,
			check: func(r usageRow) bool { return r.currentValue == nil }, minWarns: 1},
		{name: "currentValue 4097 bytes is NULL", dep: `{"depName": "a", "datasource": "npm", "currentValue": "` + long(4097) + `"}`, keep: true,
			check: func(r usageRow) bool { return r.currentValue == nil }, minWarns: 1},
		{name: "currentValue 4096 bytes", dep: `{"depName": "a", "datasource": "npm", "currentValue": "` + long(4096) + `"}`, keep: true,
			check: func(r usageRow) bool { return len(deref(r.currentValue)) == 4096 }},
		{name: "empty currentValue stays", dep: `{"depName": "a", "datasource": "npm", "currentValue": ""}`, keep: true,
			check: func(r usageRow) bool { return r.currentValue != nil && *r.currentValue == "" }},
		{name: "deprecationMessage too long is NULL, deprecated stays", dep: `{"depName": "a", "datasource": "npm", "deprecationMessage": "` + long(5000) + `"}`, keep: true,
			check: func(r usageRow) bool { return r.deprecationMessage == nil && r.deprecated != nil && *r.deprecated }, minWarns: 1},
		{name: "sourceUrl not a string is NULL", dep: `{"depName": "a", "datasource": "npm", "sourceUrl": {}}`, keep: true,
			check: func(r usageRow) bool { return r.sourceURL == nil }, minWarns: 1},
		{name: "depName too long is NULL, packageName stays", dep: `{"depName": "` + long(5000) + `", "packageName": "p", "datasource": "npm"}`, keep: true,
			check: func(r usageRow) bool { return r.depName == nil && r.packageName == "p" }, minWarns: 1},
		{name: "depType not a string is empty", dep: `{"depName": "a", "datasource": "npm", "depType": 1}`, keep: true,
			check: func(r usageRow) bool { return r.depType == "" }, minWarns: 1},
		{name: "isAbandoned not a boolean is NULL", dep: `{"depName": "a", "datasource": "npm", "isAbandoned": "yes"}`, keep: true,
			check: func(r usageRow) bool { return r.abandoned == nil }, minWarns: 1},
		{name: "registryUrl control character", dep: `{"depName": "a", "datasource": "npm", "registryUrls": ["https://r.example/\n"]}`, keep: true,
			check: func(r usageRow) bool { return r.registryURL == UnknownRegistry }, minWarns: 1},
		{name: "registryUrl 301 bytes", dep: `{"depName": "a", "datasource": "npm", "registryUrls": ["https://r.example/` + long(283) + `"]}`, keep: true,
			check: func(r usageRow) bool { return r.registryURL == UnknownRegistry }, minWarns: 1},
		{name: "registryUrl 300 bytes", dep: `{"depName": "a", "datasource": "npm", "registryUrls": ["https://r.example/` + long(282) + `"]}`, keep: true,
			check: func(r usageRow) bool { return len(r.registryURL) == 300 }},
		{name: "registryUrl with credentials above the cap only before the strip", dep: `{"depName": "a", "datasource": "npm", "registryUrls": ["https://` + long(100) + `:` + long(100) + `@r.example/` + long(200) + `"]}`, keep: true,
			check: func(r usageRow) bool { return r.registryURL == "https://r.example/"+long(200) }},
		{name: "branchName fails the branch check: target skipped", dep: `{"depName": "a", "datasource": "npm", "updates": [{"branchName": "bad..name"}, {"branchName": "renovate/ok"}, {"branchName": 5}]}`, keep: true,
			check: func(r usageRow) bool { return len(r.targets) == 1 && r.targets[0].branchName == "renovate/ok" }, minWarns: 2},
		{name: "update not an object", dep: `{"depName": "a", "datasource": "npm", "updates": ["x", {"branchName": "renovate/ok"}]}`, keep: true,
			check: func(r usageRow) bool { return len(r.targets) == 1 }, minWarns: 1},
		{name: "updates not a list", dep: `{"depName": "a", "datasource": "npm", "updates": {"branchName": "renovate/ok"}}`, keep: true,
			check: func(r usageRow) bool { return len(r.targets) == 0 && r.registryURL == UnknownRegistry }, minWarns: 1},
		{name: "target value too long is NULL", dep: `{"depName": "a", "datasource": "npm", "updates": [{"branchName": "renovate/ok", "newVersion": "` + long(4097) + `"}]}`, keep: true,
			check: func(r usageRow) bool { return len(r.targets) == 1 && r.targets[0].toVersion == nil }, minWarns: 1},
		{name: "dependency not an object", dep: `"lodash"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, file := "npm", "package.json"
			if tc.manager != "" {
				manager = tc.manager
			}
			if tc.file == "-" {
				file = ""
			} else if tc.file != "" {
				file = tc.file
			}
			rows, warns := mapOne(t, manager, file, tc.dep)
			if tc.keep != (len(rows) == 1) {
				t.Fatalf("kept %d rows, want keep=%v (warnings %v)", len(rows), tc.keep, warns)
			}
			if !tc.keep && len(warns) == 0 {
				t.Fatal("a skipped dependency writes no warning")
			}
			if len(warns) < tc.minWarns {
				t.Fatalf("warnings %v, want at least %d", warns, tc.minWarns)
			}
			if tc.check != nil && !tc.check(rows[0]) {
				t.Fatalf("row %+v", rows[0])
			}
			// A warning names no value of the report.
			for _, w := range warns {
				if strings.Contains(w, "aaaa") || strings.Contains(w, "r.example") {
					t.Fatalf("warning with a value: %q", w)
				}
			}
		})
	}
}

// Spec 7.7 "Index writes" ("not empty for a required field": an empty
// value is valid for a nullable field): a reported "" of depName and of
// updateType is stored as ”, an absent one as NULL.
func TestMapEmptyNullable(t *testing.T) {
	rows, warns := mapOne(t, "npm", "package.json",
		`{"depName": "", "packageName": "e", "datasource": "npm", "updates": [{"updateType": "", "branchName": "renovate/e"}]}`,
		`{"packageName": "f", "datasource": "npm", "updates": [{"branchName": "renovate/f"}]}`)
	if len(warns) != 0 || len(rows) != 2 || len(rows[0].targets) != 1 || len(rows[1].targets) != 1 {
		t.Fatalf("rows %+v, warnings %v", rows, warns)
	}
	if rows[0].depName == nil || *rows[0].depName != "" || rows[0].targets[0].updateType == nil || *rows[0].targets[0].updateType != "" {
		t.Errorf("reported \"\": depName %q, updateType %q", deref(rows[0].depName), deref(rows[0].targets[0].updateType))
	}
	if rows[1].depName != nil || rows[1].targets[0].updateType != nil {
		t.Errorf("absent: depName %q, updateType %q", deref(rows[1].depName), deref(rows[1].targets[0].updateType))
	}
}

// Spec 7.7 "Index writes": a package file that is not an object, or deps
// that is not a list, is skipped; the order of the report is kept.
// (packageFiles that is not a JSON object is the nil PackageFiles of the
// ingest, which writes nothing: TestIndexConditions, and the ingest test
// TestReportStep8PackageFilesNotObject.)
func TestMapShape(t *testing.T) {
	var warns []string
	warn := func(where, rule string) { warns = append(warns, where+": "+rule) }
	rows := mapRows(t, packageFiles(t, `{
		"npm": [{"packageFile": "b/package.json", "deps": [{"depName": "z", "datasource": "npm"}]},
		        "not-an-object",
		        {"packageFile": "c/package.json", "deps": {"x": 1}},
		        {"packageFile": "d/package.json"}],
		"dockerfile": {"packageFile": "Dockerfile"},
		"cargo": [{"packageFile": "Cargo.toml", "deps": [{"depName": "serde", "datasource": "crate"}, null]}]}`), nil, warn)
	if len(rows) != 2 || rows[0].packageName != "z" || rows[1].manager != "cargo" {
		t.Fatalf("rows %+v", rows)
	}
	if len(warns) != 4 {
		t.Fatalf("warnings %v, want 4 (file not an object, deps not a list, files not a list, null dependency)", warns)
	}
	if rows := mapRows(t, packageFiles(t, `{}`), nil, warn); len(rows) != 0 {
		t.Fatalf("empty packageFiles: %v", rows)
	}
	// An error of the writer stops the mapping.
	stop := errors.New("stop")
	calls := 0
	err := mapPackageFiles(packageFiles(t, `{"npm": [{"packageFile": "p", "deps": [{"depName": "a", "datasource": "npm"},
		{"depName": "b", "datasource": "npm"}]}]}`), nil, warn, func(usageRow) error { calls++; return stop })
	if !errors.Is(err, stop) || calls != 1 {
		t.Fatalf("writer error: %v after %d rows", err, calls)
	}
}

// Spec 7.7 "Index writes": the values of the update targets of one usage
// have at most 1 MiB together; above it, the first targets are indexed with
// one warning, also if a later target is small.
func TestMapTargetBytes(t *testing.T) {
	v := strings.Repeat("v", MaxValueBytes)
	big := func(i int) string {
		return fmt.Sprintf(`{"updateType": %q, "newVersion": %q, "newDigest": %q, "newValue": %q, "branchName": "renovate/b-%d"}`, v, v, v, v, i)
	}
	for _, c := range []struct{ targets, want, warns int }{{63, 63, 0}, {64, 63, 1}, {200, 63, 1}} {
		ups := make([]string, c.targets)
		for i := range ups {
			ups[i] = big(i)
		}
		if c.warns > 0 {
			ups = append(ups, `{"branchName": "renovate/small"}`)
		}
		rows, warns := mapOne(t, "npm", "package.json", `{"depName": "a", "datasource": "npm", "updates": [`+strings.Join(ups, ",")+`]}`)
		if len(rows) != 1 || len(rows[0].targets) != c.want || rows[0].targets[c.want-1].branchName != "renovate/b-62" || len(warns) != c.warns {
			t.Fatalf("%d targets of 16 KiB: %d indexed, warnings %v", c.targets, len(rows[0].targets), warns)
		}
		n := 0
		for i := range rows[0].targets {
			n += rows[0].targets[i].bytes()
		}
		if n > MaxTargetBytes {
			t.Fatalf("%d bytes of target values", n)
		}
	}
}

// Spec 7.7 "Index writes": at most 1000 update targets for each usage and
// 100000 usages for each repository; above a cap the first entries are
// indexed with a warning.
func TestMapCaps(t *testing.T) {
	ups := make([]string, MaxTargets+5)
	for i := range ups {
		ups[i] = fmt.Sprintf(`{"branchName": "renovate/b-%d"}`, i)
	}
	rows, warns := mapOne(t, "npm", "package.json", `{"depName": "a", "datasource": "npm", "updates": [`+strings.Join(ups, ",")+`]}`)
	if len(rows) != 1 || len(rows[0].targets) != MaxTargets || rows[0].targets[MaxTargets-1].branchName != "renovate/b-999" || len(warns) != 1 {
		t.Fatalf("targets %d, warnings %v", len(rows[0].targets), warns)
	}

	deps := make([]string, MaxUsages+3)
	for i := range deps {
		deps[i] = fmt.Sprintf(`{"depName": "d%d", "datasource": "npm"}`, i)
	}
	rows, warns = mapOne(t, "npm", "package.json", deps...)
	if len(rows) != MaxUsages || rows[MaxUsages-1].packageName != fmt.Sprintf("d%d", MaxUsages-1) || len(warns) != 1 {
		t.Fatalf("usages %d, warnings %v", len(rows), warns)
	}
}

// Spec 7.2 and Spec 7.7 "Index writes" (Design choice: M5 Q-12): the
// largest triple of the caps (64, 300, 300 bytes) gives a searchPackages
// cursor of 975 bytes; a dependency whose cursor would be above 1024 bytes
// after the JSON escapes is skipped with a warning.
func TestMapCursorCap(t *testing.T) {
	ds, name, reg := strings.Repeat("d", 64), strings.Repeat("p", 300), "https://r.example/"+strings.Repeat("r", 282)
	rows, warns := mapOne(t, "npm", "package.json",
		fmt.Sprintf(`{"packageName": %q, "datasource": %q, "registryUrls": [%q]}`, name, ds, reg))
	if len(rows) != 1 || len(warns) != 0 {
		t.Fatalf("largest triple: rows %d, warnings %v", len(rows), warns)
	}
	if n := cursor.EncodedLen("searchPackages", cursorFilterHash, []string{ds, name, reg}); n != 975 {
		t.Fatalf("largest cursor %d bytes, want 975", n)
	}
	c, err := cursor.Encode("searchPackages", cursor.Hash("f"), []string{ds, name, reg})
	if err != nil {
		t.Fatal(err)
	}
	if k, err := cursor.Decode(c, "searchPackages", cursor.Hash("f"), 3); err != nil || k[1] != name {
		t.Fatalf("round trip: %v", err)
	}
	// '"' and U+2028 grow in JSON: within the byte caps, above 1024 bytes
	// as a cursor.
	quoted := strings.Repeat(`"`, 300)
	rows, warns = mapOne(t, "npm", "package.json",
		fmt.Sprintf(`{"packageName": %q, "datasource": %q, "registryUrls": [%q]}`, quoted, ds, "https://r.example/"+strings.Repeat("\u2028", 94)))
	if len(rows) != 0 || len(warns) != 1 || !strings.Contains(warns[0], "cursor") {
		t.Fatalf("escaped triple: rows %d, warnings %v", len(rows), warns)
	}
}

// Spec 7.7 "Index writes" (Design choice: M5 Q-19): the user and the
// password leave the registry URL; the rest stays byte for byte.
func TestStripCredentials(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://user:pass@registry.example/npm/", "https://registry.example/npm/"},
		{"https://token@registry.example/npm/", "https://registry.example/npm/"},
		{"https://us%40er:p%3Ass@registry.example/", "https://registry.example/"},
		{"https://a@b@registry.example/x", "https://registry.example/x"},
		{"user:pass@ghcr.io", UnknownRegistry},
		{"user@ghcr.io/x", UnknownRegistry},
		{"https://registry.npmjs.org/@scope", "https://registry.npmjs.org/@scope"},
		{"https://registry.npmjs.org/@scope/pkg?x=1#frag", "https://registry.npmjs.org/@scope/pkg?x=1#frag"},
		{"ghcr.io/owner/image@sha256", "ghcr.io/owner/image@sha256"},
		{"https://Registry.Example:443//double//slash/%7e#", "https://Registry.Example:443//double//slash/%7e#"},
		{"//user:pw@host/path", "//host/path"},
		{"https://[::1", UnknownRegistry},
		{"%zz", UnknownRegistry},
		{"https://registry.example/", "https://registry.example/"},
		// An empty Go host with the user information in the path: WHATWG
		// URL (Renovate) reads the first segment after the scheme as the
		// authority for the special schemes, also after a backslash (Spec 7.7
		// Usage table: "Without user and password"; M5 Q-19).
		{"https:/user:pass@registry.example/x", UnknownRegistry},
		{"https:///user:pass@registry.example/x", UnknownRegistry},
		{"https:/\\user:pass@registry.example/x", UnknownRegistry},
		{"HTTPS:/user:pass@registry.example/x", UnknownRegistry},
		{"https:///registry.example/@scope", "https:///registry.example/@scope"},
		{"https:/registry.example/@scope?a@b#c@d", "https:/registry.example/@scope?a@b#c@d"},
		// A value without a scheme and with leading "/" or "\": Go finds no
		// host, and Renovate prefixes https:// (WHATWG URL skips the
		// leading "/" and "\"), so the first segment after them is the
		// authority (Spec 7.7 Usage table: "Without user and password";
		// M5 Q-19).
		{"///user:secret@registry.example/x", UnknownRegistry},
		{"/user:secret@registry.example/x", UnknownRegistry},
		{"\\user:secret@registry.example/x", UnknownRegistry},
		{"/\\user:secret@registry.example\\x", UnknownRegistry},
		{"registry.example/@scope/pkg", "registry.example/@scope/pkg"},
		{"/registry.example/@scope/pkg", "/registry.example/@scope/pkg"},
		{"registry.example?a@b#c@d", "registry.example?a@b#c@d"},
	} {
		if got := StripCredentials(tc.in); got != tc.want {
			t.Errorf("StripCredentials(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
