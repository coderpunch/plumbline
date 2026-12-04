package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/httpx"
	"github.com/coderpunch/plumbline/internal/platform"
)

// Constants of the ported client (prototype:internal/ghapp/ghapp.go:L24-L27; Spec 5.5.4).
const (
	jwtTTL            = 9 * time.Minute // GitHub allows at most 10
	jwtBackdate       = 60 * time.Second
	jwtRenewMargin    = time.Minute     // cached until 1 minute before expiry (Spec 5.5.4)
	tokenExpiryMargin = 5 * time.Minute // own installation tokens (Spec 2.8.3 ghapp)
	apiVersion        = "2022-11-28"
	acceptHeader      = "application/vnd.github+json"
	pageSize          = 100
	// maxResponseBytes bounds one API answer. Design choice: the prototype
	// limit of httpx.ExpectJSON (4 MiB).
	maxResponseBytes = 4 << 20
)

// syncPermissions is the permission body of the controller's own token:
// App Sync, the bot lookup and GET /rate_limit (Spec 4.1.2, Spec 4.2.2 step 6).
var syncPermissions = Permissions{"metadata": "read"}

// Client is the GitHub App client of plumbline-controller. It implements
// platform.Discoverer, platform.CredentialIssuer and platform.RateLimiter,
// and the delivery calls of App Sync (Spec 4.2.6). It is a port of
// prototype:internal/ghapp (Spec 2.8.3, Spec 5.5.4).
type Client struct {
	appID        int64
	key          *rsa.PrivateKey
	apiURL       *url.URL // endpoint without the "/" at the end
	gitHost      string
	userAgent    string
	http         *http.Client
	log          *slog.Logger
	now          func() time.Time
	rebaseLinks  bool
	botUserID    int64  // github.botUserId; 0 resolves it (EE-005)
	comToken     string // github.githubComTokenFile value (M7, EE-007); never logged
	minTokenLife time.Duration

	mu         sync.Mutex
	jwt        cachedToken
	instTokens map[int64]cachedToken
	app        *AppInfo
	bot        *platform.Bot
}

type cachedToken struct {
	value     string
	expiresAt time.Time
}

// AppInfo is the answer of GET /app (Spec 4.1.2 start check).
type AppInfo struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// NewClient builds the controller client from the controller credentials. It
// reads and parses the App key file (Spec 4.1.2 start check 1).
func NewClient(o Options, c platform.ControllerCredentials) (*Client, error) {
	o = o.withDefaults()
	if c.GitHubAppID <= 0 {
		return nil, errors.New("github: github.appId is not set")
	}
	if c.GitHubAppKeyFile == "" {
		return nil, errors.New("github: github.appKeyFile is not set")
	}
	pemData, err := o.ReadFile(c.GitHubAppKeyFile)
	if err != nil {
		return nil, fmt.Errorf("github: reading the App key file: %w", err)
	}
	key, err := config.ParsePrivateKey(pemData)
	if err != nil {
		return nil, fmt.Errorf("github: App key file %s: %w", c.GitHubAppKeyFile, err)
	}
	var comToken string
	if c.GitHubComTokenFile != "" {
		data, err := o.ReadFile(c.GitHubComTokenFile)
		if err != nil {
			return nil, fmt.Errorf("github: reading github.githubComTokenFile: %w", err)
		}
		comToken = strings.TrimSpace(string(data))
	}
	return newClient(o, c.GitHubAppID, key, c.GitHubBotUserID, comToken)
}

func newClient(o Options, appID int64, key *rsa.PrivateKey, botUserID int64, comToken string) (*Client, error) {
	api, gitHost, err := parseEndpoint(o.Endpoint)
	if err != nil {
		return nil, err
	}
	return &Client{
		appID:        appID,
		key:          key,
		apiURL:       api,
		gitHost:      gitHost,
		userAgent:    userAgent(o.Version),
		http:         observedClient(o.HTTPClient, api.Path, o.Observe),
		log:          o.Logger,
		now:          o.Now,
		rebaseLinks:  o.RebasePaginationLinks,
		botUserID:    botUserID,
		comToken:     comToken,
		minTokenLife: o.MinJobTokenLife,
		instTokens:   map[int64]cachedToken{},
	}, nil
}

