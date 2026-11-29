package scheduler

import (
	"strings"
	"testing"
	"time"
)

func utc(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

// fires returns the next n fire times after from, in UTC.
func fires(t *testing.T, c *Cron, from time.Time, n int) []string {
	t.Helper()
	out := make([]string, 0, n)
	at := from
	for range n {
		at = c.Next(at)
		if at.IsZero() {
			t.Fatalf("%s: no fire after %s", c, from)
		}
		out = append(out, at.Format("2006-01-02 15:04 Mon"))
	}
	return out
}

// TestCronConformance is the conformance list of Spec 4.4.3 (CT-02, EE-029)
// with the expressions that Spec 4.4 and Spec 9.2 use. Each case lists the
// expected fires after Saturday 2026-11-28 23:59 UTC.
func TestCronConformance(t *testing.T) {
	from := utc("2026-11-28 23:59")
	cases := []struct {
		expr string
		why  string
		want []string
	}{
		{"0 0,4,8,12,16,20 * * *", "App Sync default (EE-015)",
			[]string{"2026-11-29 00:00 Sun", "2026-11-29 04:00 Sun", "2026-11-29 08:00 Sun", "2026-11-29 12:00 Sun",
				"2026-11-29 16:00 Sun", "2026-11-29 20:00 Sun", "2026-11-30 00:00 Mon"}},
		{"0 * * * *", "HOT default", []string{"2026-11-29 00:00 Sun", "2026-11-29 01:00 Sun", "2026-11-29 02:00 Sun"}},
		{"10 0 * * *", "COLD default", []string{"2026-11-29 00:10 Sun", "2026-11-30 00:10 Mon"}},
		{"20 0 * * 0", "CAPPED default", []string{"2026-11-29 00:20 Sun", "2026-12-06 00:20 Sun", "2026-12-13 00:20 Sun"}},
		{"20 0 * * 7", "7 is Sunday (Renovate spec Section 6.7)", []string{"2026-11-29 00:20 Sun", "2026-12-06 00:20 Sun"}},
		{"30 0 1 * *", "ALL default", []string{"2026-12-01 00:30 Tue", "2027-01-01 00:30 Fri", "2027-02-01 00:30 Mon"}},
		{"5 * * * *", "COLD for coderpunch (Spec 4.4.9)", []string{"2026-11-29 00:05 Sun", "2026-11-29 01:05 Sun"}},
		{"20 * * * *", "Rollup repair (U-49)", []string{"2026-11-29 00:20 Sun", "2026-11-29 01:20 Sun"}},
		{"15 * * * *", "remediate scan default (Spec 9.2)", []string{"2026-11-29 00:15 Sun"}},
		{"0 0 * * *", "log and history cleanup default (Spec 9.2)", []string{"2026-11-29 00:00 Sun", "2026-11-30 00:00 Mon"}},
		{"*/15 9-17 * * 1-5", "steps, ranges, lists",
			[]string{"2026-11-30 09:00 Mon", "2026-11-30 09:15 Mon", "2026-11-30 09:30 Mon", "2026-11-30 09:45 Mon",
				"2026-11-30 10:00 Mon"}},
		{"0 0 1 * 1", "OR rule of DowOrDom: day 1 or each Monday",
			[]string{"2026-11-30 00:00 Mon", "2026-12-01 00:00 Tue", "2026-12-07 00:00 Mon", "2026-12-14 00:00 Mon"}},
		{"35 * * * *", "rule value of Spec 4.4.7", []string{"2026-11-29 00:35 Sun"}},
	}
	for _, c := range cases {
		t.Run(c.expr, func(t *testing.T) {
			cr, err := ParseCron(c.expr, time.UTC)
			if err != nil {
				t.Fatalf("%s (%s): %v", c.expr, c.why, err)
			}
			got := fires(t, cr, from, len(c.want))
			if strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Errorf("%s (%s):\n got %v\nwant %v", c.expr, c.why, got, c.want)
			}
		})
	}
}

// TestCronRefused: Spec 4.4.3: the seconds field, L, #, W, ?, the prefixes
// CRON_TZ= and TZ=, descriptors and names are refused with an error that
// names the field or the form.
func TestCronRefused(t *testing.T) {
	cases := map[string]string{
		"0 0 * * * *":           "seconds field",
		"0 0 L * *":             "day of month field",
		"0 0 * * 1#2":           "day of week field",
		"0 0 15W * *":           "day of month field",
		"0 0 ? * *":             "day of month field",
		"CRON_TZ=UTC 0 * * * *": "CRON_TZ=",
		"TZ=UTC 0 * * * *":      "CRON_TZ=",
		"@hourly":               "descriptors",
		"0 0 * JAN *":           "month field",
		"0 0 * * MON":           "day of week field",
		"0 0 * *":               "five fields",
		"":                      "empty",
		"61 * * * *":            "cron",
		"0 0 32 * *":            "cron",
	}
	for expr, want := range cases {
		_, err := ParseCron(expr, time.UTC)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseCron(%q) = %v, want an error with %q", expr, err, want)
		}
	}
}

// TestCronLast: p of Spec 3.4.4 is the newest fire time that is not after now.
func TestCronLast(t *testing.T) {
	c, err := ParseCron("0 * * * *", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ now, want string }{
		{"2026-11-29 10:00", "2026-11-29 10:00"},
		{"2026-11-29 10:59", "2026-11-29 10:00"},
		{"2026-11-29 11:00", "2026-11-29 11:00"},
	}
	for _, x := range cases {
		now := utc(x.now)
		if got := c.Last(now.Add(30 * time.Second)); !got.Equal(utc(x.want)) {
			t.Errorf("Last(%s+30s) = %s, want %s", x.now, got, x.want)
		}
		if got := c.Last(now); !got.Equal(utc(x.want)) {
			t.Errorf("Last(%s) = %s, want %s", x.now, got, x.want)
		}
	}
	if got := c.Last(utc("2026-11-29 10:00").Add(-time.Nanosecond)); !got.Equal(utc("2026-11-29 09:00")) {
		t.Errorf("Last just before the full hour = %s", got)
	}
}

// TestCronTimeZone: Spec 4.4.4 (U-04): the zone applies to each expression;
// fire times are UTC instants. The cases at a summer time change in
// Europe/Berlin record the parser result (Spec 4.4.3 conformance list):
// a time in the spring gap fires once, one hour later in local time
// (ISC cron); a time of the repeated autumn hour fires at both UTC instants,
// each with its own fire record (Spec 4.4.6). (Accepted; design choice.)
func TestCronTimeZone(t *testing.T) {
	ber, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseCron("10 0 * * *", ber)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Next(utc("2026-11-28 23:59")); !got.Equal(utc("2026-11-29 23:10")) {
		t.Errorf("00:10 Berlin in winter = %s UTC, want 23:10 the day before", got)
	}
	gap, _ := ParseCron("30 2 * * *", ber)
	got := fires(t, gap, utc("2026-03-28 12:00"), 2)
	if want := []string{"2026-03-29 01:30 Sun", "2026-03-30 00:30 Mon"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("spring gap: %v, want %v", got, want)
	}
	got = fires(t, gap, utc("2026-10-24 12:00"), 3)
	if want := []string{"2026-10-25 00:30 Sun", "2026-10-25 01:30 Sun", "2026-10-26 01:30 Mon"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("autumn repeat: %v, want %v", got, want)
	}
}
