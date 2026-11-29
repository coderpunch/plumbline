package inbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/platform"
)

// Suspect push (Spec 4.5.2, ADR-034, TM-28): a push to the default branch
// with the Plumbline bot as the sender, whose after commit is not the merge
// commit of a merged pull request of the bot. The count does not change the
// map result.

// pushCandidate is a bot push to the default branch, before the check.
type pushCandidate struct {
	deliveryID string
	receivedAt time.Time
	repoID     int64 // platform repository ID
	repoName   string
	after      string
	bot        platform.Bot
	prefixes   []string // branch prefixes of Spec 4.5.3
	automerge  []string // repo_report.automerge_branches
}

// suspectCandidate returns the push if it is a push of the bot to the
// default branch of the payload, else nil. Without a known bot identity no
// push is a candidate.
func suspectCandidate(r row, ev platform.Event, bot platform.Bot, view platform.RepoView, cfg platform.MapConfig) *pushCandidate {
	p := ev.Push
	if p == nil || ev.Repo == nil || p.Deleted || p.After == "" || strings.Trim(p.After, "0") == "" {
		return nil
	}
	if ev.Repo.DefaultBranch == "" || p.Ref != "refs/heads/"+ev.Repo.DefaultBranch || !isBot(bot, ev.Sender) {
		return nil
	}
	prefixes := append([]string{platform.DefaultBranchPrefix}, cfg.BranchPrefixes...)
	if view.BranchPrefix != "" {
		prefixes = append(prefixes, view.BranchPrefix)
	}
	return &pushCandidate{
		deliveryID: r.deliveryID, receivedAt: r.receivedAt, repoID: ev.Repo.PlatformID,
		repoName: ev.Repo.FullName, after: p.After, bot: bot, prefixes: prefixes,
		automerge: view.AutomergeBranches,
	}
}

// isBot is the term Bot of Spec 4.5.3: the user ID first, then the login
// without regard to case (prototype:internal/hook/hook.go:L226-L240).
func isBot(bot platform.Bot, a platform.Actor) bool {
	if bot.UserID != 0 && a.ID == bot.UserID {
		return true
	}
	return bot.Login != "" && a.Login != "" && strings.EqualFold(bot.Login, a.Login)
}

// botPR is the term "Bot pull request" of Spec 4.5.3.
func (c pushCandidate) botPR(pr *platform.PullRequestEvent) bool {
	if isBot(c.bot, pr.Author) {
		return true
	}
	if pr.HeadRef == "" {
		return false
	}
	for _, p := range c.prefixes {
		if p != "" && strings.HasPrefix(pr.HeadRef, p) {
			return true
		}
	}
	return slices.Contains(c.automerge, pr.HeadRef)
}

// mergeCandidatesSQL selects the pull_request closed rows near the push
// (Spec 4.5.2). The inbox has no SQL access to body fields (ADR-029), so the
// worker parses each body in memory.
const mergeCandidatesSQL = `SELECT delivery_id, event, body
  FROM plumbline.webhook_inbox
 WHERE event = 'pull_request' AND action = 'closed'
   AND received_at BETWEEN $1::timestamptz - make_interval(secs => $2)
                       AND $1::timestamptz + make_interval(secs => $2)`

// explained reports whether the inbox has a pull_request closed delivery of
// the same repository with merged true, a bot pull request and a
// merge_commit_sha equal to the after commit of the push.
func (w *Worker) explained(ctx context.Context, c pushCandidate) (bool, error) {
	rows, err := w.o.Pool.Query(ctx, mergeCandidatesSQL, c.receivedAt, w.t.SuspectWindow.Seconds())
	if err != nil {
		return false, err
	}
	type cand struct {
		id, event string
		body      []byte
	}
	cands, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (cand, error) {
		var c cand
		err := r.Scan(&c.id, &c.event, &c.body)
		return c, err
	})
	if err != nil {
		return false, err
	}
	for _, k := range cands {
		ev, err := w.o.Mapper.Parse(platform.Delivery{ID: k.id, Event: k.event}, k.body)
		if err != nil {
			continue // a row that does not parse explains nothing
		}
		pr := ev.PullRequest
		if ev.Repo == nil || ev.Repo.PlatformID != c.repoID || pr == nil || !pr.Merged {
			continue
		}
		if pr.MergeCommit == c.after && c.botPR(pr) {
			return true, nil
		}
	}
	return false, nil
}