// parseEndpoint checks the endpoint (Spec 4.1.2: it must end with "/") and
// derives the git host (Spec 4.1.3; prototype:internal/config/config.go:L152-L172).
func parseEndpoint(endpoint string) (*url.URL, string, error) {
	if !strings.HasSuffix(endpoint, "/") {
		return nil, "", fmt.Errorf("github: endpoint %q must end with /", endpoint)
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, "", fmt.Errorf("github: endpoint %q is not an http(s) URL", endpoint)
	}
	host, err := config.DeriveGitHost(endpoint)
	if err != nil {
		return nil, "", fmt.Errorf("github: endpoint: %w", err)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawQuery, u.Fragment = "", ""
	return u, host, nil
}

// userAgent is the user agent of the server roles (Spec 4.1.2, EE-011, ADR-019).
func userAgent(version string) string { return "plumbline/" + version }

// GitHost returns the git host of the endpoint (Spec 4.1.3).
func (c *Client) GitHost() string { return c.gitHost }

func b64url(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

// AppJWT returns a cached, short-lived RS256 JWT that authenticates as the
// App: iat 60 s in the past, a life of 9 minutes, renewed 1 minute before
// the expiry (prototype:internal/ghapp/ghapp.go:L78-L97; Spec 5.5.4).
func (c *Client) AppJWT() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.jwt.value != "" && c.jwt.expiresAt.Sub(now) > jwtRenewMargin {
		return c.jwt.value, nil
	}
	header := b64url([]byte(`{"alg":"RS256","typ":"JWT"}`))
	// iat is backdated 60 s against a clock difference with GitHub.
	payload := b64url(fmt.Appendf(nil, `{"iat":%d,"exp":%d,"iss":%q}`,
		now.Add(-jwtBackdate).Unix(), now.Add(jwtTTL).Unix(), strconv.FormatInt(c.appID, 10)))
	signingInput := header + "." + payload
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("github: signing the App JWT: %w", err)
	}
	c.jwt = cachedToken{value: signingInput + "." + b64url(sig), expiresAt: now.Add(jwtTTL)}
	return c.jwt.value, nil
}

// auth gives the bearer token of one request.
type auth func() (string, error)

func (c *Client) appAuth() (string, error) { return c.AppJWT() }

func tokenAuth(token string) auth { return func() (string, error) { return token, nil } }

// APIError is a GitHub answer outside 2xx. It matches platform.ErrNotFound,
// platform.ErrUnauthorized or platform.ErrRateLimited with errors.Is where the
// status says so (Spec 4.1.1 typed errors). The message is the "message"
// field of the GitHub body; it never holds a token.
type APIError struct {
	Method  string
	Path    string // without the query
	Status  int
	Message string
	kind    error                      // a platform sentinel or nil
	limited *platform.RateLimitedError // set for a rate-limit answer
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("github: %s %s: HTTP %d", e.Method, e.Path, e.Status)
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// Unwrap gives the typed error of Spec 4.1.1.
func (e *APIError) Unwrap() error {
	if e.limited != nil {
		return e.limited
	}
	return e.kind
}

// Retryable reports whether the answer is a server error (5xx), which a
// caller can retry (Spec 5.5.3 revoke rule).
func (e *APIError) Retryable() bool { return e.Status >= 500 }

// request is one API call.
type request struct {
	method string
	path   string // "/app/installations?…" relative to the endpoint, or an absolute next link
	auth   auth
	body   any // JSON body or nil
}

// response is the answer of a 2xx call.
type response struct {
	status int
	header http.Header
	body   []byte
}

// do sends one request through the retry helper of httpx with the headers of
// the prototype (prototype:internal/ghapp/ghapp.go:L101-L123; Spec 4.1.2,
// Spec 5.5.4). An answer outside 2xx gives an *APIError.
func (c *Client) do(ctx context.Context, r request) (*response, error) {
	target, err := c.resolve(r.path)
	if err != nil {
		return nil, err
	}
	var payload []byte
	if r.body != nil {
		if payload, err = json.Marshal(r.body); err != nil {
			return nil, fmt.Errorf("github: encoding the request body: %w", err)
		}
	}
	resp, err := httpx.DoWithRetry(c.http, func() (*http.Request, error) {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, r.method, target.String(), body)
		if err != nil {
			return nil, err
		}
		token, err := r.auth()
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", acceptHeader)
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("X-GitHub-Api-Version", apiVersion)
		req.Header.Set("Authorization", "Bearer "+token)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, nil
	}, c.log)
	if err != nil {
		return nil, fmt.Errorf("github: %s %s: %w", r.method, target.Path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("github: %s %s: reading the answer: %w", r.method, target.Path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, c.apiError(r.method, target.Path, resp, data)
	}
	return &response{status: resp.StatusCode, header: resp.Header, body: data}, nil
}

// resolve gives the URL of a path. An absolute URL is a next link of a page
// (Spec 4.1.3 pagination rule).
func (c *Client) resolve(p string) (*url.URL, error) {
	if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return url.Parse(p)
	}
	return url.Parse(c.apiURL.String() + p)
}

// apiError maps a status to the typed errors of Spec 4.1.1.
func (c *Client) apiError(method, path string, resp *http.Response, body []byte) error {
	e := &APIError{Method: method, Path: path, Status: resp.StatusCode}
	var msg struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &msg) == nil {
		e.Message = truncate(msg.Message, 200)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		e.kind = platform.ErrUnauthorized
	case resp.StatusCode == http.StatusNotFound:
		e.kind = platform.ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode == http.StatusForbidden &&
			(resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != ""):
		e.limited = &platform.RateLimitedError{Reset: c.resetTime(resp.Header)}
	}
	return e
}

