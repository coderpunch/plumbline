package runner

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/registry"
)

var silent = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestMergeHostRulesAppendsToUserRules(t *testing.T) {
	extra := []registry.HostRule{{MatchHost: "reg.azurecr.io", Username: "u", Password: "p"}}
	merged := MergeHostRules(`[{"matchHost":"npm.corp.io","token":"t"}]`, extra, silent)

	var rules []map[string]any
	if err := json.Unmarshal([]byte(merged), &rules); err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 || rules[0]["matchHost"] != "npm.corp.io" || rules[1]["matchHost"] != "reg.azurecr.io" {
		t.Errorf("merged = %s", merged)
	}
	if _, hasHostType := rules[1]["hostType"]; hasHostType {
		t.Error("ACR rules must not set hostType (must cover docker AND oci helm)")
	}
}

func TestMergeHostRulesIgnoresInvalidUserJSON(t *testing.T) {
	extra := []registry.HostRule{{MatchHost: "reg.azurecr.io", Username: "u", Password: "p"}}
	for _, bad := range []string{"not-json", `{"an":"object"}`, ""} {
		var rules []map[string]any
		if err := json.Unmarshal([]byte(MergeHostRules(bad, extra, silent)), &rules); err != nil {
			t.Fatal(err)
		}
		if len(rules) != 1 || rules[0]["matchHost"] != "reg.azurecr.io" {
			t.Errorf("for input %q got %v", bad, rules)
		}
	}
}

func TestShutdownIsSticky(t *testing.T) {
	dir := t.TempDir()
	stub := dir + "/renovate-stub.sh"
	if err := os.WriteFile(stub, []byte("#!/usr/bin/env bash\nsleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := New(&config.Config{RenovateBinary: stub}, nil, nil, []string{}, silent)

	r.Shutdown()
	start := time.Now()
	err := r.spawn(map[string]string{}, silent)
	if err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("spawn after Shutdown should refuse, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("spawn after Shutdown ran the process (%s elapsed)", elapsed)
	}
}

func TestEnvRoundTrip(t *testing.T) {
	m := envToMap([]string{"A=1", "B=x=y", "MALFORMED"})
	if m["A"] != "1" || m["B"] != "x=y" {
		t.Errorf("envToMap: %v", m)
	}
	if _, ok := m["MALFORMED"]; ok {
		t.Error("malformed entry kept")
	}
	back := envToMap(mapToEnv(m))
	if back["A"] != "1" || back["B"] != "x=y" {
		t.Errorf("round trip: %v", back)
	}
}

func TestStaticHostRulesUsernameLessBecomesToken(t *testing.T) {
	rules := staticHostRules([]config.RegistryCredential{
		{Host: "ghcr.io", Username: "bot", Password: "p1"},
		{Host: "corp.io", Password: "p2", HostType: "docker"},
	})
	if len(rules) != 2 {
		t.Fatalf("rules = %+v", rules)
	}
	if rules[0].Username != "bot" || rules[0].Password != "p1" || rules[0].Token != "" {
		t.Errorf("basic-auth rule = %+v", rules[0])
	}
	// Renovate's docker auth ignores password-only rules; a username-less
	// credential must be sent as a bearer token instead.
	if rules[1].Token != "p2" || rules[1].Password != "" || rules[1].Username != "" || rules[1].HostType != "docker" {
		t.Errorf("token rule = %+v", rules[1])
	}
}
