package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// TestStartCreatesSecretThenPod: the steps of Spec 5.1.5 after the claim in
// the create order of Spec 5.2.6: job token and preset token (Spec 5.5.8),
// the job_token row before the Secret (Spec 3.3.6), the Secret, the Pod, the
// owner patch, then the write starting.
func TestStartCreatesSecretThenPod(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	cl := h.claim("app", 1)
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start = %v, want ok", res)
	}
	var order []string
	for _, a := range h.kube.Actions() {
		if a.GetNamespace() == jobpod.Namespace && (a.GetVerb() == "create" || a.GetVerb() == "patch") {
			order = append(order, a.GetVerb()+" "+a.GetResource().Resource)
		}
	}
	if want := []string{"create secrets", "create pods", "patch secrets"}; !slices.Equal(order, want) {
		t.Fatalf("Kubernetes writes %v, want %v", order, want)
	}
	s := h.q.snapshot()
	if !slices.Equal(s.writes, []string{"token", "starting"}) {
		t.Fatalf("database writes %v, want token then starting", s.writes)
	}
	st := s.starting[0]
	if st.PodName != podName(cl.JobID) || st.SizeClass != model.SizeM || st.RenovateVersion != "45.3.2" ||
		!strings.HasPrefix(st.ImageDigest, "sha256:") || st.TokenExpiresAt.IsZero() || st.ValkeyUser != "" {
		t.Fatalf("starting write %+v", st)
	}
	// TTL of the job API token: maxPending + activeDeadlineSeconds + grace (Spec 3.3.6).
	if want := 300*time.Second + 1800*time.Second + 60*time.Second; s.tokens[0].TTL != want {
		t.Fatalf("job token TTL %s, want %s", s.tokens[0].TTL, want)
	}
	sec := h.secret(cl.JobID)
	pod := h.pod(cl.JobID)
	if len(sec.OwnerReferences) != 1 || sec.OwnerReferences[0].UID != pod.UID {
		t.Fatalf("Secret owner %v, want the Pod %s", sec.OwnerReferences, pod.UID)
	}
	var cfgJSON map[string]any
	if err := json.Unmarshal(sec.Data[jobconfig.KeyConfig], &cfgJSON); err != nil {
		t.Fatal(err)
	}
	if cfgJSON["token"] != "ghs_jobtoken0001" || cfgJSON["username"] != "coderpunch-plumbline[bot]" {
		t.Fatalf("config.json token %v, username %v", cfgJSON["token"], cfgJSON["username"])
	}
	if !strings.Contains(string(sec.Data[jobconfig.KeyConfig]), "ghs_preset0002") {
		t.Fatal("config.json has no preset host rule (Spec 5.5.8)")
	}
	if got := h.iss.presets; len(got) != 1 || !slices.Equal(got[0], []string{"coderpunch/renovate-config"}) {
		t.Fatalf("preset mint %v", got)
	}
	if pod.Annotations[jobpod.AnnotEpoch] != "1" || pod.Labels[jobpod.LabelJob] != cl.JobID.String() {
		t.Fatalf("Pod metadata %v %v", pod.Labels, pod.Annotations)
	}
	if v := h.counter("plumbline_token_operations_total", map[string]string{"op": "mint", "result": "ok"}); v != 2 {
		t.Fatalf("mint ok = %v, want 2", v)
	}
}

