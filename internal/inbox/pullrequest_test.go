package inbox

import (
	"fmt"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
)

type prRow struct {
	title, branch, state, link string
	ignored                    bool
	created                    *time.Time
	updated                    time.Time
}

func (e *tenv) pr(n int) (prRow, bool) {
	e.T.Helper()
	var r prRow
	if e.Int(`SELECT count(*) FROM plumbline.pull_request WHERE repo_id = $1 AND number = $2`, e.repoID, n) == 0 {
		return r, false
	}
	e.Scan(`SELECT title, branch, state, link, ignored, pr_created_at, updated_in_db FROM plumbline.pull_request
 WHERE repo_id = $1 AND number = $2`, []any{e.repoID, n}, &r.title, &r.branch, &r.state, &r.link, &r.ignored, &r.created, &r.updated)
	return r, true
}

func prBody(t *testing.T, action string, n int, author map[string]any, title, state string, merged bool, updated time.Time) []byte {
	return prBodyRaw(t, action, n, author, title, state, merged, updated.UTC().Format(time.RFC3339))
}

// prBodyRaw is prBody with updated_at as the literal payload string, for
// a value that does not parse.
func prBodyRaw(t *testing.T, action string, n int, author map[string]any, title, state string, merged bool, updated string) []byte {
	return payload(t, map[string]any{
		"action": action, "repository": repoJSON(repoPID, "coderpunch/app"),
		"installation": installationJSON(instKnown, "coderpunch"), "sender": author,
		"pull_request": map[string]any{
			"number": n, "user": author, "head": map[string]any{"ref": "renovate/lodash-4.x"}, "title": title,
			"state": state, "merged": merged, "created_at": "2026-11-01T10:00:00Z",
			"updated_at": updated, "html_url": "https://evil.example/pull/1",
		},
	})
}

// TestPullRequestWebhookWrites checks the webhook writes of Spec 7.6 "Pull
// requests" (IT-16, the webhook path; design decision ADR-037): only a pull
// request of the bot user (ID first, else login without regard to case)
// writes a row, in the transaction of the inbox row; the actions opened,
// edited, closed (merged or not) and reopened; an older payload does not
// replace a newer one; reopened clears ignored; the link comes from the
// link builder, not from the payload.
func TestPullRequestWebhookWrites(t *testing.T) {
	links, err := github.NewLinkBuilder("https://api.github.com/")
	if err != nil {
		t.Fatal(err)
	}
	e := newTEnv(t, func(o *Options) { o.Links = links })
	e.mapper.acts = []platform.Action{} // no enqueue: only the pull request write
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	step := func(id, action string, n int, author map[string]any, title, state string, merged bool, updated time.Time) {
		t.Helper()
		e.deliver(id, "pull_request", prBody(t, action, n, author, title, state, merged, updated), 0)
		e.process()
	}

	step("d1", "opened", 7, bot, "Update lodash", "open", false, t0)
	r, ok := e.pr(7)
	if !ok || r.state != "open" || r.title != "Update lodash" || r.branch != "renovate/lodash-4.x" ||
		r.link != "https://github.com/coderpunch/app/pull/7" || r.created == nil ||
		!r.created.Equal(time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("opened: %+v %v", r, ok)
	}

	if !r.updated.Equal(t0) {
		t.Errorf("updated_in_db %v, want the platform time %v", r.updated, t0)
	}

	// edited one second later on the platform changes the title, also
	// though the inbox maps it later than that.
	step("d2", "edited", 7, bot, "Update lodash to v4.18", "open", false, t0.Add(time.Second))
	if r, _ = e.pr(7); r.title != "Update lodash to v4.18" {
		t.Errorf("edited: %+v", r)
	}
	// An older delivery that comes late does not replace the row.
	before := r.updated
	step("d3", "closed", 7, bot, "Old title", "closed", false, t0)
	if r, _ = e.pr(7); r.state != "open" || r.title != "Update lodash to v4.18" || !r.updated.Equal(before) {
		t.Errorf("an older payload changed the row: %+v", r)
	}

	// closed without merge, then reopened: reopened clears ignored.
	step("d4", "closed", 7, bot, "Update lodash to v4.18", "closed", false, t0.Add(5*time.Hour))
	if r, _ = e.pr(7); r.state != "closed" {
		t.Errorf("closed: %+v", r)
	}
	e.Exec(`UPDATE plumbline.pull_request SET ignored = true WHERE repo_id = $1 AND number = 7`, e.repoID)
	step("d5", "reopened", 7, bot, "Update lodash to v4.18", "open", false, t0.Add(6*time.Hour))
	if r, _ = e.pr(7); r.state != "open" || r.ignored {
		t.Errorf("reopened: %+v", r)
	}
	// closed with merge.
	step("d6", "closed", 7, bot, "Update lodash to v4.18", "closed", true, t0.Add(7*time.Hour))
	if r, _ = e.pr(7); r.state != "merged" {
		t.Errorf("merged: %+v", r)
	}

	// The login decides without regard to case when the payload has no ID.
	step("d7", "opened", 8, map[string]any{"login": "Plumbline[BOT]"}, "Update x", "open", false, t0)
	if _, ok := e.pr(8); !ok {
		t.Error("the bot login without an ID wrote no row")
	}
	// A pull request of another user, another action, or a value that
	// fails its check writes nothing.
	step("d8", "opened", 9, human, "Human PR", "open", false, t0)
	step("d9", "synchronize", 10, bot, "Update y", "open", false, t0)
	step("d10", "opened", 11, bot, "", "open", false, t0)
	step("d11", "opened", 0, bot, "Update z", "open", false, t0)
	for _, n := range []int{9, 10, 11, 0} {
		if _, ok := e.pr(n); ok {
			t.Errorf("pull request %d has a row", n)
		}
	}
	// The ID wins over a matching login: an impostor with the bot login.
	step("d12", "opened", 12, map[string]any{"login": botLogin, "id": 99}, "Update w", "open", false, t0)
	if _, ok := e.pr(12); ok {
		t.Error("a user with the bot login but another ID wrote a row")
	}
}

