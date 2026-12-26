package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// fakeTasks is an in-memory queue.Tasks for the runner tests.
type fakeTasks struct {
	mu        sync.Mutex
	pending   []*queue.Task
	completed map[string]string // id -> result
	failed    map[string]int    // id -> Fail calls
	renewOK   bool
	renews    int
	fenceErr  error
	fenced    *queue.Fence
}

func newFake(ts ...*queue.Task) *fakeTasks {
	return &fakeTasks{pending: ts, completed: map[string]string{}, failed: map[string]int{}, renewOK: true}
}

func (f *fakeTasks) Add(context.Context, pgx.Tx, queue.NewTask) (string, bool, error) {
	return "", false, errors.New("not used")
}

func (f *fakeTasks) Claim(_ context.Context, executor, holder string, _ time.Duration, except ...string) (*queue.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fenceErr != nil {
		return nil, f.fenceErr
	}
	for i, t := range f.pending {
		if string(t.Executor) == executor && !slices.Contains(except, string(t.Action)) {
			f.pending = append(f.pending[:i], f.pending[i+1:]...)
			t.Attempts++
			t.ClaimedBy = holder
			return t, nil
		}
	}
	return nil, nil
}

func (f *fakeTasks) Renew(context.Context, string, string, time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renews++
	return f.renewOK, f.fenceErr
}

func (f *fakeTasks) Fail(_ context.Context, id, _, _ string, maxAttempts int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failed[id]++
	if f.failed[id] >= maxAttempts {
		f.completed[id] = string(model.TaskFailed)
		return true, nil
	}
	return false, nil
}

func (f *fakeTasks) Complete(_ context.Context, id, _, result, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed[id] = result
	return nil
}

func (f *fakeTasks) Fenced(fe queue.Fence) queue.Tasks {
	f.fenced = &fe
	return f
}

func task(id string, a model.TaskAction) *queue.Task {
	return &queue.Task{ID: id, Action: a, Executor: a.Executor(), Type: model.TaskInternal, Payload: json.RawMessage(`{}`)}
}

func newRunner(t *testing.T, ex model.TaskExecutor, results *prometheus.CounterVec) *Runner {
	t.Helper()
	r, err := New(Config{Executor: ex, Holder: "pod/0123456789abcdef", RenewEvery: 5 * time.Millisecond,
		Poll: 5 * time.Millisecond, Results: results})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func resultsVec() *prometheus.CounterVec {
	return prometheus.NewCounterVec(prometheus.CounterOpts{Name: "plumbline_tasks_total"}, []string{"type", "action", "result"})
}

// TestRunnerCompleteAndFail: Spec 4.10.3: success moves the task to
// task_history with success; a failure below the maximum retries; the last
// failure completes it with failed; a permanent error fails at once.
func TestRunnerCompleteAndFail(t *testing.T) {
	ctx := context.Background()
	results := resultsVec()
	durations := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "plumbline_task_duration_seconds"}, []string{"type", "action"})
	r := newRunner(t, model.ExecutorAPI, results)
	r.cfg.Duration = durations
	calls := 0
	if err := r.Register(model.TaskPurge, HandlerFunc(func(context.Context, Run) error { calls++; return nil })); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	if err := r.Register(model.TaskLogExpire, HandlerFunc(func(context.Context, Run) error { return boom })); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(model.TaskSessionExpire, HandlerFunc(func(context.Context, Run) error { return Permanent(boom) })); err != nil {
		t.Fatal(err)
	}
	q := newFake(task("ok", model.TaskPurge), task("bad", model.TaskLogExpire), task("perm", model.TaskSessionExpire))
	for range 3 {
		if ran, err := r.RunOnce(ctx, q, nil); !ran || err != nil {
			t.Fatalf("RunOnce = %v, %v", ran, err)
		}
	}
	if q.completed["ok"] != "success" || calls != 1 {
		t.Errorf("success: %v, %d calls", q.completed, calls)
	}
	if q.failed["bad"] != 1 || q.completed["bad"] != "" {
		t.Errorf("first failure must retry: %v %v", q.failed, q.completed)
	}
	if q.completed["perm"] != "failed" || q.failed["perm"] != 0 {
		t.Errorf("permanent: %v %v", q.failed, q.completed)
	}
	// Two more attempts of "bad": the third is final (queue.TaskMaxAttempts).
	for range 2 {
		q.pending = append(q.pending, task("bad", model.TaskLogExpire))
		if _, err := r.RunOnce(ctx, q, nil); err != nil {
			t.Fatal(err)
		}
	}
	if q.completed["bad"] != "failed" || q.failed["bad"] != queue.TaskMaxAttempts {
		t.Errorf("final failure: %v %v", q.failed, q.completed)
	}
	if ran, err := r.RunOnce(ctx, q, nil); ran || err != nil {
		t.Errorf("empty queue: %v, %v", ran, err)
	}
	// Spec 10.4.4 and D-12: success, failed and retried, by task type and
	// task action.
	for _, c := range []struct {
		action model.TaskAction
		result string
		want   float64
	}{
		{model.TaskPurge, "success", 1}, {model.TaskPurge, "failed", 0},
		{model.TaskLogExpire, "failed", 1}, {model.TaskLogExpire, "retried", 2}, {model.TaskLogExpire, "success", 0},
		{model.TaskSessionExpire, "failed", 1}, {model.TaskSessionExpire, "retried", 0},
	} {
		if got := counter(t, results, "internal", string(c.action), c.result); got != c.want {
			t.Errorf("tasks_total{type=internal,action=%s,result=%s} = %v, want %v", c.action, c.result, got, c.want)
		}
	}
	// plumbline_task_duration_seconds{type, action}: one observation for
	// each run of a handler (Spec 10.4.4, D-12).
	var m dto.Metric
	if err := durations.WithLabelValues("internal", string(model.TaskLogExpire)).(prometheus.Histogram).Write(&m); err != nil {
		t.Fatal(err)
	}
	if got := m.GetHistogram().GetSampleCount(); got != 3 {
		t.Errorf("task_duration_seconds_count{type=internal,action=log-expire} = %d, want 3", got)
	}
}

