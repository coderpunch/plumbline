package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

var _ platform.Discoverer = (*Client)(nil)

// ErrNoInstallation is the answer of Bot when github.botUserId is 0 and the
// App has no installation that can mint a token yet. Then the controller
// starts, and App Sync repeats the lookup after it finds the first
// installation (Spec 4.1.2 start check 3). It matches platform.ErrNotFound.
var ErrNoInstallation = fmt.Errorf("github: the App has no installation yet, the bot user ID is not known: %w", platform.ErrNotFound)

// App calls GET /app with the App JWT: the start check 2 of Spec 4.1.2 and
// the App slug (prototype:internal/ghapp/ghapp.go:L126-L143). The answer is cached.
func (c *Client) App(ctx context.Context) (AppInfo, error) {
	c.mu.Lock()
	if c.app != nil {
		defer c.mu.Unlock()
		return *c.app, nil
	}
	c.mu.Unlock()
	var app AppInfo
	if _, err := c.getJSON(ctx, "/app", c.appAuth, &app); err != nil {
		return AppInfo{}, err
	}
	if app.Slug == "" {
		return AppInfo{}, errors.New("github: GET /app returned no slug")
	}
	c.mu.Lock()
	c.app = &app
	c.mu.Unlock()
	c.log.Info("github: authenticated as GitHub App", "appId", app.ID, "slug", app.Slug)
	return app, nil
}

// Bot returns the bot identity (Spec 4.1.2, EE-005): the login
// "<slug>[bot]", the user ID (github.botUserId if it is not 0, else GET
// /users/<login> with an installation token of any installation) and the
// gitAuthor. The result is cached after the first success.
//
// Without an installation, Bot returns ErrNoInstallation and a Bot with only
// the login (prototype:internal/ghapp/ghapp.go:L145-L196).
//
// Design choice: the name of gitAuthor is the bot login, as in the example
// of Spec 5.4.1 and the form of the CLI. Spec 4.1.2 writes "<App name>".
func (c *Client) Bot(ctx context.Context) (platform.Bot, error) {
	c.mu.Lock()
	if c.bot != nil {
		defer c.mu.Unlock()
		return *c.bot, nil
	}
	c.mu.Unlock()
	app, err := c.App(ctx)
	if err != nil {
		return platform.Bot{}, err
	}
	login := app.Slug + "[bot]"
	id := c.botUserID
	if id == 0 {
		if id, err = c.lookupBotUserID(ctx, login); err != nil {
			return platform.Bot{Login: login}, err
		}
	}
	bot := platform.Bot{
		UserID:    id,
		Login:     login,
		GitAuthor: fmt.Sprintf("%s <%d+%s@users.noreply.%s>", login, id, login, c.gitHost),
	}
	c.mu.Lock()
	c.bot = &bot
	c.mu.Unlock()
	return bot, nil
}

// lookupBotUserID calls GET /users/<login> with an installation token. The
// /users calls do not accept the App JWT (prototype:internal/ghapp/ghapp.go:L154-L196).
func (c *Client) lookupBotUserID(ctx context.Context, login string) (int64, error) {
	insts, err := c.ListInstallations(ctx)
	if err != nil {
		return 0, err
	}
	var instID int64
	for _, in := range insts {
		if in.SuspendedAt == nil { // a suspended installation mints no token
			instID = in.Ref.ID
			break
		}
	}
	if instID == 0 {
		return 0, ErrNoInstallation
	}
	token, err := c.installationToken(ctx, instID)
	if err != nil {
		return 0, err
	}
	var user struct {
		ID int64 `json:"id"`
	}
	if _, err := c.getJSON(ctx, "/users/"+url.PathEscape(login), tokenAuth(token), &user); err != nil {
		return 0, fmt.Errorf("github: resolving the bot user ID: %w", err)
	}
	if user.ID == 0 {
		return 0, fmt.Errorf("github: GET /users/%s returned no id", login)
	}
	c.log.Info("github: resolved the bot user ID", "login", login, "id", user.ID)
	return user.ID, nil
}

type accountJSON struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

type installationJSON struct {
	ID                  int64        `json:"id"`
	Account             *accountJSON `json:"account"`
	RepositorySelection string       `json:"repository_selection"`
	SuspendedAt         *time.Time   `json:"suspended_at"`
}

