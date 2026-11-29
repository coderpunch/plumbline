package jobconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/model"
)

// releaseDefaults is layer 1 of Spec 5.4.2: the release defaults of
// Plumbline (Spec 9.5). Only the pool layer can change these keys
// (Spec 5.4.1, Spec 5.4.5).
func releaseDefaults() map[string]any {
	return map[string]any{
		"allowScripts":            false,
		"allowedCommands":         []any{},
		"allowedUnsafeExecutions": []any{},
	}
}

// compiledRule is one entry of repositoryRules with its compiled match list.
type compiledRule struct {
	index int
	exact bool
	rule  config.RepositoryRule
	list  *rules.List
}

// weaker reports whether a loses against b (Spec 5.4.2 layer 4, ADR-016):
// exact rules win over glob rules; within the same kind, higher precedence
// wins, then the later rule in the file.
func (a compiledRule) weaker(b compiledRule) bool {
	if a.exact != b.exact {
		return !a.exact
	}
	if a.rule.Precedence != b.rule.Precedence {
		return a.rule.Precedence < b.rule.Precedence
	}
	return a.index < b.index
}

func compileRules(rs []config.RepositoryRule) ([]compiledRule, error) {
	out := make([]compiledRule, 0, len(rs))
	for i, r := range rs {
		l, err := rules.Compile(r.Match)
		if err != nil {
			return nil, fmt.Errorf("repositoryRules[%d].match: %w", i, err)
		}
		out = append(out, compiledRule{index: i, exact: r.IsExact(), rule: r, list: l})
	}
	// The weakest rule first: the controller applies it first, so the
	// strongest rule merges last and wins (Spec 5.4.2).
	sort.SliceStable(out, func(i, j int) bool { return out[i].weaker(out[j]) })
	return out, nil
}

// matching returns the rules that match the repository, the weakest first.
func matching(rs []compiledRule, repo string) []compiledRule {
	var out []compiledRule
	for _, r := range rs {
		if r.list.Match(repo) {
			out = append(out, r)
		}
	}
	return out
}

// credentialSetFiles returns the hostRulesFiles of the strongest matching
// rule that has the key, or nil (Spec 6.3, Spec 9.2 repositoryRules).
//
// Design choice: the files of that one rule add to the tenant file; they do
// not replace it (Spec 9.2: "More host-rule files with credentials").
func credentialSetFiles(matched []compiledRule) []config.Path {
	for i := len(matched) - 1; i >= 0; i-- {
		if len(matched[i].rule.HostRulesFiles) > 0 {
			return matched[i].rule.HostRulesFiles
		}
	}
	return nil
}

// DomainID returns the trust domain of a repository (Spec 6.3): the tenant
// ID, or "<tenantId>.<credentialSetId>" when a repository rule gives other
// host-rule files. credentialSetId is "cs" and the first 12 hex digits of
// the SHA-256 of the sorted, comma-joined file paths.
func DomainID(tenantID string, ruleFiles []config.Path) string {
	if len(ruleFiles) == 0 {
		return tenantID
	}
	paths := make([]string, len(ruleFiles))
	for i, p := range ruleFiles {
		paths[i] = string(p)
	}
	sort.Strings(paths)
	sum := sha256.Sum256([]byte(strings.Join(paths, ",")))
	return tenantID + ".cs" + hex.EncodeToString(sum[:])[:12]
}

// remediateLayers returns layer 5 for a job of the organization org
// (Spec 4.11.2, Spec 9.5): schedulers.remediate.preset, then
// tenants[].remediate.preset, then schedulers.remediate.orgs.<org>.preset.
// The organization values win over the tenant and the global values.
//
// Design choice: the three presets merge with the rules of Spec 5.4.2, so a
// tenant can add keys to the global preset (Spec 4.11.4).
func remediateLayers(cfg *config.Config, t *config.Tenant, org string) []map[string]any {
	out := []map[string]any{cfg.Schedulers.Remediate.Preset}
	if t != nil && t.Remediate != nil {
		out = append(out, t.Remediate.Preset)
	}
	for name, o := range cfg.Schedulers.Remediate.Orgs {
		if strings.EqualFold(name, org) {
			out = append(out, o.Preset)
		}
	}
	return out
}

// ForkProcessing returns the effective forkProcessing of an installation
// (Spec 4.3.3): enabled when sync.forkProcessing is not set; managed gives
// enabled for an installation with repositorySelection "selected" and
// disabled for "all" and on GitLab and Bitbucket DC.
func ForkProcessing(setting string, kind model.PlatformKind, repositorySelection string) string {
	switch setting {
	case "", "enabled":
		return "enabled"
	case "managed":
		if kind == model.PlatformGitHub && repositorySelection == "selected" {
			return "enabled"
		}
		return "disabled"
	default:
		return setting
	}
}

// splitRepo splits "<org>/<repo>".
func splitRepo(full string) (org, name string, err error) {
	org, name, ok := strings.Cut(full, "/")
	if !ok || org == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("repository %q is not of the form <org>/<repo>", full)
	}
	return org, name, nil
}

// PresetRepositories returns the names of tenants[].presetRepositories that
// the preset token of a job of repo covers (Spec 5.5.8): only the names of
// the organization of repo, without repo itself. The controller mints the
// preset token for this list and mints none for an empty list.
func PresetRepositories(t config.Tenant, repo string) []string {
	org, _, err := splitRepo(repo)
	if err != nil {
		return nil
	}
	var out []string
	for _, p := range t.PresetRepositories {
		po, _, err := splitRepo(p)
		if err != nil || !strings.EqualFold(po, org) || strings.EqualFold(p, repo) {
			continue
		}
		out = append(out, p)
	}
	return out
}
