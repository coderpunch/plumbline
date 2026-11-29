package github

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

var _ platform.CredentialIssuer = (*Client)(nil)

// Permissions maps a GitHub permission key to "read" or "write" (Spec 5.5.5).
type Permissions map[string]string

// JobPermissions is the OSS CLI list of the job token (Spec 5.5.2, Spec 5.5.5;
// Renovate spec Section 5.3).
var JobPermissions = Permissions{
	"administration": "read", "checks": "write", "statuses": "write",
	"contents": "write", "issues": "write", "merge_queues": "write",
	"pull_requests": "write", "workflows": "write",
	"vulnerability_alerts": "read", "metadata": "read", "members": "read",
}

// PresetPermissions is the permission list of the preset token (Spec 5.5.8).
var PresetPermissions = Permissions{"contents": "read", "metadata": "read"}

// ErrTokenCheck is the error of a minted token that fails a check of
// Spec 5.5.2. The client has revoked the token. The outcome of the job is
// access-token-error (Spec 5.5.2, Spec 5.9).
var ErrTokenCheck = errors.New("github: the minted token failed a check")

// mintBody is the request body of POST /app/installations/{id}/access_tokens.
// A job token always sends both fields (Spec 5.5.2, ADR-008).
type mintBody struct {
	Repositories []string    `json:"repositories,omitempty"`
	Permissions  Permissions `json:"permissions"`
}

type mintResult struct {
	Token               string            `json:"token"`
	ExpiresAt           time.Time         `json:"expires_at"`
	Permissions         map[string]string `json:"permissions"`
	RepositorySelection string            `json:"repository_selection"`
	Repositories        []struct {
		FullName string `json:"full_name"`
	} `json:"repositories"`
}

// mint calls POST /app/installations/{id}/access_tokens with the App JWT.
func (c *Client) mint(ctx context.Context, installationID int64, body mintBody) (mintResult, error) {
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installationID)
	resp, err := c.do(ctx, request{method: http.MethodPost, path: path, auth: c.appAuth, body: body})
	if err != nil {
		return mintResult{}, err
	}
	var res mintResult
	if err := decode(resp, &res, http.MethodPost, path); err != nil {
		return mintResult{}, err
	}
	if res.Token == "" {
		return mintResult{}, fmt.Errorf("github: POST %s returned no token", path)
	}
	return res, nil
}

// MintJobToken mints the token of one job: repositories [<repo>] and
// JobPermissions (Spec 5.5.2, ADR-008). It checks the answer with the checks
// 1 to 4 of Spec 5.5.2 and never caches the token (Spec 5.5.4). A token that
// fails a check is revoked; the error then matches ErrTokenCheck.
// jobID is not used on GitHub (Spec 4.1.1).
func (c *Client) MintJobToken(ctx context.Context, inst platform.InstallationRef, repo platform.Repository, _ string) (platform.JobToken, error) {
	_, name, ok := strings.Cut(repo.FullName, "/")
	if !ok || name == "" {
		return platform.JobToken{}, fmt.Errorf("github: repository name %q has no owner part", repo.FullName)
	}
	return c.mintChecked(ctx, inst.ID, []string{repo.FullName}, []string{name}, JobPermissions)
}

// MintPresetToken mints the preset token of Spec 5.5.8: repositories of
// repoNames ("<org>/<repo>") with PresetPermissions. The checks are those of
// Spec 5.5.2 with this request. It never returns a cached token.
func (c *Client) MintPresetToken(ctx context.Context, inst platform.InstallationRef, repoNames []string) (platform.JobToken, error) {
	if len(repoNames) == 0 {
		return platform.JobToken{}, errors.New("github: MintPresetToken needs at least one repository")
	}
	names := make([]string, 0, len(repoNames))
	for _, full := range repoNames {
		_, name, ok := strings.Cut(full, "/")
		if !ok || name == "" {
			return platform.JobToken{}, fmt.Errorf("github: preset repository %q has no owner part", full)
		}
		names = append(names, name)
	}
	return c.mintChecked(ctx, inst.ID, repoNames, names, PresetPermissions)
}

