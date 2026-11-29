package queue

import (
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

var silent = slog.New(slog.NewTextHandler(io.Discard, nil))

// blockingExecutor lets tests control job completion.
type blockingExecutor struct {
	mu      sync.Mutex
	started []Job
	release map[string]chan error
}

func newBlockingExecutor() *blockingExecutor {
	return &blockingExecutor{release: map[string]chan error{}}
}

func (b *blockingExecutor) execute(job Job, _ int) error {
	b.mu.Lock()
	b.started = append(b.started, job)
	ch := make(chan error)
	b.release[job.Key+"/"+job.Reason] = ch
	b.mu.Unlock()
	return <-ch
}

func (b *blockingExecutor) waitStarted(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		count := len(b.started)
		b.mu.Unlock()
		if count >= n {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d started jobs", n)
}

func (b *blockingExecutor) releaseJob(key string, err error) {
	b.mu.Lock()
	ch := b.release[key]
	delete(b.release, key)
	b.mu.Unlock()
	ch <- err
}

func waitIdle(t *testing.T, q *Queue) {
	t.Helper()
	select {
	case <-q.OnIdle():
	case <-time.After(2 * time.Second):
		t.Fatal("queue did not become idle")
	}
}

func TestCoalescesDuplicatePendingJobs(t *testing.T) {
	ex := newBlockingExecutor()
	q := New(1, ex.execute, silent)
	if r := q.Enqueue(Job{Key: "blocker", Reason: "r"}); r != "queued" {
		t.Fatalf("blocker: %s", r)
	}
	ex.waitStarted(t, 1)
	if r := q.Enqueue(Job{Key: "a", Reason: "r"}); r != "queued" {
		t.Fatalf("a: %s", r)
	}
	if r := q.Enqueue(Job{Key: "a", Reason: "r"}); r != "coalesced" {
		t.Fatalf("dup a: %s", r)
	}
	ex.releaseJob("blocker/r", nil)
	ex.waitStarted(t, 2)
	ex.releaseJob("a/r", nil)
	waitIdle(t, q)
	snap := q.Snapshot()
	if snap.Coalesced != 1 || snap.Completed != 2 {
		t.Errorf("stats: %+v", snap.Stats)
	}
}

func TestRerunScheduledWhileRunning(t *testing.T) {
	ex := newBlockingExecutor()
	q := New(2, ex.execute, silent)
	q.Enqueue(Job{Key: "a", Reason: "first"})
	ex.waitStarted(t, 1)
	if r := q.Enqueue(Job{Key: "a", Reason: "second"}); r != "rerun-scheduled" {
		t.Fatalf("expected rerun-scheduled, got %s", r)
	}
	ex.releaseJob("a/first", nil)
	ex.waitStarted(t, 2)
	ex.releaseJob("a/second", nil)
	waitIdle(t, q)
	if got := []string{ex.started[0].Reason, ex.started[1].Reason}; got[0] != "first" || got[1] != "second" {
		t.Errorf("run order: %v", got)
	}
}

func TestConcurrencyAndSlots(t *testing.T) {
	var mu sync.Mutex
	active, maxActive := 0, 0
	slots := map[int]bool{}
	q := New(2, func(_ Job, slot int) error {
		mu.Lock()
		active++
		slots[slot] = true
		if active > maxActive {
			maxActive = active
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		active--
		mu.Unlock()
		return nil
	}, silent)
	for _, k := range []string{"j0", "j1", "j2", "j3", "j4"} {
		q.Enqueue(Job{Key: k})
	}
	waitIdle(t, q)
	if maxActive != 2 {
		t.Errorf("maxActive = %d, want 2", maxActive)
	}
	if !slots[0] || !slots[1] || len(slots) != 2 {
		t.Errorf("slots = %v", slots)
	}
	if snap := q.Snapshot(); snap.Completed != 5 {
		t.Errorf("completed = %d", snap.Completed)
	}
}

func TestFailuresCountedAndProcessingContinues(t *testing.T) {
	q := New(1, func(job Job, _ int) error {
		if job.Key == "bad" {
			return errors.New("boom")
		}
		return nil
	}, silent)
	q.Enqueue(Job{Key: "bad"})
	q.Enqueue(Job{Key: "good"})
	waitIdle(t, q)
	snap := q.Snapshot()
	if snap.Failed != 1 || snap.Completed != 1 {
		t.Errorf("stats: %+v", snap.Stats)
	}
}

func TestStopDrains(t *testing.T) {
	ex := newBlockingExecutor()
	q := New(1, ex.execute, silent)
	q.Enqueue(Job{Key: "running", Reason: "r"})
	ex.waitStarted(t, 1)
	q.Enqueue(Job{Key: "pending-1", Reason: "r"})
	q.Stop()
	if r := q.Enqueue(Job{Key: "late", Reason: "r"}); r != "draining" {
		t.Errorf("late enqueue = %s, want draining", r)
	}
	ex.releaseJob("running/r", nil)
	waitIdle(t, q)
	ex.mu.Lock()
	defer ex.mu.Unlock()
	if len(ex.started) != 1 || ex.started[0].Key != "running" {
		t.Errorf("pending job must not start after Stop(): started=%v", ex.started)
	}
}

// Interactive jobs are dequeued before earlier-enqueued batch jobs; a batch
// job coalesced with an interactive duplicate is promoted.
func TestPriorityOrderingAndPromotion(t *testing.T) {
	release := make(chan struct{})
	started := make(chan string, 8)
	var order []string
	var mu sync.Mutex
	q := New(1, func(j Job, _ int) error {
		mu.Lock()
		order = append(order, j.Key)
		mu.Unlock()
		started <- j.Key
		<-release
		return nil
	}, silent)

	q.Enqueue(Job{Key: "first", Kind: "repo"}) // claims the only slot
	<-started
	q.Enqueue(Job{Key: "batch-1", Kind: "installation"})
	q.Enqueue(Job{Key: "batch-2", Kind: "installation"})
	q.Enqueue(Job{Key: "hot", Kind: "repo", Priority: PriorityInteractive})
	// batch-2 gets hit by an interactive duplicate: promoted behind "hot".
	if r := q.Enqueue(Job{Key: "batch-2", Kind: "installation", Priority: PriorityInteractive}); r != "coalesced" {
		t.Fatalf("promotion enqueue = %q, want coalesced", r)
	}

	for i := 0; i < 3; i++ {
		release <- struct{}{}
		<-started
	}
	release <- struct{}{}
	<-q.OnIdle()

	mu.Lock()
	defer mu.Unlock()
	want := []string{"first", "hot", "batch-2", "batch-1"}
	if len(order) != 4 || order[0] != want[0] || order[1] != want[1] || order[2] != want[2] || order[3] != want[3] {
		t.Fatalf("execution order = %v, want %v", order, want)
	}
}

// A rerun remembered while running keeps the highest priority seen.
func TestRerunKeepsHighestPriority(t *testing.T) {
	release := make(chan struct{})
	started := make(chan Job, 8)
	q := New(1, func(j Job, _ int) error {
		started <- j
		<-release
		return nil
	}, silent)

	q.Enqueue(Job{Key: "k", Kind: "repo", Priority: PriorityInteractive})
	<-started
	q.Enqueue(Job{Key: "k", Kind: "repo", Priority: PriorityInteractive}) // rerun, interactive
	q.Enqueue(Job{Key: "k", Kind: "repo"})                                // later batch event must not demote it
	release <- struct{}{}
	rerun := <-started
	if rerun.Priority != PriorityInteractive {
		t.Fatalf("rerun priority = %d, want interactive", rerun.Priority)
	}
	release <- struct{}{}
	<-q.OnIdle()
}
