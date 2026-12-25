package ingest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/queue/queuetest"
)

// prEvents returns the pull request events as "<type> #<number>" (and
// mergedAt for pr.merged), after it checked the row layout of Spec 7.9 for
// an event of ingest: key and repository the full name, the organization,
// and the job ID.
func (e *renv) prEvents(t *testing.T, jobID string) []string {
	t.Helper()
	var out []string
	for _, x := range queuetest.Events(t, e.Admin) {
		if x.Key != fixtureRepo || x.Repository != fixtureRepo || x.Org != "coderpunch" || x.JobID != jobID ||
			!slices.Equal(x.Sinks, []string{"http"}) {
			t.Fatalf("event row %+v (Spec 7.9 row layout)", x)
		}
		s := fmt.Sprintf("%s #%v", x.Type, x.Data["prNumber"])
		if x.Type == events.TypePRMerged {
			s += fmt.Sprintf(" %v", x.Data["mergedAt"])
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// TestReportPullRequestEvents: Spec 7.9 "Writers of the outbox" and Spec
// 7.6 "Ingest steps" step 9 (Design choice: M5 Q-44, EV-08): the ingest of
// a report writes pr.created for each first insert of a pull_request row
// and pr.merged for each row whose state changed to merged, with the job
// ID and mergedAt = updated_in_db of the row, in the ingest transaction; a
// rerun writes none. A row that is inserted as merged gets both events
// (design choice).
func TestReportPullRequestEvents(t *testing.T) {
	for _, tc := range []struct {
		name     string
		before39 bool // a row 39 in state open exists before the run
		want     []string
	}{
		{"open row merged", true, []string{"pr.created #40", "pr.created #43", "pr.created #44", "pr.created #45",
			"pr.merged #39 MERGED"}},
		{"first insert as merged", false, []string{"pr.created #39", "pr.created #40", "pr.created #43",
			"pr.created #44", "pr.created #45", "pr.merged #39 MERGED"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newReportEnvWith(t, reportConfig(), func(o *Options) {
				o.Events = events.NewOutbox(config.Events{Sinks: []string{"http"}, Typed: true})
			})
			ctx := context.Background()
			j := e.fixtureJob(t)
			e.Exec(t, `INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, link, updated_in_db)
VALUES ($1, 41, 'old title', 'renovate/chalk-5.x', 'open', 'x', '2026-11-24T09:00:00Z')`, j.RepoID)
			if tc.before39 {
				e.Exec(t, `INSERT INTO plumbline.pull_request (repo_id, number, title, branch, state, link, updated_in_db)
VALUES ($1, 39, 'Update dependency left-pad to v2', 'renovate/left-pad-2.x', 'open', 'x', '2026-11-01T09:00:00Z')`, j.RepoID)
			}
			if err := e.g.Run(ctx, j.ID); err != nil {
				t.Fatal(err)
			}
			var merged time.Time
			if err := e.Admin.QueryRow(ctx, `SELECT updated_in_db FROM plumbline.pull_request WHERE repo_id = $1 AND number = 39`,
				j.RepoID).Scan(&merged); err != nil {
				t.Fatal(err)
			}
			want := slices.Clone(tc.want)
			want[len(want)-1] = "pr.merged #39 " + merged.UTC().Format("2006-01-02T15:04:05.000Z")
			if got := e.prEvents(t, j.ID.String()); !slices.Equal(got, want) {
				t.Fatalf("events\n got %q\nwant %q", got, want)
			}
			if err := e.g.Run(ctx, j.ID); err != nil {
				t.Fatal(err)
			}
			if got := e.prEvents(t, j.ID.String()); !slices.Equal(got, want) {
				t.Fatalf("the rerun wrote events: %q", got)
			}
		})
	}
}

// TestReportNoEventsWithoutTypedSink: Spec 7.9: without a sink that takes
// typed events, step 9 writes no event row.
func TestReportNoEventsWithoutTypedSink(t *testing.T) {
	e := newReportEnv(t, reportConfig())
	j := e.fixtureJob(t)
	if err := e.g.Run(context.Background(), j.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.event_outbox`); n != 0 {
		t.Fatalf("%d event rows, want 0", n)
	}
}
