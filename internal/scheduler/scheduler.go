package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"
	_ "time/tzdata" // Spec 4.4.4: the binary embeds the zone database

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/appsync/rules"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// CheckEvery is the check interval of the schedulers (Spec 3.4.4: each
// second, initial).
const CheckEvery = time.Second

// BatchSize is the number of repositories of one enqueue transaction of a
// fire (Spec 4.4.5 step 3: 500, initial).
const BatchSize = 500

// Results of plumbline_scheduler_fires_total (Spec 4.4.6, Spec 10.4.5).
const (
	ResultFired     = "fired"
	ResultDuplicate = "duplicate"
	ResultReplayed  = "replayed"
	ResultSkipped   = "skipped"
)

// maxMissedCount bounds the count of older missed fires that the first
// check after a take logs (design choice: a log line and a counter, not a
// replay, so a bound keeps the check short).
const maxMissedCount = 10000

// Options are the dependencies of a Scheduler.
type Options struct {
	Config  *config.Config
	Entries []Entry // nil: Entries(Config)
	Fires   leader.FireStore
	Fencer  leader.Fencer
	Queue   queue.Queue
	// RenewEvery is server.leaderLease.renewEvery: the replay rule of Spec
	// 3.4.4. Zero gives leader.DefaultRenewEvery.
	RenewEvery time.Duration
	Metrics    *metrics.Controller // optional
	// JobsEnqueued is plumbline_jobs_enqueued_total of metrics.Common,
	// curried with the role (labels reason, result; Spec 10.4.2, EE-045).
	// Optional.
	JobsEnqueued *prometheus.CounterVec
	Log          *slog.Logger
	// Now and Jitter are the clock and the random spread; tests set them.
	// Jitter returns a uniform random duration in [0, max].
	Now    func() time.Time
	Jitter func(limit time.Duration) time.Duration
	// Shuffle permutes n items (Spec 4.4.5 step 2, EE-030); tests set it.
	Shuffle func(n int, swap func(i, j int))
}

// Scheduler runs the schedulers of Spec 4.4 on the leader.
type Scheduler struct {
	o        Options
	entries  []Entry
	byName   map[model.SchedulerName]Entry
	resolver *rules.Resolver
	// checkEvery and backoff are CheckEvery and retryBackoff; tests set
	// shorter values.
	checkEvery time.Duration
	backoff    func(n int) time.Duration
}

// New returns a scheduler. It fails for a cron value that does not parse.
func New(o Options) (*Scheduler, error) {
	if o.Config == nil || o.Fires == nil || o.Fencer == nil || o.Queue == nil {
		return nil, errors.New("scheduler: Config, Fires, Fencer and Queue are required")
	}
	entries := o.Entries
	if entries == nil {
		var err error
		if entries, err = Entries(o.Config); err != nil {
			return nil, err
		}
	}
	res, err := rules.NewResolver(o.Config.RepositoryRules)
	if err != nil {
		return nil, err
	}
	if o.RenewEvery <= 0 {
		o.RenewEvery = leader.DefaultRenewEvery
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Jitter == nil {
		o.Jitter = Jitter
	}
	if o.Shuffle == nil {
		o.Shuffle = rand.Shuffle
	}
	s := &Scheduler{o: o, entries: entries, byName: map[model.SchedulerName]Entry{}, resolver: res,
		checkEvery: CheckEvery, backoff: retryBackoff}
	for _, e := range entries {
		s.byName[e.Name] = e
	}
	return s, nil
}

// Jitter returns a uniform random duration in [0, max] (the start spread of
// Spec 4.4.5). max 0 gives 0: the spread is off.
func Jitter(limit time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(limit) + 1))
}

// Names returns the scheduler_state names, for the label sets of the
// metrics (metrics.LeaderSets.Schedulers).
func (s *Scheduler) Names() []string {
	out := make([]string, len(s.entries))
	for i, e := range s.entries {
		out[i] = string(e.Name)
	}
	return out
}

// Term is the scheduler state of one lease term.
type Term struct {
	s     *Scheduler
	fence leader.Fence
	state map[model.SchedulerName]leader.SchedulerState
	// mark is the newest fire time that this term recorded or found
	// recorded for each scheduler; absent before the first check.
	mark map[model.SchedulerName]time.Time
}

func (s *Scheduler) newTerm(f leader.Fence) *Term {
	return &Term{s: s, fence: f, state: map[model.SchedulerName]leader.SchedulerState{}, mark: map[model.SchedulerName]time.Time{}}
}

