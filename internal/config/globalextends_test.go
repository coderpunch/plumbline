package config

import (
	"strings"
	"testing"
)

// TestGlobalExtendsRefused: Spec 5.4.1, Spec 9.5 and Spec 11.2.1 (repository
// write users are "Limited. Renovate accepts no global options from them"),
// TM-23. The CLI 45.3.2 resolves the presets of globalExtends as global
// (administrator) configuration (dist/workers/global/config/parse/index.js),
// so repository content of the preset repository could set exec options and
// internal-host grants. No layer may hold globalExtends, also not in force,
// and the pool layer is no exception.
func TestGlobalExtendsRefused(t *testing.T) {
	preset := []any{"github>coderpunch/renovate-config"}
	tests := []struct {
		layer Layer
		path  string
		cfg   RenovateConfig
		want  string
	}{
		{LayerPool, "pools[0].renovateConfig", RenovateConfig{"globalExtends": preset}, "pools[0].renovateConfig.globalExtends"},
		{LayerTenant, "tenants[0].renovateConfig", RenovateConfig{"globalExtends": preset}, "tenants[0].renovateConfig.globalExtends"},
		{LayerRule, "repositoryRules[0].renovateConfig", RenovateConfig{"globalExtends": preset}, "repositoryRules[0].renovateConfig.globalExtends"},
		{LayerRemediate, "schedulers.remediate.preset", RenovateConfig{"globalExtends": preset}, "schedulers.remediate.preset.globalExtends"},
		{LayerTenant, "tenants[0].renovateConfig", RenovateConfig{"force": map[string]any{"globalExtends": preset}}, "tenants[0].renovateConfig.force.globalExtends"},
		{LayerPool, "pools[0].renovateConfig", RenovateConfig{"force": map[string]any{"globalExtends": preset}}, "pools[0].renovateConfig.force.globalExtends"},
	}
	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			problems := CheckLayerPolicy(tc.layer, tc.path, tc.cfg)
			if len(problems) != 1 || problems[0].Path != tc.want || !strings.Contains(problems[0].Message, "refused in every layer") {
				t.Errorf("CheckLayerPolicy(%s) = %+v, want one refusal at %s", tc.layer, problems, tc.want)
			}
		})
	}
}
