package config

import (
	"crypto/subtle"
	"fmt"
	"net/url"
	"time"
)

// The Merge Confidence checks of Spec 9.8 CHK-16 and its warnings (Spec 6.12,
// ADR-024; design decision ADR-039, M5 Q-94, Q-95, Q-96).

// MergeConfidenceDatasources are the allowedValues of the CLI option
// mergeConfidenceDatasources of the pinned CLI (Spec 9.8 CHK-16; a test
// compares the list with options.json of each pin).
var MergeConfidenceDatasources = []string{"go", "maven", "npm", "nuget", "packagist", "pypi", "rubygems"}

// The bounds of CHK-16: upstreamTimeout below the 60 s request timeout of
// the CLI (Spec 6.12), responseCacheTTL at most 60 min (Q-94).
const (
	mcCLITimeout     = 60 * time.Second
	mcMaxResponseTTL = 60 * time.Minute
)

// CHK-16: depot.mergeConfidence.enabled: true needs the key file in the
// depot-http role, and depot.http.enabled: true. The values of
// depot.mergeConfidence pass the rules of Spec 9.8 CHK-16 whatever the
// switch says, so `plumbline config check` finds a bad value before the
// owner turns the switch on. The type tags already refuse upstreamTimeout
// 0, a negative maxQueueWait or responseCacheTTL, budget.concurrency 0 and a
// URL with user information; CHK-16 adds the other rules (one line for one
// fault, UT-01).
func chk16(in *checkInput) []Problem {
	var out []Problem
	mc := in.cfg.Depot.MergeConfidence
	const base = "depot.mergeConfidence"
	if len(mc.Datasources) == 0 {
		out = append(out, problem(base+".datasources", "must not be empty (Spec 6.12)"))
	}
	seen := map[string]bool{}
	for i, d := range mc.Datasources {
		p := fmt.Sprintf("%s.datasources[%d]", base, i)
		switch {
		case !contains(MergeConfidenceDatasources, d):
			out = append(out, problem(p, "%q is not an allowed value of the pinned CLI: %v (Spec 6.12)", d, MergeConfidenceDatasources))
		case seen[d]:
			out = append(out, problem(p, "duplicate datasource %q", d))
		}
		seen[d] = true
	}
	// upstream is an https:// URL, with no dev-mode exception (Spec 9.8
	// CHK-16): the url type check allows the empty value and, with
	// PLUMBLINE_DEV_MODE=true, http://, and mcproxy refuses both at the
	// start. A value that the type check refused already has its line.
	if up := mc.Upstream; up.check(in.devMode()) == nil {
		u, err := url.Parse(string(up))
		switch {
		case up == "" || err != nil || u.Scheme != "https":
			out = append(out, problem(base+".upstream", "must be an https:// URL, also with PLUMBLINE_DEV_MODE=true (Spec 6.12)"))
		case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "":
			out = append(out, problem(base+".upstream", "must have no query and no fragment (Spec 6.12)"))
		}
	}
	if mc.UpstreamTimeout >= mcCLITimeout {
		out = append(out, problem(base+".upstreamTimeout", "must be below %s, the request timeout of the CLI, got %s (Spec 6.12)", mcCLITimeout, mc.UpstreamTimeout))
	}
	if mc.ResponseCacheTTL > mcMaxResponseTTL {
		out = append(out, problem(base+".responseCacheTTL", "must be %s or less, got %s (Spec 6.12)", mcMaxResponseTTL, mc.ResponseCacheTTL))
	}
	if msg := placeholderProblem(mc.PlaceholderToken); msg != "" {
		out = append(out, problem(base+".placeholderToken", "%s", msg))
	}
	// A switch that could not be decoded keeps its default or the value of
	// the file that its environment variable overrides: the rules of
	// "enabled: true" do not judge it (Spec 9.8 "Report").
	if !mc.Enabled || in.undecided(base+".enabled") {
		return out
	}
	if !in.cfg.Depot.HTTP.Enabled && !in.undecided("depot.http.enabled") {
		out = append(out, problem(base+".enabled", "true needs depot.http.enabled: true; the pass-through runs in depot-http (Spec 6.12)"))
	}
	if mc.KeyFile == "" {
		return append(out, problem(base+".keyFile", "depot.mergeConfidence.enabled: true needs the key file (OD-4)"))
	}
	if in.role != RoleDepotHTTP || in.skipFiles {
		return out
	}
	s, err := readSecretFile(in.readFile, string(mc.KeyFile))
	if err != nil {
		return append(out, problem(base+".keyFile", "depot.mergeConfidence.enabled: true needs the key file: %v", err))
	}
	if msg := headerValueProblem(s); msg != "" {
		return append(out, problem(base+".keyFile", "%s", msg))
	}
	if subtle.ConstantTimeCompare([]byte(s), []byte(mc.PlaceholderToken)) == 1 {
		return append(out, problem(base+".keyFile", "the key must differ from depot.mergeConfidence.placeholderToken (Spec 6.12)"))
	}
	in.cfg.Secrets.MergeConfidenceKey = NewSecret(s)
	return out
}

