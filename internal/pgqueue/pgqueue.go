// Package pgqueue is the PostgreSQL-backed job queue (serve mode with a
// database configured). It preserves the in-memory queue's semantics —
// per-key dedup, one remembered rerun for a running key, bounded concurrency
// with stable worker slots, drain on shutdown — while adding durability
// (pending jobs survive restarts, killed runs are re-queued) and cross-pod
// coordination (SKIP LOCKED claiming, so multiple replicas share the work
// without ever running one key twice).
//
// Design notes:
//
//   - Claiming is poll-based (default 2s) with an immediate local wake after
//     enqueues and completions. No LISTEN/NOTIFY: a renovate run takes
//     minutes, and polling has fewer failure modes across CNPG failovers.
//   - One heartbeat ticker refreshes all locally running rows; a shortfall in
//     matched rows means another pod stale-recovered our job (logged loudly —
//     the duplicate run is bounded by renovate's idempotency).
//   - Finish is retried with backoff so a brief database blip at completion
//     doesn't turn a finished job into a spurious "recovered" duplicate. On
//     ultimate failure the slot is released anyway (stale recovery repairs
//     the row) so shutdown never hangs on a dead database.
//   - Enqueue is accepted even while draining: the row persists for the next
//     pod, which is strictly better than the in-memory queue's "draining"
//     rejection.
package pgqueue

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/store"
)

// Options tune the queue's timers; zero values take the defaults below
// (overridden in tests).
type Options struct {
	Poll         time.Duration // claim attempt interval
	Heartbeat    time.Duration // running-row heartbeat interval
	StaleAfter   time.Duration // heartbeat age at which a row is recovered
	RecoverEvery time.Duration // stale-recovery sweep interval
	PruneEvery   time.Duration // history retention sweep interval
	Retention    time.Duration // history retention (0 = keep forever)
}

// WithDefaults fills unset timers (Retention 0 keeps meaning "forever").
func (o Options) WithDefaults() Options {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.Poll, 2*time.Second)
	def(&o.Heartbeat, 30*time.Second)
	def(&o.StaleAfter, 5*time.Minute)
	def(&o.RecoverEvery, time.Minute)
	def(&o.PruneEvery, 24*time.Hour)
	return o
}

type Queue struct {
	st      *store.Store
	execute func(job queue.Job, slot int) error
	killed  func() bool // did shutdown actually SIGTERM running children?
	me      string      // pod identity for claimed_by
	log     *slog.Logger
	opts    Options

	mu          sync.Mutex
	freeSlots   []int
	running     map[int64]queue.Job // job id -> job (for heartbeats + idle)
	claiming    int                 // claim RPCs in flight (they hold no slot entry and no running entry)
	draining    bool
	coalesced   int
	idleWaiters []chan struct{}

	wake chan struct{}
}

func New(st *store.Store, concurrency int, execute func(queue.Job, int) error, killed func() bool,
	me string, opts Options, log *slog.Logger) *Queue {
	if concurrency < 1 {
		concurrency = 1
	}
	if killed == nil {
		killed = func() bool { return false }
	}
	q := &Queue{
		st:      st,
		execute: execute,
		killed:  killed,
		me:      me,
		log:     log,
		opts:    opts.WithDefaults(),
		running: map[int64]queue.Job{},
		wake:    make(chan struct{}, 1),
	}
	for i := 0; i < concurrency; i++ {
		q.freeSlots = append(q.freeSlots, i)
	}
	go q.claimLoop()
	go q.heartbeatLoop()
	go q.maintenanceLoop()
	return q
}

func (q *Queue) wakeUp() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Enqueue persists the job. Unlike the in-memory queue it keeps accepting
// jobs while draining — they run on the next pod (or another replica).
func (q *Queue) Enqueue(job queue.Job) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := q.st.Enqueue(ctx, job)
	if err != nil {
		q.log.Error("enqueue failed", "key", job.Key, "reason", job.Reason, "error", err.Error())
		return "", err
	}
	switch result {
	case "coalesced":
		q.mu.Lock()
		q.coalesced++
		q.mu.Unlock()
		q.log.Debug("job coalesced with pending job", "key", job.Key, "reason", job.Reason)
	case "rerun-scheduled":
		q.mu.Lock()
		q.coalesced++
		q.mu.Unlock()
		q.log.Info("job already running, scheduling rerun", "key", job.Key, "reason", job.Reason)
	default:
		q.log.Info("job queued", "key", job.Key, "reason", job.Reason)
	}
	q.wakeUp()
	return result, nil
}

