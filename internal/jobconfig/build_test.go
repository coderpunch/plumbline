package jobconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/credprovider"
	"github.com/coderpunch/plumbline/internal/model"
)

const (
	jobToken    = "ghs_jobtoken0123456789abcdef"
	jobAPIToken = "jobapitoken-0123456789abcdef"
	presetToken = "ghs_presettoken0123456789abc"
	kvPassword  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

// testJob returns a job of coderpunch/h3xinfra-apps in the pool default with
// the credentials of the tenant files of b.
func testJob(t *testing.T, b *Builder, files memFS) Job {
	t.Helper()
	ten, err := b.tenant("coderpunch")
	if err != nil {
		t.Fatal(err)
	}
	repo := "coderpunch/h3xinfra-apps"
	rules, err := credprovider.Static{ReadFile: files.read}.HostRules(context.Background(),
		credprovider.Request{Tenant: *ten, RuleFiles: b.CredentialSetFiles(repo), Repository: repo})
	if err != nil {
		t.Fatal(err)
	}
	ts, problems := config.ReadTenantSecrets(*ten, "tenants[0]", files.read)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	return Job{
		ID: testJobID, Tenant: "coderpunch", Pool: "default", SizeClass: model.SizeM,
		Repository: repo, Reason: model.ReasonMainCommit, RepositorySelection: "selected",
		InstallationJobs: 1, Platform: githubPlatform(),
		JobToken: jobToken, JobAPIToken: jobAPIToken, CA: []byte("-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n"),
		Credentials: TenantCredentials(ts, rules),
	}
}

func build(t *testing.T, b *Builder, j Job) (*Files, map[string]any) {
	t.Helper()
	f, err := b.Build(j)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(f.ConfigJSON, &cfg); err != nil {
		t.Fatalf("config.json is not JSON: %v", err)
	}
	return f, cfg
}

// TestConfigJSONExample builds the example of Spec 5.4.3: a job of
// coderpunch/h3xinfra-apps in the pool default, Merge Confidence off.
func TestConfigJSONExample(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)
	_, got := build(t, b, testJob(t, b, files))
	var want map[string]any
	example := `{
  "platform": "github",
  "endpoint": "https://api.github.com/",
  "token": "` + jobToken + `",
  "username": "coderpunch-plumbline[bot]",
  "gitAuthor": "coderpunch-plumbline[bot] <BOT_USER_ID+coderpunch-plumbline[bot]@users.noreply.github.com>",
  "repositories": ["coderpunch/h3xinfra-apps"],
  "autodiscover": false,
  "forkProcessing": "enabled",
  "checkedBranches": [],
  "baseDir": "/tmp/renovate",
  "cacheDir": "/tmp/renovate/cache",
  "binarySource": "install",
  "internalHostAccess": "block",
  "exitCodeForErrors": true,
  "reportType": "file",
  "reportPath": "/tmp/plumbline/report.json",
  "repositoryCache": "enabled",
  "repositoryCacheType": "local",
  "redisPrefix": "plb:coderpunch:",
  "cachePrivatePackages": true,
  "cacheHardTtlMinutes": 10080,
  "toolSettings": { "nodeMaxMemory": 2048 },
  "prFooter": "This pull request comes from Plumbline, an orchestrator for Renovate.",
  "allowScripts": false,
  "allowedCommands": [],
  "allowedUnsafeExecutions": [],
  "hostRules": [
    { "matchHost": "ghcr.io", "username": "coderpunch-owner", "password": "` + ghcrToken + `" },
    { "matchHost": "depot-http.plumbline.svc" },
    { "matchHost": "plumbline-api.plumbline.svc" },
    { "matchHost": "api.github.com", "concurrentRequestLimit": 16 },
    { "matchHost": "rubygems.org", "maxRequestsPerSecond": 1 },
    { "matchHost": "https://crates.io/api/", "maxRequestsPerSecond": 1 }
  ]
}`
	if err := json.Unmarshal([]byte(example), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", "  ")
		t.Errorf("config.json =\n%s\nwant the example of Spec 5.4.3", g)
	}
}

// mergeYAML has a value of each layer of Spec 5.4.2 for the merge order test.
const mergeYAML = `schemaVersion: 1
platform:
  type: github
  endpoint: https://api.github.com/
github:
  appId: 123456
# Spec 4.11.3 prerequisites of the remediate scheduler (CHK-23, M5 Q-68).
api:
  enableReporting: true
  betaPackagesEnabled: true
schedulers:
  remediate:
    enabled: true
    cron: "0 3 * * *"
    preset:
      labels: [remediate-global]
    orgs:
      coderpunch:
        preset:
          labels: [remediate-org]
          packageRules: [{description: remediate}]
tenants:
  - id: coderpunch
    orgs: [coderpunch]
    hostRulesFile: ` + hostRulesFn + `
    renovateConfig:
      prHourlyLimit: 2
      prConcurrentLimit: 2
      labels: [tenant]
      packageRules: [{description: tenant}]
      hostRules: [{matchHost: npm.pkg.github.com, timeout: 1000}]
pools:
  - name: default
    class: m
    image: ` + testImage + `
    packageIndex: true
    renovateConfig:
      prHourlyLimit: 1
      prConcurrentLimit: 1
      onboarding: true
      toolSettings: {jvmMaxMemory: 512}
      packageRules: [{description: pool}]
repositoryRules:
  - match: ["coderpunch/*"]
    precedence: 10
    renovateConfig: {prHourlyLimit: 3, prConcurrentLimit: 3, packageRules: [{description: glob-10}]}
  - match: ["coderpunch/h3xinfra-apps"]
    renovateConfig: {prHourlyLimit: 4, packageRules: [{description: exact}]}
  - match: ["coderpunch/h3xinfra-*"]
    renovateConfig: {prConcurrentLimit: 5, branchConcurrentLimit: 6, packageRules: [{description: glob-0-first}]}
  - match: ["/^coderpunch/h3xinfra/"]
    renovateConfig: {branchConcurrentLimit: 7, packageRules: [{description: glob-0-later}]}
  - match: ["other/*"]
    renovateConfig: {prHourlyLimit: 99}
limits:
  clusterMaxJobs: 6
`