// Start begins a term after a lease take (Spec 4.2.7 step F). It writes
// scheduler_state from the configuration (Spec 3.4.5) and runs the start
// rule of the value always (Spec 4.4.2 case 2, ADR-026): each repository
// that an always scheduler selects gets one entry. It returns the first
// error; Run retries a plain error.
func (s *Scheduler) Start(ctx context.Context, f leader.Fence) (*Term, error) {
	t := s.newTerm(f)
	if err := t.syncState(ctx); err != nil {
		return nil, err
	}
	now := s.o.Now()
	for _, e := range s.alwaysEntries() {
		if err := t.startAlways(ctx, e, now); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// syncState writes scheduler_state for each entry (Spec 3.4.5).
func (t *Term) syncState(ctx context.Context) error {
	tz := TimeZone(t.s.o.Config)
	for _, e := range t.s.entries {
		st, err := t.s.o.Fires.SyncSchedulerState(ctx, t.fence, e.Name, e.Value, tz)
		if err != nil {
			return fmt.Errorf("scheduler %s: state: %w", e.Name, err)
		}
		t.state[e.Name] = st
	}
	return nil
}

// alwaysEntries returns the job entries with the value always.
func (s *Scheduler) alwaysEntries() []Entry {
	var out []Entry
	for _, e := range s.entries {
		if e.Job != "" && e.Always() {
			out = append(out, e)
		}
	}
	return out
}

// startAlways runs the start rule of the value always for e (Spec 4.4.2
// case 2). base is the time of the take; a retry keeps it, so the trigger
// reference stays the same. The enqueue upsert makes a repeat safe.
func (t *Term) startAlways(ctx context.Context, e Entry, base time.Time) error {
	s := t.s
	n, err := s.enqueueSelection(ctx, t.fence, e, func() time.Duration { return s.o.Jitter(s.o.Config.Schedulers.Spread) }, base)
	if err != nil {
		return fmt.Errorf("scheduler %s: start rule of always: %w", e.Name, err)
	}
	s.o.Log.Info("scheduler: start rule of always enqueued the selected repositories", "scheduler", e.Name, "repositories", n)
	return nil
}

// Run starts a term and checks the schedulers each CheckEvery until ctx
// ends. It returns leader.ErrNotLeader when a fence fails, and nil when ctx
// ends.
//
// Spec 3.4.3: only a failed fence stops the leader work. A plain database
// error (a timeout, a lost connection) of the start of the term is logged
// and retried with a back-off, as a failed check is (Spec 10.1.2: active
// jobs continue during a PostgreSQL outage). The cron checks need
// scheduler_state, so they wait for it. They do not wait for the start rule
// of always: a failed start rule is retried at a later tick while the cron
// checks continue.
func (s *Scheduler) Run(ctx context.Context, f leader.Fence) error {
	t := s.newTerm(f)
	for attempt := 0; ; attempt++ {
		err := t.syncState(ctx)
		if err == nil {
			break
		}
		if errors.Is(err, leader.ErrNotLeader) {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		s.o.Log.Warn("scheduler: state sync failed, retry", "error", err)
		if !sleepCtx(ctx, s.backoff(attempt)) {
			return nil
		}
	}
	base := s.o.Now()
	pending := s.alwaysEntries()
	var (
		retryAt time.Time
		attempt int
	)
	tick := time.NewTicker(s.checkEvery)
	defer tick.Stop()
	for {
		if len(pending) > 0 && !time.Now().Before(retryAt) {
			var failed []Entry
			for _, e := range pending {
				err := t.startAlways(ctx, e, base)
				if err == nil {
					continue
				}
				if errors.Is(err, leader.ErrNotLeader) {
					return err
				}
				if ctx.Err() != nil {
					return nil
				}
				s.o.Log.Warn("scheduler: start rule of always failed, retry", "error", err)
				failed = append(failed, e)
			}
			pending = failed
			if len(pending) > 0 {
				retryAt = time.Now().Add(s.backoff(attempt))
				attempt++
			}
		}
		if err := t.Check(ctx); err != nil {
			if errors.Is(err, leader.ErrNotLeader) {
				return err
			}
			if ctx.Err() != nil {
				return nil
			}
			s.o.Log.Warn("scheduler: check failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// retryBackoff returns the wait before retry n (0 based) of a failed start
// step. Design choice: CheckEvery doubled for each failure, at most
// maxRetryWait; the spec gives no value.
func retryBackoff(n int) time.Duration {
	if n > 5 {
		return maxRetryWait
	}
	return min(CheckEvery<<n, maxRetryWait)
}

// maxRetryWait bounds the back-off of retryBackoff.
const maxRetryWait = 30 * time.Second

// sleepCtx waits d or until ctx ends; it reports false when ctx ended.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-tm.C:
		return true
	}
}

// Check runs one check of each cron scheduler (Spec 3.4.4, Spec 3.4.5). It
// continues after the error of one scheduler and returns the first error;
// a failed fence stops it at once.
func (t *Term) Check(ctx context.Context) error {
	var first error
	for _, e := range t.s.entries {
		if e.Cron == nil {
			continue
		}
		if err := t.check(ctx, e); err != nil {
			if errors.Is(err, leader.ErrNotLeader) {
				return err
			}
			if first == nil {
				first = fmt.Errorf("scheduler %s: %w", e.Name, err)
			}
		}
	}
	return first
}

func (t *Term) check(ctx context.Context, e Entry) error {
	s := t.s
	now := s.o.Now()
	p := e.Cron.Last(now)
	if p.IsZero() {
		return nil
	}
	mark, seen := t.mark[e.Name]
	if seen && !p.After(mark) {
		return nil
	}
	st := t.state[e.Name]
	if !seen {
		// The first check of the term: a new leader has no record of fires
		// in its memory (Spec 3.4.5).
		ok, err := s.o.Fires.FireExists(ctx, e.Name, p)
		if err != nil {
			return err
		}
		if ok {
			t.mark[e.Name] = p
			s.nextGauge(e, p)
			return nil
		}
		if st.LastScheduling != nil {
			mark = *st.LastScheduling
		}
	}
	// The older missed fires (mark, p) are logged and counted only on a
	// path that moves t.mark to p, so a failed RecordFire that the next
	// check repeats counts them one time (Spec 3.4.5, Spec 4.4.6).
	if !leader.ShouldRecord(p, st.ConfiguredAt) {
		// Spec 3.4.5: a fire before configured_at is skipped, so a new
		// installation or a changed value gives no immediate run.
		t.logMissed(e, mark, p)
		s.o.Log.Info("scheduler: fire before the last change of the value skipped", "scheduler", e.Name, "fireAt", p)
		s.count(e, ResultSkipped, 1)
		t.mark[e.Name] = p
		s.nextGauge(e, p)
		return nil
	}
	replay := leader.IsReplay(p, now, s.o.RenewEvery)
	next := e.Cron.Next(p)
	res, err := s.o.Fires.RecordFire(ctx, t.fence, leader.FireRequest{
		Name: e.Name, FireAt: p, Replay: replay,
		Action: e.Action, Executor: e.Executor, Priority: e.Priority, DedupKey: e.DedupKey,
		NextFireAt: next,
	})
	if err != nil {
		return err
	}
	t.logMissed(e, mark, p)
	t.mark[e.Name] = p
	s.nextGauge(e, p)
	switch {
	case !res.Recorded:
		s.count(e, ResultDuplicate, 1)
	case replay:
		s.o.Log.Info("scheduler: missed fire replayed", "scheduler", e.Name, "fireAt", p, "task_id", res.TaskID)
		s.count(e, ResultReplayed, 1)
	default:
		s.count(e, ResultFired, 1)
	}
	if res.Recorded && res.TaskID == "" {
		s.o.Log.Info("scheduler: an open task with the same dedup key does the work of the fire",
			"scheduler", e.Name, "fireAt", p, "dedupKey", e.DedupKey)
	}
	return nil
}

// logMissed logs and counts the fires after from and before p: older missed
// fires are never replayed (Spec 3.4.5, Spec 4.4.6).
func (t *Term) logMissed(e Entry, from, p time.Time) {
	if from.IsZero() {
		return
	}
	n := 0
	for at := e.Cron.Next(from); !at.IsZero() && at.Before(p) && n < maxMissedCount; at = e.Cron.Next(at) {
		n++
	}
	if n == 0 {
		return
	}
	t.s.o.Log.Warn("scheduler: older missed fires skipped", "scheduler", e.Name, "after", from, "before", p, "count", n)
	t.s.count(e, ResultSkipped, n)
}

func (s *Scheduler) count(e Entry, result string, n int) {
	if s.o.Metrics != nil {
		s.o.Metrics.SchedulerFires.WithLabelValues(string(e.Name), result).Add(float64(n))
	}
}

// countEnqueued adds the enqueue results of one committed fenced
// transaction to plumbline_jobs_enqueued_total (Spec 10.4.2). The caller
// calls it only after WithFence returned nil, so a rolled-back transaction
// or a lost fence counts nothing.
func (s *Scheduler) countEnqueued(reason model.Reason, changes []string) {
	if s.o.JobsEnqueued == nil {
		return
	}
	for _, c := range changes {
		s.o.JobsEnqueued.WithLabelValues(string(reason), c).Inc()
	}
}

func (s *Scheduler) nextGauge(e Entry, p time.Time) {
	if s.o.Metrics == nil {
		return
	}
	if next := e.Cron.Next(p); !next.IsZero() {
		s.o.Metrics.SchedulerNextFire.WithLabelValues(string(e.Name)).Set(float64(next.Unix()))
	}
}
