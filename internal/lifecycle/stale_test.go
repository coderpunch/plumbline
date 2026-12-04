package lifecycle

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
)

// TestStalePodOfTheFirstAttempt (Spec 5.10.2: "The next attempt uses the
// same Pod name and the same Secret name"; Spec 5.10.5: only the objects of
// the current attempt are handled): the Pod watch lags, so its store still
// holds the ended Pod of attempt 1 when attempt 2 starts, and the delete
// event of that Pod comes after attempt 2 is tracked. Neither ends attempt
// 2; the Pod of attempt 2 then runs the job.
func TestStalePodOfTheFirstAttempt(t *testing.T) {
	h := newHarness(t, nil)
	// The test feeds the Pod watch itself: the store of the informer holds
	// only what the test sends.
	fw := watch.NewFakeWithChanSize(10, false)
	h.kube.PrependWatchReactor("pods", func(k8stesting.Action) (bool, watch.Interface, error) {
		return true, fw, nil
	})
	h.run()
	cl := h.claim("app", 2)
	old, err := jobpod.BuildJobPod(jobpod.JobPod{
		JobID: cl.JobID.String(), Tenant: "coderpunch", Pool: "default", Repository: "coderpunch/app",
		Attempt: 1, Epoch: h.f.Epoch, Egress: "public443", Class: "s", Size: h.cfg.Limits.Classes["s"], Image: testImage,
		TimeoutMinutes: 10, TerminationGrace: h.cfg.Limits.JobTerminationGrace,
	})
	if err != nil {
		t.Fatal(err)
	}
	old.UID = types.UID("uid-of-attempt-1")
	old.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	ended(corev1.PodFailed, 143, "Error")(old) // the drain of attempt 1: infra-failure
	fw.Add(old)
	tm := h.c.currentTerm()
	h.eventually("the store holds the Pod of attempt 1", func() bool {
		_, err := tm.pods.Pods(jobpod.Namespace).Get(old.Name)
		return err == nil
	})

	h.start(cl)
	quiet := func(what string) {
		t.Helper()
		deadline := time.Now().Add(300 * time.Millisecond)
		for time.Now().Before(deadline) {
			if s := h.q.snapshot(); len(s.finals)+len(s.retries) != 0 || h.pod(cl.JobID) == nil {
				t.Fatalf("%s ended attempt 2: finals %+v, retries %+v", what, s.finals, s.retries)
			}
			h.q.mu.Lock()
			marked := len(h.q.running)
			h.q.mu.Unlock()
			if marked != 0 {
				t.Fatalf("%s marked attempt 2 running", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	quiet("the Pod of attempt 1 in the store")
	fw.Delete(old)
	quiet("the delete event of the Pod of attempt 1")

	// The watch catches up: the Pod of attempt 2 runs.
	cur := h.pod(cl.JobID)
	running(cur)
	fw.Add(cur)
	h.eventually("attempt 2 runs", func() bool {
		h.q.mu.Lock()
		defer h.q.mu.Unlock()
		return h.q.rows[cl.JobID].State == model.JobRunning
	})
}

// TestPodOfAttempt (Spec 5.10.2, Spec 5.10.5): the match of a watched Pod
// to the tracked attempt.
func TestPodOfAttempt(t *testing.T) {
	pod := func(attempt string, uid types.UID) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: uid, Annotations: map[string]string{jobpod.AnnotAttempt: attempt}}}
	}
	cases := []struct {
		name    string
		attempt int
		uid     types.UID // the UID of the Pod that this controller created or adopted
		pod     *corev1.Pod
		want    bool
	}{
		{"same attempt, UID not known yet", 2, "", pod("2", "u2"), true},
		{"same attempt and UID", 2, "u2", pod("2", "u2"), true},
		{"other attempt", 2, "", pod("1", "u1"), false},
		{"other attempt, same UID", 2, "u2", pod("1", "u2"), false},
		{"same attempt, other UID (an old object of the job)", 1, "u2", pod("1", "u1"), false},
		{"no attempt annotation", 1, "", &corev1.Pod{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			js := newJobState(ClaimedJob{ID: "x", Attempt: tc.attempt}, [16]byte{})
			js.podUID = tc.uid
			if got := js.ofAttempt(tc.pod); got != tc.want {
				t.Fatalf("ofAttempt = %v, want %v", got, tc.want)
			}
		})
	}
}
