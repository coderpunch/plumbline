package lifecycle

import (
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/jobpod"
)

// podView is what the controller reads from one Pod status (Spec 5.9.1):
// the trusted Kubernetes input of the status map.
type podView struct {
	started bool   // the container renovate started (Running, or ended after a start)
	ended   bool   // the container ended, or the Pod phase is Succeeded or Failed
	exit    *int32 // terminated.exitCode of the container renovate
	term    string // terminated.reason
	reason  string // status.reason
	message string // status.message
	never   string // the rule-4 case of a Pod that never started, or ""
	waiting string // the waiting reason of a container, for example ImagePullBackOff
	node    string
}

func viewOf(p *corev1.Pod) podView {
	v := podView{reason: p.Status.Reason, message: p.Status.Message, node: p.Spec.NodeName}
	if p.Status.Phase == corev1.PodRunning {
		v.started = true
	}
	if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
		v.ended = true
	}
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name != jobpod.ContainerName {
			continue
		}
		if cs.State.Running != nil {
			v.started = true
		}
		if w := cs.State.Waiting; w != nil {
			v.waiting = w.Reason
		}
		if t := cs.State.Terminated; t != nil {
			code := t.ExitCode
			v.exit, v.term, v.ended = &code, t.Reason, true
			if !t.StartedAt.IsZero() {
				v.started = true
			}
		}
	}
	if !v.started {
		v.never = neverStarted(p)
	}
	return v
}

// Waiting reasons of an image that does not pull (kubelet images package).
var imagePullReasons = map[string]bool{
	"ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true,
	"ErrImageNeverPull": true, "RegistryUnavailable": true,
}

// neverStarted returns the case of rule 4 of Spec 5.9.3 that the status of a
// Pod that never started shows, or "" if the status names none (the caller
// then uses "maxpending" at the maxPending timer).
//
// Design choice: a failed Pod with no other cause is a sandbox failure:
// the init container prepare and the image pull have their own reasons, so
// what is left is the start of the VM or of its containers.
func neverStarted(p *corev1.Pod) string {
	for _, cs := range p.Status.InitContainerStatuses {
		if t := cs.State.Terminated; t != nil && t.ExitCode != 0 {
			return jobpod.NeverStartedInitFailed
		}
		if w := cs.State.Waiting; w != nil && imagePullReasons[w.Reason] {
			return jobpod.NeverStartedImagePull
		}
	}
	for _, cs := range p.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && imagePullReasons[w.Reason] {
			return jobpod.NeverStartedImagePull
		}
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
			return jobpod.NeverStartedUnschedulable
		}
	}
	if p.Status.Phase == corev1.PodFailed {
		return jobpod.NeverStartedSandbox
	}
	return ""
}

// facts maps the view to the PodFacts of the classifier. everRunning is the
// controller's own record that the container started (the watch saw it).
func (v podView) facts(everRunning bool) jobpod.PodFacts {
	f := jobpod.PodFacts{
		ReachedRunning: everRunning || v.started,
		Reason:         v.reason,
		Message:        v.message,
		ExitCode:       v.exit,
		TermReason:     v.term,
	}
	if !f.ReachedRunning {
		f.NeverStarted = v.never
		if f.NeverStarted == "" {
			f.NeverStarted = jobpod.NeverStartedSandbox
		}
	}
	return f
}

// k8sReason is the Kubernetes reason of the attempt (job.pod_reason,
// job_history.k8s_reason): status.reason, else terminated.reason, else the
// waiting reason of the container renovate.
func (v podView) k8sReason() string {
	switch {
	case v.reason != "":
		return v.reason
	case v.term != "":
		return v.term
	}
	return v.waiting
}

// needsSecondRead: containerd can report Error before OOMKilled for exit
// code 137; the controller reads the status again after 5 s (Spec 5.9.3,
// ADR-022).
func (v podView) needsSecondRead() bool {
	return v.exit != nil && *v.exit == 137 && v.term != jobpod.TermOOMKilled
}

// trustedMessage is JobSummary.err.message: only trusted Kubernetes text, at
// most 1024 characters (Spec 5.9.5).
func trustedMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	if r := []rune(msg); len(r) > 1024 {
		msg = string(r[:1024])
	}
	return msg
}
