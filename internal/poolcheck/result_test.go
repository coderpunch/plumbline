package poolcheck

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
)

func terminatedPod(phase corev1.PodPhase, reason string, exit int32, msg, termReason string) *corev1.Pod {
	return &corev1.Pod{Status: corev1.PodStatus{
		Phase:  phase,
		Reason: reason,
		ContainerStatuses: []corev1.ContainerStatus{{
			Name:  jobpod.ContainerName,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: exit, Message: msg, Reason: termReason}},
		}},
	}}
}

func intp(v int) *int { return &v }

// TestPodEnd checks each row of the result table of Spec 5.16.5.
func TestPodEnd(t *testing.T) {
	initFailed := &corev1.Pod{Status: corev1.PodStatus{
		Phase: corev1.PodFailed,
		InitContainerStatuses: []corev1.ContainerStatus{{Name: jobpod.InitContainerName,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2, Reason: "Error"}}}},
		ContainerStatuses: []corev1.ContainerStatus{{Name: jobpod.ContainerName,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}}},
	}}
	tests := []struct {
		name  string
		pod   *corev1.Pod
		ended bool
		want  ending
	}{
		{"running", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}, false, ending{}},
		{"pending", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending}}, false, ending{}},
		{"exit 0 passed", terminatedPod(corev1.PodSucceeded, "", 0, "all good", "Completed"), true,
			ending{state: model.PoolCheckPassed, exit: intp(0), message: "all good"}},
		{"exit 1 failed", terminatedPod(corev1.PodFailed, "", 1, "Config validation errors found", "Error"), true,
			ending{state: model.PoolCheckFailed, exit: intp(1), message: "Config validation errors found"}},
		{"exit 99 error with message", terminatedPod(corev1.PodFailed, "", 99, "unexpected", "Error"), true,
			ending{state: model.PoolCheckError, exit: intp(99), message: "unexpected"}},
		{"exit 80 error with message", terminatedPod(corev1.PodFailed, "", 80, "bad mode", "Error"), true,
			ending{state: model.PoolCheckError, exit: intp(80), message: "bad mode"}},
		{"exit 137 without message gives the container reason", terminatedPod(corev1.PodFailed, "", 137, "", "OOMKilled"), true,
			ending{state: model.PoolCheckError, exit: intp(137), message: "OOMKilled"}},
		{"exit 143 error", terminatedPod(corev1.PodFailed, "", 143, "", "Error"), true,
			ending{state: model.PoolCheckError, exit: intp(143), message: "Error"}},
		{"DeadlineExceeded gives the Kubernetes reason", terminatedPod(corev1.PodFailed, "DeadlineExceeded", 137, "partial", "Error"), true,
			ending{state: model.PoolCheckError, exit: intp(137), message: "DeadlineExceeded"}},
		{"eviction gives the Kubernetes reason", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "low on ephemeral storage"}}, true,
			ending{state: model.PoolCheckError, message: "Evicted: low on ephemeral storage"}},
		{"lost node (phase Unknown)", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodUnknown}}, true,
			ending{state: model.PoolCheckError, message: msgNodeLost}},
		{"init container failed", initFailed, true,
			ending{state: model.PoolCheckError, message: "init container prepare: Error (exit code 2)"}},
		{"succeeded without a status", &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}, true,
			ending{state: model.PoolCheckError, message: msgNoExitCode}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ended := podEnd(tt.pod)
			if ended != tt.ended {
				t.Fatalf("ended = %v, want %v", ended, tt.ended)
			}
			if !ended {
				return
			}
			if got.state != tt.want.state || got.message != tt.want.message || !sameExit(got.exit, tt.want.exit) {
				t.Errorf("podEnd = %+v (exit %v), want %+v (exit %v)", got, deref(got.exit), tt.want, deref(tt.want.exit))
			}
		})
	}
}

