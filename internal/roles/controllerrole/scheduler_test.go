package controllerrole

import (
	"slices"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// TestSchedulerEntriesAreTheGlobalSchedulers is Spec 3.2.8 (the global
// schedulers) with Spec 4.11.2 and Spec 4.11.3 (the cron of the remediate
// scan; m5s3 remediate-cron-test): the controller registers each global
// scheduler of model.SchedulerNames once, also remediate-scan. Its entry is
// off while the remediate scheduler is off for all tenants and has
// schedulers.remediate.cron while the scheduler is on for one tenant. The
// leader zero-inits plumbline_scheduler_fires_total for these names
// (Spec 10.4.5).
func TestSchedulerEntriesAreTheGlobalSchedulers(t *testing.T) {
	for _, c := range []struct {
		name      string
		remediate bool
		want      string // the value of remediate-scan
	}{
		{"release defaults, remediate off", false, model.CronOff},
		{"remediate on for one tenant", true, "15 * * * *"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := config.Defaults()
			if c.remediate {
				cfg.Schedulers.Remediate.Enabled = true
				cfg.Schedulers.Remediate.Cron = "15 * * * *"
				cfg.Tenants = []config.Tenant{{ID: "a", Orgs: []string{"a"}}}
			}
			entries, err := schedulerEntries(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range entries {
				got = append(got, string(e.Name))
				if e.Name != model.SchedulerRemediateScan {
					continue
				}
				if e.Value != c.want || e.Action != model.TaskRemediateScan || e.Executor != model.ExecutorAPI {
					t.Errorf("remediate-scan entry: value %q, task %s of %s; want value %q, task %s of %s",
						e.Value, e.Action, e.Executor, c.want, model.TaskRemediateScan, model.ExecutorAPI)
				}
			}
			want := make([]string, 0, len(model.SchedulerNames))
			for _, n := range model.SchedulerNames {
				want = append(want, string(n))
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("scheduler entries of the controller:\n got %v\nwant %v (model.SchedulerNames, Spec 3.2.8)", got, want)
			}
		})
	}
}
