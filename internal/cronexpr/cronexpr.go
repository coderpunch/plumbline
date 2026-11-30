// Package cronexpr is the one cron parser of Plumbline (Spec 4.4.3): the
// configuration loader (Spec 9.8) and the schedulers of the controller
// (Spec 4.4) both call it, so a cron that the load accepts also starts its
// scheduler. It imports nothing from Plumbline.
package cronexpr

import (
	"fmt"

	cron "github.com/netresearch/go-cron"
)

// parser is netresearch/go-cron v0.19.0 with five fields and the option
// DowOrDom: a day-of-month field and a day-of-week field match with OR
// (Spec 4.4.3, P3 §4.2). Descriptors, L, #, W and the seconds field are not
// enabled, so the parser refuses them too.
var parser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.DowOrDom)

// Parse parses five space-separated cron fields. The error is the text of
// go-cron, for example "step (24) must be less than range size (24)".
func Parse(fields string) (*cron.SpecSchedule, error) {
	sched, err := parser.Parse(fields)
	if err != nil {
		return nil, err
	}
	spec, ok := sched.(*cron.SpecSchedule)
	if !ok {
		return nil, fmt.Errorf("not a field schedule")
	}
	return spec, nil
}
