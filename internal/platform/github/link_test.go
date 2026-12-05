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
	for _, bad := range []string{"https://api.github.com", "ftp://x/", ""} {
		if _, err := NewLinkBuilder(bad); err == nil {
			t.Errorf("endpoint %q passed", bad)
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