// TestRunnerNoHandler: a task of an action without a handler fails and
// retries (it is not lost).
func TestRunnerNoHandler(t *testing.T) {
	r := newRunner(t, model.ExecutorAPI, nil)
	q := newFake(task("x", model.TaskIngest))
	if _, err := r.RunOnce(context.Background(), q, nil); err != nil {
		t.Fatal(err)
	}
	if q.failed["x"] != 1 {
		t.Errorf("no handler: %v", q.failed)
	}
}

// TestRunnerLeaseLost: Spec 3.3.10: a renew without a row means that
// another worker took the task; the handler context ends and the runner
// writes no result.
func TestRunnerLeaseLost(t *testing.T) {
	r := newRunner(t, model.ExecutorAPI, nil)
	if err := r.Register(model.TaskPurge, HandlerFunc(func(ctx context.Context, _ Run) error {
		<-ctx.Done()
		return ctx.Err()
	})); err != nil {
		t.Fatal(err)
	}
	q := newFake(task("t", model.TaskPurge))
	q.renewOK = false
	if _, err := r.RunOnce(context.Background(), q, nil); err != nil {
		t.Fatal(err)
	}
	if len(q.completed) != 0 || len(q.failed) != 0 || q.renews == 0 {
		t.Errorf("lost lease wrote a result: %v %v renews=%d", q.completed, q.failed, q.renews)
	}
}

