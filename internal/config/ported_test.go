package config

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
)

// Tests ported from prototype:internal/config/config_test.go (Spec 2.8.4).

// TestDeriveGitHost is the prototype test of DeriveGitHost.
func TestDeriveGitHost(t *testing.T) {
	cases := map[string]string{
		"https://api.github.com":            "github.com",
		"https://api.github.com/":           "github.com",
		"https://api.acme.ghe.com":          "acme.ghe.com",
		"https://github.example.com/api/v3": "github.example.com",
	}
	for in, want := range cases {
		got, err := DeriveGitHost(in)
		if err != nil || got != want {
			t.Errorf("DeriveGitHost(%s) = %s, %v; want %s", in, got, err, want)
		}
	}
	if _, err := DeriveGitHost("not a url"); err == nil {
		t.Error("want an error for a value without a host")
	}
}

// TestGheCloudEndpoint: a GHE.com endpoint gives the web URL of its host
// (platform.webUrl, Spec 9.2). GHE.com uses the platform type github.
func TestGheCloudEndpoint(t *testing.T) {
	cfg := newFixture(RoleController, minimalYAML+"platform: {endpoint: \"https://api.acme.ghe.com/\"}\n").mustLoad(t)
	if cfg.Platform.WebURL != "https://acme.ghe.com/" {
		t.Errorf("webUrl = %s", cfg.Platform.WebURL)
	}
	cfg = newFixture(RoleController, minimalYAML+"platform: {endpoint: \"https://api.acme.ghe.com/\", webUrl: \"https://web.acme.example/\"}\n").mustLoad(t)
	if cfg.Platform.WebURL != "https://web.acme.example/" {
		t.Errorf("an explicit webUrl wins, got %s", cfg.Platform.WebURL)
	}
}

// TestMalformedIntegersFailFast is the prototype rule: a malformed number
// is an error, not a fallback. It covers the file and the environment.
func TestMalformedIntegersFailFast(t *testing.T) {
	for _, c := range []struct{ name, val string }{
		{"PLUMBLINE_SERVER_PORT", "eighty"},
		{"PLUMBLINE_JOB_EXECUTION_TIMEOUT", "30 min"},
		{"PLUMBLINE_SYNC_BATCH_SIZE", "1h"},
		{"PLUMBLINE_GITHUB_APP_ID", ""},
	} {
		f := newFixture(RoleController, minimalYAML)
		f.env[c.name] = c.val
		f.wantProblem(t, c.name, "must be an integer")
	}
	f := newFixture(RoleController, minimalYAML)
	f.env["PLUMBLINE_SYNC_BATCH_SIZE"] = "60"
	if cfg := f.mustLoad(t); cfg.Sync.BatchSize != 60 {
		t.Errorf("valid integer: batchSize = %d", cfg.Sync.BatchSize)
	}
}

// TestWebhookSecretRequired is the prototype test: the webhook role does not
// start without its secret (CHK-03).
func TestWebhookSecretRequired(t *testing.T) {
	f := newFixture(RoleWebhook, minimalYAML)
	delete(f.files, "/etc/plumbline/secrets/webhook/secret")
	f.wantProblem(t, "webhook.secretFile", "needs this secret file")
}

