// Package inbox is the inbox-map worker of plumbline-api (Spec 4.5.2,
// Spec 3.3.11, I-07). It claims the webhook_inbox rows that plumbline-webhook
// inserted, parses each body with the EventMapper of the platform, builds the
// RepoView from the database, maps the event and runs the actions in the
// transaction that holds the row lock. It also counts suspect pushes
// (ADR-034) and deletes old inbox rows (Spec 3.6.3).
//
// One body at a time is in memory, in the read buffer of its connection
// (Spec 4.5.2 "Memory", ADR-040).
//
// The map runs here, not in the controller, so the holder of the App key
// never parses a payload (ADR-013).
package inbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/events"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/retention"
	"github.com/coderpunch/plumbline/internal/store"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// JobQueue is the part of queue.Queue that the worker uses: the enqueue of
// Spec 3.3.2 in the transaction of the inbox row.
type JobQueue interface {
	Enqueue(ctx context.Context, tx pgx.Tx, r queue.EnqueueRequest) (queue.EnqueueResult, error)
}

// TaskQueue is the part of queue.Tasks that the worker uses: the task insert
// of Spec 3.3.10 in the transaction of the inbox row.
type TaskQueue interface {
	Add(ctx context.Context, tx pgx.Tx, t queue.NewTask) (id string, added bool, err error)
}

// Initial values of the worker (Spec 3.3.11, Spec 4.5.2, Spec 3.6.3, I-06).
const (
	DefaultMaxAttempts     = 3
	DefaultPoll            = 5 * time.Second
	DefaultCleanupEvery    = time.Hour
	DefaultSuspectWindow   = 10 * time.Minute
	DefaultSuspectRecheck  = 60 * time.Second
	DefaultSuspectLookback = 5 * time.Minute
	// DefaultRowTimeout bounds the transaction of one row.
	// Design choice: the spec gives no value; 30 s covers a map with a few
	// enqueues and task inserts on a slow database.
	DefaultRowTimeout = 30 * time.Second
	// maxErrorText bounds webhook_inbox.error for a failed attempt, in
	// characters (Spec 3.3.11), as job_history.error_message (Spec 5.9.5).
	maxErrorText = 1024
	// maxValueText bounds, in bytes, a text of a payload that the worker
	// stores as the action, keeps for a check or writes into a log line. The
	// genuine values are much shorter.
	maxValueText = 256
)

// Timing holds the durations and counts of the worker; a zero field takes
// the initial value. Tests shorten them.
type Timing struct {
	MaxAttempts     int           // attempts before result failed (initial 3)
	Poll            time.Duration // fallback poll of LISTEN plumbline_inbox (5 s, I-06)
	CleanupEvery    time.Duration // the inbox delete of Spec 3.6.3 (each hour)
	SuspectWindow   time.Duration // pull_request rows at most this far from the push (10 min)
	SuspectRecheck  time.Duration // the second check (60 s)
	SuspectLookback time.Duration // pushes that a start checks again (5 min), two times
	RowTimeout      time.Duration // one row transaction (30 s)
}

func (t Timing) withDefaults() Timing {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	if t.MaxAttempts <= 0 {
		t.MaxAttempts = DefaultMaxAttempts
	}
	def(&t.Poll, DefaultPoll)
	def(&t.CleanupEvery, DefaultCleanupEvery)
	def(&t.SuspectWindow, DefaultSuspectWindow)
	def(&t.SuspectRecheck, DefaultSuspectRecheck)
	def(&t.SuspectLookback, DefaultSuspectLookback)
	def(&t.RowTimeout, DefaultRowTimeout)
	return t
}

