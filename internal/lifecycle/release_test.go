package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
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

var quotaErr = apierrors.NewForbidden(podsGR, "x", errors.New("exceeded quota: plumbline-jobs, requested: pods=1"))

// storeThenFail makes the creates of resource store the object, as etcd
// does, and then answer err: the answer of the API server was lost.
func storeThenFail(resource string, err error) func(*harness) {
	return func(h *harness) {
		h.kube.PrependReactor("create", resource, func(a k8stesting.Action) (bool, runtime.Object, error) {
			obj := a.(k8stesting.CreateAction).GetObject()
			if terr := h.kube.Tracker().Create(corev1.SchemeGroupVersion.WithResource(resource), obj, a.GetNamespace()); terr != nil {
				return true, nil, terr
			}
			return true, nil, err
		})
	}
}

// TestSecretCreateFailureDeletesSecret (Spec 5.1.5 failure table, "5 or 6:
// the ResourceQuota refuses the create" and "5 or 6: the API server is not
// available": revoke the token, delete the Secret, release the claim). A
// Secret create whose answer is a timeout or a cut connection can have
// stored the Secret; the release deletes it, so no Secret without an owner
// and without a Pod stays.
func TestSecretCreateFailureDeletesSecret(t *testing.T) {
	reset := &url.Error{Op: "Post", URL: "https://kube/api/v1/secrets", Err: syscall.ECONNRESET}
	cases := []struct {
		name    string
		setup   func(*harness)
		want    dispatch.StartResult
		release []bool
	}{
		{"timeout after the store", storeThenFail("secrets", apierrors.NewTimeoutError("slow", 1)),
			dispatch.StartReleasedAPI, []bool{false}},
		{"connection reset after the store", storeThenFail("secrets", reset), dispatch.StartReleasedAPI, []bool{false}},
		{"quota refusal (nothing stored)", refuse("secrets", quotaErr), dispatch.StartReleasedQuota, []bool{true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, nil)
			c.setup(h)
			cl := h.claim("app", 1)
			if res := h.start(cl); res != c.want {
				t.Fatalf("Start = %v, want %v", res, c.want)
			}
			if h.secret(cl.JobID) != nil {
				t.Fatal("the Secret of the failed create stays")
			}
			if s := h.q.snapshot(); !slices.Equal(s.releases, c.release) {
				t.Fatalf("releases %v, want %v", s.releases, c.release)
			}
			if got := h.iss.revokedTokens(); len(got) != 2 {
				t.Fatalf("revoked %v, want both tokens", got)
			}
			// Spec 5.2: the revoke comes before the delete of the Secret.
			var order []string
			for _, a := range h.kube.Actions() {
				if a.GetVerb() == "create" || a.GetVerb() == "delete" {
					order = append(order, a.GetVerb()+" "+a.GetResource().Resource)
				}
			}
			if want := []string{"create secrets", "delete secrets"}; !slices.Equal(order, want) {
				t.Fatalf("Kubernetes writes %v, want %v", order, want)
			}
		})
	}
}

// TestSecondConflictIsNoCreateFailed (Spec 5.1.5: "A second 409 gives
// infra-failure"; Spec 10.4.5: create-failed is "an admission denial or an
// object that is not valid"). A 409 on both tries, or an old object that is
// still there after the delete and the wait, ends the attempt with
// infra-failure (rule 4, with its retry) but Start reports StartEnded, so
// the dispatcher counts no create-failed and PlumblineJobPodCreateDenied
// does not fire.
func TestSecondConflictIsNoCreateFailed(t *testing.T) {
	conflict := func(resource string) func(*harness) {
		return func(h *harness) {
			gr := secretsGR
			if resource == "pods" {
				gr = podsGR
			}
			refuse(resource, apierrors.NewAlreadyExists(gr, "x"))(h)
		}
	}
	cases := []struct {
		name    string
		attempt int
		setup   func(*harness, uuid.UUID)
	}{
		{"409 twice for the Secret", 1, func(h *harness, _ uuid.UUID) { conflict("secrets")(h) }},
		{"409 twice for the Pod", 1, func(h *harness, _ uuid.UUID) { conflict("pods")(h) }},
		// An old object that stays after the wait holds the retry: see
		// TestConflictHoldsRetry (Spec 5.10.2).
		{"409 twice on the last attempt", 2, func(h *harness, _ uuid.UUID) { conflict("secrets")(h) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, nil)
			cl := h.claim("app", c.attempt)
			c.setup(h, cl.JobID)
			if res := h.start(cl); res != dispatch.StartEnded {
				t.Fatalf("Start = %v, want StartEnded (no create-failed)", res)
			}
			s := h.q.snapshot()
			if len(s.releases) != 0 {
				t.Fatalf("releases %v: a 409 is no release", s.releases)
			}
			outcome := func() model.Outcome {
				if c.attempt == 1 {
					if len(s.retries) != 1 || len(s.finals) != 0 {
						t.Fatalf("retries %+v, finals %+v; want one retry", s.retries, s.finals)
					}
					return s.retries[0].Final.Outcome
				}
				if len(s.retries) != 0 || len(s.finals) != 1 {
					t.Fatalf("retries %+v, finals %+v; want one final", s.retries, s.finals)
				}
				return s.finals[0].Outcome
			}()
			if outcome != model.OutcomeInfraFailure {
				t.Fatalf("outcome %q, want infra-failure", outcome)
			}
			if got := h.iss.revokedTokens(); len(got) != 2 {
				t.Fatalf("revoked %v, want both tokens", got)
			}
			wantJobs := 0.0
			if c.attempt == 2 {
				wantJobs = 1
			}
			if v := h.counter("plumbline_jobs_total", map[string]string{"outcome": "infra-failure"}); v != wantJobs {
				t.Fatalf("plumbline_jobs_total{outcome=infra-failure} = %v, want %v", v, wantJobs)
			}
		})
	}
}