func descriptions(cfg map[string]any) []string {
	var out []string
	for _, r := range cfg["packageRules"].([]any) {
		out = append(out, r.(map[string]any)["description"].(string))
	}
	return out
}

// TestMergeOrder checks the layers 1 to 7 of Spec 5.4.2: a higher layer
// wins; exact rules win over glob rules; within the same kind, higher
// precedence wins, then the later rule in the file; packageRules and
// hostRules append in layer order; the remediate overlay is layer 5.
func TestMergeOrder(t *testing.T) {
	files := baseFiles()
	b := load(t, mergeYAML, files)

	_, cfg := build(t, b, testJob(t, b, files))
	checks := map[string]any{
		"prHourlyLimit":         4.0, // exact rule over the glob rule of precedence 10
		"prConcurrentLimit":     3.0, // precedence 10 over the later glob rule of precedence 0
		"branchConcurrentLimit": 7.0, // the later glob rule of the same precedence
		"onboarding":            true,
		"allowScripts":          false, // layer 1
	}
	for k, want := range checks {
		if cfg[k] != want {
			t.Errorf("%s = %v, want %v", k, cfg[k], want)
		}
	}
	if !reflect.DeepEqual(cfg["labels"], []any{"tenant"}) {
		t.Errorf("labels = %v, want [tenant] (no remediate overlay for this reason)", cfg["labels"])
	}
	wantRules := []string{"pool", "tenant", "glob-0-first", "glob-0-later", "glob-10", "exact"}
	if got := descriptions(cfg); !reflect.DeepEqual(got, wantRules) {
		t.Errorf("packageRules = %v, want %v", got, wantRules)
	}
	ts := cfg["toolSettings"].(map[string]any)
	if ts["jvmMaxMemory"] != 512.0 || ts["nodeMaxMemory"] != 2048.0 {
		t.Errorf("toolSettings = %v: the pool key stays and nodeMaxMemory is fixed", ts)
	}
	hr := cfg["hostRules"].([]any)
	if hr[0].(map[string]any)["matchHost"] != "npm.pkg.github.com" || hr[1].(map[string]any)["matchHost"] != "ghcr.io" {
		t.Errorf("hostRules = %v: the layer rules come first, the fixed host rules last", hr)
	}

	j := testJob(t, b, files)
	j.Reason = model.ReasonRemediate
	_, cfg = build(t, b, j)
	if !reflect.DeepEqual(cfg["labels"], []any{"remediate-org"}) {
		t.Errorf("remediate labels = %v, want the organization preset", cfg["labels"])
	}
	wantRules = append(wantRules, "remediate")
	if got := descriptions(cfg); !reflect.DeepEqual(got, wantRules) {
		t.Errorf("remediate packageRules = %v, want %v", got, wantRules)
	}

	j = testJob(t, b, files)
	j.Repository = "coderpunch/other"
	_, cfg = build(t, b, j)
	if cfg["prHourlyLimit"] != 3.0 || cfg["branchConcurrentLimit"] != nil {
		t.Errorf("coderpunch/other: prHourlyLimit = %v, branchConcurrentLimit = %v", cfg["prHourlyLimit"], cfg["branchConcurrentLimit"])
	}
}

// TestFixedKeysWin: no layer can set a fixed key of Spec 5.4.1. New refuses
// such a layer (the policy of Spec 9.5), and the merge puts layer 7 over a
// layer that a caller changed after New.
func TestFixedKeysWin(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)

	for _, k := range config.FixedKeys {
		cfg := *b.cfg
		cfg.Pools = []config.Pool{b.cfg.Pools[0]}
		cfg.Pools[0].RenovateConfig = config.RenovateConfig{k: "x"}
		if _, err := New(&cfg, files.read); err == nil || !strings.Contains(err.Error(), k) {
			t.Errorf("New with the fixed key %s in a pool layer: err = %v", k, err)
		}
	}

	b.cfg.Tenants[0].RenovateConfig = config.RenovateConfig{
		"platform": "gitlab", "endpoint": "https://evil.example/", "token": "layer-token",
		"repositories": []any{"x/y"}, "autodiscover": true, "binarySource": "docker",
		"internalHostAccess": "allow", "reportPath": "/elsewhere", "redisPrefix": "plb:other:",
		"toolSettings": map[string]any{"nodeMaxMemory": int64(99999)}, "baseDir": "/",
	}
	_, cfg := build(t, b, testJob(t, b, files))
	want := map[string]any{
		"platform": "github", "endpoint": "https://api.github.com/", "token": jobToken,
		"repositories": []any{"coderpunch/h3xinfra-apps"}, "autodiscover": false, "binarySource": "install",
		"internalHostAccess": "block", "reportPath": ReportPath, "redisPrefix": "plb:coderpunch:",
		"toolSettings": map[string]any{"nodeMaxMemory": 2048.0}, "baseDir": BaseDir,
	}
	for k, v := range want {
		if !reflect.DeepEqual(cfg[k], v) {
			t.Errorf("%s = %v, want the fixed value %v", k, cfg[k], v)
		}
	}
}