func (q *Queue) claimLoop() {
	ticker := time.NewTicker(q.opts.Poll)
	defer ticker.Stop()
	for {
		q.claimAvailable()
		select {
		case <-ticker.C:
		case <-q.wake:
		}
	}
}

// claimAvailable claims jobs while local slots are free. It also decides
// idleness: with nothing running locally and either draining or an empty
// claim attempt, idle waiters are released.
func (q *Queue) claimAvailable() {
	for {
		q.mu.Lock()
		if q.draining || q.killed() || len(q.freeSlots) == 0 {
			q.flushIdleLocked(false)
			q.mu.Unlock()
			return
		}
		slot := q.freeSlots[0]
		q.freeSlots = q.freeSlots[1:]
		// The claim RPC happens outside the lock; q.claiming keeps it visible
		// to Stop()/OnIdle() so a graceful shutdown cannot slip out between a
		// claim committing in the database and the job registering locally
		// (which would strand a fresh 'running' row until stale recovery).
		q.claiming++
		q.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		claimed, err := q.st.Claim(ctx, q.me)
		cancel()

		if err != nil || claimed == nil {
			if err != nil {
				q.log.Warn("claim attempt failed", "error", err.Error())
			}
			q.mu.Lock()
			q.claiming--
			q.freeSlots = append(q.freeSlots, slot)
			q.flushIdleLocked(err == nil) // an empty claim proves nothing is claimable
			q.mu.Unlock()
			return
		}

		q.mu.Lock()
		q.claiming--
		// Registered even if draining began meanwhile: drain waits for running
		// jobs, so a claim that raced Stop() simply executes during the grace.
		q.running[claimed.ID] = claimed.Job
		q.mu.Unlock()
		q.log.Info("job claimed", "key", claimed.Job.Key, "reason", claimed.Job.Reason, "id", claimed.ID, "slot", slot)
		go q.run(*claimed, slot)
	}
}

func (q *Queue) run(claimed store.Claimed, slot int) {
	started := time.Now()
	err := q.execute(claimed.Job, slot)

	status, errText, requeue := store.StatusSucceeded, "", false
	switch {
	case err == nil:
	case q.killed():
		// Shutdown SIGTERMed the child: the failure is ours, not the job's —
		// record it interrupted and hand it to the next pod.
		status, errText, requeue = store.StatusInterrupted, err.Error(), true
	default:
		status, errText = store.StatusFailed, err.Error()
	}
	q.finishWithRetry(claimed, status, errText, requeue)

	if err != nil {
		q.log.Error("job failed", "key", claimed.Job.Key, "duration", time.Since(started), "error", err.Error())
	} else {
		q.log.Info("job completed", "key", claimed.Job.Key, "duration", time.Since(started))
	}

	q.mu.Lock()
	delete(q.running, claimed.ID)
	q.freeSlots = append(q.freeSlots, slot)
	q.flushIdleLocked(false)
	q.mu.Unlock()
	q.wakeUp() // a parked rerun for this key may now be claimable
}

// finishWithRetry records the terminal status, retrying briefly so a
// seconds-long failover doesn't spuriously "recover" a finished job. The job
// stays in the heartbeat set (q.running) for the whole retry window.
func (q *Queue) finishWithRetry(claimed store.Claimed, status, errText string, requeue bool) {
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := q.st.Finish(ctx, claimed.ID, q.me, claimed.Job.Key, status, errText, requeue)
		cancel()
		switch {
		case err == nil:
			return
		case errors.Is(err, store.ErrNotOwner):
			q.log.Warn("job was recovered by another pod while we ran it; its duplicate result is discarded",
				"key", claimed.Job.Key, "id", claimed.ID)
			return
		case attempt >= 5:
			q.log.Error("recording job result failed permanently; stale recovery will repair the row",
				"key", claimed.Job.Key, "id", claimed.ID, "status", status, "error", err.Error())
			return
		}
		q.log.Warn("recording job result failed, retrying", "key", claimed.Job.Key, "attempt", attempt, "error", err.Error())
		time.Sleep(backoff)
		backoff *= 2
	}
}