// TestOpenEnd checks the two rows of Spec 5.16.5 for a Pod that did not
// end: a deleted Pod and a Pod that is not Running within maxPending; and
// the limit of the controller for a Pod that never ends.
func TestOpenEnd(t *testing.T) {
	const maxPending, endAfter = 5 * time.Minute, 11 * time.Minute
	unschedulable := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available"}}}}
	pullBackOff := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
		Name: jobpod.ContainerName, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}}}
	evicting := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &metav1.Time{Time: time.Now()}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{
			Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: "DeletionByTaintManager"}}}}
	deleted := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &metav1.Time{Time: time.Now()}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	running := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	pending := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending}}
	tests := []struct {
		name        string
		pod         *corev1.Pod
		age         time.Duration
		seenRunning bool
		ended       bool
		message     string
	}{
		{"pending within maxPending", unschedulable, maxPending - time.Second, false, false, ""},
		{"unschedulable after maxPending", unschedulable, maxPending + time.Second, false, true, "Unschedulable: 0/3 nodes are available"},
		{"image pull after maxPending", pullBackOff, maxPending + time.Second, false, true, "ImagePullBackOff"},
		{"pending without a reason", pending, maxPending + time.Second, false, true, msgNotRunning},
		{"running after maxPending", running, maxPending + time.Second, true, false, ""},
		{"was running, pending again", pending, maxPending + time.Second, true, false, ""},
		{"deleted by the taint manager", evicting, time.Second, true, true, "DeletionByTaintManager"},
		{"deleted by another party", deleted, time.Second, true, true, msgPodDeleted},
		{"never ends", running, endAfter + time.Second, true, true, "the Pod did not end within 11m0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ended := openEnd(tt.pod, tt.age, maxPending, endAfter, tt.seenRunning)
			if ended != tt.ended {
				t.Fatalf("ended = %v, want %v", ended, tt.ended)
			}
			if ended && (got.state != model.PoolCheckError || got.message != tt.message || got.exit != nil) {
				t.Errorf("openEnd = %+v, want error with %q", got, tt.message)
			}
		})
	}
}

// TestClipMessage: pool_check.message holds at most 4096 bytes (Spec 3.2,
// Spec 5.16.3), valid UTF-8 without NUL, the end of the text.
func TestClipMessage(t *testing.T) {
	long := strings.Repeat("a", 5000) + "END"
	multi := strings.Repeat("é", 3000) // 6000 bytes
	tests := []struct {
		name, in, want string
	}{
		{"short", "ok", "ok"},
		{"exact", strings.Repeat("x", 4096), strings.Repeat("x", 4096)},
		{"keeps the end", long, long[len(long)-4096:]},
		{"NUL removed", "a\x00b", "ab"},
		{"invalid UTF-8 replaced", "a\xffb", "a�b"},
		{"cut at a character boundary", multi, strings.Repeat("é", 2048)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := clipMessage(tt.in)
			if got != tt.want {
				t.Errorf("clipMessage: len %d, want len %d", len(got), len(tt.want))
			}
			if len(got) > maxMessageBytes || !utf8.ValidString(got) {
				t.Errorf("clipMessage gives %d bytes, valid %v", len(got), utf8.ValidString(got))
			}
		})
	}
}

// TestRetryDelay: the retries of an error after 1, 5 and 15 minutes, none
// after the third retry (Spec 5.16.6).
func TestRetryDelay(t *testing.T) {
	r := &Runner{t: Timings{Retries: DefaultRetries()}}
	tests := []struct {
		attempts int
		want     time.Duration
		ok       bool
	}{
		{1, time.Minute, true},
		{2, 5 * time.Minute, true},
		{3, 15 * time.Minute, true},
		{4, 0, false},
		{5, 0, false},
	}
	for _, tt := range tests {
		got, ok := r.retryDelay(tt.attempts)
		if got != tt.want || ok != tt.ok {
			t.Errorf("retryDelay(%d) = %s, %v; want %s, %v", tt.attempts, got, ok, tt.want, tt.ok)
		}
	}
}

func sameExit(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func deref(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}
