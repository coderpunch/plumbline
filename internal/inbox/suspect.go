package inbox

import (
	"context"
	"math/rand/v2"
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

// suspectChecks bounds the checks that read and parse the pull_request rows
// of the window at the same time. Each check reads all such rows of the
// window, so a burst of bot pushes (automerge of many pull requests, or the
// repeat at a start) would otherwise hold many connections of the api pool
// and the bodies of many windows in memory together.
// Design choice: the spec gives no limit; 2 keeps the load of a burst low,
// and the other checks wait in their goroutines (a check is never dropped,
// so no suspect push is lost).
const suspectChecks = 2

// explained reports whether the inbox has a pull_request closed delivery of
// the same repository with merged true, a bot pull request and a
// merge_commit_sha equal to the after commit of the push. It holds one slot
// of w.checks, and it reads and parses one row at a time, so that only one
// body of the window is in memory at a time.
func (w *Worker) explained(ctx context.Context, c pushCandidate) (bool, error) {
	select {
	case w.checks <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	defer func() { <-w.checks }()
	rows, err := w.mergeQuery(ctx, mergeCandidatesSQL, c.receivedAt, w.t.SuspectWindow.Seconds())
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var id, event string
	var body []byte
	for rows.Next() {
		if err := rows.Scan(&id, &event, &body); err != nil {
			return false, err
		}
		ev, err := w.o.Mapper.Parse(platform.Delivery{ID: id, Event: event}, body)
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
	return false, rows.Err()
}

// startSuspectCheck runs the check of a bot push in the background: after
// delay, at once if delay is 0, and one more time after 60 s if the first
// check found no merge. Only a miss of the second check counts (Spec 4.5.2).
// The timers live in the memory of the worker and stop when ctx ends; Run
// waits for them at its end.
func (w *Worker) startSuspectCheck(ctx context.Context, c pushCandidate, delay time.Duration) {
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		if delay > 0 && !sleep(ctx, delay) {
			return
		}
		w.suspectCheck(ctx, c)
	}()
}

// sleep waits d; it returns false if ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Wait waits until the suspect push checks that run in the background end.
func (w *Worker) Wait() { w.wg.Wait() }

// suspectCheck runs the check and the second check of a bot push (Spec
// 4.5.2). An error of explained decides nothing: it is neither a merge nor
// a miss. The second check is repeated after SuspectRecheck until it gives
// an answer or ctx ends ("The worker does not drop a check"); the repeat at
// the next start covers a check that ctx ended. Design choice: an error is
// never counted, because only a miss of the second check counts, and a
// count on an error would give a false PlumblineSuspectPush during each
// database outage.
func (w *Worker) suspectCheck(ctx context.Context, c pushCandidate) {
	if ok, err := w.explained(ctx, c); err == nil && ok {
		return
	}
	for {
		if !sleep(ctx, w.t.SuspectRecheck) {
			return
		}
		ok, err := w.explained(ctx, c)
		switch {
		case err == nil && ok:
			return
		case err == nil:
			if w.o.SuspectPush != nil {
				w.o.SuspectPush.Inc()
			}
			w.log.Warn("suspect push: the bot pushed to the default branch without a merged bot pull request",
				"repo", c.repoName, "commit", c.after, "delivery_id", c.deliveryID)
			return
		case ctx.Err() != nil:
			return
		}
		w.log.Warn("inbox: suspect push check failed, retry", "repo", c.repoName, "delivery_id", c.deliveryID,
			"retry_in", w.t.SuspectRecheck, "error", err.Error())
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
// Design choice: each check starts after a random delay of less than the
// recheck time (60 s), so that the checks of a burst, and their second
// checks, do not all fall due at the same time.
func (w *Worker) recheckRecentPushes(ctx context.Context) {
	cands, err := w.recentCandidates(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("inbox: reading the recent pushes failed", "error", err.Error())
		}
		return
	}
	for _, c := range cands {
		w.startSuspectCheck(ctx, c, recheckJitter(w.t.SuspectRecheck))
	}
}

// recheckJitter returns a random delay in [0, d).
func recheckJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return rand.N(d)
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