// TestJobRunsToSuccess (KT-01, Spec 5.1.3, Spec 5.1.5 steps 9 to 14): the
// watch moves the job to running with the node, then the Pod ends; the
// controller writes finishing, revokes both tokens, waits for the ingest,
// maps success, deletes the Pod and the Secret, writes the history row,
// runs the rule always and wakes the dispatcher. The finishing write gets
// limits.jobTokenGrace, here not the default (Spec 3.3.6, Spec 7.5, IT-09).
func TestJobRunsToSuccess(t *testing.T) {
	const grace = 47 * time.Second
	h := newHarness(t, func(o *Options) { o.Config.Limits.JobTokenGrace = grace })
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
	if got := h.q.snapshot().running[0]; got != testNode {
		t.Fatalf("MarkRunning node %q", got)
	}
	// The ingest runs while the controller waits (Spec 5.1.5 step 13).
	h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
	h.q.mu.Lock()
	h.q.ingest[cl.JobID] = true
	h.q.mu.Unlock()
	h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
	time.Sleep(100 * time.Millisecond)
	if len(h.q.snapshot().finals) != 0 {
		t.Fatal("finalized while the ingest task was pending")
	}
	h.q.mu.Lock()
	h.q.ingest[cl.JobID] = false
	h.q.mu.Unlock()
	fin, retry := h.waitEnd(cl.JobID)
	if retry != nil || fin.Outcome != model.OutcomeSuccess || fin.RepoStatus != model.RepoStatusActivated || len(fin.Flags) != 0 {
		t.Fatalf("final %+v, retry %+v", fin, retry)
	}
	if fin.ExitCode == nil || *fin.ExitCode != 0 || fin.K8sReason != "Completed" {
		t.Fatalf("exit %v, k8s reason %q", fin.ExitCode, fin.K8sReason)
	}
	s := h.q.snapshot()
	if len(s.finished) != 1 || *s.finished[0].exit != 0 {
		t.Fatalf("finishing writes %+v", s.finished)
	}
	if s.finished[0].grace != grace {
		t.Fatalf("finishing write with the token grace %v, want limits.jobTokenGrace %v", s.finished[0].grace, grace)
	}
	if got := h.iss.revokedTokens(); !slices.Equal(got, []string{"ghs_jobtoken0001", "ghs_preset0002"}) {
		t.Fatalf("revoked %v, want the job token and the preset token", got)
	}
	if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
		t.Fatal("the Pod or the Secret is still there")
	}
	h.eventually("wake", func() bool { h.wake.mu.Lock(); defer h.wake.mu.Unlock(); return h.wake.n == 1 })
	if len(h.after.repos) != 1 || h.after.repos[0] != cl.RepoID {
		t.Fatalf("AfterJobEnd %v", h.after.repos)
	}
	if v := h.counter("plumbline_jobs_total", map[string]string{"outcome": "success"}); v != 1 {
		t.Fatalf("plumbline_jobs_total{success} = %v", v)
	}
	if h.c.tracked(cl.JobID) != nil {
		t.Fatal("the job is still tracked")
	}
}

// TestShortJobGetsStartedAt is Spec 3.3.6 "Container started" (found by
// KT-01): a container that ends before the watch saw it Running still goes
// through MarkRunning, with the start time of the terminated state.
func TestShortJobGetsStartedAt(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
	started := metav1.NewTime(time.Now().Add(-3 * time.Second).Truncate(time.Second))
	h.setStatus(cl.JobID, func(p *corev1.Pod) {
		ended(corev1.PodSucceeded, 0, "Completed")(p)
		p.Status.ContainerStatuses[0].State.Terminated.StartedAt = started
	})
	fin, retry := h.waitEnd(cl.JobID)
	if retry != nil || fin == nil || fin.Outcome != model.OutcomeSuccess {
		t.Fatalf("final %+v, retry %+v", fin, retry)
	}
	s := h.q.snapshot()
	if len(s.running) != 1 || s.running[0] != testNode {
		t.Fatalf("MarkRunning calls %v, want one with node %q", s.running, testNode)
	}
	if !s.runAt[0].Equal(started.Time) {
		t.Fatalf("started_at %v, want the terminated start %v", s.runAt[0], started.Time)
	}
}

