package inbox

import (
	"fmt"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// TestSettingsFrom: the MapConfig of Spec 4.5.3 from the configuration. The
// user lists add to master, main, develop and renovate/ (EE-039, EE-040);
// TenantOrgs holds all tenants[].orgs values (Spec 4.5.7, ADR-026).
func TestSettingsFrom(t *testing.T) {
	on := true
	cfg := &config.Config{
		Webhook: config.Webhook{
			BaseBranches: []string{"release", "main"}, BranchPrefixes: []string{"deps/"},
			PushTrigger: "any", PushExtraPatterns: []string{"*.nix"}, CheckTrigger: "off",
			DisabledReposHandling: "full", Debounce: 15 * time.Second,
		},
		Tenants: []config.Tenant{
			{ID: "core", Orgs: []string{"coderpunch", "h3x"}},
			{ID: "lab", Orgs: []string{"lab"}, Remediate: &config.TenantRemediate{Enabled: &on}},
		},
		Pools: []config.Pool{
			{Name: "a", RenovateConfig: config.RenovateConfig{"configFileNames": []any{"ci/renovate.json"}, "onboardingBranch": "bot/configure", "rebaseLabel": "rebase-me"}},
			{Name: "b", RenovateConfig: config.RenovateConfig{"configFileNames": []any{"ci/renovate.json", "x.json"}, "onboardingBranch": "bot/configure", "rebaseLabel": "other"}},
		},
		Limits:    config.Limits{JobPriorities: map[string]int{"automerge": 95}},
		Retention: config.Retention{WebhookInboxDays: 9},
	}
	s := SettingsFrom(cfg)
	want := platform.MapConfig{
		BaseBranches: []string{"master", "main", "develop", "release"}, BranchPrefixes: []string{"renovate/", "deps/"},
		ConfigFileNames: []string{"ci/renovate.json", "x.json"}, PushTrigger: "any", PushExtraPatterns: []string{"*.nix"},
		CheckTrigger: "off", DisabledReposHandling: "full",
		TenantOrgs: []string{"coderpunch", "h3x", "lab"},
	}
	if fmt.Sprint(s.Map) != fmt.Sprint(want) {
		t.Errorf("map config\n got %+v\nwant %+v", s.Map, want)
	}
	if s.Debounce != 15*time.Second || s.OnboardingBranch != "bot/configure" || s.RebaseLabel != "" || s.RetentionDays != 9 {
		t.Errorf("settings %+v", s)
	}
	if s.priority(model.ReasonAutomerge) != 95 || s.priority(model.ReasonPRUpdate) != 90 {
		t.Errorf("priorities %d %d", s.priority(model.ReasonAutomerge), s.priority(model.ReasonPRUpdate))
	}
}

// TestSettingsFromRemediateM1: Spec 13.4.3 and Spec 13.4.7 put the OSV
// remediate scheduler in M5, and in M1 no executor has a handler for the
// action remediate-scan (Spec 4.10.2). Thus in M1 the map never gets
// RemediateEnabled, whatever schedulers.remediate.enabled and the tenant
// remediate.enabled values are: row 43 of Spec 4.5.4 then gives no task.
func TestSettingsFromRemediateM1(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name      string
		scheduler bool
		tenant    *bool
	}{
		{"all off", false, nil},
		{"scheduler on", true, nil},
		{"tenant on", false, &on},
		{"scheduler on, tenant off", true, &off},
		{"scheduler and tenant on", true, &on},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := &config.Config{Tenants: []config.Tenant{{ID: "core", Orgs: []string{"coderpunch"}}}}
			cfg.Schedulers.Remediate.Enabled = c.scheduler
			if c.tenant != nil {
				cfg.Tenants[0].Remediate = &config.TenantRemediate{Enabled: c.tenant}
			}
			if SettingsFrom(cfg).Map.RemediateEnabled {
				t.Error("RemediateEnabled in M1, want false (no remediate-scan handler before M5)")
			}
		})
	}
}

// TestPriorityFrom: the effective priority of a webhook job (Spec 4.6) is
// the base (limits.jobPriorities or the table) plus the priorityOffset of
// the winning repository rule (Spec 4.3.2), never below 0.
func TestPriorityFrom(t *testing.T) {
	cfg := &config.Config{
		Limits: config.Limits{JobPriorities: map[string]int{"automerge": 95}},
		RepositoryRules: []config.RepositoryRule{
			{Match: []string{"acme/*"}, PriorityOffset: new(7)},
			{Match: []string{"acme/low"}, PriorityOffset: new(-50)},
		},
	}
	prio, err := PriorityFrom(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		reason model.Reason
		repo   string
		want   int
	}{
		{"automerge", "other/x", 95},
		{"automerge", "acme/app", 102},
		{model.ReasonMainCommit, "acme/app", model.ReasonMainCommit.BasePriority() + 7},
		{model.ReasonMainCommit, "acme/low", max(model.ReasonMainCommit.BasePriority()-50, 0)},
	}
	for _, c := range cases {
		if got := prio(c.reason, c.repo); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.reason, c.repo, got, c.want)
		}
	}
	if _, err := PriorityFrom(&config.Config{RepositoryRules: []config.RepositoryRule{{Match: []string{"/(/"}}}}); err == nil {
		t.Error("a pattern that does not compile must fail")
	}
}