// TestParsePrivateKey: PKCS#1 and PKCS#8 RSA keys (Spec 9.2
// github.appKeyFile).
func TestParsePrivateKey(t *testing.T) {
	if _, err := ParsePrivateKey([]byte(testKeyPEM)); err != nil {
		t.Errorf("PKCS#1: %v", err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParsePrivateKey(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		t.Errorf("PKCS#8: %v", err)
	}
	if _, err := ParsePrivateKey([]byte("junk")); err == nil || !strings.Contains(err.Error(), "no PEM block") {
		t.Errorf("junk: %v", err)
	}
}

// TestInvalidHostRulesFailFast is the prototype test of the strict host-rule
// JSON check, now for the tenant files (Spec 2.8.3).
func TestInvalidHostRulesFailFast(t *testing.T) {
	for bad, text := range map[string]string{
		`[{matchHost:"x"}]`:                "strict JSON",
		`{"an":"object"}`:                  "JSON array",
		`["x"]`:                            "JSON object",
		`[{"matchHost": "x", "token": 5}]`: "must be a string",
		// CHK-21 (Spec 9.8): httpsPrivateKey is a credential and a string.
		`[{"matchHost": "x", "httpsPrivateKey": {"k": "v"}}]`: "httpsPrivateKey must be a string",
		`[] []`: "strict JSON",
	} {
		if _, err := ParseHostRules([]byte(bad)); err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: got %v, want %q", bad, err, text)
		}
	}
	rules, err := ParseHostRules([]byte(`[{"matchHost":"x","token":"t","httpsPrivateKey":"k"}]`))
	if err != nil || len(rules) != 1 || rules[0].Token != "t" || rules[0].HTTPSPrivateKey != "k" {
		t.Errorf("valid host rules: %v %v", rules, err)
	}
}

// TestWebhookBranchPrefixes is the prototype rule: user values extend the
// default renovate/ (Spec 4.5.3); the literal none is not offered (Spec 9.1).
func TestWebhookBranchPrefixes(t *testing.T) {
	cfg := newFixture(RoleController, minimalYAML).mustLoad(t)
	if got := cfg.Webhook.EffectiveBranchPrefixes(); len(got) != 1 || got[0] != "renovate/" {
		t.Errorf("default = %v", got)
	}
	cfg = newFixture(RoleController, minimalYAML+"webhook: {branchPrefixes: [renovate/, deps/], baseBranches: [main, release]}\n").mustLoad(t)
	if got := strings.Join(cfg.Webhook.EffectiveBranchPrefixes(), ","); got != "renovate/,deps/" {
		t.Errorf("prefixes = %s", got)
	}
	if got := strings.Join(cfg.Webhook.EffectiveBaseBranches(), ","); got != "master,main,develop,release" {
		t.Errorf("base branches = %s", got)
	}
	newFixture(RoleController, minimalYAML+"webhook: {branchPrefixes: [none]}\n").wantProblem(t, "webhook.branchPrefixes[0]", "none is not offered")
}

// TestPushExtraPatterns is the prototype pattern rule (Spec 4.5.3).
func TestPushExtraPatterns(t *testing.T) {
	newFixture(RoleController, minimalYAML+"webhook: {pushExtraPatterns: [\"My App/*.lock\", \"*.nix\"]}\n").mustLoad(t)
	newFixture(RoleController, minimalYAML+"webhook: {pushExtraPatterns: [\"**/x\"]}\n").wantProblem(t, "webhook.pushExtraPatterns[0]", "** is not supported")
	newFixture(RoleController, minimalYAML+"webhook: {pushExtraPatterns: [\"[\"]}\n").wantProblem(t, "webhook.pushExtraPatterns[0]", "not a valid glob")
}

// TestAutodiscoverFilter: a /RE2/ value must compile (Spec 4.3.1), and a
// brace range is limited (Spec 9.8).
func TestAutodiscoverFilter(t *testing.T) {
	newFixture(RoleController, minimalYAML+"sync: {autodiscoverFilter: [\"coderpunch/*\", \"!coderpunch/archive-*\", \"!/^coderpunch/tmp-.+$/i\"]}\n").mustLoad(t)
	newFixture(RoleController, minimalYAML+"sync: {autodiscoverFilter: [\"/(/\"]}\n").wantProblem(t, "sync.autodiscoverFilter[0]", "RE2")
	// Spec 9.8: a numeric brace range of more than 1000 values stops the
	// start; the load reports it as a problem and does not panic or hang.
	newFixture(RoleController, minimalYAML+"sync: {autodiscoverFilter: [\"acme/{-9000000000000000000..9000000000000000000}\"]}\n").wantProblem(t, "sync.autodiscoverFilter[0]", "too large")
	newFixture(RoleController, minimalYAML+"sync: {autodiscoverFilter: [\"acme/{9223372036854775800..9223372036854775807}\"]}\n").mustLoad(t)
	newFixture(RoleController, minimalYAML+"repositoryRules: [{match: [\"acme/repo-{1..1001}\"]}]\n").wantProblem(t, "repositoryRules[0].match[0]", "too large")
}

// TestSkipSignatureVerificationNeedsDevMode (EE-038).
func TestSkipSignatureVerificationNeedsDevMode(t *testing.T) {
	f := newFixture(RoleWebhook, minimalYAML+"webhook: {skipSignatureVerification: true}\n")
	f.wantProblem(t, "webhook.skipSignatureVerification", "PLUMBLINE_DEV_MODE")
	f.env["PLUMBLINE_DEV_MODE"] = "true"
	if cfg := f.mustLoad(t); !cfg.Process.DevMode {
		t.Error("dev mode not read")
	}
}

// TestProcessVariables: the variables without a YAML key (Spec 9.3).
func TestProcessVariables(t *testing.T) {
	f := newFixture(RoleController, minimalYAML)
	f.env["PLUMBLINE_DISPATCH_ENABLED"] = "false"
	f.env["PLUMBLINE_LOG_LEVEL"] = "debug"
	f.env["PLUMBLINE_LOG_FORMAT"] = "text"
	cfg := f.mustLoad(t)
	p := cfg.Process
	if p.DispatchEnabled || p.LogLevel != "debug" || p.LogFormat != "text" || p.Role != RoleController || p.ConfigFile != configPath {
		t.Errorf("process = %+v", p)
	}
	if cfg.Location == nil || cfg.Location.String() != "UTC" {
		t.Errorf("location = %v", cfg.Location)
	}
	if r, err := ParseRole("depot-http"); err != nil || r != RoleDepotHTTP {
		t.Error("ParseRole")
	}
	if _, err := ParseRole(""); err == nil {
		t.Error("PLUMBLINE_ROLE is required")
	}
	if ConfigPath(func(string) string { return "" }) != DefaultConfigFile {
		t.Error("ConfigPath default")
	}
}