// TestStatusMap is KT-01 at unit level: each exit code and Pod status of
// Spec 5.9.3 through a simulated Pod status and the full watch path.
func TestStatusMap(t *testing.T) {
	line := func(status, result string) *queue.JobResultRow {
		return &queue.JobResultRow{Attempt: 1, CLIStatus: status, CLIResult: result, ReportPresent: true}
	}
	type tc struct {
		name    string
		status  func(*corev1.Pod)
		result  *queue.JobResultRow
		outcome model.Outcome
		repo    model.RepoStatus
		flags   []string
		retry   bool
		reason  string
	}
	cases := []tc{
		{name: "rule 13 exit 0 with the line", status: ended(corev1.PodSucceeded, 0, "Completed"),
			result: line("onboarded", "done"), outcome: model.OutcomeSuccess, repo: model.RepoStatusOnboarded, flags: []string{}},
		{name: "rule 13 exit 0 without job_result: ingest-timeout", status: ended(corev1.PodSucceeded, 0, "Completed"),
			outcome: model.OutcomeSuccess, flags: []string{"ingest-timeout"}},
		{name: "rule 13 OOMKilled exit 0: child-oom", status: ended(corev1.PodSucceeded, 0, "OOMKilled"),
			result: line("activated", "done"), outcome: model.OutcomeSuccess, repo: model.RepoStatusActivated, flags: []string{"child-oom"}},
		{name: "rule 14 exit 1 with the line", status: ended(corev1.PodFailed, 1, "Error"),
			result: line("activated", "done"), outcome: model.OutcomeSuccess, repo: model.RepoStatusActivated, flags: []string{"logged-errors"}},
		{name: "rule 11 exit 3 out-of-memory", status: ended(corev1.PodFailed, 3, "Error"),
			result: line("activated", "out-of-memory"), outcome: model.OutcomeKernelOutOfMemory, repo: model.RepoStatusKernelOutOfMemory, flags: []string{}},
		{name: "rule 12 exit 3 disk-space", status: ended(corev1.PodFailed, 3, "Error"),
			result: line("activated", "disk-space"), outcome: model.OutcomeResourceLimit, repo: model.RepoStatusResourceLimit, flags: []string{}},
		{name: "rule 15 exit 5", status: ended(corev1.PodFailed, 5, "Error"),
			result: line("activated", "platform-error"), outcome: model.OutcomeCLIError, repo: model.RepoStatusFailed, flags: []string{}},
		{name: "rule 16 exit 8", status: ended(corev1.PodFailed, 8, "Error"),
			result: line("", ""), outcome: model.OutcomeUnknownError, repo: model.RepoStatusUnknown, flags: []string{}},
		{name: "rule 16 exit 2 without the line", status: ended(corev1.PodFailed, 2, "Error"),
			result: &queue.JobResultRow{Attempt: 1}, outcome: model.OutcomeUnknownError, repo: model.RepoStatusUnknown, flags: []string{"no-report"}},
		{name: "rule 10 exit 80", status: ended(corev1.PodFailed, 80, "Error"),
			result: &queue.JobResultRow{Attempt: 1, ReportPresent: true}, outcome: model.OutcomeInfraFailure, flags: []string{}, retry: true},
		{name: "rule 9 exit 143", status: ended(corev1.PodFailed, 143, "Error"),
			result: line("", ""), outcome: model.OutcomeInfraFailure, flags: []string{}, retry: true},
		{name: "rule 8 OOMKilled exit 137", status: ended(corev1.PodFailed, 137, "OOMKilled"),
			result: line("", ""), outcome: model.OutcomeKernelOutOfMemory, repo: model.RepoStatusKernelOutOfMemory, flags: []string{}},
		{name: "rule 6 DeadlineExceeded", status: func(p *corev1.Pod) {
			ended(corev1.PodFailed, 137, "Error")(p)
			p.Status.Reason, p.Status.Message = "DeadlineExceeded", "Pod was active on the node longer than the specified deadline"
		}, result: line("", ""), outcome: model.OutcomeTimeout, repo: model.RepoStatusTimeout, flags: []string{}, reason: "DeadlineExceeded"},
		{name: "rule 7 Evicted for ephemeral storage", status: func(p *corev1.Pod) {
			ended(corev1.PodFailed, 137, "Error")(p)
			p.Status.Reason, p.Status.Message = "Evicted", "Pod ephemeral local storage usage exceeds the total limit of containers 12Gi."
		}, result: line("", ""), outcome: model.OutcomeResourceLimit, repo: model.RepoStatusResourceLimit, flags: []string{}, reason: "Evicted"},
		{name: "rule 4 init container prepare failed", status: func(p *corev1.Pod) {
			p.Status.Phase = corev1.PodFailed
			p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: jobpod.InitContainerName,
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}}}
		}, outcome: model.OutcomeInfraFailure, flags: []string{}, retry: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, nil)
			h.run()
			cl := h.claim("app", 1)
			h.start(cl)
			if c.result != nil {
				r := *c.result
				r.JobID = cl.JobID
				h.q.setResult(cl.JobID, &r)
			}
			if c.outcome != model.OutcomeInfraFailure || c.reason != "" || !strings.HasPrefix(c.name, "rule 4") {
				h.setStatus(cl.JobID, running)
				h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			}
			h.setStatus(cl.JobID, c.status)
			fin, retry := h.waitEnd(cl.JobID)
			if c.retry {
				if retry == nil {
					t.Fatalf("no retry; final %+v", fin)
				}
				fin = &retry.Final
				if retry.Delay != 0 {
					t.Fatalf("retry delay %s, want none for infra-failure (Spec 5.10.2)", retry.Delay)
				}
			} else if fin == nil {
				t.Fatalf("no final; retry %+v", retry)
			}
			if fin.Outcome != c.outcome || fin.RepoStatus != c.repo || !slices.Equal(fin.Flags, c.flags) {
				t.Fatalf("outcome %s, repo status %q, flags %v; want %s, %q, %v",
					fin.Outcome, fin.RepoStatus, fin.Flags, c.outcome, c.repo, c.flags)
			}
			if c.reason != "" && fin.K8sReason != c.reason {
				t.Fatalf("k8s reason %q, want %q", fin.K8sReason, c.reason)
			}
		})
	}
}

