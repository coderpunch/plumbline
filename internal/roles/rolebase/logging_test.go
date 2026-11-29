package rolebase

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestComponentLogFields is UT-09 (Spec 10.6 rule 2): each line is JSON with
// time in UTC, level, msg, role, version and replica; the default level is
// info.
func TestComponentLogFields(t *testing.T) {
	var buf bytes.Buffer
	log := NewLogger(&buf, LogOptions{Role: config.RoleController, Version: "1.2.3", Replica: "plumbline-controller-0"})
	log.Debug("hidden")
	log.Info("lease taken", "lease_epoch", 7)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("%d lines, want 1 (debug is below the default level info): %s", len(lines), buf.String())
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	want := map[string]any{"level": "INFO", "msg": "lease taken", "role": "controller", "version": "1.2.3",
		"replica": "plumbline-controller-0", "lease_epoch": float64(7)}
	for k, v := range want {
		if rec[k] != v {
			t.Errorf("%s = %v, want %v", k, rec[k], v)
		}
	}
	ts, _ := rec["time"].(string)
	tm, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil || !strings.HasSuffix(ts, "Z") || tm.Location() != time.UTC {
		t.Errorf("time %q is not UTC", ts)
	}

	buf.Reset()
	NewLogger(&buf, LogOptions{Role: config.RoleAPI, Level: "debug", Format: "text"}).Debug("shown")
	if !strings.Contains(buf.String(), "msg=shown") || !strings.Contains(buf.String(), "role=api") {
		t.Errorf("text format at debug: %q", buf.String())
	}
	for in, want := range map[string]string{"debug": "DEBUG", "warn": "WARN", "error": "ERROR", "": "INFO", "x": "INFO"} {
		if got := ParseLevel(in).String(); got != want {
			t.Errorf("ParseLevel(%q) = %s", in, got)
		}
	}
}

// TestRedaction is UT-09 (Spec 10.6 rule 5): the log handler replaces the
// exact bytes of each known secret with **redacted**, also in the JSON
// escaped form, in an error value and in a nested attribute; a value of
// fewer than 8 bytes is not a secret.
func TestRedaction(t *testing.T) {
	var buf bytes.Buffer
	secret := "s3cr3t-webhook-value-0123456789abcdef"
	quoted := `pa"ss\word-with-quotes`
	w := NewRedactWriter(&buf, secret, quoted, "short")
	log := NewLogger(w, LogOptions{Role: config.RoleWebhook})
	log.Info("delivery", "header", "sha256="+secret)
	log.Error("db", "error", errors.New("auth failed for "+quoted))
	log.Info("nested", "obj", map[string]string{"k": secret + secret})
	log.Info("not secret", "v", "short")
	out := buf.String()
	if strings.Contains(out, secret) || strings.Contains(out, "word-with-quotes") {
		t.Errorf("a secret reached the log: %s", out)
	}
	if n := strings.Count(out, Redacted); n != 4 {
		t.Errorf("%d replacements, want 4: %s", n, out)
	}
	if !strings.Contains(out, `"v":"short"`) {
		t.Errorf("a value under 8 bytes was replaced: %s", out)
	}
	// Each line stays valid JSON.
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if !json.Valid([]byte(l)) {
			t.Errorf("not JSON after the redaction: %s", l)
		}
	}
}

// TestSecretValues: the known secrets are the secret files of the role
// (each line of a file with two lines) and the tenant values of the
// controller (Spec 10.6 rule 5).
func TestSecretValues(t *testing.T) {
	s := config.Secrets{
		APIServerSecret: config.NewSecret("line-one-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\nline-two-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"),
		WebhookSecret:   config.NewSecret("webhook-secret-cccccccccccccccccccccccccc"),
		Tenants: map[string]*config.TenantSecrets{"t": {
			HostRules: []config.HostRule{{Token: "tenant-token-1"}},
			Secrets:   map[string]string{"NPM": "tenant-secret-2"},
			JobEnv:    []config.EnvLine{{Name: "X", Value: config.NewSecret("tenant-env-3")}},
			Npmrc:     config.NewSecret("tenant-npmrc-4"),
		}},
		RuleHostRules: map[int][]config.HostRule{0: {{Password: "rule-password-5"}}},
	}
	got := strings.Join(SecretValues(s), "|")
	for _, want := range []string{"line-one-a", "line-two-b", "webhook-secret-c", "tenant-token-1", "tenant-secret-2",
		"tenant-env-3", "tenant-npmrc-4", "rule-password-5"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s is not a known secret", want)
		}
	}
}
