package scheduler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
)

// syncFailFires fails the first calls of SyncSchedulerState with the errors
// of errs, then works as fakeFires does.
type syncFailFires struct {
	*fakeFires
	mu    sync.Mutex
	errs  []error
	calls int
}

func (f *syncFailFires) SyncSchedulerState(ctx context.Context, fe leader.Fence, n model.SchedulerName, cron, tz string) (leader.SchedulerState, error) {
	f.mu.Lock()
	i := f.calls
	f.calls++
	f.mu.Unlock()
	if i < len(f.errs) && f.errs[i] != nil {
		return leader.SchedulerState{}, f.errs[i]
	}
	return f.fakeFires.SyncSchedulerState(ctx, fe, n, cron, tz)
}

// failFencer fails the WithFence calls of the start rule of always with the
// errors of errs (nil: the call succeeds with no rows); an index past errs
// repeats the last error when forever is set.
type failFencer struct {
	mu      sync.Mutex
	errs    []error
	forever bool
	calls   int
}

func (f *failFencer) WithFence(context.Context, leader.Fence, func(pgx.Tx) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.calls
	f.calls++
	switch {
	case i < len(f.errs):
		return f.errs[i]
	case f.forever && len(f.errs) > 0:
		return f.errs[len(f.errs)-1]
	}
	return nil
}

func (f *failFencer) n() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

func (f *fakeFires) recorded() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.requests) }

// TestRunRetriesPlainErrors: Spec 3.4.3: only a failed fence (No row, or a
// lock timeout: leader.ErrNotLeader) stops the leader work; Spec 4.9.6 and
// Spec 10.1.2: a PostgreSQL outage gives no claim and no enqueue, and the
// leader work continues. A plain error of the state sync (Spec 3.4.5) or of
// the start rule of always (Spec 4.4.2 case 2) does not end Run: Run retries
// it, and the cron checks fire while the start rule waits for its retry.
// ErrNotLeader still returns at once.
func TestRunRetriesPlainErrors(t *testing.T) {
	plain := errors.New("context deadline exceeded")
	notLeader := leader.ErrNotLeader
	cases := []struct {
		name     string
		syncErrs []error
		fence    *failFencer
		wantErr  error // non-nil: Run returns it without a cancel
		// minFence is the least count of WithFence calls of the start rule
		// before the cancel (the retry ran).
		minFence int
	}{
		{name: "state sync fails once", syncErrs: []error{plain}, fence: &failFencer{}, minFence: 1},
		{name: "start rule fails once", fence: &failFencer{errs: []error{plain}}, minFence: 2},
		{name: "start rule fails twice", fence: &failFencer{errs: []error{plain, plain}}, minFence: 3},
		{name: "start rule keeps failing, cron still fires", fence: &failFencer{errs: []error{plain}, forever: true}, minFence: 3},
		{name: "state sync not leader", syncErrs: []error{notLeader}, fence: &failFencer{}, wantErr: notLeader},
		{name: "start rule not leader", fence: &failFencer{errs: []error{notLeader}}, wantErr: notLeader},
		{name: "start rule plain then not leader", fence: &failFencer{errs: []error{plain, notLeader}}, wantErr: notLeader},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Schedulers.Hot = "always"
			cfg.Schedulers.Cold = "0 * * * *"
			ff := &syncFailFires{fakeFires: newFakeFires(), errs: tc.syncErrs}
			c := &clock{now: utc("2026-11-29 10:00").Add(2 * time.Second)}
			all, err := Entries(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var entries []Entry
			for _, e := range all {
				if e.Name == model.SchedulerHot || e.Name == model.SchedulerCold {
					entries = append(entries, e)
				}
			}
			s := newTestSchedulerOpts(t, Options{Config: cfg, Entries: entries, Fires: ff, Fencer: tc.fence, Queue: noQueue{},
				Log: quiet(), Now: c.Now, Jitter: func(time.Duration) time.Duration { return 0 }})
			s.checkEvery = 2 * time.Millisecond
			s.backoff = func(int) time.Duration { return time.Millisecond }

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.Run(ctx, fence) }()

			if tc.wantErr != nil {
				select {
				case err := <-done:
					if !errors.Is(err, tc.wantErr) {
						t.Fatalf("Run = %v, want %v", err, tc.wantErr)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("Run did not return ErrNotLeader")
				}
				return
			}
			deadline := time.Now().Add(5 * time.Second)
			for ff.recorded() < 1 || tc.fence.n() < tc.minFence {
				select {
				case err := <-done:
					t.Fatalf("Run returned %v on a plain error; it must retry (Spec 3.4.3)", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatalf("no first check or no retry: fires %d, start rule calls %d", ff.recorded(), tc.fence.n())
				}
				time.Sleep(time.Millisecond)
			}
			// The first check fired the COLD cron 10:00 one time.
			ff.fakeFires.mu.Lock()
			r := ff.fakeFires.requests[0]
			ff.fakeFires.mu.Unlock()
			if r.Name != model.SchedulerCold || !r.FireAt.Equal(utc("2026-11-29 10:00")) {
				t.Errorf("first fire %+v", r)
			}
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Run after cancel = %v, want nil", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not end after cancel")
			}
			if !tc.fence.forever {
				// The start rule stopped after its success: no call more.
				n := tc.fence.n()
				if n != tc.minFence {
					t.Errorf("start rule calls %d, want %d (one success, then no repeat)", n, tc.minFence)
				}
			}
		})
	}
}
