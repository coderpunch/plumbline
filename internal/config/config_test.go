package config

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"
)

var testKeyPEM = generateKeyPEM()

func generateKeyPEM() string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func env(overrides map[string]string) func(string) string {
	base := map[string]string{
		"GITHUB_APP_ID":          "12345",
		"GITHUB_APP_PRIVATE_KEY": testKeyPEM,
		"GITHUB_WEBHOOK_SECRET":  "shhh",
	}
	for k, v := range overrides {
		base[k] = v
	}
	return func(k string) string { return base[k] }
}

func TestMinimalValidServeConfig(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GithubAPIURL != "https://api.github.com" {
		t.Errorf("api url = %s", cfg.GithubAPIURL)
	}
	if cfg.GitHost != "github.com" {
		t.Errorf("git host = %s", cfg.GitHost)
	}
	if cfg.Port != 8080 || cfg.Concurrency != 2 {
		t.Errorf("defaults wrong: port=%d concurrency=%d", cfg.Port, cfg.Concurrency)
	}
	if cfg.PrivateKey == nil {
		t.Error("private key not parsed")
	}
}

func TestWebhookBranchPrefixes(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil || len(cfg.WebhookBranchPrefixes) != 1 || cfg.WebhookBranchPrefixes[0] != "renovate/" {
		t.Fatalf("default prefixes = %v, %v; want [renovate/]", cfg.WebhookBranchPrefixes, err)
	}
	// User values extend the built-in default (Mend CE semantics), deduped.
	cfg, err = Load(env(map[string]string{"WEBHOOK_BRANCH_PREFIXES": "deps/"}))
	if err != nil || len(cfg.WebhookBranchPrefixes) != 2 ||
		cfg.WebhookBranchPrefixes[0] != "renovate/" || cfg.WebhookBranchPrefixes[1] != "deps/" {
		t.Fatalf("prefixes = %v, %v; want [renovate/ deps/]", cfg.WebhookBranchPrefixes, err)
	}
	cfg, err = Load(env(map[string]string{"WEBHOOK_BRANCH_PREFIXES": "renovate/,deps/"}))
	if err != nil || len(cfg.WebhookBranchPrefixes) != 2 {
		t.Fatalf("deduped prefixes = %v, %v", cfg.WebhookBranchPrefixes, err)
	}
	// The sole "none" (case-insensitive) disables; mixed with others it is
	// ambiguous and fails fast.
	for _, v := range []string{"none", "NONE"} {
		cfg, err = Load(env(map[string]string{"WEBHOOK_BRANCH_PREFIXES": v, "CHECK_TRIGGER": "off"}))
		if err != nil || len(cfg.WebhookBranchPrefixes) != 0 {
			t.Fatalf("%q should disable prefixes, got %v, %v", v, cfg.WebhookBranchPrefixes, err)
		}
	}
	if _, err := Load(env(map[string]string{"WEBHOOK_BRANCH_PREFIXES": "renovate/,none", "CHECK_TRIGGER": "off"})); err == nil ||
		!strings.Contains(err.Error(), "WEBHOOK_BRANCH_PREFIXES") {
		t.Errorf("'none' mixed with prefixes should fail fast, got %v", err)
	}
	// Disabled prefixes leave an explicit CHECK_TRIGGER=renovate-branches
	// with nothing to match: dead config fails fast; the implicit default is
	// simply inert.
	if _, err := Load(env(map[string]string{"WEBHOOK_BRANCH_PREFIXES": "none", "CHECK_TRIGGER": "renovate-branches"})); err == nil ||
		!strings.Contains(err.Error(), "CHECK_TRIGGER") {
		t.Errorf("explicit check trigger with disabled prefixes should fail fast, got %v", err)
	}
	if _, err := Load(env(map[string]string{"WEBHOOK_BRANCH_PREFIXES": "none"})); err != nil {
		t.Errorf("'none' with default CHECK_TRIGGER should load, got %v", err)
	}
}

