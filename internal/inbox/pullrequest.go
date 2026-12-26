package inbox

import (
	"context"
	"fmt"
	"strings"

	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/ingest/pullreq"
	"github.com/coderpunch/plumbline/internal/platform"
)

// pullRequestActions are the webhook actions that write the table
// pull_request (Spec 7.6 "Pull requests": opened, edited, closed with or
// without merge, reopened).
var pullRequestActions = map[string]bool{"opened": true, "edited": true, "closed": true, "reopened": true}

// writePullRequest writes the pull request of a pull_request delivery of
// the bot user into the table pull_request, in the transaction of the inbox
// row (Spec 7.6 "Pull requests", Spec 4.5.2). The webhooks keep the states
// current between two jobs. It runs before the actions of the map, so the
// transaction locks the pull request row before the job rows. The ingest
// locks the repo row first, then the job_result row of step 4, then the
// pull request rows of step 5 (repoLockSQL of package ingest); the inbox
// transaction takes no lock of the repo or job_result rows that conflicts
// with those (the foreign key check of an enqueue takes FOR KEY SHARE), so
// the two do not wait for each other in a cycle.
//
// The rules (design decision, ADR-037): the author is the bot user (the
// user ID matches, or else the login matches without regard to case); a
// write changes an existing row only when updated_at of the payload is newer
// than updated_in_db; the action reopened clears ignored; the link comes
// from the link builder of the platform adapter. A value that fails its
// check of Spec 7.6, or an updated_at that does not parse, writes nothing.
// Without a link builder (Options.Links nil) the worker writes no pull
// request row.
func (w *Worker) writePullRequest(ctx context.Context, tx pullreq.Tx, ev platform.Event, repo repoRow, bot platform.Bot) error {
	pr := ev.PullRequest
	if w.o.Links == nil || pr == nil || !repo.view.Known || !pullRequestActions[ev.Action] || !isBotAuthor(pr.Author, bot) {
		return nil
	}
	n := int64(pr.Number)
	// A zero UpdatedAt is an updated_at that did not parse (the map gives the
	// zero time). The row would then take now(), the rule of a row that the
	// report inserts, and no later platform change older than that time
	// could change it; a webhook row carries the platform updated_at (Spec
	// 7.6 "Pull requests"), so the delivery writes nothing.
	if !pullreq.ValidNumber(n) || !pullreq.ValidTitle(pr.Title) || !pullreq.ValidBranch(pr.HeadRef) || pr.UpdatedAt.IsZero() {
		w.log.Warn("inbox: a pull request of the bot fails a check of Spec 7.6; not written",
			"delivery_id", ev.DeliveryID, "repo", repo.fullName)
		return nil
	}
	link, title := w.o.Links.PullRequestLink(repo.fullName, pr.Number), pullreq.CutTitle(pr.Title)
	c, err := pullreq.Upsert(ctx, tx, pullreq.Row{
		RepoID:    repo.id,
		Number:    n,
		Title:     title,
		Branch:    pr.HeadRef,
		State:     pullreq.WebhookState(pr.State, pr.Merged),
		CreatedAt: pr.CreatedAt,
		Link:      link,
		UpdatedAt: pr.UpdatedAt,
		Reopened:  ev.Action == "reopened",
	})
	if err != nil {
		return fmt.Errorf("writing pull request %d of %s: %w", pr.Number, repo.fullName, err)
	}
	return w.writePullRequestEvents(ctx, tx, repo.id, c, pr, title, link)
}

// writePullRequestEvents writes pr.created for the first insert of the row
// and pr.merged when its state changed to merged, in the transaction of the
// inbox row (Spec 7.9 "Writers of the outbox": plumbline-api, inbox
// mapping). A webhook pull request has no job, so the events have no jobId
// (Spec 7.9 field rules). mergedAt is merged_at of the payload, else
// updated_in_db of the row (Design choice: M5 Q-44).
func (w *Worker) writePullRequestEvents(ctx context.Context, tx pullreq.Tx, repoID int64, c pullreq.Change,
	pr *platform.PullRequestEvent, title, link string) error {
	if c.Inserted {
		if err := w.o.Outbox.WriteForRepo(ctx, tx, events.TypePRCreated, repoID, nil, events.PRCreated{
			PRNumber: pr.Number, PRTitle: title, BranchName: pr.HeadRef, Link: link,
		}); err != nil {
			return err
		}
	}
	if !c.MergedNow {
		return nil
	}
	at := c.UpdatedInDB
	if pr.MergedAt != nil {
		at = *pr.MergedAt
	}
	return w.o.Outbox.WriteForRepo(ctx, tx, events.TypePRMerged, repoID, nil, events.PRMerged{
		PRNumber: pr.Number, BranchName: pr.HeadRef, Link: link, MergedAt: events.Timestamp(at),
	})
}

// isBotAuthor is the author rule of Spec 7.6 "Pull requests": with a known
// bot user ID and an author ID, the ID decides; else the login decides
// without regard to case (the term Bot of Spec 4.5.3).
func isBotAuthor(a platform.Actor, bot platform.Bot) bool {
	if bot.UserID != 0 && a.ID != 0 {
		return a.ID == bot.UserID
	}
	return bot.Login != "" && a.Login != "" && strings.EqualFold(a.Login, bot.Login)
}