// TestSecondReadAfter137 (Spec 5.9.3, ADR-022): the first status shows
// Error with 137; the second read after 5 s shows OOMKilled, so the outcome
// is kernel-out-of-memory and not infra-failure.
func TestSecondReadAfter137(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
	oom := h.pod(cl.JobID)
	ended(corev1.PodFailed, 137, "OOMKilled")(oom)
	h.kube.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, oom.DeepCopy(), nil
	})
	h.setStatus(cl.JobID, ended(corev1.PodFailed, 137, "Error"))
	fin, _ := h.waitEnd(cl.JobID)
	if fin == nil || fin.Outcome != model.OutcomeKernelOutOfMemory {
		t.Fatalf("final %+v, want kernel-out-of-memory", fin)
	}
}

// TestRetryWaitsForDelete (Spec 5.10.2, ADR-026): before the retry, the
// controller revokes, deletes the Pod and the Secret and waits until both
// are gone; the second attempt gets no third claim.
func TestRetryWaitsForDelete(t *testing.T) {
	for _, attempt := range []int{1, 2} {
		h := newHarness(t, nil)
		h.run()
		cl := h.claim("app", attempt)
		h.start(cl)
		h.setStatus(cl.JobID, running)
		h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
		h.q.infra[cl.RepoID] = 1
		h.setStatus(cl.JobID, ended(corev1.PodFailed, 143, "Error"))
		fin, retry := h.waitEnd(cl.JobID)
		if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
			t.Fatal("retry before the old objects were gone")
		}
		if attempt == 1 {
			if retry == nil || retry.Attempt != 1 || retry.Priority != 30 || retry.RepoID != cl.RepoID {
				t.Fatalf("attempt 1: retry %+v, final %+v", retry, fin)
			}
			// Second infra-failure in a row: status unknown and the repeat counter (Spec 5.9.3, Spec 10.5).
			if retry.Final.RepoStatus != model.RepoStatusUnknown {
				t.Fatalf("repository status %q, want unknown", retry.Final.RepoStatus)
			}
			if v := h.counter("plumbline_repo_infra_failure_repeats_total", map[string]string{"pool": "default"}); v != 1 {
				t.Fatalf("infra repeats = %v", v)
			}
			if v := h.counter("plumbline_job_retries_total", map[string]string{"cause": "infra-failure"}); v != 1 {
				t.Fatalf("retries = %v", v)
			}
		} else if fin == nil || fin.Outcome != model.OutcomeInfraFailure {
			t.Fatalf("attempt 2: final %+v, retry %+v; want a history row", fin, retry)
		}
		h.stop()
	}
}

// TestHoldCleanup (Spec 5.10.2): a Secret that does not go away keeps the
// row in finishing; the controller deletes it again each HoldRepeat and
// retries only when it is gone.
func TestHoldCleanup(t *testing.T) {
	h := newHarness(t, nil)
	stuck := make(chan struct{})
	deletes := 0
	h.kube.PrependReactor("delete", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		select {
		case <-stuck:
			return false, nil, nil
		default:
			deletes++
			return true, nil, nil // the API answers but the object stays (a finalizer)
		}
	})
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, ended(corev1.PodFailed, 143, "Error"))
	time.Sleep(time.Second) // the ingest wait and DeleteWait (300 ms each), then the hold
	if s := h.q.snapshot(); len(s.retries) != 0 {
		t.Fatal("retry while the Secret is still there")
	}
	close(stuck)
	_, retry := h.waitEnd(cl.JobID)
	if retry == nil {
		t.Fatal("no retry after the hold")
	}
	if deletes < 3 {
		t.Fatalf("%d deletes of the Secret; the hold repeats it", deletes)
	}
}

