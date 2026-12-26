package osv_test

import (
	"testing"

	"github.com/coderpunch/plumbline/internal/remediate/osv"
)

// TestParseRecordWithdrawn is Spec 4.11.3 step 3 ("Skip `withdrawn`
// advisories") with the rule of the CLI that it copies
// (renovate/lib/workers/repository/process/vulnerabilities.ts L252: `if
// (osvVulnerability.withdrawn)`, the JavaScript truth of the value) and
// Spec 4.11.5 ("An over-trigger is safe, and a miss is not"): only a
// truthy value withdraws the advisory. false, 0, -0, 0.0, 0e0, "", null
// and an absent member keep the record in the scan, as the CLI fixes it in
// the job; a time, another string, true, a number that is not 0, [] and {}
// withdraw it.
func TestParseRecordWithdrawn(t *testing.T) {
	for _, c := range []struct {
		withdrawn string // the raw JSON value; "" is no member
		want      bool
	}{
		{"", false}, {`null`, false}, {`""`, false}, {`false`, false}, {`0`, false}, {`-0`, false},
		{`0.0`, false}, {`0e0`, false}, {`-0.0E+3`, false}, {`1e-400`, false},
		{`"2026-12-02T00:00:00Z"`, true}, {`"x"`, true}, {`" "`, true}, {`"0"`, true}, {`"false"`, true},
		{`true`, true}, {`1`, true}, {`-1`, true}, {`0.5`, true}, {`1e400`, true}, {`[]`, true}, {`{}`, true},
	} {
		s := `{"id":"GHSA-aaaa-bbbb-cccc","modified":"2026-12-20T00:00:00Z"`
		if c.withdrawn != "" {
			s += `,"withdrawn":` + c.withdrawn
		}
		s += `}`
		r, err := osv.ParseRecord([]byte(s))
		if err != nil {
			t.Errorf("withdrawn %s: %v", c.withdrawn, err)
			continue
		}
		if r.Withdrawn != c.want {
			t.Errorf("withdrawn %s: Withdrawn = %v, want %v (the JavaScript truth of the value)", c.withdrawn, r.Withdrawn, c.want)
		}
	}
}

// TestTruthy is the JavaScript rule that the scan copies from the CLI for
// the members of a record (Spec 4.11.3 step 3, Spec 4.11.5): Truthy is
// Boolean(JSON.parse(v)) of node, and Nullish is v == null (null or
// undefined).
func TestTruthy(t *testing.T) {
	for _, c := range []struct {
		v               string
		truthy, nullish bool
	}{
		{"", false, true}, {" ", false, true}, {"null", false, true}, {" null ", false, true},
		{`""`, false, false}, {"false", false, false}, {"0", false, false}, {"-0", false, false}, {"0.0", false, false},
		{"0e0", false, false}, {"-0.0E+3", false, false}, {"1e-400", false, false}, {"-1e-400", false, false},
		{"true", true, false}, {"1", true, false}, {"-1", true, false}, {"4.9e-324", true, false}, {"1e400", true, false},
		{`"0"`, true, false}, {`"false"`, true, false}, {`" "`, true, false}, {`"CVSS:3.1/AV:N"`, true, false},
		{"[]", true, false}, {"{}", true, false}, {`{"a":null}`, true, false},
	} {
		if got := osv.Truthy([]byte(c.v)); got != c.truthy {
			t.Errorf("Truthy(%q) = %v, want %v", c.v, got, c.truthy)
		}
		if got := osv.Nullish([]byte(c.v)); got != c.nullish {
			t.Errorf("Nullish(%q) = %v, want %v", c.v, got, c.nullish)
		}
	}
}
