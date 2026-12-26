package github

import (
	"path"
	"slices"
	"strings"

	"github.com/coderpunch/plumbline/internal/platform"
)

// passingConclusions are the check suite conclusions that pass
// (Spec 4.5.3; prototype:internal/hook/hook.go:L71-L75).
var passingConclusions = map[string]bool{"success": true, "neutral": true, "skipped": true}

// ConfigFileNames is the CLI list of the configuration-file set, list B of
// Spec 4.5.3 (renovate/lib/config/app-strings.ts:L6-L15). It replaces the
// prototype list renovateConfigFiles (Spec 4.5.9).
var ConfigFileNames = []string{
	"renovate.json", "renovate.jsonc", "renovate.json5",
	".github/renovate.json", ".github/renovate.jsonc", ".github/renovate.json5",
	".gitlab/renovate.json", ".gitlab/renovate.jsonc", ".gitlab/renovate.json5",
	".renovaterc", ".renovaterc.json", ".renovaterc.jsonc", ".renovaterc.json5",
	"package.json",
}

// PackageFilePatterns are the built-in patterns of the package-file set,
// list C of Spec 4.5.3 (initial, ADR-028), in the order of its table.
var PackageFilePatterns = []string{
	// npm, Bun, Deno
	"package.json", "package-lock.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "yarn.lock", ".yarnrc.yml",
	"bun.lock", "bun.lockb", "deno.json", "deno.jsonc", "deno.lock", ".nvmrc",
	// Go
	"go.mod", "go.sum",
	// Python
	"requirements*.txt", "*requirements.txt", "requirements*.pip", "pyproject.toml", "poetry.lock", "uv.lock",
	"Pipfile", "Pipfile.lock", "setup.py", "setup.cfg",
	// Rust
	"Cargo.toml", "Cargo.lock",
	// Ruby
	"Gemfile", "Gemfile.lock", "*.gemspec",
	// PHP
	"composer.json", "composer.lock",
	// Java, Kotlin
	"pom.xml", "*.gradle", "*.gradle.kts", "gradle.properties", "*.versions.toml", "gradle-wrapper.properties",
	"maven-wrapper.properties",
	// .NET
	"*.csproj", "*.fsproj", "*.vbproj", "*.props", "*.targets", "global.json", "dotnet-tools.json",
	// Containers
	"Dockerfile", "Dockerfile.*", "*.Dockerfile", "Containerfile", "docker-compose*.yml", "docker-compose*.yaml",
	"compose*.yml", "compose*.yaml",
	// Kubernetes and Helm
	"Chart.yaml", "Chart.lock", "values.yaml", "requirements.yaml", "helmfile.yaml", "kustomization.yaml",
	"kustomization.yml",
	// Terraform
	"*.tf", "*.tofu", ".terraform-version", ".terraform.lock.hcl", "terragrunt.hcl",
	// CI
	".github/workflows/*.yml", ".github/workflows/*.yaml", "action.yml", "action.yaml", ".gitlab-ci.yml",
	".gitlab-ci.yaml", ".circleci/config.yml",
	// Tool versions
	".tool-versions", "mise.toml", ".mise.toml", ".pre-commit-config.yaml", "galaxy.yml", ".devcontainer.json",
	".devcontainer/devcontainer.json",
}

// fileMatcher is the package-file set of one push, list C of Spec 4.5.3. The
// exact names are in sets, so the time for one name does not grow with the
// number of the package files of a repository. A push has up to 100,000
// names, and a repository has up to 10,000 package files. The entry
// platform.AnyPath of the last report stands for each path (ADR-040).
//
// The pattern rule (prototype:internal/hook/hook.go:L140-L150): a pattern
// with "/" matches the full path with path.Match, where "*" does not cross
// "/"; a pattern without "/" matches the base name at any depth. A malformed
// pattern never matches (the loader refuses "**" and checks the user patterns
// at start).
type fileMatcher struct {
	any   bool            // each name is in the set
	paths map[string]bool // full paths
	bases map[string]bool // base names
	globs []glob
}

// glob is a pattern with a special character. Each name that matches it
// starts with prefix and ends with suffix: this check is much faster than
// path.Match, and most names of a push fail it.
type glob struct {
	pattern, prefix, suffix string
	full                    bool // the pattern has "/"
}

// newFileMatcher returns the set of the full paths and of the patterns.
func newFileMatcher(paths []string, patterns ...[]string) *fileMatcher {
	m := &fileMatcher{paths: make(map[string]bool, len(paths)), bases: map[string]bool{}}
	for _, p := range paths {
		m.paths[p] = true
	}
	m.any = m.paths[platform.AnyPath]
	for _, p := range slices.Concat(patterns...) {
		full := strings.Contains(p, "/")
		first := strings.IndexAny(p, `*?[\`)
		switch {
		case first >= 0:
			g := glob{pattern: p, prefix: p[:first], full: full}
			if !strings.ContainsAny(p, `?[\`) {
				g.suffix = p[strings.LastIndex(p, "*")+1:]
			}
			m.globs = append(m.globs, g)
		case full:
			m.paths[p] = true
		default:
			m.bases[p] = true
		}
	}
	return m
}

func (m *fileMatcher) match(file string) bool {
	base := path.Base(file)
	if m.any || m.paths[file] || m.bases[base] {
		return true
	}
	for _, g := range m.globs {
		target := base
		if g.full {
			target = file
		}
		if !strings.HasPrefix(target, g.prefix) || !strings.HasSuffix(target, g.suffix) {
			continue
		}
		if ok, err := path.Match(g.pattern, target); err == nil && ok {
			return true
		}
	}
	return false
}

func hasAnyPrefix(branch string, prefixes []string) bool {
	for _, p := range prefixes {
		if p != "" && branch != "" && strings.HasPrefix(branch, p) {
			return true
		}
	}
	return false
}

// maxPushCommits is the GitHub cap of the commits of one push payload. At
// the cap the payload can be cut, so the file filter fails open
// (Spec 4.5.4 row 19; prototype:internal/hook/hook.go:L170-L191).
const maxPushCommits = 2048

// unionNonEmpty gives the non-empty values of the lists, without duplicates.
func unionNonEmpty(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		for _, v := range l {
			if v != "" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}