// TestReleaseWithFollowUpCounts (Spec 4.9.6 and Spec 3.3.14: a release when
// the repository has a follow-up entry uses case B with the outcome
// infra-failure and is the only release that writes a history row;
// Spec 10.4.5 plumbline_jobs_total "Finished jobs" and
// plumbline_repo_infra_failure_repeats_total). Such a job is a finished job:
// it counts, and the rule "always after the job end" runs.
func TestReleaseWithFollowUpCounts(t *testing.T) {
	cases := []struct {
		name    string
		mod     func(*Options)
		setup   func(*harness)
		want    dispatch.StartResult
		wantErr error
		quota   bool
	}{
		{"quota refusal of the Pod", nil, refuse("pods", quotaErr), dispatch.StartReleasedQuota, nil, true},
		{"API server timeout for the Secret", nil, refuse("secrets", apierrors.NewTimeoutError("slow", 1)),
			dispatch.StartReleasedAPI, nil, false},
		{"lease end", func(o *Options) { o.LeaseValid = func(time.Duration) bool { return false } }, nil,
			dispatch.StartEnded, queue.ErrNotLeader, false},
	}
	for _, c := range cases {
		for _, before := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s, %d infra-failures before", c.name, before), func(t *testing.T) {
				h := newHarness(t, c.mod)
				if c.setup != nil {
					c.setup(h)
				}
				follow := uuid.New()
				h.q.followUp = &follow
				cl := h.claim("app", 1)
				h.q.infra[cl.RepoID] = before
				res, err := h.c.Start(context.Background(), h.f, cl, "default")
				if res != c.want || !errors.Is(err, c.wantErr) {
					t.Fatalf("Start = %v, %v; want %v, %v", res, err, c.want, c.wantErr)
				}
				s := h.q.snapshot()
				if !slices.Equal(s.releases, []bool{c.quota}) || len(s.finals) != 1 || *s.finals[0].RetriedInto != follow {
					t.Fatalf("releases %v, finals %+v; want one case-B release", s.releases, s.finals)
				}
				if v := h.counter("plumbline_jobs_total", map[string]string{
					"pool": "default", "reason": cl.Reason, "outcome": "infra-failure",
				}); v != 1 {
					t.Fatalf("plumbline_jobs_total{outcome=infra-failure} = %v, want 1", v)
				}
				// The second infra-failure in a row counts as a repeat.
				if v := h.counter("plumbline_repo_infra_failure_repeats_total", nil); v != float64(before) {
					t.Fatalf("plumbline_repo_infra_failure_repeats_total = %v, want %v", v, before)
				}
				h.after.mu.Lock()
				repos := slices.Clone(h.after.repos)
				h.after.mu.Unlock()
				if !slices.Equal(repos, []int64{cl.RepoID}) {
					t.Fatalf("AfterJobEnd for %v, want [%d]", repos, cl.RepoID)
				}
				h.wake.mu.Lock()
				woke := h.wake.n
				h.wake.mu.Unlock()
				if woke == 0 {
					t.Fatal("the dispatcher was not woken after the end of the job")
				}
			})
		}
	}
	t.Run("no follow-up entry", func(t *testing.T) {
		h := newHarness(t, nil)
		refuse("pods", quotaErr)(h)
		cl := h.claim("app", 1)
		h.start(cl)
		if v := h.counter("plumbline_jobs_total", nil); v != 0 {
			t.Fatalf("plumbline_jobs_total = %v: a release to pending is no finished job", v)
		}
		if len(h.after.repos) != 0 {
			t.Fatalf("AfterJobEnd for %v after a release to pending", h.after.repos)
		}
	})
}