// TestFixedKeysOfThePool checks the fixed keys that come from the pool and
// the tenant (Spec 5.4.1): binarySource of a full image, dryRun, the size
// class, Merge Confidence and forkProcessing.
func TestFixedKeysOfThePool(t *testing.T) {
	yaml := strings.Replace(baseYAML, "    class: m\n", "    class: l\n    dryRun: full\n    depot: {mergeConfidence: true}\n", 1)
	yaml = strings.Replace(yaml, "    hostRulesFile:", "    mergeConfidence: true\n    hostRulesFile:", 1)
	yaml += "depot:\n  mergeConfidence:\n    enabled: true\nsync:\n  forkProcessing: managed\n"
	files := baseFiles()
	b := load(t, yaml, files)
	j := testJob(t, b, files)
	j.SizeClass = model.SizeL
	_, cfg := build(t, b, j)
	if cfg["dryRun"] != "full" {
		t.Errorf("dryRun = %v, want full", cfg["dryRun"])
	}
	if cfg["toolSettings"].(map[string]any)["nodeMaxMemory"] != 4096.0 {
		t.Errorf("toolSettings = %v, want nodeMaxMemory 4096 of class l", cfg["toolSettings"])
	}
	if cfg["mergeConfidenceEndpoint"] != "https://depot-http.plumbline.svc:8443/mc/" {
		t.Errorf("mergeConfidenceEndpoint = %v", cfg["mergeConfidenceEndpoint"])
	}
	hr := cfg["hostRules"].([]any)
	last := hr[len(hr)-1].(map[string]any)
	wantMC := map[string]any{"hostType": "merge-confidence", "matchHost": "https://depot-http.plumbline.svc:8443/mc/", "token": "plumbline-mc-placeholder"}
	if !reflect.DeepEqual(last, wantMC) {
		t.Errorf("last host rule = %v, want the Merge Confidence rule %v", last, wantMC)
	}
	if cfg["forkProcessing"] != "enabled" {
		t.Errorf("forkProcessing = %v, want enabled for a selected installation", cfg["forkProcessing"])
	}
	j.RepositorySelection = "all"
	if _, cfg = build(t, b, j); cfg["forkProcessing"] != "disabled" {
		t.Errorf("forkProcessing = %v, want disabled for an installation with all repositories", cfg["forkProcessing"])
	}

	b.cfg.Pools[0].ImageVariant = "full"
	if _, cfg = build(t, b, j); cfg["binarySource"] != "global" {
		t.Errorf("binarySource = %v, want global for a full image", cfg["binarySource"])
	}
}

// TestForkProcessing is the table of Spec 4.3.3.
func TestForkProcessing(t *testing.T) {
	tests := []struct {
		setting, selection string
		kind               model.PlatformKind
		want               string
	}{
		{"", "all", model.PlatformGitHub, "enabled"},
		{"enabled", "all", model.PlatformGitHub, "enabled"},
		{"disabled", "selected", model.PlatformGitHub, "disabled"},
		{"managed", "selected", model.PlatformGitHub, "enabled"},
		{"managed", "all", model.PlatformGitHub, "disabled"},
		{"managed", "selected", model.PlatformGitLab, "disabled"},
	}
	for _, tt := range tests {
		if got := ForkProcessing(tt.setting, tt.kind, tt.selection); got != tt.want {
			t.Errorf("ForkProcessing(%q, %s, %q) = %s, want %s", tt.setting, tt.kind, tt.selection, got, tt.want)
		}
	}
}

// envNames returns the names of an env key in order.
func envNames(t *testing.T, env []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(env), "\n"), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("env line %q has no =", line)
		}
		out[k] = v
	}
	return out
}

