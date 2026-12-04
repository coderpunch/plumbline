package rolebase

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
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

// TestSecretValuesHTTPSPrivateKey: Spec 10.6 rule 5 (the secret files of
// the role are known secrets) and Spec 9.8 CHK-21 (each host-rule token,
// password and httpsPrivateKey is a tenant secret): the client TLS key of a
// tenant host rule and of a repository-rule host rule is redacted, as the
// whole value and as each of its lines (the split of the job redact key).
func TestSecretValuesHTTPSPrivateKey(t *testing.T) {
	tenantKey := "-----BEGIN PRIVATE KEY-----\r\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7tenant\r\nAbCdEfGhIjKlMn==\r\n-----END PRIVATE KEY-----\r\n"
	ruleKey := "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIBrulekeyrulekeyrulekeyrulekeyrulekeyruleke\n-----END EC PRIVATE KEY-----"
	s := config.Secrets{
		Tenants: map[string]*config.TenantSecrets{"t": {
			HostRules: []config.HostRule{{HTTPSPrivateKey: tenantKey}},
		}},
		RuleHostRules: map[int][]config.HostRule{0: {{HTTPSPrivateKey: ruleKey}}},
	}
	var buf bytes.Buffer
	w := NewRedactWriter(&buf, SecretValues(s)...)
	log := NewLogger(w, LogOptions{Role: config.RoleController})
	log.Info("whole", "tenant", tenantKey, "rule", ruleKey)
	log.Error("line", "error", errors.New("bad key line AbCdEfGhIjKlMn== near MHcCAQEEIBrulekeyrulekeyrulekeyrulekeyrulekeyruleke"))
	out := buf.String()
	for _, leak := range []string{"MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7tenant", "AbCdEfGhIjKlMn==", "MHcCAQEEIBrulekey"} {
		if strings.Contains(out, leak) {
			t.Errorf("a line of an httpsPrivateKey reached the log (%s): %s", leak, out)
		}
	}
	if n := strings.Count(out, Redacted); n != 4 {
		t.Errorf("%d replacements, want 4: %s", n, out)
	}
	got := SecretValues(s)
	for _, want := range []string{tenantKey, "AbCdEfGhIjKlMn==", "-----END PRIVATE KEY-----", ruleKey, "-----BEGIN EC PRIVATE KEY-----"} {
		if !slices.Contains(got, want) {
			t.Errorf("%q is not a known secret", want)
		}
	}
	for _, v := range got {
		if v == "" || strings.HasSuffix(v, "\r") && !strings.Contains(v, "\n") {
			t.Errorf("SecretValues holds %q: an empty line or a line with a trailing CR", v)
		}
	}
}

// TestRedactFor: a secret of AddFor is redacted until its time ends, then
// the writer forgets it; a secret of Add stays (Spec 10.6 rule 5, D-8).
func TestRedactFor(t *testing.T) {
	var buf bytes.Buffer
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	w := NewRedactWriter(&buf, "permanent-secret-0123456789")
	w.now = func() time.Time { return now }
	w.AddFor(time.Hour, "ghs_job-token-aaaaaaaaaaaaaaaa", "short")
	w.AddFor(time.Hour, "permanent-secret-0123456789") // stays permanent
	line := func(s string) string {
		buf.Reset()
		if _, err := w.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	if got := line("tok=ghs_job-token-aaaaaaaaaaaaaaaa p=permanent-secret-0123456789"); got != "tok="+Redacted+" p="+Redacted {
		t.Errorf("inside the time: %q", got)
	}
	now = now.Add(59 * time.Minute)
	w.AddFor(30*time.Minute, "ghs_job-token-aaaaaaaaaaaaaaaa") // a longer time wins
	now = now.Add(29 * time.Minute)
	if got := line("tok=ghs_job-token-aaaaaaaaaaaaaaaa"); got != "tok="+Redacted {
		t.Errorf("after the extension: %q", got)
	}
	now = now.Add(time.Minute)
	if got := line("tok=ghs_job-token-aaaaaaaaaaaaaaaa"); got != "tok=ghs_job-token-aaaaaaaaaaaaaaaa" {
		t.Errorf("after the time: %q", got)
	}
	w.AddFor(time.Minute, "another-token-bbbbbbbbbbbbbbbb")
	w.mu.RLock()
	n := len(w.secrets)
	w.mu.RUnlock()
	if n != 2 { // the permanent secret and the new token; the old token is gone
		t.Errorf("%d forms kept, want 2", n)
	}
	if got := line("p=permanent-secret-0123456789"); got != "p="+Redacted {
		t.Errorf("the permanent secret: %q", got)
	}
}

// TestRedactionHTMLAndQuote: Spec 10.6 rule 5: the handler replaces the
// exact bytes of each known secret in the form that the log line holds. A
// secret with both a JSON-escaped character (") and an HTML character (<,
// &) is written by the slog JSON handler without HTML escaping, and by the
// text handler in the strconv.Quote form; both forms are redacted.
func TestRedactionHTMLAndQuote(t *testing.T) {
	for _, secret := range []string{`Ab<cd"ef12`, `pa<ss"word&x`, "tab\there&<>\"9", "ctl\x01<value\"x"} {
		for _, format := range []string{"json", "text"} {
			var buf bytes.Buffer
			log := NewLogger(NewRedactWriter(&buf, secret), LogOptions{Role: config.RoleController, Format: format})
			log.Error("driver", "error", errors.New("auth failed for "+secret))
			log.Info("attr", "v", secret)
			out := buf.String()
			if n := strings.Count(out, Redacted); n != 2 {
				t.Errorf("%s %q: %d replacements, want 2: %s", format, secret, n, out)
			}
			for _, part := range []string{"cd", "ss", "here", "value"} {
				if strings.Contains(secret, part) && strings.Contains(out, part) {
					t.Errorf("%s %q: part of the secret reached the log: %s", format, secret, out)
				}
			}
		}
	}
}