// TestMaxPending (Spec 5.1.5 step 8, Spec 5.1.6, rule 4): a Pod that is not
// Running within maxPending is stopped as infra-failure; the tokens are
// revoked and the Pod is deleted.
func TestMaxPending(t *testing.T) {
	h := newHarness(t, nil)
	h.cfg.Limits.MaxPending = 200 * time.Millisecond
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodPending
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: jobpod.ContainerName,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}
	})
	_, retry := h.waitEnd(cl.JobID)
	if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure || retry.Final.ExitCode != nil {
		t.Fatalf("retry %+v, want infra-failure without an exit code", retry)
	}
	if h.pod(cl.JobID) != nil {
		t.Fatal("the Pod is still there")
	}
	if got := h.iss.revokedTokens(); len(got) != 2 {
		t.Fatalf("revoked %v", got)
	}
	if s := h.q.snapshot(); len(s.finished) != 1 || s.finished[0].exit != nil || s.finished[0].reason != "ImagePullBackOff" {
		t.Fatalf("finishing %+v", s.finished)
	}
}

// TestCancel (Spec 5.10.1, rules 1 and 2): a cancel request of a user or a
// system stop reaches the controller by the poll; it revokes, deletes the
// Pod with its grace and writes cancelled without a retry.
func TestCancel(t *testing.T) {
	for _, req := range []model.CancelRequestReason{model.CancelRequestUser, model.CancelRequestRemoved} {
		h := newHarness(t, nil)
		h.run()
		cl := h.claim("app", 1)
		h.start(cl)
		h.setStatus(cl.JobID, running)
		h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
		h.q.setCancel(cl.JobID, req)
		fin, retry := h.waitEnd(cl.JobID)
		if retry != nil || fin.Outcome != model.OutcomeCancelled || fin.Termination != model.TerminationPurged ||
			fin.ErrName != "cancelled" || fin.RepoStatus != "" {
			t.Fatalf("%s: final %+v, retry %+v", req, fin, retry)
		}
		if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
			t.Fatal("objects remain after the cancel")
		}
		if got := h.iss.revokedTokens(); len(got) != 2 {
			t.Fatalf("revoked %v", got)
		}
		var grace *int64
		for _, a := range h.kube.Actions() {
			if d, ok := a.(k8stesting.DeleteAction); ok && a.GetResource().Resource == "pods" {
				grace = d.GetDeleteOptions().GracePeriodSeconds
				break
			}
		}
		if grace != nil {
			t.Fatalf("the first Pod delete has grace %d; want the 30 s of the Pod spec", *grace)
		}
		h.stop()
	}
}

// TestCancelClaimed (Spec 5.10.1): a cancel request for a claimed row stops
// the start steps: no mint, no objects, outcome cancelled.
func TestCancelClaimed(t *testing.T) {
	h := newHarness(t, nil)
	cl := h.claim("app", 1)
	h.q.setCancel(cl.JobID, model.CancelRequestUser)
	// Spec 10.4.5: no create was refused, so no create-failed count.
	if res := h.start(cl); res != dispatch.StartEnded {
		t.Fatalf("Start = %v", res)
	}
	fin, _ := h.waitEnd(cl.JobID)
	if fin.Outcome != model.OutcomeCancelled || h.iss.n != 0 || h.pod(cl.JobID) != nil {
		t.Fatalf("final %+v, mints %d", fin, h.iss.n)
	}
}

// TestNodeLost (Spec 5.10.4, rule 5): a node whose Ready is not True for
// nodeLostAfter loses its job: revoke, delete with gracePeriodSeconds 0,
// infra-failure and the retry.
func TestNodeLost(t *testing.T) {
	h := newHarness(t, nil)
	_, err := h.kube.CoreV1().Nodes().Create(context.Background(), &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: testNode, Labels: map[string]string{dispatch.KataLabel: "true"}},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
			Type: corev1.NodeReady, Status: corev1.ConditionUnknown, LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Minute)),
		}}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	_, retry := h.waitEnd(cl.JobID)
	if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure || retry.Final.K8sReason != "NodeLost" {
		t.Fatalf("retry %+v", retry)
	}
	var zero bool
	for _, a := range h.kube.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok && a.GetResource().Resource == "pods" {
			g := d.GetDeleteOptions().GracePeriodSeconds
			zero = g != nil && *g == 0
			break
		}
	}
	if !zero {
		t.Fatal("the Pod delete on a lost node needs gracePeriodSeconds 0")
	}
}

