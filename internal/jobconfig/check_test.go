package jobconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// TestChecksumVectors are fixed vectors of the hash of Spec 5.16.2: the pool
// name, a line feed, the canonical JSON, a line feed and the image
// reference. The values come from sha256sum over the same bytes.
func TestChecksumVectors(t *testing.T) {
	tests := []struct{ pool, canon, image, want string }{
		{"default", `{"a":1}`, testImage, "3b39d5d0d4175bca2f44b8ca2eb499d2bd083aefb3a3a2bf30fc313166a3ba9c"},
		{"canary", `{"a":1}`, testImage, "7dc16bf65fbc17df9b1ab59824010c3e822bd4ec7ffd0504e0f23631e76115e3"},
	}
	for _, tt := range tests {
		if got := Checksum(tt.pool, []byte(tt.canon), tt.image); got != tt.want {
			t.Errorf("Checksum(%s) = %s, want %s", tt.pool, got, tt.want)
		}
	}
}

// poolChecksumWant is the pool checksum of baseYAML with baseFiles and
// githubPlatform. A change of this value is a change of the check
// configuration or of its canonical form: each pool gets a new check.
const poolChecksumWant = "60a2779396a1d3dd4e1f0594eb8e49e173276878f83c9bba3c0581cbb24ed20e"

// checkCanonical is the canonical JSON of the check configuration of
// baseYAML in the checksum form: each secret value is the name of its
// source (Spec 5.16.2).
const checkCanonical = `{"allowScripts":false,"allowedCommands":[],"allowedUnsafeExecutions":[],"autodiscover":false,"baseDir":"/tmp/renovate","binarySource":"install","cacheDir":"/tmp/renovate/cache","cacheHardTtlMinutes":10080,"cachePrivatePackages":true,"checkedBranches":[],"endpoint":"https://api.github.com/","exitCodeForErrors":true,"forkProcessing":"enabled","gitAuthor":"coderpunch-plumbline[bot] <BOT_USER_ID+coderpunch-plumbline[bot]@users.noreply.github.com>","hostRules":[{"matchHost":"ghcr.io","password":"` + hostRulesFn + `#0.password","username":"coderpunch-owner"},{"matchHost":"depot-http.plumbline.svc"},{"matchHost":"plumbline-api.plumbline.svc"},{"concurrentRequestLimit":16,"matchHost":"api.github.com"},{"matchHost":"rubygems.org","maxRequestsPerSecond":1},{"matchHost":"https://crates.io/api/","maxRequestsPerSecond":1}],"internalHostAccess":"block","platform":"github","prFooter":"This pull request comes from Plumbline, an orchestrator for Renovate.","redisPrefix":"plb:config-check:","reportPath":"/tmp/plumbline/report.json","reportType":"file","repositories":["plumbline/config-check"],"repositoryCache":"enabled","repositoryCacheType":"local","token":"redacted","toolSettings":{"nodeMaxMemory":2048},"username":"coderpunch-plumbline[bot]"}`