// TestRunnerFenced: Spec 4.10.3: controller tasks run behind the fence of
// the term; the handler gets the fence; a failed fence stops the runner
// with leader.ErrNotLeader and writes no result.
func TestRunnerFenced(t *testing.T) {
	r := newRunner(t, model.ExecutorController, nil)
	fence := queue.Fence{Lease: leader.LeaseController, Holder: "pod/0123456789abcdef", Epoch: 7}
	var got *queue.Fence
	if err := r.Register(model.TaskAppSync, HandlerFunc(func(_ context.Context, run Run) error {
		got = run.Fence
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(model.TaskRetention, HandlerFunc(func(context.Context, Run) error {
		return leader.ErrNotLeader
	})); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(model.TaskPurge, HandlerFunc(func(context.Context, Run) error { return nil })); err == nil {
		t.Error("an api action must not register on the controller runner")
	}
	q := newFake(task("sync", model.TaskAppSync), task("ret", model.TaskRetention))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := r.RunFenced(ctx, q, fence)
	if !errors.Is(err, leader.ErrNotLeader) {
		t.Fatalf("RunFenced = %v, want ErrNotLeader", err)
	}
	if q.fenced == nil || *q.fenced != fence || got == nil || *got != fence {
		t.Errorf("fence not passed: %+v %+v", q.fenced, got)
	}
	if q.completed["sync"] != "success" || q.completed["ret"] != "" || q.failed["ret"] != 0 {
		t.Errorf("results: %v %v", q.completed, q.failed)
	}
	// A claim behind a failed fence also stops the runner.
	q2 := newFake()
	q2.fenceErr = leader.ErrNotLeader
	if err := r.RunFenced(ctx, q2, fence); !errors.Is(err, leader.ErrNotLeader) {
		t.Errorf("fence failure at the claim: %v", err)
	}
}

// TestRunnerMissing: the M1 task types of each executor (Spec 13.4.3).
func TestRunnerMissing(t *testing.T) {
	c := newRunner(t, model.ExecutorController, nil)
	if got := c.Missing(); len(got) != 3 {
		t.Errorf("controller M1 actions without handler: %v", got)
	}
	a := newRunner(t, model.ExecutorAPI, nil)
	_ = a.Register(model.TaskPurge, PurgeHandler{})
	if got := a.Missing(); len(got) != 3 {
		t.Errorf("api M1 actions without handler: %v", got)
	}
	// M2 (Spec 13.4.4, M2 plan Section 2.8): with Required M2Actions, the
	// controller also needs the depot-kv-purge handler.
	m2, err := New(Config{Executor: model.ExecutorController, Holder: "pod/0123456789abcdef", Required: M2Actions})
	if err != nil {
		t.Fatal(err)
	}
	if got := m2.Missing(); len(got) != 4 || got[3] != model.TaskDepotKVPurge {
		t.Errorf("controller M2 actions without handler: %v", got)
	}
	if len(M1Actions) != 7 || !slices.Contains(M2Actions, model.TaskDepotKVPurge) || slices.Contains(M1Actions, model.TaskDepotKVPurge) {
		t.Errorf("M1Actions %v, M2Actions %v", M1Actions, M2Actions)
	}
}

// TestRunnerWake: a wake-up (I-06) makes an idle worker claim at once.
func TestRunnerWake(t *testing.T) {
	r, err := New(Config{Executor: model.ExecutorAPI, Holder: "pod/0123456789abcdef", Poll: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	_ = r.Register(model.TaskPurge, HandlerFunc(func(context.Context, Run) error { close(done); return nil }))
	q := newFake()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = r.Run(ctx, q) }()
	time.Sleep(20 * time.Millisecond)
	q.mu.Lock()
	q.pending = append(q.pending, task("w", model.TaskPurge))
	q.mu.Unlock()
	r.Wake()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the wake-up did not run the task")
	}
}

// TestRunnerAtOnce: Spec 4.10.3 (ADR-040). At most two ingests run at the
// same time. The others stay in the queue and are not claimed, and the other
// workers run the other tasks.
func TestRunnerAtOnce(t *testing.T) {
	r, err := New(Config{Executor: model.ExecutorAPI, Holder: "pod/0123456789abcdef", Workers: 4,
		Poll: 5 * time.Millisecond, AtOnce: map[model.TaskAction]int{model.TaskIngest: 2}})
	if err != nil {
		t.Fatal(err)
	}
	q := newFake()
	for _, id := range []string{"i1", "i2", "i3", "i4", "i5"} {
		q.pending = append(q.pending, task(id, model.TaskIngest))
	}
	for _, id := range []string{"p1", "p2", "p3", "p4"} {
		q.pending = append(q.pending, task(id, model.TaskPurge))
	}
	started, release := make(chan string, 5), make(chan struct{})
	_ = r.Register(model.TaskIngest, HandlerFunc(func(_ context.Context, run Run) error {
		started <- run.Task.ID
		<-release
		return nil
	}))
	_ = r.Register(model.TaskPurge, HandlerFunc(func(context.Context, Run) error { return nil }))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx, q) }()
	state := func() (waiting int, completed int) {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.pending), len(q.completed)
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				w, c := state()
				t.Fatalf("%s: %d ingests started, %d tasks wait, %d ended", what, len(started), w, c)
			}
		}
	}
	for n := 2; n <= 5; n++ {
		// n ingests started, n-2 of them and the 4 other tasks ended.
		wait("two ingests", func() bool { _, c := state(); return len(started) == n && c == 4+n-2 })
		time.Sleep(30 * time.Millisecond) // a third ingest would start now
		if w, _ := state(); len(started) != n || w != 5-n {
			t.Fatalf("%d ingests started, %d tasks wait, want %d and %d", len(started), w, n, 5-n)
		}
		release <- struct{}{}
	}
	release <- struct{}{}
	wait("all tasks", func() bool { _, c := state(); return c == 9 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := r.places[model.TaskIngest].Taken(); n != 0 {
		t.Errorf("%d places taken at the end", n)
	}
	if _, err := New(Config{Executor: model.ExecutorAPI, Holder: "h", AtOnce: map[model.TaskAction]int{model.TaskIngest: 0}}); err == nil {
		t.Error("no place for an action is not an error")
	}
}

// TestRunnerAtOnceLeaves: a claim and a task give their place back on each
// path.
func TestRunnerAtOnceLeaves(t *testing.T) {
	boom := errors.New("boom")
	for _, c := range []struct {
		name    string
		task    *queue.Task
		handler HandlerFunc
		change  func(*fakeTasks)
		err     error
	}{
		{"success", task("x", model.TaskIngest), func(context.Context, Run) error { return nil }, nil, nil},
		{"failure", task("x", model.TaskIngest), func(context.Context, Run) error { return boom }, nil, nil},
		{"permanent", task("x", model.TaskIngest), func(context.Context, Run) error { return Permanent(boom) }, nil, nil},
		{"panic", task("x", model.TaskIngest), func(context.Context, Run) error { panic("hostile") }, nil, nil},
		{"no handler", task("x", model.TaskIngest), nil, nil, nil},
		{"lease lost", task("x", model.TaskIngest), func(ctx context.Context, _ Run) error { <-ctx.Done(); return ctx.Err() },
			func(q *fakeTasks) { q.renewOK = false }, nil},
		{"not the leader", task("x", model.TaskIngest), func(context.Context, Run) error { return leader.ErrNotLeader }, nil, leader.ErrNotLeader},
		{"above the maximum", &queue.Task{ID: "x", Action: model.TaskIngest, Executor: model.ExecutorAPI, Attempts: queue.TaskMaxAttempts},
			nil, nil, nil},
		{"another action", task("x", model.TaskPurge), func(context.Context, Run) error { return nil }, nil, nil},
		{"no task", nil, nil, nil, nil},
		{"the claim fails", nil, nil, func(q *fakeTasks) { q.fenceErr = boom }, boom},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := New(Config{Executor: model.ExecutorAPI, Holder: "pod/0123456789abcdef", RenewEvery: 5 * time.Millisecond,
				AtOnce: map[model.TaskAction]int{model.TaskIngest: 1}})
			if err != nil {
				t.Fatal(err)
			}
			q := newFake()
			if c.task != nil {
				q.pending = append(q.pending, c.task)
				if c.handler != nil {
					taken := 1
					if c.task.Action != model.TaskIngest {
						taken = 0
					}
					_ = r.Register(c.task.Action, HandlerFunc(func(ctx context.Context, run Run) error {
						if n := r.places[model.TaskIngest].Taken(); n != taken {
							t.Errorf("%d places taken while the task runs, want %d", n, taken)
						}
						return c.handler(ctx, run)
					}))
				}
			}
			if c.change != nil {
				c.change(q)
			}
			if _, err := r.RunOnce(context.Background(), q, nil); !errors.Is(err, c.err) {
				t.Fatalf("RunOnce = %v, want %v", err, c.err)
			}
			if n := r.places[model.TaskIngest].Taken(); n != 0 {
				t.Errorf("%d places taken after the run", n)
			}
		})
	}
}

