package remediate

import (
	"reflect"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// TestEcosystemMap is UT-18: the map of Spec 4.11.6, row by row
// (renovate/lib/util/vulnerability/ecosystem.ts of the pinned CLI).
func TestEcosystemMap(t *testing.T) {
	want := map[string]string{
		"clojure": "Maven", "maven": "Maven", "crate": "crates.io", "go": "Go", "golang-version": "Go",
		"hackage": "Hackage", "hex": "Hex", "npm": "npm", "nuget": "NuGet", "packagist": "Packagist",
		"pypi": "PyPI", "rubygems": "RubyGems",
	}
	for ds, eco := range want {
		if got, ok := EcosystemOf(ds); !ok || got != eco {
			t.Errorf("EcosystemOf(%s) = %q, %v; want %s", ds, got, ok, eco)
		}
	}
	for _, ds := range []string{"docker", "github-tags", "NPM", "helm", ""} {
		if e, ok := EcosystemOf(ds); ok {
			t.Errorf("EcosystemOf(%q) = %s, want none", ds, e)
		}
	}
	if len(datasourceEcosystem) != len(want) {
		t.Errorf("map has %d rows, Spec 4.11.6 has %d", len(datasourceEcosystem), len(want))
	}
	got := Ecosystems([]string{"npm", "docker", "maven", "clojure", "npm", "golang-version"})
	if !reflect.DeepEqual(got, []string{"Go", "Maven", "npm"}) {
		t.Errorf("Ecosystems = %v", got)
	}
	if got := Datasources("Maven"); !reflect.DeepEqual(got, []string{"clojure", "maven"}) {
		t.Errorf("Datasources(Maven) = %v", got)
	}
}

// TestInEcosystem is UT-18 / Spec 4.11.6: a sub-ecosystem "<ECO>:<x>"
// matches (vulnerabilities.ts isPackageAffected); a prefix without the colon
// does not.
func TestInEcosystem(t *testing.T) {
	cases := []struct {
		affected, eco string
		want          bool
	}{
		{"npm", "npm", true}, {"Maven", "Maven", true}, {"Maven:https://repo.maven.apache.org/maven2", "Maven", true},
		{"PyPI:x", "PyPI", true}, {"npmx", "npm", false}, {"NPM", "npm", false}, {"", "npm", false},
		{"Go", "PyPI", false},
	}
	for _, c := range cases {
		if got := InEcosystem(c.affected, c.eco); got != c.want {
			t.Errorf("InEcosystem(%q, %q) = %v", c.affected, c.eco, got)
		}
	}
}

// TestNameRules is UT-18: the name rules of Spec 4.11.6: case ignored for
// each ecosystem; PyPI collapses each run of "-", "_" and "." to "-" (PEP
// 503, M5 Q-75, C-3); Go maps nothing for the OSV name go and passes
// stdlib, which the store maps to the toolchain rows named go (M5 Q-76);
// toolchain has no map; one key per datasource of the ecosystem (pairs).
func TestNameRules(t *testing.T) {
	cases := []struct {
		eco, name string
		want      []pkgindex.NameKey
	}{
		{"npm", "Lodash", []pkgindex.NameKey{{Datasource: "npm", Name: "lodash"}}},
		{"npm", "@Scope/Pkg_a.b", []pkgindex.NameKey{{Datasource: "npm", Name: "@scope/pkg_a.b"}}},
		{"PyPI", "Foo_Bar", []pkgindex.NameKey{{Datasource: "pypi", Name: "foo-bar"}}},
		{"PyPI", "foo.-_bar__baz", []pkgindex.NameKey{{Datasource: "pypi", Name: "foo-bar-baz"}}},
		{"NuGet", "Newtonsoft.Json", []pkgindex.NameKey{{Datasource: "nuget", Name: "newtonsoft.json"}}},
		{"Packagist", "Symfony/HTTP-Kernel", []pkgindex.NameKey{{Datasource: "packagist", Name: "symfony/http-kernel"}}},
		{"Maven", "org.Apache:Commons", []pkgindex.NameKey{{Datasource: "clojure", Name: "org.apache:commons"}, {Datasource: "maven", Name: "org.apache:commons"}}},
		{"Go", "stdlib", []pkgindex.NameKey{{Datasource: "go", Name: "stdlib"}, {Datasource: "golang-version", Name: "stdlib"}}},
		{"Go", "toolchain", []pkgindex.NameKey{{Datasource: "go", Name: "toolchain"}, {Datasource: "golang-version", Name: "toolchain"}}},
		{"Go", "go", nil},
		{"Go", "golang.org/x/net", []pkgindex.NameKey{{Datasource: "go", Name: "golang.org/x/net"}, {Datasource: "golang-version", Name: "golang.org/x/net"}}},
		{"npm", "", nil},
		{"Unknown", "x", nil},
	}
	for _, c := range cases {
		if got := NameKeys(c.eco, c.name); !reflect.DeepEqual(got, c.want) {
			t.Errorf("NameKeys(%s, %q) = %v, want %v", c.eco, c.name, got, c.want)
		}
	}
	if NormalizeName("npm", "a_b.c") != "a_b.c" || NormalizeName("PyPI", "A__B..C") != "a-b-c" {
		t.Error("NormalizeName: only PyPI collapses separators")
	}
}

// TestPerOrgMinimum is UT-18 (FR-SUB-004, FR-SUB-005): the minimum
// severity of each organization (Spec 4.11.2 effective settings) decides
// whether an advisory severity counts for a repository of that
// organization (Spec 4.11.3 step 4).
func TestPerOrgMinimum(t *testing.T) {
	cfg := config.Defaults()
	cfg.Schedulers.Remediate.Enabled = true
	cfg.Schedulers.Remediate.MinSeverity = "HIGH"
	cfg.Schedulers.Remediate.Spread = 10 * time.Minute
	off := false
	low := 5 * time.Minute
	cfg.Tenants = []config.Tenant{
		{ID: "t1", Orgs: []string{"acme", "beta"}, Remediate: &config.TenantRemediate{MinSeverity: "MODERATE", Spread: &low}},
		{ID: "t2", Orgs: []string{"gamma"}},
		{ID: "t3", Orgs: []string{"delta"}, Remediate: &config.TenantRemediate{Enabled: &off}},
	}
	cfg.Schedulers.Remediate.Orgs = map[string]config.RemediateOrg{"Beta": {MinSeverity: "CRITICAL"}}
	sevs := []string{"CRITICAL", "HIGH", "MEDIUM", "MODERATE", "LOW", "NONE", "UNKNOWN"}
	want := map[string][]bool{ // per org, per severity: counts for a match
		"acme":   {true, true, true, true, false, false, true},      // tenant MODERATE
		"beta":   {true, false, false, false, false, false, true},   // org key CRITICAL (case-free key)
		"gamma":  {true, true, false, false, false, false, true},    // global HIGH
		"delta":  {false, false, false, false, false, false, false}, // tenant off
		"nobody": {false, false, false, false, false, false, false}, // in no tenant (Q-84)
	}
	for org, row := range want {
		s := cfg.RemediateFor(org)
		for i, sev := range sevs {
			if got := s.Enabled && Meets(sev, s.MinSeverity); got != row[i] {
				t.Errorf("org %s severity %s: %v, want %v (settings %+v)", org, sev, got, row[i], s)
			}
		}
	}
	if cfg.RemediateFor("acme").Spread != low || cfg.RemediateFor("gamma").Spread != 10*time.Minute {
		t.Error("the tenant spread replaces the global spread (Spec 4.11.2)")
	}
}