// TestEnvAllowlist: the env key of I-01 holds only allowlisted names and
// the PLUMBLINE_* settings of the wrapper (Spec 5.2.5, Spec 5.3.3), never a
// scrubbed copy of a server environment (Spec 2.8.3).
func TestEnvAllowlist(t *testing.T) {
	yaml := strings.Replace(baseYAML, "    class: m\n",
		"    class: m\n    env: {RENOVATE_X_IGNORE_RE2: \"true\", RENOVATE_NODE_OPTIONS: \"--max-old-space-size=3000\", RENOVATE_NODE_ARGS: \"--report-on-fatalerror\"}\n"+
			"    outboundProxy: {httpProxy: \"http://proxy:3128\", httpsProxy: \"http://proxy:3128\", noProxy: \"example.org\"}\n", 1)
	yaml = strings.Replace(yaml, "    hostRulesFile:", "    jobEnvFile: /etc/plumbline/secrets/tenants/coderpunch/job.env\n    hostRulesFile:", 1)
	files := baseFiles()
	files["/etc/plumbline/secrets/tenants/coderpunch/job.env"] = "PIP_INDEX_URL=https://user:pipsecret0123@pypi.example/simple\n"
	b := load(t, yaml, files)
	t.Setenv("GITHUB_APP_PRIVATE_KEY", "must-not-leak")
	t.Setenv("PGPASSWORD", "must-not-leak")
	j := testJob(t, b, files)
	j.KV = &KVUser{Name: "plb-job-" + string(testJobID), Password: kvPassword}
	f, _ := build(t, b, j)

	export, setting := regexp.MustCompile(ExportPattern), regexp.MustCompile(SettingPattern)
	env := envNames(t, f.Env)
	for k := range env {
		if !export.MatchString(k) && !setting.MatchString(k) {
			t.Errorf("env name %s is not on the allowlist", k)
		}
	}
	if strings.Contains(string(f.Env), "must-not-leak") {
		t.Error("the env key holds a variable of the controller process")
	}
	want := map[string]string{
		"LOG_LEVEL": "info", "LOG_FORMAT": "json", "LOG_FILE": LogFile, "LOG_FILE_LEVEL": "debug",
		"LOG_CONTEXT": string(testJobID), "RENOVATE_CONFIG_FILE": "/plumbline/job/config.json",
		"RENOVATE_REDIS_URL":       "rediss://plb-job-" + string(testJobID) + ":" + kvPassword + "@depot-kv.plumbline.svc:6379",
		"URL_REPLACE_0_FROM":       "https://github.com/",
		"URL_REPLACE_0_TO":         "https://depot-http.plumbline.svc:8443/m/github.com/",
		"URL_REPLACE_2_FROM":       "https://nodejs.org/",
		"OSV_OFFLINE_DATABASE_URL": "https://depot-http.plumbline.svc:8443/m/github.com/renovatebot/osv-offline/releases/latest/download/osv-offline.zip",
		"HTTP_PROXY":               "http://proxy:3128", "HTTPS_PROXY": "http://proxy:3128",
		"NO_PROXY": "example.org,.svc,.cluster.local", "RENOVATE_X_YARN_PROXY": "1",
		"RENOVATE_X_IGNORE_RE2": "true", "RENOVATE_NODE_OPTIONS": "--max-old-space-size=3000",
		"RENOVATE_NODE_ARGS":         "--report-on-fatalerror",
		"PIP_INDEX_URL":              "https://user:pipsecret0123@pypi.example/simple",
		"PLUMBLINE_JOB_ID":           string(testJobID),
		"PLUMBLINE_REPO_CACHE_FILE":  "/tmp/renovate/cache/renovate/repository/github/coderpunch/h3xinfra-apps.json",
		"PLUMBLINE_REPORT_FILE":      ReportPath,
		"PLUMBLINE_LOG_MAX_BYTES":    "134217728",
		"PLUMBLINE_REPORT_MAX_BYTES": "16777216",
		"PLUMBLINE_CACHE_MAX_BYTES":  "33554432",
		// Spec 6.2 steps 1 and 6, Spec 9.2: depot.state.restoreTimeout (30 s)
		// and depot.state.uploadAttempts (3), initial values.
		"PLUMBLINE_CACHE_RESTORE_TIMEOUT": "30",
		"PLUMBLINE_CACHE_UPLOAD_ATTEMPTS": "3",
		"PLUMBLINE_DISK_WARN_THRESHOLD":   "70",
		"PLUMBLINE_DISK_FILTERS":          "/dev/**",
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("env %s = %q, want %q", k, env[k], v)
		}
	}
	for _, k := range []string{"URL_REPLACE_3_FROM", "SSL_CERT_FILE", "NODE_EXTRA_CA_CERTS", "HOME", "PLUMBLINE_JOB_DIR", "PLUMBLINE_MODE"} {
		if _, ok := env[k]; ok {
			t.Errorf("env has %s", k)
		}
	}
	if !strings.HasPrefix(string(f.Env), "LOG_LEVEL=info\nLOG_FORMAT=json\n") {
		t.Errorf("env starts with %q", string(f.Env)[:40])
	}
}

// TestEnvRefusesNames: a pool, a tenant file or the platform adapter cannot
// set a name outside its list, and a value cannot hold a line break
// (Spec 5.2.5, Spec 9.2). The configuration load refuses such a file; the
// builder refuses a configuration that a caller changed in code.
func TestEnvRefusesNames(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)
	tests := []struct {
		name  string
		setup func(j *Job)
	}{
		{"pool sets LOG_LEVEL", func(*Job) { b.cfg.Pools[0].Env = map[string]string{"LOG_LEVEL": "debug"} }},
		{"pool sets SSL_CERT_FILE", func(*Job) { b.cfg.Pools[0].Env = map[string]string{"SSL_CERT_FILE": "/x"} }},
		{"pool sets a value with a line break", func(*Job) { b.cfg.Pools[0].Env = map[string]string{"RENOVATE_X_A": "1\nLOG_LEVEL=debug"} }},
		{"tenant file sets RENOVATE_REDIS_URL", func(j *Job) {
			j.Credentials.JobEnv = []config.EnvLine{{Name: "RENOVATE_REDIS_URL", Value: config.NewSecret("redis://x")}}
		}},
		{"platform sets PLUMBLINE_JOB_ID", func(j *Job) { j.Platform.Env = map[string]string{"PLUMBLINE_JOB_ID": "x"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b.cfg.Pools[0].Env = nil
			j := testJob(t, b, files)
			tt.setup(&j)
			if _, err := b.Build(j); err == nil {
				t.Error("Build: no error")
			}
		})
	}
}

