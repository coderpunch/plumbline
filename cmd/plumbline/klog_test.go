package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"k8s.io/klog/v2"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestKlogThroughComponentLog: the client-go informers of the controller log
// through klog. Spec 10.6 rule 1: each role writes JSON lines to stdout
// through log/slog; rule 2: each line has role, version and replica; rule 5:
// a known secret value is replaced by **redacted**. A klog line thus goes
// through the component log of the role and nothing goes to stderr.
func TestKlogThroughComponentLog(t *testing.T) {
	secret := strings.Repeat("s3cr3t-", 6)
	cfg := &config.Config{Process: config.Process{LogLevel: "info", LogFormat: "json"}}
	cfg.Secrets.WebhookSecret = config.NewSecret(secret)

	// Catch what klog writes to the process stderr.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = w
	var stdout bytes.Buffer
	func() {
		defer func() { os.Stderr = oldStderr }()
		defer klog.ClearLogger()
		_, _ = componentLog(&stdout, config.RoleController, cfg, "replica-0")
		klog.Warningf("failed to list *v1.Pod: token %s is forbidden", secret)
		klog.ErrorS(errors.New("watch of "+secret+" closed"), "reflector error")
		klog.InfoS("informer started", "resource", "pods")
		klog.V(4).InfoS("a debug line below the level")
		klog.Flush()
	}()
	_ = w.Close()
	errOut, _ := io.ReadAll(r)
	if len(errOut) != 0 {
		t.Errorf("klog wrote to stderr (Spec 10.6 rule 1): %q", errOut)
	}

	out := stdout.String()
	if strings.Contains(out, secret) {
		t.Errorf("a klog line holds the secret value (Spec 10.6 rule 5): %s", out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3 (warning, error, info; no V(4) line):\n%s", len(lines), out)
	}
	for i, want := range []struct{ level, text string }{
		{"INFO", "failed to list *v1.Pod: token **redacted** is forbidden"},
		{"ERROR", "reflector error"},
		{"INFO", "informer started"},
	} {
		var m map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &m); err != nil {
			t.Fatalf("line %d is not JSON (Spec 10.6 rule 1): %q", i, lines[i])
		}
		if m["role"] != "controller" || m["version"] == nil || m["replica"] != "replica-0" {
			t.Errorf("line %d lacks role, version or replica (Spec 10.6 rule 2): %s", i, lines[i])
		}
		if m["level"] != want.level || !strings.Contains(m["msg"].(string), want.text) {
			t.Errorf("line %d = %s, want level %s and msg with %q", i, lines[i], want.level, want.text)
		}
	}
	if !strings.Contains(lines[1], "watch of **redacted** closed") {
		t.Errorf("the error of klog.ErrorS is not in the line or not redacted: %s", lines[1])
	}
}
