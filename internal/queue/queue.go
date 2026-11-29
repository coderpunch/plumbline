// Package queue is an in-memory job queue with per-key deduplication and
// bounded concurrency.
//
//   - A job already pending with the same key is coalesced (dropped).
//   - A job whose key is currently RUNNING is remembered and re-enqueued when
//     the running one finishes (webhook events arriving mid-run are not lost).
//   - Each running job gets a stable worker slot index (0..concurrency-1) so
//     runners can use disjoint working directories.
//   - Stop() drains: pending jobs are abandoned, running jobs finish.
package queue

import (
	"log/slog"
	"time"
)

// Priority classes for Job.Priority. Higher-priority jobs are dequeued first;
// within a class jobs run FIFO. Coalescing escalates: a pending job hit by a
// higher-priority duplicate is promoted, never demoted.
const (
	PriorityBatch       = 0 // scheduled sweeps and their per-installation expansion
	PriorityInteractive = 1 // webhook-triggered jobs ("webhooks first", à la Mend CE)
)

type Job struct {
	Key            string
	Kind           string // "repo" | "installation" | "full"
	Repo           string
	InstallationID int64
	Reason         string
	Priority       int // PriorityBatch (zero value) or PriorityInteractive
}

type Stats struct {
	Queued    int `json:"queued"`
	Coalesced int `json:"coalesced"`
	Completed int `json:"completed"`
	Failed    int `json:"failed"`
}

type Snapshot struct {
	Pending []string `json:"pending"`
	Running []string `json:"running"`
	Stats
}

type runState struct {
	rerun *Job
}

type Queue struct {
	execute func(job Job, slot int) error
	log     *slog.Logger

	// ops serializes all state transitions (an actor loop instead of a mutex
	// keeps rerun-enqueue-from-completion trivially deadlock-free).
	ops chan func()

	pendingHi   []Job          // PriorityInteractive, FIFO
	pendingLo   []Job          // PriorityBatch, FIFO; drained only when pendingHi is empty
	pendingKeys map[string]int // key -> current priority of the pending entry
	running     map[string]*runState
	freeSlots   []int
	draining    bool
	idleWaiters []chan struct{}
	stats       Stats
}

func New(concurrency int, execute func(job Job, slot int) error, log *slog.Logger) *Queue {
	if concurrency < 1 {
		concurrency = 1
	}
	q := &Queue{
		execute:     execute,
		log:         log,
		ops:         make(chan func()),
		pendingKeys: map[string]int{},
		running:     map[string]*runState{},
	}
	for i := 0; i < concurrency; i++ {
		q.freeSlots = append(q.freeSlots, i)
	}
	go func() {
		for op := range q.ops {
			op()
		}
	}()
	return q
}

func (q *Queue) do(op func()) {
	done := make(chan struct{})
	q.ops <- func() {
		op()
		close(done)
	}
	<-done
}

// Enqueue returns "queued", "coalesced", "rerun-scheduled" or "draining".
func (q *Queue) Enqueue(job Job) string {
	var result string
	q.do(func() { result = q.enqueueLocked(job) })
	return result
}

func (q *Queue) enqueueLocked(job Job) string {
	pendingPrio, isPending := q.pendingKeys[job.Key]
	switch {
	case q.draining:
		q.log.Info("queue is draining, job rejected", "key", job.Key, "reason", job.Reason)
		return "draining"
	case isPending:
		q.stats.Coalesced++
		if job.Priority > pendingPrio {
			q.promoteLocked(job.Key, job.Priority)
			q.log.Info("job coalesced and promoted", "key", job.Key, "reason", job.Reason, "priority", job.Priority)
		} else {
			q.log.Debug("job coalesced with pending job", "key", job.Key, "reason", job.Reason)
		}
		return "coalesced"
	case q.running[job.Key] != nil:
		// Remember the latest event, at the highest priority seen while running.
		if prev := q.running[job.Key].rerun; prev != nil && prev.Priority > job.Priority {
			job.Priority = prev.Priority
		}
		q.running[job.Key].rerun = &job
		q.stats.Coalesced++
		q.log.Info("job already running, scheduling rerun", "key", job.Key, "reason", job.Reason)
		return "rerun-scheduled"
	default:
		if job.Priority > PriorityBatch {
			q.pendingHi = append(q.pendingHi, job)
		} else {
			q.pendingLo = append(q.pendingLo, job)
		}
		q.pendingKeys[job.Key] = job.Priority
		q.stats.Queued++
		q.log.Info("job queued", "key", job.Key, "reason", job.Reason,
			"priority", job.Priority, "pending", len(q.pendingHi)+len(q.pendingLo))
		q.pumpLocked()
		return "queued"
	}
}

