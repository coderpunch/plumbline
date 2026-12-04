package github

import (
	"path"
	"slices"
	"strings"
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

// matchesPattern applies the pattern rule of Spec 4.5.3 (prototype:
// internal/hook/hook.go:L140-L150): a pattern with "/" matches the full path
// with path.Match, where "*" does not cross "/"; a pattern without "/"
// matches the base name at any depth. A malformed pattern never matches (the
// loader refuses "**" and checks the user patterns at start).
func matchesPattern(pattern, file string) bool {
	target := file
	if !strings.Contains(pattern, "/") {
		target = path.Base(file)
	}
	ok, err := path.Match(pattern, target)
	return err == nil && ok
}

func matchesAny(patterns []string, file string) bool {
	for _, p := range patterns {
		if matchesPattern(p, file) {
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
