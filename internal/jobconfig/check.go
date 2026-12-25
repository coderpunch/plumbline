package jobconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/credprovider"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// checkDomainID is the trust domain of the check configuration in its fixed
// key redisPrefix. The check has no tenant (Spec 5.16.1).
//
// Design choice: Spec 5.16.2 does not give the value; the check makes no
// connection (Spec 5.16.1), so the prefix only has to be valid.
const checkDomainID = "config-check"

// CheckConfig returns the check configuration of a pool (Spec 5.16.2) in
// the form of the Secret of the check Pod: each secret value is the fixed
// text "redacted" (Spec 5.16.4). plat is the platform configuration of the
// adapter for the repository plumbline/config-check.
func (b *Builder) CheckConfig(pool string, plat platform.JobPlatformConfig) (map[string]any, error) {
	return b.checkConfig(pool, plat, redactedSecret)
}

// CheckSecretConfig returns the key config.json of the Secret of the check
// Pod (Spec 5.16.4): the canonical JSON of CheckConfig.
func (b *Builder) CheckSecretConfig(pool string, plat platform.JobPlatformConfig) ([]byte, error) {
	c, err := b.CheckConfig(pool, plat)
	if err != nil {
		return nil, err
	}
	return Canonical(c)
}

// PoolChecksum returns the pool checksum of Spec 5.16.2: the SHA-256, in
// lower-case hex, of the pool name, one line feed, the canonical JSON of
// the check configuration with each secret value replaced by the name of
// its source, one line feed, and the image reference of the pool with its
// digest. A new secret value thus does not change the checksum; a new
// source does.
func (b *Builder) PoolChecksum(pool string, plat platform.JobPlatformConfig) (string, error) {
	p, err := b.pool(pool)
	if err != nil {
		return "", err
	}
	c, err := b.checkConfig(pool, plat, sourceSecret)
	if err != nil {
		return "", err
	}
	canon, err := Canonical(c)
	if err != nil {
		return "", err
	}
	return Checksum(p.Name, canon, p.Image), nil
}

// Checksum is the hash of Spec 5.16.2 over its three parts.
func Checksum(pool string, canonicalJSON []byte, image string) string {
	h := sha256.New()
	h.Write([]byte(pool))
	h.Write([]byte{'\n'})
	h.Write(canonicalJSON)
	h.Write([]byte{'\n'})
	h.Write([]byte(image))
	return hex.EncodeToString(h.Sum(nil))
}

// checkRemediateLayers returns item 4 of Spec 5.16.2: the release default
// of Spec 4.11.4 (merged under every remediate preset, M5 Q-77), then
// schedulers.remediate.preset, each tenants[].remediate.preset in the order
// of the file (also of a tenant with remediate.enabled: false), and each
// schedulers.remediate.orgs.<org>.preset in byte order of the org name
// (M5 C-7).
func checkRemediateLayers(cfg *config.Config) []map[string]any {
	out := []map[string]any{config.DefaultRemediatePreset(), cfg.Schedulers.Remediate.Preset}
	for _, t := range cfg.Tenants {
		if t.Remediate != nil {
			out = append(out, t.Remediate.Preset)
		}
	}
	orgs := make([]string, 0, len(cfg.Schedulers.Remediate.Orgs))
	for org := range cfg.Schedulers.Remediate.Orgs {
		orgs = append(orgs, org)
	}
	sort.Strings(orgs)
	for _, org := range orgs {
		out = append(out, cfg.Schedulers.Remediate.Orgs[org].Preset)
	}
	return out
}

// checkConfig builds the check configuration with the layers of
// Spec 5.16.2:
//
//  1. the release defaults and pools[].renovateConfig of the pool;
//  2. each tenants[].renovateConfig in the order of the file;
//  3. each repositoryRules[].renovateConfig in the rule order of Spec 5.4.2;
//  4. the remediate overlays, if the remediate scheduler is on for any
//     tenant (checkRemediateLayers);
//  5. the computed keys with the numbers of one active job;
//  6. the fixed keys with repositories ["plumbline/config-check"].
//
// The credentials of each tenant enter as in a job, with sec for the secret
// values. The host-rule files are read with the readFile of New.
//
// Design choices (Spec 5.16.2 does not give them): the secrets objects of
// the tenants merge in the order of the file, and a later privateKey or
// npmrc wins; the check has no preset rules, because it has no preset token
// (Spec 5.16.1); forkProcessing managed gives enabled; Merge Confidence is
// on if the pool switch is on and one tenant has it on.
func (b *Builder) checkConfig(poolName string, plat platform.JobPlatformConfig, sec secretFunc) (map[string]any, error) {
	p, err := b.pool(poolName)
	if err != nil {
		return nil, err
	}
	var user []map[string]any
	for _, t := range b.cfg.Tenants {
		user = append(user, t.RenovateConfig)
	}
	for _, r := range b.rules.All() { // the weakest first
		user = append(user, r.RenovateConfig)
	}
	if b.cfg.RemediateOn() {
		user = append(user, checkRemediateLayers(b.cfg)...)
	}

	static := credprovider.Static{ReadFile: b.readFile}
	secretKeys := map[string]any{}
	var credRules []map[string]any
	anyMC := false
	for i := range b.cfg.Tenants {
		t := &b.cfg.Tenants[i]
		anyMC = anyMC || t.MergeConfidence
		ts, problems := config.ReadTenantSecrets(*t, fmt.Sprintf("tenants[%d]", i), b.readFile)
		if len(problems) > 0 {
			return nil, fmt.Errorf("jobconfig: check configuration: %s", problems[0].String())
		}
		rules, err := static.HostRules(context.Background(), credprovider.Request{Tenant: *t})
		if err != nil {
			return nil, fmt.Errorf("jobconfig: check configuration: %w", err)
		}
		for _, r := range staticHostRules(rules) {
			credRules = append(credRules, credentialRule(r, sec))
		}
		tenantSecretKeys(t, ts.Secrets, ts.PrivateKey.Value(), ts.Npmrc.Value(), sec, secretKeys)
	}
	for _, r := range b.rules.All() {
		if len(r.HostRulesFiles) == 0 {
			continue
		}
		rules, err := static.HostRules(context.Background(), credprovider.Request{RuleFiles: r.HostRulesFiles})
		if err != nil {
			return nil, fmt.Errorf("jobconfig: check configuration: %w", err)
		}
		for _, hr := range staticHostRules(rules) {
			credRules = append(credRules, credentialRule(hr, sec))
		}
	}
	credRules = append(credRules, platformRules(plat.HostRules, sec)...)

	fixed, err := b.fixedKeys(fixedInput{
		pool:            p,
		class:           model.SizeClass(p.Class),
		platform:        plat,
		token:           Redacted,
		repository:      CheckRepository,
		forkProcessing:  ForkProcessing(b.cfg.Sync.ForkProcessing, model.PlatformKind(b.cfg.Platform.Type), "selected"),
		checkedBranches: nil,
		domainID:        checkDomainID,
		secrets:         secretKeys,
	})
	if err != nil {
		return nil, err
	}
	// A check job sets no plumbline_host_rule_value (Spec 6.7).
	merged, _, err := b.assemble(assembly{
		pool:             p,
		userLayers:       user,
		installationJobs: 1,
		mergeConfidence:  b.cfg.EffectiveDepot(*p).MergeConfidence && anyMC,
		sec:              sec,
		fixed:            fixed,
		credentialRules:  credRules,
	})
	return merged, err
}