// placeholderProblem: placeholderToken is not empty and has only printable
// ASCII characters (Spec 9.8 CHK-16).
func placeholderProblem(s string) string {
	if s == "" {
		return "must not be empty; the CLI needs a token to turn the feature on (Spec 6.12)"
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return "must have only printable ASCII characters (Spec 9.8 CHK-16)"
		}
	}
	return ""
}

// headerValueProblem: after the removal of one final line break (Spec 9.3),
// the key has no CR, LF or other control character and only visible ASCII
// or spaces, because it becomes an HTTP header value (Spec 9.8 CHK-16, M5
// Q-96). The message never holds the value.
func headerValueProblem(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' && (s[i] < 0x21 || s[i] > 0x7e) {
			return "the key file holds a control character, a line break or a byte that is not visible ASCII or a space; the key becomes an HTTP header value (Spec 9.3, Spec 9.8 CHK-16)"
		}
	}
	return ""
}

// warnMergeConfidence gives the two warnings of Spec 9.8 (Spec 6.12, M5
// Q-96): the global switch is on while no pair of a tenant and a pool has
// both switches on; a tenant or pool switch is on while the global switch is
// off. The controller then writes no Merge Confidence key.
//
// A switch that could not be decoded keeps its default, false, which says
// nothing about the value of the operator, and no warning judges it (Spec
// 9.8 "Report"). So the global switch must be decoded, and the pair warning
// needs all tenant switches, or all pool switches, decoded and off. A
// warning at the path of a switch that could not be decoded is dropped by
// loader.report.
func (l *loader) warnMergeConfidence() {
	c := l.cfg
	mc := c.Depot.MergeConfidence
	if l.undecided("depot.mergeConfidence.enabled") {
		return
	}
	if mc.Enabled {
		tenant, tenantUnread := false, l.undecided("tenants")
		for i, t := range c.Tenants {
			tenant = tenant || t.MergeConfidence
			tenantUnread = tenantUnread || l.undecided(fmt.Sprintf("tenants[%d].mergeConfidence", i))
		}
		pool, poolUnread := false, l.undecided("pools")
		for i, p := range c.Pools {
			pool = pool || p.Depot.MergeConfidence
			poolUnread = poolUnread || l.undecided(fmt.Sprintf("pools[%d].depot.mergeConfidence", i))
		}
		if (!tenant && !tenantUnread) || (!pool && !poolUnread) {
			l.warn("depot.mergeConfidence.enabled", "true while no pair of a tenant and a pool has both Merge Confidence switches on (tenants[].mergeConfidence and pools[].depot.mergeConfidence); the controller writes no Merge Confidence key (Spec 6.12)")
		}
		return
	}
	for i, t := range c.Tenants {
		if t.MergeConfidence {
			l.warn(fmt.Sprintf("tenants[%d].mergeConfidence", i), "true while depot.mergeConfidence.enabled is false; the controller writes no Merge Confidence key (Spec 6.12)")
		}
	}
	for i, p := range c.Pools {
		if p.Depot.MergeConfidence {
			l.warn(fmt.Sprintf("pools[%d].depot.mergeConfidence", i), "true while depot.mergeConfidence.enabled is false; the controller writes no Merge Confidence key (Spec 6.12)")
		}
	}
}
