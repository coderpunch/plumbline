package e2e

import (
	"context"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/livelog"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/roles/apirole"
	"github.com/coderpunch/plumbline/internal/server"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
	oidcfake "github.com/coderpunch/plumbline/internal/testfake/oidc"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

// The UI fixtures of IT-23, ST-05 and ST-06 (Spec 8.5 to Spec 8.7). The key
// values are 32 bytes in hexadecimal (Spec 8.5: "Plumbline decodes the 64
// hexadecimal characters").
const (
	uiSessionKey   = "5e55104b0000000000000000000000000000000000000000000000000000a001"
	uiSessionKey2  = "5e55104b0000000000000000000000000000000000000000000000000000a002"
	uiEncKey       = "e0c0000000000000000000000000000000000000000000000000000000000b01"
	uiEncKey2      = "e0c0000000000000000000000000000000000000000000000000000000000b02"
	uiOIDCSecret   = "oidc-client-secret-e2e-0123456789abcdefghij"
	uiGitHubSecret = "github-oauth-secret-e2e-0123456789abcdefghi"
	uiGatewayHdr   = "X-Oidc-Id-Token"
	uiAudience     = "plumbline"
	uiGitHubUser   = "octo-ui"
	uiGitHubID     = 2301
)

// uiEnvOptions set up one UI environment.
type uiEnvOptions struct {
	// Modes is ui.signInModes.
	Modes []string
	// YAML is added at the end of the configuration (top-level keys).
	YAML string
	// UI is added to the section ui.
	UI string
	// Gateway is added to the section ui.gateway.
	Gateway string
	// ExpiresIn is the lifetime of the GitHub user tokens; 0: no expiry.
	ExpiresIn time.Duration
}

// uiEnv is plumbline-api as apirole.BuildAPI builds it, behind the headers
// of every listener (server.Headers), with a scratch database, the fake
// GitHub (API and OAuth), the fake OIDC provider and a clock that a test
// moves.
type uiEnv struct {
	t     *testing.T
	db    *logstoretest.Env
	gh    *ghfake.Server
	oauth *ghfake.OAuth
	idp   *oidcfake.Provider
	srv   *httptest.Server
	dir   string
	env   map[string]string
	yaml  string
	reg   *prometheus.Registry

	mu    sync.Mutex
	cfg   *config.Config
	api   *apirole.API
	h     http.Handler
	clock atomic.Int64 // the offset of the clock in nanoseconds
}

func (e *uiEnv) now() time.Time { return time.Now().Add(time.Duration(e.clock.Load())) }

// advance moves the clock of the role forward.
func (e *uiEnv) advance(d time.Duration) { e.clock.Add(int64(d)) }

func (e *uiEnv) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	h := e.h
	e.mu.Unlock()
	h.ServeHTTP(w, r)
}

// uiUsers are the GitHub users of the UI tests: uiGitHubUser has read on
// coderpunch/app and no access to coderpunch/lib.
func uiUsers() []ghfake.User {
	return []ghfake.User{{ID: uiGitHubID, Login: uiGitHubUser, Token: "ghp_uiUser000000000000000000000000000000",
		Repos: map[string]ghfake.RepoAccess{repoApp: {RoleName: "read"}}}}
}