// resetTime reads the reset time of a rate-limit answer: Retry-After for a
// secondary limit, else X-RateLimit-Reset (Unix seconds). Design choice:
// without either header, the reset is one minute from now.
func (c *Client) resetTime(h http.Header) time.Time {
	now := c.now()
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil && s >= 0 {
		return now.Add(time.Duration(s) * time.Second)
	}
	if s, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && s > 0 {
		return time.Unix(s, 0)
	}
	return now.Add(time.Minute)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// getJSON is do with a GET and a decode of the answer into out.
func (c *Client) getJSON(ctx context.Context, path string, a auth, out any) (*response, error) {
	resp, err := c.do(ctx, request{method: http.MethodGet, path: path, auth: a})
	if err != nil {
		return nil, err
	}
	if err := decode(resp, out, http.MethodGet, path); err != nil {
		return nil, err
	}
	return resp, nil
}

// decode reads a JSON answer. The error never quotes the body, because an
// answer can hold a token (Spec 11 rule: never log a token value).
func decode(resp *response, out any, method, path string) error {
	if out == nil || len(resp.body) == 0 {
		return nil
	}
	if err := json.Unmarshal(resp.body, out); err != nil {
		return fmt.Errorf("github: %s %s: the answer is not valid JSON: %w", method, stripQuery(path), err)
	}
	return nil
}

func stripQuery(p string) string {
	if i := strings.IndexByte(p, '?'); i >= 0 {
		return p[:i]
	}
	return p
}

// nextLink returns the rel="next" link of a Link header, or "". A link to
// another origin is rewritten to the origin of the endpoint with
// github.rebasePaginationLinks, else ignored (Spec 4.1.3, EE-006).
func (c *Client) nextLink(h http.Header) string {
	for _, part := range strings.Split(h.Get("Link"), ",") {
		segs := strings.Split(part, ";")
		if len(segs) < 2 {
			continue
		}
		isNext := false
		for _, p := range segs[1:] {
			if strings.TrimSpace(p) == `rel="next"` {
				isNext = true
			}
		}
		if !isNext {
			continue
		}
		raw := strings.Trim(strings.TrimSpace(segs[0]), "<>")
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return ""
		}
		if u.Scheme != c.apiURL.Scheme || u.Host != c.apiURL.Host {
			if !c.rebaseLinks {
				c.log.Warn("github: ignored a next link to another origin", "host", u.Host)
				return ""
			}
			u.Scheme, u.Host = c.apiURL.Scheme, c.apiURL.Host
		}
		return u.String()
	}
	return ""
}

// installationToken returns the controller's own installation token with
// permissions {"metadata": "read"}, cached with a 5-minute margin. Only the
// controller's own calls use it: App Sync, the bot lookup and GET /rate_limit
// (Spec 2.8.3 ghapp, Spec 4.2.2 step 6, Spec 5.5.4). A job never gets it.
func (c *Client) installationToken(ctx context.Context, installationID int64) (string, error) {
	c.mu.Lock()
	t, ok := c.instTokens[installationID]
	c.mu.Unlock()
	if ok && t.expiresAt.Sub(c.now()) > tokenExpiryMargin {
		return t.value, nil
	}
	res, err := c.mint(ctx, installationID, mintBody{Permissions: syncPermissions})
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.instTokens[installationID] = cachedToken{value: res.Token, expiresAt: res.ExpiresAt}
	c.mu.Unlock()
	c.log.Debug("github: minted the controller installation token", "installationId", installationID, "expiresAt", res.ExpiresAt)
	return res.Token, nil
}
