package lifecycle

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// TestAdoptionStaleSnapshot (Spec 5.10.6: the first matching row of the
// adoption table decides, by the current state of the row; "Only the jobs
// of this term are tracked", and a claimed row inside Start is left alone;
// Spec 5.10.5: only the objects of the current attempt are handled). The
// adoption reads the active rows once and acts on them later. A row that a
// Start or an end changed after that read is stale: the adoption leaves it
// to the next resync, so it neither deletes the objects of the next Start
// nor writes the row.
func TestAdoptionStaleSnapshot(t *testing.T) {
	t.Run("release and claim again with the same attempt", func(t *testing.T) {
		h := newHarness(t, nil)
		var unavailable atomic.Bool
		h.kube.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
			if unavailable.Load() {
				return true, nil, apierrors.NewServiceUnavailable("etcd")
			}
			return false, nil, nil
		})
		h.run()
		h.waitAdopted()
		cl := h.claim("app", 1)
		h.q.mu.Lock()
		row := *h.q.rows[cl.JobID]
		h.q.onList = func() {
			// Start #1 after the snapshot: the API server does not answer
			// the Secret create, so the claim is released (Spec 3.3.14).
			unavailable.Store(true)
			if res := h.start(cl); res != dispatch.StartReleasedAPI {
				t.Errorf("Start #1 = %v, want StartReleasedAPI", res)
			}
			unavailable.Store(false)
			// The same dispatcher pass claims the row again: same attempt.
			again := row
			h.q.mu.Lock()
			h.q.rows[cl.JobID] = &again
			h.q.mu.Unlock()
		}
		h.q.mu.Unlock()
		if err := h.c.Adopt(context.Background(), h.f.Epoch); err != nil {
			t.Fatal(err)
		}
		if res := h.start(cl); res != dispatch.StartOK {
			t.Fatalf("Start #2 = %v, want StartOK", res)
		}
		h.assertUntouched(cl.JobID, 0, model.JobStarting)
	})

	t.Run("retry and claim of the next attempt", func(t *testing.T) {
		h := newHarness(t, nil)
		var stuck atomic.Bool
		stuck.Store(true)
		h.kube.PrependReactor("delete", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
			if stuck.Load() {
				return true, nil, nil // the API answers but the object stays (a finalizer)
			}
			return false, nil, nil
		})
		h.run()
		h.waitAdopted()
		cl := h.claim("app", 1)
		h.start(cl)
		h.setStatus(cl.JobID, ended(corev1.PodFailed, 143, "Error"))
		h.eventually("the retry hold of attempt 1", func() bool {
			h.q.mu.Lock()
			defer h.q.mu.Unlock()
			return h.q.rows[cl.JobID].State == model.JobFinishing && h.pod(cl.JobID) == nil
		})
		h.q.mu.Lock()
		row := *h.q.rows[cl.JobID]
		h.q.onList = func() {
			// After the snapshot (finishing, attempt 1): the hold ends, the
			// retry commits, and the dispatcher claims attempt 2.
			stuck.Store(false)
			h.waitEnd(cl.JobID)
			h.eventually("the end of attempt 1", func() bool { return h.c.tracked(cl.JobID) == nil })
			next := row
			next.State, next.Attempt = model.JobClaimed, 2
			h.q.mu.Lock()
			h.q.rows[cl.JobID] = &next
			h.q.mu.Unlock()
		}
		h.q.mu.Unlock()
		if err := h.c.Adopt(context.Background(), h.f.Epoch); err != nil {
			t.Fatal(err)
		}
		cl2 := *cl
		cl2.Attempt = 2
		if res := h.start(&cl2); res != dispatch.StartOK {
			t.Fatalf("Start of attempt 2 = %v, want StartOK", res)
		}
		h.assertUntouched(cl.JobID, 1, model.JobStarting)
	})
}

// assertUntouched checks, for a while, that the job has only the given
// number of retries and no history row, that its Pod and Secret exist and
// that its row is in the state want.
func (h *harness) assertUntouched(id [16]byte, retries int, want model.JobState) {
	h.t.Helper()
	time.Sleep(300 * time.Millisecond) // the time of a conclude of the adoption
	s := h.q.snapshot()
	n, fins := 0, 0
	for _, r := range s.retries {
		if r.Final.JobID == id {
			n++
		}
	}
	for _, f := range s.finals {
		if f.JobID == id {
			fins++
		}
	}
	if n != retries || fins != 0 {
		h.t.Fatalf("retries %d, history rows %d; want %d and 0: the adoption acted on a stale row", n, fins, retries)
	}
	if h.pod(id) == nil || h.secret(id) == nil {
		h.t.Fatal("the adoption deleted the objects of the new Start")
	}
	h.q.mu.Lock()
	defer h.q.mu.Unlock()
	if r := h.q.rows[id]; r == nil || r.State != want {
		h.t.Fatalf("row %+v, want state %s", r, want)
	}
}

