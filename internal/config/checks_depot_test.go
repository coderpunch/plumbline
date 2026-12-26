package config

import (
	"os"
	"strings"
	"testing"
)

// osvHost is a github.com entry that allows the OSV database path of
// Spec 6.8.
const osvHost = "      - host: github.com\n        replace: true\n        rules: [{path: /renovatebot/osv-offline/releases/latest/download/osv-offline.zip, class: osv}]\n"

func hostsYAML(entries string) string {
	return "depot:\n  http:\n    hosts:\n" + entries
}

// TestCHK22 is UT-01 for CHK-22 (M2 Q-3, Q-15; Spec 6.3, Spec 6.8):
// depot.kv.address is host:port without a scheme; depot.kv.jobCommands
// entries are commands or command|subcommand, not all, the list is not empty
// and has get.
func TestCHK22(t *testing.T) {
	kv := func(s string) *fixture { return newFixture(RoleController, minimalYAML+"depot:\n  kv:\n"+s) }
	runChk(t, "CHK-22", []chkCase{
		{"scheme", kv("    address: depot-kv.plumbline.svc:6379\n"), kv("    address: rediss://depot-kv.plumbline.svc:6379\n"), "depot.kv.address", "without a scheme"},
		{"no port", nil, kv("    address: depot-kv.plumbline.svc\n"), "depot.kv.address", "host:port"},
		{"port 0", nil, kv("    address: depot-kv.plumbline.svc:0\n"), "depot.kv.address", "1 to 65535"},
		{"port too big", nil, kv("    address: depot-kv:65536\n"), "depot.kv.address", "1 to 65535"},
		// Spec 9.8 CHK-22: host:port. A sign is not part of a port, and the
		// host is a DNS name or an IP address (CHK-22, unlike CHK-23, allows
		// an IP address). The values below are not host:port and become
		// escaped garbage in RENOVATE_REDIS_URL (Spec 6.8).
		{"port with sign", kv("    address: \"10.96.0.12:6379\"\n"), kv("    address: depot-kv:+80\n"), "depot.kv.address", "1 to 65535"},
		{"user in host", kv("    address: \"[fd00::12]:6379\"\n"), kv("    address: user@depot-kv:6379\n"), "depot.kv.address", "DNS name or an IP address"},
		{"space in host", nil, kv("    address: depot kv:6379\n"), "depot.kv.address", "DNS name or an IP address"},
		{"path in host", nil, kv("    address: a/b:6379\n"), "depot.kv.address", "DNS name or an IP address"},
		{"all", kv("    jobCommands: [get, ping, object|encoding]\n"), kv("    jobCommands: [get, all]\n"), "depot.kv.jobCommands[1]", "all is refused"},
		{"client", nil, kv("    jobCommands: [get, client]\n"), "depot.kv.jobCommands[1]", "client is refused"},
		{"client name", nil, kv("    jobCommands: [get, ping, client|setinfo]\n"), "depot.kv.jobCommands[2]", "client is refused"},
		{"bad form", nil, kv("    jobCommands: [get, \"+set\"]\n"), "depot.kv.jobCommands[1]", "command|subcommand"},
		{"upper case", nil, kv("    jobCommands: [get, SET]\n"), "depot.kv.jobCommands[1]", "lowercase"},
		{"no get", nil, kv("    jobCommands: [set, ping]\n"), "depot.kv.jobCommands", "must contain get"},
		{"empty", nil, kv("    jobCommands: []\n"), "depot.kv.jobCommands", "must not be empty"},
	})
	// The release defaults pass (Spec 6.8 default block).
	newFixture(RoleCheck, minimalYAML).mustLoad(t)
}

// longHost is a DNS name of 255 characters: four labels of 60 characters
// and .example.org. Its first 253 characters (ending in example.o) are a
// valid name.
var longHost = strings.Repeat(strings.Repeat("a", 60)+".", 4) + "example.org"

