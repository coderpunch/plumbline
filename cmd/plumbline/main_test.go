package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
)

// syncBuffer is a bytes.Buffer for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// freePort returns a port that was free a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// clearEnv removes the Plumbline and libpq names of the test process, so
// that each case sets its own environment with t.Setenv.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if (strings.HasPrefix(name, "PLUMBLINE_") && !strings.HasPrefix(name, "PLUMBLINE_TEST_")) || strings.HasPrefix(name, "PG") ||
			strings.HasPrefix(name, "MEND_RNV_") {
			t.Setenv(name, "")
			_ = os.Unsetenv(name)
		}
	}
}

// roleEnv sets the environment of a role that passes the start checks:
// the configuration file, the secret files, PGSSLMODE and the ports.
func roleEnv(t *testing.T, role config.Role) (dir string, ports map[string]int) {
	t.Helper()
	clearEnv(t)
	dir = t.TempDir()
	ports = map[string]int{"http": freePort(t), "metrics": freePort(t), "jobapi": freePort(t)}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]string{
		"PLUMBLINE_ROLE":                        string(role),
		"PLUMBLINE_CONFIG_FILE":                 writeFile(t, dir, "config.yaml", "schemaVersion: 1\ngithub:\n  appId: 12345\n"),
		"PLUMBLINE_SERVER_PORT":                 strconv.Itoa(ports["http"]),
		"PLUMBLINE_SERVER_METRICS_PORT":         strconv.Itoa(ports["metrics"]),
		"PLUMBLINE_SERVER_JOB_API_PORT":         strconv.Itoa(ports["jobapi"]),
		"PGSSLMODE":                             "verify-full",
		"PLUMBLINE_WEBHOOK_SECRET_FILE":         writeFile(t, dir, "webhook", strings.Repeat("w", 40)+"\n"),
		"PLUMBLINE_DEPOT_HTTP_ADMIN_TOKEN_FILE": writeFile(t, dir, "depot", strings.Repeat("d", 40)+"\n"),
		"PLUMBLINE_VALKEY_ADMIN_PASSWORD_FILE":  writeFile(t, dir, "valkey", strings.Repeat("v", 40)+"\n"),
		"PLUMBLINE_GITHUB_APP_KEY_FILE":         writeFile(t, dir, "app.pem", rsaKeyPEM(t)),
	}
	certFile, keyFile := selfSigned(t, dir, key)
	set["PLUMBLINE_SERVER_JOB_API_CERT_FILE"] = certFile
	set["PLUMBLINE_SERVER_JOB_API_KEY_FILE"] = keyFile
	// The chart mounts the internal CA (Spec 11.8.5); depot.kv and depot.http
	// are on by default since M2, and the controller and the api read the CA
	// at the start. The self-signed certificate serves as the CA here.
	set["PLUMBLINE_SERVER_INTERNAL_CA_FILE"] = certFile
	for k, v := range set {
		t.Setenv(k, v)
	}
	return dir, ports
}