func (in installationJSON) toPlatform() platform.Installation {
	out := platform.Installation{
		Ref:                 platform.InstallationRef{ID: in.ID},
		RepositorySelection: in.RepositorySelection,
		SuspendedAt:         in.SuspendedAt,
	}
	if in.Account != nil {
		out.Ref.Account = in.Account.Login
		out.AccountID = in.Account.ID
	}
	return out
}

// ListInstallations calls GET /app/installations with the App JWT and reads
// all pages of 100 (Spec 4.2.2 step 1; prototype:internal/ghapp/ghapp.go:L198-L211).
// A failed page fails the whole list (Spec 4.2.2 data-safety rule).
func (c *Client) ListInstallations(ctx context.Context) ([]platform.Installation, error) {
	var all []platform.Installation
	for page := 1; ; page++ {
		var batch []installationJSON
		path := fmt.Sprintf("/app/installations?per_page=%d&page=%d", pageSize, page)
		if _, err := c.getJSON(ctx, path, c.appAuth, &batch); err != nil {
			return nil, err
		}
		for _, in := range batch {
			all = append(all, in.toPlatform())
		}
		if len(batch) < pageSize {
			return all, nil
		}
	}
}

type repositoryJSON struct {
	ID            int64        `json:"id"`
	FullName      string       `json:"full_name"`
	DefaultBranch string       `json:"default_branch"`
	Fork          bool         `json:"fork"`
	Archived      bool         `json:"archived"`
	Disabled      bool         `json:"disabled"`
	Private       bool         `json:"private"`
	Owner         *accountJSON `json:"owner"`
}

// ListRepositories mints the App Sync token of the installation
// (permissions {"metadata": "read"}) and reads all pages of GET
// /installation/repositories, 100 for each page (Spec 4.1.2, Spec 4.2.2
// step 6). It calls visit for each page and stops at the first error, so
// that App Sync marks no repository removed (Spec 4.2.2 data-safety rule).
// Organization is the account of the installation (Spec 4.1.1 Repository).
func (c *Client) ListRepositories(ctx context.Context, inst platform.InstallationRef, visit func([]platform.Repository) error) error {
	token, err := c.installationToken(ctx, inst.ID)
	if err != nil {
		return err
	}
	seen := 0
	for page := 1; ; page++ {
		var body struct {
			TotalCount   int              `json:"total_count"`
			Repositories []repositoryJSON `json:"repositories"`
		}
		path := fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", pageSize, page)
		if _, err := c.getJSON(ctx, path, tokenAuth(token), &body); err != nil {
			return err
		}
		repos := make([]platform.Repository, 0, len(body.Repositories))
		for _, r := range body.Repositories {
			org := inst.Account
			if org == "" && r.Owner != nil {
				org = r.Owner.Login
			}
			repos = append(repos, platform.Repository{
				PlatformID:    r.ID,
				FullName:      r.FullName,
				DefaultBranch: r.DefaultBranch,
				Fork:          r.Fork,
				Archived:      r.Archived,
				Disabled:      r.Disabled,
				Private:       r.Private,
				Organization:  org,
			})
		}
		if len(repos) > 0 {
			if err := visit(repos); err != nil {
				return err
			}
		}
		seen += len(repos)
		if len(body.Repositories) < pageSize || seen >= body.TotalCount {
			return nil
		}
	}
}

// InstallationForRepo calls GET /repos/{owner}/{repo}/installation with the
// App JWT: the installation of a repository that App Sync did not find yet
// (Spec 4.1.2 table; prototype:internal/ghapp/ghapp.go:L214-L227). A name
// with a segment of only dots is refused (URL traversal).
func (c *Client) InstallationForRepo(ctx context.Context, fullName string) (platform.InstallationRef, error) {
	if !ValidRepoName(fullName) {
		return platform.InstallationRef{}, fmt.Errorf("github: suspicious repository name %q", fullName)
	}
	owner, name, _ := strings.Cut(fullName, "/")
	var in installationJSON
	path := "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/installation"
	if _, err := c.getJSON(ctx, path, c.appAuth, &in); err != nil {
		return platform.InstallationRef{}, err
	}
	return in.toPlatform().Ref, nil
}