// promoteLocked moves a pending batch entry into the interactive queue (its
// FIFO position restarts at the back of the higher class).
func (q *Queue) promoteLocked(key string, priority int) {
	for i, j := range q.pendingLo {
		if j.Key == key {
			q.pendingLo = append(q.pendingLo[:i], q.pendingLo[i+1:]...)
			j.Priority = priority
			q.pendingHi = append(q.pendingHi, j)
			q.pendingKeys[key] = priority
			return
		}
	}
}

func (q *Queue) pumpLocked() {
	for !q.draining && len(q.freeSlots) > 0 && len(q.pendingHi)+len(q.pendingLo) > 0 {
		var job Job
		if len(q.pendingHi) > 0 {
			job, q.pendingHi = q.pendingHi[0], q.pendingHi[1:]
		} else {
			job, q.pendingLo = q.pendingLo[0], q.pendingLo[1:]
		}
		delete(q.pendingKeys, job.Key)
		slot := q.freeSlots[0]
		q.freeSlots = q.freeSlots[1:]
		state := &runState{}
		q.running[job.Key] = state

		go q.run(job, slot, state)
	}
	if len(q.running) == 0 && (q.draining || len(q.pendingHi)+len(q.pendingLo) == 0) {
		for _, ch := range q.idleWaiters {
			close(ch)
		}
		q.idleWaiters = nil
	}
}

func (q *Queue) run(job Job, slot int, state *runState) {
	started := time.Now()
	err := q.execute(job, slot)

	q.do(func() {
		if err != nil {
			q.stats.Failed++
			q.log.Error("job failed", "key", job.Key, "duration", time.Since(started), "error", err.Error())
		} else {
			q.stats.Completed++
			q.log.Info("job completed", "key", job.Key, "duration", time.Since(started))
		}
		delete(q.running, job.Key)
		q.freeSlots = append(q.freeSlots, slot)
		if state.rerun != nil {
			q.enqueueLocked(*state.rerun)
		}
		q.pumpLocked()
	})
}

// Stop stops starting new jobs (graceful shutdown). Pending jobs are
// abandoned; running jobs finish and OnIdle() then unblocks.
func (q *Queue) Stop() {
	q.do(func() {
		if q.draining {
			return
		}
		q.draining = true
		q.log.Info("queue draining", "abandonedPending", len(q.pendingHi)+len(q.pendingLo), "running", len(q.running))
		q.pumpLocked() // flush idle waiters if nothing is running
	})
}

// OnIdle returns a channel closed once no jobs are running (and, unless
// draining, none pending).
func (q *Queue) OnIdle() <-chan struct{} {
	ch := make(chan struct{})
	q.do(func() {
		if len(q.running) == 0 && (q.draining || len(q.pendingHi)+len(q.pendingLo) == 0) {
			close(ch)
			return
		}
		q.idleWaiters = append(q.idleWaiters, ch)
	})
	return ch
}

func (q *Queue) Snapshot() Snapshot {
	var snap Snapshot
	q.do(func() {
		snap.Stats = q.stats
		// Claim order: interactive first, FIFO within each class.
		for _, j := range q.pendingHi {
			snap.Pending = append(snap.Pending, j.Key)
		}
		for _, j := range q.pendingLo {
			snap.Pending = append(snap.Pending, j.Key)
		}
		for k := range q.running {
			snap.Running = append(snap.Running, k)
		}
	})
	return snap
}
