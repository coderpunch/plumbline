package github

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
)

func acmeInstallation(repos int) fakegh.Installation {
	in := fakegh.Installation{ID: 101, Account: "acme", RepositorySelection: "all"}
	for i := 1; i <= repos; i++ {
		in.Repos = append(in.Repos, fakegh.Repo{ID: int64(5000 + i), FullName: fmt.Sprintf("acme/repo-%03d", i), DefaultBranch: "main", Private: i%2 == 0})
	}
	return in
}

func newFake(t *testing.T, cfg fakegh.Config) *fakegh.Server {
	if cfg.Installations == nil {
		cfg.Installations = []fakegh.Installation{acmeInstallation(3)}
	}
	return fakegh.New(t, cfg)
}

func creds(t *testing.T, f *fakegh.Server) platform.ControllerCredentials {
	return platform.ControllerCredentials{GitHubAppID: f.AppID(), GitHubAppKeyFile: f.WriteKeyFile(t, t.TempDir())}
}

func newTestClient(t *testing.T, f *fakegh.Server, mod func(*Options, *platform.ControllerCredentials)) *Client {
	t.Helper()
	o := Options{Endpoint: f.Endpoint(), Version: "1.2.3", HTTPClient: f.Client()}
	c := creds(t, f)
	if mod != nil {
		mod(&o, &c)
	}
	cl, err := NewClient(o, c)
	if err != nil {
		t.Fatal(err)
	}
	return cl
}

// TestAppJWTClaims: RS256 with the standard library, iat 60 s in the past,
// a life of 9 minutes, iss the App ID, cached until 1 minute before the
// expiry (Spec 5.5.4; prototype:internal/ghapp/ghapp.go:L78-L97).
func TestAppJWTClaims(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	c := newTestClient(t, f, func(o *Options, _ *platform.ControllerCredentials) { o.Now = func() time.Time { return now } })
	tok, err := c.AppJWT()
	if err != nil {
		t.Fatal(err)
	}
	hdr, claims, err := fakegh.ParseAppJWT(&f.Key.PublicKey, tok)
	if err != nil {
		t.Fatal(err)
	}
	if hdr["alg"] != "RS256" || hdr["typ"] != "JWT" {
		t.Errorf("header %v", hdr)
	}
	if claims.ISS != strconv.FormatInt(f.AppID(), 10) || claims.IAT != now.Unix()-60 || claims.EXP != now.Add(9*time.Minute).Unix() {
		t.Errorf("claims %+v", claims)
	}
	now = now.Add(7*time.Minute + 59*time.Second)
	if again, _ := c.AppJWT(); again != tok {
		t.Error("the JWT must be cached until 1 minute before its expiry")
	}
	now = now.Add(2 * time.Second)
	if again, _ := c.AppJWT(); again == tok {
		t.Error("the JWT must be renewed 1 minute before its expiry")
	}
}