// TestDepotSwitches: the depot lines of Spec 6.8 follow the switches of the
// pool and of the depot sections (M2; the M1 file turns them off,
// Spec 13.4.3).
func TestDepotSwitches(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		kv      bool
		absent  []string
		present []string
	}{
		{"no Valkey user", "", false, []string{"RENOVATE_REDIS_URL"}, []string{"URL_REPLACE_0_FROM", "PLUMBLINE_REPO_CACHE_FILE"}},
		{"pool depot.kv off", "    depot: {kv: \"off\"}\n", true, []string{"RENOVATE_REDIS_URL"}, nil},
		{"pool depot.http false", "    depot: {http: false}\n", true, []string{"URL_REPLACE_0_FROM", "OSV_OFFLINE_DATABASE_URL"}, []string{"RENOVATE_REDIS_URL"}},
		{"pool depot.state false", "    depot: {state: false}\n", true,
			[]string{"PLUMBLINE_REPO_CACHE_FILE", "PLUMBLINE_CACHE_RESTORE_TIMEOUT", "PLUMBLINE_CACHE_UPLOAD_ATTEMPTS"}, nil},
		{"the M1 file", "depot:\n  kv: {enabled: false}\n  http: {enabled: false}\n  state: {enabled: false}\n", true,
			[]string{"RENOVATE_REDIS_URL", "URL_REPLACE_0_FROM", "OSV_OFFLINE_DATABASE_URL", "PLUMBLINE_REPO_CACHE_FILE"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			yaml := baseYAML
			if strings.HasPrefix(tt.yaml, "    ") {
				yaml = strings.Replace(yaml, "    class: m\n", "    class: m\n"+tt.yaml, 1)
			} else {
				yaml += tt.yaml
			}
			files := baseFiles()
			b := load(t, yaml, files)
			j := testJob(t, b, files)
			if tt.kv {
				j.KV = &KVUser{Name: "plb-job-x", Password: kvPassword}
			}
			f, _ := build(t, b, j)
			env := envNames(t, f.Env)
			for _, k := range tt.absent {
				if _, ok := env[k]; ok {
					t.Errorf("env has %s", k)
				}
			}
			for _, k := range tt.present {
				if _, ok := env[k]; !ok {
					t.Errorf("env has no %s", k)
				}
			}
		})
	}
}