func newUIEnv(t *testing.T, o uiEnvOptions) *uiEnv {
	t.Helper()
	db := logstoretest.New(t)
	e := &uiEnv{t: t, db: db, dir: t.TempDir()}
	e.gh = ghfake.New(t, ghfake.Config{Installations: defaultInstallations(), Users: uiUsers()})
	e.oauth = e.gh.NewOAuth(ghfake.OAuthConfig{ClientSecret: uiGitHubSecret, ExpiresIn: o.ExpiresIn, RequirePKCE: true})
	webURL := e.oauth.Start(t)
	e.idp = oidcfake.Start(t, oidcfake.Config{IssuerPath: "/realms/h3x", ClientSecret: uiOIDCSecret, RequirePKCE: true})
	e.srv = httptest.NewServer(e)
	t.Cleanup(e.srv.Close)
	certFile, keyFile, caPEM := jobAPICert(t, e.dir)
	e.env = map[string]string{
		"PLUMBLINE_DEV_MODE":                     "true",
		"PLUMBLINE_API_SERVER_SECRET_FILE":       e.write("server-secret", serverSecret+"\n"),
		"PLUMBLINE_SERVER_JOB_API_CERT_FILE":     certFile,
		"PLUMBLINE_SERVER_JOB_API_KEY_FILE":      keyFile,
		"PLUMBLINE_SERVER_INTERNAL_CA_FILE":      e.write("ca.crt", string(caPEM)),
		"PLUMBLINE_SESSION_KEY_FILE":             e.write("session-key", uiSessionKey+"\n"),
		"PLUMBLINE_ENCRYPTION_KEY_FILE":          e.write("encryption-key", uiEncKey+"\n"),
		"PLUMBLINE_OIDC_CLIENT_SECRET_FILE":      e.write("oidc-secret", uiOIDCSecret+"\n"),
		"PLUMBLINE_UI_GITHUB_CLIENT_SECRET_FILE": e.write("github-secret", uiGitHubSecret+"\n"),
	}
	gateway := o.Gateway
	if !strings.Contains(gateway, "signOutPath:") {
		gateway = "signOutPath: /oauth2/sign_out\n" + gateway
	}
	e.yaml = fmt.Sprintf(`schemaVersion: 1
platform:
  type: github
  endpoint: %s
  webUrl: %s
github:
  appId: %d
api:
  enabled: true
  enableSystem: true
  enableJobs: true
  enableReporting: true
  enableExtension: true
rbac:
  oidcGroups:
    plumbline-admins: admin
    plumbline-operators: operator
    plumbline-viewers: viewer
ui:
  signInModes: [%s]
  publicUrl: %s
  enableRunJob: true
  oidc:
    issuerUrl: %s
    clientId: %s
  github:
    clientId: %s
  gateway:
    issuerUrl: %s
    audience: %s
    idTokenHeader: %s
%s%stenants:
  - id: default
    orgs: [%s]
pools:
  - name: %s
    image: %s
`+m1Depot+`%s`, e.gh.Endpoint(), webURL, e.gh.AppID(), strings.Join(o.Modes, ", "), e.srv.URL, e.idp.Issuer(),
		e.idp.ClientID(), e.oauth.ClientID(), e.idp.Issuer(), uiAudience, uiGatewayHdr, indent(gateway, "    "), indent(o.UI, "  "),
		org, defaultPoolName, testImage, o.YAML)
	e.env["PLUMBLINE_CONFIG_FILE"] = e.write("config.yaml", e.yaml)
	e.reg = prometheus.NewRegistry()
	e.build()
	return e
}