// TestCHK23 is UT-01 for CHK-23 (M2 Q-23, Q-31, Q-32; Spec 6.6, Spec 6.8,
// Spec 6.11).
func TestCHK23(t *testing.T) {
	f := func(s string) *fixture { return newFixture(RoleController, minimalYAML+s) }
	runChk(t, "CHK-23", []chkCase{
		{"host IP", f(hostsYAML(osvHost + "      - host: nodejs.org\n")),
			f(hostsYAML(osvHost + "      - host: 10.0.0.1\n")), "depot.http.hosts[1].host", "IP address"},
		{"host empty label", nil, f(hostsYAML(osvHost + "      - host: a..b\n")), "depot.http.hosts[1].host", "each label"},
		// Spec 9.8 CHK-23 "a lowercase DNS name": at most 253 characters, the
		// rule of the depot-http allowlist at its start (Spec 6.6), so that
		// a host list that passes CHK-23 does not stop depot-http.
		{"host too long", f(hostsYAML(osvHost + "      - host: " + longHost[:253] + "\n")),
			f(hostsYAML(osvHost + "      - host: " + longHost + "\n")), "depot.http.hosts[1].host", "253"},
		{"redirect target too long", nil, f(hostsYAML(osvHost + "        redirectTargets: [" + longHost + "]\n")), "depot.http.hosts[0].redirectTargets[0]", "253"},
		{"redirect target port", f(hostsYAML(osvHost + "        redirectTargets: [objects.githubusercontent.com]\n")),
			f(hostsYAML(osvHost + "        redirectTargets: [\"objects.githubusercontent.com:443\"]\n")), "depot.http.hosts[0].redirectTargets[0]", "without a port"},
		{"redirect target IP", nil, f(hostsYAML(osvHost + "        redirectTargets: [\"169.254.169.254\"]\n")), "depot.http.hosts[0].redirectTargets[0]", "IP address"},
		{"redirect target upper", nil, f(hostsYAML(osvHost + "        redirectTargets: [Objects.example.com]\n")), "depot.http.hosts[0].redirectTargets[0]", "lowercase"},
		{"rule glob", f(hostsYAML(osvHost + "      - host: nodejs.org\n        rules: [{path: /dist/v*/**, class: immutable}]\n")),
			f(hostsYAML(osvHost + "      - host: nodejs.org\n        rules: [{path: /dist/v**, class: immutable}]\n")), "depot.http.hosts[1].rules[0].path", "whole segment"},
		{"forward proxy", nil, f("depot: {http: {forwardProxy: {enabled: true}}}\n"), "depot.http.forwardProxy.enabled", "Phase 2"},
		// Spec 6.8: no TO value starts with the FROM value of a later pair.
		// The TO values start with depot.http.url, so a later entry for the
		// host of depot-http breaks the rule.
		{"url replace order", f(hostsYAML(osvHost + "      - host: depot-http.plumbline.svc\n        replace: false\n")),
			f("depot:\n  http:\n    url: https://mirror.example.org\n    hosts:\n" + osvHost + "      - host: mirror.example.org\n        replace: true\n"),
			"depot.http.hosts[1].host", "prefix of the TO value"},
		{"osv path", f(hostsYAML("      - host: github.com\n        otherPaths: pass\n")),
			f(hostsYAML("      - host: github.com\n        rules: [{path: /*/*/releases/download/**, class: immutable}]\n")), "depot.http.hosts", "OSV_OFFLINE_DATABASE_URL"},
		{"osv no github", nil, f(hostsYAML("      - host: nodejs.org\n")), "depot.http.hosts", "github.com"},
		{"admin url", f("depot: {http: {adminUrl: \"https://depot-http.plumbline.svc.cluster.local:8445\"}}\n"),
			f("depot: {http: {adminUrl: \"https://depot-http.example.org:8445\"}}\n"), "depot.http.adminUrl", "<service>.<namespace>.svc"},
		// Spec 9.8 CHK-23 states the host form of depot.http.adminUrl
		// without a condition (Spec 6.6), so it also holds with
		// depot.http.enabled: false.
		{"admin url, depot-http off", f("depot: {http: {enabled: false, adminUrl: \"https://depot-http.plumbline.svc:8445\"}}\n"),
			f("depot: {http: {enabled: false, adminUrl: \"https://10.0.0.1:8445\"}}\n"), "depot.http.adminUrl", "<service>.<namespace>.svc"},
	})
	// With depot.http.enabled: false, the rules that need the mirror do not
	// apply (the OSV path and the URL_REPLACE order).
	f("depot:\n  http:\n    enabled: false\n    hosts:\n      - host: nodejs.org\n").mustLoad(t)
	// The pattern tag reports an upper-case host; CHK-23 adds no second
	// line (UT-01: one problem line).
	f(hostsYAML(osvHost+"      - host: Nodejs.org\n")).wantOneProblem(t, "depot.http.hosts[1].host")
}