func (q *Queue) heartbeatLoop() {
	ticker := time.NewTicker(q.opts.Heartbeat)
	defer ticker.Stop()
	for range ticker.C {
		q.mu.Lock()
		ids := make([]int64, 0, len(q.running))
		for id := range q.running {
			ids = append(ids, id)
		}
		q.mu.Unlock()
		if len(ids) == 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		matched, err := q.st.Heartbeat(ctx, q.me, ids)
		cancel()
		if err != nil {
			q.log.Warn("heartbeat failed", "jobs", len(ids), "error", err.Error())
			continue
		}
		matchedSet := make(map[int64]bool, len(matched))
		for _, id := range matched {
			matchedSet[id] = true
		}
		// Only ids still executing locally indicate lost ownership — a
		// missing id that already left q.running just finished normally
		// between the snapshot and the UPDATE.
		var lost []int64
		q.mu.Lock()
		for _, id := range ids {
			if _, stillRunning := q.running[id]; stillRunning && !matchedSet[id] {
				lost = append(lost, id)
			}
		}
		q.mu.Unlock()
		if len(lost) > 0 {
			q.log.Warn("lost ownership of running job(s) — stale-recovered by another pod; "+
				"a duplicate run may be in progress (renovate is idempotent)",
				"jobIds", lost)
		}
	}
}

func (q *Queue) maintenanceLoop() {
	recoverTicker := time.NewTicker(q.opts.RecoverEvery)
	pruneTicker := time.NewTicker(q.opts.PruneEvery)
	defer recoverTicker.Stop()
	defer pruneTicker.Stop()
	for {
		select {
		case <-recoverTicker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			n, err := q.st.RecoverStale(ctx, q.opts.StaleAfter)
			cancel()
			if err != nil {
				q.log.Warn("stale job recovery failed", "error", err.Error())
			} else if n > 0 {
				q.log.Warn("recovered stale running jobs", "count", n)
				q.wakeUp()
			}
		case <-pruneTicker.C:
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			finished, orphaned, err := q.st.Prune(ctx, q.opts.Retention)
			cancel()
			if err != nil {
				q.log.Warn("history prune failed", "error", err.Error())
			} else if finished > 0 || orphaned > 0 {
				q.log.Info("pruned job history", "finished", finished, "orphanedPending", orphaned)
			}
		}
	}
}

// Stop stops claiming new jobs (graceful shutdown). Running jobs finish and
// keep heartbeating; pending rows stay in the database for the next pod.
func (q *Queue) Stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.draining {
		return
	}
	q.draining = true
	q.log.Info("queue draining, pending jobs remain persisted", "running", len(q.running))
	q.flushIdleLocked(false)
}

func (q *Queue) flushIdleLocked(claimCameUpEmpty bool) {
	if q.claiming > 0 || len(q.running) > 0 || !(q.draining || claimCameUpEmpty) {
		return
	}
	for _, ch := range q.idleWaiters {
		close(ch)
	}
	q.idleWaiters = nil
}

// OnIdle returns a channel closed once no jobs are running or being claimed
// locally (and, unless draining, a claim attempt has come up empty).
func (q *Queue) OnIdle() <-chan struct{} {
	ch := make(chan struct{})
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.claiming == 0 && len(q.running) == 0 && q.draining {
		close(ch)
		return ch
	}
	q.idleWaiters = append(q.idleWaiters, ch)
	q.wakeUp() // let the claim loop decide idleness promptly
	return ch
}

// Snapshot reports the cluster-wide queue state: pending/running key lists
// (capped) and counts within the retention window. Coalesced stays
// process-local. Errors surface so /status can answer 503 instead of lying.
func (q *Queue) Snapshot() (queue.Snapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	qs, err := q.st.QueueSnapshot(ctx)
	if err != nil {
		return queue.Snapshot{}, err
	}
	q.mu.Lock()
	coalesced := q.coalesced
	q.mu.Unlock()
	return queue.Snapshot{
		Pending: qs.Pending,
		Running: qs.Running,
		Stats: queue.Stats{
			Queued:    qs.PendingCount,
			Coalesced: coalesced,
			Completed: qs.Succeeded,
			Failed:    qs.Failed,
		},
	}, nil
}
