package inbox

import (
	"cmp"
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/coderpunch/plumbline/internal/platform"
)

// Suspect push (Spec 4.5.2, ADR-034, TM-28): a push to the default branch
// with the Plumbline bot as the sender, whose after commit is not the merge
// commit of a merged pull request of the bot. The count does not change the
// map result.

// pushCandidate is a bot push to the default branch, before the check. It is
// small, because up to maxWaitingChecks of them wait: it has no automerge
// branches, because the check itself reads them.
type pushCandidate struct {
	deliveryID string
	receivedAt time.Time
	repoID     int64 // platform repository ID
	repoName   string
	after      string
	bot        platform.Bot
	prefixes   []string // branch prefixes of Spec 4.5.3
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
		repoName: cut(ev.Repo.FullName), after: cut(p.After), bot: bot, prefixes: prefixes,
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

// botPR is the term "Bot pull request" of Spec 4.5.3 without the automerge
// branches (automerges).
func (c *pushCandidate) botPR(pr *platform.PullRequestEvent) bool {
	return isBot(c.bot, pr.Author) || slices.ContainsFunc(c.prefixes, func(p string) bool {
		return p != "" && strings.HasPrefix(pr.HeadRef, p)
	})
}

// mergeCandidatesSQL selects the pull_request closed rows near the pushes of
// a time slot that starts at $1 (Spec 4.5.2). The inbox has no SQL access to
// body fields (ADR-029), so the worker parses each body in memory. The body
// is NULL above maxMergeBody.
const mergeCandidatesSQL = `SELECT delivery_id, received_at, CASE WHEN octet_length(body) <= $3 THEN body END
  FROM plumbline.webhook_inbox
 WHERE event = 'pull_request' AND action = 'closed'
   AND received_at BETWEEN $1::timestamptz - make_interval(secs => $2)
                       AND $1::timestamptz + 2 * make_interval(secs => $2)`

const (
	// suspectChecks bounds the reads of mergeCandidatesSQL that run at the
	// same time (Spec 4.5.2). A read holds a connection of the api pool and
	// one body in memory, and all checks that wait share the next read. They
	// wait in their goroutines: a check is never dropped, so no suspect push
	// is lost.
	suspectChecks = 1
	// maxMergeBody is the largest body of a closed pull request that a check
	// reads (Spec 4.5.2). GitHub allows 65,536 characters in the text of a
	// pull request, and a closed one has no old text, so a genuine body has
	// less. A row above the limit explains no push: the push then counts as
	// suspect, which is the safe direction.
	maxMergeBody = 1 << 20
	// maxWaitingChecks bounds the checks that are not finished, each with its
	// goroutine and its timer (Spec 4.5.2). Above it the map waits for the end
	// of a check. A check ends about 60 s after its push, so this is a rate of
	// 16 bot pushes each second, far above the automerges of a large instance.
	maxWaitingChecks = 1000
)

// mergeRead is one read of the pull_request closed rows for all checks that
// wait for it.
//
// Design choice (ADR-040): a check needs all rows of its window. With a read
// for each check, a burst of 300 automerges reads 300 pull requests 600
// times, and a job with many large pull requests makes each check slow. Then
// the checks and the map wait (maxWaitingChecks).
type mergeRead struct {
	pushes    []pushCandidate
	explained []bool // for each push
	err       error
	done      chan struct{} // closed at the end of the read
}

// explained reports whether the inbox has a pull_request closed delivery of
// the same repository with merged true, a bot pull request and a
// merge_commit_sha equal to the after commit of the push. The push joins the
// next read of its time slot: a read that already started can miss a delivery
// that is in the inbox now.
func (w *Worker) explained(ctx context.Context, c pushCandidate) (bool, error) {
	slot := c.receivedAt.Truncate(w.t.SuspectWindow)
	w.readsMu.Lock()
	rd := w.reads[slot.UnixNano()]
	first := rd == nil
	if first {
		rd = &mergeRead{done: make(chan struct{})}
		w.reads[slot.UnixNano()] = rd
	}
	i := len(rd.pushes)
	rd.pushes = append(rd.pushes, c)
	w.readsMu.Unlock()
	if first {
		w.readMerges(ctx, slot, rd)
	}
	select {
	case <-rd.done:
		return rd.err == nil && rd.explained[i], rd.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// readMerges runs rd when no other read runs (suspectChecks). More checks join
// until then.
func (w *Worker) readMerges(ctx context.Context, slot time.Time, rd *mergeRead) {
	defer close(rd.done)
	select {
	case w.checks <- struct{}{}:
		defer func() { <-w.checks }()
	case <-ctx.Done():
		rd.err = ctx.Err()
	}
	w.readsMu.Lock()
	delete(w.reads, slot.UnixNano())
	w.readsMu.Unlock()
	if rd.err != nil {
		return
	}
	rd.err = w.findMerges(ctx, slot, rd)
	if rd.err != nil && ctx.Err() == nil {
		w.log.Warn("inbox: suspect push checks failed, retry", "checks", len(rd.pushes),
			"retry_in", w.t.SuspectRecheck, "error", rd.err.Error())
	}
}

// errNoAnswer is the error of a read that got no row in RowTimeout.
var errNoAnswer = errors.New("the database gave no answer in the time of one row")

// findMerges fills rd.explained. It reads and parses one row at a time, so
// that only one body is in memory.
//
// All checks wait for this read, so a connection without an answer must not
// hold it. Design choice: each row has the time of one row. With one limit for
// the whole read, many large rows would end each read, and no check would get
// an answer.
func (w *Worker) findMerges(ctx context.Context, slot time.Time, rd *mergeRead) (err error) {
	ctx, stop := context.WithCancelCause(ctx)
	limit := time.AfterFunc(w.t.RowTimeout, func() { stop(errNoAnswer) })
	defer func() {
		limit.Stop()
		if err != nil {
			err = cmp.Or(context.Cause(ctx), err)
		}
		stop(nil)
	}()
	rd.explained = make([]bool, len(rd.pushes))
	rows, err := w.mergeQuery(ctx, mergeCandidatesSQL, slot, w.t.SuspectWindow.Seconds(), maxMergeBody)
	if err != nil {
		return err
	}
	defer rows.Close()
	var (
		id       string
		at       time.Time
		body     pgtype.DriverBytes // the read buffer of the connection, no copy
		tooLarge int
	)
	for left := len(rd.pushes); left > 0 && rows.Next(); {
		limit.Reset(w.t.RowTimeout)
		if err := rows.Scan(&id, &at, &body); err != nil {
			return err
		}
		if body == nil {
			tooLarge++
			continue
		}
		ev, err := w.o.Mapper.Parse(platform.Delivery{ID: id, Event: "pull_request"}, body)
		if err != nil {
			continue // a row that does not parse explains nothing
		}
		pr := ev.PullRequest
		if ev.Repo == nil || pr == nil || !pr.Merged {
			continue
		}
		var automerge *bool // the answer of automerges, once for each row
		for i := range rd.pushes {
			c := &rd.pushes[i]
			if rd.explained[i] || c.repoID != ev.Repo.PlatformID || c.after != pr.MergeCommit ||
				at.Sub(c.receivedAt).Abs() > w.t.SuspectWindow {
				continue
			}
			if !c.botPR(pr) {
				if automerge == nil {
					ok, err := w.automerges(ctx, c.repoID, pr.HeadRef)
					if err != nil {
						return err
					}
					automerge = &ok
				}
				if !*automerge {
					continue
				}
			}
			rd.explained[i] = true
			left--
		}
	}
	if tooLarge > 0 {
		w.log.Warn("inbox: a suspect push check did not read the closed pull requests above the limit of Spec 4.5.2",
			"rows", tooLarge, "limit_bytes", maxMergeBody, "delivery_id", rd.pushes[0].deliveryID)
	}
	return rows.Err()
}

// automerges reports whether branch is in repo_report.automerge_branches of
// the repository. The caller holds a connection of the pool. The time limit of
// its row makes sure that connections do not wait for each other for ever.
func (w *Worker) automerges(ctx context.Context, repoID int64, branch string) (bool, error) {
	repo, err := w.loadRepo(ctx, w.o.Pool, repoID, false)
	return branch != "" && slices.Contains(repo.view.AutomergeBranches, branch), err
}

// startSuspectCheck runs the check of a bot push in the background: after
// delay, at once if delay is 0, and one more time after 60 s if the first
// check found no merge. Only a miss of the second check counts (Spec 4.5.2).
// The timers live in the memory of the worker and stop when ctx ends; Run
// waits for them at its end. While maxWaitingChecks checks are not finished,
// it waits for one of them.
func (w *Worker) startSuspectCheck(ctx context.Context, c pushCandidate, delay time.Duration) {
	select {
	case w.waiting <- struct{}{}:
		w.full.Store(false)
	default:
		if !w.full.Swap(true) {
			w.log.Warn("inbox: many pushes of the bot wait for their suspect push check; the map waits too",
				"checks", maxWaitingChecks, "repo", c.repoName, "delivery_id", c.deliveryID)
		}
		select {
		case w.waiting <- struct{}{}:
		case <-ctx.Done():
			return // the repeat at the next start covers it
		}
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer func() { <-w.waiting }()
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
		}
	}
}

// recentPushesSQL selects a page of the pushes that a worker mapped between
// two times (Spec 4.5.2: "At its start, a worker repeats the check"). The rows
// of the past do not change, so OFFSET finds the next page. A map that is open
// can add one: the second read of Run finds it.
const recentPushesSQL = `SELECT delivery_id, event, received_at
  FROM plumbline.webhook_inbox
 WHERE event = 'push' AND result IN ('mapped', 'ignored')
   AND processed_at > $1::timestamptz - make_interval(secs => $2) AND processed_at <= $1
 ORDER BY processed_at DESC, delivery_id
 LIMIT $3 OFFSET $4`

// recentPage is the number of pushes in a page of recentPushesSQL.
const recentPage = 1000

// recheckRecentPushes starts the check for each bot push to the default
// branch that was mapped in the last 5 minutes. A start can thus count one
// push again; the alert needs only the first count (Spec 4.5.2). It
// reads the bodies in the background and one at a time, so that many large
// pushes do not delay the map. An error drops no push: the step is repeated
// after SuspectRecheck.
// Design choice: each check starts after a random delay of less than the
// recheck time (60 s), so that the checks of a burst, and their second
// checks, do not all fall due at the same time.
func (w *Worker) recheckRecentPushes(ctx context.Context) {
	began := time.Now()
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		var start time.Time // began by the clock of the database
		for offset := 0; ; {
			n, err := w.recheckPage(ctx, began, &start, offset)
			if offset += n; err == nil && n < recentPage || ctx.Err() != nil {
				return
			}
			if err != nil {
				w.log.Warn("inbox: reading the recent pushes failed, retry",
					"retry_in", w.t.SuspectRecheck, "error", err.Error())
				sleep(ctx, w.t.SuspectRecheck)
			}
		}
	}()
}

// recheckPage starts the checks of one page of recentPushesSQL. n is the
// number of pushes before the first error. The first page sets start.
func (w *Worker) recheckPage(ctx context.Context, began time.Time, start *time.Time, offset int) (n int, err error) {
	bot, page, err := w.recentPushes(ctx, began, start, offset)
	if err != nil {
		return 0, err
	}
	for i, r := range page {
		c, err := w.recentCandidate(ctx, r, bot)
		if err != nil {
			return i, err
		}
		if c != nil {
			w.startSuspectCheck(ctx, *c, recheckJitter(w.t.SuspectRecheck))
		}
	}
	return len(page), nil
}

// recentPushes reads the bot identity and one page of recentPushesSQL, in the
// time of one row.
func (w *Worker) recentPushes(ctx context.Context, began time.Time, start *time.Time, offset int) (bot platform.Bot, page []row, err error) {
	ctx, cancel := context.WithTimeout(ctx, w.t.RowTimeout)
	defer cancel()
	if bot, err = loadBot(ctx, w.o.Pool); err != nil {
		return bot, nil, err
	}
	if start.IsZero() {
		err := w.o.Pool.QueryRow(ctx, `SELECT now() - make_interval(secs => $1)`, time.Since(began).Seconds()).Scan(start)
		if err != nil {
			return bot, nil, err
		}
	}
	rows, err := w.o.Pool.Query(ctx, recentPushesSQL, *start, w.t.SuspectLookback.Seconds(), recentPage, offset)
	if err != nil {
		return bot, nil, err
	}
	page, err = pgx.CollectRows(rows, func(cr pgx.CollectableRow) (r row, err error) {
		err = cr.Scan(&r.deliveryID, &r.event, &r.receivedAt)
		return r, err
	})
	return bot, page, err
}

// recentCandidate reads one push again. The map of the next row can wait for
// it, so it has the time of one row.
func (w *Worker) recentCandidate(ctx context.Context, r row, bot platform.Bot) (*pushCandidate, error) {
	w.body.Lock()
	defer w.body.Unlock()
	ctx, cancel := context.WithTimeout(ctx, w.t.RowTimeout)
	defer cancel()
	ev, err := w.readEvent(ctx, w.o.Pool, bodySQL, r)
	if errors.Is(err, errParse) || errors.Is(err, pgx.ErrNoRows) || err == nil && (ev == nil || ev.Repo == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	repo, err := w.loadRepo(ctx, w.o.Pool, ev.Repo.PlatformID, false)
	if err != nil {
		return nil, err
	}
	return suspectCandidate(r, *ev, bot, repo.view, w.o.Settings.Map), nil
}

// recheckJitter returns a random delay in [0, d).
func recheckJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return rand.N(d)
}