// TestKVAccess is the table "Read-only rules" of Spec 6.3.
func TestKVAccess(t *testing.T) {
	yaml := baseYAML + `repositoryRules:
  - match: ["coderpunch/untrusted-*"]
    trust: untrusted
`
	b := load(t, yaml, baseFiles())
	tests := []struct {
		name, repo, want string
		setup            func()
	}{
		{"default", "coderpunch/h3xinfra-apps", KVReadWrite, func() {}},
		{"untrusted rule", "coderpunch/untrusted-x", KVReadOnly, func() {}},
		{"untrusted tenant", "coderpunch/h3xinfra-apps", KVReadOnly, func() { b.cfg.Tenants[0].TrustTier = "untrusted" }},
		{"exec pool", "coderpunch/h3xinfra-apps", KVReadOnly, func() {
			b.cfg.Pools[0].RenovateConfig = config.RenovateConfig{"allowScripts": true}
		}},
		{"pool off wins", "coderpunch/untrusted-x", KVOff, func() { b.cfg.Pools[0].Depot.KV = "off" }},
		{"global off", "coderpunch/h3xinfra-apps", KVOff, func() { b.cfg.Depot.KV.Enabled = false }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b.cfg.Tenants[0].TrustTier, b.cfg.Pools[0].RenovateConfig = "trusted", nil
			b.cfg.Pools[0].Depot.KV, b.cfg.Depot.KV.Enabled = "rw", true
			tt.setup()
			got, err := b.KVAccess("default", "coderpunch", tt.repo)
			if err != nil || got != tt.want {
				t.Errorf("KVAccess = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

// TestPresetToken checks Spec 5.5.8: the list of one job, the host rule of
// each repository after the tenant host rules and before the other fixed
// host rules, the token in the redact list and the Secret key preset-token
// (Spec 5.2.5).
func TestPresetToken(t *testing.T) {
	ten := config.Tenant{PresetRepositories: []string{"coderpunch/renovate-config", "Coderpunch/H3xinfra-Apps", "other/presets", "coderpunch/shared"}}
	got := PresetRepositories(ten, "coderpunch/h3xinfra-apps")
	if want := []string{"coderpunch/renovate-config", "coderpunch/shared"}; !reflect.DeepEqual(got, want) {
		t.Errorf("PresetRepositories = %v, want %v", got, want)
	}

	files := baseFiles()
	b := load(t, baseYAML, files)
	j := testJob(t, b, files)
	j.PresetToken, j.PresetRepositories = presetToken, got
	f, cfg := build(t, b, j)
	hr := cfg["hostRules"].([]any)
	wantRule := map[string]any{"hostType": "github", "matchHost": "https://api.github.com/repos/coderpunch/renovate-config/", "token": presetToken}
	if hr[0].(map[string]any)["matchHost"] != "ghcr.io" || !reflect.DeepEqual(hr[1], wantRule) ||
		hr[3].(map[string]any)["matchHost"] != "depot-http.plumbline.svc" {
		t.Errorf("hostRules = %v", hr)
	}
	if !strings.Contains(string(f.Redact), presetToken+"\n") {
		t.Error("the redact list has no preset token")
	}
	// Spec 5.2.5: the key preset-token holds the token for adoption, so a
	// later change of presetRepositories does not hide it.
	if got := f.SecretData()[KeyPresetToken]; string(got) != presetToken {
		t.Errorf("Secret key preset-token = %q, want the preset token", got)
	}
	j.PresetToken, j.PresetRepositories = "", nil
	if f, _ := build(t, b, j); f.SecretData()[KeyPresetToken] != nil {
		t.Error("a job without a preset token has the Secret key preset-token")
	}
	j.PresetToken = presetToken

	j.PresetRepositories = nil
	if _, err := b.Build(j); err == nil {
		t.Error("Build with a preset token without repositories: no error")
	}
}

// TestRedact checks the key redact of Spec 5.2.4: the job token, the preset
// token, the Valkey password, the job API token and each secret value of the
// tenant, one for each line. Each value is also in config.json, env or
// job-token (Spec 5.2.5).
func TestRedact(t *testing.T) {
	yaml := strings.Replace(baseYAML, "    hostRulesFile:",
		"    renovateSecretsFile: /s/secrets.json\n    privateKeyFile: /s/key.pem\n    npmrcFile: /s/npmrc\n    jobEnvFile: /s/job.env\n    hostRulesFile:", 1)
	files := baseFiles()
	files[hostRulesFn] = `[{"matchHost":"ghcr.io","username":"u","password":"` + ghcrToken + `"},{"matchHost":"corp.io","hostType":"docker","password":"corp-password-1234"}]`
	files["/s/secrets.json"] = `{"NPM_TOKEN":"npm-secret-value-1234"}`
	files["/s/key.pem"] = "-----BEGIN PGP PRIVATE KEY BLOCK-----\nkeyline-one-abcdef\n-----END PGP PRIVATE KEY BLOCK-----\n"
	files["/s/npmrc"] = "//registry.npmjs.org/:_authToken=npmrc-token-1234\n"
	files["/s/job.env"] = "PIP_INDEX_URL=https://u:pip-password-1234@pypi.example/simple\n"
	b := load(t, yaml, files)
	j := testJob(t, b, files)
	j.PresetToken, j.PresetRepositories = presetToken, []string{"coderpunch/renovate-config"}
	j.KV = &KVUser{Name: "plb-job-x", Password: kvPassword}
	j.Platform.HostRules = []map[string]any{{"matchHost": "github.com", "token": "platform-token-1234"}}
	f, cfg := build(t, b, j)

	want := strings.Join([]string{
		jobToken, presetToken, kvPassword, jobAPIToken, ghcrToken, "corp-password-1234", "platform-token-1234",
		"npm-secret-value-1234", "-----BEGIN PGP PRIVATE KEY BLOCK-----", "keyline-one-abcdef",
		"-----END PGP PRIVATE KEY BLOCK-----", "//registry.npmjs.org/:_authToken=npmrc-token-1234",
		"https://u:pip-password-1234@pypi.example/simple",
	}, "\n") + "\n"
	if string(f.Redact) != want {
		t.Errorf("redact =\n%s\nwant\n%s", f.Redact, want)
	}
	all := string(f.ConfigJSON) + string(f.Env) + string(f.JobToken)
	for _, v := range strings.Split(strings.TrimSuffix(string(f.Redact), "\n"), "\n") {
		if !strings.Contains(all, v) && !strings.Contains(all, strings.ReplaceAll(v, "\n", `\n`)) {
			t.Errorf("redact value %q is in no other key", v)
		}
	}
	// staticHostRules: a password without a username becomes a token.
	corp := cfg["hostRules"].([]any)[1].(map[string]any)
	if corp["token"] != "corp-password-1234" || corp["password"] != nil {
		t.Errorf("corp.io rule = %v, want a token", corp)
	}
	if cfg["secrets"].(map[string]any)["NPM_TOKEN"] != "npm-secret-value-1234" || cfg["npmrc"] == nil || cfg["privateKey"] == nil {
		t.Errorf("config.json has no tenant secrets: %v", cfg)
	}
	data := f.SecretData()
	for _, k := range []string{KeyConfig, KeyEnv, KeyJobToken, KeyJobAPI, KeyCA, KeyRedact} {
		if len(data[k]) == 0 {
			t.Errorf("Secret key %s is empty", k)
		}
	}
	if string(data[KeyJobAPI]) != "https://plumbline-api.plumbline.svc:8444" || string(data[KeyJobToken]) != jobAPIToken {
		t.Errorf("job-api = %s, job-token = %s", data[KeyJobAPI], data[KeyJobToken])
	}
}

// TestBuildRefusesInput checks the input checks of Build.
func TestBuildRefusesInput(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)
	tests := []struct {
		name  string
		setup func(j *Job)
	}{
		{"job ID", func(j *Job) { j.ID = "Not-A-UUID" }},
		{"repository", func(j *Job) { j.Repository = "h3xinfra-apps" }},
		{"job token", func(j *Job) { j.JobToken = "" }},
		{"job API token", func(j *Job) { j.JobAPIToken = "" }},
		{"CA", func(j *Job) { j.CA = nil }},
		{"pool", func(j *Job) { j.Pool = "nope" }},
		{"tenant", func(j *Job) { j.Tenant = "nope" }},
		{"size class", func(j *Job) { j.SizeClass = "xl" }},
		{"platform", func(j *Job) { j.Platform.Endpoint = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			j := testJob(t, b, files)
			tt.setup(&j)
			if _, err := b.Build(j); err == nil {
				t.Error("Build: no error")
			}
		})
	}
}

// TestCredentialSet checks the trust domain of Spec 6.3: a repository rule
// with hostRulesFiles gives the prefix plb:<tenantId>.cs<12 hex>: and adds
// its host rules after the tenant rules.
func TestCredentialSet(t *testing.T) {
	yaml := baseYAML + `repositoryRules:
  - match: ["coderpunch/h3xinfra-*"]
    hostRulesFiles: [/s/b.json, /s/a.json]
`
	files := baseFiles()
	files["/s/a.json"] = `[{"matchHost":"a.example","token":"a-token-123456789"}]`
	files["/s/b.json"] = `[{"matchHost":"b.example","token":"b-token-123456789"}]`
	b := load(t, yaml, files)
	id := DomainID("coderpunch", []config.Path{"/s/b.json", "/s/a.json"})
	if id != DomainID("coderpunch", []config.Path{"/s/a.json", "/s/b.json"}) || !regexp.MustCompile(`^coderpunch\.cs[0-9a-f]{12}$`).MatchString(id) {
		t.Errorf("DomainID = %s", id)
	}
	if DomainID("coderpunch", nil) != "coderpunch" {
		t.Error("DomainID without rule files is not the tenant ID")
	}
	_, cfg := build(t, b, testJob(t, b, files))
	if cfg["redisPrefix"] != "plb:"+id+":" {
		t.Errorf("redisPrefix = %v", cfg["redisPrefix"])
	}
	var hosts []string
	for _, r := range cfg["hostRules"].([]any)[:3] {
		hosts = append(hosts, r.(map[string]any)["matchHost"].(string))
	}
	if !reflect.DeepEqual(hosts, []string{"ghcr.io", "b.example", "a.example"}) {
		t.Errorf("credential host rules = %v", hosts)
	}
}

// wrapperPattern reads one readonly pattern of the wrapper script.
func wrapperPattern(t *testing.T, script, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^readonly ` + name + `='([^']*)'$`).FindStringSubmatch(script)
	if m == nil {
		t.Fatalf("the wrapper has no %s", name)
	}
	return m[1]
}

// TestPatternsEqualTheWrapper: the Go allowlist equals the lists of the
// wrapper script (Spec 5.3.3, Spec 5.3.4).
func TestPatternsEqualTheWrapper(t *testing.T) {
	data, err := os.ReadFile("../../images/job/plumbline-job.sh")
	if err != nil {
		t.Fatal(err)
	}
	if got := wrapperPattern(t, string(data), "EXPORT_RE"); got != ExportPattern {
		t.Errorf("EXPORT_RE = %s, want %s", got, ExportPattern)
	}
	if got := wrapperPattern(t, string(data), "SETTING_RE"); got != SettingPattern {
		t.Errorf("SETTING_RE = %s, want %s", got, SettingPattern)
	}
}

// TestWrapperIsTheSpecScript: images/job/plumbline-job.sh is the script of
// Spec 5.3.4 without a change.
func TestWrapperIsTheSpecScript(t *testing.T) {
	spec, err := os.ReadFile("../../docs/specification/05-execution.md")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile("(?s)### 5\\.3\\.4 Wrapper script\n\n```bash\n(.*?)```\n").FindSubmatch(spec)
	if m == nil {
		t.Fatal("Spec 5.3.4 has no bash block")
	}
	script, err := os.ReadFile("../../images/job/plumbline-job.sh")
	if err != nil {
		t.Fatal(err)
	}
	if string(script) != string(m[1]) {
		t.Error("images/job/plumbline-job.sh differs from the script of Spec 5.3.4")
	}
}

// TestCATwoCertificates (UT-06, Spec 5.2.5): the key ca.crt holds the PEM
// text of the internal CA file byte for byte, also with two certificates
// (the old and the new CA during a rotation).
func TestCATwoCertificates(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)
	j := testJob(t, b, files)
	j.CA = []byte("-----BEGIN CERTIFICATE-----\nMIIBold\n-----END CERTIFICATE-----\n" +
		"-----BEGIN CERTIFICATE-----\nMIIBnew\n-----END CERTIFICATE-----\n")
	f, _ := build(t, b, j)
	if got := f.SecretData()[KeyCA]; !bytes.Equal(got, j.CA) {
		t.Fatalf("ca.crt =\n%s\nwant\n%s", got, j.CA)
	}
}

// TestDepotStateSettings (Spec 6.2 depot-state steps 1 and 6, Spec 9.2
// depot.state.restoreTimeout and depot.state.uploadAttempts): the two
// settings reach the wrapper through the env key, so a changed value takes
// effect in the job.
func TestDepotStateSettings(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)
	b.cfg.Depot.State.RestoreTimeout = 1500 * time.Millisecond
	b.cfg.Depot.State.UploadAttempts = 5
	f, _ := build(t, b, testJob(t, b, files))
	env := envNames(t, f.Env)
	if env["PLUMBLINE_CACHE_RESTORE_TIMEOUT"] != "1.5" || env["PLUMBLINE_CACHE_UPLOAD_ATTEMPTS"] != "5" {
		t.Fatalf("restore timeout %q, upload attempts %q; want 1.5 and 5",
			env["PLUMBLINE_CACHE_RESTORE_TIMEOUT"], env["PLUMBLINE_CACHE_UPLOAD_ATTEMPTS"])
	}
}

