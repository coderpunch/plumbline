package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// remediateReady are the settings that CHK-23 needs while the remediate
// scheduler is on for a tenant (Spec 9.8, M5 Q-67, Q-68): the index write
// switches and a pool with packageIndex (the default); depot.http and its
// OSV rule are on by default.
const remediateReady = "api: {enableReporting: true, betaPackagesEnabled: true}\n" + "pools:\n  - name: p\n    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"

// remediateYAML is a file with three tenants: "on" inherits the global
// switch, "off" sets enabled: false, "own" sets its own values.
const remediateYAML = minimalYAML + remediateReady + `schedulers:
  remediate:
    enabled: %s
    minSeverity: HIGH
    spread: 10m
    preset: {labels: [global]}
    orgs:
      Acme: {minSeverity: LOW, preset: {labels: [org]}}
tenants:
  - id: on
    orgs: [acme, beta]
  - id: off
    orgs: [gamma]
    remediate: {enabled: false}
  - id: own
    orgs: [delta]
    remediate: {enabled: true, minSeverity: CRITICAL, spread: 2m, preset: {labels: [tenant]}}
`

// TestRemediateFor is UT-01 for Spec 4.11.2 (Design choice: M5 Q-65, Q-66,
// Q-77, Q-84, C-7): schedulers.remediate.orgs.<org> > tenants[].remediate >
// schedulers.remediate; a tenant enabled value overrides the global switch;
// an organization in no tenant is off; the release default preset is the
// lowest layer; the organization key compares without case.
func TestRemediateFor(t *testing.T) {
	def := DefaultRemediatePreset()
	global := RenovateConfig{"labels": []any{"global"}}
	tenant := RenovateConfig{"labels": []any{"tenant"}}
	org := RenovateConfig{"labels": []any{"org"}}
	for _, globalOn := range []bool{true, false} {
		on := map[bool]string{true: "true", false: "false"}[globalOn]
		cfg := newFixture(RoleCheck, strings.Replace(remediateYAML, "%s", on, 1)).mustLoad(t)
		for _, tc := range []struct {
			org  string
			want RemediateSettings
		}{
			// The organization values win over the global values; the
			// global switch applies to a tenant without its own value.
			{"ACME", RemediateSettings{globalOn, "LOW", 10 * time.Minute, []RenovateConfig{def, global, org}}},
			{"beta", RemediateSettings{globalOn, "HIGH", 10 * time.Minute, []RenovateConfig{def, global}}},
			// The tenant enabled: false overrides a global true.
			{"gamma", RemediateSettings{false, "HIGH", 10 * time.Minute, []RenovateConfig{def, global, nil}}},
			// The tenant values win over the global values; a tenant true
			// is on with the global switch off.
			{"delta", RemediateSettings{true, "CRITICAL", 2 * time.Minute, []RenovateConfig{def, global, tenant}}},
			// Q-84: an organization in no tenant is off.
			{"stranger", RemediateSettings{false, "HIGH", 10 * time.Minute, []RenovateConfig{def, global}}},
		} {
			got := cfg.RemediateFor(tc.org)
			if got.Enabled != tc.want.Enabled || got.MinSeverity != tc.want.MinSeverity || got.Spread != tc.want.Spread {
				t.Errorf("global %v, %s: %+v, want %+v", globalOn, tc.org, got, tc.want)
			}
			if len(got.Presets) != len(tc.want.Presets) {
				t.Fatalf("global %v, %s: %d presets, want %d", globalOn, tc.org, len(got.Presets), len(tc.want.Presets))
			}
			for i := range got.Presets {
				if len(got.Presets[i]) == 0 && len(tc.want.Presets[i]) == 0 {
					continue
				}
				if !reflect.DeepEqual(got.Presets[i], tc.want.Presets[i]) {
					t.Errorf("global %v, %s: preset %d = %v, want %v", globalOn, tc.org, i, got.Presets[i], tc.want.Presets[i])
				}
			}
		}
		// Q-66: the scheduler is on for any tenant ("own" always is).
		if !cfg.RemediateOn() {
			t.Errorf("global %v: RemediateOn = false with a tenant enabled: true", globalOn)
		}
	}
}

// TestRemediateDefaultPresetBelowUser is Q-77: a user preset at
// schedulers.remediate.preset does not remove the release default, which
// stays the lowest layer.
func TestRemediateDefaultPresetBelowUser(t *testing.T) {
	cfg := newFixture(RoleCheck, minimalYAML+"schedulers: {remediate: {preset: {labels: [x]}}}\ntenants: [{id: t, orgs: [o]}]\n").mustLoad(t)
	p := cfg.RemediateFor("o").Presets
	if !reflect.DeepEqual(p[0], DefaultRemediatePreset()) || !reflect.DeepEqual(p[1], RenovateConfig{"labels": []any{"x"}}) {
		t.Fatalf("presets = %v", p)
	}
}

// TestRemediateOn is Q-66: on when the global switch is on and a tenant
// does not set false, or when a tenant sets true; off without a tenant.
func TestRemediateOn(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		want       bool
	}{
		{"default", "", false},
		{"global on, no tenant", "schedulers: {remediate: {enabled: true}}\n", false},
		{"global on, one tenant", "schedulers: {remediate: {enabled: true}}\ntenants: [{id: t, orgs: [o]}]\n", true},
		{"global on, tenant off", "schedulers: {remediate: {enabled: true}}\ntenants: [{id: t, orgs: [o], remediate: {enabled: false}}]\n", false},
		{"global off, tenant on", "tenants: [{id: t, orgs: [o], remediate: {enabled: true}}]\n", true},
		{"global off, tenant without value", "tenants: [{id: t, orgs: [o], remediate: {minSeverity: LOW}}]\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := newFixture(RoleCheck, minimalYAML+remediateReady+tc.yaml).mustLoad(t).RemediateOn(); got != tc.want {
				t.Errorf("RemediateOn = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTenantRemediateRefusedKeys is Q-65: tenants[].remediate has no cron
// and no orgs key; the load refuses both as unknown keys.
func TestTenantRemediateRefusedKeys(t *testing.T) {
	for _, key := range []string{"cron: '0 * * * *'", "orgs: {o: {minSeverity: LOW}}"} {
		f := newFixture(RoleCheck, minimalYAML+"tenants: [{id: t, orgs: [o], remediate: {"+key+"}}]\n")
		_, problems := f.load()
		found := false
		for _, p := range problems {
			found = found || (!p.Warning && strings.HasPrefix(p.Path, "tenants[0].remediate.") && strings.Contains(p.Message, "unknown key"))
		}
		if !found {
			t.Errorf("%s: not refused: %v", key, problems)
		}
	}
}
