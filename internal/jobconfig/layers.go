package jobconfig

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"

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

// DomainPattern is the form of a trust domain ID (Spec 6.3): a tenant ID
// (^[a-z][a-z0-9-]{0,31}$, Spec 9.2), optionally with ".cs" and 12 hex
// digits of a credential set. The API and the purge task check it before a
// domain ID reaches a SCAN MATCH pattern (design choice: M2 Q-11).
var DomainPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}(\.cs[0-9a-f]{12})?$`)

// ValidDomainID reports whether s matches DomainPattern.
func ValidDomainID(s string) bool { return DomainPattern.MatchString(s) }

// KnownDomainIDs returns the known trust domains of the configuration
// (Spec 7.4 POST /plumbline/v1/depot/kv/purge): each tenant ID, and
// DomainID(tenant, files) for each tenant and each repositoryRules entry
// with hostRulesFiles. Design choice: M2 Q-11 (the cross product of the
// tenants and the rules, not only the pairs that a rule can match).
func KnownDomainIDs(cfg *config.Config) map[string]struct{} {
	out := map[string]struct{}{}
	for _, t := range cfg.Tenants {
		out[t.ID] = struct{}{}
		for _, r := range cfg.RepositoryRules {
			if len(r.HostRulesFiles) > 0 {
				out[DomainID(t.ID, r.HostRulesFiles)] = struct{}{}
			}
		}
	}
	return out
}

// NewKVPassword returns a new password of a job ACL user: 32 random bytes as
// 64 lowercase hex digits (Spec 6.3 "Per-job ACL user"). The controller
// writes it only into the RENOVATE_REDIS_URL line of the job Secret and
// gives Valkey its SHA-256 (M2 plan C-5: here, so that the lifecycle does
// not import the depot-kv client).
func NewKVPassword() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("jobconfig: Valkey password: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// HostRuleValue is one computed host-rule value of a job (Spec 6.7): the
// matchHost and the option of the rule and the value that config.json gets.
// The controller sets plumbline_host_rule_value from it after each build
// (Spec 10.4.5; Files.HostRuleValues).
type HostRuleValue struct {
	Host   string // matchHost, for example api.github.com or https://crates.io/api/
	Option string // concurrentRequestLimit or maxRequestsPerSecond
	Value  float64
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