// Options configure the worker.
type Options struct {
	// Pool logs in as plumbline_api (Spec 3.2.12).
	Pool *pgxpool.Pool
	// Mapper is the EventMapper of the platform (Spec 4.1.1).
	Mapper platform.EventMapper
	// Jobs and Tasks run the actions in the transaction of the row.
	Jobs  JobQueue
	Tasks TaskQueue
	// Settings are the configuration values (SettingsFrom).
	Settings Settings
	// Priority returns the effective priority of a webhook job (Spec 4.6):
	// PriorityFrom adds the priorityOffset of the repository rule (Spec
	// 4.3.2). nil gives the base priority of Settings only: limits.jobPriorities
	// or the table of Spec 4.6 (for tests).
	Priority func(reason model.Reason, repoFullName string) int
	// SuspectPush is plumbline_suspect_push_total of metrics.API; nil counts
	// nothing.
	SuspectPush prometheus.Counter
	// JobsEnqueued is plumbline_jobs_enqueued_total of metrics.Common (labels
	// reason and result); nil counts nothing.
	JobsEnqueued *prometheus.CounterVec
	// CleanupDone gets the number of inbox rows that each hourly cleanup
	// deleted and its error (Spec 3.6.3). The api role counts them in the
	// retention metrics of Spec 10.4.4 (D-14). nil counts nothing.
	CleanupDone func(deleted int64, err error)
	// Links builds pull_request.link for the pull request writes of the bot
	// webhooks (Spec 7.6 "Pull requests", Spec 4.1.2); nil writes no pull
	// request row (the M2 behaviour).
	Links platform.LinkBuilder
	// Outbox writes the typed events of the inbox mapping (pr.created,
	// pr.merged, org.installed, org.uninstalled, job.queued; Spec 7.9) in
	// the transaction of the row. nil writes none.
	Outbox *events.Outbox
	Timing Timing
	Log    *slog.Logger
}