// TestReleaseAndRetryWithCancelRequest (Spec 3.3.9, Spec 5.10.1: "Release
// (3.3.14) and Retry (3.3.8) do not put a row with a job_cancel row back to
// pending; the job ends with cancelled"). A cancel request that lands after
// the last read of the row makes the release or the retry change nothing
// (queue.ErrCancelRequested); the controller ends the job with cancelled
// (rule 1 for a user, rule 2 for a system stop), with no retry and no
// second claim, and with exactly one history row.
func TestReleaseAndRetryWithCancelRequest(t *testing.T) {
	cases := []struct {
		name    string
		req     model.CancelRequestReason
		mod     func(*Options)
		setup   func(*harness)
		running bool // the job runs and another client deletes its Pod (rule 5)
		want    dispatch.StartResult
		wantErr error
	}{
		{"quota refusal of the Secret", model.CancelRequestUser, nil, refuse("secrets", quotaErr), false,
			dispatch.StartEnded, nil},
		{"quota refusal of the Pod", model.CancelRequestRemoved, nil, refuse("pods", quotaErr), false,
			dispatch.StartEnded, nil},
		{"API server unavailable for the Secret", model.CancelRequestUser, nil,
			refuse("secrets", apierrors.NewServiceUnavailable("etcd")), false, dispatch.StartEnded, nil},
		{"API server timeout for the Pod", model.CancelRequestSuspend, nil,
			refuse("pods", apierrors.NewTimeoutError("slow", 1)), false, dispatch.StartEnded, nil},
		{"lease end before the Pod create", model.CancelRequestUser, func(o *Options) {
			var calls atomic.Int32
			o.LeaseValid = func(time.Duration) bool { return calls.Add(1) <= 2 } // valid at the start and before the Secret
		}, nil, false, dispatch.StartEnded, queue.ErrNotLeader},
		{"retry after an admission denial", model.CancelRequestUser, nil, refuse("pods", apierrors.NewForbidden(podsGR, "x",
			errors.New("ValidatingAdmissionPolicy 'plumbline-job-pods' denied request"))), false, dispatch.StartFailed, nil},
		{"retry after a delete by another client", model.CancelRequestRemoved, nil, nil, true, dispatch.StartOK, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, c.mod)
			if c.setup != nil {
				c.setup(h)
			}
			if c.running {
				h.run()
			}
			cl := h.claim("app", 1)
			if !c.running {
				h.q.mu.Lock()
				h.q.lateCancel = c.req
				h.q.mu.Unlock()
			}
			res, err := h.c.Start(context.Background(), h.f, cl, "default")
			if res != c.want || !errors.Is(err, c.wantErr) {
				t.Fatalf("Start = %v, %v; want %v, %v", res, err, c.want, c.wantErr)
			}
			if c.running {
				h.setStatus(cl.JobID, running)
				h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
				h.q.mu.Lock()
				h.q.lateCancel = c.req
				h.q.mu.Unlock()
				zero := int64(0)
				if err := h.kube.CoreV1().Pods(jobpod.Namespace).Delete(context.Background(), podName(cl.JobID),
					metav1.DeleteOptions{GracePeriodSeconds: &zero}); err != nil {
					t.Fatal(err)
				}
				h.waitEnd(cl.JobID)
			}
			s := h.q.snapshot()
			if len(s.finals) != 1 || s.finals[0].Outcome != model.OutcomeCancelled {
				t.Fatalf("finals %+v, want one final with cancelled", s.finals)
			}
			if len(s.retries) != 0 || len(s.releases) != 0 {
				t.Fatalf("retries %+v, releases %v: a job with a cancel request goes not back to pending", s.retries, s.releases)
			}
			if a, _ := h.q.GetActive(context.Background(), cl.JobID); a != nil {
				t.Fatalf("the row is still active (%s): a second claim could take it", a.State)
			}
			if got := h.iss.revokedTokens(); len(got) != 2 {
				t.Fatalf("revoked %v, want both tokens", got)
			}
			if h.secret(cl.JobID) != nil || h.pod(cl.JobID) != nil {
				t.Fatal("an object of the job remains")
			}
			if v := h.counter("plumbline_jobs_total", map[string]string{"outcome": "cancelled"}); v != 1 {
				t.Fatalf("plumbline_jobs_total{outcome=cancelled} = %v, want 1", v)
			}
		})
	}
}
