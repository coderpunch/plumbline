// Package rbac is the GitHub RBAC of plumbline-api (Spec 8.4, EE-170 to
// EE-175): the resolution of the platform user of a personal access token
// (auth.PlatformResolver), the organization and repository scopes from the
// GitHub calls with the token of the caller, the caches of Spec 8.4, and the
// Authorizer over the static grants plus the platform scopes. It never uses
// the App key: plumbline-api does not hold it (ADR-013).
package rbac

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Lookup is the call that gives the repository scope (Spec 8.4 "Lookup
// method for the repository scope").
type Lookup uint8

const (
	// LookupCollaboratorPermission is the EE call GET
	// /repos/{owner}/{repo}/collaborators/{username}/permission.
	LookupCollaboratorPermission Lookup = iota
	// LookupRepoPermissions is GET /repos/{owner}/{repo} with the
	// permissions object of the answer.
	LookupRepoPermissions
)

// LookupMethod is the release constant of Spec 8.4: the default is the EE
// call. A release turns on LookupRepoPermissions only after a record of
// spike SP-21 shows that GitHub refuses the EE call (ADR-037, M3 critic
// addition C-1).
const LookupMethod = LookupCollaboratorPermission

// The initial values of Spec 8.4.
const (
	// CallTimeout is the timeout of one GitHub call: no answer within it
	// counts as 429 (rbac-unavailable).
	CallTimeout = 10 * time.Second
	// MaxPages is the most pages of a list call (thus 1,000 memberships).
	MaxPages = 10
	// RefusedTTL is the lifetime of the refused-token cache.
	RefusedTTL = 5 * time.Minute
	// DefaultMaxEntries is rbac.cacheMaxEntries when the value is not set.
	DefaultMaxEntries = 10000
)

// The route templates of the RBAC calls: the endpoint label of
// plumbline_github_requests_total (Spec 10.4.2). No label holds a token or
// a user name.
const (
	EndpointUser                   = "/user"
	EndpointMemberships            = "/user/memberships/orgs"
	EndpointCollaboratorPermission = "/repos/{owner}/{repo}/collaborators/{username}/permission"
	EndpointRepo                   = "/repos/{owner}/{repo}"
)

// codeError is the code label of a call without an answer (the value of
// the GitHub client of the controller, Spec 10.4.2, D-7).
const codeError = "error"

// maxBody bounds the answer body of one call.
const maxBody = 4 << 20

// Visibility tells whether a repository is public: a row with
// repo.private = false needs no permission call for repo:read (Spec 8.4,
// EE-172).
type Visibility interface {
	Public(ctx context.Context, org, repo string) (bool, error)
}

// DBVisibility reads the column repo.private (Spec 3.2) as plumbline-api.
//
// Design choice: only an installed row counts; a removed repository can
// have changed its visibility since App Sync saw it.
type DBVisibility struct{ Pool *pgxpool.Pool }

// Public implements Visibility.
func (v DBVisibility) Public(ctx context.Context, org, repo string) (bool, error) {
	var public bool
	err := v.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM plumbline.repo
WHERE full_name_lower = lower($1) AND state = 'installed' AND NOT private)`, org+"/"+repo).Scan(&public)
	return public, err
}

// Options configure the GitHub RBAC.
type Options struct {
	// HTTP is the client of the calls with the client HTTPS options; never
	// the App key. nil: http.DefaultClient.
	HTTP *http.Client
	// BaseURL is the API endpoint: https://api.github.com or the GHES
	// endpoint with /api/v3 (the fake in tests).
	BaseURL string
	// UserAgent of the calls (Spec 4.1.2: plumbline/<version>).
	UserAgent string
	Config    config.RBAC
	// Metrics gets plumbline_rbac_cache_requests_total; nil: no counts.
	Metrics *metrics.API
	// GitHubRequests is plumbline_github_requests_total curried with the
	// role (labels endpoint, code); nil: no counts.
	GitHubRequests *prometheus.CounterVec
	// Visibility tells the public repositories; nil: each repository needs
	// the permission call.
	Visibility Visibility
	Log        *slog.Logger     // nil: slog.Default()
	Now        func() time.Time // nil: time.Now
}

// GitHub is the GitHub RBAC. It implements auth.PlatformResolver.
type GitHub struct {
	o       Options
	base    string // BaseURL without the "/" at the end
	host    *url.URL
	lookup  Lookup
	timeout time.Duration // CallTimeout; tests shorten it
	cache   *lru
}

var _ auth.PlatformResolver = (*GitHub)(nil)

// New returns the GitHub RBAC for o. The configuration check has already
// checked the endpoint (Spec 9.8); an endpoint that is not an absolute URL
// makes each call fail.
func New(o Options) *GitHub {
	base := strings.TrimSuffix(o.BaseURL, "/")
	host, err := url.Parse(base)
	if err != nil || host.Scheme == "" || host.Host == "" {
		host = nil
	}
	if o.HTTP == nil {
		o.HTTP = http.DefaultClient
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	n := o.Config.CacheMaxEntries
	if n <= 0 {
		n = DefaultMaxEntries
	}
	return &GitHub{o: o, base: base, host: host, lookup: LookupMethod, timeout: CallTimeout, cache: newLRU(n)}
}

// scopeTTL and identityTTL are the lifetimes of rbac.cacheTtl (Spec 8.4,
// Spec 9.2; config.Defaults sets 5m and 1h). A lifetime of 0s turns its
// cache off: no entry is kept, and a System operation calls GET /user each
// time because no identity entry is younger than 0s.
//
// Design choice: 0s means "no cache", as a 0s duration means "off"
// elsewhere in Spec 9.2; the value is never replaced by the default.
func (g *GitHub) scopeTTL() time.Duration { return g.o.Config.CacheTTL.RBAC }

func (g *GitHub) identityTTL() time.Duration { return g.o.Config.CacheTTL.RBACIdentity }

// count writes plumbline_rbac_cache_requests_total (Spec 10.4.4): cache
// identity or scope, result hit or miss. A lookup in the refused-token
// cache counts as identity (Spec 10.4.2).
func (g *GitHub) count(cache string, hit bool) {
	if g.o.Metrics == nil || g.o.Metrics.RBACCacheRequests == nil {
		return
	}
	r := "miss"
	if hit {
		r = "hit"
	}
	g.o.Metrics.RBACCacheRequests.WithLabelValues(cache, r).Inc()
}

// identity is the value of an rbac-identity entry.
type identity struct{ user auth.PlatformUser }

// Resolve implements auth.PlatformResolver (Spec 8.2 step 6, Spec 8.4 GET
// /user). A token in the refused-token cache gives auth.ErrUnauthenticated
// without a call. An identity entry younger than the rbac-identity lifetime
// answers without a call. Else GET /user: 200 gives login and id; 401, 403
// and 404 give auth.ErrUnauthenticated and a refused-token entry; 429, 5xx,
// a rate-limit 403 or the timeout give *auth.UnavailableError, which no
// cache keeps.
func (g *GitHub) Resolve(ctx context.Context, token string) (*auth.PlatformUser, error) {
	sum := sha256.Sum256([]byte(token))
	now := g.o.Now()
	if _, ok := g.cache.get(cacheKey{ns: nsRefused, sum: sum}, now); ok {
		g.count("identity", true)
		return nil, auth.ErrUnauthenticated
	}
	if e, ok := g.cache.get(cacheKey{ns: nsIdentity, sum: sum}, now); ok {
		g.count("identity", true)
		u := e.value.(identity).user
		return &u, nil
	}
	g.count("identity", false)
	return g.fetchUser(ctx, token, sum)
}

// UIGrants returns the system flag and the static grants of a session of
// the mode github for the GitHub user login (U-35 rule, Spec 8.5): the
// allowlist rbac.systemAllowedUsers gives system and the bypass list
// rbac.bypassUsers gives org:write@*, also when rbac.enabled is false. The
// scopes of the GitHub map come from the Authorizer. A GitHub account link
// of the modes oidc and gateway never uses it (Spec 8.4; Design choice: M4
// Q-23). The lists compare the login exactly, with case (as Spec 8.2).
func (g *GitHub) UIGrants(login string) (system bool, grants []auth.Grant) {
	system = slices.Contains(g.o.Config.SystemAllowedUsers, login)
	if slices.Contains(g.o.Config.BypassUsers, login) {
		grants = []auth.Grant{{Scope: auth.ScopeOrgWrite, Org: auth.Any}}
	}
	return system, grants
}

// fetchUser calls GET /user and keeps the answer in the caches.
func (g *GitHub) fetchUser(ctx context.Context, token string, sum [32]byte) (*auth.PlatformUser, error) {
	var body struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	}
	status, err := g.get(ctx, token, EndpointUser, "/user", &body)
	switch {
	case err != nil:
		return nil, err
	case status == http.StatusOK && body.Login != "" && body.ID > 0:
		u := auth.PlatformUser{ID: body.ID, Login: body.Login}
		g.cache.put(cacheKey{ns: nsIdentity, sum: sum}, identity{user: u}, g.o.Now(), g.identityTTL())
		return &u, nil
	case status == http.StatusOK:
		return nil, errors.New("rbac: GET /user gave no login or id")
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusNotFound:
		g.refuse(sum)
		return nil, auth.ErrUnauthenticated
	}
	return nil, fmt.Errorf("rbac: GET /user answered %d", status)
}

// refuse keeps a token that the platform refused (Spec 8.4: the
// refused-token cache keeps it for 5 minutes) and deletes its identity
// entry (U-54: a 401 on a scope refresh deletes the identity entry).
func (g *GitHub) refuse(sum [32]byte) {
	g.cache.delete(cacheKey{ns: nsIdentity, sum: sum})
	g.cache.put(cacheKey{ns: nsRefused, sum: sum}, true, g.o.Now(), RefusedTTL)
}

// freshIdentity applies the rule of Spec 8.4 for a System operation: the
// identity entry of the token counts only if it is younger than the rbac
// lifetime; else Plumbline calls GET /user again. A refused token gives
// auth.ErrUnauthenticated; a call without an answer gives
// *auth.UnavailableError and removes no identity entry (Spec 8.4). The
// system flag came from the login of the principal (Spec 8.2: the lists
// compare logins): a fresh answer with the same id and another login (a
// renamed GitHub account) gives auth.ErrForbidden, because the token is
// still valid; the next request takes the new login from the renewed
// identity entry.
func (g *GitHub) freshIdentity(ctx context.Context, p *auth.Principal) error {
	token, sum, ok := auth.PlatformToken(p)
	if !ok || p.Platform == nil {
		return auth.ErrForbidden
	}
	now := g.o.Now()
	if e, ok := g.cache.get(cacheKey{ns: nsIdentity, sum: sum}, now); ok && now.Sub(e.at) < g.scopeTTL() {
		g.count("identity", true)
		return nil
	}
	g.count("identity", false)
	u, err := g.fetchUser(ctx, token, sum)
	if err != nil {
		return err
	}
	switch {
	case u.ID != p.Platform.ID:
		return auth.ErrUnauthenticated
	case u.Login != p.Platform.Login:
		return auth.ErrForbidden
	}
	return nil
}

// orgScope returns the scope of the token on org (Spec 8.4: GET
// /user/memberships/orgs?state=active&per_page=100). One answer lists every
// organization of the token, so the cache keeps the whole list as one
// entry of the namespace rbac: an organization that the list does not have
// gives none without another call.
func (g *GitHub) orgScope(ctx context.Context, token string, sum [32]byte, org string) (auth.Scope, error) {
	k := cacheKey{ns: nsScope, sum: sum, obj: objOrgs}
	if e, ok := g.cache.get(k, g.o.Now()); ok {
		g.count("scope", true)
		return e.value.(map[string]auth.Scope)[strings.ToLower(org)], nil
	}
	g.count("scope", false)
	scopes, err := g.memberships(ctx, token, sum)
	if err != nil {
		return auth.ScopeNone, err
	}
	g.cache.put(k, scopes, g.o.Now(), g.scopeTTL())
	return scopes[strings.ToLower(org)], nil
}

// objOrgs is the cache object of the organization scopes of a token.
const objOrgs = "orgs"

// memberships lists the active memberships of the token, following the
// Link header for at most MaxPages pages; more pages give one warning and
// the rest is ignored (Spec 8.4). A 403 or 404 gives no membership (scope
// none, not an error).
func (g *GitHub) memberships(ctx context.Context, token string, sum [32]byte) (map[string]auth.Scope, error) {
	out := map[string]auth.Scope{}
	next, err := g.endpoint("/user/memberships/orgs", url.Values{"state": {"active"}, "per_page": {"100"}})
	if err != nil {
		return nil, err
	}
	for page := 1; next != nil; page++ {
		if page > MaxPages {
			g.o.Log.Warn("the organization memberships of a platform user have more pages than the limit; the rest is ignored",
				"maxPages", MaxPages)
			break
		}
		var items []struct {
			State        string `json:"state"`
			Role         string `json:"role"`
			Organization struct {
				Login string `json:"login"`
			} `json:"organization"`
		}
		status, link, err := g.do(ctx, token, EndpointMemberships, next, &items)
		switch {
		case err != nil:
			return nil, err
		case status == http.StatusUnauthorized:
			g.refuse(sum)
			return nil, auth.ErrUnauthenticated
		case status == http.StatusForbidden, status == http.StatusNotFound:
			return out, nil
		case status != http.StatusOK:
			return nil, fmt.Errorf("rbac: GET %s answered %d", EndpointMemberships, status)
		}
		for _, it := range items {
			if it.State != "" && it.State != "active" {
				continue
			}
			o := strings.ToLower(it.Organization.Login)
			if s := OrgScope(it.Role); orgLevel(s) > orgLevel(out[o]) {
				out[o] = s
			}
		}
		next = g.nextPage(link)
	}
	return out, nil
}

// repoScope returns the scope of the token on org/repo by the lookup
// method (Spec 8.4). A 403 or 404 gives none, which the cache keeps.
func (g *GitHub) repoScope(ctx context.Context, token string, sum [32]byte, login, org, repo string) (auth.Scope, error) {
	k := cacheKey{ns: nsScope, sum: sum, obj: "r:" + strings.ToLower(org+"/"+repo)}
	if e, ok := g.cache.get(k, g.o.Now()); ok {
		g.count("scope", true)
		return e.value.(auth.Scope), nil
	}
	g.count("scope", false)
	var (
		status int
		err    error
		s      auth.Scope
	)
	triage := g.o.Config.GitHubTriageScope
	path := "/repos/" + url.PathEscape(org) + "/" + url.PathEscape(repo)
	switch g.lookup {
	case LookupRepoPermissions:
		var body struct {
			Permissions Permissions `json:"permissions"`
		}
		status, err = g.get(ctx, token, EndpointRepo, path, &body)
		s = RepoScopeFromPermissions(body.Permissions, triage)
	default:
		var body struct {
			Permission string `json:"permission"`
			RoleName   string `json:"role_name"`
		}
		status, err = g.get(ctx, token, EndpointCollaboratorPermission,
			path+"/collaborators/"+url.PathEscape(login)+"/permission", &body)
		s = RepoScope(body.RoleName, body.Permission, triage)
	}
	switch {
	case err != nil:
		return auth.ScopeNone, err
	case status == http.StatusUnauthorized:
		g.refuse(sum)
		return auth.ScopeNone, auth.ErrUnauthenticated
	case status == http.StatusForbidden, status == http.StatusNotFound:
		s = auth.ScopeNone
	case status != http.StatusOK:
		return auth.ScopeNone, fmt.Errorf("rbac: GET %s answered %d", endpointOf(g.lookup), status)
	}
	g.cache.put(k, s, g.o.Now(), g.scopeTTL())
	return s, nil
}

func endpointOf(l Lookup) string {
	if l == LookupRepoPermissions {
		return EndpointRepo
	}
	return EndpointCollaboratorPermission
}

// endpoint returns the URL of an escaped API path below the base URL (with
// the GHES /api/v3 path).
func (g *GitHub) endpoint(escapedPath string, query url.Values) (*url.URL, error) {
	if g.host == nil {
		return nil, fmt.Errorf("rbac: the GitHub API endpoint %q is not an absolute URL", g.o.BaseURL)
	}
	u, err := url.Parse(g.base + escapedPath)
	if err != nil {
		return nil, fmt.Errorf("rbac: %w", err)
	}
	if query != nil {
		u.RawQuery = query.Encode()
	}
	return u, nil
}

// nextPage returns the URL of rel="next" of a Link header, or nil. The URL
// must have the scheme and host of the base URL, so the token never goes to
// another host.
func (g *GitHub) nextPage(link string) *url.URL {
	for _, part := range strings.Split(link, ",") {
		target, params, ok := strings.Cut(strings.TrimSpace(part), ";")
		if !ok || !strings.Contains(params, `rel="next"`) {
			continue
		}
		u, err := url.Parse(strings.Trim(strings.TrimSpace(target), "<>"))
		if err != nil || u.Scheme != g.host.Scheme || u.Host != g.host.Host {
			return nil
		}
		return u
	}
	return nil
}

// get calls GET path (escaped, below the base URL) with the token.
func (g *GitHub) get(ctx context.Context, token, endpoint, path string, into any) (int, error) {
	u, err := g.endpoint(path, nil)
	if err != nil {
		return 0, err
	}
	status, _, err := g.do(ctx, token, endpoint, u, into)
	return status, err
}

// do runs one GET with the token of the caller and the timeout of Spec 8.4,
// counts it in plumbline_github_requests_total with the route template,
// and decodes a 200 body into into. It returns the status and the Link
// header. 429, 5xx, a 403 with Retry-After or X-RateLimit-Remaining: 0, and
// a call without an answer within CallTimeout give *auth.UnavailableError
// (Spec 8.4, ADR-034). The error text never holds the token.
func (g *GitHub) do(ctx context.Context, token, endpoint string, u *url.URL, into any) (int, string, error) {
	cctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, "", fmt.Errorf("rbac: request %s: %w", endpoint, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.o.UserAgent != "" {
		req.Header.Set("User-Agent", g.o.UserAgent)
	}
	resp, err := g.o.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			// The caller's context ended (the client went away, or the
			// lookup budget of the request ended): not a platform failure,
			// so no code error and no cache entry (M3 round 4 R4-FP-03).
			return 0, "", ctx.Err()
		}
		g.observe(endpoint, codeError)
		g.o.Log.Warn("a GitHub RBAC call got no answer", "endpoint", endpoint, "error", redact(err))
		return 0, "", &auth.UnavailableError{RetryAfter: auth.DefaultRetryAfter}
	}
	defer resp.Body.Close()
	g.observe(endpoint, strconv.Itoa(resp.StatusCode))
	if ue := unavailable(resp); ue != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return resp.StatusCode, "", ue
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		return resp.StatusCode, "", nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(into); err != nil {
		if cctx.Err() != nil && ctx.Err() == nil {
			return 0, "", &auth.UnavailableError{RetryAfter: auth.DefaultRetryAfter}
		}
		return 0, "", fmt.Errorf("rbac: decode %s: %w", endpoint, err)
	}
	return resp.StatusCode, resp.Header.Get("Link"), nil
}

// redact returns the text of a transport error without the URL query, so a
// log line never holds more than the endpoint. The token is in a header,
// never in the URL.
func redact(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + ": " + ue.Err.Error()
	}
	return err.Error()
}

func (g *GitHub) observe(endpoint, code string) {
	if g.o.GitHubRequests != nil {
		g.o.GitHubRequests.WithLabelValues(endpoint, code).Inc()
	}
}

// unavailable classifies an answer that is not an answer of the platform
// about the token (Spec 8.4): 429, 5xx, and a 403 with Retry-After or
// X-RateLimit-Remaining: 0 (a rate limit). RetryAfter is the Retry-After
// of GitHub, else 60 s.
func unavailable(resp *http.Response) *auth.UnavailableError {
	h := resp.Header
	rate := resp.StatusCode == http.StatusForbidden && (h.Get("Retry-After") != "" || h.Get("X-RateLimit-Remaining") == "0")
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < 500 && !rate {
		return nil
	}
	return &auth.UnavailableError{RetryAfter: retryAfter(h.Get("Retry-After"))}
}

// retryAfter parses Retry-After in seconds or as an HTTP date; another
// value, or none, gives the 60 s of Spec 8.4.
func retryAfter(v string) time.Duration {
	if v == "" {
		return auth.DefaultRetryAfter
	}
	if s, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return auth.DefaultRetryAfter
}