// Worker is one inbox-map worker.
type Worker struct {
	o    Options
	t    Timing
	log  *slog.Logger
	wake chan struct{}
	wg   sync.WaitGroup // suspect push checks
	// body is held while a body of up to 25 MiB and its event are in memory:
	// by the map of a row, and by the repeat of the checks at the start.
	body sync.Mutex
	// waiting holds one slot for each suspect push check that is not finished
	// (maxWaitingChecks); full is true while the map waits for a slot.
	waiting chan struct{}
	full    atomic.Bool
	// checks holds one slot for each read of the closed pull requests that
	// runs (suspectChecks). reads has the ones that did not start yet, by the
	// start of their time slot.
	checks  chan struct{}
	readsMu sync.Mutex
	reads   map[int64]*mergeRead
	// mergeQuery runs mergeCandidatesSQL: Options.Pool.Query; tests inject
	// a failure.
	mergeQuery func(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// New returns a worker.
func New(o Options) (*Worker, error) {
	if o.Pool == nil || o.Mapper == nil || o.Jobs == nil || o.Tasks == nil {
		return nil, errors.New("inbox: pool, mapper, job queue and task queue are required")
	}
	if o.Settings.RetentionDays <= 0 {
		o.Settings.RetentionDays = 7
	}
	if o.Priority == nil {
		s := o.Settings
		o.Priority = func(r model.Reason, _ string) int { return s.priority(r) }
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Worker{o: o, t: o.Timing.withDefaults(), log: log, wake: make(chan struct{}, 1),
		waiting: make(chan struct{}, maxWaitingChecks), checks: make(chan struct{}, suspectChecks),
		reads: map[int64]*mergeRead{}, mergeQuery: o.Pool.Query}, nil
}

// Run works until ctx ends: LISTEN plumbline_inbox wakes it, a poll each 5 s
// is the fallback (I-06), and each hour it deletes the old inbox rows
// (Spec 3.6.3). At its start, and one time after it, it checks again the
// suspect pushes of the last 5 minutes (Spec 4.5.2). It returns nil when ctx
// ends, after its timers stopped.
func (w *Worker) Run(ctx context.Context) error {
	defer w.Wait()
	go w.listen(ctx)
	w.recheckRecentPushes(ctx)
	// In a rolling update, an old replica maps pushes after this start, and its
	// end drops their checks. The two reads overlap by the longest time of a
	// map, because the first one does not see a push whose map is open.
	w.wg.Go(func() {
		if sleep(ctx, w.t.SuspectLookback-w.t.RowTimeout) {
			w.recheckRecentPushes(ctx)
		}
	})
	w.cleanup(ctx)

	poll := time.NewTicker(w.t.Poll)
	defer poll.Stop()
	clean := time.NewTicker(w.t.CleanupEvery)
	defer clean.Stop()
	for {
		if _, err := w.Drain(ctx); err != nil && ctx.Err() == nil {
			w.log.Warn("inbox map failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-w.wake:
		case <-poll.C:
		case <-clean.C:
			w.cleanup(ctx)
		}
	}
}

func (w *Worker) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// listen holds LISTEN plumbline_inbox and connects again after an error.
func (w *Worker) listen(ctx context.Context) {
	for ctx.Err() == nil {
		err := queue.Listen(ctx, w.o.Pool, func(string, string) { w.signal() }, queue.ChannelInbox)
		if ctx.Err() != nil {
			return
		}
		w.log.Warn("inbox: LISTEN failed; the poll covers the gap", "error", fmt.Sprint(err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.t.Poll):
			w.signal() // notifications of the gap are lost
		}
	}
}

// cleanup deletes the inbox rows older than retention.webhookInboxDays
// (Spec 3.6.3: the inbox worker, each hour, batches of 1000).
func (w *Worker) cleanup(ctx context.Context) {
	n, err := retention.InboxCleanup(ctx, w.o.Pool, w.o.Settings.RetentionDays)
	if w.o.CleanupDone != nil {
		w.o.CleanupDone(n, err)
	}
	if err != nil && ctx.Err() == nil {
		w.log.Warn("inbox: deleting old rows failed", "error", err.Error())
		return
	}
	if n > 0 {
		w.log.Info("inbox: deleted old rows", "rows", n)
	}
}

// Drain maps rows until no row is claimable or one row fails. A failed row
// waits for the next wake or poll, so a persistent error does not use up its
// attempts at once. After a parse error, which is final, Drain goes on: the
// users of GitHub choose the texts of a body, so the rows of all tenants must
// not wait for it. It returns the number of rows that it handled.
func (w *Worker) Drain(ctx context.Context) (int, error) {
	n := 0
	for ctx.Err() == nil {
		ok, err := w.ProcessOne(ctx)
		if ok {
			n++
		}
		if errors.Is(err, errParse) {
			w.log.Warn("inbox map failed", "error", err.Error())
			continue
		}
		if err != nil || !ok {
			return n, err
		}
	}
	return n, nil
}

// The SQL of Spec 3.3.11.
const (
	// claimSQL takes the oldest open row that no other worker has. The
	// advisory lock belongs to the session, so it ends when the process ends.
	// The first key is "plib" as ASCII, the second is a hash of the delivery
	// ID. PostgreSQL tries the rows of the inner query one after the other
	// until a lock is free. 16 rows are more than there are replicas.
	claimSQL = `SELECT delivery_id, event, received_at
  FROM (SELECT delivery_id, event, received_at
          FROM plumbline.webhook_inbox
         WHERE processed_at IS NULL
         ORDER BY received_at
         LIMIT 16) oldest
 WHERE pg_try_advisory_lock(1886153058, hashtext(delivery_id))
 LIMIT 1`
	// attemptSQL counts an attempt before the map. A row that has all its
	// attempts but no result gets the result failed: each attempt ended with
	// the process or with its database connection. The guard keeps a row that
	// another worker finished after claimSQL read it.
	attemptSQL = `UPDATE plumbline.webhook_inbox
   SET attempts     = LEAST(attempts + 1, $2),
       error        = CASE WHEN attempts < $2 THEN error ELSE $3 END,
       result       = CASE WHEN attempts < $2 THEN NULL ELSE 'failed' END,
       processed_at = CASE WHEN attempts < $2 THEN NULL ELSE now() END
 WHERE delivery_id = $1 AND processed_at IS NULL
RETURNING attempts, result IS NOT NULL`
	// openBodySQL locks the row until the commit; bodySQL only reads it.
	openBodySQL = bodySQL + ` AND processed_at IS NULL FOR UPDATE`
	bodySQL     = `SELECT body FROM plumbline.webhook_inbox WHERE delivery_id = $1`
	// doneSQL and lastValidSQL: the two updates of Spec 3.3.11 with the
	// parameters numbered from $1. An attempt with a result does not count.
	doneSQL = `UPDATE plumbline.webhook_inbox
   SET processed_at = now(), action = $5, result = $2, jobs_enqueued = $3, error = $4,
       attempts = attempts - 1
 WHERE delivery_id = $1`
	lastValidSQL = `UPDATE plumbline.platform
   SET last_valid_webhook_at = GREATEST(coalesce(last_valid_webhook_at, '-infinity'), $1)
 WHERE id = 1`
	// failSQL stores the error of the attempt $4, and the result failed after
	// the last one. uncountSQL gives an attempt back. The first guard keeps a
	// row whose commit reached the database although the worker saw an error.
	// The second one keeps a row that another worker maps now: it can take the
	// row at the end of a connection, before this statement runs.
	failSQL = `UPDATE plumbline.webhook_inbox
   SET error        = $2,
       result       = CASE WHEN attempts >= $3 THEN 'failed' END,
       processed_at = CASE WHEN attempts >= $3 THEN now() END
 WHERE delivery_id = $1 AND processed_at IS NULL AND attempts <= $4`
	uncountSQL = `UPDATE plumbline.webhook_inbox
   SET attempts = attempts - 1
 WHERE delivery_id = $1 AND processed_at IS NULL`
)

// errStopped is webhook_inbox.error of a row that has no attempt left and no
// result (Spec 3.3.11). It does not blame the delivery: a database that stops
// has the same effect as a row that stops the process.
const errStopped = "the last attempt gave no result: the process or its database connection stopped"

// row is one claimed inbox row.
type row struct {
	deliveryID string
	event      string
	receivedAt time.Time
	attempt    int // the number of this attempt
}

// enqueued is one enqueue of a mapped row, for the counter after the commit.
type enqueued struct {
	reason string
	change string
}

// outcome is the result of the map of one row.
type outcome struct {
	result   model.InboxResult
	action   string // "" gives NULL
	jobs     int
	errText  string // "" gives NULL
	enqueues []enqueued
	suspect  *pushCandidate
}

// ProcessOne claims and maps the oldest open row (Spec 3.3.11). ok is false
// if no row is claimable. A parse, map or database error rolls back; the
// worker then stores the error of the attempt and returns it. A row with a
// parse error (errParse) is failed at once. If ctx ends while the row maps
// (the worker stops), the row rolls back and stays claimable with its
// attempts unchanged (Spec 4.5.2).
func (w *Worker) ProcessOne(ctx context.Context) (ok bool, err error) {
	ok, suspect, err := w.processOne(ctx)
	if suspect != nil {
		// This can wait for other checks, so it runs after the row and its
		// connection are free.
		w.startSuspectCheck(ctx, *suspect, 0)
	}
	return ok, err
}

func (w *Worker) processOne(parent context.Context) (ok bool, suspect *pushCandidate, err error) {
	w.body.Lock()
	defer w.body.Unlock()
	ctx, cancel := context.WithTimeout(parent, w.t.RowTimeout)
	defer cancel()
	conn, err := w.o.Pool.Acquire(ctx)
	if err != nil {
		return false, nil, err
	}
	defer release(ctx, conn)
	r, ok, err := w.claim(ctx, conn)
	if err != nil || !ok {
		return false, nil, err
	}
	out, err := w.mapRow(ctx, conn, r)
	if err != nil {
		if parent.Err() != nil {
			// Spec 4.5.2: "A worker that stops in the middle leaves the row
			// claimable. The next worker repeats it." A stop of the worker
			// is no attempt; the RowTimeout is one.
			w.settle(ctx, conn, uncountSQL, r.deliveryID)
			return true, nil, fmt.Errorf("inbox: delivery %s: the worker stops: %w", r.deliveryID, err)
		}
		attempts := w.t.MaxAttempts
		if errors.Is(err, errParse) {
			attempts = 1 // the same body gives the same error
		}
		w.settle(ctx, conn, failSQL, r.deliveryID, truncate(err.Error(), maxErrorText), attempts, r.attempt)
		return true, out.suspect, fmt.Errorf("inbox: delivery %s: %w", r.deliveryID, err)
	}
	for _, e := range out.enqueues {
		if w.o.JobsEnqueued != nil {
			w.o.JobsEnqueued.WithLabelValues(e.reason, e.change).Inc()
		}
	}
	w.log.Debug("inbox: mapped delivery", "delivery_id", r.deliveryID, "event", cut(r.event),
		"result", string(out.result), "jobs", out.jobs, "rule", out.errText)
	return true, out.suspect, nil
}

// claim takes the oldest open row that no other worker has and counts an
// attempt for it (Spec 3.3.11).
//
// Design choice (ADR-040): the count is a transaction of its own, before the
// worker reads the body. A row that stops the process thus gets the result
// failed after its last attempt. With a count after the map, it comes back
// after each start for ever.
func (w *Worker) claim(ctx context.Context, conn *pgxpool.Conn) (r row, ok bool, err error) {
	for {
		err = conn.QueryRow(ctx, claimSQL).Scan(&r.deliveryID, &r.event, &r.receivedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return row{}, false, nil
		}
		if err != nil {
			return row{}, false, err
		}
		failed, err := w.countAttempt(ctx, conn, &r)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// Another worker finished the row after claimSQL read it.
		case err != nil:
			return row{}, false, err
		case failed:
			w.log.Warn("inbox: a delivery has no attempt left; it is failed", "delivery_id", r.deliveryID,
				"event", cut(r.event), "attempts", w.t.MaxAttempts, "error", errStopped)
		default:
			return r, true, nil
		}
	}
}

// countAttempt runs attemptSQL and sets the number of the attempt in r. A stop
// of the worker does not cut it, so the worker knows if the attempt counts and
// can give it back.
func (w *Worker) countAttempt(ctx context.Context, conn *pgxpool.Conn, r *row) (failed bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), queue.WriteTimeout)
	defer cancel()
	err = conn.QueryRow(ctx, attemptSQL, r.deliveryID, w.t.MaxAttempts, errStopped).Scan(&r.attempt, &failed)
	return failed, err
}

// release gives conn and its advisory locks back. If the unlock fails, it
// closes conn, which ends the locks too.
func release(ctx context.Context, conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), queue.WriteTimeout)
	defer cancel()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock_all()`); err != nil {
		_ = conn.Conn().Close(ctx)
	}
	conn.Release()
}

// settle stores the end of an attempt that gave no result: on conn, which has
// the lock of the row, or on another connection if the error closed conn.
func (w *Worker) settle(ctx context.Context, conn *pgxpool.Conn, sql, deliveryID string, args ...any) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), queue.WriteTimeout)
	defer cancel()
	exec := conn.Exec
	if conn.Conn().IsClosed() {
		exec = w.o.Pool.Exec
	}
	if _, err := exec(ctx, sql, append([]any{deliveryID}, args...)...); err != nil {
		w.log.Warn("inbox: the end of an attempt was not stored; the attempt still counts",
			"delivery_id", deliveryID, "error", err.Error())
	}
}

// errParse marks an error of the parser, as opposed to one of the database.
var errParse = errors.New("parsing the body")

// readEvent reads the body of a row with openBodySQL or bodySQL and parses
// it. The event is nil for a body that is not a JSON object.
//
// Design choice (ADR-040): the parser reads the body in the read buffer of
// the connection. A copy needs 25 MiB more.
func (w *Worker) readEvent(ctx context.Context, q querier, sql string, r row) (*platform.Event, error) {
	rows, err := q.Query(ctx, sql, r.deliveryID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectExactlyOneRow(rows, func(cr pgx.CollectableRow) (*platform.Event, error) {
		var body pgtype.DriverBytes
		if err := cr.Scan(&body); err != nil || !isJSONObject(body) {
			return nil, err
		}
		ev, err := w.o.Mapper.Parse(platform.Delivery{ID: r.deliveryID, Event: r.event}, body)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errParse, err)
		}
		return &ev, nil
	})
}

// mapRow maps a claimed row in one transaction. An error of the commit comes
// with the outcome: the row can have its result although the answer of the
// database is lost, and then no other attempt starts its suspect push check.
func (w *Worker) mapRow(ctx context.Context, conn *pgxpool.Conn, r row) (outcome, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return outcome{}, err
	}
	defer store.Rollback(ctx, tx)
	out, err := w.mapEvent(ctx, tx, r)
	if err != nil {
		return outcome{}, err
	}
	return out, tx.Commit(ctx)
}

// mapEvent runs steps 1 to 5 of Spec 4.5.2 in tx.
func (w *Worker) mapEvent(ctx context.Context, tx pgx.Tx, r row) (outcome, error) {
	var out outcome
	ev, err := w.readEvent(ctx, tx, openBodySQL, r)
	if err != nil {
		return out, err
	}
	// Step 1: a body that is not a JSON object is ignored with invalid-json
	// and not tried again (ADR-029).
	if ev == nil {
		out = outcome{result: model.InboxIgnored, errText: model.InboxErrorInvalidJSON}
		return out, w.finish(ctx, tx, r, out)
	}
	if ev.Push != nil && ev.Push.FilesDropped {
		w.log.Warn("inbox: the file lists of a push are above a limit of Spec 4.5.3 or have a wrong type; it counts as a push without file lists",
			"delivery_id", r.deliveryID)
	}
	out.action = ev.Action

	// Step 3: the repository by its platform ID, then the RepoView.
	var repo repoRow
	if ev.Repo != nil {
		repo, err = w.loadRepo(ctx, tx, ev.Repo.PlatformID, ev.Push != nil)
		if err != nil {
			return out, err
		}
	}
	bot, err := loadBot(ctx, tx)
	if err != nil {
		return out, err
	}
	cfg := w.o.Settings.Map

	// Spec 7.6 "Pull requests": the bot pull request of the delivery, in
	// the transaction of the row and before the enqueues.
	if err := w.writePullRequest(ctx, tx, *ev, repo, bot); err != nil {
		return out, err
	}

	// Steps 2 and 4: Map checks the name and gives the actions; run each.
	acts := w.o.Mapper.Map(*ev, repo.view, bot, cfg)
	ran, ignoreRule := false, ""
	for _, a := range acts {
		did, rule, err := w.apply(ctx, tx, r, *ev, repo, a, &out)
		if err != nil {
			return out, err
		}
		ran = ran || did
		if !did && ignoreRule == "" {
			ignoreRule = rule
		}
	}

	// Step 5.
	if ran {
		out.result = model.InboxMapped
	} else {
		out.result = model.InboxIgnored
		out.errText = ignoreRule
		if out.errText == "" {
			// Design choice: a map without an action leaves a rule name.
			out.errText = "no-action"
		}
	}
	out.suspect = suspectCandidate(r, *ev, bot, repo.view, cfg)
	return out, w.finish(ctx, tx, r, out)
}

// Design choice: the rule of an enqueue whose repository has no row. Map
// enqueues only for a known repository, so this is a guard.
const ruleUnknownRepo = "unknown-repo"

// apply runs one action. did reports an enqueue or a task insert; rule is
// the reason of an action that did no work.
func (w *Worker) apply(ctx context.Context, tx pgx.Tx, r row, ev platform.Event, repo repoRow, a platform.Action, out *outcome) (did bool, rule string, err error) {
	switch a.Kind {
	case platform.ActionEnqueue:
		id, name := repo.id, repo.fullName
		if ev.Repo == nil || a.RepoID != ev.Repo.PlatformID || !repo.view.Known {
			other, err := w.loadRepo(ctx, tx, a.RepoID, false)
			if err != nil {
				return false, "", err
			}
			if !other.view.Known {
				return false, ruleUnknownRepo, nil
			}
			id, name = other.id, other.fullName
		}
		reason := model.Reason(a.Reason)
		res, err := w.o.Jobs.Enqueue(ctx, tx, queue.EnqueueRequest{
			RepoID:     id,
			Reason:     a.Reason,
			Priority:   w.o.Priority(reason, name),
			Delay:      w.o.Settings.Debounce, // Spec 4.5.5
			TriggerRef: r.deliveryID,
		})
		if err != nil {
			return false, "", fmt.Errorf("enqueue of %s with reason %s: %w", name, a.Reason, err)
		}
		out.jobs++
		out.enqueues = append(out.enqueues, enqueued{reason: a.Reason, change: res.Change})
		return true, "", nil

	case platform.ActionSync:
		if a.Installation == 0 {
			return false, a.Rule, nil
		}
		orgID, err := orgOfInstallation(ctx, tx, a.Installation)
		if err != nil {
			return false, "", err
		}
		// Spec 4.5.7 rules 3 and 4: for a repository that is not in the
		// database, app-sync only in a known installation; else ignore (U-42).
		if ev.Repo != nil && !repo.view.Known && orgID == nil {
			return false, a.Rule, nil
		}
		// Spec 4.2.1, Spec 4.10.2: type external, dedup key
		// app-sync:<installation ID>, payload installationId and fromWebhook.
		if _, _, err := w.o.Tasks.Add(ctx, tx, tasks.WebhookAppSync(a.Installation, orgID)); err != nil {
			return false, "", fmt.Errorf("app-sync task for installation %d: %w", a.Installation, err)
		}
		return true, "", nil

	case platform.ActionRemediateScan:
		// Spec 4.5.4 row 43: the map gives this action only when the
		// remediate scheduler is on for a tenant (SettingsFrom).
		n, _ := tasks.Fixed(model.TaskRemediateScan, model.TaskReasonWebhook) // Spec 4.10.2
		if _, _, err := w.o.Tasks.Add(ctx, tx, n); err != nil {
			return false, "", fmt.Errorf("remediate-scan task: %w", err)
		}
		return true, "", nil
	}
	return false, a.Rule, nil
}

// finish writes the result of the row and platform.last_valid_webhook_at
// (Spec 3.3.11, Spec 4.5.2 step 5). An inbox row exists only for a delivery
// with a good signature, so each mapped or ignored row is a valid delivery
// (Spec 4.5.8).
func (w *Worker) finish(ctx context.Context, tx pgx.Tx, r row, out outcome) error {
	if _, err := tx.Exec(ctx, doneSQL, r.deliveryID, string(out.result), out.jobs,
		nullText(out.errText), nullText(cut(out.action))); err != nil {
		return fmt.Errorf("updating the inbox row: %w", err)
	}
	if _, err := tx.Exec(ctx, lastValidSQL, r.receivedAt); err != nil {
		return fmt.Errorf("updating platform.last_valid_webhook_at: %w", err)
	}
	return nil
}

// repoRow is the repository of an event with its RepoView.
type repoRow struct {
	id       int64
	fullName string
	view     platform.RepoView
}

// repoViewSQL reads the RepoView of Spec 4.5.3. A removed repository
// (state removed) reads as not known.
//
// Design choice: a delivery for a removed repository then gives the app-sync
// of Spec 4.5.7 rule 3, which finds a repository that came back.
//
// It reads the package files only for a push (Spec 4.5.2 step 3): the map
// needs them for no other event, and a job can store 2 MiB of names.
const repoViewSQL = `SELECT r.id, r.full_name, r.enabled, o.suspended OR o.removed_at IS NOT NULL, r.status,
       r.effective_base_branches, coalesce(r.effective_branch_prefix, ''),
       coalesce(rr.automerge_branches, '{}'), CASE WHEN $2 THEN r.package_files END,
       coalesce(r.config_file_name, ''), coalesce(r.dashboard_issue, 0)
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
  LEFT JOIN plumbline.repo_report rr ON rr.repo_id = r.id
 WHERE r.platform_key = $1 AND r.state = 'installed'`

// loadRepo reads the repository with the platform ID, for a push with its
// package files. An unknown repository gives a RepoView with Known false.
func (w *Worker) loadRepo(ctx context.Context, q querier, platformID int64, push bool) (repoRow, error) {
	var (
		rr     repoRow
		status string
	)
	v := &rr.view
	err := q.QueryRow(ctx, repoViewSQL, strconv.FormatInt(platformID, 10), push).Scan(
		&rr.id, &rr.fullName, &v.Enabled, &v.OrgSuspended, &status, &v.BaseBranches, &v.BranchPrefix,
		&v.AutomergeBranches, &v.PackageFiles, &v.ConfigFileName, &v.DashboardIssue)
	if errors.Is(err, pgx.ErrNoRows) {
		return repoRow{}, nil
	}
	if err != nil {
		return repoRow{}, fmt.Errorf("reading repository %d: %w", platformID, err)
	}
	v.Known = true
	v.Status = status
	v.OnboardingBranch = w.o.Settings.OnboardingBranch
	v.RebaseLabel = w.o.Settings.RebaseLabel
	return rr, nil
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// loadBot reads the bot identity that the controller writes (Spec 4.5.2).
// Without a platform row the identity is not known.
func loadBot(ctx context.Context, q querier) (platform.Bot, error) {
	var b platform.Bot
	err := q.QueryRow(ctx, `SELECT coalesce(bot_user_id, 0), coalesce(bot_login, '') FROM plumbline.platform WHERE id = 1`).
		Scan(&b.UserID, &b.Login)
	if errors.Is(err, pgx.ErrNoRows) {
		return platform.Bot{}, nil
	}
	if err != nil {
		return platform.Bot{}, fmt.Errorf("reading the bot identity: %w", err)
	}
	return b, nil
}

// orgOfInstallation returns the org row of an installation, or nil.
func orgOfInstallation(ctx context.Context, q querier, installation int64) (*int64, error) {
	var id int64
	err := q.QueryRow(ctx, `SELECT id FROM plumbline.org WHERE installation_id = $1`, installation).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the organization of installation %d: %w", installation, err)
	}
	return &id, nil
}

// isJSONObject is the rule of Spec 4.5.2 step 1: valid JSON with an object
// at the top.
func isJSONObject(body []byte) bool {
	t := bytes.TrimLeft(body, " \t\r\n")
	return len(t) > 0 && t[0] == '{' && json.Valid(t)
}

func nullText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// truncate returns the first n characters of s.
func truncate(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// cut returns the first maxValueText bytes of s, in memory of its own: a part
// of a long string keeps all of it in memory.
func cut(s string) string {
	if len(s) <= maxValueText {
		return s
	}
	return strings.Clone(strings.ToValidUTF8(s[:maxValueText], ""))
}

// Stats are the inbox values of the scrape of plumbline-api (Spec 10.4.4).
type Stats struct {
	Backlog   int        // plumbline_webhook_inbox_backlog
	Oldest    float64    // plumbline_webhook_inbox_oldest_seconds; 0 without an open row
	LastValid *time.Time // platform.last_valid_webhook_at; nil while NULL (the series is absent)
}

// ReadStats reads the inbox gauges of Spec 10.4.4.
func ReadStats(ctx context.Context, q querier) (Stats, error) {
	var s Stats
	err := q.QueryRow(ctx, `SELECT count(*), coalesce(extract(epoch FROM now() - min(received_at)), 0)::float8
  FROM plumbline.webhook_inbox WHERE processed_at IS NULL`).Scan(&s.Backlog, &s.Oldest)
	if err != nil {
		return Stats{}, err
	}
	err = q.QueryRow(ctx, `SELECT last_valid_webhook_at FROM plumbline.platform WHERE id = 1`).Scan(&s.LastValid)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Stats{}, err
	}
	return s, nil
}
