package tasks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/places"
	"github.com/coderpunch/plumbline/internal/queue"
)

// Run is one claimed task as its handler sees it.
type Run struct {
	Task *queue.Task
	// Fence is the fence of the term for a controller task; nil for an api
	// task. The handler runs each write behind it (Spec 4.10.3, ADR-005).
	Fence *queue.Fence
}

// Handler runs the work of one task action. A nil error completes the task
// with success. An error fails the attempt: the task retries with the
// back-off of Spec 4.10.3 until the last attempt. An error that wraps
// leader.ErrNotLeader ends the term: the runner stops and leaves the task
// to the lease expiry. Permanent marks an error that must not retry.
type Handler interface {
	Handle(ctx context.Context, r Run) error
}

// HandlerFunc adapts a function to Handler.
type HandlerFunc func(ctx context.Context, r Run) error

// Handle implements Handler.
func (f HandlerFunc) Handle(ctx context.Context, r Run) error { return f(ctx, r) }

// FinalFailer is an optional interface of a Handler. The runner calls
// FinalFailure once after its own write moved the task to task_history with
// the result failed (Spec 4.10.3), on each path: the last failed attempt, a
// Permanent error, and the claim after the last attempt whose lease expired
// (the handler does not run again then). It runs after that write, so a task
// that another worker completed does not call it. Its error is logged; the
// task stays failed. The purge task writes its jobs.purge row with the
// result failed here (Spec 8.3).
//
// Design choice: the hook runs after the result write, not in its
// transaction (queue.Tasks has no transaction seam); a process that stops
// between the two writes loses the hook.
type FinalFailer interface {
	FinalFailure(ctx context.Context, r Run) error
}

type permanent struct{ err error }

func (p permanent) Error() string { return p.err.Error() }
func (p permanent) Unwrap() error { return p.err }

// Permanent wraps err so that the runner completes the task with failed at
// once, without a retry (for example a payload that does not decode).
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanent{err: err}
}

// Config holds the settings of a runner. The zero values take the initial
// values of Spec 4.10.3 (queue.TaskLease, queue.TaskRenewEvery,
// queue.TaskMaxAttempts) and the 5 s poll of I-06.
type Config struct {
	Executor model.TaskExecutor
	// Holder is the holder of the process. Each worker claims with its own
	// claimed_by value, Holder + "/w<n>" (see Runner.worker).
	Holder      string
	Lease       time.Duration
	RenewEvery  time.Duration
	MaxAttempts int
	Poll        time.Duration
	Workers     int
	// AtOnce is the largest number of tasks of an action that run at the
	// same time (Spec 4.10.3, ADR-040). An action without an entry has no
	// bound but Workers.
	AtOnce map[model.TaskAction]int
	Log    *slog.Logger
	// Results counts the ends: plumbline_tasks_total{type, action, result}
	// (Spec 10.4.4 for the api runner, Spec 10.4.5 for the controller
	// runner, D-12). Duration observes
	// plumbline_task_duration_seconds{type, action}. type is task.type and
	// action is task.action (the closed set model.TaskActions). Both are
	// optional.
	Results  *prometheus.CounterVec
	Duration *prometheus.HistogramVec
	// Required are the actions whose handler Missing checks; nil is
	// M1Actions. The controller passes M2Actions when it registers the
	// depot-kv-purge handler (M2 plan Section 2.8).
	Required []model.TaskAction
}

// Runner claims and runs the tasks of one executor (Spec 4.10.3).
type Runner struct {
	cfg      Config
	places   map[model.TaskAction]*places.Places // of Config.AtOnce
	mu       sync.RWMutex
	handlers map[model.TaskAction]Handler
	wake     chan struct{}
}

// result label of a failure that is not final (Spec 10.4.4).
const resultRetried = "retried"

// errLost is the cause of a handler context whose task lease was lost.
var errLost = errors.New("tasks: the task lease was lost")

