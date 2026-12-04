package lifecycle

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// lostNode adds the Kata node testNode with Ready not True for a minute,
// longer than nodeLostAfter (Spec 5.10.4).
func (h *harness) lostNode() {
	h.t.Helper()
	_, err := h.kube.CoreV1().Nodes().Create(context.Background(), &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: testNode, Labels: map[string]string{dispatch.KataLabel: "true"}},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
			Type: corev1.NodeReady, Status: corev1.ConditionUnknown, LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Minute)),
		}}},
	}, metav1.CreateOptions{})
	if err != nil {
		h.t.Fatal(err)
	}
}

func pending(p *corev1.Pod) {
	p.Status.Phase = corev1.PodPending
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: jobpod.ContainerName,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}
}

// TestStopFinishingWriteFails (Spec 5.10.1 steps 1 to 4, Spec 5.1.5 step 8,
// Spec 5.10.4 steps 1 to 3): a database error of the write finishing of a
// stop (no fence failure) does not stop the stop. The controller still
// deletes the Pod and the Secret and ends the job in the same term: the
// history row of a cancel, the retry of maxPending and of a node loss.
// Launcher.Cancel returns.
func TestStopFinishingWriteFails(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(h *harness)
		trigger func(h *harness, id queue.Claimed)
		want    model.Outcome
		retry   bool
	}{
		{"cancel", nil, func(h *harness, cl queue.Claimed) {
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.q.setCancel(cl.JobID, model.CancelRequestUser)
		}, model.OutcomeCancelled, false},
		{"maxPending", func(h *harness) { h.cfg.Limits.MaxPending = 200 * time.Millisecond }, func(h *harness, cl queue.Claimed) {
			h.setStatus(cl.JobID, pending)
		}, model.OutcomeInfraFailure, true},
		{"node lost", func(h *harness) { h.lostNode() }, func(h *harness, cl queue.Claimed) {
			h.setStatus(cl.JobID, running)
		}, model.OutcomeInfraFailure, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			if tc.setup != nil {
				tc.setup(h)
			}
			h.q.finishingErrs = []error{errBoom}
			h.run()
			cl := h.claim("app", 1)
			h.start(cl)
			tc.trigger(h, *cl)
			cancelled := make(chan error, 1)
			if tc.name == "cancel" {
				go func() {
					ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
					defer stop()
					cancelled <- h.c.Cancel(ctx, cl.JobID.String(), CancelByUser)
				}()
			}
			fin, retry := h.waitEnd(cl.JobID)
			switch {
			case tc.retry && (retry == nil || retry.Final.Outcome != tc.want):
				t.Fatalf("retry %+v, final %+v; want a retry with %s", retry, fin, tc.want)
			case !tc.retry && (fin == nil || fin.Outcome != tc.want):
				t.Fatalf("final %+v, retry %+v; want %s", fin, retry, tc.want)
			}
			if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
				t.Fatal("the stop left the Pod or the Secret")
			}
			if h.c.tracked(cl.JobID) != nil {
				t.Fatal("the job is still tracked after its end")
			}
			if s := h.q.snapshot(); len(s.finished) != 1 {
				t.Fatalf("finishing writes %d; want the second try to reach the row", len(s.finished))
			}
			if tc.name == "cancel" {
				if err := <-cancelled; err != nil {
					t.Fatalf("Launcher.Cancel: %v", err)
				}
			}
		})
	}
}

