package github

import (
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
)

// TestLinkBuilder: Spec 4.1.2 (platform.LinkBuilder, design decision
// ADR-037): the pull request link from the endpoint.
func TestLinkBuilder(t *testing.T) {
	for _, c := range []struct{ endpoint, want string }{
		{"https://api.github.com/", "https://github.com/coderpunch/h3xinfra/pull/42"},
		{"https://ghe.example.com/api/v3/", "https://ghe.example.com/coderpunch/h3xinfra/pull/42"},
		{"https://api.acme.ghe.com/", "https://acme.ghe.com/coderpunch/h3xinfra/pull/42"},
		{"http://127.0.0.1:8080/", "http://127.0.0.1:8080/coderpunch/h3xinfra/pull/42"},
	} {
		b, err := NewLinkBuilder(c.endpoint)
		if err != nil {
			t.Fatalf("%s: %v", c.endpoint, err)
		}
		if got := b.PullRequestLink("coderpunch/h3xinfra", 42); got != c.want {
			t.Errorf("%s: %q, want %q", c.endpoint, got, c.want)
		}
	}
	// Spec 8.6 (M4 Q-64): the organization and repository pages and the
	// avatar image <web URL>/<login>.png; each segment is escaped.
	b, err := NewLinkBuilder("https://api.github.com/")
	if err != nil {
		t.Fatal(err)
	}
	for got, want := range map[string]string{
		b.OrgLink("coderpunch"):           "https://github.com/coderpunch",
		b.RepoLink("coderpunch/h3xinfra"): "https://github.com/coderpunch/h3xinfra",
		b.AvatarURL("octo-cat"):           "https://github.com/octo-cat.png",
		b.AvatarURL("a b"):                "https://github.com/a%20b.png",
	} {
		if got != want {
			t.Errorf("link %q, want %q", got, want)
		}
	}
	for _, bad := range []string{"https://api.github.com", "ftp://x/", ""} {
		if _, err := NewLinkBuilder(bad); err == nil {
			t.Errorf("endpoint %q passed", bad)
		}
	}
}

// TestWebLinkBuilder: Spec 4.1.2 (From M4, platform.LinkBuilder gives the
// links of the Web UI from platform.webUrl: <web URL>/<org>,
// <web URL>/<org>/<repo> and <web URL>/<login>.png), UT-20 style, for
// github.com, GHES and GHE.com web URLs; each segment is escaped.
func TestWebLinkBuilder(t *testing.T) {
	for _, c := range []struct{ web, org, repo, avatar, pull string }{
		{"https://github.com/", "https://github.com/acme", "https://github.com/acme/app",
			"https://github.com/octo-cat.png", "https://github.com/acme/app/pull/7"},
		{"https://ghe.example.com", "https://ghe.example.com/acme", "https://ghe.example.com/acme/app",
			"https://ghe.example.com/octo-cat.png", "https://ghe.example.com/acme/app/pull/7"},
		{"https://acme.ghe.com/", "https://acme.ghe.com/acme", "https://acme.ghe.com/acme/app",
			"https://acme.ghe.com/octo-cat.png", "https://acme.ghe.com/acme/app/pull/7"},
		{"http://git.example:8443/web/?x=1#f", "http://git.example:8443/web/acme", "http://git.example:8443/web/acme/app",
			"http://git.example:8443/web/octo-cat.png", "http://git.example:8443/web/acme/app/pull/7"},
	} {
		b, err := NewWebLinkBuilder(c.web)
		if err != nil {
			t.Fatalf("%s: %v", c.web, err)
		}
		for got, want := range map[string]string{
			b.OrgLink("acme"): c.org, b.RepoLink("acme/app"): c.repo,
			b.AvatarURL("octo-cat"): c.avatar, b.PullRequestLink("acme/app", 7): c.pull,
		} {
			if got != want {
				t.Errorf("%s: %q, want %q", c.web, got, want)
			}
		}
	}
	b, err := NewWebLinkBuilder("https://github.com/")
	if err != nil {
		t.Fatal(err)
	}
	for got, want := range map[string]string{
		b.OrgLink("a b"):            "https://github.com/a%20b",
		b.RepoLink("a?b/c#d"):       "https://github.com/a%3Fb/c%23d",
		b.AvatarURL("x/../y"):       "https://github.com/x%2F..%2Fy.png",
		b.RepoLink("acme/sub/repo"): "https://github.com/acme/sub/repo",
	} {
		if got != want {
			t.Errorf("escaped link %q, want %q", got, want)
		}
	}
	for _, bad := range []string{"", "github.com", "ftp://github.com/", "/relative/", "https://"} {
		if _, err := NewWebLinkBuilder(bad); err == nil {
			t.Errorf("webUrl %q passed", bad)
		}
	}
}

// TestParsePullRequestM3Fields: the github mapper fills the fields of the
// pull request writes of the inbox (Spec 7.6 "Pull requests", Spec 4.5.3):
// title, html_url, created_at and updated_at; a time that does not parse is
// the zero time, not a parse error.
func TestParsePullRequestM3Fields(t *testing.T) {
	m := Mapper{}
	e, err := m.Parse(platform.Delivery{ID: "d", Event: EventPullRequest}, []byte(`{"action":"opened",
		"repository":{"id":1,"full_name":"acme/app"},
		"pull_request":{"number":5,"title":"Update lodash","html_url":"https://github.com/acme/app/pull/5",
		"created_at":"2026-11-01T10:00:00Z","updated_at":"2026-11-02T11:30:00+01:00","head":{"ref":"renovate/lodash"},"state":"open"}}`))
	if err != nil {
		t.Fatal(err)
	}
	p := e.PullRequest
	if p.Title != "Update lodash" || p.URL != "https://github.com/acme/app/pull/5" ||
		!p.CreatedAt.Equal(time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)) ||
		!p.UpdatedAt.Equal(time.Date(2026, 11, 2, 10, 30, 0, 0, time.UTC)) {
		t.Errorf("pull request %+v", p)
	}
	e, err = m.Parse(platform.Delivery{ID: "d", Event: EventPullRequest}, []byte(`{"action":"opened",
		"pull_request":{"number":5,"created_at":"yesterday","updated_at":null}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !e.PullRequest.CreatedAt.IsZero() || !e.PullRequest.UpdatedAt.IsZero() {
		t.Errorf("bad times %+v", e.PullRequest)
	}
}