// TestPoolChecksum checks Spec 5.16.2: the fixed vector, the source names in
// place of the secret values, and which changes give a new checksum.
func TestPoolChecksum(t *testing.T) {
	files := baseFiles()
	b := load(t, baseYAML, files)
	got, err := b.PoolChecksum("default", githubPlatform())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("default\n" + checkCanonical + "\n" + testImage))
	if want := hex.EncodeToString(sum[:]); got != want {
		c, _ := b.checkConfig("default", githubPlatform(), sourceSecret)
		canon, _ := Canonical(c)
		t.Fatalf("PoolChecksum = %s, want %s; canonical JSON:\n%s", got, want, canon)
	}
	if got != poolChecksumWant {
		t.Errorf("PoolChecksum = %s, want the fixed vector %s", got, poolChecksumWant)
	}

	checksum := func(yaml string, files memFS) string {
		t.Helper()
		s, err := load(t, yaml, files).PoolChecksum("default", githubPlatform())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	t.Run("a new secret value does not change it", func(t *testing.T) {
		f := baseFiles()
		f[hostRulesFn] = strings.Replace(f[hostRulesFn], ghcrToken, "ghp_rotatedtoken9876543210", 1)
		if s := checksum(baseYAML, f); s != got {
			t.Errorf("checksum after a rotation = %s, want %s", s, got)
		}
	})
	changes := []struct {
		name  string
		yaml  string
		files func(memFS)
	}{
		{"the pool name", strings.ReplaceAll(baseYAML, "name: default", "name: canary"), nil},
		{"the image digest", strings.Replace(baseYAML, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			"fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210", 1), nil},
		{"a new source of a secret", strings.Replace(baseYAML, hostRulesFn, "/etc/plumbline/secrets/tenants/coderpunch/rules-v2.json", 1),
			func(f memFS) { f["/etc/plumbline/secrets/tenants/coderpunch/rules-v2.json"] = f[hostRulesFn] }},
		{"a non-secret key of a host rule", baseYAML,
			func(f memFS) { f[hostRulesFn] = strings.Replace(f[hostRulesFn], "coderpunch-owner", "other-owner", 1) }},
		{"a layer", strings.Replace(baseYAML, "    class: m\n", "    class: m\n    renovateConfig: {onboarding: false}\n", 1), nil},
		{"the size class", strings.Replace(baseYAML, "    class: m\n", "    class: s\n", 1), nil},
	}
	for _, c := range changes {
		t.Run(c.name+" changes it", func(t *testing.T) {
			f := baseFiles()
			if c.files != nil {
				c.files(f)
			}
			pool := "default"
			if strings.Contains(c.yaml, "name: canary") {
				pool = "canary"
			}
			s, err := load(t, c.yaml, f).PoolChecksum(pool, githubPlatform())
			if err != nil {
				t.Fatal(err)
			}
			if s == got {
				t.Errorf("checksum did not change")
			}
		})
	}
}

// TestCheckSecretConfig checks Spec 5.16.4: the key config.json of the check
// Pod holds the check configuration with each secret value "redacted".
func TestCheckSecretConfig(t *testing.T) {
	yaml := strings.Replace(baseYAML, "    hostRulesFile:",
		"    renovateSecretsFile: /s/secrets.json\n    npmrcFile: /s/npmrc\n    mergeConfidence: true\n    hostRulesFile:", 1)
	yaml = strings.Replace(yaml, "    class: m\n", "    class: m\n    depot: {mergeConfidence: true}\n", 1)
	yaml += "depot:\n  mergeConfidence:\n    enabled: true\n"
	files := baseFiles()
	files["/s/secrets.json"] = `{"NPM_TOKEN":"npm-secret-value-1234"}`
	files["/s/npmrc"] = "//registry.npmjs.org/:_authToken=npmrc-token-1234\n"
	b := load(t, yaml, files)
	plat := githubPlatform()
	plat.HostRules = []map[string]any{{"matchHost": "github.com", "token": "platform-token-1234"}}
	data, err := b.CheckSecretConfig("default", plat)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{ghcrToken, "npm-secret-value-1234", "npmrc-token-1234", "platform-token-1234", "plumbline-mc-placeholder"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("the check configuration holds the secret %q", secret)
		}
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["token"] != Redacted || cfg["npmrc"] != Redacted || cfg["secrets"].(map[string]any)["NPM_TOKEN"] != Redacted {
		t.Errorf("secret keys = %v %v %v", cfg["token"], cfg["npmrc"], cfg["secrets"])
	}
	if r, _ := cfg["repositories"].([]any); len(r) != 1 || r[0] != CheckRepository {
		t.Errorf("repositories = %v", cfg["repositories"])
	}
	hr := cfg["hostRules"].([]any)
	if hr[0].(map[string]any)["password"] != Redacted || hr[1].(map[string]any)["token"] != Redacted ||
		hr[len(hr)-1].(map[string]any)["token"] != Redacted {
		t.Errorf("hostRules = %v", hr)
	}
	sum, err := b.PoolChecksum("default", plat)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := b.checkConfig("default", plat, sourceSecret)
	canon, _ := Canonical(c)
	for _, src := range []string{"/s/secrets.json#NPM_TOKEN", "/s/npmrc#npmrc", hostRulesFn + "#0.password",
		"platform.hostRules#0.token", "depot.mergeConfidence.placeholderToken"} {
		if !strings.Contains(string(canon), `"`+src+`"`) {
			t.Errorf("the checksum form has no source name %s", src)
		}
	}
	if sum != Checksum("default", canon, testImage) {
		t.Error("PoolChecksum is not the hash of the source form")
	}
}

