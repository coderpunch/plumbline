package scheduler

import (
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// Spec 3.4.4, Spec 4.10.2, Spec 9.2 schedulers.libyearsRepair: the
// scheduler rollup-repair inserts the task rollup-repair of the controller
// with priority 20 and its fixed dedup key; off gives an entry without a
// cron; always is refused.
func TestRollupRepairEntry(t *testing.T) {
	cfg := config.Defaults()
	e, err := RollupRepairEntry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if e.Name != model.SchedulerRollupRepair || e.Action != model.TaskRollupRepair || e.Executor != model.ExecutorController ||
		e.Priority != 20 || e.DedupKey != "rollup-repair" || e.Value != "20 * * * *" || e.Cron == nil {
		t.Fatalf("entry %+v", e)
	}
	cfg.Schedulers.LibyearsRepair = "off"
	if e, err := RollupRepairEntry(cfg); err != nil || !e.Off() || e.Cron != nil {
		t.Fatalf("off: %+v %v", e, err)
	}
	cfg.Schedulers.LibyearsRepair = "always"
	if _, err := RollupRepairEntry(cfg); err == nil {
		t.Fatal("always is accepted")
	}
	// Entries keeps the schedulers of M1; the wiring adds rollup-repair.
	all, err := Entries(config.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if e.Name == model.SchedulerRollupRepair {
			t.Fatal("Entries has rollup-repair")
		}
	}
}
