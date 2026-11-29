package jobconfig

import (
	"reflect"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/credprovider"
)

// TestMergeHostRulesAppendsToUserRules is ported from
// prototype:internal/runner/runner_test.go (Spec 2.8.4): the extra rules
// come after the rules of the layers, and a rule without hostType keeps no
// hostType, so that it covers Docker images and OCI Helm charts.
func TestMergeHostRulesAppendsToUserRules(t *testing.T) {
	existing := []any{map[string]any{"matchHost": "npm.corp.io", "timeout": 1000.0}}
	extra := []credprovider.HostRule{{MatchHost: "reg.example.io", Username: "u", Password: "p"}}
	merged := MergeHostRules(existing, []map[string]any{extra[0].Map()})
	if len(merged) != 2 || merged[0].(map[string]any)["matchHost"] != "npm.corp.io" ||
		merged[1].(map[string]any)["matchHost"] != "reg.example.io" {
		t.Errorf("merged = %v", merged)
	}
	if _, hasHostType := merged[1].(map[string]any)["hostType"]; hasHostType {
		t.Error("a rule without hostType must not get one (it must cover docker AND oci helm)")
	}
	if len(existing) != 1 {
		t.Error("MergeHostRules changed its input")
	}
}

// TestStaticHostRulesUsernameLessBecomesToken is ported from
// prototype:internal/runner/runner_test.go (Spec 2.8.3, Spec 2.8.4).
func TestStaticHostRulesUsernameLessBecomesToken(t *testing.T) {
	rules := staticHostRules([]credprovider.HostRule{
		{MatchHost: "ghcr.io", Username: "bot", Password: "p1"},
		{MatchHost: "corp.io", Password: "p2", HostType: "docker"},
		{MatchHost: "npm.io", Token: "t3", Password: "p3"},
	})
	if len(rules) != 3 {
		t.Fatalf("rules = %+v", rules)
	}
	if rules[0].Username != "bot" || rules[0].Password != "p1" || rules[0].Token != "" {
		t.Errorf("basic-auth rule = %+v", rules[0])
	}
	// Renovate's docker auth ignores password-only rules; a username-less
	// credential must be sent as a bearer token instead.
	if rules[1].Token != "p2" || rules[1].Password != "" || rules[1].Username != "" || rules[1].HostType != "docker" {
		t.Errorf("token rule = %+v", rules[1])
	}
	if rules[2].Token != "t3" || rules[2].Password != "p3" {
		t.Errorf("a rule with a token changed: %+v", rules[2])
	}
}

// TestGovernanceRules checks the formula of Spec 6.7 and the initial values
// of its table: 16 for 1 or 2 active jobs of the installation, 1 for
// rubygems.org and crates.io with the cluster cap 6.
func TestGovernanceRules(t *testing.T) {
	for _, tt := range []struct{ budget, n, ceiling, want int }{
		{50, 1, 16, 16}, {50, 2, 16, 16}, {50, 6, 16, 8}, {50, 9, 16, 5}, {50, 100, 16, 1},
		{8, 6, 8, 1}, {1, 6, 1, 1}, {8, 0, 8, 8},
	} {
		if got := perJob(tt.budget, tt.n, tt.ceiling); got != tt.want {
			t.Errorf("perJob(%d, %d, %d) = %d, want %d", tt.budget, tt.n, tt.ceiling, got, tt.want)
		}
	}
	got := governanceRules(config.DefaultHostBudgets(), 2, 6)
	want := []map[string]any{
		{"matchHost": "api.github.com", "concurrentRequestLimit": 16},
		{"matchHost": "rubygems.org", "maxRequestsPerSecond": 1},
		{"matchHost": "https://crates.io/api/", "maxRequestsPerSecond": 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("governanceRules = %v, want %v", got, want)
	}
	if got := governanceRules(config.DefaultHostBudgets(), 6, 6)[0]["concurrentRequestLimit"]; got != 8 {
		t.Errorf("concurrentRequestLimit with 6 jobs of the installation = %v, want 8", got)
	}
}
