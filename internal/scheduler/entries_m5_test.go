package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// TestRemediateScanEntry is UT-02 (M5 part) with Spec 4.11.2 and 4.10.2:
// the scheduler remediate-scan inserts the task remediate-scan of the api
// with priority 50 and the fixed dedup key; its value is
// schedulers.remediate.cron while the scheduler is on for at least one
// tenant (M5 Q-66), else off; always is refused.
func TestRemediateScanEntry(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name    string
		global  bool
		tenants []config.Tenant
		cron    config.Cron
		want    string
	}{
		{"global on", true, []config.Tenant{{ID: "a", Orgs: []string{"a"}}}, "15 * * * *", "15 * * * *"},
		{"global off", false, []config.Tenant{{ID: "a", Orgs: []string{"a"}}}, "15 * * * *", "off"},
		{"tenant-only on", false, []config.Tenant{{ID: "a", Orgs: []string{"a"}}, {ID: "b", Orgs: []string{"b"}, Remediate: &config.TenantRemediate{Enabled: &on}}}, "5 * * * *", "5 * * * *"},
		{"global on, every tenant off", true, []config.Tenant{{ID: "a", Orgs: []string{"a"}, Remediate: &config.TenantRemediate{Enabled: &off}}}, "15 * * * *", "off"},
		{"global on, one tenant off", true, []config.Tenant{{ID: "a", Orgs: []string{"a"}, Remediate: &config.TenantRemediate{Enabled: &off}}, {ID: "b", Orgs: []string{"b"}}}, "15 * * * *", "15 * * * *"},
		{"no tenant", true, nil, "15 * * * *", "off"},
		{"cron off", true, []config.Tenant{{ID: "a", Orgs: []string{"a"}}}, "off", "off"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Schedulers.Remediate.Enabled = c.global
			cfg.Schedulers.Remediate.Cron = c.cron
			cfg.Tenants = c.tenants
			e, err := RemediateScanEntry(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if e.Name != model.SchedulerRemediateScan || e.Action != model.TaskRemediateScan || e.Executor != model.ExecutorAPI ||
				e.Priority != 50 || e.DedupKey != tasks.KeyRemediateScan || e.Value != c.want || (e.Cron == nil) != (c.want == "off") {
				t.Errorf("entry %+v, want value %s", e, c.want)
			}
		})
	}
	cfg := config.Defaults()
	cfg.Schedulers.Remediate.Enabled = true
	cfg.Tenants = []config.Tenant{{ID: "a", Orgs: []string{"a"}}}
	cfg.Schedulers.Remediate.Cron = "always"
	if _, err := RemediateScanEntry(cfg); err == nil {
		t.Error("always is accepted for remediate-scan")
	}
	// Entries keeps the schedulers of M1; the controller wiring adds
	// remediate-scan.
	all, err := Entries(config.Defaults())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if e.Name == model.SchedulerRemediateScan {
			t.Fatal("Entries has remediate-scan")
		}
	}
}

// TestRemediateScanFire is IT-06 (M5 part), Spec 3.4.4 and 4.11.3: a fire
// of remediate-scan records one task remediate-scan of executor api with
// the key remediate-scan; with a pending task of a security_advisory
// webhook (row 43, same key) the fire adds no second task.
func TestRemediateScanFire(t *testing.T) {
	for _, pending := range []bool{false, true} {
		name := "fire alone"
		if pending {
			name = "webhook task pending"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			d := newDBEnv(t)
			cfg := config.Defaults()
			cfg.Schedulers.Remediate.Enabled = true
			cfg.Tenants = []config.Tenant{{ID: "t1", Orgs: []string{"acme"}}}
			e, err := RemediateScanEntry(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if pending {
				n, _ := tasks.Fixed(model.TaskRemediateScan, model.TaskReasonWebhook)
				if _, added, err := d.tq.Add(ctx, nil, n); err != nil || !added {
					t.Fatalf("webhook task: %v %v", added, err)
				}
			}
			d.e.Exec(`INSERT INTO plumbline.scheduler_state (name, cron, time_zone, configured_at)
VALUES ('remediate-scan', '15 * * * *', 'UTC', now() - interval '1 day')`)
			now := time.Now().UTC().Truncate(time.Hour).Add(15*time.Minute + time.Second)
			s := d.scheduler(t, cfg, func() time.Time { return now }, func(o *Options) { o.Entries = []Entry{e} })
			term, err := s.Start(ctx, d.fence)
			if err != nil {
				t.Fatal(err)
			}
			if err := term.Check(ctx); err != nil {
				t.Fatal(err)
			}
			if n := d.e.Int(`SELECT count(*) FROM plumbline.scheduler_fire WHERE name = 'remediate-scan'`); n != 1 {
				t.Errorf("fire rows %d, want 1", n)
			}
			var executor, key string
			var prio int
			d.e.Scan(`SELECT executor, dedup_key, priority FROM plumbline.task WHERE action = 'remediate-scan'`, nil, &executor, &key, &prio)
			if n := d.e.Int(`SELECT count(*) FROM plumbline.task WHERE action = 'remediate-scan'`); n != 1 || executor != "api" || key != "remediate-scan" || prio != 50 {
				t.Errorf("tasks %d: executor %s key %s priority %d", n, executor, key, prio)
			}
		})
	}
}
