package config

import (
	"fmt"
	"sort"
)

// RenovateConfig is the Spec 9.2 type `object`: Renovate configuration
// data of one layer (Spec 9.5). The values are JSON-like: map[string]any,
// []any, string, int64, float64, bool and nil.
type RenovateConfig map[string]any

// Layer names one Renovate configuration layer of the YAML file (Spec 9.5).
type Layer string

// The layers of the YAML file (Spec 9.5, "Layers", orders 2 to 5).
const (
	LayerPool      Layer = "pool"
	LayerTenant    Layer = "tenant"
	LayerRule      Layer = "rule"
	LayerRemediate Layer = "remediate"
)

// StructureChecker is check 1 of Spec 9.5: it checks one layer against
// renovate-global-schema.json of the CLI version of the release (ADR-018)
// and returns one message for each problem. The loader calls it for each
// layer; Options.RenovateSchema provides it.
type StructureChecker func(layer Layer, path string, cfg RenovateConfig) []string

// FixedKeys are the keys of config.json that the controller writes. No
// layer can set them (Spec 5.4.1). toolSettings.nodeMaxMemory is the one
// nested fixed key.
var FixedKeys = []string{
	"platform", "endpoint", "token", "username", "gitAuthor", "repositories",
	"autodiscover", "forkProcessing", "checkedBranches", "baseDir", "cacheDir",
	"binarySource", "internalHostAccess", "exitCodeForErrors", "reportType",
	"reportPath", "repositoryCache", "repositoryCacheType", "redisPrefix",
	"cachePrivatePackages", "cacheHardTtlMinutes", "prFooter", "dryRun",
	"mergeConfidenceEndpoint",
}

// refusedEverywhere are the options that no layer may hold (Spec 9.5,
// Spec 5.4.1). The credential options come only from the tenant files.
var refusedEverywhere = map[string]string{
	"redisUrl":             "it breaks the one-repository model or the trust split (Spec 5.4.1)",
	"autodiscoverFilter":   "it breaks the one-repository model or the trust split (Spec 5.4.1)",
	"containerbaseDir":     "it breaks the one-repository model or the trust split (Spec 5.4.1)",
	"writeDiscoveredRepos": "it breaks the one-repository model or the trust split (Spec 5.4.1)",
	"dockerSidecarImage":   "the VM has no Docker daemon (Spec 5.4.5)",
	"secrets":              "use tenants[].renovateSecretsFile; the ConfigMap is not secret",
	"privateKey":           "use tenants[].privateKeyFile; the ConfigMap is not secret",
	"privateKeyOld":        "use the tenant files; the ConfigMap is not secret",
	"npmToken":             "use the tenant files; the ConfigMap is not secret",
	"npmrc":                "use tenants[].npmrcFile; the ConfigMap is not secret",
	// Design choice (Spec 11.3.2 rule 3: no secret in a ConfigMap, the YAML
	// file or Helm values): the PGP commit signing key of the CLI and its
	// passphrase are secrets too. No tenant file holds them in version 1,
	// so commit signing is not available.
	"gitPrivateKey":           "it is a secret and the ConfigMap is not secret; version 1 has no tenant file for it (Spec 11.3.2)",
	"gitPrivateKeyPassphrase": "it is a secret and the ConfigMap is not secret; version 1 has no tenant file for it (Spec 11.3.2)",
	// Design choice (CT-07 review of the CLI 45.3.2, global-options.txt):
	// with inheritConfigTrusted the host rules of the inherited
	// configuration repository, which is repository content, can grant
	// internal hosts (allowInternal) against the fixed key
	// internalHostAccess: block; only the administrator host rules of
	// Spec 5.4.4 grant them.
	"inheritConfigTrusted": "the inherited configuration repository could then grant internal hosts against internalHostAccess: block (Spec 5.4.1, Spec 5.4.4, ADR-010)",
	// Design choice (CT-07 review of the CLI 45.3.2, global-options.txt):
	// the CLI resolves the presets of globalExtends as administrator
	// (global) configuration and merges config.json over them
	// (dist/workers/global/config/parse/index.js), so the content of the
	// preset repository, which repository write users can change, could set
	// the exec options that config.json does not set and internal-host
	// grants (allowInternal). That bypasses the pool-only rule and the
	// exec-pool classification. It is not an exec option of the pool layer
	// either: in a pool the preset content would still bypass the YAML
	// review and could grant internal hosts against internalHostAccess:
	// block (Spec 5.4.1, Spec 5.4.5, Spec 9.5, Spec 11.2.1, TM-23).
	"globalExtends": "its presets become global (administrator) configuration, so the preset repository could set exec options and internal-host grants that bypass the pool-only rule and the exec-pool classification (Spec 5.4.1, Spec 5.4.5, Spec 9.5, Spec 11.2.1, TM-23)",
}