func TestCheckTrigger(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil || cfg.CheckTrigger != "renovate-branches" {
		t.Fatalf("default CheckTrigger = %q, %v; want renovate-branches", cfg.CheckTrigger, err)
	}
	cfg, err = Load(env(map[string]string{"CHECK_TRIGGER": "off"}))
	if err != nil || cfg.CheckTrigger != "off" {
		t.Fatalf("CheckTrigger = %q, %v", cfg.CheckTrigger, err)
	}
	if _, err := Load(env(map[string]string{"CHECK_TRIGGER": "sometimes"})); err == nil ||
		!strings.Contains(err.Error(), "CHECK_TRIGGER") {
		t.Errorf("invalid CHECK_TRIGGER should fail fast, got %v", err)
	}
}

func TestGheCloudEndpoint(t *testing.T) {
	cfg, err := Load(env(map[string]string{"GITHUB_API_URL": "https://api.acme.ghe.com/"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GithubAPIURL != "https://api.acme.ghe.com" {
		t.Errorf("api url = %s", cfg.GithubAPIURL)
	}
	if cfg.GitHost != "acme.ghe.com" {
		t.Errorf("git host = %s", cfg.GitHost)
	}
}

func TestMissingAppIDFails(t *testing.T) {
	if _, err := Load(env(map[string]string{"GITHUB_APP_ID": ""})); err == nil || !strings.Contains(err.Error(), "GITHUB_APP_ID") {
		t.Errorf("expected GITHUB_APP_ID error, got %v", err)
	}
}

func TestWebhookSecretRequired(t *testing.T) {
	if _, err := Load(env(map[string]string{"GITHUB_WEBHOOK_SECRET": ""})); err == nil || !strings.Contains(err.Error(), "WEBHOOK_SECRET") {
		t.Errorf("expected WEBHOOK_SECRET error, got %v", err)
	}
}

func TestACRRequiresWorkloadIdentityEnv(t *testing.T) {
	_, err := Load(env(map[string]string{"ACR_REGISTRIES": "myreg.azurecr.io"}))
	if err == nil || !strings.Contains(err.Error(), "workload.identity") {
		t.Errorf("expected workload identity hint, got %v", err)
	}
	cfg, err := Load(env(map[string]string{
		"ACR_REGISTRIES":             "reg1.azurecr.io, reg2.azurecr.io",
		"AZURE_CLIENT_ID":            "client",
		"AZURE_TENANT_ID":            "tenant",
		"AZURE_FEDERATED_TOKEN_FILE": "/var/run/secrets/azure/tokens/azure-identity-token",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ACRRegistries) != 2 || cfg.ACRRegistries[0] != "reg1.azurecr.io" {
		t.Errorf("registries = %v", cfg.ACRRegistries)
	}
}

func TestInvalidHostRulesFailFast(t *testing.T) {
	for _, bad := range []string{`[{matchHost:"x"}]`, `{"an":"object"}`} {
		if _, err := Load(env(map[string]string{"RENOVATE_HOST_RULES": bad})); err == nil || !strings.Contains(err.Error(), "RENOVATE_HOST_RULES") {
			t.Errorf("expected RENOVATE_HOST_RULES error for %q, got %v", bad, err)
		}
	}
	if _, err := Load(env(map[string]string{"RENOVATE_HOST_RULES": `[{"matchHost":"x","token":"t"}]`})); err != nil {
		t.Errorf("valid host rules rejected: %v", err)
	}
}

func TestMalformedIntegersFailFast(t *testing.T) {
	for _, c := range []struct{ key, val string }{
		{"SCHEDULE_EVERY_MINUTES", "1h"},
		{"PORT", "eighty"},
		{"JOB_TIMEOUT_MINUTES", "30 min"},
	} {
		if _, err := Load(env(map[string]string{c.key: c.val})); err == nil || !strings.Contains(err.Error(), c.key) {
			t.Errorf("%s=%q should fail fast, got %v", c.key, c.val, err)
		}
	}
	cfg, err := Load(env(map[string]string{"SCHEDULE_EVERY_MINUTES": "60"}))
	if err != nil || cfg.ScheduleEvery != 60*time.Minute {
		t.Errorf("valid integer rejected: %v %v", err, cfg)
	}
}

func TestDeriveGitHost(t *testing.T) {
	cases := map[string]string{
		"https://api.github.com":            "github.com",
		"https://api.acme.ghe.com":          "acme.ghe.com",
		"https://github.example.com/api/v3": "github.example.com",
	}
	for in, want := range cases {
		got, err := DeriveGitHost(in)
		if err != nil || got != want {
			t.Errorf("DeriveGitHost(%s) = %s, %v; want %s", in, got, err, want)
		}
	}
}

func TestDatabaseDetection(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil || cfg.DB.Enabled {
		t.Fatalf("DB.Enabled = %v, %v; want disabled by default", cfg.DB.Enabled, err)
	}

	cfg, err = Load(env(map[string]string{"DATABASE_URL": "postgres://u:p@db:5432/jobs"}))
	if err != nil || !cfg.DB.Enabled || cfg.DB.URL != "postgres://u:p@db:5432/jobs" {
		t.Fatalf("DATABASE_URL: enabled=%v url=%q err=%v", cfg.DB.Enabled, cfg.DB.URL, err)
	}
	if cfg.DB.RetentionDays != 30 {
		t.Errorf("retention default = %d, want 30", cfg.DB.RetentionDays)
	}

	// PGHOST alone enables persistence (pgx reads the PG* vars natively).
	cfg, err = Load(env(map[string]string{"PGHOST": "db", "JOB_HISTORY_RETENTION_DAYS": "7"}))
	if err != nil || !cfg.DB.Enabled || cfg.DB.URL != "" {
		t.Fatalf("PGHOST: enabled=%v url=%q err=%v", cfg.DB.Enabled, cfg.DB.URL, err)
	}
	if cfg.DB.RetentionDays != 7 {
		t.Errorf("retention = %d, want 7", cfg.DB.RetentionDays)
	}

	if _, err := Load(env(map[string]string{"JOB_HISTORY_RETENTION_DAYS": "1w"})); err == nil ||
		!strings.Contains(err.Error(), "JOB_HISTORY_RETENTION_DAYS") {
		t.Errorf("malformed retention accepted: %v", err)
	}
}

func TestACRTokenScope(t *testing.T) {
	cases := []struct {
		name      string
		overrides map[string]string
		want      string
	}{
		{"unset stays empty (acr package applies the public-cloud default)", nil, ""},
		{"explicit value passes through", map[string]string{"ACR_TOKEN_SCOPE": "https://management.usgovcloudapi.net/.default"},
			"https://management.usgovcloudapi.net/.default"},
		{"bare audience gets /.default appended", map[string]string{"ACR_TOKEN_SCOPE": "https://management.usgovcloudapi.net"},
			"https://management.usgovcloudapi.net/.default"},
		{"full scope with trailing slash is not double-suffixed", map[string]string{"ACR_TOKEN_SCOPE": "https://management.usgovcloudapi.net/.default/"},
			"https://management.usgovcloudapi.net/.default"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Load(env(tc.overrides))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.ACRTokenScope != tc.want {
				t.Errorf("ACRTokenScope = %q, want %q", cfg.ACRTokenScope, tc.want)
			}
		})
	}
}

func TestRegistryCredentials(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"REGISTRY_1_HOST":      "ghcr.io",
		"REGISTRY_1_USERNAME":  "bot",
		"REGISTRY_1_PASSWORD":  "s3cret",
		"REGISTRY_3_HOST":      "registry.corp.io", // gaps in numbering are fine
		"REGISTRY_3_PASSWORD":  "p2",
		"REGISTRY_3_HOST_TYPE": "docker",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := []RegistryCredential{
		{Host: "ghcr.io", Username: "bot", Password: "s3cret"},
		{Host: "registry.corp.io", Password: "p2", HostType: "docker"},
	}
	if len(cfg.Registries) != 2 || cfg.Registries[0] != want[0] || cfg.Registries[1] != want[1] {
		t.Errorf("Registries = %+v, want %+v", cfg.Registries, want)
	}

	for name, overrides := range map[string]map[string]string{
		"password required": {"REGISTRY_1_HOST": "ghcr.io"},
		"host required":     {"REGISTRY_2_PASSWORD": "p"},
		"duplicate host": {
			"REGISTRY_1_HOST": "ghcr.io", "REGISTRY_1_PASSWORD": "a",
			"REGISTRY_2_HOST": "GHCR.IO", "REGISTRY_2_PASSWORD": "b",
		},
		"host also in ACR_REGISTRIES": {
			"ACR_REGISTRIES":             "reg.azurecr.io",
			"AZURE_CLIENT_ID":            "c",
			"AZURE_TENANT_ID":            "t",
			"AZURE_FEDERATED_TOKEN_FILE": "/f",
			"REGISTRY_1_HOST":            "reg.azurecr.io",
			"REGISTRY_1_PASSWORD":        "p",
		},
	} {
		if _, err := Load(env(overrides)); err == nil ||
			!strings.Contains(err.Error(), "REGISTRY_") {
			t.Errorf("%s: expected a REGISTRY_* configuration error, got %v", name, err)
		}
	}
}

func TestRegistryIndexOutOfRangeFailsFast(t *testing.T) {
	for _, key := range []string{"REGISTRY_0_HOST", "REGISTRY_100_PASSWORD"} {
		if _, err := Load(env(map[string]string{key: "x"})); err == nil ||
			!strings.Contains(err.Error(), "out of range") {
			t.Errorf("%s: expected out-of-range error, got %v", key, err)
		}
	}
}

func TestPushTriggerConfig(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil || cfg.PushTrigger != "package-files" {
		t.Fatalf("default PushTrigger = %q, %v; want package-files", cfg.PushTrigger, err)
	}

	cfg, err = Load(env(map[string]string{"PUSH_TRIGGER": "config"}))
	if err != nil || cfg.PushTrigger != "config" {
		t.Fatalf("PushTrigger = %q, %v", cfg.PushTrigger, err)
	}

	// Legacy alias: TRIGGER_ON_ANY_PUSH=true maps to "any"...
	cfg, err = Load(env(map[string]string{"TRIGGER_ON_ANY_PUSH": "true"}))
	if err != nil || cfg.PushTrigger != "any" {
		t.Fatalf("legacy alias PushTrigger = %q, %v; want any", cfg.PushTrigger, err)
	}
	// ...but PUSH_TRIGGER wins when both are set.
	cfg, err = Load(env(map[string]string{"TRIGGER_ON_ANY_PUSH": "true", "PUSH_TRIGGER": "config"}))
	if err != nil || cfg.PushTrigger != "config" {
		t.Fatalf("precedence PushTrigger = %q, %v; want config", cfg.PushTrigger, err)
	}

	if _, err := Load(env(map[string]string{"PUSH_TRIGGER": "sometimes"})); err == nil ||
		!strings.Contains(err.Error(), "PUSH_TRIGGER") {
		t.Errorf("invalid mode accepted: %v", err)
	}

	cfg, err = Load(env(map[string]string{"PUSH_TRIGGER_EXTRA_PATTERNS": "VERSIONS/*.lock,*.custom"}))
	if err != nil || len(cfg.PushTriggerPatterns) != 2 {
		t.Fatalf("patterns = %v, %v", cfg.PushTriggerPatterns, err)
	}
	if _, err := Load(env(map[string]string{"PUSH_TRIGGER_EXTRA_PATTERNS": "[bad"})); err == nil ||
		!strings.Contains(err.Error(), "PUSH_TRIGGER_EXTRA_PATTERNS") {
		t.Errorf("invalid glob accepted: %v", err)
	}
}
