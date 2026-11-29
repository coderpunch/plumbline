// End-to-end test: fake GitHub API + fake Entra ID + fake ACR + a stub
// `renovate` binary that records its environment. Signed webhooks go through
// the real HTTP handler and produce real (stubbed) renovate invocations.
package app_test

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"renovate-orchestrator/internal/acr"
	"renovate-orchestrator/internal/app"
	"renovate-orchestrator/internal/config"
	"renovate-orchestrator/internal/dbtest"
	"renovate-orchestrator/internal/httpserver"
	"renovate-orchestrator/internal/pgqueue"
	"renovate-orchestrator/internal/store"
)

const webhookSecret = "e2e-webhook-secret"

type fixture struct {
	t          *testing.T
	app        *app.App
	server     *httptest.Server
	captureDir string
	githubURL  string
}

func newRSAKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemStr := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return key, pemStr
}

func verifyAppJWT(pub *rsa.PublicKey, authHeader string) bool {
	token := strings.TrimPrefix(authHeader, "Bearer ")
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig) == nil
}

func startFakeGitHub(t *testing.T, pub *rsa.PublicKey) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	respond := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		if !verifyAppJWT(pub, r.Header.Get("Authorization")) {
			respond(w, 401, map[string]string{"message": "bad JWT"})
			return
		}
		respond(w, 200, map[string]any{"id": 12345, "slug": "test-renovate"})
	})
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			respond(w, 200, []map[string]any{{"id": 101, "suspended_at": nil}})
		} else {
			respond(w, 200, []map[string]any{})
		}
	})
	mux.HandleFunc("POST /app/installations/101/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		if !verifyAppJWT(pub, r.Header.Get("Authorization")) {
			respond(w, 401, map[string]string{"message": "bad JWT"})
			return
		}
		respond(w, 201, map[string]any{
			"token":      "ghs_e2e_installation_token",
			"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
		})
	})
	mux.HandleFunc("GET /repos/acme/app/installation", func(w http.ResponseWriter, _ *http.Request) {
		respond(w, 200, map[string]any{"id": 101})
	})
	// Bot user lookup (loop prevention): requires an installation token, not
	// the app JWT.
	mux.HandleFunc("GET /users/test-renovate[bot]", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_e2e_installation_token" {
			respond(w, 401, map[string]string{"message": "installation token required"})
			return
		}
		respond(w, 200, map[string]any{"id": 777, "login": "test-renovate[bot]", "type": "Bot"})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		respond(w, 404, map[string]string{"message": "no fake for " + r.Method + " " + r.URL.Path})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func startFakeAzure(t *testing.T, federatedToken string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	respond := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	// Entra ID token endpoint
	mux.HandleFunc("POST /e2e-tenant/oauth2/v2.0/token", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		if form.Get("client_assertion") != federatedToken ||
			form.Get("client_assertion_type") != "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" ||
			form.Get("grant_type") != "client_credentials" ||
			form.Get("scope") != "https://containerregistry.azure.net/.default" {
			respond(w, 400, map[string]string{"error": "bad token request: " + string(body)})
			return
		}
		respond(w, 200, map[string]any{"access_token": "e2e-aad-token", "expires_in": 3600})
	})
	// ACR /oauth2/exchange (shared by both fake registries; service param differs)
	mux.HandleFunc("POST /oauth2/exchange", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		if form.Get("grant_type") != "access_token" || form.Get("access_token") != "e2e-aad-token" || form.Get("tenant") != "e2e-tenant" {
			respond(w, 400, map[string]string{"error": "bad exchange: " + string(body)})
			return
		}
		respond(w, 200, map[string]string{"refresh_token": "acr-refresh-for-" + form.Get("service")})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// acrRewriteTransport redirects https://reg[12].azurecr.io/... to the fake
// ACR server (plain HTTP on localhost).
type acrRewriteTransport struct {
	fakeACR *url.URL
	base    http.RoundTripper
}

var acrHostRe = regexp.MustCompile(`^reg[12]\.azurecr\.io$`)

func (t *acrRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if acrHostRe.MatchString(req.URL.Host) {
		clone := req.Clone(req.Context())
		clone.URL.Scheme = t.fakeACR.Scheme
		clone.URL.Host = t.fakeACR.Host
		clone.Host = t.fakeACR.Host
		return t.base.RoundTrip(clone)
	}
	return t.base.RoundTrip(req)
}

func setup(t *testing.T) *fixture { return setupWith(t, "", nil) }

// setupDB is setup with real PostgreSQL job persistence (skipped without
// TEST_DATABASE_URL).
func setupDB(t *testing.T) *fixture {
	t.Helper()
	return setupWith(t, dbtest.New(t), nil)
}

func setupWith(t *testing.T, dbURL string, extraEnv map[string]string) *fixture {
	t.Helper()
	workDir := t.TempDir()
	captureDir := filepath.Join(workDir, "captures")
	if err := os.MkdirAll(captureDir, 0o755); err != nil {
		t.Fatal(err)
	}

	fedTokenFile := filepath.Join(workDir, "federated-token")
	if err := os.WriteFile(fedTokenFile, []byte("e2e-federated-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Stub renovate binary: records the interesting env (including vars that
	// must have been scrubbed, so their absence is assertable) and exits 0.
	stub := filepath.Join(workDir, "renovate-stub.sh")
	script := fmt.Sprintf("#!/usr/bin/env bash\nenv | grep -E '^(RENOVATE_|LOG_|REGISTRY_|PG|DATABASE_)' | sort > %q/run-$(date +%%s%%N).env\n", captureDir)
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	key, keyPEM := newRSAKey(t)
	github := startFakeGitHub(t, &key.PublicKey)
	azure := startFakeAzure(t, "e2e-federated-token")

	envMap := map[string]string{
		"GITHUB_APP_ID":              "12345",
		"GITHUB_APP_PRIVATE_KEY":     keyPEM,
		"GITHUB_API_URL":             github.URL,
		"GITHUB_WEBHOOK_SECRET":      webhookSecret,
		"ACR_REGISTRIES":             "reg1.azurecr.io,reg2.azurecr.io",
		"AZURE_CLIENT_ID":            "e2e-client",
		"AZURE_TENANT_ID":            "e2e-tenant",
		"AZURE_FEDERATED_TOKEN_FILE": fedTokenFile,
		"AZURE_AUTHORITY_HOST":       azure.URL,
		"RENOVATE_BINARY":            stub,
		"RENOVATE_BASE_DIR":          filepath.Join(workDir, "renovate-base"),
		"WORKER_CONCURRENCY":         "2",
		// Static basic-credential registries alongside the ACR ones.
		"REGISTRY_1_HOST":      "ghcr.io",
		"REGISTRY_1_USERNAME":  "bot",
		"REGISTRY_1_PASSWORD":  "ghcr-secret",
		"REGISTRY_3_HOST":      "registry.corp.io",
		"REGISTRY_3_PASSWORD":  "corp-secret",
		"REGISTRY_3_HOST_TYPE": "docker",
	}
	if dbURL != "" {
		envMap["DATABASE_URL"] = dbURL
	}
	for k, v := range extraEnv {
		envMap[k] = v
	}
	cfg, err := config.Load(func(k string) string { return envMap[k] })
	if err != nil {
		t.Fatal(err)
	}

	fakeACRURL, _ := url.Parse(azure.URL)
	a := app.New(cfg, app.Options{
		HTTPClient: &http.Client{Transport: &acrRewriteTransport{fakeACR: fakeACRURL, base: http.DefaultTransport}},
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		// Hermetic child env, seeded with credentials the runner MUST scrub
		// and user hostRules the runner MUST merge (not replace).
		BaseEnv: []string{
			"PATH=" + os.Getenv("PATH"),
			`RENOVATE_HOST_RULES=[{"matchHost":"npm.corp.io","token":"user-token"}]`,
			"REGISTRY_1_PASSWORD=ghcr-secret",
			"PGPASSWORD=db-secret",
			"DATABASE_URL=postgres://u:p@db/x",
		},
		PGQueue: pgqueue.Options{Poll: 20 * time.Millisecond, Heartbeat: 50 * time.Millisecond},
	})
	if err := a.Init(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(httpserver.Handler(a))
	t.Cleanup(server.Close)

	return &fixture{t: t, app: a, server: server, captureDir: captureDir, githubURL: github.URL}
}

func (f *fixture) signedWebhook(event string, payload map[string]any) *http.Response {
	f.t.Helper()
	body, _ := json.Marshal(payload)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(body)
	req, _ := http.NewRequest(http.MethodPost, f.server.URL+"/webhook", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", "e2e-delivery")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	return resp
}

func (f *fixture) waitForRuns(n int) []map[string]string {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(f.captureDir)
		if err == nil && len(entries) >= n {
			var runs []map[string]string
			for _, e := range entries {
				data, err := os.ReadFile(filepath.Join(f.captureDir, e.Name()))
				if err != nil {
					f.t.Fatal(err)
				}
				env := map[string]string{}
				for _, line := range strings.Split(string(data), "\n") {
					if k, v, ok := strings.Cut(line, "="); ok {
						env[k] = v
					}
				}
				runs = append(runs, env)
			}
			return runs
		}
		time.Sleep(25 * time.Millisecond)
	}
	f.t.Fatalf("timed out waiting for %d captured renovate run(s)", n)
	return nil
}

func prPayload(sender string) map[string]any {
	return map[string]any{
		"action":       "synchronize",
		"sender":       map[string]any{"login": sender},
		"repository":   map[string]any{"full_name": "acme/app", "default_branch": "main"},
		"installation": map[string]any{"id": 101},
		"pull_request": map[string]any{"merged": false},
	}
}

func TestE2EHealthAndReadiness(t *testing.T) {
	f := setup(t)
	for path, want := range map[string]int{"/healthz": 200, "/readyz": 200} {
		resp, err := http.Get(f.server.URL + path)
		if err != nil || resp.StatusCode != want {
			t.Errorf("GET %s = %v, %v; want %d", path, resp.StatusCode, err, want)
		}
	}
}

func TestE2EInvalidSignatureRejected(t *testing.T) {
	f := setup(t)
	body := `{"action":"synchronize"}`
	req, _ := http.NewRequest(http.MethodPost, f.server.URL+"/webhook", strings.NewReader(body))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-Hub-Signature-256", "sha256="+strings.Repeat("ab", 32))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}

func TestE2EPullRequestWebhookRunsRenovate(t *testing.T) {
	f := setup(t)
	resp := f.signedWebhook("pull_request", prPayload("some-human"))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var result struct {
		Queued []struct{ Key, Result string } `json:"queued"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Queued) != 1 || result.Queued[0].Key != "repo:acme/app" {
		t.Fatalf("queued = %+v", result.Queued)
	}

	env := f.waitForRuns(1)[0]
	if env["RENOVATE_PLATFORM"] != "github" {
		t.Errorf("platform = %s", env["RENOVATE_PLATFORM"])
	}
	if env["RENOVATE_ENDPOINT"] != f.githubURL {
		t.Errorf("endpoint = %s, want %s", env["RENOVATE_ENDPOINT"], f.githubURL)
	}
	if env["RENOVATE_TOKEN"] != "ghs_e2e_installation_token" {
		t.Errorf("token = %s", env["RENOVATE_TOKEN"])
	}
	if env["RENOVATE_AUTODISCOVER"] != "false" || env["RENOVATE_REPOSITORIES"] != `["acme/app"]` {
		t.Errorf("repos: autodiscover=%s repositories=%s", env["RENOVATE_AUTODISCOVER"], env["RENOVATE_REPOSITORIES"])
	}
	// gitAuthor is left for Renovate to autodetect (correct ghe.com noreply domain)
	if _, set := env["RENOVATE_GIT_AUTHOR"]; set {
		t.Error("RENOVATE_GIT_AUTHOR must not be set")
	}
	if !strings.HasSuffix(env["RENOVATE_BASE_DIR"], "worker-0") && !strings.HasSuffix(env["RENOVATE_BASE_DIR"], "worker-1") {
		t.Errorf("base dir = %s", env["RENOVATE_BASE_DIR"])
	}

	// Merged rule order: user-supplied rules survive in front, then static
	// basic-credential registries, then ACR.
	var rules []map[string]string
	if err := json.Unmarshal([]byte(env["RENOVATE_HOST_RULES"]), &rules); err != nil {
		t.Fatalf("host rules unmarshal: %v (%s)", err, env["RENOVATE_HOST_RULES"])
	}
	if len(rules) != 5 ||
		rules[0]["matchHost"] != "npm.corp.io" ||
		rules[0]["token"] != "user-token" ||
		rules[1]["matchHost"] != "ghcr.io" ||
		rules[1]["username"] != "bot" ||
		rules[1]["password"] != "ghcr-secret" ||
		rules[1]["hostType"] != "" ||
		// username-less credential: bearer token, NOT a password-only basic
		// rule (renovate's docker auth would silently ignore that).
		rules[2]["matchHost"] != "registry.corp.io" ||
		rules[2]["token"] != "corp-secret" ||
		rules[2]["password"] != "" ||
		rules[2]["hostType"] != "docker" ||
		rules[3]["matchHost"] != "reg1.azurecr.io" ||
		rules[3]["username"] != "00000000-0000-0000-0000-000000000000" ||
		rules[3]["password"] != "acr-refresh-for-reg1.azurecr.io" ||
		rules[4]["password"] != "acr-refresh-for-reg2.azurecr.io" {
		t.Errorf("host rules = %v", rules)
	}

	// Raw credentials must never reach the renovate child: they arrive only
	// inside RENOVATE_HOST_RULES.
	for _, k := range []string{"REGISTRY_1_PASSWORD", "PGPASSWORD", "DATABASE_URL"} {
		if v, set := env[k]; set {
			t.Errorf("%s leaked into the renovate child env: %q", k, v)
		}
	}
}

// Pins the packaged default (PUSH_TRIGGER unset → package-files) through the
// real config→HandleWebhook seam: a merged package-file change triggers, an
// unrelated source change does not.
func TestE2EPushPackageFileDefault(t *testing.T) {
	f := setup(t)
	pushPayload := func(files ...string) map[string]any {
		return map[string]any{
			"ref":          "refs/heads/main",
			"sender":       map[string]any{"login": "some-human"},
			"repository":   map[string]any{"full_name": "acme/app", "default_branch": "main"},
			"installation": map[string]any{"id": 101},
			"commits":      []map[string]any{{"modified": files}},
		}
	}

	resp := f.signedWebhook("push", pushPayload("services/api/package.json"))
	var result struct {
		Queued []struct{ Key, Result string } `json:"queued"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Queued) != 1 || result.Queued[0].Key != "repo:acme/app" {
		t.Fatalf("package-file push queued = %+v, want one repo job", result.Queued)
	}

	resp = f.signedWebhook("push", pushPayload("src/main.ts"))
	var negative struct {
		Queued []any `json:"queued"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&negative); err != nil {
		t.Fatal(err)
	}
	if len(negative.Queued) != 0 {
		t.Fatalf("unrelated push queued = %+v, want none", negative.Queued)
	}
	f.waitForRuns(1)
}

func TestE2EBotSenderSkipped(t *testing.T) {
	f := setup(t)
	resp := f.signedWebhook("pull_request", prPayload("test-renovate[bot]"))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var result struct {
		Queued []any `json:"queued"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Queued) != 0 {
		t.Errorf("queued = %v, want empty", result.Queued)
	}
}

// Loop prevention is rename-proof: even with a stale login (App renamed after
// the slug was cached) the sender's immutable user id still identifies the bot.
func TestE2EBotSenderSkippedByIDAfterRename(t *testing.T) {
	f := setup(t)
	payload := prPayload("renamed-app[bot]") // login no longer matches the cached slug
	payload["sender"] = map[string]any{"login": "renamed-app[bot]", "id": 777}
	resp := f.signedWebhook("pull_request", payload)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var result struct {
		Queued []any `json:"queued"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Queued) != 0 {
		t.Errorf("queued = %v, want empty (bot id must match despite rename)", result.Queued)
	}
}

func TestE2ETriggerDisabledWithoutToken(t *testing.T) {
	f := setup(t)
	for _, path := range []string{"/trigger/full", "/trigger/repo/acme/app"} {
		resp, err := http.Post(f.server.URL+path, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, resp.StatusCode)
		}
	}
}

// The per-repository trigger endpoint: bearer-gated, resolves the
// installation via the API, and enqueues an interactive repo job.
func TestE2ETriggerRepo(t *testing.T) {
	f := setupWith(t, "", map[string]string{"TRIGGER_TOKEN": "e2e-trigger"})
	post := func(path, token string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, f.server.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	if resp := post("/trigger/repo/acme/app", "wrong"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("bad token = %d, want 401", resp.StatusCode)
	}
	// acme/ghost has no installation: the fake GitHub answers 404.
	if resp := post("/trigger/repo/acme/ghost", "e2e-trigger"); resp.StatusCode != http.StatusBadGateway {
		t.Errorf("unresolvable repo = %d, want 502", resp.StatusCode)
	}

	resp := post("/trigger/repo/acme/app", "e2e-trigger")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", resp.StatusCode)
	}
	var queued struct{ Key, Result string }
	if err := json.NewDecoder(resp.Body).Decode(&queued); err != nil {
		t.Fatal(err)
	}
	if queued.Key != "repo:acme/app" {
		t.Errorf("queued = %+v", queued)
	}
	env := f.waitForRuns(1)[0]
	if env["RENOVATE_REPOSITORIES"] != `["acme/app"]` {
		t.Errorf("repositories = %s", env["RENOVATE_REPOSITORIES"])
	}
}

// Pins the packaged default (CHECK_TRIGGER unset → renovate-branches) through
// the real config→HandleWebhook seam: green CI on a renovate/* branch
// triggers a run, on other branches it does not.
func TestE2ECheckSuiteDefault(t *testing.T) {
	f := setup(t)
	suitePayload := func(branch string) map[string]any {
		return map[string]any{
			"action":       "completed",
			"check_suite":  map[string]any{"head_branch": branch, "conclusion": "success"},
			"sender":       map[string]any{"login": "test-renovate[bot]", "id": 777},
			"repository":   map[string]any{"full_name": "acme/app", "default_branch": "main"},
			"installation": map[string]any{"id": 101},
		}
	}

	resp := f.signedWebhook("check_suite", suitePayload("renovate/npm-lodash"))
	var result struct {
		Queued []struct{ Key, Result string } `json:"queued"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Queued) != 1 || result.Queued[0].Key != "repo:acme/app" {
		t.Fatalf("green suite on renovate branch queued = %+v, want one repo job", result.Queued)
	}

	resp = f.signedWebhook("check_suite", suitePayload("main"))
	var negative struct {
		Queued []any `json:"queued"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&negative); err != nil {
		t.Fatal(err)
	}
	if len(negative.Queued) != 0 {
		t.Fatalf("suite on main queued = %+v, want none", negative.Queued)
	}
	f.waitForRuns(1)
}

// The configured ACR scope must survive the config.Load -> app.New -> acr.New
// wiring (a swapped argument or dropped field would silently revert
// sovereign-cloud deployments to the public-cloud default).
func TestACRScopeWiring(t *testing.T) {
	_, keyPEM := newRSAKey(t)
	envMap := map[string]string{
		"GITHUB_APP_ID":          "12345",
		"GITHUB_APP_PRIVATE_KEY": keyPEM,
		"GITHUB_WEBHOOK_SECRET":  webhookSecret,
	}
	cfg, err := config.Load(func(k string) string { return envMap[k] })
	if err != nil {
		t.Fatal(err)
	}
	a := app.New(cfg, app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if a.ACR.Scope != acr.DefaultScope {
		t.Errorf("ACR scope = %q, want the public-cloud default", a.ACR.Scope)
	}

	envMap["ACR_TOKEN_SCOPE"] = "https://management.usgovcloudapi.net/.default"
	cfg, err = config.Load(func(k string) string { return envMap[k] })
	if err != nil {
		t.Fatal(err)
	}
	a = app.New(cfg, app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if a.ACR.Scope != "https://management.usgovcloudapi.net/.default" {
		t.Errorf("ACR scope = %q, want the configured value", a.ACR.Scope)
	}
}

func TestE2EAPIDisabledWithoutDatabase(t *testing.T) {
	f := setup(t)
	for _, path := range []string{"/api/jobs", "/api/jobs/1", "/api/repos"} {
		resp, err := http.Get(f.server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404 without persistence", path, resp.StatusCode)
		}
	}
}

// apiJobs polls /api/jobs with the given query until cond is satisfied.
func (f *fixture) apiJobs(query string, cond func([]store.JobRecord) bool) []store.JobRecord {
	f.t.Helper()
	var last []store.JobRecord
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(f.server.URL + "/api/jobs" + query)
		if err != nil {
			f.t.Fatal(err)
		}
		var body struct {
			Jobs []store.JobRecord `json:"jobs"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if err != nil {
			f.t.Fatalf("decoding /api/jobs: %v", err)
		}
		last = body.Jobs
		if cond(last) {
			return last
		}
		time.Sleep(25 * time.Millisecond)
	}
	f.t.Fatalf("timed out polling /api/jobs%s, last = %+v", query, last)
	return nil
}

func TestE2EDatabaseWebhookPersistsHistory(t *testing.T) {
	f := setupDB(t)

	resp := f.signedWebhook("pull_request", prPayload("some-human"))
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	f.waitForRuns(1)

	jobs := f.apiJobs("?status=succeeded", func(jobs []store.JobRecord) bool { return len(jobs) == 1 })
	j := jobs[0]
	if j.Key != "repo:acme/app" || j.Kind != "repo" || j.Repo != "acme/app" ||
		j.Reason != "pull_request:synchronize" || j.InstallationID != 101 {
		t.Fatalf("job = %+v", j)
	}
	if j.Priority != 1 {
		t.Errorf("webhook job priority = %d, want 1 (interactive)", j.Priority)
	}
	if j.ClaimedBy == "" || j.StartedAt == nil || j.FinishedAt == nil || j.DurationSeconds == nil {
		t.Fatalf("job missing execution metadata: %+v", j)
	}

	// Single-job endpoint round-trips; a missing id is a 404.
	resp, err := http.Get(fmt.Sprintf("%s/api/jobs/%d", f.server.URL, j.ID))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/jobs/%d = %v, %v", j.ID, resp.StatusCode, err)
	}
	resp.Body.Close()
	if resp, _ = http.Get(f.server.URL + "/api/jobs/999999"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("missing job = %d, want 404", resp.StatusCode)
	}
	if resp, _ = http.Get(f.server.URL + "/api/jobs?limit=nope"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad limit = %d, want 400", resp.StatusCode)
	}

	// The repo dashboard lists the repository's latest run.
	resp, err = http.Get(f.server.URL + "/api/repos")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/repos = %v, %v", resp.StatusCode, err)
	}
	var repos struct {
		Repos []store.JobRecord `json:"repos"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&repos); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(repos.Repos) != 1 || repos.Repos[0].Repo != "acme/app" {
		t.Fatalf("repos = %+v", repos.Repos)
	}

	// /status serves the cluster-wide DB-backed snapshot.
	resp, err = http.Get(f.server.URL + "/status")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /status = %v, %v", resp.StatusCode, err)
	}
	var status struct {
		Queue struct {
			Completed int `json:"completed"`
		} `json:"queue"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if status.Queue.Completed != 1 {
		t.Errorf("status completed = %d, want 1", status.Queue.Completed)
	}
}

// In serve mode with persistence a full sweep explodes into durable
// per-installation jobs instead of running monolithically in one slot.
func TestE2EDatabaseFullSweepExpands(t *testing.T) {
	f := setupDB(t)

	if r, err := f.app.EnqueueFullSweep("e2e"); err != nil || r != "queued" {
		t.Fatalf("enqueue = %s, %v", r, err)
	}
	f.apiJobs("?status=succeeded", func(jobs []store.JobRecord) bool { return len(jobs) == 2 })

	jobs := f.apiJobs("?kind=installation", func(jobs []store.JobRecord) bool { return len(jobs) == 1 })
	if jobs[0].Key != "installation:101" || jobs[0].Status != "succeeded" {
		t.Fatalf("installation job = %+v", jobs[0])
	}
	if jobs[0].Priority != 0 {
		t.Errorf("sweep expansion priority = %d, want 0 (batch)", jobs[0].Priority)
	}

	env := f.waitForRuns(1)[0]
	if env["RENOVATE_AUTODISCOVER"] != "true" {
		t.Errorf("sweep run autodiscover = %s", env["RENOVATE_AUTODISCOVER"])
	}
	// Job-persistence credentials must never reach the renovate child.
	if v, set := env["DATABASE_URL"]; set {
		t.Errorf("DATABASE_URL leaked to renovate: %s", v)
	}
}

func TestE2EFullSweepAutodiscovers(t *testing.T) {
	f := setup(t)
	if r, err := f.app.EnqueueFullSweep("e2e"); err != nil || r != "queued" {
		t.Fatalf("enqueue = %s, %v", r, err)
	}
	<-f.app.Queue.OnIdle()
	runs := f.waitForRuns(1)
	var sweep map[string]string
	for _, env := range runs {
		if env["RENOVATE_AUTODISCOVER"] == "true" {
			sweep = env
		}
	}
	if sweep == nil {
		t.Fatal("no autodiscover run captured")
	}
	if _, set := sweep["RENOVATE_REPOSITORIES"]; set {
		t.Error("RENOVATE_REPOSITORIES must not be set for a sweep")
	}
	if sweep["RENOVATE_TOKEN"] != "ghs_e2e_installation_token" {
		t.Errorf("token = %s", sweep["RENOVATE_TOKEN"])
	}
}
