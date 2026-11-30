package roles_test

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/roles"
	"github.com/coderpunch/plumbline/internal/store"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// stillNotReady checks that url answers 503 "not ready" during d and that
// the role keeps running.
func stillNotReady(t *testing.T, r *running, url string, d time.Duration) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if c, b, _ := get(t, url); c != http.StatusServiceUnavailable || b != "not ready" {
			t.Fatalf("GET %s: %d %q, want 503 \"not ready\"", url, c, b)
		}
		select {
		case err := <-r.done:
			r.done <- err
			t.Fatalf("the role stopped while it waited: %v", err)
		default:
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestAPINotReadyWithoutJobAPICertificate: Spec 7.10 ("plumbline-api is
// also not ready if the certificate of port 8444 did not load") and UT-19.
// The role starts on a migrated database with a job API certificate file
// that does not exist: /readyz answers 503 "not ready" after the start.
// When cert-manager writes the certificate pair, the role loads it and gets
// ready (Spec 11.8.5).
func TestAPINotReadyWithoutJobAPICertificate(t *testing.T) {
	u := dbtest.New(t)
	f := newFixture(t, "")
	goodCert, goodKey := f.env["PLUMBLINE_SERVER_JOB_API_CERT_FILE"], f.env["PLUMBLINE_SERVER_JOB_API_KEY_FILE"]
	certDir := filepath.Join(f.dir, "job-api-tls")
	if err := os.Mkdir(certDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.env["PLUMBLINE_SERVER_JOB_API_CERT_FILE"] = filepath.Join(certDir, "tls.crt")
	f.env["PLUMBLINE_SERVER_JOB_API_KEY_FILE"] = filepath.Join(certDir, "tls.key")
	r := start(t, config.RoleAPI, roles.Deps{Config: f.load(t, config.RoleAPI), OpenPool: openAs(u, dbtest.RoleAPI, t)},
		"api", "metrics", "job-api")
	// Port 8444 is bound only after the schema wait and the start of the
	// API handler, so the role is fully started here.
	stillNotReady(t, r, r.url("api", "/readyz"), 3*time.Second)

	for src, dst := range map[string]string{goodCert: "tls.crt", goodKey: "tls.key"} {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(certDir, dst), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	waitBody(t, r.url("api", "/readyz"), http.StatusOK, "ready")
}

// TestRolesWaitForSchema: Spec 3.7.2 ("plumbline-api and plumbline-webhook
// never migrate. They wait, with /readyz false, until the schema is new
// enough") and UT-19. Both roles start on a database without the schema:
// /readyz answers 503 "not ready" while they wait, and they keep running.
// After the migrations, both get ready, and the webhook role accepts a
// delivery.
func TestRolesWaitForSchema(t *testing.T) {
	u := dbtest.NewEmpty(t)
	f := newFixture(t, "")
	webhook := start(t, config.RoleWebhook, roles.Deps{Config: f.load(t, config.RoleWebhook), OpenPool: openAs(u, dbtest.RoleWebhook, t)},
		"api", "metrics")
	api := start(t, config.RoleAPI, roles.Deps{Config: f.load(t, config.RoleAPI), OpenPool: openAs(u, dbtest.RoleAPI, t)},
		"api", "metrics")
	// Longer than one poll of the schema wait (rolebase.SchemaWaitPoll).
	end := time.Now().Add(6 * time.Second)
	for time.Now().Before(end) {
		stillNotReady(t, webhook, webhook.url("api", "/readyz"), 500*time.Millisecond)
		stillNotReady(t, api, api.url("api", "/readyz"), 500*time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := store.Migrate(ctx, dbtest.URLAs(t, u, dbtest.RoleMigrate), "test"); err != nil {
		t.Fatal(err)
	}
	waitBody(t, webhook.url("api", "/readyz"), http.StatusOK, "ready")
	waitBody(t, api.url("api", "/readyz"), http.StatusOK, "ready")

	body := []byte(`{"zen":"ok","hook_id":1}`)
	req := ghfake.SignedWebhook(t, webhook.url("api", "/webhook"), []byte(webhookSecret), "ping", "d-schema", body)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Errorf("POST /webhook after the migrations: %d, want 202", resp.StatusCode)
	}
}

// TestAPILogStoreDirNotWritable: Spec 3.5 and Spec 9.2 (the type filesystem
// needs a writable logStore.filesystem.dir). The environment wins over the
// YAML file (Spec 9.1), so the chart may not see the store: the api role
// stops its start with a message that names the key.
func TestAPILogStoreDirNotWritable(t *testing.T) {
	f := newFixture(t, "")
	file := filepath.Join(f.dir, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env["PLUMBLINE_LOG_STORE"] = "filesystem"
	f.env["PLUMBLINE_LOG_HISTORY_DIR"] = filepath.Join(file, "logs")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := roles.Run(ctx, config.RoleAPI, roles.Deps{Config: f.load(t, config.RoleAPI),
		OpenPool: openAs(dbtest.New(t), dbtest.RoleAPI, t), Log: slog.New(slog.DiscardHandler),
		Addr: func(string, int) string { return "127.0.0.1:0" }})
	if err == nil || !strings.Contains(err.Error(), "logStore.filesystem.dir") {
		t.Fatalf("Run: %v, want the error of logStore.filesystem.dir", err)
	}
}