// TestCheckedBranchesBounds: the job config builder rules of Spec 5.4.1
// (TM-22). The controller does not trust job.checked_branches: it keeps the
// stored order, drops an item that is empty, longer than 255 bytes or has a
// control character (the item bounds of Spec 7.3.2), keeps the first 100 of
// the remaining items, and writes [] for an empty result. An item out of
// bounds does not fail the job.
func TestCheckedBranchesBounds(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)
	names := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = fmt.Sprintf("renovate/b-%03d", i)
		}
		return out
	}
	strs := func(l []any) []string {
		out := make([]string, len(l))
		for i, v := range l {
			out[i] = v.(string)
		}
		return out
	}
	long := strings.Repeat("b", model.MaxBranchBytes)
	for _, tc := range []struct {
		name string
		in   []string
		want []any
	}{
		{"none", nil, []any{}},
		{"stored order", []string{"z", "main", "a"}, []any{"z", "main", "a"}},
		{"255 bytes", []string{long}, []any{long}},
		{"empty item", []string{"main", ""}, []any{"main"}},
		{"256 bytes", []string{long + "b", "main"}, []any{"main"}},
		{"control characters", []string{"a\x00", "b\n", "c\x7f", "d\u0085", "e\u009f", "f"}, []any{"f"}},
		{"all dropped", []string{"", "\x01"}, []any{}},
		{"first 100", strs(names(150)), names(100)},
		{"drop before the cut", append([]string{"", "x\x02"}, strs(names(101))...), names(100)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := testJob(t, b, files)
			j.CheckedBranches = tc.in
			f, cfg := build(t, b, j)
			if got := cfg["checkedBranches"]; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("checkedBranches = %q, want %q", got, tc.want)
			}
			if len(tc.want) == 0 && !strings.Contains(string(f.ConfigJSON), `"checkedBranches":[]`) {
				t.Errorf("an empty result is not []: %s", f.ConfigJSON)
			}
		})
	}
}