// TestDeletedByOther (rule 5): another client deletes the Pod while the
// container runs: infra-failure.
func TestDeletedByOther(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
	if err := h.kube.CoreV1().Pods(jobpod.Namespace).Delete(context.Background(), podName(cl.JobID), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	_, retry := h.waitEnd(cl.JobID)
	if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure {
		t.Fatalf("retry %+v", retry)
	}
}

// TestGoneBackstop (rule 5, the backstop of step): the Pod of a running job
// is gone, the job state says that this controller deleted it, and no end of
// the job was claimed. The job ends with infra-failure at once; it does not
// keep its slot until the deadline backstop.
func TestGoneBackstop(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
	js := h.c.tracked(cl.JobID)
	if js == nil {
		t.Fatal("the job is not tracked")
	}
	js.mu.Lock()
	js.ourDelete = true
	js.mu.Unlock()
	if err := h.kube.CoreV1().Pods(jobpod.Namespace).Delete(context.Background(), podName(cl.JobID), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	_, retry := h.waitEnd(cl.JobID)
	if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure {
		t.Fatalf("retry %+v", retry)
	}
}

// TestNodeLostInHold (Spec 5.10.2, Spec 5.10.4): a Pod that stays after
// the delete holds the retry. When its node is then lost, the controller
// deletes the Pod with gracePeriodSeconds 0 and its Secret; the Pod counts
// as gone and the retry runs.
func TestNodeLostInHold(t *testing.T) {
	h := newHarness(t, nil)
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: testNode, Labels: map[string]string{dispatch.KataLabel: "true"}},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{
			Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Hour)),
		}}},
	}
	if _, err := h.kube.CoreV1().Nodes().Create(context.Background(), node, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	// The kubelet of the node cannot confirm a delete with the grace of the
	// Pod spec: the Pod stays (Terminating). Only a force delete removes it.
	var mu sync.Mutex
	graceDeletes := 0
	h.kube.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		g := a.(k8stesting.DeleteAction).GetDeleteOptions().GracePeriodSeconds
		if g != nil && *g == 0 {
			return false, nil, nil
		}
		mu.Lock()
		graceDeletes++
		mu.Unlock()
		return true, nil, nil
	})
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, ended(corev1.PodFailed, 143, "Error"))
	h.eventually("the hold", func() bool { mu.Lock(); defer mu.Unlock(); return graceDeletes >= 2 })
	if s := h.q.snapshot(); len(s.retries)+len(s.finals) != 0 {
		t.Fatal("retry while the Pod is still there")
	}
	node.Status.Conditions[0].Status = corev1.ConditionUnknown
	node.Status.Conditions[0].LastTransitionTime = metav1.NewTime(time.Now().Add(-time.Minute))
	if _, err := h.kube.CoreV1().Nodes().UpdateStatus(context.Background(), node, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, retry := h.waitEnd(cl.JobID)
	if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure {
		t.Fatalf("retry %+v", retry)
	}
	if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
		t.Fatal("the force delete left an object")
	}
}

// revokeSeen is what the objects of a job looked like at one revoke.
type revokeSeen struct {
	secret, pod bool
	actions     int // len(h.kube.Actions()) before the revoke
}

// watchRevokes records, at each revoke, whether the Secret and the Pod of
// the job still exist.
func (h *harness) watchRevokes(id func() uuid.UUID) func() []revokeSeen {
	var mu sync.Mutex
	var seen []revokeSeen
	h.iss.onRevoke = func(string) {
		n := len(h.kube.Actions())
		r := revokeSeen{actions: n, secret: h.secret(id()) != nil, pod: h.pod(id()) != nil}
		mu.Lock()
		seen = append(seen, r)
		mu.Unlock()
	}
	return func() []revokeSeen {
		mu.Lock()
		defer mu.Unlock()
		return append([]revokeSeen(nil), seen...)
	}
}

