package lifecycle

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/jobpod"
)

// TestNeverStarted maps the status of a Pod that never ran to the cases of
// rule 4 of Spec 5.9.3.
func TestNeverStarted(t *testing.T) {
	waiting := func(reason string) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: jobpod.ContainerName,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}}}
	}
	cases := []struct {
		name string
		st   corev1.PodStatus
		want string
	}{
		{"image pull", corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{waiting("ImagePullBackOff")}},
			jobpod.NeverStartedImagePull},
		{"unschedulable", corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable}}},
			jobpod.NeverStartedUnschedulable},
		{"init failed", corev1.PodStatus{Phase: corev1.PodFailed, InitContainerStatuses: []corev1.ContainerStatus{{
			Name: jobpod.InitContainerName, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 2}}}}},
			jobpod.NeverStartedInitFailed},
		{"failed without a cause: sandbox", corev1.PodStatus{Phase: corev1.PodFailed}, jobpod.NeverStartedSandbox},
		{"pending: none yet", corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{waiting("ContainerCreating")}}, ""},
	}
	for _, c := range cases {
		v := viewOf(&corev1.Pod{Status: c.st})
		if v.started || v.never != c.want {
			t.Errorf("%s: started %v, never %q; want %q", c.name, v.started, v.never, c.want)
		}
	}
	// A container that ended after its start counts as started (rule 4
	// does not apply).
	v := viewOf(&corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{
		Name: jobpod.ContainerName, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			ExitCode: 137, Reason: "Error", StartedAt: metav1.NewTime(time.Now())}}}}}})
	if !v.started || !v.ended || !v.needsSecondRead() || v.facts(false).NeverStarted != "" {
		t.Fatalf("ended container: %+v", v)
	}
}

func TestImageParts(t *testing.T) {
	for _, c := range []struct{ image, digest, version string }{
		{testImage, "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "45.3.2"},
		{"ghcr.io/coderpunch/plumbline-job:45.3.2-full@sha256:ab", "sha256:ab", "45.3.2"},
	} {
		if d, v := imageParts(c.image); d != c.digest || v != c.version {
			t.Errorf("%s: %q %q", c.image, d, v)
		}
	}
}

func TestSplitTimestamp(t *testing.T) {
	ts, body := splitTimestamp([]byte("2026-11-29T10:00:00.123456789Z {\"msg\":\"a b\"}"))
	if ts.Nanosecond() != 123456789 || string(body) != `{"msg":"a b"}` {
		t.Fatalf("%v %q", ts, body)
	}
	if _, body := splitTimestamp([]byte("no stamp")); string(body) != "no stamp" {
		t.Fatalf("%q", body)
	}
}