// TestCHK24 is UT-01 for CHK-24 (M2 Q-52, Q-62; Spec 6.7).
func TestCHK24(t *testing.T) {
	budgets := func(entries string) *fixture {
		return newFixture(RoleController, minimalYAML+"rateLimits:\n  hostBudgets:\n"+entries)
	}
	const api = "    - {matchHost: api.github.com, option: concurrentRequestLimit, budget: 50, scope: installation}\n"
	runChk(t, "CHK-24", []chkCase{
		{"zero", budgets(api), budgets("    - {matchHost: rubygems.org, option: maxRequestsPerSecond, budget: 0, scope: egress}\n"),
			"rateLimits.hostBudgets[0].budget", "more than 0"},
		{"duplicate pair", budgets(api + "    - {matchHost: \"https://crates.io/api/\", option: maxRequestsPerSecond, budget: 1, scope: egress}\n"),
			budgets("    - {matchHost: \"https://crates.io/api/\", option: maxRequestsPerSecond, budget: 1, scope: egress}\n    - {matchHost: crates.io, option: maxRequestsPerSecond, budget: 2, scope: egress}\n"),
			"rateLimits.hostBudgets[1].matchHost", "already in rateLimits.hostBudgets[0]"},
		{"concurrency fraction", nil, budgets("    - {matchHost: api.github.com, option: concurrentRequestLimit, budget: 50.5, scope: installation}\n"),
			"rateLimits.hostBudgets[0].budget", "integer budget"},
		{"concurrency URL", nil, budgets("    - {matchHost: \"https://api.github.com/\", option: concurrentRequestLimit, budget: 50, scope: installation}\n"),
			"rateLimits.hostBudgets[0].matchHost", "exact host"},
		// Spec 9.8 CHK-24: "a bare host name in matchHost". A glob and an
		// empty value are no host name; Renovate applies a rule without a
		// host to every host of the job (Spec 6.7).
		{"concurrency glob", nil, budgets("    - {matchHost: \"*.github.com\", option: concurrentRequestLimit, budget: 5, scope: installation}\n"),
			"rateLimits.hostBudgets[0].matchHost", "exact host"},
		{"concurrency empty", nil, budgets("    - {matchHost: \"\", option: concurrentRequestLimit, budget: 5, scope: installation}\n"),
			"rateLimits.hostBudgets[0].matchHost", "must name a host"},
		// Spec 9.8 CHK-24: each pair has "the host name of matchHost"; an
		// empty value has none, for each option.
		{"rate empty", nil, budgets("    - {matchHost: \"\", option: maxRequestsPerSecond, budget: 1, scope: egress}\n"),
			"rateLimits.hostBudgets[0].matchHost", "must name a host"},
		{"rate fraction", nil, budgets("    - {matchHost: rubygems.org, option: maxRequestsPerSecond, budget: 0.25, scope: egress}\n"),
			"rateLimits.hostBudgets[0].budget", "SP-19"},
	})
	// The same host with two options is two pairs.
	budgets(api + "    - {matchHost: api.github.com, option: maxRequestsPerSecond, budget: 10, scope: installation}\n").mustLoad(t)
}