// TestNewClientKey: the App key file in PKCS#1 or PKCS#8 (Spec 4.1.2 start
// check 1); the endpoint must end with "/" (Spec 4.1.2, EE-002).
func TestNewClientKey(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	dir := t.TempDir()
	der, err := x509.MarshalPKCS8PrivateKey(f.Key)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8 := filepath.Join(dir, "pkcs8.pem")
	if err := os.WriteFile(pkcs8, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(bad, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := Options{Endpoint: f.Endpoint(), HTTPClient: f.Client()}
	for name, c := range map[string]struct {
		cr platform.ControllerCredentials
		ok bool
	}{
		"pkcs1":    {creds(t, f), true},
		"pkcs8":    {platform.ControllerCredentials{GitHubAppID: f.AppID(), GitHubAppKeyFile: pkcs8}, true},
		"bad pem":  {platform.ControllerCredentials{GitHubAppID: f.AppID(), GitHubAppKeyFile: bad}, false},
		"missing":  {platform.ControllerCredentials{GitHubAppID: f.AppID(), GitHubAppKeyFile: filepath.Join(dir, "none")}, false},
		"no appId": {platform.ControllerCredentials{GitHubAppKeyFile: pkcs8}, false},
		"no file":  {platform.ControllerCredentials{GitHubAppID: 1}, false},
	} {
		cl, err := NewClient(o, c.cr)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", name, err)
			continue
		}
		if c.ok {
			if _, err := cl.App(context.Background()); err != nil {
				t.Errorf("%s: GET /app: %v", name, err)
			}
		}
	}
	if _, err := NewClient(Options{Endpoint: strings.TrimSuffix(f.Endpoint(), "/")}, creds(t, f)); err == nil {
		t.Error("an endpoint without / at the end must be refused")
	}
}

// TestHeadersAndUserAgent: each call sends the prototype headers and the
// user agent plumbline/<version> (UT-20, Spec 4.1.2, EE-011).
func TestHeadersAndUserAgent(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	c := newTestClient(t, f, nil)
	ctx := context.Background()
	if _, err := c.Bot(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RateLimit(ctx, platform.InstallationRef{ID: 101}); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	if len(reqs) < 4 {
		t.Fatalf("requests %+v", reqs)
	}
	for _, r := range reqs {
		if r.UserAgent != "plumbline/1.2.3" || r.Accept != "application/vnd.github+json" || r.APIVersion != "2022-11-28" {
			t.Errorf("%s %s: headers %+v", r.Method, r.Path, r)
		}
		if strings.Contains(strings.ToLower(r.UserAgent), "mend-renovate") || strings.Contains(r.UserAgent, "renovate-orchestrator") {
			t.Errorf("user agent %q", r.UserAgent)
		}
	}
}

// TestBot: the login <slug>[bot], the user ID through GET /users/<login>
// with an installation token (UT-20, EE-005), and gitAuthor (Spec 5.4.1).
func TestBot(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	c := newTestClient(t, f, nil)
	bot, err := c.Bot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := platform.Bot{UserID: 777, Login: "test-renovate[bot]",
		GitAuthor: "test-renovate[bot] <777+test-renovate[bot]@users.noreply." + c.GitHost() + ">"}
	if bot != want {
		t.Errorf("bot %+v, want %+v", bot, want)
	}
	var sawUser bool
	for _, r := range f.Requests() {
		if strings.HasPrefix(r.Path, "/users/") {
			sawUser = true
			if r.Auth != "token" {
				t.Errorf("GET %s with %s, want an installation token", r.Path, r.Auth)
			}
		}
	}
	if !sawUser {
		t.Error("no bot user lookup")
	}
	if m := f.Mints(); len(m) != 1 || string(m[0].Raw) != `{"permissions":{"metadata":"read"}}` {
		t.Errorf("the lookup token must ask only metadata read: %+v", m)
	}

	// github.botUserId set: no lookup.
	f2 := newFake(t, fakegh.Config{})
	c2 := newTestClient(t, f2, func(_ *Options, cr *platform.ControllerCredentials) { cr.GitHubBotUserID = 31337 })
	if bot, err := c2.Bot(context.Background()); err != nil || bot.UserID != 31337 {
		t.Errorf("configured bot ID: %+v %v", bot, err)
	}
	if len(f2.Mints()) != 0 {
		t.Error("a configured bot ID needs no token")
	}

	// No usable installation: ErrNoInstallation, the login is known.
	at := time.Now()
	f3 := newFake(t, fakegh.Config{Installations: []fakegh.Installation{{ID: 9, Account: "acme", SuspendedAt: &at}}})
	c3 := newTestClient(t, f3, nil)
	bot, err = c3.Bot(context.Background())
	if !errors.Is(err, ErrNoInstallation) || !errors.Is(err, platform.ErrNotFound) || bot.Login != "test-renovate[bot]" || bot.UserID != 0 {
		t.Errorf("no installation: %+v %v", bot, err)
	}
}

// TestListInstallations: GET /app/installations, all pages of 100
// (Spec 4.2.2 step 1), with the account, its ID (the key org.platform_key,
// Spec 3.2.4) and the suspend state (EE-020).
func TestListInstallations(t *testing.T) {
	var insts []fakegh.Installation
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for i := 1; i <= 150; i++ {
		in := fakegh.Installation{ID: int64(i), Account: fmt.Sprintf("org-%d", i), RepositorySelection: "selected"}
		if i == 150 {
			in.SuspendedAt = &at
		}
		insts = append(insts, in)
	}
	f := newFake(t, fakegh.Config{Installations: insts})
	c := newTestClient(t, f, nil)
	got, err := c.ListInstallations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 150 || got[0].Ref != (platform.InstallationRef{ID: 1, Account: "org-1"}) || got[0].RepositorySelection != "selected" ||
		got[0].AccountID != 10 || got[0].SuspendedAt != nil || got[149].SuspendedAt == nil || !got[149].SuspendedAt.Equal(at) {
		t.Errorf("installations: %d, first %+v, last %+v", len(got), got[0], got[149])
	}
	pages := 0
	for _, r := range f.Requests() {
		if r.Path == "/app/installations" {
			pages++
			if !strings.Contains(r.RawQuery, "per_page=100") || r.Auth != "app" {
				t.Errorf("request %+v", r)
			}
		}
	}
	if pages != 2 {
		t.Errorf("pages %d", pages)
	}
	// Spec 4.2.2 data-safety rule: a failed page fails the list.
	f.FailNext("GET /app/installations", http.StatusNotFound)
	if _, err := c.ListInstallations(context.Background()); !errors.Is(err, platform.ErrNotFound) {
		t.Errorf("failed page: %v", err)
	}
}

// TestListRepositories: the App Sync token asks only metadata read, and the
// pages of GET /installation/repositories have 100 repositories
// (Spec 4.2.2 step 6, ADR-034 private).
func TestListRepositories(t *testing.T) {
	f := newFake(t, fakegh.Config{Installations: []fakegh.Installation{acmeInstallation(250)}})
	c := newTestClient(t, f, nil)
	var pages [][]platform.Repository
	err := c.ListRepositories(context.Background(), platform.InstallationRef{ID: 101, Account: "acme"}, func(p []platform.Repository) error {
		pages = append(pages, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 3 || len(pages[0]) != 100 || len(pages[2]) != 50 {
		t.Fatalf("pages %d", len(pages))
	}
	r := pages[0][1]
	want := platform.Repository{PlatformID: 5002, FullName: "acme/repo-002", DefaultBranch: "main", Private: true, Organization: "acme"}
	if r != want {
		t.Errorf("repository %+v, want %+v", r, want)
	}
	m := f.Mints()
	if len(m) != 1 || string(m[0].Raw) != `{"permissions":{"metadata":"read"}}` {
		t.Errorf("App Sync token body: %+v", m)
	}
	// The token is cached for the controller's own calls (Spec 5.5.4).
	if err := c.ListRepositories(context.Background(), platform.InstallationRef{ID: 101}, func([]platform.Repository) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(f.Mints()) != 1 {
		t.Error("the App Sync token must be cached")
	}
	// A failed visit or page stops the list with the error (Spec 4.2.2).
	stop := errors.New("stop")
	calls := 0
	err = c.ListRepositories(context.Background(), platform.InstallationRef{ID: 101}, func([]platform.Repository) error { calls++; return stop })
	if !errors.Is(err, stop) || calls != 1 {
		t.Errorf("visit error: %v after %d calls", err, calls)
	}
	f.FailNext("GET /installation/repositories", http.StatusNotFound)
	if err := c.ListRepositories(context.Background(), platform.InstallationRef{ID: 101}, func([]platform.Repository) error { return nil }); err == nil {
		t.Error("a failed page must fail the list")
	}
}

// TestInstallationForRepo: GET /repos/{owner}/{repo}/installation with the
// App JWT and the check of dot-only segments (Spec 4.1.2).
func TestInstallationForRepo(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	c := newTestClient(t, f, nil)
	ref, err := c.InstallationForRepo(context.Background(), "acme/repo-001")
	if err != nil || ref != (platform.InstallationRef{ID: 101, Account: "acme"}) {
		t.Errorf("ref %+v %v", ref, err)
	}
	if _, err := c.InstallationForRepo(context.Background(), "acme/missing"); !errors.Is(err, platform.ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	for _, bad := range []string{"../x", "acme/..", "acme/...."} {
		if _, err := c.InstallationForRepo(context.Background(), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// TestMintJobTokenBody: the job token request always sends repositories and
// permissions (Spec 5.5.2, ADR-008), and the token is never cached (Spec 5.5.4).
func TestMintJobTokenBody(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	c := newTestClient(t, f, func(o *Options, _ *platform.ControllerCredentials) { o.MinJobTokenLife = 50 * time.Minute })
	ctx := context.Background()
	inst := platform.InstallationRef{ID: 101, Account: "acme"}
	repo := platform.Repository{PlatformID: 5001, FullName: "acme/repo-001"}
	t1, err := c.MintJobToken(ctx, inst, repo, "job-1")
	if err != nil {
		t.Fatal(err)
	}
	t2, err := c.MintJobToken(ctx, inst, repo, "job-2")
	if err != nil {
		t.Fatal(err)
	}
	if t1.Value == "" || t1.Value == t2.Value || time.Until(t1.ExpiresAt) < 50*time.Minute {
		t.Errorf("tokens %q %q, expiry %s", t1.Value, t2.Value, t1.ExpiresAt)
	}
	m := f.Mints()
	if len(m) != 2 {
		t.Fatalf("mints %d", len(m))
	}
	var body map[string]any
	if err := json.Unmarshal(m[0].Raw, &body); err != nil {
		t.Fatal(err)
	}
	wantBody := `{"permissions":{"administration":"read","checks":"write","contents":"write","issues":"write","members":"read",` +
		`"merge_queues":"write","metadata":"read","pull_requests":"write","statuses":"write","vulnerability_alerts":"read",` +
		`"workflows":"write"},"repositories":["repo-001"]}`
	if got, _ := json.Marshal(body); string(got) != wantBody {
		t.Errorf("body %s\nwant %s", got, wantBody)
	}
	if len(JobPermissions) != 11 {
		t.Errorf("JobPermissions has %d keys", len(JobPermissions))
	}
}

// TestMintPresetTokenBody: Spec 5.5.8 request and checks.
func TestMintPresetTokenBody(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	c := newTestClient(t, f, nil)
	tok, err := c.MintPresetToken(context.Background(), platform.InstallationRef{ID: 101}, []string{"acme/repo-002", "ACME/repo-003"})
	if err != nil || tok.Value == "" {
		t.Fatalf("preset token %v", err)
	}
	m := f.Mints()
	if len(m) != 1 || string(m[0].Raw) != `{"repositories":["repo-002","repo-003"],"permissions":{"contents":"read","metadata":"read"}}` {
		t.Errorf("body %s", m[0].Raw)
	}
	if _, err := c.MintPresetToken(context.Background(), platform.InstallationRef{ID: 101}, nil); err == nil {
		t.Error("an empty list must be refused")
	}
}

// TestMintChecks: the checks 1 to 4 of Spec 5.5.2. A token that fails a
// check is revoked, and the error is ErrTokenCheck (access-token-error).
func TestMintChecks(t *testing.T) {
	cases := []struct {
		name string
		hook func(*fakegh.MintResponse)
	}{
		{"1 repository_selection", func(r *fakegh.MintResponse) { r.RepositorySelection = "all" }},
		{"2 two repositories", func(r *fakegh.MintResponse) { r.Repositories = append(r.Repositories, r.Repositories[0]) }},
		{"2 another repository", func(r *fakegh.MintResponse) { r.Repositories[0].FullName = "acme/other" }},
		{"3 permissions", func(r *fakegh.MintResponse) { r.Permissions["administration"] = "write" }},
		{"3 missing permission", func(r *fakegh.MintResponse) { delete(r.Permissions, "workflows") }},
		{"4 expiry too soon", func(r *fakegh.MintResponse) { r.ExpiresAt = time.Now().Add(10 * time.Minute) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, fakegh.Config{})
			f.MintHook = c.hook
			cl := newTestClient(t, f, func(o *Options, _ *platform.ControllerCredentials) { o.MinJobTokenLife = 50 * time.Minute })
			tok, err := cl.MintJobToken(context.Background(), platform.InstallationRef{ID: 101}, platform.Repository{FullName: "acme/repo-001"}, "j")
			if !errors.Is(err, ErrTokenCheck) || tok.Value != "" {
				t.Fatalf("err = %v, token %q", err, tok.Value)
			}
			m := f.Mints()
			if len(m) != 1 || strings.Contains(err.Error(), m[0].Token) {
				t.Fatalf("mints %d; the error must not hold the token", len(m))
			}
			if r := f.Revoked(); len(r) != 1 || r[0] != m[0].Token {
				t.Errorf("revoked %v, want the minted token", r)
			}
		})
	}
	// Check 2 is without regard to case.
	f := newFake(t, fakegh.Config{})
	cl := newTestClient(t, f, nil)
	if _, err := cl.MintJobToken(context.Background(), platform.InstallationRef{ID: 101}, platform.Repository{FullName: "ACME/Repo-001"}, "j"); err != nil {
		t.Errorf("case: %v", err)
	}
	// A repository outside the installation: GitHub answers 422.
	if _, err := cl.MintJobToken(context.Background(), platform.InstallationRef{ID: 101}, platform.Repository{FullName: "acme/missing"}, "j"); err == nil ||
		errors.Is(err, ErrTokenCheck) {
		t.Errorf("422: %v", err)
	}
}

// TestMintCheckRevokeFails (Spec 5.5.2, Spec 5.5.3): a token that fails a
// check and whose revoke gets a 5xx comes back in a *TokenCheckError, so the
// controller revokes it with the back-off of Spec 5.5.3 until expires_at.
// The error text never holds the token. A token whose revoke passed is not
// in the error.
func TestMintCheckRevokeFails(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	f.MintHook = func(r *fakegh.MintResponse) { r.RepositorySelection = "all" } // check 1
	cl := newTestClient(t, f, nil)
	f.FailNext("DELETE /installation/token", http.StatusBadGateway, http.StatusBadGateway, http.StatusBadGateway)
	_, err := cl.MintJobToken(context.Background(), platform.InstallationRef{ID: 101}, platform.Repository{FullName: "acme/repo-001"}, "j")
	var tce *TokenCheckError
	if !errors.Is(err, ErrTokenCheck) || !errors.As(err, &tce) {
		t.Fatalf("err = %v, want a *TokenCheckError", err)
	}
	m := f.Mints()
	if len(m) != 1 || tce.Token.Value != m[0].Token || tce.Token.ExpiresAt.IsZero() || tce.MintedToken() != tce.Token {
		t.Fatalf("the error must carry the minted token and its expires_at")
	}
	if !f.TokenValid(m[0].Token) {
		t.Fatal("the fake must still hold the token valid after the failed revoke")
	}
	for _, s := range []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
		if strings.Contains(s, m[0].Token) {
			t.Fatalf("the error text holds the token: %s", s)
		}
	}
	// The revoke passes: the error carries no token.
	_, err = cl.MintJobToken(context.Background(), platform.InstallationRef{ID: 101}, platform.Repository{FullName: "acme/repo-001"}, "j")
	if !errors.As(err, &tce) || tce.Token.Value != "" {
		t.Fatalf("err = %v; a revoked token must not be in the error", err)
	}
}

// TestRevokeJobToken: DELETE /installation/token with the token itself; 204
// and 401 are done; a 5xx is a retryable error (Spec 5.5.3).
func TestRevokeJobToken(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	c := newTestClient(t, f, nil)
	ctx := context.Background()
	repo := platform.Repository{FullName: "acme/repo-001"}
	tok, err := c.MintJobToken(ctx, platform.InstallationRef{ID: 101}, repo, "j")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RevokeJobToken(ctx, repo, "j", tok); err != nil {
		t.Fatal(err)
	}
	if f.TokenValid(tok.Value) || len(f.Revoked()) != 1 {
		t.Error("the token must be invalid after the revoke")
	}
	if err := c.RevokeJobToken(ctx, repo, "j", tok); err != nil {
		t.Errorf("a second revoke (401) must be done: %v", err)
	}
	if err := c.RevokeJobToken(ctx, repo, "j", platform.JobToken{}); err != nil {
		t.Errorf("empty token: %v", err)
	}
	tok2, err := c.MintJobToken(ctx, platform.InstallationRef{ID: 101}, repo, "j2")
	if err != nil {
		t.Fatal(err)
	}
	f.FailNext("DELETE /installation/token", http.StatusBadGateway)
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond) // no retry wait fits (Spec 6.13)
	defer cancel()
	err = c.RevokeJobToken(short, repo, "j2", tok2)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || !apiErr.Retryable() || !f.TokenValid(tok2.Value) {
		t.Errorf("5xx: %v", err)
	}
	for _, r := range f.Requests() {
		if r.Method == http.MethodDelete && r.Path != "/installation/token" {
			t.Errorf("revoke path %s", r.Path)
		}
	}
}

// TestRateLimit: GET /rate_limit with an installation token (Spec 6.7).
func TestRateLimit(t *testing.T) {
	f := newFake(t, fakegh.Config{RateLimit: map[string]any{
		"resources": map[string]any{"core": map[string]any{"limit": 5000, "used": 10, "remaining": 4990, "reset": 1764417600}},
		"rate":      map[string]any{"limit": 5000, "used": 10, "remaining": 4990, "reset": 1764417600},
	}})
	c := newTestClient(t, f, nil)
	s, err := c.RateLimit(context.Background(), platform.InstallationRef{ID: 101})
	if err != nil {
		t.Fatal(err)
	}
	if s.Resources["core"] != (platform.RateLimitResource{Limit: 5000, Used: 10, Remaining: 4990, Reset: 1764417600}) || s.Rate.Remaining != 4990 {
		t.Errorf("snapshot %+v", s)
	}
}

// TestTypedErrors: 401, 404 and the rate-limit answers map to the typed
// errors of Spec 4.1.1; a rate limit carries the reset time.
func TestTypedErrors(t *testing.T) {
	reset := time.Date(2026, 11, 29, 13, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/401":
			w.WriteHeader(http.StatusUnauthorized)
		case "/404":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		case "/primary":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
		case "/secondary":
			w.Header().Set("Retry-After", "120") // longer than the retry cap: surfaced
			w.WriteHeader(http.StatusTooManyRequests)
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	key := newFake(t, fakegh.Config{}).Key
	c, err := newClient(Options{Endpoint: srv.URL + "/", HTTPClient: srv.Client(), Now: func() time.Time { return now }}.withDefaults(), 1, key, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	get := func(p string) error {
		_, err := c.getJSON(context.Background(), p, c.appAuth, nil)
		return err
	}
	if err := get("/401"); !errors.Is(err, platform.ErrUnauthorized) {
		t.Errorf("401: %v", err)
	}
	if err := get("/404"); !errors.Is(err, platform.ErrNotFound) || !strings.Contains(err.Error(), "Not Found") {
		t.Errorf("404: %v", err)
	}
	var rl *platform.RateLimitedError
	if err := get("/primary"); !errors.As(err, &rl) || !rl.Reset.Equal(reset) || !errors.Is(err, platform.ErrRateLimited) {
		t.Errorf("primary: %v", err)
	}
	if err := get("/secondary"); !errors.As(err, &rl) || !rl.Reset.Equal(now.Add(2*time.Minute)) {
		t.Errorf("secondary: %v", err)
	}
	if err := get("/forbidden"); err == nil || errors.Is(err, platform.ErrRateLimited) || errors.Is(err, platform.ErrUnauthorized) {
		t.Errorf("403: %v", err)
	}
}

// TestDeliveries: the delivery list follows the cursor of the Link header,
// newest first, and the redelivery takes the numeric id (Spec 4.2.6, R-12).
func TestDeliveries(t *testing.T) {
	base := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	var ds []fakegh.Delivery
	for i := 1; i <= 150; i++ {
		ds = append(ds, fakegh.Delivery{ID: int64(9000 + i), GUID: fmt.Sprintf("guid-%d", i), DeliveredAt: base.Add(time.Duration(i) * time.Minute), Status: "OK", Event: "push"})
	}
	f := newFake(t, fakegh.Config{Deliveries: ds})
	c := newTestClient(t, f, nil)
	var got []HookDelivery
	err := c.ListDeliveries(context.Background(), func(p []HookDelivery) (bool, error) {
		got = append(got, p...)
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 150 || got[0].GUID != "guid-150" || got[0].ID != 9150 || !got[0].DeliveredAt.Equal(base.Add(150*time.Minute)) ||
		got[0].Status != DeliveryStatusOK || got[149].GUID != "guid-1" {
		t.Errorf("deliveries %d, first %+v", len(got), got[0])
	}
	pages := 0
	for _, r := range f.Requests() {
		if r.Path == "/app/hook/deliveries" {
			pages++
			if r.Auth != "app" || !strings.Contains(r.RawQuery, "per_page=100") {
				t.Errorf("request %+v", r)
			}
		}
	}
	if pages != 2 {
		t.Errorf("pages %d", pages)
	}
	pages = 0
	if err := c.ListDeliveries(context.Background(), func([]HookDelivery) (bool, error) { pages++; return false, nil }); err != nil || pages != 1 {
		t.Errorf("stop: %v after %d pages", err, pages)
	}
	if err := c.Redeliver(context.Background(), 9042); err != nil {
		t.Fatal(err)
	}
	if r := f.Redelivered(); len(r) != 1 || r[0] != 9042 {
		t.Errorf("redelivered %v", r)
	}
	if err := c.Redeliver(context.Background(), 1); !errors.Is(err, platform.ErrNotFound) {
		t.Errorf("unknown id: %v", err)
	}
}

// TestNextLinkOrigin: a next link to another origin is ignored, or
// rewritten with github.rebasePaginationLinks (Spec 4.1.3, EE-006).
func TestNextLinkOrigin(t *testing.T) {
	key := newFake(t, fakegh.Config{}).Key
	for _, rebase := range []bool{false, true} {
		c, err := newClient(Options{Endpoint: "https://ghes.example.com/api/v3/", RebasePaginationLinks: rebase}.withDefaults(), 1, key, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		h := http.Header{}
		h.Set("Link", `<https://ghes.example.com/api/v3/app/hook/deliveries?cursor=x>; rel="next", <https://ghes.example.com/api/v3/x>; rel="last"`)
		if got := c.nextLink(h); got != "https://ghes.example.com/api/v3/app/hook/deliveries?cursor=x" {
			t.Errorf("same origin: %q", got)
		}
		h.Set("Link", `<https://internal.example.com:8443/api/v3/app/hook/deliveries?cursor=y>; rel="next"`)
		want := ""
		if rebase {
			want = "https://ghes.example.com/api/v3/app/hook/deliveries?cursor=y"
		}
		if got := c.nextLink(h); got != want {
			t.Errorf("rebase %v: %q, want %q", rebase, got, want)
		}
		if got := c.nextLink(http.Header{}); got != "" {
			t.Errorf("no link: %q", got)
		}
	}
}

// TestJobPlatformConfig: the platform keys of config.json (Spec 5.4.1), the
// github.com host rule (EE-007) and the pagination env line (EE-006).
func TestJobPlatformConfig(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	c := newTestClient(t, f, nil)
	bot := platform.Bot{UserID: 7, Login: "coderpunch-plumbline[bot]", GitAuthor: "coderpunch-plumbline[bot] <7+coderpunch-plumbline[bot]@users.noreply.github.com>"}
	got := c.JobPlatformConfig(platform.Repository{FullName: "acme/app"}, bot, platform.JobToken{Value: "ghs_x"})
	if got.Platform != "github" || got.Endpoint != f.Endpoint() || got.Username != bot.Login || got.GitAuthor != bot.GitAuthor ||
		got.HostRules != nil || got.Env != nil {
		t.Errorf("config %+v", got)
	}
	tokenFile := filepath.Join(t.TempDir(), "com-token")
	if err := os.WriteFile(tokenFile, []byte("ghp_readonly\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c2 := newTestClient(t, f, func(o *Options, cr *platform.ControllerCredentials) {
		o.RebasePaginationLinks = true
		cr.GitHubComTokenFile = tokenFile
	})
	got = c2.JobPlatformConfig(platform.Repository{}, bot, platform.JobToken{})
	if len(got.HostRules) != 1 || got.HostRules[0]["matchHost"] != "github.com" || got.HostRules[0]["token"] != "ghp_readonly" ||
		got.Env["RENOVATE_X_REBASE_PAGINATION_LINKS"] != "true" {
		t.Errorf("config %+v", got)
	}
}

// TestEndpointForms: the GHES path prefix and a GHE.com host name use the
// right base URL and git host (Spec 4.1.3; UT-23 is the M7 acceptance).
func TestEndpointForms(t *testing.T) {
	ghes := newFake(t, fakegh.Config{Prefix: "/api/v3"})
	c := newTestClient(t, ghes, nil)
	if !strings.HasSuffix(ghes.Endpoint(), "/api/v3/") {
		t.Fatalf("endpoint %s", ghes.Endpoint())
	}
	ctx := context.Background()
	if _, err := c.Bot(ctx); err != nil {
		t.Fatalf("GHES bot: %v", err)
	}
	if _, err := c.MintJobToken(ctx, platform.InstallationRef{ID: 101}, platform.Repository{FullName: "acme/repo-001"}, "j"); err != nil {
		t.Fatalf("GHES mint: %v", err)
	}
	if c.GitHost() != "127.0.0.1" {
		t.Errorf("GHES git host %q", c.GitHost())
	}

	ghe := newFake(t, fakegh.Config{})
	c = newTestClient(t, ghe, func(o *Options, _ *platform.ControllerCredentials) {
		o.Endpoint = "http://api.acme.ghe.com/"
		o.HTTPClient = &http.Client{Transport: ghe.Transport()}
	})
	bot, err := c.Bot(ctx)
	if err != nil {
		t.Fatalf("GHE.com bot: %v", err)
	}
	if c.GitHost() != "acme.ghe.com" || !strings.HasSuffix(bot.GitAuthor, "@users.noreply.acme.ghe.com>") {
		t.Errorf("GHE.com git host %q, gitAuthor %q", c.GitHost(), bot.GitAuthor)
	}
}

// TestFactory: the parts of the GitHub factory (Spec 4.1.1).
func TestFactory(t *testing.T) {
	f := newFake(t, fakegh.Config{})
	fac, err := NewFactory(Options{Endpoint: f.Endpoint(), HTTPClient: f.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if fac.Kind() != platform.KindGitHub {
		t.Error("kind")
	}
	cr := creds(t, f)
	d, err := fac.NewDiscoverer(cr)
	if err != nil {
		t.Fatal(err)
	}
	ci, _ := fac.NewCredentialIssuer(cr)
	rl, _ := fac.NewRateLimiter(cr)
	if d.(*Client) != ci.(*Client) || ci.(*Client) != rl.(*Client) {
		t.Error("the controller parts must share one client")
	}
	if _, ok := d.(Redeliverer); !ok {
		t.Error("the discoverer must have the delivery calls")
	}
	if _, err := fac.NewDiscoverer(platform.ControllerCredentials{}); err == nil {
		t.Error("credentials without a key must be refused")
	}
	hr, err := fac.NewHookReconciler(cr)
	if err != nil || hr.ReconcileHooks(context.Background(), platform.Repository{}) != nil || hr.RemoveHooks(context.Background(), platform.Repository{}) != nil {
		t.Error("the GitHub hook reconciler is a no-operation")
	}
	rb, err := fac.NewRBACLookup()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rb.Identity(context.Background(), "t"); !errors.Is(err, platform.ErrNotSupported) {
		t.Errorf("RBAC: %v", err)
	}
	if _, err := rb.RepoRole(context.Background(), "t", "a/b"); !errors.Is(err, platform.ErrNotSupported) {
		t.Errorf("RBAC: %v", err)
	}
	if _, err := rb.OrgRole(context.Background(), "t", "a"); !errors.Is(err, platform.ErrNotSupported) {
		t.Errorf("RBAC: %v", err)
	}
	if v, err := fac.NewWebhookVerifier([]byte("s")); err != nil || v == nil {
		t.Errorf("verifier: %v", err)
	}
	if _, ok := fac.NewEventMapper().(Mapper); !ok {
		t.Error("mapper")
	}
	if _, err := NewFactory(Options{Endpoint: "https://api.github.com"}); err == nil {
		t.Error("an endpoint without / must stop the start")
	}
	def, _ := NewFactory(Options{})
	if def.opts.Endpoint != DefaultEndpoint {
		t.Errorf("default endpoint %q", def.opts.Endpoint)
	}
}