// runFor runs the binary with the process environment for at most d and
// returns its exit code and output.
func runFor(t *testing.T, d time.Duration, args ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	var stdout, stderr syncBuffer
	code := run(ctx, args, processEnv(), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestCommandLine: the commands and the exit codes of the binary.
func TestCommandLine(t *testing.T) {
	clearEnv(t)
	if code, out, _ := runFor(t, time.Second, "version"); code != exitOK || !strings.Contains(out, "plumbline dev") {
		t.Errorf("version: %d %q", code, out)
	}
	if code, out, _ := runFor(t, time.Second, "--help"); code != exitOK || !strings.Contains(out, "config check") {
		t.Errorf("help: %d %q", code, out)
	}
	if code, _, errOut := runFor(t, time.Second, "frobnicate"); code != exitUsage || !strings.Contains(errOut, "unknown command") {
		t.Errorf("an unknown command: %d %q", code, errOut)
	}
	if code, _, errOut := runFor(t, time.Second); code != exitFail || !strings.Contains(errOut, "PLUMBLINE_ROLE is required") {
		t.Errorf("no role: %d %q", code, errOut)
	}
	t.Setenv("PLUMBLINE_ROLE", "worker")
	if code, _, _ := runFor(t, time.Second); code != exitFail {
		t.Errorf("an unknown role: %d", code)
	}
	// depot-http is a role since M2 (Spec 2.2): it goes to the
	// configuration load of Spec 9.8 (here: no configuration file), not to
	// a refusal.
	t.Setenv("PLUMBLINE_ROLE", "depot-http")
	if code, _, errOut := runFor(t, time.Second); code != exitFail || strings.Contains(errOut, "milestone M2") ||
		!strings.Contains(errOut, "cannot read the configuration file") {
		t.Errorf("depot-http: %d %q", code, errOut)
	}

	// Spec 6.10 step 9 (M2 Q-12): `plumbline depot kv-keys` needs --domain
	// (exit 2), and without a configuration file it fails (exit 1).
	if code, _, errOut := runFor(t, time.Second, "depot", "kv-keys"); code != exitUsage || !strings.Contains(errOut, "--domain") {
		t.Errorf("depot kv-keys without --domain: %d %q", code, errOut)
	}
	if code, _, errOut := runFor(t, time.Second, "depot", "kv-keys", "--domain", "coderpunch"); code != exitFail ||
		!strings.Contains(errOut, "depot kv-keys:") {
		t.Errorf("depot kv-keys without a configuration: %d %q", code, errOut)
	}

	// Spec 9.8: config check without the secret files.
	dir := t.TempDir()
	good := writeFile(t, dir, "good.yaml", "schemaVersion: 1\ngithub:\n  appId: 1\n")
	bad := writeFile(t, dir, "bad.yaml", "schemaVersion: 2\nunknownKey: true\n")
	if code, out, _ := runFor(t, time.Second, "config", "check", "--file", good); code != exitOK || !strings.Contains(out, "ok") {
		t.Errorf("config check of a good file: %d %q", code, out)
	}
	code, _, errOut := runFor(t, time.Second, "config", "check", "--file", bad)
	if code != exitFail || !strings.Contains(errOut, "CHK-01") || !strings.Contains(errOut, "unknownKey") {
		t.Errorf("config check of a bad file: %d %q", code, errOut)
	}
	t.Setenv("PGPASSWORD", "x")
	if code, _, errOut := runFor(t, time.Second, "migrate"); code != exitFail || !strings.Contains(errOut, "PGPASSWORD") {
		t.Errorf("migrate with PGPASSWORD: %d %q", code, errOut)
	}
}

// TestSecretsAtStart is ST-04 (Spec 8.2, Spec 9.8 CHK-03 to CHK-05): each
// role refuses to start without its secret, with a secret shorter than 32
// bytes, and with abc123, renovate or renovate-api-secret. The report names
// the key.
func TestSecretsAtStart(t *testing.T) {
	cases := []struct {
		role  config.Role
		name  string
		env   string
		value *string // nil: the file does not exist
		want  string
	}{
		{config.RoleWebhook, "no webhook secret", "PLUMBLINE_WEBHOOK_SECRET_FILE", nil, "webhook.secretFile"},
		{config.RoleWebhook, "empty webhook secret", "PLUMBLINE_WEBHOOK_SECRET_FILE", ptr(""), "webhook.secretFile"},
		{config.RoleWebhook, "short webhook secret", "PLUMBLINE_WEBHOOK_SECRET_FILE", ptr(strings.Repeat("w", 31)), "32 bytes"},
		{config.RoleWebhook, "webhook secret renovate", "PLUMBLINE_WEBHOOK_SECRET_FILE", ptr("renovate"), "renovate"},
		{config.RoleAPI, "empty server secret", "PLUMBLINE_API_SERVER_SECRET_FILE", ptr(""), "api.serverSecretFile"},
		{config.RoleAPI, "short server secret", "PLUMBLINE_API_SERVER_SECRET_FILE", ptr("short-secret"), "api.serverSecretFile"},
		{config.RoleAPI, "server secret abc123", "PLUMBLINE_API_SERVER_SECRET_FILE", ptr("abc123"), "api.serverSecretFile"},
		{config.RoleAPI, "server secret renovate", "PLUMBLINE_API_SERVER_SECRET_FILE", ptr("renovate"), "api.serverSecretFile"},
		{config.RoleAPI, "server secret renovate-api-secret", "PLUMBLINE_API_SERVER_SECRET_FILE", ptr("renovate-api-secret"), "api.serverSecretFile"},
		{config.RoleAPI, "weak second line", "PLUMBLINE_API_SERVER_SECRET_FILE", ptr(strings.Repeat("a", 40) + "\nabc123"), "line 2"},
		{config.RoleAPI, "no depot-http admin token", "PLUMBLINE_DEPOT_HTTP_ADMIN_TOKEN_FILE", nil, "depot.http.adminTokenFile"},
		{config.RoleAPI, "short depot-http admin token", "PLUMBLINE_DEPOT_HTTP_ADMIN_TOKEN_FILE", ptr("short"), "depot.http.adminTokenFile"},
		{config.RoleController, "no App key", "PLUMBLINE_GITHUB_APP_KEY_FILE", nil, "github.appKeyFile"},
		{config.RoleController, "empty App key", "PLUMBLINE_GITHUB_APP_KEY_FILE", ptr(""), "github.appKeyFile"},
		{config.RoleController, "App key not PEM", "PLUMBLINE_GITHUB_APP_KEY_FILE", ptr("renovate"), "github.appKeyFile"},
		{config.RoleController, "no Valkey admin password", "PLUMBLINE_VALKEY_ADMIN_PASSWORD_FILE", nil, "depot.kv.adminPasswordFile"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := roleEnv(t, c.role)
			path := filepath.Join(dir, "secret-under-test")
			if c.value != nil {
				writeFile(t, dir, "secret-under-test", *c.value)
			}
			t.Setenv(c.env, path)
			code, stdout, stderr := runFor(t, 5*time.Second)
			if code != exitFail {
				t.Fatalf("exit %d, want %d\n%s\n%s", code, exitFail, stdout, stderr)
			}
			if !strings.Contains(stderr, c.want) || !strings.Contains(stderr, "invalid configuration") {
				t.Errorf("the report does not name %q:\n%s", c.want, stderr)
			}
			// The known defaults are public and the report names them.
			known := map[string]bool{"abc123": true, "renovate": true, "renovate-api-secret": true, "": true}
			if c.value != nil && !known[*c.value] && strings.Contains(stdout+stderr, *c.value) {
				t.Errorf("the report holds the secret value")
			}
		})
	}
}

func ptr(s string) *string { return &s }

// pgEnv points the libpq variables at the scratch database u as role, with
// a pgpass file (Spec 3.1.1, Spec 9.3: PGPASSFILE, never PGPASSWORD).
func pgEnv(t *testing.T, dir, u, role string) {
	t.Helper()
	parsed, err := url.Parse(dbtest.URLAs(t, u, role))
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := parsed.User.Password()
	host, port, _ := net.SplitHostPort(parsed.Host)
	db := strings.TrimPrefix(parsed.Path, "/")
	t.Setenv("PGHOST", host)
	t.Setenv("PGPORT", port)
	t.Setenv("PGDATABASE", db)
	t.Setenv("PGUSER", role)
	t.Setenv("PGPASSFILE", writeFile(t, dir, "pgpass", fmt.Sprintf("%s:%s:%s:%s:%s\n", host, port, db, role, pw)))
}

// TestDatabaseConnectionRules is IT-03 (Spec 3.1.1, Spec 9.3, CHK-17): each
// role starts with good PG* values; PGPASSWORD and a PGSSLMODE without
// verification stop the start of each role and of plumbline migrate, and so
// do a database that does not answer and a wrong password.
func TestDatabaseConnectionRules(t *testing.T) {
	u := dbtest.New(t)
	prev := startRetry
	startRetry = time.Second
	t.Cleanup(func() { startRetry = prev })

	for _, role := range []config.Role{config.RoleWebhook, config.RoleAPI, config.RoleController} {
		t.Run(string(role)+" PGPASSWORD", func(t *testing.T) {
			dir, _ := roleEnv(t, role)
			pgEnv(t, dir, u, "plumbline_"+string(role))
			t.Setenv("PGPASSWORD", "secret")
			code, _, stderr := runFor(t, 10*time.Second)
			if code != exitFail || !strings.Contains(stderr, "PGPASSWORD") {
				t.Errorf("exit %d: %s", code, stderr)
			}
		})
		for _, mode := range []string{"disable", "require", "prefer", ""} {
			t.Run(string(role)+" PGSSLMODE="+mode, func(t *testing.T) {
				dir, _ := roleEnv(t, role)
				pgEnv(t, dir, u, "plumbline_"+string(role))
				t.Setenv("PGSSLMODE", mode)
				code, _, stderr := runFor(t, 10*time.Second)
				if code != exitFail || !strings.Contains(stderr, "PGSSLMODE") {
					t.Errorf("exit %d: %s", code, stderr)
				}
			})
		}
	}

	// plumbline migrate connects as plumbline_migrate (Spec 3.1.1 table:
	// PGUSER plumbline_migrate; Spec 3.7.2: the same steps as the
	// controller), so the CHK-17 rule of Spec 9.3 applies to it too:
	// PGSSLMODE verify-full or verify-ca, except with PLUMBLINE_DEV_MODE=true,
	// and no PGPASSWORD, also when it is set but empty (IT-03).
	migrate := func(t *testing.T, set map[string]string, unset ...string) (int, string, string) {
		t.Helper()
		clearEnv(t)
		pgEnv(t, t.TempDir(), u, dbtest.RoleMigrate)
		for k, v := range set {
			t.Setenv(k, v)
		}
		for _, k := range unset {
			_ = os.Unsetenv(k)
		}
		return runFor(t, 20*time.Second, "migrate")
	}
	for _, mode := range []string{"disable", "require", "prefer", ""} {
		t.Run("migrate PGSSLMODE="+mode, func(t *testing.T) {
			code, _, stderr := migrate(t, map[string]string{"PGSSLMODE": mode})
			if code != exitFail || !strings.Contains(stderr, "CHK-17: must be verify-full or verify-ca") || !strings.Contains(stderr, "PGSSLMODE") {
				t.Errorf("exit %d: %s", code, stderr)
			}
		})
	}
	t.Run("migrate PGSSLMODE unset", func(t *testing.T) {
		code, _, stderr := migrate(t, nil, "PGSSLMODE")
		if code != exitFail || !strings.Contains(stderr, "PGSSLMODE") {
			t.Errorf("exit %d: %s", code, stderr)
		}
	})
	t.Run("migrate PGPASSWORD set but empty", func(t *testing.T) {
		code, _, stderr := migrate(t, map[string]string{"PGSSLMODE": "verify-full", "PGPASSWORD": ""})
		if code != exitFail || !strings.Contains(stderr, "PGPASSWORD") {
			t.Errorf("exit %d: %s", code, stderr)
		}
	})
	t.Run("migrate PLUMBLINE_DEV_MODE not a boolean", func(t *testing.T) {
		code, _, stderr := migrate(t, map[string]string{"PGSSLMODE": "disable", "PLUMBLINE_DEV_MODE": "yes"})
		if code != exitFail || !strings.Contains(stderr, "PLUMBLINE_DEV_MODE") || !strings.Contains(stderr, "PGSSLMODE") {
			t.Errorf("exit %d: %s", code, stderr)
		}
	})
	// verify-full passes the check and reaches the connection step (the
	// local test server has no certificate that verifies, so the
	// connection itself may fail; the check must not be the cause).
	t.Run("migrate PGSSLMODE=verify-full", func(t *testing.T) {
		_, _, stderr := migrate(t, map[string]string{"PGSSLMODE": "verify-full"})
		if strings.Contains(stderr, "invalid configuration") || strings.Contains(stderr, "CHK-17") {
			t.Errorf("the check refused verify-full: %s", stderr)
		}
	})
	t.Run("migrate dev mode", func(t *testing.T) {
		code, stdout, stderr := migrate(t, map[string]string{"PGSSLMODE": "disable", "PLUMBLINE_DEV_MODE": "true"})
		if code != exitOK || !strings.Contains(stdout, "schema version") {
			t.Errorf("exit %d: %s %s", code, stdout, stderr)
		}
	})

	// Bad values that pass the checks: the first connection fails for
	// startRetry, then the process exits (Spec 3.1.1).
	t.Run("database not reachable", func(t *testing.T) {
		dir, _ := roleEnv(t, config.RoleWebhook)
		pgEnv(t, dir, u, "plumbline_webhook")
		t.Setenv("PGPORT", strconv.Itoa(freePort(t)))
		t.Setenv("PGSSLMODE", "disable")
		t.Setenv("PLUMBLINE_DEV_MODE", "true")
		code, stdout, _ := runFor(t, 20*time.Second)
		if code != exitFail || !strings.Contains(stdout, "opening the database") {
			t.Errorf("exit %d: %s", code, stdout)
		}
	})
	t.Run("wrong password", func(t *testing.T) {
		dir, _ := roleEnv(t, config.RoleAPI)
		pgEnv(t, dir, u, "plumbline_api")
		t.Setenv("PGPASSFILE", writeFile(t, dir, "pgpass-bad", "*:*:*:plumbline_api:Wr0ngPassw0rdValue\n"))
		t.Setenv("PGSSLMODE", "disable")
		t.Setenv("PLUMBLINE_DEV_MODE", "true")
		code, stdout, _ := runFor(t, 20*time.Second)
		if code != exitFail || !strings.Contains(stdout, "password authentication failed") || strings.Contains(stdout, "Wr0ngPassw0rdValue") {
			t.Errorf("exit %d: %s", code, stdout)
		}
	})

	// Good values: the role starts, connects as its own role with
	// application_name plumbline-<role>, gets ready and stops with 0 at the
	// end of the context (the test stands in for SIGTERM).
	for _, role := range []config.Role{config.RoleWebhook, config.RoleAPI} {
		t.Run(string(role)+" good values", func(t *testing.T) {
			dir, ports := roleEnv(t, role)
			pgEnv(t, dir, u, "plumbline_"+string(role))
			t.Setenv("PGSSLMODE", "disable")
			t.Setenv("PLUMBLINE_DEV_MODE", "true")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var stdout, stderr syncBuffer
			done := make(chan int, 1)
			go func() { done <- run(ctx, nil, processEnv(), &stdout, &stderr) }()
			probe := fmt.Sprintf("http://127.0.0.1:%d/readyz", ports["http"])
			deadline := time.Now().Add(20 * time.Second)
			for {
				resp, err := http.Get(probe)
				if err == nil {
					b, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode == 200 && string(b) == "ready" {
						break
					}
				}
				select {
				case code := <-done:
					t.Fatalf("exit %d before ready:\n%s\n%s", code, stdout.String(), stderr.String())
				default:
				}
				if time.Now().After(deadline) {
					t.Fatalf("not ready:\n%s", stdout.String())
				}
				time.Sleep(100 * time.Millisecond)
			}
			admin := dbtest.Conn(t, u)
			var n int
			if err := admin.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity
 WHERE datname = current_database() AND usename = $1 AND application_name = $2`,
				"plumbline_"+string(role), "plumbline-"+string(role)).Scan(&n); err != nil || n == 0 {
				t.Errorf("no connection as plumbline_%s with application_name plumbline-%s: %d %v", role, role, n, err)
			}
			cancel()
			select {
			case code := <-done:
				if code != exitOK {
					t.Errorf("exit %d after the stop:\n%s", code, stdout.String())
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the role did not stop")
			}
			if !strings.Contains(stdout.String(), `"msg":"stopped"`) {
				t.Errorf("no stop line:\n%s", stdout.String())
			}
			if strings.Contains(stdout.String(), strings.Repeat("w", 40)) || strings.Contains(stdout.String(), strings.Repeat("d", 40)) {
				t.Error("a secret value reached the log")
			}
		})
	}
}

func rsaKeyPEM(t *testing.T) string {
	t.Helper()
	k, err := rsaKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func selfSigned(t *testing.T, dir string, key *ecdsa.PrivateKey) (string, string) {
	t.Helper()
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "plumbline-api"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return writeFile(t, dir, "tls.crt", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))),
		writeFile(t, dir, "tls.key", string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})))
}

var (
	rsaOnce sync.Once
	rsaPEM  string
	rsaErr  error
)

// rsaKey returns one PKCS#1 RSA key for the App key file (github.appKeyFile).
func rsaKey() (string, error) {
	rsaOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			rsaErr = err
			return
		}
		rsaPEM = string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	})
	return rsaPEM, rsaErr
}

// TestDepotHTTPServe is Spec 2.2 and Spec 6.6: PLUMBLINE_ROLE=depot-http
// starts the depot-http role without a database (Spec 9.1); /readyz of
// port 9090 and of the mirror port 8443 become 200; the end of the context
// (the test stands in for SIGTERM) stops it with exit code 0; no secret
// value reaches the log.
func TestDepotHTTPServe(t *testing.T) {
	dir, ports := roleEnv(t, config.RoleDepotHTTP)
	mirror, admin := freePort(t), freePort(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := selfSigned(t, t.TempDir(), key)
	for k, v := range map[string]string{
		"PLUMBLINE_DEPOT_HTTP_MIRROR_PORT":   strconv.Itoa(mirror),
		"PLUMBLINE_DEPOT_HTTP_ADMIN_PORT":    strconv.Itoa(admin),
		"PLUMBLINE_DEPOT_HTTP_TLS_CERT_FILE": certFile,
		"PLUMBLINE_DEPOT_HTTP_TLS_KEY_FILE":  keyFile,
		"PLUMBLINE_DEPOT_HTTP_CACHE_DIR":     filepath.Join(dir, "cache"),
		"PLUMBLINE_SERVER_SHUTDOWN_GRACE":    "2s",
	} {
		t.Setenv(k, v)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() { done <- run(ctx, nil, processEnv(), &stdout, &stderr) }()
	insecure := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the test certificate is self-signed
	}}
	defer insecure.CloseIdleConnections()
	probes := []string{fmt.Sprintf("http://127.0.0.1:%d/readyz", ports["metrics"]), fmt.Sprintf("https://127.0.0.1:%d/readyz", mirror)}
	deadline := time.Now().Add(20 * time.Second)
	for _, probe := range probes {
		for {
			resp, err := insecure.Get(probe)
			if err == nil {
				b, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode == 200 && string(b) == "ready" {
					break
				}
			}
			select {
			case code := <-done:
				t.Fatalf("exit %d before ready:\n%s\n%s", code, stdout.String(), stderr.String())
			default:
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s not ready:\n%s", probe, stdout.String())
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	cancel()
	select {
	case code := <-done:
		if code != exitOK {
			t.Errorf("exit %d after the stop:\n%s", code, stdout.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("depot-http did not stop")
	}
	if strings.Contains(stdout.String(), strings.Repeat("d", 40)) {
		t.Error("the admin token reached the log")
	}
}