// New returns a runner. It returns an error for an unknown executor or an
// empty holder.
func New(cfg Config) (*Runner, error) {
	if !cfg.Executor.Valid() || cfg.Holder == "" {
		return nil, fmt.Errorf("tasks: runner needs a valid executor and a holder")
	}
	if cfg.Lease <= 0 {
		cfg.Lease = queue.TaskLease
	}
	if cfg.RenewEvery <= 0 {
		cfg.RenewEvery = queue.TaskRenewEvery
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = queue.TaskMaxAttempts
	}
	if cfg.Poll <= 0 {
		cfg.Poll = 5 * time.Second
	}
	if cfg.Workers <= 0 {
		cfg.Workers = 1
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	r := &Runner{cfg: cfg, places: map[model.TaskAction]*places.Places{},
		handlers: map[model.TaskAction]Handler{}, wake: make(chan struct{}, 1)}
	for a, n := range cfg.AtOnce {
		if n < 1 {
			return nil, fmt.Errorf("tasks: %d tasks of action %q at the same time", n, a)
		}
		r.places[a] = places.New(n, 0)
	}
	return r, nil
}

// Register sets the handler of an action. The action must belong to the
// executor of the runner (Spec 4.10.2).
func (r *Runner) Register(a model.TaskAction, h Handler) error {
	if a.Executor() != r.cfg.Executor {
		return fmt.Errorf("tasks: action %q runs on %q, not on %q", a, a.Executor(), r.cfg.Executor)
	}
	if h == nil {
		return fmt.Errorf("tasks: nil handler for %q", a)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handlers[a] = h
	return nil
}

// Missing returns the actions of Config.Required (M1Actions when nil) of
// the executor that have no handler. The role wiring checks it at start.
func (r *Runner) Missing() []model.TaskAction {
	r.mu.RLock()
	defer r.mu.RUnlock()
	required := r.cfg.Required
	if required == nil {
		required = M1Actions
	}
	var out []model.TaskAction
	for _, a := range required {
		if a.Executor() == r.cfg.Executor && r.handlers[a] == nil {
			out = append(out, a)
		}
	}
	return out
}

// Wake wakes one idle worker. Connect it to LISTEN plumbline_tasks with the
// executor as the payload (I-06). It never blocks.
func (r *Runner) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run runs the workers of an api runner until ctx ends (no leader).
func (r *Runner) Run(ctx context.Context, q queue.Tasks) error {
	return r.run(ctx, q, nil)
}

// RunFenced runs the workers of a controller runner for one term. The
// claim, renew and result writes run behind f (queue.Tasks.Fenced). It
// returns leader.ErrNotLeader when the fence fails, and nil when ctx ends.
func (r *Runner) RunFenced(ctx context.Context, q queue.Tasks, f queue.Fence) error {
	return r.run(ctx, q.Fenced(f), &f)
}

func (r *Runner) run(ctx context.Context, q queue.Tasks, f *queue.Fence) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for n := range r.cfg.Workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.worker(ctx, q, f, fmt.Sprintf("%s/w%d", r.cfg.Holder, n)); err != nil {
				cancel(err)
			}
		}()
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// worker claims and runs tasks one at a time with its own claimed_by value.
//
// Design choice (Spec 3.3.10: "No row: another worker took it"): each worker
// of a process has its own holder, so the claimed_by guard of renew, fail
// and complete also tells apart two workers of one process. A worker whose
// lease expired and whose task another worker of the same process claimed
// again then finds no row at its next renew and stops its handler (errLost).
func (r *Runner) worker(ctx context.Context, q queue.Tasks, f *queue.Fence, holder string) error {
	timer := time.NewTimer(r.cfg.Poll)
	defer timer.Stop()
	for {
		ran, err := r.runOnce(ctx, q, f, holder)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, leader.ErrNotLeader) {
				return err
			}
			r.cfg.Log.Warn("tasks: claim failed", "executor", r.cfg.Executor, "error", err)
		}
		if ran && err == nil {
			continue // a task ran: look for the next one at once
		}
		timer.Reset(r.cfg.Poll)
		select {
		case <-ctx.Done():
			return nil
		case <-r.wake:
		case <-timer.C:
		}
	}
}

// RunOnce claims one task with the holder of the configuration and runs it.
// ran is false if no task waited. q is the fenced queue for a controller
// runner; f is then its fence.
func (r *Runner) RunOnce(ctx context.Context, q queue.Tasks, f *queue.Fence) (ran bool, err error) {
	return r.runOnce(ctx, q, f, r.cfg.Holder)
}

// runOnce takes a place of each action of Config.AtOnce before the claim. It
// claims no task of an action without a free place: such a task waits in the
// queue, where another replica can take it (Spec 4.10.3, ADR-040). The place
// of the claimed task is free again when its run ended.
func (r *Runner) runOnce(ctx context.Context, q queue.Tasks, f *queue.Fence, holder string) (ran bool, err error) {
	var full []string
	held := map[model.TaskAction]*places.Places{}
	defer func() {
		for _, p := range held {
			p.Leave()
		}
	}()
	for a, p := range r.places {
		if p.Take(ctx) {
			held[a] = p
		} else {
			full = append(full, string(a))
		}
	}
	t, err := q.Claim(ctx, string(r.cfg.Executor), holder, r.cfg.Lease, full...)
	if err != nil || t == nil {
		return false, err
	}
	for a, p := range held {
		if a != t.Action {
			delete(held, a)
			p.Leave()
		}
	}
	return true, r.execute(ctx, q, f, t, holder)
}