// TestStopStartingWriteFails (Spec 5.10.1, Spec 3.3.6, Spec 5.10.6): the
// write starting failed in the start, and it fails again in each write of
// the stop. The stop still deletes the Pod and the Secret and untracks the
// job, so the resync adopts the row and writes the history row cancelled.
func TestStopStartingWriteFails(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.Timings.Resync = 100 * time.Millisecond })
	for range 1000 {
		h.q.startingFaults = append(h.q.startingFaults, startingFault{err: errBoom})
	}
	h.run()
	cl := h.claim("app", 1)
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start = %v", res)
	}
	cancelled := make(chan error, 1)
	go func() {
		ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		cancelled <- h.c.Cancel(ctx, cl.JobID.String(), CancelByUser)
	}()
	h.q.setCancel(cl.JobID, model.CancelRequestUser)
	fin, retry := h.waitEnd(cl.JobID)
	if retry != nil || fin.Outcome != model.OutcomeCancelled {
		t.Fatalf("final %+v, retry %+v; want cancelled", fin, retry)
	}
	if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
		t.Fatal("the stop left the Pod or the Secret")
	}
	if err := <-cancelled; err != nil {
		t.Fatalf("Launcher.Cancel: %v", err)
	}
}

// TestNodeLostForceDeleteFails (Spec 5.10.2: "A Pod on a lost node counts
// as gone after the force delete of Section 5.10.4. The controller deletes
// its Secret in the same step." and "The retry transaction of Section 3.3
// runs only when both objects are gone"): when the force delete of the Pod
// or the delete of the Secret fails, the retry waits; the hold repeats the
// force delete until it succeeds.
func TestNodeLostForceDeleteFails(t *testing.T) {
	for _, res := range []string{"pods", "secrets"} {
		t.Run(res, func(t *testing.T) {
			h := newHarness(t, nil)
			h.lostNode()
			var failing atomic.Bool
			var tries atomic.Int32
			h.kube.PrependReactor("delete", res, func(a k8stesting.Action) (bool, runtime.Object, error) {
				if !failing.Load() {
					return false, nil, nil
				}
				tries.Add(1)
				return true, nil, apierrors.NewInternalError(context.DeadlineExceeded)
			})
			h.run()
			cl := h.claim("app", 1)
			h.start(cl)
			failing.Store(true)
			h.setStatus(cl.JobID, running)
			h.eventually("the repeated deletes", func() bool { return tries.Load() >= 3 })
			if s := h.q.snapshot(); len(s.retries)+len(s.finals) != 0 {
				t.Fatalf("the job ended while its %s object is still there", res)
			}
			if h.pod(cl.JobID) == nil && h.secret(cl.JobID) == nil {
				t.Fatal("both objects are gone although the deletes fail")
			}
			failing.Store(false)
			_, retry := h.waitEnd(cl.JobID)
			if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure || retry.Final.K8sReason != "NodeLost" {
				t.Fatalf("retry %+v", retry)
			}
			if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
				t.Fatal("the retry ran while an object of the job exists")
			}
		})
	}
}

