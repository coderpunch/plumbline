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

// TestStopWaitsForStartInFlight (Spec 3.4.2: "At a graceful stop, the leader
// stops new claims, waits for a claim in flight, and then releases the
// lease"; Spec 5.1.5, Spec 5.10.6): the term context ends while a start
// runs. The start keeps a live context for the grace, so its mint and its
// creates are not cut off (a cut start would leave a claimed row that the
// next adoption ends with infra-failure). Run returns only after the start
// returned, and the dispatcher claims nothing after the stop.
func TestStopWaitsForStartInFlight(t *testing.T) {
	h := newHarness(t, nil)
	h.q.add("t1", 1, "main")
	h.q.add("t1", 1, "main")
	ctx, cancel := context.WithCancel(context.Background())
	inStart := make(chan struct{})
	var liveAfterStop bool
	h.starter.onStart = func(sctx context.Context) {
		select {
		case <-inStart:
			return // a second start: the check below fails the test
		default:
		}
		close(inStart)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		liveAfterStop = sctx.Err() == nil
	}
	done := make(chan error, 1)
	go func() { done <- h.d.Run(ctx, testFence) }()
	<-inStart
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run = %v", err)
	}
	if !liveAfterStop {
		t.Fatal("the context of the start in flight ended with the term")
	}
	h.starter.mu.Lock()
	defer h.starter.mu.Unlock()
	if len(h.starter.calls) != 1 {
		t.Fatalf("%d starts, want 1: no claim after the stop", len(h.starter.calls))
	}
}

// TestStartGraceEnds (Spec 3.4.2): a start that still runs StartGrace after
// the end of the term context gets an ended context, so the stop of the
// leader does not wait without a limit for a call that does not answer.
func TestStartGraceEnds(t *testing.T) {
	h := newHarness(t, nil)
	h.d.startGrace = 30 * time.Millisecond
	h.q.add("t1", 1, "main")
	ctx, cancel := context.WithCancel(context.Background())
	inStart := make(chan struct{})
	var waited time.Duration
	h.starter.onStart = func(sctx context.Context) {
		close(inStart)
		<-ctx.Done()
		at := time.Now()
		<-sctx.Done()
		waited = time.Since(at)
	}
	done := make(chan error, 1)
	go func() { done <- h.d.Run(ctx, testFence) }()
	<-inStart
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the grace")
	}
	if waited < 20*time.Millisecond {
		t.Fatalf("the start context ended %v after the term, want the grace of 30ms", waited)
	}
}

// TestStartContextAfterStart: the context of a finished start ends, so its
// timer and its watch of the term context stop (no leak).
func TestStartContextAfterStart(t *testing.T) {
	term, cancel := context.WithCancel(context.Background())
	defer cancel()
	sctx, done := startContext(term, time.Hour)
	if sctx.Err() != nil {
		t.Fatal("the start context ended before the start")
	}
	done()
	if sctx.Err() == nil {
		t.Fatal("the start context lives after the start")
	}
}