// ExecOptions are the options that let job code run: pool layer only
// (Spec 9.5, Spec 5.4.5, ADR-016).
//
// Design choice (CT-07 review of the CLI 45.3.2, global-options.txt):
// processEnv is an exec option as customEnvVariables is. The CLI copies it
// into its own process.env when it reads config.json
// (renovate/lib/workers/global/config/parse/file.ts), and PATH and HOME of
// that environment reach every child process (renovate/lib/util/exec/env.ts
// basicEnvVars): a PATH or HOME in the clone runs repository content.
var ExecOptions = []string{
	"allowedCommands", "allowShellExecutorForPostUpgradeCommands", "allowScripts",
	"allowPlugins", "allowedUnsafeExecutions", "exposeAllEnv", "allowedEnv",
	"customEnvVariables", "detectHostRulesFromEnv", "allowCustomCrateGitRegistries",
	"allowCustomJuliaRegistries", "processEnv",
}

// TLSOffEnvNames are the environment names that turn TLS verification off
// (Spec 11.8.3, EE-235). Plumbline has no such switch: a layer that sets one
// in customEnvVariables or env stops the start.
var TLSOffEnvNames = []string{"NODE_TLS_REJECT_UNAUTHORIZED", "GIT_SSL_NO_VERIFY"}

// envObjectOptions are the options whose object keys are environment names
// of the CLI or of its child processes (Spec 11.8.3: "customEnvVariables or
// another configuration layer"). processEnv sets the environment of the CLI
// process itself, so NODE_TLS_REJECT_UNAUTHORIZED there turns TLS off for
// the CLI.
var envObjectOptions = []string{"customEnvVariables", "env", "processEnv"}

// IsExecConfig reports an exec pool: allowedCommands or
// allowedUnsafeExecutions not empty, or allowScripts or allowPlugins true
// (Spec 9.5).
//
// Design choice: the same four conditions also apply to the keys of a
// `force` object, because the CLI applies `force` over all other settings
// (see CheckLayerPolicy). A pool with force.allowScripts is thus an exec
// pool for CHK-10, the exec-pool queues and the depot-kv access (TM-23).
func IsExecConfig(rc RenovateConfig) bool {
	if hasExecOption(rc) {
		return true
	}
	force, ok := rc["force"].(map[string]any)
	return ok && hasExecOption(force)
}

func hasExecOption(obj map[string]any) bool {
	for _, k := range []string{"allowedCommands", "allowedUnsafeExecutions"} {
		if l, ok := obj[k].([]any); ok && len(l) > 0 {
			return true
		}
	}
	for _, k := range []string{"allowScripts", "allowPlugins"} {
		if b, ok := obj[k].(bool); ok && b {
			return true
		}
	}
	return false
}

// IsExecPool reports whether the pool is an exec pool (Spec 9.5).
func (p Pool) IsExecPool() bool { return IsExecConfig(p.RenovateConfig) }

