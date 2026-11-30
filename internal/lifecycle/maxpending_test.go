package lifecycle

import (
	"bytes"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/model"
)

// TestMaxPendingDuringAnAPIOutage (Spec 10.1.2, Kubernetes API or etcd
// down: "Job Pods continue on their nodes"; Spec 5.1.5 step 8; Spec 5.5.3):
// the informer keeps the last Pod it saw (Pending) while the API server does
// not answer. The maxPending stop needs the API to confirm that the Pod is
// not started: a failed read stops nothing and revokes no token.
func TestMaxPendingDuringAnAPIOutage(t *testing.T) {
	h := newHarness(t, nil)
	h.cfg.Limits.MaxPending = 300 * time.Millisecond
	var down atomic.Bool
	var reads atomic.Int32
	h.kube.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !down.Load() {
			return false, nil, nil
		}
		reads.Add(1)
		return true, nil, apierrors.NewServiceUnavailable("etcdserver: request timed out")
	})
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, pending)
	down.Store(true) // the API server goes down; the watch keeps the Pending Pod
	h.eventually("a read of the Pod after maxPending", func() bool { return reads.Load() > 0 })
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := h.iss.revokedTokens(); len(got) != 0 {
			t.Fatalf("revoked %v during the API outage", got)
		}
		if s := h.q.snapshot(); len(s.finals)+len(s.retries)+len(s.finished) != 0 {
			t.Fatalf("the job ended during the API outage: finals %+v, retries %+v", s.finals, s.retries)
		}
		time.Sleep(10 * time.Millisecond)
	}
	down.Store(false)
	if h.pod(cl.JobID) == nil {
		t.Fatal("the Pod was deleted during the API outage")
	}
}

// TestMaxPendingStaleWatch (Spec 5.1.5 step 8: "If the Pod is not Running
// within maxPending, the controller stops the job"; Spec 3.3.6): the watch
// lags and still shows the Pod Pending after maxPending, but the API read
// shows the container started. The job is not stopped; it runs.
func TestMaxPendingStaleWatch(t *testing.T) {
	h := newHarness(t, nil)
	h.cfg.Limits.MaxPending = 100 * time.Millisecond
	fw := watch.NewFakeWithChanSize(10, false)
	h.kube.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
		return true, fw, nil
	})
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	p := h.pod(cl.JobID)
	pending(p)
	fw.Add(p.DeepCopy()) // the last state the watch delivers
	h.setStatus(cl.JobID, running)
	time.Sleep(300 * time.Millisecond)
	if s := h.q.snapshot(); len(s.running) != 1 {
		t.Fatalf("running %v; want the API read to mark the job running", s.running)
	}
	if got := h.iss.revokedTokens(); len(got) != 0 {
		t.Fatalf("revoked %v for a running job", got)
	}
	if s := h.q.snapshot(); len(s.finals)+len(s.retries) != 0 {
		t.Fatalf("the running job ended: finals %+v, retries %+v", s.finals, s.retries)
	}
}

// TestMaxPendingPodGone (Spec 5.1.5 step 8, Spec 5.9.3 rule 5): after
// maxPending the API read finds no Pod although the watch shows it Pending
// (its delete event is lost): another client deleted the Pod. The job ends
// with rule 5, not with the maxPending stop.
func TestMaxPendingPodGone(t *testing.T) {
	var buf syncBuffer
	h := newHarness(t, func(o *Options) { o.Log = slog.New(slog.NewJSONHandler(&buf, nil)) })
	h.cfg.Limits.MaxPending = 100 * time.Millisecond
	fw := watch.NewFakeWithChanSize(10, false)
	h.kube.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
		return true, fw, nil
	})
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	p := h.pod(cl.JobID)
	pending(p)
	fw.Add(p.DeepCopy())
	if err := h.kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), p.Namespace, p.Name); err != nil {
		t.Fatal(err)
	}
	fin, retry := h.waitEnd(cl.JobID)
	if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure {
		t.Fatalf("final %+v, retry %+v; want infra-failure with a retry", fin, retry)
	}
	if !bytes.Contains(bytes.Join(buf.lines(), nil), []byte("another client deleted the job Pod")) {
		t.Fatal("the job did not end with rule 5 (a delete by another client)")
	}
}
