// Package ghapp is a GitHub App client for github.com, GHE Cloud with data
// residency (api.SUBDOMAIN.ghe.com) and GHES. It mints app JWTs (RS256 via
// crypto/rsa) and installation tokens.
package ghapp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/httpx"
)

const (
	jwtTTL            = 9 * time.Minute // GitHub allows at most 10
	tokenExpiryMargin = 5 * time.Minute
	apiVersion        = "2022-11-28"
)

// AuthApp is the sentinel auth value meaning "use the app JWT".
const AuthApp = "app"

type cached struct {
	value     string
	expiresAt time.Time
}

type App struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

type Installation struct {
	ID          int64      `json:"id"`
	SuspendedAt *time.Time `json:"suspended_at"`
}

type Client struct {
	appID  string
	key    *rsa.PrivateKey
	apiURL string
	http   *http.Client
	log    *slog.Logger

	mu         sync.Mutex
	jwt        cached
	instTokens map[int64]cached
	appInfo    *App
	botUserID  int64
}

func New(appID string, key *rsa.PrivateKey, apiURL string, httpClient *http.Client, log *slog.Logger) *Client {
	return &Client{
		appID:      appID,
		key:        key,
		apiURL:     apiURL,
		http:       httpClient,
		log:        log,
		instTokens: map[int64]cached{},
	}
}

func b64url(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(data)
}

// AppJWT returns a (cached) short-lived RS256 JWT authenticating as the App.
func (c *Client) AppJWT() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.jwt.value != "" && time.Until(c.jwt.expiresAt) > time.Minute {
		return c.jwt.value, nil
	}
	now := time.Now()
	header := b64url([]byte(`{"alg":"RS256","typ":"JWT"}`))
	// iat is backdated 60s to tolerate clock drift between us and GitHub.
	payload := b64url(fmt.Appendf(nil, `{"iat":%d,"exp":%d,"iss":%q}`,
		now.Unix()-60, now.Add(jwtTTL).Unix(), c.appID))
	signingInput := header + "." + payload
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("signing app JWT: %w", err)
	}
	c.jwt = cached{value: signingInput + "." + b64url(sig), expiresAt: now.Add(jwtTTL)}
	return c.jwt.value, nil
}

// api performs a GitHub API request. auth is AuthApp (use the app JWT) or an
// installation token. out may be nil.
func (c *Client) api(method, path, auth string, out any) error {
	resp, err := httpx.DoWithRetry(c.http, func() (*http.Request, error) {
		req, err := http.NewRequest(method, c.apiURL+path, nil)
		if err != nil {
			return nil, err
		}
		token := auth
		if auth == AuthApp {
			if token, err = c.AppJWT(); err != nil {
				return nil, err
			}
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "renovate-orchestrator")
		req.Header.Set("X-GitHub-Api-Version", apiVersion)
		req.Header.Set("Authorization", "Bearer "+token)
		return req, nil
	}, c.log)
	if err != nil {
		return err
	}
	return httpx.ExpectJSON(resp, out, method+" "+path)
}

// GetApp validates credentials and returns app metadata (cached).
func (c *Client) GetApp() (*App, error) {
	c.mu.Lock()
	if c.appInfo != nil {
		defer c.mu.Unlock()
		return c.appInfo, nil
	}
	c.mu.Unlock()

	var app App
	if err := c.api(http.MethodGet, "/app", AuthApp, &app); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.appInfo = &app
	c.mu.Unlock()
	c.log.Info("authenticated as GitHub App", "appId", app.ID, "slug", app.Slug)
	return &app, nil
}

// BotLogin returns the app's bot user login ("slug[bot]").
func (c *Client) BotLogin() (string, error) {
	app, err := c.GetApp()
	if err != nil {
		return "", err
	}
	return app.Slug + "[bot]", nil
}

// BotUserID resolves the numeric user id of the app's bot account — unlike
// the login, it survives App renames, so webhook loop prevention prefers it.
// /users/* is not an app-JWT endpoint, so this needs an installation token
// (any installation will do); with zero installations it fails and the caller
// falls back to login matching. Cached after the first success.
func (c *Client) BotUserID() (int64, error) {
	c.mu.Lock()
	if c.botUserID != 0 {
		defer c.mu.Unlock()
		return c.botUserID, nil
	}
	c.mu.Unlock()

	login, err := c.BotLogin()
	if err != nil {
		return 0, err
	}
	installations, err := c.ListInstallations()
	if err != nil {
		return 0, err
	}
	if len(installations) == 0 {
		return 0, errors.New("cannot resolve bot user id: the app has no installations yet")
	}
	token, err := c.InstallationToken(installations[0].ID, false)
	if err != nil {
		return 0, err
	}
	var user struct {
		ID int64 `json:"id"`
	}
	if err := c.api(http.MethodGet, "/users/"+url.PathEscape(login), token, &user); err != nil {
		return 0, fmt.Errorf("resolving bot user id: %w", err)
	}
	if user.ID == 0 {
		return 0, fmt.Errorf("resolving bot user id: /users/%s returned no id", login)
	}
	c.mu.Lock()
	c.botUserID = user.ID
	c.mu.Unlock()
	c.log.Info("resolved bot user id for webhook loop prevention", "login", login, "id", user.ID)
	return user.ID, nil
}

func (c *Client) ListInstallations() ([]Installation, error) {
	var all []Installation
	for page := 1; ; page++ {
		var batch []Installation
		path := fmt.Sprintf("/app/installations?per_page=100&page=%d", page)
		if err := c.api(http.MethodGet, path, AuthApp, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			return all, nil
		}
	}
}

// FindInstallationForRepo resolves the installation covering "owner/name".
func (c *Client) FindInstallationForRepo(repoFullName string) (int64, error) {
	// Reject dot-only path segments (URL traversal), not ".." anywhere:
	// GitHub allows consecutive dots inside a name ("owner/my..lib").
	for _, seg := range strings.Split(repoFullName, "/") {
		if strings.Trim(seg, ".") == "" {
			return 0, fmt.Errorf("suspicious repository name: %q", repoFullName)
		}
	}
	var installation Installation
	if err := c.api(http.MethodGet, "/repos/"+repoFullName+"/installation", AuthApp, &installation); err != nil {
		return 0, err
	}
	return installation.ID, nil
}

// InstallationToken returns an installation access token. With fresh=true a
// new token is always minted — use for tokens handed to long renovate runs
// (installation tokens live only 1 hour and a cached one may be near expiry);
// the cache is fine for the orchestrator's own short API calls.
func (c *Client) InstallationToken(installationID int64, fresh bool) (string, error) {
	c.mu.Lock()
	if t, ok := c.instTokens[installationID]; ok && !fresh && time.Until(t.expiresAt) > tokenExpiryMargin {
		c.mu.Unlock()
		return t.value, nil
	}
	c.mu.Unlock()

	var data struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installationID)
	if err := c.api(http.MethodPost, path, AuthApp, &data); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.instTokens[installationID] = cached{value: data.Token, expiresAt: data.ExpiresAt}
	c.mu.Unlock()
	c.log.Debug("minted installation token", "installationId", installationID, "expiresAt", data.ExpiresAt)
	return data.Token, nil
}
