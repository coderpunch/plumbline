package controllerrole

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/platform"
)

// TestRunTermLifecycleBeforeStartup: Spec 3.4.6 ("At each lease take, the
// leader adopts the active rows"), Spec 10.1.1 rule 7 (after a take the new
// leader attaches to each job Pod, then it starts dispatch) and Spec 4.2.7
// (steps D and E, then step F). The lifecycle part (Pod watch, adoption,
// cancel scan, node watch) runs while the start-up App Sync runs; the other
// parts of step F start only after the start-up tasks.
func TestRunTermLifecycleBeforeStartup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var order []string
	note := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}
	lifecycleUp := make(chan struct{})
	partRan := make(chan struct{})
	life := termPart{"lifecycle", func(ctx context.Context) error {
		note("lifecycle")
		close(lifecycleUp)
		<-ctx.Done()
		return nil
	}}
	startup := func(ctx context.Context) error {
		// A long start-up App Sync: it ends only after the lifecycle runs.
		select {
		case <-lifecycleUp:
		case <-time.After(5 * time.Second):
			return errors.New("the lifecycle did not start during the start-up tasks")
		}
		note("startup-done")
		return nil
	}
	parts := []termPart{{"dispatcher", func(ctx context.Context) error {
		note("dispatcher")
		close(partRan)
		<-ctx.Done()
		return nil
	}}}
	done := make(chan error, 1)
	go func() { done <- runTerm(ctx, life, startup, parts) }()
	select {
	case <-partRan:
	case err := <-done:
		t.Fatalf("runTerm ended early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("step F did not start")
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("runTerm = %v, want nil after the end of the term", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(order, ",") != "lifecycle,startup-done,dispatcher" {
		t.Errorf("order %v, want lifecycle, then the end of the start-up tasks, then step F", order)
	}
}

// TestRunTermErrors: a failed part ends the term cleanly. A lifecycle error
// during the start-up tasks (for example leader.ErrNotLeader) cancels their
// context; a failed start-up stops the lifecycle part and runTerm waits for
// it; step F does not start in either case.
func TestRunTermErrors(t *testing.T) {
	never := func(t *testing.T) []termPart {
		return []termPart{{"scheduler", func(context.Context) error {
			t.Error("step F started after a failure of the start-up phase")
			return nil
		}}}
	}
	t.Run("lifecycle fails during start-up", func(t *testing.T) {
		startupCause := make(chan error, 1)
		life := termPart{"lifecycle", func(context.Context) error { return leader.ErrNotLeader }}
		startup := func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				startupCause <- ctx.Err()
				return ctx.Err()
			case <-time.After(5 * time.Second):
				startupCause <- nil
				return nil
			}
		}
		err := runTerm(context.Background(), life, startup, never(t))
		if !errors.Is(err, leader.ErrNotLeader) || !strings.Contains(err.Error(), "lifecycle") {
			t.Errorf("runTerm = %v, want the lifecycle error with leader.ErrNotLeader", err)
		}
		if c := <-startupCause; c == nil {
			t.Error("the context of the start-up tasks was not cancelled by the lifecycle error")
		}
	})
	t.Run("start-up fails", func(t *testing.T) {
		var lifecycleDone sync.WaitGroup
		lifecycleDone.Add(1)
		ended := false
		life := termPart{"lifecycle", func(ctx context.Context) error {
			defer lifecycleDone.Done()
			<-ctx.Done()
			time.Sleep(20 * time.Millisecond)
			ended = true
			return nil
		}}
		boom := errors.New("app sync failed")
		err := runTerm(context.Background(), life, func(context.Context) error { return boom }, never(t))
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "start-up tasks") {
			t.Errorf("runTerm = %v, want the start-up error", err)
		}
		if !ended {
			t.Error("runTerm returned before the lifecycle part ended")
		}
		lifecycleDone.Wait()
	})
	t.Run("a part of step F fails", func(t *testing.T) {
		boom := errors.New("dispatch failed")
		life := termPart{"lifecycle", func(ctx context.Context) error { <-ctx.Done(); return nil }}
		parts := []termPart{
			{"dispatcher", func(context.Context) error { return boom }},
			{"scheduler", func(ctx context.Context) error { <-ctx.Done(); return nil }},
		}
		err := runTerm(context.Background(), life, func(context.Context) error { return nil }, parts)
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "dispatcher") {
			t.Errorf("runTerm = %v, want the dispatcher error", err)
		}
	})
}

// flakyFencer is a leader.Fencer whose calls return the errors of errs in
// order; after them each call succeeds without a transaction.
type flakyFencer struct {
	mu    sync.Mutex
	errs  []error
	calls int
}

func (f *flakyFencer) WithFence(context.Context, leader.Fence, func(pgx.Tx) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.errs) == 0 {
		return nil
	}
	err := f.errs[0]
	f.errs = f.errs[1:]
	return err
}

