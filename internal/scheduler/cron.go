// Package scheduler holds the cron schedulers of the controller leader
// (Spec 4.4, Spec 3.4.4, Spec 3.4.5): the job schedulers HOT, COLD, CAPPED
// and ALL with their rule values, the App Sync cron and the cleanup crons.
// Each fire is one fenced transaction through leader.FireStore that records
// the fire and inserts its task (EE-032, ADR-005). The schedule-fire task
// selects the repositories and enqueues them (Spec 4.4.5).
package scheduler

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	cron "github.com/netresearch/go-cron"

	"github.com/coderpunch/plumbline/internal/cronexpr"
)

var fieldNames = []string{"minute", "hour", "day of month", "month", "day of week"}

// fieldRe is the form that the conformance list accepts in each field: a
// comma list of *, numbers, ranges and steps (Spec 4.4.3).
var fieldRe = regexp.MustCompile(`^[0-9*,/-]+$`)

// Cron is one parsed cron expression in the zone of Spec 4.4.4.
type Cron struct {
	expr string
	spec *cron.SpecSchedule
}

// ParseCron parses a five-field cron expression (Spec 4.4.3). It refuses L,
// #, W, ?, a seconds field, the prefixes CRON_TZ= and TZ=, descriptors such
// as @hourly, and the names of months and days, with an error that names
// the field.
//
// Design choice: the parser accepts month and day names (JAN, MON), "?" and
// the prefix CRON_TZ=. The M0 list of Spec 4.4.3 refuses a form whose
// result is not shown to equal croner; the conformance test (CT-02) has no
// croner, so these forms are refused, as the configuration loader does.
func ParseCron(expr string, loc *time.Location) (*Cron, error) {
	s := strings.TrimSpace(expr)
	switch {
	case s == "":
		return nil, fmt.Errorf("cron: empty expression")
	case strings.HasPrefix(s, "CRON_TZ=") || strings.HasPrefix(s, "TZ="):
		return nil, fmt.Errorf("cron %q: the prefixes CRON_TZ= and TZ= are not allowed; use timeZone", expr)
	case strings.HasPrefix(s, "@"):
		return nil, fmt.Errorf("cron %q: descriptors such as @hourly are not allowed", expr)
	}
	fields := strings.Fields(s)
	if len(fields) == 6 {
		return nil, fmt.Errorf("cron %q: a seconds field is not allowed; use five fields", expr)
	}
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron %q: must have five fields (minute hour day-of-month month day-of-week)", expr)
	}
	for i, f := range fields {
		if !fieldRe.MatchString(f) {
			return nil, fmt.Errorf("cron %q: %s field %q: only numbers, *, ranges, lists and steps are allowed (no L, #, W, ? or names)",
				expr, fieldNames[i], f)
		}
	}
	// The parser of the configuration loader too (Spec 4.4.3, Spec 9.8).
	spec, err := cronexpr.Parse(strings.Join(fields, " "))
	if err != nil {
		return nil, fmt.Errorf("cron %q: %w", expr, err)
	}
	if loc == nil {
		loc = time.UTC
	}
	spec.Location = loc
	return &Cron{expr: s, spec: spec}, nil
}

// String returns the expression.
func (c *Cron) String() string { return c.expr }

// Next returns the first fire time after t, in UTC, or the zero time if
// the parser finds none.
func (c *Cron) Next(t time.Time) time.Time {
	n := c.spec.Next(t)
	if n.IsZero() {
		return n
	}
	return n.UTC()
}

// Last returns p of Spec 3.4.4: the newest fire time that is not after
// now, in UTC, or the zero time if the parser finds none. Fire times are
// whole minutes, so p is the newest fire before the start of the next minute.
func (c *Cron) Last(now time.Time) time.Time {
	p := c.spec.Prev(now.Truncate(time.Minute).Add(time.Minute))
	if p.IsZero() || p.After(now) {
		return time.Time{}
	}
	return p.UTC()
}
