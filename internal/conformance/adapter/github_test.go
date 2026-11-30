package adapter

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
	ghadapter "github.com/coderpunch/plumbline/internal/platform/github"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
)

// CT-01 (Spec 13.2, Spec 4.1.1): the adapter conformance case list against
// the GitHub adapter (M1) and the fake GitHub of Spec 13.1.3.
func TestCT01GitHub(t *testing.T) {
	RunAdapterSuite(t, newGitHubTarget)
}

// githubWebhookSecret is the webhook secret of the GitHub target (32 bytes,
// Spec 4.5.1 settings).
var githubWebhookSecret = []byte("ct01-webhook-secret-0123456789ab")

const githubVersion = "0.3.0-ct01"

// newGitHubTarget starts the fake GitHub with one installation for each
// organization of w. The installation IDs are 101, 102, ... in the order
// of w.Orgs.
func newGitHubTarget(t *testing.T, w World) Target {
	t.Helper()
	cfg := fakegh.Config{}
	accounts := map[int64]string{}
	for i, o := range w.Orgs {
		in := fakegh.Installation{ID: int64(101 + i), Account: o.Name, RepositorySelection: "all"}
		if o.Suspended {
			at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
			in.SuspendedAt = &at
		}
		for _, r := range o.Repos {
			in.Repos = append(in.Repos, fakegh.Repo{ID: r.PlatformID, FullName: r.FullName, DefaultBranch: r.DefaultBranch,
				Fork: r.Fork, Archived: r.Archived, Private: r.Private})
		}
		accounts[in.ID] = o.Name
		cfg.Installations = append(cfg.Installations, in)
	}
	f := fakegh.New(t, cfg)
	factory, err := ghadapter.NewFactory(ghadapter.Options{Endpoint: f.Endpoint(), Version: githubVersion, HTTPClient: f.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return Target{
		Factory:       factory,
		Credentials:   platform.ControllerCredentials{GitHubAppID: f.AppID(), GitHubAppKeyFile: f.WriteKeyFile(t, t.TempDir())},
		Version:       githubVersion,
		Endpoint:      f.Endpoint(),
		BotLogin:      f.BotLogin(),
		BotUserID:     f.BotUserID(),
		WebhookSecret: githubWebhookSecret,
		Caps:          Capabilities{Installations: true, Suspend: true, PresetToken: true, RateLimit: true},
		Fake:          &githubFake{f: f, accounts: accounts},
	}
}

// githubFake is the Fake of the fake GitHub.
type githubFake struct {
	f        *fakegh.Server
	accounts map[int64]string // installation ID → account
}

func (g *githubFake) TokenValid(token string) bool { return g.f.TokenValid(token) }

// TokenRepos reads the repository names of the mint body; GitHub names them
// without the owner (Spec 5.5.2), the owner is the account of the
// installation.
func (g *githubFake) TokenRepos(token string) []string {
	for _, m := range g.f.Mints() {
		if m.Token != token {
			continue
		}
		out := []string{}
		for _, name := range m.Repositories {
			out = append(out, g.accounts[m.InstallationID]+"/"+name)
		}
		return out
	}
	return nil
}

var githubRoutes = map[Operation]string{
	OpListRepositories: "GET /installation/repositories",
	OpMintToken:        "POST /app/installations/{id}/access_tokens",
}

func (g *githubFake) FailNext(op Operation, status int) {
	route, ok := githubRoutes[op]
	if !ok {
		panic(fmt.Sprintf("no GitHub route for %q", op))
	}
	g.f.FailNext(route, status)
}

func (g *githubFake) UserAgents() []string {
	var out []string
	for _, r := range g.f.Requests() {
		out = append(out, r.UserAgent)
	}
	return out
}

// HookCount is 0: a GitHub App has no repository hooks (Spec 4.2.8).
func (g *githubFake) HookCount(string) int { return 0 }

// Webhook builds a push delivery of the GitHub payload shape (Spec 4.5.2):
// one commit that modifies renovate.json, on the default branch or, for
// ScenarioBotBranchPush, on BotBranch.
func (g *githubFake) Webhook(s Scenario, repo Repo, bot platform.Bot) Delivery {
	owner, _, _ := strings.Cut(repo.FullName, "/")
	var instID int64
	for id, acc := range g.accounts {
		if acc == owner {
			instID = id
		}
	}
	sender := map[string]any{"login": "alice", "id": 4242}
	branch := repo.DefaultBranch
	if s == ScenarioBotBranchPush {
		sender = map[string]any{"login": bot.Login, "id": bot.UserID}
		branch = BotBranch
	}
	body, err := json.Marshal(map[string]any{
		"ref":   "refs/heads/" + branch,
		"after": "0123456789abcdef0123456789abcdef01234567",
		"commits": []map[string]any{{
			"added": []string{}, "modified": []string{"renovate.json"}, "removed": []string{},
		}},
		"repository": map[string]any{
			"id": repo.PlatformID, "full_name": repo.FullName, "default_branch": repo.DefaultBranch,
			"owner": map[string]any{"login": owner},
		},
		"installation": map[string]any{"id": instID, "account": map[string]any{"login": owner}},
		"sender":       sender,
	})
	if err != nil {
		panic(err)
	}
	id := "ct01-" + string(s)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set(ghadapter.HeaderEvent, ghadapter.EventPush)
	h.Set(ghadapter.HeaderDelivery, id)
	h.Set(ghadapter.HeaderSignature, fakegh.Sign(githubWebhookSecret, body))
	return Delivery{
		Header: h, Body: body,
		SignatureHeader: ghadapter.HeaderSignature,
		IDHeaders:       []string{ghadapter.HeaderEvent, ghadapter.HeaderDelivery},
		Want:            platform.Delivery{ID: id, Event: ghadapter.EventPush},
	}
}
