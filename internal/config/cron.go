package config

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/cronexpr"
)

// Cron is the Spec 9.2 type `cron`: a cron expression with five fields
// (Spec 4.4.3).
type Cron string

// Scheduler is the Spec 9.2 type `scheduler`: off, always or a cron value
// (Spec 4.4.2).
type Scheduler string

// OffOrCron is a `scheduler` that allows only off or a cron value, as
// schedulers.libyearsRepair and retention.logCleanupCron (Spec 9.2).
type OffOrCron string

// The scheduler values without a cron expression (Spec 4.4.2).
const (
	SchedulerOff    = "off"
	SchedulerAlways = "always"
)

// IsOff reports the value off.
func (s Scheduler) IsOff() bool { return s == SchedulerOff }

// IsAlways reports the value always.
func (s Scheduler) IsAlways() bool { return s == SchedulerAlways }

// Cron returns the cron expression, or "" for off and always.
func (s Scheduler) Cron() Cron {
	if s == SchedulerOff || s == SchedulerAlways {
		return ""
	}
	return Cron(s)
}

// IsOff reports the value off.
func (s OffOrCron) IsOff() bool { return s == SchedulerOff }

// Cron returns the cron expression, or "" for off.
func (s OffOrCron) Cron() Cron {
	if s == SchedulerOff {
		return ""
	}
	return Cron(s)
}

func (s Scheduler) check() error {
	if s == SchedulerOff || s == SchedulerAlways {
		return nil
	}
	return Cron(s).check()
}

func (s OffOrCron) check() error {
	if s == SchedulerOff {
		return nil
	}
	if s == SchedulerAlways {
		return fmt.Errorf("must be off or a cron expression, not always")
	}
	return Cron(s).check()
}

type cronField struct {
	name     string
	min, max int
}

var cronFields = []cronField{
	{"minute", 0, 59},
	{"hour", 0, 23},
	{"day of month", 1, 31},
	{"month", 1, 12},
	{"day of week", 0, 7}, // 0 and 7 are Sunday (Spec 4.4.3)
}

// check applies the cron rules of Spec 4.4.3: five fields; no L, #, W, ?,
// seconds field, CRON_TZ= or TZ= prefix.
//
// Design choice: until the M0 conformance list decides (Spec 4.4.3), the
// check also refuses month and day names (JAN, MON) and descriptors such as
// @hourly. Each field is a comma list of *, */step, n, n-m or n-m/step.
func (c Cron) check() error {
	s := strings.TrimSpace(string(c))
	if s == "" {
		return fmt.Errorf("a cron expression is required")
	}
	if strings.HasPrefix(s, "CRON_TZ=") || strings.HasPrefix(s, "TZ=") {
		return fmt.Errorf("cron %q: the prefixes CRON_TZ= and TZ= are not allowed; use timeZone", s)
	}
	if strings.HasPrefix(s, "@") {
		return fmt.Errorf("cron %q: descriptors such as @hourly are not allowed; use five fields", s)
	}
	fields := strings.Fields(s)
	switch {
	case len(fields) == 6:
		return fmt.Errorf("cron %q: a seconds field is not allowed; use five fields", s)
	case len(fields) != 5:
		return fmt.Errorf("cron %q: must have five fields (minute hour day-of-month month day-of-week)", s)
	}
	for i, f := range fields {
		if err := checkCronField(f, cronFields[i]); err != nil {
			return fmt.Errorf("cron %q: %s field: %v", s, cronFields[i].name, err)
		}
		// The parser of the schedulers (scheduler.ParseCron) must accept
		// each field too, so a cron that the load accepts also starts its
		// scheduler (Spec 4.4.3, Spec 9.8). It refuses, for example, a step
		// that is not less than the size of its range (*/60, 0-23/24). The
		// field alone, with * in the other fields, names the field.
		probe := []string{"*", "*", "*", "*", "*"}
		probe[i] = f
		if _, err := cronexpr.Parse(strings.Join(probe, " ")); err != nil {
			return fmt.Errorf("cron %q: %s field: %v", s, cronFields[i].name, err)
		}
	}
	if _, err := cronexpr.Parse(strings.Join(fields, " ")); err != nil {
		return fmt.Errorf("cron %q: %v", s, err)
	}
	return nil
}

func checkCronField(f string, spec cronField) error {
	for _, ch := range []string{"L", "#", "W", "?"} {
		if strings.Contains(strings.ToUpper(f), ch) {
			return fmt.Errorf("%q: %s is not allowed", f, ch)
		}
	}
	for _, item := range strings.Split(f, ",") {
		if item == "" {
			return fmt.Errorf("%q: empty list item", f)
		}
		rng, step, hasStep := strings.Cut(item, "/")
		if hasStep {
			n, err := strconv.Atoi(step)
			if err != nil || n < 1 {
				return fmt.Errorf("%q: step %q is not a positive integer", f, step)
			}
		}
		if rng == "*" {
			continue
		}
		lo, hi, isRange := strings.Cut(rng, "-")
		a, err := cronNumber(lo, spec)
		if err != nil {
			return fmt.Errorf("%q: %v", f, err)
		}
		if !isRange {
			if hasStep {
				return fmt.Errorf("%q: a step needs * or a range", f)
			}
			continue
		}
		b, err := cronNumber(hi, spec)
		if err != nil {
			return fmt.Errorf("%q: %v", f, err)
		}
		if a > b {
			return fmt.Errorf("%q: range %d-%d is reversed", f, a, b)
		}
	}
	return nil
}

func cronNumber(s string, spec cronField) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || strings.HasPrefix(s, "+") {
		return 0, fmt.Errorf("%q is not a number (names are not allowed)", s)
	}
	if n < spec.min || n > spec.max {
		return 0, fmt.Errorf("%d is outside %d-%d", n, spec.min, spec.max)
	}
	return n, nil
}
