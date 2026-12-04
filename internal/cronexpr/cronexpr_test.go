package cronexpr

import (
	"strings"
	"testing"
	"time"
)

// TestParse: Spec 4.4.3. Five fields with DowOrDom; go-cron refuses a step
// that is not less than the range size of the field, and the seconds field
// and the descriptors.
func TestParse(t *testing.T) {
	for _, ok := range []string{"*/5 * * * *", "*/59 * * * *", "0 */23 * * *", "0 0 1,15 * 1", "20 0 * * 7"} {
		if _, err := Parse(ok); err != nil {
			t.Errorf("Parse(%q): %v", ok, err)
		}
	}
	for expr, want := range map[string]string{
		"*/60 * * * *": "must be less than range size (60)",
		"0 */24 * * *": "must be less than range size (24)",
		"0 0 */31 * *": "must be less than range size (31)",
		"0 0 1 */12 *": "must be less than range size (12)",
		"0 0 0 0 0 0":  "expected exactly 5 fields",
		"@hourly":      "",
		"0 0 * * * *":  "",
		"61 * * * *":   "",
	} {
		_, err := Parse(expr)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) = %v, want an error with %q", expr, err, want)
		}
	}
	// DowOrDom: day 1 OR Monday (Spec 4.4.3, P3 §4.2).
	spec, err := Parse("0 0 1 * 1")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) // a Wednesday
	if got, want := spec.Next(from), time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("Next(%s) = %s, want the Monday %s (DowOrDom)", from, got, want)
	}
}
