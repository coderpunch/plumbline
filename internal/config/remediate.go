package config

import (
	"strings"
	"time"
)

// RemediateSettings are the effective remediate settings of one
// organization (Spec 4.11.2): schedulers.remediate.orgs.<org> wins over
// tenants[].remediate, which wins over schedulers.remediate.
//
// Design choice: M5 Q-65, Q-66, Q-77 and C-7.
type RemediateSettings struct {
	// Enabled: tenants[].remediate.enabled overrides
	// schedulers.remediate.enabled for the tenant (a global true is on for
	// each tenant that does not set false; a tenant true is on for that
	// tenant only). An organization in no tenant is off (Q-84).
	Enabled bool
	// MinSeverity is LOW, MODERATE, HIGH or CRITICAL.
	MinSeverity string
	// Spread is the enqueue spread of the matches: the tenant spread, else
	// schedulers.remediate.spread.
	Spread time.Duration
	// Presets are the layers of the remediate preset (layer 5 of Spec 9.5),
	// lowest first: the release default of Spec 4.11.4 (Q-77: it is always
	// under every remediate preset, so force.osvVulnerabilityAlerts stays
	// true), schedulers.remediate.preset, tenants[].remediate.preset and
	// schedulers.remediate.orgs.<org>.preset. The job configuration merges
	// them in this order with the rules of Spec 5.4.2 (jobconfig.Merge), so
	// the precedence lives here and the merge rules in one place (C-7).
	// The slices hold the configuration maps themselves: a caller never
	// changes them.
	Presets []RenovateConfig
}

// RemediateFor returns the effective remediate settings of an organization.
// The organization name compares without case, as the tenant lists and the
// keys of schedulers.remediate.orgs (Spec 4.11.2, CHK-07).
func (c *Config) RemediateFor(org string) RemediateSettings {
	g := c.Schedulers.Remediate
	s := RemediateSettings{
		MinSeverity: g.MinSeverity,
		Spread:      g.Spread,
		Presets:     []RenovateConfig{DefaultRemediatePreset(), g.Preset},
	}
	t := c.TenantForOrg(org)
	if t == nil {
		// Q-84: an organization in no tenant gets no remediate job. The
		// global values still describe it, for the job configuration of a
		// remediate entry that exists.
		s.Presets = appendOrgPreset(s.Presets, g.Orgs, org, &s.MinSeverity)
		return s
	}
	s.Enabled = g.Enabled
	if tr := t.Remediate; tr != nil {
		if tr.Enabled != nil {
			s.Enabled = *tr.Enabled
		}
		if tr.MinSeverity != "" {
			s.MinSeverity = tr.MinSeverity
		}
		if tr.Spread != nil {
			s.Spread = *tr.Spread
		}
		s.Presets = append(s.Presets, tr.Preset)
	}
	s.Presets = appendOrgPreset(s.Presets, g.Orgs, org, &s.MinSeverity)
	return s
}

// appendOrgPreset applies schedulers.remediate.orgs.<org>: its minSeverity
// and its preset win over the tenant and the global values.
func appendOrgPreset(presets []RenovateConfig, orgs map[string]RemediateOrg, org string, minSeverity *string) []RenovateConfig {
	for _, name := range sortedKeys(orgs) {
		if !strings.EqualFold(name, org) {
			continue
		}
		o := orgs[name]
		if o.MinSeverity != "" {
			*minSeverity = o.MinSeverity
		}
		presets = append(presets, o.Preset)
	}
	return presets
}

// RemediateOn reports whether the remediate scheduler is on for any tenant
// (Design choice: M5 Q-66): schedulers.remediate.enabled with at least one
// tenant that does not set enabled: false, or a tenant with enabled: true.
// The scheduler entry, webhook row 43 and the check configuration of
// Spec 5.16.2 item 4 use it.
func (c *Config) RemediateOn() bool {
	for i := range c.Tenants {
		t := &c.Tenants[i]
		on := c.Schedulers.Remediate.Enabled
		if t.Remediate != nil && t.Remediate.Enabled != nil {
			on = *t.Remediate.Enabled
		}
		if on {
			return true
		}
	}
	return false
}