// TestRevokeBeforeDelete (Spec 5.2, Spec 5.1.5 steps 12 and 14): the
// controller revokes the tokens while the Secret (and the Pod, where one
// exists) is still there, because a new leader reads config.json to revoke
// after a restart. Each delete of the Pod or the Secret comes after the last
// revoke.
func TestRevokeBeforeDelete(t *testing.T) {
	cases := []struct {
		name string
		pod  bool // the Pod exists at the revoke
		run  bool
		opts func(*Options)
		do   func(h *harness) uuid.UUID
	}{
		{name: "normal end (conclude)", pod: true, run: true, do: func(h *harness) uuid.UUID {
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
			h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
			return cl.JobID
		}},
		{name: "cancel of a running job (stopJob)", pod: true, run: true, do: func(h *harness) uuid.UUID {
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.q.setCancel(cl.JobID, model.CancelRequestUser)
			return cl.JobID
		}},
		{name: "adopted claimed row with a Pod", pod: true, do: func(h *harness) uuid.UUID {
			a := h.addRow("claimed", model.JobClaimed, 1)
			h.create(adoptablePod(t, h, a), oldSecret(a.JobID.String(), nil))
			h.run()
			h.eventually("adopted", func() bool { return h.c.tracked(a.JobID) != nil })
			h.setStatus(a.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
			return a.JobID
		}},
		{name: "lease margin gone before the Pod create", opts: func(o *Options) {
			var n atomic.Int32
			o.LeaseValid = func(time.Duration) bool { return n.Add(1) <= 2 } // valid at the start and before the Secret
		}, do: func(h *harness) uuid.UUID {
			cl := h.claim("app", 1)
			_, _ = h.c.Start(context.Background(), h.f, cl, "default")
			return cl.JobID
		}},
		{name: "Pod create refused", do: func(h *harness) uuid.UUID {
			refuse("pods", apierrors.NewForbidden(podsGR, "x", errors.New("denied")))(h)
			cl := h.claim("app", 1)
			h.start(cl)
			return cl.JobID
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, c.opts)
			var idMu sync.Mutex
			var id uuid.UUID
			// The first claim gets the next ID; the hook reads it.
			seen := h.watchRevokes(func() uuid.UUID { idMu.Lock(); defer idMu.Unlock(); return id })
			h.q.mu.Lock()
			h.q.onAdd = func(a queue.ActiveJob) { idMu.Lock(); id = a.JobID; idMu.Unlock() }
			h.q.mu.Unlock()
			if c.run {
				h.run()
			}
			got := c.do(h)
			// A release, a finalize and a retry each remove the active row.
			h.eventually("the end of the job", func() bool {
				h.q.mu.Lock()
				defer h.q.mu.Unlock()
				return h.q.rows[got] == nil
			})
			s := seen()
			if len(s) != 2 {
				t.Fatalf("%d revokes, want the job token and the preset token", len(s))
			}
			last := 0
			for _, r := range s {
				if !r.secret || (c.pod && !r.pod) {
					t.Fatalf("revoke after a delete: %+v", r)
				}
				last = max(last, r.actions)
			}
			for i, a := range h.kube.Actions() {
				if a.GetVerb() == "delete" && (a.GetResource().Resource == "pods" || a.GetResource().Resource == "secrets") && i < last {
					t.Fatalf("delete %s (action %d) before the last revoke (action %d)", a.GetResource().Resource, i, last)
				}
			}
		})
	}
}

// TestStartingWriteRetried (Spec 3.3.6 claimed -> starting -> running ->
// finishing, Spec 7.5): when the write starting fails with a database error
// that is no fence failure, the controller keeps the row as claimed and
// writes starting again in the watch, so running and finishing (which cuts
// job_token.expires_at to the grace) still reach the row. A commit whose
// answer was lost is seen by a read of the row.
func TestStartingWriteRetried(t *testing.T) {
	for _, commit := range []bool{false, true} {
		t.Run(map[bool]string{false: "write failed", true: "answer lost"}[commit], func(t *testing.T) {
			h := newHarness(t, nil)
			h.q.startingFaults = []startingFault{{err: errBoom, commit: commit}}
			h.run()
			cl := h.claim("app", 1)
			if res := h.start(cl); res != dispatch.StartOK {
				t.Fatalf("Start = %v", res)
			}
			h.eventually("starting", func() bool {
				h.q.mu.Lock()
				defer h.q.mu.Unlock()
				return h.q.rows[cl.JobID].State == model.JobStarting
			})
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
			h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
			fin, _ := h.waitEnd(cl.JobID)
			if fin == nil || fin.Outcome != model.OutcomeSuccess {
				t.Fatalf("final %+v", fin)
			}
			s := h.q.snapshot()
			if len(s.starting) != 1 || len(s.finished) != 1 {
				t.Fatalf("starting writes %d, finishing writes %d; want one each", len(s.starting), len(s.finished))
			}
		})
	}
}
