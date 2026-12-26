package places

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestPlaces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New(2, 10*time.Second)
		if p.Len() != 2 || p.Wait() != 10*time.Second {
			t.Fatalf("%d places, wait %v", p.Len(), p.Wait())
		}
		ctx := t.Context()
		if !p.Take(ctx) || !p.Take(ctx) || p.Taken() != 2 {
			t.Fatalf("%d places are taken, want 2", p.Taken())
		}

		// No place becomes free: false after the wait, not before it.
		start := time.Now()
		if p.Take(ctx) {
			t.Fatal("a third place")
		}
		if d := time.Since(start); d != 10*time.Second {
			t.Errorf("waited %v, want 10s", d)
		}

		// A place becomes free during the wait.
		time.AfterFunc(3*time.Second, p.Leave)
		start = time.Now()
		if !p.Take(ctx) {
			t.Fatal("no place after Leave")
		}
		if d := time.Since(start); d != 3*time.Second {
			t.Errorf("waited %v, want 3s", d)
		}

		// The caller is gone.
		cctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		start = time.Now()
		if p.Take(cctx) {
			t.Fatal("a place for a caller that is gone")
		}
		if d := time.Since(start); d != time.Second {
			t.Errorf("waited %v, want 1s", d)
		}
		p.Leave()
		p.Leave()
		if p.Taken() != 0 {
			t.Errorf("%d places are still taken", p.Taken())
		}
	})
}

// Without a wait, Take answers at once.
func TestPlacesNoWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := New(1, 0)
		start := time.Now()
		if !p.Take(t.Context()) || p.Take(t.Context()) {
			t.Fatal("want one place")
		}
		if time.Since(start) != 0 {
			t.Error("Take waited")
		}
	})
}

// Never more than n units at the same time.
func TestPlacesConcurrent(t *testing.T) {
	p := New(3, time.Minute)
	var mu sync.Mutex
	var in, most int
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			if !p.Take(context.Background()) {
				t.Error("no place")
				return
			}
			defer p.Leave()
			mu.Lock()
			in++
			most = max(most, in)
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			in--
			mu.Unlock()
		})
	}
	wg.Wait()
	if most != 3 || p.Taken() != 0 {
		t.Errorf("%d units at the same time, want 3; %d places are still taken", most, p.Taken())
	}
}
