package config

import (
	"fmt"
	"strings"

	"github.com/coderpunch/plumbline/internal/depot/pathglob"
)

// The remediate parts of Spec 9.8 CHK-07, CHK-09 and CHK-23 and the
// packageIndex warning (Spec 4.11; design decision ADR-039, M5 Q-65,
// Q-67, Q-68, Q-77, Q-78).

// OSVExportHost is the host of the OSV export that the remediate scan reads
// through depot-http (Spec 4.11.3: https://osv-vulnerabilities.storage.
// googleapis.com/<ECOSYSTEM>/all.zip).
const OSVExportHost = "osv-vulnerabilities.storage.googleapis.com"

// OSVEcosystems are the OSV ecosystems of Spec 4.11.6 (the right column of
// the datasource map), in the order of the table. A test compares the list
// with the spec table.
var OSVEcosystems = []string{"Maven", "crates.io", "Go", "Hackage", "Hex", "npm", "NuGet", "Packagist", "PyPI", "RubyGems"}

// remediateOrgsProblems is the remediate part of CHK-07: each key of
// schedulers.remediate.orgs is an organization of some tenants[].orgs,
// compared without case, and no two keys are equal without case (Spec 4.11.2,
// M5 Q-78). A typo would turn a security setting off without a sign.
//
// The lookup gives no line while an organization of tenants could not be
// decoded or is refused (Spec 9.8 "Report"). A key that is no organization
// name is in no tenant whatever such a value is, because validateKeys
// refuses each such name in tenants[].orgs, so it keeps its line.
func remediateOrgsProblems(in *checkInput) []Problem {
	var out []Problem
	seen := map[string]string{}
	for _, org := range sortedKeys(in.cfg.Schedulers.Remediate.Orgs) {
		p := "schedulers.remediate.orgs." + org
		k := strings.ToLower(org)
		if prev, dup := seen[k]; dup {
			out = append(out, problem(p, "the key equals the key %q without case; an organization has one entry (Spec 4.11.2)", prev))
			continue
		}
		seen[k] = org
		if in.cfg.TenantForOrg(org) == nil && (!isOrgName(org) || !in.tenantOrgsUnread) {
			out = append(out, problem(p, "the organization %q is in no tenants[].orgs (Spec 4.11.2)", org))
		}
	}
	return out
}

// remediatePresetProblems is the remediate part of CHK-09: no remediate
// preset (global, tenant or organization) has force.osvVulnerabilityAlerts:
// false (Spec 4.11.4, M5 Q-77). The release default is merged under each
// preset, so the scan finds its jobs only with this key true.
func remediatePresetProblems(c *Config) []Problem {
	var out []Problem
	check := func(path string, rc RenovateConfig) {
		force, ok := rc["force"].(map[string]any)
		if !ok {
			return
		}
		if v, ok := force["osvVulnerabilityAlerts"].(bool); ok && !v {
			out = append(out, problem(path+".force.osvVulnerabilityAlerts", "false is refused in a remediate preset; a remediate job needs the OSV alerts (Spec 4.11.4)"))
		}
	}
	check("schedulers.remediate.preset", c.Schedulers.Remediate.Preset)
	for i, t := range c.Tenants {
		if t.Remediate != nil {
			check(fmt.Sprintf("tenants[%d].remediate.preset", i), t.Remediate.Preset)
		}
	}
	for _, org := range sortedKeys(c.Schedulers.Remediate.Orgs) {
		check("schedulers.remediate.orgs."+org+".preset", c.Schedulers.Remediate.Orgs[org].Preset)
	}
	return out
}

// remediateOn is Config.RemediateOn by the values that were decoded (Spec
// 4.11.2): a tenant whose remediate switch could not be decoded, or that
// inherits a global switch that could not be decoded, does not count. Such a
// switch keeps a default that says nothing about the value of the operator,
// so no rule of the remediate scheduler judges it (Spec 9.8 "Report").
func remediateOn(c *Config, undecided func(string) bool) bool {
	global := c.Schedulers.Remediate.Enabled && !undecided("schedulers.remediate.enabled")
	for i, t := range c.Tenants {
		switch {
		case undecided(fmt.Sprintf("tenants[%d].remediate.enabled", i)):
		case t.Remediate != nil && t.Remediate.Enabled != nil:
			if *t.Remediate.Enabled {
				return true
			}
		case global:
			return true
		}
	}
	return false
}

