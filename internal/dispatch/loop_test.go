package dispatch

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/queue"
)

// waitFor polls cond until it holds or 5 s passed.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// runHarness starts Run in the background and stops it at the end of the test.
func runHarness(t *testing.T, h *harness) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.d.Run(ctx, testFence) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
}

// fakeListener records the wake function of the LISTEN connection.
type fakeListener struct {
	mu    sync.Mutex
	wake  func(channel, payload string)
	calls int
	fail  int // the first fail calls return an error at once
}

func (l *fakeListener) listen(ctx context.Context, wake func(channel, payload string)) error {
	l.mu.Lock()
	l.calls++
	if l.calls <= l.fail {
		l.mu.Unlock()
		return errors.New("connection reset")
	}
	l.wake = wake
	l.mu.Unlock()
	<-ctx.Done()
	return nil
}

func (l *fakeListener) notify(channel string) bool {
	l.mu.Lock()
	w := l.wake
	l.mu.Unlock()
	if w == nil {
		return false
	}
	w(channel, "enqueue")
	return true
}

// TestLoopWakesOnNotify: NOTIFY plumbline_jobs wakes the claim loop at once
// (Spec 4.9.1, I-06); a notification on another channel does not.
func TestLoopWakesOnNotify(t *testing.T) {
	h := newHarness(t, nil)
	l := &fakeListener{}
	h.d.listen = l.listen
	h.d.poll = time.Hour // no poll in this test
	runHarness(t, h)
	waitFor(t, "first pass", func() bool { return h.q.countCalls() == 1 })
	waitFor(t, "listen", func() bool { return l.notify("other") })
	time.Sleep(50 * time.Millisecond)
	if n := h.q.countCalls(); n != 1 {
		t.Fatalf("a notification of another channel ran a pass: %d", n)
	}
	h.q.add("t1", 1, "main")
	l.notify(queue.ChannelJobs)
	waitFor(t, "pass after the notify", func() bool { return h.q.activeCount() == 1 })
}

// TestLoopPolls: without a notification, the poll runs a pass (the 5 s
// fallback of ADR-004; shortened here).
func TestLoopPolls(t *testing.T) {
	h := newHarness(t, nil)
	h.d.poll = 20 * time.Millisecond
	if DefaultPoll != 5*time.Second {
		t.Fatalf("DefaultPoll = %s, want 5s (ADR-004)", DefaultPoll)
	}
	runHarness(t, h)
	waitFor(t, "first pass", func() bool { return h.q.countCalls() >= 1 })
	h.q.add("t1", 1, "main")
	waitFor(t, "claim by the poll", func() bool { return h.q.activeCount() == 1 })
	waitFor(t, "more polls", func() bool { return h.q.countCalls() >= 4 })
}

// TestLoopWake: Wake (a Pod event that frees a slot, the end of a hold)
// runs a pass (Spec 4.9.1); Wake never blocks.
func TestLoopWake(t *testing.T) {
	h := newHarness(t, nil)
	h.d.poll = time.Hour
	for range 5 {
		h.d.Wake()
	}
	runHarness(t, h)
	waitFor(t, "first passes", func() bool { return h.q.countCalls() >= 1 })
	time.Sleep(20 * time.Millisecond)
	n := h.q.countCalls()
	h.d.Wake()
	waitFor(t, "pass after Wake", func() bool { return h.q.countCalls() > n })
}

// TestListenRetry: after a LISTEN error the loop wakes (a notification can
// be lost) and LISTEN runs again.
func TestListenRetry(t *testing.T) {
	h := newHarness(t, nil)
	l := &fakeListener{fail: 1}
	h.d.listen = l.listen
	h.d.poll = time.Hour
	runHarness(t, h)
	waitFor(t, "LISTEN again", func() bool { return l.notify(queue.ChannelJobs) })
	if n := h.q.countCalls(); n < 2 {
		t.Errorf("passes = %d, want the first pass and the wake after the error", n)
	}
}

// TestProbeLoop: Run probes the closed gate kube-api and a good probe
// wakes the loop.
func TestProbeLoop(t *testing.T) {
	h := newHarness(t, nil)
	h.d.poll = time.Hour
	var mu sync.Mutex
	probes := 0
	h.d.probe = func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		probes++
		return nil
	}
	for range KubeAPIFailuresToClose {
		h.d.KubeAPI().Failed()
	}
	h.q.add("t1", 1, "main")
	h.clock.Advance(KubeAPIProbeEvery)
	runHarness(t, h)
	waitFor(t, "claim after the probe", func() bool { return h.q.activeCount() == 1 })
	mu.Lock()
	defer mu.Unlock()
	if probes != 1 {
		t.Errorf("probes = %d, want 1", probes)
	}
}