// CheckLayerPolicy is check 2 of Spec 9.5: the table "Options that a layer
// must not hold". It returns one message for each refused option; path is
// the key path of the layer.
//
// Design choice: the policy also applies to the keys of a `force` object,
// because the CLI applies `force` over all other settings
// (renovate/lib/config/options/index.ts:L671-L679).
func CheckLayerPolicy(layer Layer, path string, rc RenovateConfig) []Problem {
	var out []Problem
	add := func(p, format string, args ...any) {
		out = append(out, Problem{Path: p, Message: fmt.Sprintf(format, args...)})
	}
	check := func(base string, obj map[string]any) {
		for _, k := range sortedKeys(obj) {
			kp := joinPath(base, k)
			switch {
			case k == "dryRun":
				add(kp, "dryRun is a fixed key of config.json; no layer can set it; use pools[].dryRun (Spec 5.4.1, Spec 9.2)")
			case contains(FixedKeys, k):
				add(kp, "%s is a fixed key of config.json; no layer can set it (Spec 5.4.1)", k)
			case refusedEverywhere[k] != "":
				add(kp, "%s is refused in every layer: %s", k, refusedEverywhere[k])
			case contains(ExecOptions, k) && layer != LayerPool:
				add(kp, "%s is an exec option; only the pool layer can hold it (Spec 9.5, ADR-016)", k)
			case k == "toolSettings":
				if ts, ok := obj[k].(map[string]any); ok {
					if _, fixed := ts["nodeMaxMemory"]; fixed {
						add(kp+".nodeMaxMemory", "toolSettings.nodeMaxMemory is a fixed key; the size class sets it (Spec 5.4.1)")
					}
				}
			case k == "hostRules":
				out = append(out, checkLayerHostRules(kp, obj[k])...)
			}
			if contains(envObjectOptions, k) {
				if env, ok := obj[k].(map[string]any); ok {
					for _, name := range TLSOffEnvNames {
						if _, set := env[name]; set {
							add(kp+"."+name, "%s turns TLS verification off; Plumbline has no such switch, add a CA bundle instead (Spec 11.8.3, EE-235)", name)
						}
					}
				}
			}
		}
		if layer == LayerPool {
			if _, ok := obj["allowShellExecutorForPostUpgradeCommands"]; ok {
				if l, ok := obj["allowedCommands"].([]any); !ok || len(l) == 0 {
					add(joinPath(base, "allowShellExecutorForPostUpgradeCommands"), "needs allowedCommands (Spec 5.4.5)")
				}
			}
		}
	}
	check(path, rc)
	if force, ok := rc["force"].(map[string]any); ok {
		check(joinPath(path, "force"), force)
	}
	return out
}

// checkLayerHostRules: a host rule of a layer must not hold token, password
// or username; credentials come from the files of Spec 9.3 (Spec 9.5).
//
// Design choice (Spec 11.3.2 rule 3; Spec 5.11.1 and CHK-21 take
// httpsPrivateKey only from the tenant files): httpsPrivateKey is a
// credential of a host rule too and is refused in a layer.
func checkLayerHostRules(path string, v any) []Problem {
	list, ok := v.([]any)
	if !ok {
		return []Problem{{Path: path, Message: "must be a list of host rules"}}
	}
	var out []Problem
	for i, item := range list {
		ip := fmt.Sprintf("%s[%d]", path, i)
		obj, ok := item.(map[string]any)
		if !ok {
			out = append(out, Problem{Path: ip, Message: "must be a host rule object"})
			continue
		}
		for _, k := range []string{"token", "password", "username", "httpsPrivateKey"} {
			if _, has := obj[k]; has {
				out = append(out, Problem{Path: ip + "." + k, Message: k + " is refused in a host rule of a layer; credentials come from the tenant files (Spec 9.5)"})
			}
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// renovateLayer is one layer of the file with its key path.
type renovateLayer struct {
	layer Layer
	path  string
	cfg   RenovateConfig
}

// renovateLayers lists each renovateConfig and each preset of the file
// (CHK-09).
func (c *Config) renovateLayers() []renovateLayer {
	var out []renovateLayer
	for i, p := range c.Pools {
		out = append(out, renovateLayer{LayerPool, fmt.Sprintf("pools[%d].renovateConfig", i), p.RenovateConfig})
	}
	for i, t := range c.Tenants {
		out = append(out, renovateLayer{LayerTenant, fmt.Sprintf("tenants[%d].renovateConfig", i), t.RenovateConfig})
		if t.Remediate != nil {
			out = append(out, renovateLayer{LayerRemediate, fmt.Sprintf("tenants[%d].remediate.preset", i), t.Remediate.Preset})
		}
	}
	for i, r := range c.RepositoryRules {
		out = append(out, renovateLayer{LayerRule, fmt.Sprintf("repositoryRules[%d].renovateConfig", i), r.RenovateConfig})
	}
	out = append(out, renovateLayer{LayerRemediate, "schedulers.remediate.preset", c.Schedulers.Remediate.Preset})
	for _, org := range sortedKeys(c.Schedulers.Remediate.Orgs) {
		out = append(out, renovateLayer{LayerRemediate, "schedulers.remediate.orgs." + org + ".preset", c.Schedulers.Remediate.Orgs[org].Preset})
	}
	return out
}
