package jobconfig

import (
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/credprovider"
)

// MergeHostRules appends extra rules to the host rules of the merged layers
// (prototype:internal/runner/runner.go:L36-L50, kept by Spec 2.8.3). The
// configuration load refuses a host-rule list that is not valid (CHK-09,
// CHK-21), so the merge never ignores user input: it gets the decoded list,
// not JSON text. The result is a new list.
func MergeHostRules(existing []any, extra []map[string]any) []any {
	out := make([]any, 0, len(existing)+len(extra))
	out = append(out, existing...)
	for _, r := range extra {
		out = append(out, r)
	}
	return out
}

// staticHostRules maps credential host rules to the rules of config.json
// (prototype:internal/runner/runner.go:L233-L245, kept by Spec 2.8.3). With a
// username the credential is basic auth; a password without a username
// becomes a bearer token: renovate's docker auth ignores a password-only rule
// (it requires BOTH fields for basic auth), which would silently mean
// anonymous pulls. A rule that has a token keeps it.
func staticHostRules(rules []credprovider.HostRule) []credprovider.HostRule {
	out := make([]credprovider.HostRule, 0, len(rules))
	for _, r := range rules {
		if r.Username == "" && r.Password != "" && r.Token == "" {
			r.Token, r.Password = r.Password, ""
		}
		out = append(out, r)
	}
	return out
}

// perJob returns the host-rule value for one job (Spec 6.7). ceiling is the
// Renovate value for one process (16 for concurrentRequestLimit), or the
// budget itself.
func perJob(budget, n, ceiling int) int {
	v := budget / max(n, 1)
	return max(1, min(ceiling, v))
}

// concurrencyCeiling is the Renovate default concurrency of a host (Spec 6.7).
const concurrencyCeiling = 16

// perJobRate returns the fractional maxRequestsPerSecond for one job of the
// egress scope (Spec 6.7, verbatim). The controller uses it only after the
// fractional test passes (config.FractionalRequestsPerSecond).
func perJobRate(budget float64, n int) float64 {
	return budget / float64(max(n, 1))
}

// governanceRules are the computed host rules of the fleet budgets
// (Spec 6.7, layer 6 of Spec 5.4.2), and their values for
// plumbline_host_rule_value (Spec 6.7, Spec 10.4.5). installationJobs is
// the number of active jobs of the installation with the new job; the
// egress divisor is the setting limits.clusterMaxJobs (Spec 6.7, M2 Q-49).
// Plumbline writes integers until the fractional test SP-19 of Spec 13.2
// passes (FR-GOV-002): with fractional (config.FractionalRequestsPerSecond)
// a maxRequestsPerSecond value is budget / N without a floor.
//
// Design choice: with fractional, each maxRequestsPerSecond entry gets
// perJobRate with the divisor of its scope (FR-GOV-002 "divide a fleet
// budget of maxRequestsPerSecond into values for each job"); Spec 6.7 shows
// the egress scope, the only scope of the initial budgets.
func governanceRules(budgets []config.HostBudget, installationJobs, clusterCap int, fractional bool) ([]map[string]any, []HostRuleValue) {
	rules := make([]map[string]any, 0, len(budgets))
	values := make([]HostRuleValue, 0, len(budgets))
	for _, hb := range budgets {
		n := clusterCap
		if hb.Scope == "installation" {
			n = installationJobs
		}
		var v any
		var f float64
		switch {
		case hb.Option == "maxRequestsPerSecond" && fractional:
			f = perJobRate(hb.Budget, n)
			v = f
		default:
			// CHK-24 refuses a budget that is not an integer here.
			budget := int(hb.Budget)
			ceiling := budget
			if hb.Option == "concurrentRequestLimit" {
				ceiling = concurrencyCeiling
			}
			i := perJob(budget, n, ceiling)
			v, f = i, float64(i)
		}
		rules = append(rules, map[string]any{"matchHost": hb.MatchHost, hb.Option: v})
		values = append(values, HostRuleValue{Host: hb.MatchHost, Option: hb.Option, Value: f})
	}
	return rules, values
}
