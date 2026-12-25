package remediate

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/remediate/osv"
)

// TestVectorSeverityGolden is UT-18 (Spec 4.11.5): the golden vectors of
// the pinned CLI (testdata/SOURCE). Where go-cvss rates a vector, the
// rating equals the CLI rating. Where go-cvss cannot rate it, the result is
// UNKNOWN, which meets every minimum: the difference can only over-trigger,
// never miss (Spec 4.11.5 "An over-trigger is safe, and a miss is not").
// Every complete vector of a known version must be rated.
func TestVectorSeverityGolden(t *testing.T) {
	f, err := os.Open("testdata/cvss_golden.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	var n, rated int
	for sc.Scan() {
		var line []any
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil || len(line) != 3 {
			t.Fatalf("bad golden line %q", sc.Text())
		}
		vec, want := line[0].(string), line[2].(string)
		n++
		got, err := VectorSeverity(vec)
		if err != nil {
			// UNKNOWN for us. Allowed only where it is not a miss: every
			// value meets fewer minimums than UNKNOWN.
			if n <= 240 {
				t.Errorf("generated vector %q: go-cvss failed (%v), the CLI rates it %s", vec, err, want)
			}
			continue
		}
		rated++
		if got != want {
			t.Errorf("VectorSeverity(%q) = %s, the pinned CLI gives %s", vec, got, want)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if n < 250 || rated < 240 {
		t.Errorf("golden lines %d, rated %d: the corpus is incomplete", n, rated)
	}
}

// TestVectorSeverityErrors is UT-18 / Spec 4.11.5 (Design choice: M5
// Q-74): a vector that does not parse, without a known version prefix, or
// over-long is an error, and the advisory rule turns it into UNKNOWN.
func TestVectorSeverityErrors(t *testing.T) {
	long := "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H" + strings.Repeat("/E:X", 120)
	for _, v := range []string{"", "garbage", "CVSS:3.1/AV:N", "AV:N/AC:L/Au:N/C:P/I:P/A:P",
		"CVSS:2.0/AV:N/AC:L/Au:N/C:P/I:P/A:P", "cvss:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H",
		"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:Z", "CVSS:4.0/AV:N/AC:L", long} {
		if s, err := VectorSeverity(v); err == nil {
			t.Errorf("VectorSeverity(%q) = %s, want an error", v, s)
		}
	}
}

func rec(t *testing.T, js string) *osv.Record {
	t.Helper()
	r, err := osv.ParseRecord([]byte(js))
	if err != nil {
		t.Fatalf("ParseRecord(%s): %v", js, err)
	}
	return r
}

const (
	v4Critical = "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N"
	v3Medium   = "CVSS:3.0/AV:N/AC:L/PR:N/UI:N/S:U/C:L/I:N/A:N"
	v3High     = "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:N/A:N"
	v3Low      = "CVSS:3.1/AV:P/AC:H/PR:H/UI:R/S:U/C:L/I:N/A:N"
)

// TestAdvisorySeverity is UT-18: rows 1 to 5 of the rule of Spec 4.11.5,
// their precedence, the GHSA prefix rule, the upper case, and the rule
// that a present vector never falls through (Design choice: M5 Q-74).
func TestAdvisorySeverity(t *testing.T) {
	cases := []struct {
		name, record, want string
	}{
		{"rule 1 CVSS_V4", `{"id":"OSV-1","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"` + v3Low + `"},{"type":"CVSS_V4","score":"` + v4Critical + `"}],"affected":[{}]}`, "CRITICAL"},
		{"rule 2 CVSS_V3", `{"id":"OSV-2","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V2","score":"AV:N/AC:L/Au:N/C:C/I:C/A:C"},{"type":"CVSS_V3","score":"` + v3Medium + `"}],"affected":[{}]}`, "MEDIUM"},
		{"rule 3 RUSTSEC database_specific.cvss", `{"id":"RUSTSEC-2026-0001","modified":"2026-12-01T00:00:00Z","affected":[{"database_specific":{"cvss":"` + v3High + `"}}]}`, "HIGH"},
		{"rule 3 under rule 2", `{"id":"RUSTSEC-2026-0002","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"` + v3Low + `"}],"affected":[{"database_specific":{"cvss":"` + v3High + `"}}]}`, "LOW"},
		{"rule 4 GHSA moderate upper case", `{"id":"GHSA-aaaa-bbbb-cccc","modified":"2026-12-01T00:00:00Z","database_specific":{"severity":"moderate"},"affected":[{}]}`, "MODERATE"},
		{"rule 4 GHSA HIGH", `{"id":"GHSA-aaaa-bbbb-dddd","modified":"2026-12-01T00:00:00Z","database_specific":{"severity":"HIGH"},"affected":[{}]}`, "HIGH"},
		{"rule 4 needs the GHSA- prefix", `{"id":"PYSEC-2026-1","modified":"2026-12-01T00:00:00Z","database_specific":{"severity":"LOW"},"affected":[{}]}`, "UNKNOWN"},
		{"rule 4 prefix is case sensitive", `{"id":"ghsa-aaaa-bbbb-cccc","modified":"2026-12-01T00:00:00Z","database_specific":{"severity":"LOW"},"affected":[{}]}`, "UNKNOWN"},
		{"rule 4 under a vector", `{"id":"GHSA-aaaa-bbbb-eeee","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"` + v3Medium + `"}],"database_specific":{"severity":"CRITICAL"},"affected":[{}]}`, "MEDIUM"},
		{"rule 5 nothing", `{"id":"OSV-5","modified":"2026-12-01T00:00:00Z","affected":[{}]}`, "UNKNOWN"},
		{"Q-74 V4 unparsable with V3 valid", `{"id":"OSV-6","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V4","score":"CVSS:4.0/broken"},{"type":"CVSS_V3","score":"` + v3High + `"}],"affected":[{}]}`, "UNKNOWN"},
		{"Q-74 unparsable vector on GHSA LOW", `{"id":"GHSA-aaaa-bbbb-ffff","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"nonsense"}],"database_specific":{"severity":"LOW"},"affected":[{}]}`, "UNKNOWN"},
		{"Q-74 over-long vector", `{"id":"OSV-7","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"` + v3High + strings.Repeat("/E:X", 150) + `"}],"affected":[{}]}`, "UNKNOWN"},
		{"null score passes to the next vector (??)", `{"id":"OSV-8","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V4","score":null},{"type":"CVSS_V3","score":"` + v3Low + `"}],"affected":[{}]}`, "LOW"},
		{"empty score ends the chain, GHSA applies", `{"id":"GHSA-aaaa-bbbb-gggg","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V4","score":""},{"type":"CVSS_V3","score":"` + v3Low + `"}],"database_specific":{"severity":"high"},"affected":[{}]}`, "HIGH"},
		{"score that is not a string", `{"id":"OSV-9","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":7.5}],"affected":[{}]}`, "UNKNOWN"},
		{"first item of a type decides", `{"id":"OSV-10","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"` + v3Low + `"},{"type":"CVSS_V3","score":"` + v3High + `"}],"affected":[{}]}`, "LOW"},
		{"CVSS 3.x rates the base score only", `{"id":"OSV-11","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H/E:U/RL:O/RC:U"}],"affected":[{}]}`, "CRITICAL"},
		{"CVSS 4.0 counts its threat metrics, as the CLI", `{"id":"OSV-12","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V4","score":"` + v4Critical + `/E:U"}],"affected":[{}]}`, "HIGH"},
		{"CVSS NONE", `{"id":"OSV-13","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:N"}],"affected":[{}]}`, "NONE"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := rec(t, c.record)
			if got := AdvisorySeverity(r, r.Affected[0]); got != c.want {
				t.Errorf("AdvisorySeverity = %s, want %s", got, c.want)
			}
		})
	}
}

// TestAdvisorySeverityPerAffected is UT-18 / Spec 4.11.5 rule 3: the RUSTSEC
// vector is read per affected entry.
func TestAdvisorySeverityPerAffected(t *testing.T) {
	r := rec(t, `{"id":"RUSTSEC-2026-0003","modified":"2026-12-01T00:00:00Z","affected":[{"database_specific":{"cvss":"`+v3Low+`"}},{"database_specific":{"cvss":null}},{"database_specific":"x"}]}`)
	want := []string{"LOW", "UNKNOWN", "UNKNOWN"}
	for i, w := range want {
		if got := AdvisorySeverity(r, r.Affected[i]); got != w {
			t.Errorf("affected %d: %s, want %s", i, got, w)
		}
	}
}

// TestMeets is UT-18: the table of Spec 4.11.5 (MEDIUM counts as MODERATE,
// UNKNOWN meets each minimum, NONE meets none), plus the design choice that
// an unknown severity value ranks as UNKNOWN.
func TestMeets(t *testing.T) {
	mins := []string{"CRITICAL", "HIGH", "MODERATE", "LOW"}
	table := map[string][4]bool{
		"CRITICAL": {true, true, true, true},
		"HIGH":     {false, true, true, true},
		"MEDIUM":   {false, false, true, true},
		"MODERATE": {false, false, true, true},
		"LOW":      {false, false, false, true},
		"NONE":     {false, false, false, false},
		"UNKNOWN":  {true, true, true, true},
		"SEVERE":   {true, true, true, true},
	}
	for sev, row := range table {
		for i, m := range mins {
			if got := Meets(sev, m); got != row[i] {
				t.Errorf("Meets(%s, %s) = %v, want %v", sev, m, got, row[i])
			}
		}
	}
}

// FuzzAdvisorySeverity: the severity rule never panics on hostile records
// and always returns a value (Spec 4.11.3: OSV data is
// untrusted input).
func FuzzAdvisorySeverity(f *testing.F) {
	f.Add(`{"id":"GHSA-x","modified":"2026-12-01T00:00:00Z","severity":[{"type":"CVSS_V3","score":"` + v3High + `"}],"database_specific":{"severity":"low"},"affected":[{"database_specific":{"cvss":"x"}}]}`)
	f.Add(`{"id":"a","modified":"2026-12-01T00:00:00Z","severity":[null,1,{"type":"CVSS_V4","score":{}}],"affected":[{}]}`)
	f.Add(v4Critical)
	f.Fuzz(func(t *testing.T, in string) {
		if _, err := VectorSeverity(in); err != nil && err != ErrVector {
			t.Fatalf("unexpected error %v", err)
		}
		r, err := osv.ParseRecord([]byte(in))
		if err != nil {
			return
		}
		for _, a := range append(r.Affected, osv.Affected{}) {
			if s := AdvisorySeverity(r, a); s == "" {
				t.Fatalf("severity %q", s)
			}
		}
	})
}