// TestCheckConfigLayers checks the layers of Spec 5.16.2: every tenant,
// every repository rule in the rule order and the remediate overlays.
func TestCheckConfigLayers(t *testing.T) {
	b := load(t, mergeYAML, baseFiles())
	cfg, err := b.CheckConfig("default", githubPlatform())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"pool", "tenant", "glob-0-first", "glob-0-later", "glob-10", "exact", "remediate"}
	if got := descriptions(cfg); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("packageRules = %v, want %v", got, want)
	}
	// The rule other/* has precedence 0 and is later than coderpunch/h3xinfra-*
	// and the regular expression, but the exact rule and precedence 10 win.
	if cfg["prHourlyLimit"] != int64(4) {
		t.Errorf("prHourlyLimit = %v, want 4 of the exact rule", cfg["prHourlyLimit"])
	}
	if l, _ := cfg["labels"].([]any); len(l) != 1 || l[0] != "remediate-org" {
		t.Errorf("labels = %v", cfg["labels"])
	}
	if _, err := b.CheckConfig("nope", githubPlatform()); err == nil {
		t.Error("CheckConfig of an unknown pool: no error")
	}
}

// TestHostRulePrivateKey (Spec 11.4.2, Spec 5.16.4, Spec 5.2.5 redact, Spec
// 5.11.1): the client TLS key of a tenant host rule (httpsPrivateKey) is a
// credential like token and password. The check Secret holds "redacted",
// the job config.json the real value, the redact list each of its lines,
// and the pool checksum its source name.
func TestHostRulePrivateKey(t *testing.T) {
	const keyPEM = "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----\n"
	files := baseFiles()
	rule := map[string]any{"matchHost": "registry.example.com", "httpsCertificate": "cert-text", "httpsPrivateKey": keyPEM}
	raw, err := json.Marshal([]any{rule})
	if err != nil {
		t.Fatal(err)
	}
	files[hostRulesFn] = string(raw)
	b := load(t, baseYAML, files)
	plat := githubPlatform()
	plat.HostRules = []map[string]any{{"matchHost": "github.com", "httpsPrivateKey": "platform-key-line-1234"}}

	data, err := b.CheckSecretConfig("default", plat)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"MIIEvQIBADANBgkqhkiG9w0BAQEFAASC", "platform-key-line-1234"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("the check configuration holds the key %q", secret)
		}
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if r := findRule(cfg, "registry.example.com"); r == nil || r["httpsPrivateKey"] != Redacted || r["httpsCertificate"] != "cert-text" {
		t.Errorf("check host rule = %v", r)
	}

	j := testJob(t, b, files)
	j.Platform.HostRules = plat.HostRules
	f, jobCfg := build(t, b, j)
	if r := findRule(jobCfg, "registry.example.com"); r == nil || r["httpsPrivateKey"] != keyPEM {
		t.Errorf("job host rule = %v, want the real key", r)
	}
	for _, line := range []string{"-----BEGIN PRIVATE KEY-----", "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC", "-----END PRIVATE KEY-----", "platform-key-line-1234"} {
		if !strings.Contains(string(f.Redact), line+"\n") {
			t.Errorf("the redact list has no line %q", line)
		}
	}

	c, _ := b.checkConfig("default", plat, sourceSecret)
	canon, _ := Canonical(c)
	for _, src := range []string{hostRulesFn + "#0.httpsPrivateKey", "platform.hostRules#0.httpsPrivateKey"} {
		if !strings.Contains(string(canon), src) {
			t.Errorf("the checksum form has no source name %q", src)
		}
	}
}

func findRule(cfg map[string]any, host string) map[string]any {
	rules, _ := cfg["hostRules"].([]any)
	for _, r := range rules {
		if m, ok := r.(map[string]any); ok && m["matchHost"] == host {
			return m
		}
	}
	return nil
}
