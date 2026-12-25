package inbox

import (
	"slices"
	"time"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// Settings are the configuration values of the inbox map (Spec 4.5.3,
// Spec 4.5.4 settings table, Spec 4.5.5, Spec 3.6.3).
type Settings struct {
	// Map is the MapConfig of EventMapper.Map.
	Map platform.MapConfig
	// Debounce is webhook.debounce: each webhook job gets not_before = now +
	// Debounce (Spec 4.5.5, ADR-004).
	Debounce time.Duration
	// OnboardingBranch and RebaseLabel fill RepoView (Spec 4.5.3); "" gives
	// the defaults of the mapper.
	OnboardingBranch string
	RebaseLabel      string
	// JobPriorities is limits.jobPriorities: the base priority of a reason
	// that it names (Spec 4.6).
	JobPriorities map[string]int
	// RetentionDays is retention.webhookInboxDays (initial 7, Spec 3.6.3).
	RetentionDays int
}

// SettingsFrom builds the Settings from the loaded configuration.
//
// Design choice: Spec 4.5.3 takes configFileNames, onboardingBranch and
// rebaseLabel from the Renovate admin configuration of the pool, but the pool
// of a job is chosen at dispatch, after the map. Thus ConfigFileNames is the
// union of the configFileNames of all pools (a larger list B costs at most a
// run too many), and OnboardingBranch and RebaseLabel are the value that all
// pools which set the option agree on; if two pools differ, the CLI default
// applies.
func SettingsFrom(cfg *config.Config) Settings {
	w := cfg.Webhook
	m := platform.MapConfig{
		BaseBranches:          w.EffectiveBaseBranches(),
		BranchPrefixes:        w.EffectiveBranchPrefixes(),
		PushTrigger:           w.PushTrigger,
		PushExtraPatterns:     append([]string(nil), w.PushExtraPatterns...),
		CheckTrigger:          w.CheckTrigger,
		DisabledReposHandling: w.DisabledReposHandling,
		// Spec 4.5.4 row 43, Spec 4.11.2: the remediate scheduler is on when
		// schedulers.remediate.enabled or the remediate.enabled of any tenant
		// is on (Design choice: M5 Q-66, cfg.RemediateOn); else row 43 maps
		// to security-advisory-off and inserts no task.
		RemediateEnabled: cfg.RemediateOn(),
	}
	for _, t := range cfg.Tenants {
		m.TenantOrgs = append(m.TenantOrgs, t.Orgs...)
	}
	var onboarding, rebase []string
	for _, p := range cfg.Pools {
		if names, ok := p.RenovateConfig["configFileNames"].([]any); ok {
			for _, n := range names {
				if s, ok := n.(string); ok && s != "" && !slices.Contains(m.ConfigFileNames, s) {
					m.ConfigFileNames = append(m.ConfigFileNames, s)
				}
			}
		}
		if s, ok := p.RenovateConfig["onboardingBranch"].(string); ok && s != "" {
			onboarding = append(onboarding, s)
		}
		if s, ok := p.RenovateConfig["rebaseLabel"].(string); ok && s != "" {
			rebase = append(rebase, s)
		}
	}
	return Settings{
		Map:              m,
		Debounce:         w.Debounce,
		OnboardingBranch: agreed(onboarding),
		RebaseLabel:      agreed(rebase),
		JobPriorities:    cfg.Limits.JobPriorities,
		RetentionDays:    cfg.Retention.WebhookInboxDays,
	}
}

// priority is the base priority of Spec 4.6: limits.jobPriorities, else the
// table of Spec 4.6.
func (s Settings) priority(r model.Reason) int {
	if p, ok := s.JobPriorities[string(r)]; ok {
		return p
	}
	return r.BasePriority()
}

// PriorityFrom returns the Priority of Options for the configuration: the
// effective priority of Spec 4.6, the base of limits.jobPriorities or of the
// table of Spec 4.6 plus the priorityOffset of the repository rule, which
// applies to each job of the repository (Spec 4.3.2). A webhook reason is
// never schedule-*, so the remediate boost does not apply. It fails for a
// rule pattern that does not compile.
func PriorityFrom(cfg *config.Config) (func(model.Reason, string) int, error) {
	res, err := rules.NewResolver(cfg.RepositoryRules)
	if err != nil {
		return nil, err
	}
	return func(r model.Reason, repoFullName string) int {
		return rules.Priority(cfg, r, rules.OrgOf(repoFullName), res.Resolve(repoFullName).PriorityOffset, false)
	}, nil
}

// agreed returns the value if all values are equal, else "".
func agreed(vs []string) string {
	if len(vs) == 0 {
		return ""
	}
	for _, v := range vs[1:] {
		if v != vs[0] {
			return ""
		}
	}
	return vs[0]
}