// TestJobAPIKeyNoTrailingSlash (Spec 5.2.5 key job-api: "The base URL of the
// job API"; Spec 7.5): the wrapper builds each request as "$JOB_API$path"
// with the paths /job/v1/..., so the key has no trailing slash, also when
// server.jobApiUrl ends with one.
func TestJobAPIKeyNoTrailingSlash(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)
	b.cfg.Server.JobAPIURL = "https://plumbline-api.plumbline.svc:8444/"
	f, err := b.Build(testJob(t, b, files))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(f.JobAPI); got != "https://plumbline-api.plumbline.svc:8444" {
		t.Fatalf("job-api = %q, want the URL without the trailing slash", got)
	}
}

// TestHostRuleValues: Build returns the computed host-rule values of
// config.json for plumbline_host_rule_value (Spec 6.7, Spec 10.4.5;
// FR-GOV-001: the divisor is the active jobs of the installation with the
// new job).
func TestHostRuleValues(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)
	j := testJob(t, b, files)
	j.InstallationJobs = 6
	f, cfg := build(t, b, j)
	want := []HostRuleValue{
		{Host: "api.github.com", Option: "concurrentRequestLimit", Value: 8},
		{Host: "rubygems.org", Option: "maxRequestsPerSecond", Value: 1},
		{Host: "https://crates.io/api/", Option: "maxRequestsPerSecond", Value: 1},
	}
	if !reflect.DeepEqual(f.HostRuleValues, want) {
		t.Errorf("HostRuleValues = %+v, want %+v", f.HostRuleValues, want)
	}
	rules := cfg["hostRules"].([]any)
	if r := rules[3].(map[string]any); r["matchHost"] != "api.github.com" || r["concurrentRequestLimit"] != 8.0 {
		t.Errorf("config.json rule %v, want api.github.com with 8", r)
	}
	if len(f.SecretData()) != 6 {
		t.Errorf("the host-rule values must not be a key of the Secret: %v", f.SecretData())
	}
}