// TestConflictHoldsRetry (Spec 5.10.2: "A claimed row can have a Pod in two
// cases: ... or a create got the answer 409 (Section 5.1.5). A retry of
// such a row uses the same delete and wait. The row stays claimed during
// the wait." and "The retry transaction of Section 3.3 runs only when both
// objects are gone"): an old Pod or an old Secret of the job whose delete
// does not complete keeps the row claimed and without the retry until the
// object is gone. The hold does not block the dispatcher, and the 409 is no
// create-failed and no release (Spec 5.1.5, Spec 10.4.5).
func TestConflictHoldsRetry(t *testing.T) {
	for _, res := range []string{"pods", "secrets"} {
		t.Run(res, func(t *testing.T) {
			h := newHarness(t, nil)
			// A stuck kubelet or a finalizer: the deletes are accepted and do nothing.
			var stuck atomic.Bool
			stuck.Store(true)
			var mu sync.Mutex
			deletes := 0
			h.kube.PrependReactor("delete", res, func(k8stesting.Action) (bool, runtime.Object, error) {
				if !stuck.Load() {
					return false, nil, nil
				}
				mu.Lock()
				deletes++
				mu.Unlock()
				return true, nil, nil
			})
			h.run()
			cl := h.claim("app", 1)
			meta := metav1.ObjectMeta{Name: podName(cl.JobID), Namespace: jobpod.Namespace,
				Labels: map[string]string{jobpod.LabelJob: cl.JobID.String()}}
			var err error
			if res == "pods" {
				_, err = h.kube.CoreV1().Pods(jobpod.Namespace).Create(context.Background(), &corev1.Pod{ObjectMeta: meta}, metav1.CreateOptions{})
			} else {
				_, err = h.kube.CoreV1().Secrets(jobpod.Namespace).Create(context.Background(), &corev1.Secret{ObjectMeta: meta}, metav1.CreateOptions{})
			}
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			if r := h.start(cl); r != dispatch.StartEnded {
				t.Fatalf("Start = %v, want StartEnded (no create-failed)", r)
			}
			if d := time.Since(began); d > 2*time.Second {
				t.Fatalf("Start took %v; the hold must not block the dispatcher", d)
			}
			h.eventually("the hold repeats the delete", func() bool { mu.Lock(); defer mu.Unlock(); return deletes >= 4 })
			if s := h.q.snapshot(); len(s.retries)+len(s.finals)+len(s.releases) != 0 {
				t.Fatalf("the job ended while the old object exists: %+v", s.retries)
			}
			h.q.mu.Lock()
			state := h.q.rows[cl.JobID].State
			h.q.mu.Unlock()
			if state != model.JobClaimed {
				t.Fatalf("row state %s during the wait; want claimed", state)
			}
			if got := h.iss.revokedTokens(); len(got) != 2 {
				t.Fatalf("revoked %v, want both tokens", got)
			}
			stuck.Store(false)
			_, retry := h.waitEnd(cl.JobID)
			if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure {
				t.Fatalf("retry %+v", retry)
			}
			if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
				t.Fatal("the retry ran while an old object exists")
			}
		})
	}
}

// TestStartAfterTermEnd (Spec 5.10.5, Spec 5.10.6, Spec 5.10.2): the term
// ends while a start is in its Pod create. The start leaves no tracked
// state behind, so the adoption of the next term takes the row with the
// values of that term; the stale state of the old term does not block it.
func TestStartAfterTermEnd(t *testing.T) {
	h := newHarness(t, nil)
	var endTerm func() // set below; the reactor runs in the Start of this goroutine
	h.kube.PrependReactor("create", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if endTerm != nil {
			endTerm()
			endTerm = nil
			h.eventually("the term ends", func() bool { return h.c.currentTerm() == nil })
		}
		return false, nil, nil
	})
	h.run()
	cl := h.claim("app", 1)
	endTerm = h.cancel
	res, err := h.c.Start(context.Background(), h.f, cl, "default")
	if res != dispatch.StartEnded || err == nil {
		t.Fatalf("Start = %v, %v; want StartEnded with the fence error", res, err)
	}
	if h.c.tracked(cl.JobID) != nil {
		t.Fatal("a state without a supervisor stays tracked after the term end")
	}
	h.stop()

	// The next term of this process.
	h.q.mu.Lock()
	h.q.epoch = 2
	h.q.mu.Unlock()
	h.f.Epoch = 2
	h.run()
	h.eventually("the adoption tracks the job", func() bool { return h.c.tracked(cl.JobID) != nil })
	if js := h.c.tracked(cl.JobID); js.job.Epoch != 2 {
		t.Fatalf("tracked state of epoch %d; want the adoption of epoch 2", js.job.Epoch)
	}
	h.eventually("starting", func() bool {
		h.q.mu.Lock()
		defer h.q.mu.Unlock()
		return h.q.rows[cl.JobID].State == model.JobStarting
	})
	h.setStatus(cl.JobID, ended(corev1.PodFailed, 1, "Error"))
	if fin, retry := h.waitEnd(cl.JobID); fin == nil && retry == nil {
		t.Fatal("the adopted job did not end")
	}
}