// startSuspectCheck runs the check of a bot push in the background: at once,
// and one more time after 60 s if the first check found no merge. Only a
// miss of the second check counts (Spec 4.5.2). The timer lives in the
// memory of the worker and stops when ctx ends; Run waits for it at its end.
func (w *Worker) startSuspectCheck(ctx context.Context, c pushCandidate) {
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		w.suspectCheck(ctx, c)
	}()
}

// Wait waits until the suspect push checks that run in the background end.
func (w *Worker) Wait() { w.wg.Wait() }

func (w *Worker) suspectCheck(ctx context.Context, c pushCandidate) {
	ok, err := w.explained(ctx, c)
	if err == nil && ok {
		return
	}
	t := time.NewTimer(w.t.SuspectRecheck)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return
	case <-t.C:
	}
	ok, err = w.explained(ctx, c)
	switch {
	case err != nil:
		if !errors.Is(err, context.Canceled) {
			w.log.Warn("inbox: suspect push check failed", "repository", c.repoName, "delivery", c.deliveryID, "error", err.Error())
		}
	case !ok:
		if w.o.SuspectPush != nil {
			w.o.SuspectPush.Inc()
		}
		w.log.Warn("suspect push: the bot pushed to the default branch without a merged bot pull request",
			"repository", c.repoName, "commit", c.after, "delivery", c.deliveryID)
	}
}

// recentPushesSQL selects the pushes that a worker mapped in the last 5
// minutes (Spec 4.5.2: "At its start, a worker repeats the check").
const recentPushesSQL = `SELECT delivery_id, event, body, received_at
  FROM plumbline.webhook_inbox
 WHERE event = 'push' AND result IN ('mapped', 'ignored')
   AND processed_at > now() - make_interval(secs => $1)`

// recheckRecentPushes starts the check for each bot push to the default
// branch that was mapped in the last 5 minutes. A restart can thus count one
// push two times; the alert needs only the first count (Spec 4.5.2).
func (w *Worker) recheckRecentPushes(ctx context.Context) {
	cands, err := w.recentCandidates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("inbox: reading the recent pushes failed", "error", err.Error())
		}
		return
	}
	for _, c := range cands {
		w.startSuspectCheck(ctx, c)
	}
}

func (w *Worker) recentCandidates(ctx context.Context) ([]pushCandidate, error) {
	rows, err := w.o.Pool.Query(ctx, recentPushesSQL, w.t.SuspectLookback.Seconds())
	if err != nil {
		return nil, err
	}
	recent, err := pgx.CollectRows(rows, func(cr pgx.CollectableRow) (row, error) {
		var r row
		err := cr.Scan(&r.deliveryID, &r.event, &r.body, &r.receivedAt)
		return r, err
	})
	if err != nil {
		return nil, err
	}
	bot, err := loadBot(ctx, w.o.Pool)
	if err != nil {
		return nil, err
	}
	var out []pushCandidate
	for _, r := range recent {
		if !isJSONObject(r.body) {
			continue
		}
		ev, err := w.o.Mapper.Parse(platform.Delivery{ID: r.deliveryID, Event: r.event}, r.body)
		if err != nil || ev.Repo == nil {
			continue
		}
		repo, err := w.loadRepo(ctx, w.o.Pool, ev.Repo.PlatformID)
		if err != nil {
			return nil, err
		}
		if c := suspectCandidate(r, ev, bot, repo.view, w.o.Settings.Map); c != nil {
			out = append(out, *c)
		}
	}
	return out, nil
}