func (e *uiEnv) write(name, content string) string {
	e.t.Helper()
	p := filepath.Join(e.dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return p
}

// build loads the configuration and builds the handler again, as a new
// start of the role does (key changes, Spec 8.5).
func (e *uiEnv) build() {
	e.t.Helper()
	environ := make([]string, 0, len(e.env))
	for k, v := range e.env {
		environ = append(environ, k+"="+v)
	}
	cfg, problems := config.LoadWith(e.env["PLUMBLINE_CONFIG_FILE"], config.Options{
		Role: config.RoleAPI, Getenv: func(k string) string { return e.env[k] }, Environ: environ,
	})
	if cfg == nil || len(problems) > 0 {
		e.t.Fatalf("config load: %v", problems)
	}
	reg := prometheus.NewRegistry()
	common, err := metrics.NewCommon(reg, metrics.Info{Role: "api", Version: "1.0.0-e2e"})
	if err != nil {
		e.t.Fatal(err)
	}
	am, err := metrics.NewAPI(reg, metrics.APISets{})
	if err != nil {
		e.t.Fatal(err)
	}
	api, err := apirole.BuildAPI(apirole.APIOptions{
		Config: cfg, Pool: e.db.API, Metrics: &restapi.Metrics{Common: common, API: am, Gatherer: reg},
		GitHubRequests: common.GitHubRequests, HTTPClient: http.DefaultClient, GitHubBaseURL: strings.TrimSuffix(e.gh.Endpoint(), "/"),
		Transport: http.DefaultTransport, Version: "1.0.0-e2e", Revision: "e2e", BootTime: time.Now(), Now: e.now,
		LiveLog: livelog.New(livelog.Options{DB: e.db.API, MaxDuration: 3 * time.Second}),
		Log:     slog.New(slog.DiscardHandler),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	api.WarmUI(e.t.Context())
	e.mu.Lock()
	e.cfg, e.api, e.reg = cfg, api, reg
	e.h = server.Headers("1.0.0-e2e", api.Handler)
	e.mu.Unlock()
}

// setFile replaces the content of a file of the environment.
func (e *uiEnv) setFile(envName, content string) {
	e.t.Helper()
	if err := os.WriteFile(e.env[envName], []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// keys are the UI keys of the current configuration.
func (e *uiEnv) keys() *uiauth.Keys {
	e.t.Helper()
	e.mu.Lock()
	cfg := e.cfg
	e.mu.Unlock()
	k, err := uiauth.NewKeys(cfg.Secrets)
	if err != nil {
		e.t.Fatal(err)
	}
	return k
}

// int runs a query of one integer as the superuser.
func (e *uiEnv) int(sql string, args ...any) int64 { return e.db.Int(e.t, sql, args...) }

// str runs a query of one text value as the superuser.
func (e *uiEnv) str(sql string, args ...any) string {
	e.t.Helper()
	var s string
	if err := e.db.Admin.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	return s
}

// browser is one client of the UI: it keeps its cookies by name and follows
// no redirect, so each test sees each answer.
type browser struct {
	t       *testing.T
	e       *uiEnv
	cookies map[string]string
	set     []*http.Cookie // the Set-Cookie values of the last answer
	// gateway is the ID token that the fake Gateway adds to each request
	// (mode gateway).
	gateway string
}

func (e *uiEnv) browser() *browser { return &browser{t: e.t, e: e, cookies: map[string]string{}} }

var noRedirect = &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// answer is a response with its body read.
type answer struct {
	*http.Response
	body string
}

// do sends one request. A form body goes with Content-Type
// application/x-www-form-urlencoded; each unsafe request gets the Origin of
// ui.publicUrl unless hdr sets one.
func (b *browser) do(method, path string, form url.Values, hdr map[string]string) answer {
	b.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, b.e.srv.URL+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Origin", b.e.srv.URL)
	}
	req.Header.Set("Accept", "text/html")
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
			continue
		}
		req.Header.Set(k, v)
	}
	if b.gateway != "" {
		req.Header.Set(uiGatewayHdr, b.gateway)
	}
	var parts []string
	for k, v := range b.cookies {
		parts = append(parts, k+"="+v)
	}
	if len(parts) > 0 {
		req.Header.Set("Cookie", strings.Join(parts, "; "))
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	b.set = resp.Cookies()
	for _, c := range b.set {
		if c.MaxAge < 0 || c.Value == "" {
			delete(b.cookies, c.Name)
			continue
		}
		b.cookies[c.Name] = c.Value
	}
	return answer{Response: resp, body: string(raw)}
}

func (b *browser) get(path string) answer { b.t.Helper(); return b.do(http.MethodGet, path, nil, nil) }

// post sends a form with the CSRF token of the session (Spec 8.7).
func (b *browser) post(path string, form url.Values) answer {
	b.t.Helper()
	if form == nil {
		form = url.Values{}
	}
	if form.Get("_csrf") == "" {
		form.Set("_csrf", b.csrf())
	}
	return b.do(http.MethodPost, path, form, nil)
}

// csrf is the CSRF token of the session cookie: the derivation of Spec 8.7.
func (b *browser) csrf() string { return b.e.keys().CSRFToken(b.cookies[uiauth.CookieSession]) }

// setCookie returns the Set-Cookie value of name in the last answer.
func (b *browser) setCookie(name string) *http.Cookie {
	for _, c := range b.set {
		if c.Name == name {
			return c
		}
	}
	return nil
}

var metaCSRFRE = regexp.MustCompile(`<meta name="csrf-token" content="([^"]*)">`)

// metaCSRF is the token of the meta tag csrf-token of a page.
func metaCSRF(page string) string {
	m := metaCSRFRE.FindStringSubmatch(page)
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

// external sends a GET outside the UI (the IdP or GitHub) and returns the
// Location of its redirect.
func external(t *testing.T, u string) string {
	t.Helper()
	resp, err := noRedirect.Get(u)
	if err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET %s: %d, want a redirect", u, resp.StatusCode)
	}
	return resp.Header.Get("Location")
}

// local is the path and query of a URL of the UI.
func (b *browser) local(u string) string {
	b.t.Helper()
	p, err := url.Parse(u)
	if err != nil || (p.Host != "" && "http://"+p.Host != b.e.srv.URL) {
		b.t.Fatalf("%q is not a URL of the UI %s", u, b.e.srv.URL)
	}
	return p.RequestURI()
}

// signInOIDC runs the flow of the mode oidc (Spec 8.5): start, the
// authorization of the fake IdP, callback. It returns the start answer and
// the callback answer.
func (b *browser) signInOIDC(ret string) (start, callback answer) {
	b.t.Helper()
	start = b.get("/oauth/oidc/start?return=" + url.QueryEscape(ret))
	if start.StatusCode != http.StatusSeeOther {
		b.t.Fatalf("oidc start: %d %s", start.StatusCode, start.body)
	}
	back := external(b.t, start.Header.Get("Location"))
	callback = b.get(b.local(back))
	return start, callback
}

// signInGitHub runs the flow of the mode github (Spec 8.5).
func (b *browser) signInGitHub(ret string) (start, callback answer) {
	b.t.Helper()
	start = b.get("/oauth/github/start?return=" + url.QueryEscape(ret))
	if start.StatusCode != http.StatusSeeOther {
		b.t.Fatalf("github start: %d %s", start.StatusCode, start.body)
	}
	back := external(b.t, start.Header.Get("Location"))
	callback = b.get(b.local(back))
	return start, callback
}

// expect fails the test when the status of a differs from want.
func expect(t *testing.T, what string, a answer, want int) {
	t.Helper()
	if a.StatusCode != want {
		t.Fatalf("%s: status %d, want %d; Location %q; body %.300s", what, a.StatusCode, want, a.Header.Get("Location"), a.body)
	}
}