// TestConcludeOtherAttempt (Spec 5.10.5: only the objects of the current
// attempt are handled): an end whose state is of an older attempt than the
// row changes nothing: no delete of the objects and no write of the row.
func TestConcludeOtherAttempt(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	h.waitAdopted()
	a := h.addRow("app", model.JobClaimed, 2)
	h.create(oldSecret(a.JobID.String(), nil)) // the Secret of attempt 2
	js := newJobState(ClaimedJob{
		ID: a.JobID.String(), Epoch: h.f.Epoch, Tenant: a.TenantID, Pool: a.Pool, Repository: a.RepoFullName,
		Attempt: 1, RepoID: a.RepoID, OrgID: a.OrgID, Priority: a.Priority, Reason: a.Reason,
	}, a.JobID)
	js.state = model.JobFinishing
	_, err := h.c.conclude(context.Background(), h.f, js, ending{
		pod: jobpod.PodFacts{ReachedRunning: true, DeletedByOther: true},
	})
	if !errors.Is(err, queue.ErrStateChanged) {
		t.Fatalf("conclude = %v, want ErrStateChanged", err)
	}
	if h.secret(a.JobID) == nil {
		t.Fatal("the end of attempt 1 deleted the Secret of attempt 2")
	}
	if s := h.q.snapshot(); len(s.retries)+len(s.finals) != 0 {
		t.Fatalf("retries %d, history rows %d; want none", len(s.retries), len(s.finals))
	}
}

// TestTermEndDuringStart (Spec 5.10.5, Spec 5.10.6; sync.WaitGroup: an Add
// must not run concurrently with the Wait of the term end): the term ends
// while a Start of the dispatcher runs and another job of the term still
// ends. When the Pod create returns, the Start adds no
// supervisor to the ending term: it reports ErrNotLeader, the job stays for
// the adoption of the next term, and no goroutine of the term outlives Run.
func TestTermEndDuringStart(t *testing.T) {
	var blockRevoke atomic.Bool
	inRevoke, releaseRevoke := make(chan struct{}, 1), make(chan struct{})
	h := newHarness(t, nil)
	// The Start of B waits in its mint (a fake Kubernetes call cannot wait:
	// the fake clientset holds its lock in a reactor); its Pod create and
	// its track come after the term end.
	var blockMint atomic.Bool
	inMint, releaseMint := make(chan struct{}), make(chan struct{})
	h.iss.onMint = func() {
		if blockMint.CompareAndSwap(true, false) {
			close(inMint)
			<-releaseMint
		}
	}
	h.iss.onRevoke = func(v string) {
		if v == "ghs_jobtoken0001" && blockRevoke.Load() {
			inRevoke <- struct{}{}
			<-releaseRevoke
		}
	}
	h.run()
	h.waitAdopted()
	var once sync.Once
	release := func() { once.Do(func() { close(releaseRevoke); close(releaseMint) }) }
	t.Cleanup(release) // before the stop of the harness, also after a failure
	clA := h.claim("a", 1)
	clB := h.claim("b", 1)
	h.start(clA) // mints ghs_jobtoken0001 and ghs_preset0002
	type result struct {
		res dispatch.StartResult
		err error
	}
	startB := make(chan result, 1)
	blockMint.Store(true)
	go func() {
		res, err := h.c.Start(context.Background(), h.f, clB, "default")
		startB <- result{res, err}
	}()
	<-inMint
	// Job A ends; its conclude holds Run's Wait in the revoke.
	blockRevoke.Store(true)
	h.setStatus(clA.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
	<-inRevoke
	tm := h.c.currentTerm()
	h.cancel() // the term ends (a SIGTERM or a lost renewal)
	h.eventually("the term ends", func() bool { return tm.ctx.Err() != nil })
	time.Sleep(50 * time.Millisecond) // Run is in its Wait
	releaseMint <- struct{}{}
	r := <-startB
	if r.res != dispatch.StartEnded || !errors.Is(r.err, queue.ErrNotLeader) {
		t.Fatalf("Start of B = %v, %v; want StartEnded with ErrNotLeader", r.res, r.err)
	}
	if h.c.tracked(clB.JobID) != nil {
		t.Fatal("the Start added a job to the ending term")
	}
	release()
	h.stop()
	if h.c.tracked(clA.JobID) != nil || h.c.tracked(clB.JobID) != nil {
		t.Fatal("a job of the term stays tracked after Run")
	}
	if h.pod(clB.JobID) == nil || h.secret(clB.JobID) == nil {
		t.Fatal("the objects of B are gone; the next leader adopts them")
	}
}