// TestMatchHostName: the host name of a matchHost value (M2 Q-52).
func TestMatchHostName(t *testing.T) {
	for in, want := range map[string]string{
		"https://crates.io/api/":     "crates.io",
		"api.github.com":             "api.github.com",
		"RubyGems.org":               "rubygems.org",
		"https://Example.org:8443/x": "example.org",
	} {
		if got := MatchHostName(in); got != want {
			t.Errorf("MatchHostName(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestCHK25 is UT-01 for CHK-25 (M2 Q-78; Spec 9.2 pools[].dryRun).
func TestCHK25(t *testing.T) {
	pools := func(s string) *fixture {
		return newFixture(RoleController, minimalYAML+"queues: [{name: dry}, {name: other}]\npools:\n"+s)
	}
	img := "    image: ghcr.io/coderpunch/plumbline-job:45.3.2@sha256:" + digest + "\n"
	runChk(t, "CHK-25", []chkCase{
		{"shared queue",
			pools("  - name: a\n" + img + "    queues: [main, other]\n  - name: d\n" + img + "    queues: [dry]\n    dryRun: full\n"),
			pools("  - name: a\n" + img + "    queues: [main, dry]\n  - name: d\n" + img + "    queues: [dry]\n    dryRun: full\n"),
			"pools[1].queues[0]", `served by the pool "a"`},
		{"all serves every queue", nil,
			pools("  - name: a\n" + img + "    queues: [all]\n  - name: d\n" + img + "    queues: [dry]\n    dryRun: full\n"),
			"pools[1].queues[0]", "without dryRun"},
		{"dry-run pool with all", nil,
			pools("  - name: a\n" + img + "    queues: [other]\n  - name: d\n" + img + "    queues: [all]\n    dryRun: full\n"),
			"pools[1].queues[0]", "without dryRun"},
	})
	// Two dry-run pools can share a queue.
	pools("  - name: d1\n" + img + "    queues: [dry]\n    dryRun: full\n  - name: d2\n" + img + "    queues: [dry]\n    dryRun: full\n").mustLoad(t)
}

// TestDepotWarnings is UT-01 for the M2 load warnings of Spec 9.8: the
// NFR-RATE-002 budget warning (M2 Q-58, Q-50). The pre-M5 warning of
// depot.mergeConfidence.enabled is gone (TestNoPreM5Warnings).
func TestDepotWarnings(t *testing.T) {
	warnAt := func(t *testing.T, f *fixture, path, text string) {
		t.Helper()
		cfg, problems := f.load()
		if cfg == nil {
			t.Fatalf("a warning stopped the load: %v", problems)
		}
		for _, w := range Warnings(problems) {
			if w.Path == path && strings.Contains(w.Message, text) {
				return
			}
		}
		t.Errorf("want a warning at %s with %q, got %v", path, text, problems)
	}
	tenants := func(cap int) string {
		return "tenants: [{id: t, orgs: [o], maxConcurrentJobs: " + string(rune('0'+cap)) + "}]\nlimits: {clusterMaxJobs: 9}\n"
	}
	// Spec 6.7: B = 50, C = 9 gives 96 (no warning); C = 10 gives 101.
	cfg, problems := newFixture(RoleCheck, minimalYAML+tenants(9)).load()
	if cfg == nil || len(Warnings(problems)) != 0 {
		t.Errorf("C = 9: problems %v", problems)
	}
	warnAt(t, newFixture(RoleCheck, minimalYAML+"tenants: [{id: t, orgs: [o], maxConcurrentJobs: 10}]\nlimits: {clusterMaxJobs: 10}\n"),
		"rateLimits.hostBudgets[0].budget", "101 concurrent requests")
	// Spec 9.8 warnings: the sum runs to the largest tenant cap, and
	// limits.clusterMaxJobs does not bound it (Spec 6.7: "the tenant cap
	// must stay at 9 or less"). B = 50, C = 12 gives 109.
	warnAt(t, newFixture(RoleCheck, minimalYAML+"tenants: [{id: t, orgs: [o], maxConcurrentJobs: 12}]\nlimits: {clusterMaxJobs: 9}\n"),
		"rateLimits.hostBudgets[0].budget", "12 jobs of one installation, the jobs can hold 109 concurrent requests")
}

// TestCoderpunchM2Depot is the end-of-M2 file check (DS-4, Spec 12.10,
// Spec 13.4.4): the coderpunch file has no global depot switch, so each
// pool gets the depot of its own keys: depot-kv rw, depot-http and
// depot-state on for default, canary and measure; all off for
// measure-nodepot. The two dry-run queues are served only by the dry-run
// pools (CHK-25).
func TestCoderpunchM2Depot(t *testing.T) {
	data, err := os.ReadFile("testdata/coderpunch-12.10.yaml")
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(RoleController, string(data))
	f.files["/etc/plumbline/secrets/tenants/coderpunch/host-rules.json"] = `[{"matchHost": "ghcr.io", "username": "owner", "password": "ghp_readonly_token"}]`
	cfg := f.mustLoad(t)
	if !cfg.Depot.KV.Enabled || !cfg.Depot.HTTP.Enabled || !cfg.Depot.State.Enabled || cfg.Depot.MergeConfidence.Enabled {
		t.Errorf("global depot switches = %+v", cfg.Depot)
	}
	on := PoolDepot{KV: "rw", HTTP: true, State: true}
	want := map[string]PoolDepot{"default": on, "canary": on, "measure": on, "measure-nodepot": {KV: "off"}}
	for _, p := range cfg.Pools {
		if got := cfg.EffectiveDepot(p); got != want[p.Name] {
			t.Errorf("pool %s: EffectiveDepot = %+v, want %+v", p.Name, got, want[p.Name])
		}
	}
	for _, q := range []string{"dryrun", "dryrun-nodepot"} {
		for _, p := range cfg.Pools {
			if p.PoolServes(q) && p.DryRun != "full" {
				t.Errorf("queue %s is served by the pool %s without dryRun", q, p.Name)
			}
		}
	}
}
