package inbox

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/platform/github"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// prEventBody is a pull_request delivery of the bot with merged_at (nil:
// absent).
func prEventBody(t *testing.T, action string, n int, state string, merged bool, updated time.Time, mergedAt *time.Time) []byte {
	pr := map[string]any{
		"number": n, "user": bot, "head": map[string]any{"ref": "renovate/lodash-4.x"}, "title": "Update lodash",
		"state": state, "merged": merged, "created_at": "2026-11-01T10:00:00Z",
		"updated_at": updated.UTC().Format(time.RFC3339), "html_url": "https://evil.example/pull/1",
	}
	if mergedAt != nil {
		pr["merged_at"] = mergedAt.UTC().Format(time.RFC3339)
	}
	return payload(t, map[string]any{
		"action": action, "repository": repoJSON(repoPID, "coderpunch/app"),
		"installation": installationJSON(instKnown, "coderpunch"), "sender": bot, "pull_request": pr,
	})
}

// TestPullRequestWebhookEvents: Spec 7.9 "Writers of the outbox":
// plumbline-api writes pr.created at the first insert of a pull_request row
// and pr.merged when the row state changes to merged, in the transaction of
// the inbox row (M5T-06 writer part, Design choice: M5 Q-44). A rerun and a
// change of another field write nothing. A webhook pull request has no job,
// so the events have no jobId. mergedAt is merged_at of the payload, else
// updated_in_db of the row.
func TestPullRequestWebhookEvents(t *testing.T) {
	links, err := github.NewLinkBuilder("https://api.github.com/")
	if err != nil {
		t.Fatal(err)
	}
	e := newTEnv(t, func(o *Options) {
		o.Links = links
		o.Outbox = events.NewOutbox(config.Events{Sinks: []string{"http"}, Typed: true})
	})
	e.mapper.acts = []platform.Action{}
	t0 := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	mergedAt := t0.Add(2 * time.Hour)
	step := func(id, action string, n int, state string, merged bool, updated time.Time, at *time.Time) {
		t.Helper()
		e.deliver(id, "pull_request", prEventBody(t, action, n, state, merged, updated, at), 0)
		e.process()
	}

	step("d1", "opened", 7, "open", false, t0, nil)
	step("d1-again", "opened", 7, "open", false, t0, nil)            // a rerun of the same delivery content
	step("d2", "edited", 7, "open", false, t0.Add(time.Second), nil) // another field: no event
	step("d3", "closed", 7, "closed", true, t0.Add(3*time.Hour), &mergedAt)
	step("d3-again", "closed", 7, "closed", true, t0.Add(4*time.Hour), &mergedAt) // still merged: no event
	// A pull request seen first as merged, without merged_at.
	step("d4", "closed", 8, "closed", true, t0.Add(5*time.Hour), nil)

	ev := e.Events()
	want := []string{events.TypePRCreated, events.TypePRMerged, events.TypePRCreated, events.TypePRMerged}
	if got := queuetest.EventTypes(ev); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	for _, x := range ev {
		if x.JobID != "" || x.Key != "coderpunch/app" || x.Org != "coderpunch" || x.Repository != "coderpunch/app" ||
			!slices.Equal(x.Sinks, []string{"http"}) {
			t.Errorf("%s: job %q key %q org %q repository %q sinks %v", x.Type, x.JobID, x.Key, x.Org, x.Repository, x.Sinks)
		}
	}
	if d := ev[0].Data; d["prNumber"] != float64(7) || d["prTitle"] != "Update lodash" || d["branchName"] != "renovate/lodash-4.x" ||
		d["link"] != "https://github.com/coderpunch/app/pull/7" {
		t.Errorf("pr.created data %v", d)
	}
	if d := ev[1].Data; d["prNumber"] != float64(7) || d["mergedAt"] != "2026-11-02T11:00:00.000Z" || d["link"] != "https://github.com/coderpunch/app/pull/7" {
		t.Errorf("pr.merged data %v, want mergedAt from merged_at", d)
	}
	if d := ev[3].Data; d["prNumber"] != float64(8) || d["mergedAt"] != "2026-11-02T14:00:00.000Z" {
		t.Errorf("pr.merged without merged_at: data %v, want mergedAt = updated_in_db", d)
	}
}

// TestPullRequestWebhookTitleCut: Spec 7.6 "Pull requests" (ADR-040): the
// row and its event have the first 256 characters of the title.
func TestPullRequestWebhookTitleCut(t *testing.T) {
	links, err := github.NewLinkBuilder("https://api.github.com/")
	if err != nil {
		t.Fatal(err)
	}
	e := newTEnv(t, func(o *Options) {
		o.Links = links
		o.Outbox = events.NewOutbox(config.Events{Sinks: []string{"http"}, Typed: true})
	})
	e.mapper.acts = []platform.Action{}
	body := bytes.Replace(prEventBody(t, "opened", 7, "open", false, time.Now(), nil),
		[]byte("Update lodash"), []byte(strings.Repeat("é", 257)), 1)
	e.deliver("d1", "pull_request", body, 0)
	e.process()
	want := strings.Repeat("é", 256)
	if r, ok := e.pr(7); !ok || r.title != want {
		t.Errorf("the row has a title of %d bytes, want the first 256 characters", len(r.title))
	}
	if ev := e.Events(); len(ev) != 1 || ev[0].Data["prTitle"] != want {
		t.Errorf("events %v, want one with the first 256 characters of the title", ev)
	}
}

// TestPullRequestWebhookNoOutbox: Spec 7.9: without a sink that takes typed
// events the inbox writes the pull request row and no event row.
func TestPullRequestWebhookNoOutbox(t *testing.T) {
	links, err := github.NewLinkBuilder("https://api.github.com/")
	if err != nil {
		t.Fatal(err)
	}
	e := newTEnv(t, func(o *Options) {
		o.Links = links
		o.Outbox = events.NewOutbox(config.Events{Sinks: []string{"http"}, Typed: false})
	})
	e.mapper.acts = []platform.Action{}
	e.deliver("d1", "pull_request", prEventBody(t, "opened", 7, "open", false, time.Now(), nil), 0)
	e.process()
	if _, ok := e.pr(7); !ok {
		t.Fatal("no pull request row")
	}
	if n := len(e.Events()); n != 0 {
		t.Errorf("%d event rows, want 0", n)
	}
}
