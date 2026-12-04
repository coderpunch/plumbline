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

// governanceRules are the computed host rules of the fleet budgets
// (Spec 6.7, layer 6 of Spec 5.4.2). installationJobs is the number of
// active jobs of the installation with the new job; the egress divisor is
// the cluster cap. Plumbline writes integers until the fractional test of
// Spec 13.2 passes (Spec 6.7).
func governanceRules(budgets []config.HostBudget, installationJobs, clusterCap int) []map[string]any {
	out := make([]map[string]any, 0, len(budgets))
	for _, hb := range budgets {
		budget := int(hb.Budget)
		n := clusterCap
		if hb.Scope == "installation" {
			n = installationJobs
		}
		ceiling := budget
		if hb.Option == "concurrentRequestLimit" {
			ceiling = concurrencyCeiling
		}
		out = append(out, map[string]any{"matchHost": hb.MatchHost, hb.Option: perJob(budget, n, ceiling)})
	}
	return out
}
