package inbox

import (
	"fmt"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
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
		TenantOrgs:       []string{"coderpunch", "h3x", "lab"},
		RemediateEnabled: true, // the tenant lab turns remediate on (Spec 4.11.2)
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

// TestSettingsFromRemediate: Spec 4.5.4 row 43 and Spec 4.11.2 (Design
// choice: M5 Q-66): the map gets RemediateEnabled when the remediate
// scheduler is on for any tenant: schedulers.remediate.enabled, unless a
// tenant sets remediate.enabled false, or a tenant that sets it true. Row 43
// then maps a security advisory to the remediate-scan task (UT-04).
func TestSettingsFromRemediate(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name      string
		scheduler bool
		tenants   []*bool
		want      bool
	}{
		{"all off", false, []*bool{nil}, false},
		{"scheduler on", true, []*bool{nil}, true},
		{"tenant on", false, []*bool{&on}, true},
		{"scheduler on, tenant off", true, []*bool{&off}, false},
		{"scheduler and tenant on", true, []*bool{&on}, true},
		{"scheduler on, one tenant off, one inherits", true, []*bool{&off, nil}, true},
		{"scheduler off, one tenant off, one on", false, []*bool{&off, &on}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := &config.Config{}
			for i, en := range c.tenants {
				ten := config.Tenant{ID: fmt.Sprintf("t%d", i), Orgs: []string{fmt.Sprintf("org%d", i)}}
				if en != nil {
					ten.Remediate = &config.TenantRemediate{Enabled: en}
				}
				cfg.Tenants = append(cfg.Tenants, ten)
			}
			cfg.Schedulers.Remediate.Enabled = c.scheduler
			if got := SettingsFrom(cfg).Map.RemediateEnabled; got != c.want {
				t.Errorf("RemediateEnabled = %v, want %v", got, c.want)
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

// TestRow43WithRemediateScheduler: UT-04 row 43 of Spec 4.5.4 through the
// settings of the configuration: with the remediate scheduler on for a
// tenant, a security_advisory delivery maps to the remediate-scan task;
// with it off, to security-advisory-off (Spec 4.11.2; Design choice: M5
// Q-66).
func TestRow43WithRemediateScheduler(t *testing.T) {
	for _, on := range []bool{true, false} {
		cfg := &config.Config{Tenants: []config.Tenant{{ID: "core", Orgs: []string{"coderpunch"}}}}
		cfg.Schedulers.Remediate.Enabled = on
		e := platform.Event{Name: github.EventSecurityAdvisory, Action: "published", DeliveryID: "d-43"}
		acts := github.Mapper{}.Map(e, platform.RepoView{}, platform.Bot{Login: "bot[bot]"}, SettingsFrom(cfg).Map)
		if len(acts) != 1 {
			t.Fatalf("remediate %v: actions %+v, want one", on, acts)
		}
		want := platform.Action{Kind: platform.ActionRemediateScan, Rule: github.RuleSecurityAdvisory}
		if !on {
			want = platform.Action{Kind: platform.ActionIgnore, Rule: github.RuleSecurityAdvisoryOff}
		}
		if acts[0].Kind != want.Kind || acts[0].Rule != want.Rule {
			t.Errorf("remediate %v: action %s/%s, want %s/%s", on, acts[0].Kind, acts[0].Rule, want.Kind, want.Rule)
		}
	}
}
