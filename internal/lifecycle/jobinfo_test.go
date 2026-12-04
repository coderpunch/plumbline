package lifecycle

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// retryHook is the fake queue with a step that runs after each Retry has
// committed, while the conclude of the attempt still runs.
type retryHook struct {
	*fakeQueue
	after func()
}

func (q *retryHook) Retry(ctx context.Context, f queue.Fence, r queue.RetryRequest) (*uuid.UUID, error) {
	id, err := q.fakeQueue.Retry(ctx, f, r)
	if err == nil && q.after != nil {
		q.after()
	}
	return id, err
}

// TestJobInfoNewAttempt: plumbline_job_info has one series for each active
// job that has a Pod, and the series ends when the job ends (Spec 10.4.5).
// A retry keeps the job ID, the Pod name and the class (ADR-026), so both
// attempts have the same series. The dispatcher can claim and start
// attempt 2 while the conclude of attempt 1 still runs (after the retry
// commit, Spec 5.10.2). The untrack of attempt 1 must then not end the
// series of attempt 2: only the end of attempt 2 ends it.
func TestJobInfoNewAttempt(t *testing.T) {
	const name = "plumbline_job_info"
	var hook func()
	h := newHarness(t, func(o *Options) {
		o.Queue = &retryHook{fakeQueue: o.Queue.(*fakeQueue), after: func() {
			if hook != nil {
				hook()
			}
		}}
	})
	h.run()
	h.waitAdopted()
	cl := h.claim("app", 1)
	h.q.mu.Lock()
	row := *h.q.rows[cl.JobID]
	h.q.mu.Unlock()
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start of attempt 1 = %v", res)
	}
	labels := map[string]string{"job_id": cl.JobID.String(), "job_pod": podName(cl.JobID)}
	if n := len(h.series(name, labels)); n != 1 {
		t.Fatalf("%d series of %s for attempt 1, want 1", n, name)
	}
	first := h.c.tracked(cl.JobID)
	if first == nil {
		t.Fatal("attempt 1 is not tracked")
	}

	cl2 := *cl
	cl2.Attempt = 2
	started := make(chan dispatch.StartResult, 1)
	hook = func() {
		hook = nil
		// The dispatcher claims attempt 2 and starts it, before the
		// conclude of attempt 1 returns.
		next := row
		next.Attempt = 2
		h.q.mu.Lock()
		h.q.rows[cl.JobID] = &next
		h.q.mu.Unlock()
		res, err := h.c.Start(context.Background(), h.f, &cl2, "default")
		if err != nil {
			t.Errorf("Start of attempt 2: %v", err)
		}
		started <- res
	}
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
	h.setStatus(cl.JobID, ended(corev1.PodFailed, 143, "Error")) // infra-failure: a retry (Spec 5.10.2)
	select {
	case res := <-started:
		if res != dispatch.StartOK {
			t.Fatalf("Start of attempt 2 = %v, want StartOK", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no retry of attempt 1")
	}
	select {
	case <-first.done:
	case <-time.After(5 * time.Second):
		t.Fatal("attempt 1 was not untracked")
	}
	if js := h.c.tracked(cl.JobID); js == nil || js == first || js.job.Attempt != 2 {
		t.Fatalf("tracked state %+v, want attempt 2", js)
	}
	if n := len(h.series(name, labels)); n != 1 {
		t.Fatalf("%d series of %s after the end of attempt 1, want the series of attempt 2", n, name)
	}

	// The end of attempt 2 ends the series.
	h.setStatus(cl.JobID, running)
	h.setStatus(cl.JobID, ended(corev1.PodFailed, 143, "Error"))
	h.eventually("the history row of attempt 2", func() bool {
		for _, f := range h.q.snapshot().finals {
			if f.JobID == cl.JobID && f.Outcome == model.OutcomeInfraFailure {
				return true
			}
		}
		return false
	})
	h.eventually("the end of attempt 2", func() bool { return h.c.tracked(cl.JobID) == nil })
	if n := len(h.series(name, labels)); n != 0 {
		t.Fatalf("%d series of %s after the end of attempt 2, want 0", n, name)
	}
}