// remediateDepotProblems is the remediate part of CHK-23 (Spec 4.11.3, M5
// Q-67, Q-68): when the remediate scheduler is on for any tenant,
// depot.http.enabled is true, the allowlist allows /<ECOSYSTEM>/all.zip of
// the OSV export host for each ecosystem of Spec 4.11.6, api.enableReporting
// and api.betaPackagesEnabled are true (the index write condition of Spec
// 7.7), and at least one pool has packageIndex: true. A scan without these
// settings cannot read the export, or matches nothing. The rules judge no
// switch that could not be decoded, and the allowlist rule looks up the OSV
// export entry only when allowlistJudged (Spec 9.8 "Report").
func remediateDepotProblems(in *checkInput) []Problem {
	c := in.cfg
	if !remediateOn(c, in.undecided) {
		return nil
	}
	var out []Problem
	const why = "the remediate scheduler is on for a tenant (Spec 4.11.2)"
	switch {
	case !c.Depot.HTTP.Enabled:
		out = append(out, problem("depot.http.enabled", "must be true: %s, and the scan reads the OSV export through depot-http (Spec 4.11.3)", why))
	case in.undecided("depot.http.enabled") || !allowlistJudged(in, OSVExportHost):
		// The line of the switch or of the entry stands alone.
	default:
		var missing []string
		for _, eco := range OSVEcosystems {
			if p := "/" + eco + "/all.zip"; !hostAllows(c.Depot.HTTP.Hosts, OSVExportHost, p) {
				missing = append(missing, p)
			}
		}
		if len(missing) > 0 {
			out = append(out, problem("depot.http.hosts", "the entry %s must allow the paths %s: %s (Spec 4.11.3)", OSVExportHost, strings.Join(missing, ", "), why))
		}
	}
	if !c.API.EnableReporting {
		out = append(out, problem("api.enableReporting", "must be true: %s, and the scan matches the package index, which the ingest writes only with the Reporting and Packages switches on (Spec 7.7)", why))
	}
	if !c.API.BetaPackagesEnabled {
		out = append(out, problem("api.betaPackagesEnabled", "must be true: %s, and the scan matches the package index, which the ingest writes only with the Reporting and Packages switches on (Spec 7.7)", why))
	}
	index := false
	for _, p := range c.Pools {
		index = index || p.PackageIndex
	}
	if !index {
		out = append(out, problem("pools", "at least one pool needs packageIndex: true: %s, and the scan matches only indexed repositories (Spec 4.11)", why))
	}
	return out
}

// hostAllows reports whether the allowlist entry of host allows path: a rule
// matches the path, or otherPaths is pass (Spec 6.6).
func hostAllows(hosts []DepotHost, host, path string) bool {
	for _, e := range hosts {
		if e.Host != host {
			continue
		}
		for _, r := range e.Rules {
			if m, err := pathglob.Compile(r.Path); err == nil && m.Match(path) {
				return true
			}
		}
		return e.OtherPaths == "pass"
	}
	return false
}

// warnRemediate gives the warning of Spec 9.8: a pool with packageIndex:
// false while another pool has packageIndex: true and the remediate
// scheduler is on for any tenant. The scan does not see the repositories
// of that pool (Spec 4.11, M5 Q-68). The warning judges no switch that could
// not be decoded (Spec 9.8 "Report").
func (l *loader) warnRemediate() {
	c := l.cfg
	if !remediateOn(c, l.undecided) {
		return
	}
	index := false
	for i, p := range c.Pools {
		index = index || (p.PackageIndex && !l.undecided(fmt.Sprintf("pools[%d].packageIndex", i)))
	}
	if !index {
		return // CHK-23 refuses it, or the switch that is on could not be decoded
	}
	for i, p := range c.Pools {
		if !p.PackageIndex {
			l.warn(fmt.Sprintf("pools[%d].packageIndex", i), "false while the remediate scheduler is on: the scan does not see the repositories of this pool (Spec 4.11)")
		}
	}
}
