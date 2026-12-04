package poolcheck

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"

	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
)

// maxMessageBytes is the limit of pool_check.message (Spec 3.2, Spec 5.16.3).
const maxMessageBytes = 4096

// Texts of the controller in pool_check.message for the state error
// (Spec 5.16.5, Spec 5.16.6).
const (
	msgPodLost    = "pod lost" // a running row without a Pod at the adoption (Spec 5.16.6, fixed text)
	msgPodDeleted = "pod deleted"
	msgNoExitCode = "the container renovate ended without an exit code"
	msgNotRunning = "the Pod is not Running within maxPending"
	msgNodeLost   = "node lost"
)

// ending is the result of one attempt (Spec 5.16.5): the row values that
// the fenced write sets.
type ending struct {
	state   model.PoolCheckState
	exit    *int   // pool_check.exit_code, nil for NULL
	message string // pool_check.message, "" for NULL
}

// podEnd reads the end of a check Pod (Spec 5.16.5). ended is false while
// the Pod has not ended. The table of Spec 5.16.5:
//
//   - exit code 0 of the container renovate: passed, with the termination message;
//   - exit code 1: failed, with the termination message;
//   - each other exit code: error, with the termination message if present;
//   - DeadlineExceeded, an eviction, a lost node: error, with the Kubernetes reason.
//
// Design choices: a failed Pod with a Pod reason (DeadlineExceeded,
// Evicted, ...) gives that reason even if the container has an exit code,
// and the exit code is still stored; for an other exit code without a
// termination message, the message is the reason of the terminated
// container (for example OOMKilled); a Pod that failed before the container
// renovate ran (the init container prepare) gives the reason of the init
// container.
func podEnd(pod *corev1.Pod) (end ending, ended bool) {
	switch pod.Status.Phase {
	case corev1.PodSucceeded, corev1.PodFailed:
	case corev1.PodUnknown:
		return ending{state: model.PoolCheckError, message: kubeReason(orText(pod.Status.Reason, msgNodeLost), pod.Status.Message)}, true
	default:
		return ending{}, false
	}
	term := terminated(pod.Status.ContainerStatuses, jobpod.ContainerName)
	var exit *int
	if term != nil {
		e := int(term.ExitCode)
		exit = &e
	}
	if pod.Status.Phase == corev1.PodFailed && pod.Status.Reason != "" {
		return ending{state: model.PoolCheckError, exit: exit, message: kubeReason(pod.Status.Reason, pod.Status.Message)}, true
	}
	if term == nil {
		msg := msgNoExitCode
		if it := terminated(pod.Status.InitContainerStatuses, jobpod.InitContainerName); it != nil && it.ExitCode != 0 {
			msg = fmt.Sprintf("init container %s: %s (exit code %d)", jobpod.InitContainerName, orText(it.Reason, "Error"), it.ExitCode)
		}
		return ending{state: model.PoolCheckError, message: msg}, true
	}
	switch term.ExitCode {
	case 0:
		return ending{state: model.PoolCheckPassed, exit: exit, message: term.Message}, true
	case 1:
		return ending{state: model.PoolCheckFailed, exit: exit, message: term.Message}, true
	}
	return ending{state: model.PoolCheckError, exit: exit, message: orText(term.Message, term.Reason)}, true
}

// openEnd decides the end of an attempt whose Pod has not ended (Spec
// 5.16.5): a Pod that is not Running within maxPending, and a deleted Pod,
// give error with the Kubernetes reason. endAfter is the limit of the
// controller for a Pod that does not end at all.
//
// Design choice: Spec 5.16.5 gives no limit for a Pod that is Running and
// never ends (a lost node keeps the last status of the Pod). The controller
// gives error after endAfter: the deadline of 300 s, plus maxPending, plus
// a margin.
func openEnd(pod *corev1.Pod, age, maxPending, endAfter time.Duration, seenRunning bool) (ending, bool) {
	if pod.DeletionTimestamp != nil {
		return ending{state: model.PoolCheckError, message: deletedReason(pod)}, true
	}
	if !seenRunning && pod.Status.Phase != corev1.PodRunning && age > maxPending {
		return ending{state: model.PoolCheckError, message: pendingReason(pod)}, true
	}
	if age > endAfter {
		return ending{state: model.PoolCheckError, message: fmt.Sprintf("the Pod did not end within %s", endAfter)}, true
	}
	return ending{}, false
}

// terminated returns the terminated state of the container name, or nil.
func terminated(statuses []corev1.ContainerStatus, name string) *corev1.ContainerStateTerminated {
	for _, cs := range statuses {
		if cs.Name != name {
			continue
		}
		if cs.State.Terminated != nil {
			return cs.State.Terminated
		}
		return cs.LastTerminationState.Terminated
	}
	return nil
}

// pendingReason is the Kubernetes reason of a Pod that is not Running: the
// condition PodScheduled=False, else the first waiting reason of a
// container, else a fixed text.
func pendingReason(pod *corev1.Pod) string {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason != "" {
			return kubeReason(c.Reason, c.Message)
		}
	}
	all := append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...)
	for _, cs := range all {
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" {
			return kubeReason(w.Reason, w.Message)
		}
	}
	if pod.Status.Reason != "" {
		return kubeReason(pod.Status.Reason, pod.Status.Message)
	}
	return msgNotRunning
}

// deletedReason is the Kubernetes reason of a Pod that another party
// deletes: the condition DisruptionTarget (an eviction, the taint manager of
// a lost node, a preemption), else a fixed text.
func deletedReason(pod *corev1.Pod) string {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.DisruptionTarget && c.Status == corev1.ConditionTrue && c.Reason != "" {
			return kubeReason(c.Reason, c.Message)
		}
	}
	return msgPodDeleted
}

func kubeReason(reason, message string) string {
	if message == "" {
		return reason
	}
	return reason + ": " + message
}

func orText(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// clipMessage makes s fit pool_check.message (Spec 5.16.3): valid UTF-8
// without NUL (PostgreSQL text refuses both), and at most the last 4096
// bytes, cut at a character boundary. The controller never parses the text
// (Spec 5.16.5).
func clipMessage(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "�")
	if len(s) <= maxMessageBytes {
		return s
	}
	s = s[len(s)-maxMessageBytes:]
	for len(s) > 0 && !utf8.RuneStart(s[0]) {
		s = s[1:]
	}
	return s
}