// mintChecked sends the body with the names without the owner part ("List of
// repository names", Spec 5.5.2) and checks the answer against fullNames.
func (c *Client) mintChecked(ctx context.Context, installationID int64, fullNames, names []string, p Permissions) (platform.JobToken, error) {
	res, err := c.mint(ctx, installationID, mintBody{Repositories: names, Permissions: p})
	if err != nil {
		return platform.JobToken{}, err
	}
	t := platform.JobToken{Value: res.Token, ExpiresAt: res.ExpiresAt}
	if reason := c.checkMint(res, fullNames, p); reason != "" {
		if rerr := c.revoke(ctx, t.Value); rerr != nil {
			c.log.Warn("github: revoke of a token that failed a check failed", "error", rerr.Error())
		}
		return platform.JobToken{}, fmt.Errorf("%w: %s", ErrTokenCheck, reason)
	}
	return t, nil
}

// checkMint applies the checks 1 to 4 of Spec 5.5.2. It returns "" if the
// answer passes, else the failed check. The text never holds the token.
func (c *Client) checkMint(res mintResult, fullNames []string, p Permissions) string {
	if res.RepositorySelection != "selected" { // check 1
		return fmt.Sprintf("repository_selection is %q, not \"selected\"", res.RepositorySelection)
	}
	got := make([]string, 0, len(res.Repositories))
	for _, r := range res.Repositories {
		got = append(got, strings.ToLower(r.FullName))
	}
	want := make([]string, 0, len(fullNames))
	for _, n := range fullNames {
		want = append(want, strings.ToLower(n))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) { // check 2: the same names without regard to case
		return fmt.Sprintf("repositories %v, not %v", got, want)
	}
	if !maps.Equal(res.Permissions, map[string]string(p)) { // check 3
		return "permissions differ from the request"
	}
	if life := res.ExpiresAt.Sub(c.now()); life <= 0 || life < c.minTokenLife { // check 4
		return fmt.Sprintf("expires_at %s is less than %s in the future", res.ExpiresAt.UTC().Format(time.RFC3339), c.minTokenLife)
	}
	return ""
}

// RevokeJobToken calls DELETE /installation/token with the token itself
// (Spec 5.5.3). GitHub answers 204. A 401 answer means that the token is
// already invalid or expired: the revoke is done. It also revokes a preset
// token (Spec 5.5.8). On a network error or a 5xx answer, it returns the
// error; the caller retries with the back-off of Spec 5.5.3 until expires_at
// (*APIError.Retryable).
//
// Design choice: an empty t.Value means that no token was minted, so there is
// nothing to revoke and the call returns nil.
func (c *Client) RevokeJobToken(ctx context.Context, _ platform.Repository, _ string, t platform.JobToken) error {
	if t.Value == "" {
		return nil
	}
	return c.revoke(ctx, t.Value)
}

func (c *Client) revoke(ctx context.Context, token string) error {
	_, err := c.do(ctx, request{method: http.MethodDelete, path: "/installation/token", auth: tokenAuth(token)})
	if errors.Is(err, platform.ErrUnauthorized) {
		return nil // Spec 5.5.3: already invalid or expired
	}
	return err
}

// JobPlatformConfig gives the platform keys of config.json (Spec 5.4.1):
// platform github, the endpoint, the bot login and gitAuthor. With
// github.githubComTokenFile it adds the github.com host rule (Spec 4.1.3,
// EE-007), and with github.rebasePaginationLinks the env line
// RENOVATE_X_REBASE_PAGINATION_LINKS=true (Spec 4.1.3, EE-006). The job
// token goes into the key "token" through the caller (Spec 5.5).
func (c *Client) JobPlatformConfig(_ platform.Repository, bot platform.Bot, _ platform.JobToken) platform.JobPlatformConfig {
	cfg := platform.JobPlatformConfig{
		Platform:  string(platform.KindGitHub),
		Endpoint:  c.apiURL.String() + "/",
		Username:  bot.Login,
		GitAuthor: bot.GitAuthor,
	}
	if c.comToken != "" {
		cfg.HostRules = []map[string]any{{"matchHost": "github.com", "token": c.comToken}}
	}
	if c.rebaseLinks {
		cfg.Env = map[string]string{"RENOVATE_X_REBASE_PAGINATION_LINKS": "true"}
	}
	return cfg
}