func (f *flakyFencer) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// fastWait keeps the retry of step C short in the tests.
var fastWait = backoff{min: time.Millisecond, max: 4 * time.Millisecond}

// TestLeadTermStepCErrorKeepsStartup: Spec 3.4.6 and Spec 10.1.1 rule 8
// (the start-up tasks run at the first lease take after a process start)
// and Spec 4.2.7 (steps C, D, E, F in this order). A step C transaction
// that fails with an error other than a lost fence (the call timeout of
// the fence, a connection reset during a CNPG switchover, a failed commit)
// does not end the term: step C runs again in the same term, and the
// start-up tasks then run with the start-up flag of the take. Without the
// retry, the term ends, and no later take of the process is a first take.
func TestLeadTermStepCErrorKeepsStartup(t *testing.T) {
	c, _ := newBotController(t, &fakeDisc{}, platform.Bot{})
	fencer := &flakyFencer{errs: []error{
		errors.New("timeout: context deadline exceeded"),
		errors.New("unexpected EOF"),
	}}
	term := leader.Term{Take: leader.Take{Fence: leader.Fence{Lease: leader.LeaseController, Epoch: 7}}, Startup: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var order []string
	note := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}
	stepC := declaredStep(fencer, term.Fence, c.cfg, c.log)
	countedC := func(ctx context.Context) error {
		err := stepC(ctx)
		note(fmt.Sprintf("C%d", fencer.n()))
		return err
	}
	life := termPart{"lifecycle", func(ctx context.Context) error {
		note("lifecycle")
		<-ctx.Done()
		return nil
	}}
	var gotStartup []leader.Term
	startup := func(_ context.Context, tm leader.Term) error {
		mu.Lock()
		gotStartup = append(gotStartup, tm)
		mu.Unlock()
		note("startup")
		return nil
	}
	partRan := make(chan struct{})
	parts := []termPart{{"scheduler", func(ctx context.Context) error {
		note("scheduler")
		close(partRan)
		<-ctx.Done()
		return nil
	}}}
	done := make(chan error, 1)
	go func() { done <- leadTerm(ctx, term, c.log, fastWait, countedC, life, startup, parts) }()
	select {
	case <-partRan:
	case err := <-done:
		t.Fatalf("leadTerm ended the term after a step C error: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("step F did not start")
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("leadTerm = %v, want nil after the end of the term", err)
	}
	if n := fencer.n(); n != 3 {
		t.Errorf("step C ran %d times, want 3 (two failures, then a success)", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gotStartup) != 1 || !gotStartup[0].Startup || gotStartup[0].Fence != term.Fence {
		t.Errorf("start-up tasks got %+v, want one run with the term of the take (Startup true)", gotStartup)
	}
	// Step C comes first; the lifecycle part runs in its own goroutine from
	// the end of step C on; step F comes after the start-up tasks.
	pos := map[string]int{}
	for i, s := range order {
		pos[s] = i
	}
	got := strings.Join(order, ",")
	if !strings.HasPrefix(got, "C1,C2,C3,") || len(order) != 6 || pos["scheduler"] < pos["startup"] {
		t.Errorf("order %s, want C1,C2,C3, then the lifecycle part and the start-up tasks, step F after the start-up tasks", got)
	}
}

// TestLeadTermStepCEnds: Spec 10.1.1 rule 4 and Spec 3.4.2. A lost fence
// in step C ends the term (the elector releases the lease); the end of the
// term during the wait stops the retry. In both cases no later step runs.
func TestLeadTermStepCEnds(t *testing.T) {
	c, _ := newBotController(t, &fakeDisc{}, platform.Bot{})
	cases := []struct {
		name   string
		errs   []error
		wait   backoff
		cancel bool
		want   error
	}{
		{"lost fence", []error{fmt.Errorf("fence: %w", leader.ErrNotLeader)}, fastWait, false, leader.ErrNotLeader},
		{"plain error then lost fence", []error{errors.New("unexpected EOF"), leader.ErrNotLeader}, fastWait, false, leader.ErrNotLeader},
		{"term ends during the wait", []error{errors.New("unexpected EOF")}, backoff{min: time.Hour, max: time.Hour}, true, context.Canceled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fencer := &flakyFencer{errs: tc.errs}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stepC := declaredStep(fencer, leader.Fence{Epoch: 1}, c.cfg, c.log)
			if tc.cancel {
				// The term ends while retryDeclared waits after the error.
				time.AfterFunc(20*time.Millisecond, cancel)
			}
			never := termPart{"lifecycle", func(context.Context) error {
				t.Error("the lifecycle part started after step C ended the term")
				return nil
			}}
			startup := func(context.Context, leader.Term) error {
				t.Error("the start-up tasks ran after step C ended the term")
				return nil
			}
			err := leadTerm(ctx, leader.Term{Startup: true}, c.log, tc.wait, stepC, never, startup, nil)
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "declared objects") {
				t.Errorf("leadTerm = %v, want the step C error with %v", err, tc.want)
			}
		})
	}
}