func (r *Runner) execute(ctx context.Context, q queue.Tasks, f *queue.Fence, t *queue.Task, holder string) error {
	log := r.cfg.Log.With("task_id", t.ID, "action", t.Action, "attempt", t.Attempts)
	if t.Attempts > r.cfg.MaxAttempts {
		// Spec 4.10.3: "After 3 failed attempts (initial), the task moves to
		// task_history with result failed". Fail puts a task back to pending
		// only below the maximum, so a claim above it follows attempts that
		// ended without a result: the worker died and the lease expired.
		// The handler does not run again.
		text := fmt.Sprintf("the task ended without a result in %d attempts (lease expired)", t.Attempts-1)
		if err := q.Complete(context.WithoutCancel(ctx), t.ID, holder, string(model.TaskFailed), text); err != nil {
			return r.writeErr(log, err)
		}
		log.Error("tasks: task failed; its lease expired after the last attempt")
		r.count(t, string(model.TaskFailed))
		r.finalFailure(ctx, log, r.handler(t.Action), Run{Task: t, Fence: f})
		return nil
	}
	h := r.handler(t.Action)

	start := time.Now()
	hctx, cancel := context.WithCancelCause(ctx)
	stopRenew := r.renew(hctx, cancel, q, t.ID, holder)
	var herr error
	if h == nil {
		herr = fmt.Errorf("tasks: no handler for action %q on %s", t.Action, r.cfg.Executor)
	} else {
		herr = safeHandle(hctx, h, Run{Task: t, Fence: f})
	}
	stopRenew()
	cause := context.Cause(hctx)
	cancel(nil)
	if r.cfg.Duration != nil {
		r.cfg.Duration.WithLabelValues(string(t.Type), string(t.Action)).Observe(time.Since(start).Seconds())
	}

	switch {
	case errors.Is(cause, errLost):
		// Spec 3.3.10: no renew row means that another worker took the task.
		log.Warn("tasks: lease lost; another worker runs the task")
		return nil
	case errors.Is(cause, leader.ErrNotLeader) || errors.Is(herr, leader.ErrNotLeader):
		return leader.ErrNotLeader
	case herr != nil && ctx.Err() != nil:
		// The process or the term stops: the lease expiry hands the task on.
		return nil
	}
	// The result writes must not fail because the handler used up its context.
	wctx := context.WithoutCancel(ctx)
	if herr == nil {
		if err := q.Complete(wctx, t.ID, holder, string(model.TaskSuccess), ""); err != nil {
			return r.writeErr(log, err)
		}
		r.count(t, string(model.TaskSuccess))
		return nil
	}
	text := truncate(herr.Error(), 1024)
	var p permanent
	if errors.As(herr, &p) {
		if err := q.Complete(wctx, t.ID, holder, string(model.TaskFailed), text); err != nil {
			return r.writeErr(log, err)
		}
		log.Error("tasks: task failed without a retry", "error", herr)
		r.count(t, string(model.TaskFailed))
		r.finalFailure(wctx, log, h, Run{Task: t, Fence: f})
		return nil
	}
	final, err := q.Fail(wctx, t.ID, holder, text, r.cfg.MaxAttempts)
	if err != nil {
		return r.writeErr(log, err)
	}
	if final {
		// Spec 4.10.3: after the last attempt the task moves to task_history.
		log.Error("tasks: task failed after the last attempt", "error", herr)
		r.count(t, string(model.TaskFailed))
		r.finalFailure(wctx, log, h, Run{Task: t, Fence: f})
	} else {
		log.Warn("tasks: task attempt failed; it retries", "error", herr)
		r.count(t, resultRetried)
	}
	return nil
}

func (r *Runner) handler(a model.TaskAction) Handler {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.handlers[a]
}

// finalFailure calls the FinalFailer hook of h, if it has one, after the
// task moved to task_history with failed. A panic of the hook is an error.
func (r *Runner) finalFailure(ctx context.Context, log *slog.Logger, h Handler, run Run) {
	ff, ok := h.(FinalFailer)
	if !ok {
		return
	}
	err := func() (err error) {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("tasks: final failure hook of %q panicked: %v", run.Task.Action, p)
			}
		}()
		return ff.FinalFailure(context.WithoutCancel(ctx), run)
	}()
	if err != nil {
		log.Error("tasks: final failure hook failed", "error", err)
	}
}

func (r *Runner) writeErr(log *slog.Logger, err error) error {
	if errors.Is(err, leader.ErrNotLeader) {
		return err
	}
	if errors.Is(err, queue.ErrTaskNotHeld) {
		log.Warn("tasks: the task is no longer held by this worker")
		return nil
	}
	return err
}

func (r *Runner) count(t *queue.Task, result string) {
	if r.cfg.Results != nil {
		r.cfg.Results.WithLabelValues(string(t.Type), string(t.Action), result).Inc()
	}
}

// renew renews the lease each RenewEvery (Spec 4.10.3) until the returned
// stop function runs. A lost lease or a failed fence cancels ctx.
func (r *Runner) renew(ctx context.Context, cancel context.CancelCauseFunc, q queue.Tasks, id, holder string) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(r.cfg.RenewEvery)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			ok, err := q.Renew(ctx, id, holder, r.cfg.Lease)
			switch {
			case errors.Is(err, leader.ErrNotLeader):
				cancel(leader.ErrNotLeader)
				return
			case err != nil:
				if ctx.Err() == nil {
					r.cfg.Log.Warn("tasks: lease renew failed", "task_id", id, "error", err)
				}
			case !ok:
				cancel(errLost)
				return
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// safeHandle runs the handler and turns a panic into an error, so that one
// bad task does not stop the role.
func safeHandle(ctx context.Context, h Handler, r Run) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("tasks: handler of %q panicked: %v", r.Task.Action, p)
		}
	}()
	return h.Handle(ctx, r)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