// TestPullRequestWebhookBadUpdatedAt checks Spec 7.6 "Pull requests": the
// updated_in_db of a row that a webhook writes is updated_at of the
// platform change (now() is only for a row that the report inserts). A
// delivery whose updated_at does not parse (the zero time of the map)
// therefore writes nothing: it inserts no row and leaves an existing row
// unchanged.
func TestPullRequestWebhookBadUpdatedAt(t *testing.T) {
	links, err := github.NewLinkBuilder("https://api.github.com/")
	if err != nil {
		t.Fatal(err)
	}
	e := newTEnv(t, func(o *Options) { o.Links = links })
	e.mapper.acts = []platform.Action{}
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)

	for i, bad := range []string{"", "not-a-time", "2026-11-02 09:00:00"} {
		e.deliver(fmt.Sprintf("new%d", i), "pull_request", prBodyRaw(t, "opened", 20+i, bot, "Update lodash", "open", false, bad), 0)
		e.process()
		if r, ok := e.pr(20 + i); ok {
			t.Errorf("updated_at %q inserted a row: %+v", bad, r)
		}
	}

	e.deliver("old", "pull_request", prBody(t, "opened", 30, bot, "Update lodash", "open", false, t0), 0)
	e.process()
	before, ok := e.pr(30)
	if !ok {
		t.Fatal("the valid delivery wrote no row")
	}
	e.deliver("bad", "pull_request", prBodyRaw(t, "closed", 30, bot, "Other title", "closed", true, "garbage"), 0)
	e.process()
	if r, _ := e.pr(30); r.state != before.state || r.title != before.title || !r.updated.Equal(before.updated) {
		t.Errorf("a delivery with a bad updated_at changed the row: %+v, before %+v", r, before)
	}
}

// TestPullRequestWebhookNoLinks: without a link builder the worker writes
// no pull request row (nil-safe seam, the M2 behaviour).
func TestPullRequestWebhookNoLinks(t *testing.T) {
	e := newTEnv(t, nil)
	e.mapper.acts = []platform.Action{}
	e.deliver("d1", "pull_request", prBody(t, "opened", 7, bot, "Update lodash", "open", false, time.Now()), 0)
	e.process()
	if _, ok := e.pr(7); ok {
		t.Error("a row without a link builder")
	}
}
