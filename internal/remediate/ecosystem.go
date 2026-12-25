package remediate

import (
	"regexp"
	"slices"
	"strings"

	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// Ecosystems of Spec 4.11.6 (renovate/lib/util/vulnerability/
// ecosystem.ts datasourceToOsvEcosystem).
const (
	EcosystemMaven     = "Maven"
	EcosystemCrates    = "crates.io"
	EcosystemGo        = "Go"
	EcosystemHackage   = "Hackage"
	EcosystemHex       = "Hex"
	EcosystemNpm       = "npm"
	EcosystemNuGet     = "NuGet"
	EcosystemPackagist = "Packagist"
	EcosystemPyPI      = "PyPI"
	EcosystemRubyGems  = "RubyGems"
)

// datasourceEcosystem is the map of Spec 4.11.6: datasource ID of the CLI
// to OSV ecosystem.
var datasourceEcosystem = map[string]string{
	"clojure":        EcosystemMaven,
	"maven":          EcosystemMaven,
	"crate":          EcosystemCrates,
	"go":             EcosystemGo,
	"golang-version": EcosystemGo,
	"hackage":        EcosystemHackage,
	"hex":            EcosystemHex,
	"npm":            EcosystemNpm,
	"nuget":          EcosystemNuGet,
	"packagist":      EcosystemPackagist,
	"pypi":           EcosystemPyPI,
	"rubygems":       EcosystemRubyGems,
}

// EcosystemOf returns the OSV ecosystem of a datasource; ok is false for a
// datasource without one (the CLI checks no advisory for it).
func EcosystemOf(datasource string) (string, bool) {
	e, ok := datasourceEcosystem[datasource]
	return e, ok
}

// Ecosystems returns the sorted, distinct OSV ecosystems of the
// datasources (Spec 4.11.3 step 2: each ecosystem that the package index
// uses). Datasources without an ecosystem are dropped.
func Ecosystems(datasources []string) []string {
	var out []string
	for _, ds := range datasources {
		if e, ok := datasourceEcosystem[ds]; ok && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	slices.Sort(out)
	return out
}

// Datasources returns the sorted datasources of an ecosystem.
func Datasources(ecosystem string) []string {
	var out []string
	for ds, e := range datasourceEcosystem {
		if e == ecosystem {
			out = append(out, ds)
		}
	}
	slices.Sort(out)
	return out
}

// InEcosystem reports whether affected[].package.ecosystem belongs to the
// ecosystem: equal, or an OSV sub-ecosystem "<ECOSYSTEM>:<suffix>" (Spec
// 4.11.6; vulnerabilities.ts isPackageAffected).
func InEcosystem(affected, ecosystem string) bool {
	return affected == ecosystem || strings.HasPrefix(affected, ecosystem+":")
}

var pep503 = regexp.MustCompile(`[-_.]+`)

// NormalizeName is the name form of the match (Spec 4.11.6): lower case;
// for PyPI also each run of "-", "_" and "." becomes one "-" (PEP 503,
// regexp_replace(lower(name), '[-_.]+', '-', 'g')).
func NormalizeName(ecosystem, name string) string {
	n := strings.ToLower(name)
	if ecosystem == EcosystemPyPI {
		n = pep503.ReplaceAllString(n, "-")
	}
	return n
}

// GoStdlib is the OSV name of the Go standard library. An index row named
// go (datasource go or golang-version) with dep_type toolchain matches it;
// the store does that mapping (pkgindex.Store.MatchByName, Spec 4.11.6).
const GoStdlib = "stdlib"

// NameKeys returns the keys of the index match for one OSV package name of
// an ecosystem (Spec 4.11.6): one pair for each datasource of the
// ecosystem, with the normalized name. For ecosystem Go, the OSV name go
// gives no key: the CLI never asks for it, because an index row named go
// matches only the name stdlib (and only with dep_type toolchain). The OSV
// name toolchain has no map: it is an ordinary name.
func NameKeys(ecosystem, osvName string) []pkgindex.NameKey {
	if osvName == "" {
		return nil
	}
	n := NormalizeName(ecosystem, osvName)
	if ecosystem == EcosystemGo && n == "go" {
		return nil
	}
	var out []pkgindex.NameKey
	for _, ds := range Datasources(ecosystem) {
		out = append(out, pkgindex.NameKey{Datasource: ds, Name: n})
	}
	return out
}