func counter(t *testing.T, v *prometheus.CounterVec, labels ...string) float64 {
	t.Helper()
	var m dto.Metric
	if err := v.WithLabelValues(labels...).Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetCounter().GetValue()
}

// TestM3Actions: M3 (Spec 13.4.5) adds rollup-repair to the M2 actions; the
// controller passes them as Required (M3 plan Section 2.2).
func TestM3Actions(t *testing.T) {
	if len(M3Actions) != len(M2Actions)+1 || M3Actions[len(M3Actions)-1] != model.TaskRollupRepair ||
		slices.Contains(M2Actions, model.TaskRollupRepair) {
		t.Fatalf("M3Actions %v", M3Actions)
	}
	if _, err := New(Config{Executor: model.ExecutorController, Holder: "pod/0123456789abcdef", Required: M3Actions}); err != nil {
		t.Fatal(err)
	}
}

// finalHandler is a Handler with the optional FinalFailer hook.
type finalHandler struct {
	err   error
	calls int
	final []Run
}

func (h *finalHandler) Handle(context.Context, Run) error { h.calls++; return h.err }

func (h *finalHandler) FinalFailure(_ context.Context, r Run) error {
	h.final = append(h.final, r)
	return errors.New("hook error is logged only")
}

// TestRunnerFinalFailureHook: Spec 4.10.3 (final failure) and Spec 8.3
// jobs.purge ("The task writes a `failed` row only at its final failure").
// The runner calls FinalFailure once after its write moved the task to
// task_history with failed, on each path: the last failed attempt, a
// Permanent error, and the claim after the last attempt whose lease expired
// (the handler does not run then). A retried attempt and a success do not
// call it; an error of the hook does not change the result.
func TestRunnerFinalFailureHook(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	cases := map[string]struct {
		err          error
		attempts     int // attempts before the claim of the test
		wantResult   string
		wantFinal    int
		wantHandle   int
		wantAttempts int
	}{
		"success":                 {err: nil, wantResult: "success", wantHandle: 1},
		"first failure retries":   {err: boom, wantResult: "", wantHandle: 1},
		"last attempt fails":      {err: boom, attempts: queue.TaskMaxAttempts - 1, wantResult: "failed", wantFinal: 1, wantHandle: 1, wantAttempts: queue.TaskMaxAttempts},
		"permanent error":         {err: Permanent(boom), wantResult: "failed", wantFinal: 1, wantHandle: 1, wantAttempts: 1},
		"lease expired after max": {err: nil, attempts: queue.TaskMaxAttempts, wantResult: "failed", wantFinal: 1, wantAttempts: queue.TaskMaxAttempts + 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRunner(t, model.ExecutorAPI, nil)
			h := &finalHandler{err: c.err}
			if err := r.Register(model.TaskPurge, h); err != nil {
				t.Fatal(err)
			}
			tk := task("t", model.TaskPurge)
			tk.Attempts = c.attempts
			q := newFake(tk)
			// The fake counts Fail calls per id: the earlier failed attempts.
			if c.err != nil && c.attempts > 0 {
				q.failed["t"] = c.attempts
			}
			if ran, err := r.RunOnce(ctx, q, nil); !ran || err != nil {
				t.Fatalf("RunOnce = %v, %v", ran, err)
			}
			if q.completed["t"] != c.wantResult || h.calls != c.wantHandle || len(h.final) != c.wantFinal {
				t.Fatalf("result %q, %d handle calls, %d final calls; want %q, %d, %d",
					q.completed["t"], h.calls, len(h.final), c.wantResult, c.wantHandle, c.wantFinal)
			}
			if c.wantFinal == 1 && (h.final[0].Task == nil || h.final[0].Task.ID != "t" || h.final[0].Task.Attempts != c.wantAttempts) {
				t.Fatalf("FinalFailure run %+v", h.final[0].Task)
			}
		})
	}
}
