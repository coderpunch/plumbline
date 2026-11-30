package controllerrole

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/leader"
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
