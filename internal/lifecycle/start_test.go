package lifecycle

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
)

func refuse(resource string, err error) func(*harness) {
	return func(h *harness) {
		h.kube.PrependReactor("create", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, err
		})
	}
}

var (
	podsGR    = schema.GroupResource{Resource: "pods"}
	secretsGR = schema.GroupResource{Resource: "secrets"}
)

// TestStartCreateFailures: the cases of Spec 5.1.5 and ADR-026. A quota
// refusal and an API server that does not answer release the claim (no
// outcome); an admission denial ends with infra-failure. Each case revokes
// the minted tokens and leaves no Secret.
func TestStartCreateFailures(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(*harness)
		want    dispatch.StartResult
		release []bool
		outcome model.Outcome
	}{
		{"quota refusal of the Pod", refuse("pods", apierrors.NewForbidden(podsGR, "x",
			errors.New("exceeded quota: plumbline-jobs, requested: pods=1"))), dispatch.StartReleasedQuota, []bool{true}, ""},
		{"API server unavailable for the Secret", refuse("secrets", apierrors.NewServiceUnavailable("etcd")),
			dispatch.StartReleasedAPI, []bool{false}, ""},
		{"API server timeout for the Pod", refuse("pods", apierrors.NewTimeoutError("slow", 1)),
			dispatch.StartReleasedAPI, []bool{false}, ""},
		{"admission denial of the Pod", refuse("pods", apierrors.NewForbidden(podsGR, "x",
			errors.New("ValidatingAdmissionPolicy 'plumbline-job-pods' denied request"))), dispatch.StartFailed, nil, model.OutcomeInfraFailure},
		{"invalid Secret (422)", refuse("secrets", apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, "x", nil)),
			dispatch.StartFailed, nil, model.OutcomeInfraFailure},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, nil)
			c.setup(h)
			cl := h.claim("app", 1)
			if res := h.start(cl); res != c.want {
				t.Fatalf("Start = %v, want %v", res, c.want)
			}
			s := h.q.snapshot()
			if !slices.Equal(s.releases, c.release) {
				t.Fatalf("releases %v, want %v", s.releases, c.release)
			}
			if c.outcome != "" {
				if len(s.retries) != 1 || s.retries[0].Final.Outcome != c.outcome {
					t.Fatalf("retries %+v, finals %+v", s.retries, s.finals)
				}
			} else if len(s.retries)+len(s.finals) != 0 {
				t.Fatal("a release writes no outcome")
			}
			if got := h.iss.revokedTokens(); len(got) != 2 {
				t.Fatalf("revoked %v, want both tokens", got)
			}
			if h.secret(cl.JobID) != nil || h.pod(cl.JobID) != nil {
				t.Fatal("an object of the job remains")
			}
		})
	}
}

// TestClassifyCreate: the cases of a failed create of Spec 5.1.5 (ADR-026).
// A create whose context ended is createAPI: client-go then returns a plain
// context.Canceled, which is no answer of the API server and thus no
// refusal (Spec 10.4.5 create-failed counts only refusals).
func TestClassifyCreate(t *testing.T) {
	live := context.Background()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want createKind
	}{
		{"quota refusal", live, apierrors.NewForbidden(podsGR, "x", errors.New("exceeded quota: plumbline-jobs")), createQuota},
		{"503", live, apierrors.NewServiceUnavailable("etcd"), createAPI},
		{"409", live, apierrors.NewAlreadyExists(secretsGR, "x"), createConflict},
		{"admission denial", live, apierrors.NewForbidden(podsGR, "x", errors.New("denied")), createDenied},
		{"plain context.Canceled with a live context", live, context.Canceled, createDenied},
		{"context ended, plain context.Canceled", ended, context.Canceled, createAPI},
		{"context ended, 409", ended, apierrors.NewAlreadyExists(secretsGR, "x"), createAPI},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyCreate(tc.ctx, tc.err, dispatch.IsQuotaRefusal, dispatch.IsAPIUnavailable); got != tc.want {
				t.Fatalf("classifyCreate = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestStartContextEndsDuringCreate (Spec 3.4.2, Spec 5.1.5, Spec 5.10.6):
// the context of the start ends during a create (the term ended and the
// grace of the dispatcher ran out). The create is no answer of the API
// server: no outcome create-refused, no StartFailed (create-failed of Spec
// 10.4.5) and no StartReleasedAPI (gate kube-api). The start ends as at the
// lease end: both tokens are revoked before the delete of the Secret
// (Spec 5.2), and the release runs on a context of its own, as the fenced
// write of queue.PG fails on the ended context. The row is pending again
// with its attempts unchanged; no adoption ends it with infra-failure.
func TestStartContextEndsDuringCreate(t *testing.T) {
	for _, resource := range []string{"secrets", "pods"} {
		t.Run(resource, func(t *testing.T) {
			h := newHarness(t, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h.kube.PrependReactor("create", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
				cancel()
				return true, nil, context.Canceled
			})
			cl := h.claim("app", 1)
			secretAtRevoke := true
			h.iss.onRevoke = func(string) { secretAtRevoke = secretAtRevoke && (resource == "secrets" || h.secret(cl.JobID) != nil) }
			res, err := h.c.Start(ctx, h.f, cl, "default")
			if res != dispatch.StartEnded || !errors.Is(err, queue.ErrNotLeader) {
				t.Fatalf("Start = %v, %v; want %v, ErrNotLeader", res, err, dispatch.StartEnded)
			}
			s := h.q.snapshot()
			if len(s.retries)+len(s.finals) != 0 || !slices.Equal(s.releases, []bool{false}) {
				t.Fatalf("retries %+v, finals %+v, releases %v; want one release and no outcome", s.retries, s.finals, s.releases)
			}
			if got := h.iss.revokedTokens(); len(got) != 2 || !secretAtRevoke {
				t.Fatalf("revoked %v (Secret there at each revoke: %v), want both tokens before the Secret delete", got, secretAtRevoke)
			}
			if h.secret(cl.JobID) != nil {
				t.Fatal("the Secret of the job remains")
			}
		})
	}
}

// TestStartContextEndsReleaseFails (Spec 5.1.5, Spec 5.10.6): the context of
// the start ends during the Secret create, and the release then fails (here
// the fence: another replica holds the lease). Nothing ends the row: no
// retry, no final outcome. The row stays claimed for the adoption of the
// next term (Spec 5.10.6: "claimed without a Pod"). The tokens are still
// revoked: the revoke does not end with the start context.
func TestStartContextEndsReleaseFails(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.kube.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		cancel()
		h.q.mu.Lock()
		h.q.epoch++ // the next leader took the lease
		h.q.mu.Unlock()
		return true, nil, context.Canceled
	})
	cl := h.claim("app", 1)
	res, err := h.c.Start(ctx, h.f, cl, "default")
	if res != dispatch.StartEnded || !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Start = %v, %v; want %v, ErrNotLeader", res, err, dispatch.StartEnded)
	}
	s := h.q.snapshot()
	if len(s.retries)+len(s.finals)+len(s.releases) != 0 {
		t.Fatalf("retries %+v, finals %+v, releases %v; want none", s.retries, s.finals, s.releases)
	}
	if a, _ := h.q.GetActive(context.Background(), cl.JobID); a == nil || a.State != model.JobClaimed {
		t.Fatalf("row %+v, want it claimed for the adoption", a)
	}
	if got := h.iss.revokedTokens(); len(got) != 2 {
		t.Fatalf("revoked %v, want both tokens", got)
	}
}

// TestStartContextEndsDuringMint (Spec 3.4.2, Spec 5.9.3 rule 3): the
// context of the start ends during the mint. That is no mint failure of
// GitHub: no plumbline_token_operations_total{op="mint",result="error"}, no
// outcome access-token-error. The claim is released and the start reports
// ErrNotLeader.
func TestStartContextEndsDuringMint(t *testing.T) {
	h := newHarness(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.iss.onMint = cancel
	cl := h.claim("app", 1)
	res, err := h.c.Start(ctx, h.f, cl, "default")
	if res != dispatch.StartEnded || !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Start = %v, %v; want %v, ErrNotLeader", res, err, dispatch.StartEnded)
	}
	s := h.q.snapshot()
	if len(s.retries)+len(s.finals) != 0 || !slices.Equal(s.releases, []bool{false}) {
		t.Fatalf("retries %+v, finals %+v, releases %v; want one release and no outcome", s.retries, s.finals, s.releases)
	}
	if n := h.counter("plumbline_token_operations_total", map[string]string{"op": "mint", "result": "error"}); n != 0 {
		t.Fatalf("mint errors = %v, want 0", n)
	}
	if h.secret(cl.JobID) != nil || h.pod(cl.JobID) != nil {
		t.Fatal("an object of the job exists")
	}
}

// TestStartTermEndsDuringMint (Spec 3.4.2, Spec 5.10.5): a graceful stop
// during the mint. The start context stays live (the dispatcher keeps it for
// the start in flight), the lease is no longer valid by the local clock. The
// mint completes, and the check before the Secret create releases the
// claim: no object, both tokens revoked, the row pending again, no outcome.
func TestStartTermEndsDuringMint(t *testing.T) {
	var leading atomic.Bool
	leading.Store(true)
	h := newHarness(t, func(o *Options) { o.LeaseValid = func(time.Duration) bool { return leading.Load() } })
	h.iss.onMint = func() { leading.Store(false) }
	cl := h.claim("app", 1)
	res, err := h.c.Start(context.Background(), h.f, cl, "default")
	if res != dispatch.StartEnded || !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Start = %v, %v; want %v, ErrNotLeader", res, err, dispatch.StartEnded)
	}
	for _, a := range h.kube.Actions() {
		if a.GetVerb() == "create" {
			t.Fatalf("a create after the term end: %s", a.GetResource().Resource)
		}
	}
	s := h.q.snapshot()
	if len(s.retries)+len(s.finals) != 0 || !slices.Equal(s.releases, []bool{false}) {
		t.Fatalf("retries %+v, finals %+v, releases %v; want one release and no outcome", s.retries, s.finals, s.releases)
	}
	if got := h.iss.revokedTokens(); len(got) != 2 {
		t.Fatalf("revoked %v, want both tokens", got)
	}
}

// TestStartConflict (Spec 5.1.5): an answer 409 for the Secret means an old
// object of the job exists; the controller deletes it, waits and creates
// again.
func TestStartConflict(t *testing.T) {
	h := newHarness(t, nil)
	h.run() // Spec 5.10.5: a start runs in a leader term
	cl := h.claim("app", 1)
	old := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: podName(cl.JobID), Namespace: jobpod.Namespace}}
	if _, err := h.kube.CoreV1().Secrets(jobpod.Namespace).Create(context.Background(), old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start = %v", res)
	}
	// Six keys and preset-token: the tenant has presetRepositories (Spec 5.2.5).
	if s := h.secret(cl.JobID); s == nil || len(s.Data) != 7 || len(s.Data[jobconfig.KeyPresetToken]) == 0 {
		t.Fatal("the new Secret was not created")
	}
}

// TestMintFailure (rule 3, Spec 5.5.2, Spec 5.5.8, Spec 5.10.2): a failed
// mint gives access-token-error with one retry after 60 s; a failed preset
// mint revokes the job token first.
func TestMintFailure(t *testing.T) {
	t.Run("job token", func(t *testing.T) {
		h := newHarness(t, nil)
		h.iss.mintErr = errBoom
		cl := h.claim("app", 1)
		// Spec 10.4.5: a mint failure is no create-failed.
		if res := h.start(cl); res != dispatch.StartEnded {
			t.Fatalf("Start = %v", res)
		}
		s := h.q.snapshot()
		if len(s.retries) != 1 || s.retries[0].Final.Outcome != model.OutcomeAccessTokenError || s.retries[0].Delay != time.Minute {
			t.Fatalf("retries %+v", s.retries)
		}
		if len(h.iss.revokedTokens()) != 0 {
			t.Fatal("nothing was minted, so nothing is revoked")
		}
		for _, a := range h.kube.Actions() {
			if a.GetVerb() == "create" {
				t.Fatalf("create %s after a failed mint", a.GetResource().Resource)
			}
		}
		if v := h.counter("plumbline_token_operations_total", map[string]string{"op": "mint", "result": "error"}); v != 1 {
			t.Fatalf("mint error = %v", v)
		}
	})
	t.Run("preset token", func(t *testing.T) {
		h := newHarness(t, nil)
		h.iss.presetErr = errBoom
		cl := h.claim("app", 2)
		h.start(cl)
		s := h.q.snapshot()
		if len(s.finals) != 1 || s.finals[0].Outcome != model.OutcomeAccessTokenError {
			t.Fatalf("finals %+v; attempt 2 gets no retry", s.finals)
		}
		if got := h.iss.revokedTokens(); !slices.Equal(got, []string{"ghs_jobtoken0001"}) {
			t.Fatalf("revoked %v, want the job token", got)
		}
	})
	// Spec 5.5.2 ("If a check fails, the controller revokes the token") and
	// Spec 5.5.3: a token that failed a check and whose revoke in the adapter
	// failed comes back in the error. The controller revokes it with the
	// back-off until expires_at; each failed try counts
	// plumbline_token_operations_total{op="revoke",result="error"} (alert
	// PlumblineTokenRevokeFailed).
	for _, preset := range []bool{false, true} {
		name := "check failed, adapter revoke failed, job token"
		if preset {
			name = "check failed, adapter revoke failed, preset token"
		}
		t.Run(name, func(t *testing.T) {
			rec := &redactRecorder{}
			h := newHarness(t, func(o *Options) { o.Redact = rec.add })
			failed := checkFailedErr{tok: platform.JobToken{Value: "ghs_checkfailed", ExpiresAt: time.Now().Add(time.Hour)}}
			if preset {
				h.iss.presetErr = failed
			} else {
				h.iss.mintErr = failed
			}
			h.iss.revokeErrs = []error{retryableErr{true}, retryableErr{true}}
			cl := h.claim("app", 1)
			if res := h.start(cl); res != dispatch.StartEnded {
				t.Fatalf("Start = %v", res)
			}
			if s := h.q.snapshot(); len(s.retries) != 1 || s.retries[0].Final.Outcome != model.OutcomeAccessTokenError {
				t.Fatalf("retries %+v", s.retries)
			}
			if !slices.Contains(rec.all(), "ghs_checkfailed") {
				t.Error("Redact did not get the token of the failed check")
			}
			oks := 1.0
			if preset {
				oks = 2 // the job token too (Spec 5.5.8)
			}
			h.eventually("the background revoke passes", func() bool {
				tries := 0
				for _, v := range h.iss.revokedTokens() {
					if v == "ghs_checkfailed" {
						tries++
					}
				}
				return tries >= 2 && h.counter("plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "ok"}) == oks
			})
			if v := h.counter("plumbline_token_operations_total", map[string]string{"op": "revoke", "result": "error"}); v != 2 {
				t.Fatalf("revoke error = %v, want 2", v)
			}
		})
	}
}

// checkFailedErr is the error of an adapter whose minted token failed a
// check of Spec 5.5.2 and whose own revoke failed (github.TokenCheckError).
type checkFailedErr struct{ tok platform.JobToken }

func (e checkFailedErr) Error() string                  { return "the minted token failed a check" }
func (e checkFailedErr) MintedToken() platform.JobToken { return e.tok }

// TestStaleEpochWritesNothing (Spec 5.10.5, ADR-005): a start with the fence
// of an old term writes nothing: the job_token insert fails the fence, no
// Secret or Pod exists, the token is revoked, and the error is ErrNotLeader.
func TestStaleEpochWritesNothing(t *testing.T) {
	h := newHarness(t, nil)
	h.q.epoch = 2
	cl := h.claim("app", 1)
	res, err := h.c.Start(context.Background(), h.f, cl, "default")
	if !errors.Is(err, queue.ErrNotLeader) || res != dispatch.StartEnded {
		t.Fatalf("Start = %v, %v; want ErrNotLeader", res, err)
	}
	if s := h.q.snapshot(); len(s.writes) != 0 {
		t.Fatalf("writes %v under a stale epoch", s.writes)
	}
	if h.secret(cl.JobID) != nil || h.pod(cl.JobID) != nil {
		t.Fatal("objects created under a stale epoch")
	}
	if len(h.iss.revokedTokens()) != 2 {
		t.Fatal("the minted tokens were not revoked")
	}
}

// TestStaleEpochEndsTerm: a term whose fence fails stops: Run returns
// ErrNotLeader and leaves the job to the next leader (Spec 3.4.3).
func TestStaleEpochEndsTerm(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.q.mu.Lock()
	h.q.epoch = 2 // another leader took the lease
	h.q.mu.Unlock()
	h.setStatus(cl.JobID, running)
	select {
	case err := <-h.runErr:
		if !errors.Is(err, queue.ErrNotLeader) {
			t.Fatalf("Run = %v, want ErrNotLeader", err)
		}
		h.cancel = nil
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not end after the failed fence")
	}
	if h.pod(cl.JobID) == nil {
		t.Fatal("the old leader deleted the Pod of a job that the next leader adopts")
	}
}

// TestLeaseMargin (Spec 5.10.5): without 5 s of lease left, the controller
// creates no Pod: it releases the claim and reports ErrNotLeader.
func TestLeaseMargin(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.LeaseValid = func(time.Duration) bool { return false } })
	cl := h.claim("app", 1)
	_, err := h.c.Start(context.Background(), h.f, cl, "default")
	if !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Start = %v", err)
	}
	if s := h.q.snapshot(); !slices.Equal(s.releases, []bool{false}) || h.iss.n != 0 {
		t.Fatalf("releases %v, mints %d", s.releases, h.iss.n)
	}
}

// TestRunValues: a repository rule sets the size class and the timeout
// (Spec 9.2 repositoryRules, Spec 5.6.3); exact rules win over globs.
func TestRunValues(t *testing.T) {
	yaml := baseYAML + `repositoryRules:
  - match: ["coderpunch/*"]
    class: l
    jobTimeoutMinutes: 40
    precedence: 9
  - match: ["coderpunch/small"]
    class: s
`
	cfg, files := loadConfig(t, yaml)
	h := newHarness(t, func(o *Options) { o.Config, o.ReadFile, o.Builder = cfg, files.read, nil })
	h.run() // Spec 5.10.5: a start runs in a leader term
	for _, c := range []struct {
		repo, class string
		minutes     int
	}{{"coderpunch/big", "l", 40}, {"coderpunch/small", "s", 40}} {
		class, minutes := h.c.rules.Resolve(c.repo).RunValues(cfg.Pools[0], "m")
		if class != c.class || minutes != c.minutes {
			t.Fatalf("%s: %s %d, want %s %d", c.repo, class, minutes, c.class, c.minutes)
		}
	}
	cl := h.claim("big", 1)
	h.start(cl)
	if p := h.pod(cl.JobID); p.Labels[jobpod.LabelClass] != "l" || *p.Spec.ActiveDeadlineSeconds != 2400 {
		t.Fatalf("class %s, deadline %d", p.Labels[jobpod.LabelClass], *p.Spec.ActiveDeadlineSeconds)
	}
}

// TestConflictKeepsDeletedByOther (Spec 5.9.3 rule 5, Spec 5.10.2): the
// delete of an old Secret after a 409 is not a delete of the new Pod. When
// another client then deletes the running Pod (only a delete event), the
// outcome is infra-failure with a retry, not the deadline backstop.
func TestConflictKeepsDeletedByOther(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	cl := h.claim("app", 1)
	old := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: podName(cl.JobID), Namespace: jobpod.Namespace}}
	if _, err := h.kube.CoreV1().Secrets(jobpod.Namespace).Create(context.Background(), old, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start = %v", res)
	}
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
	zero := int64(0)
	if err := h.kube.CoreV1().Pods(jobpod.Namespace).Delete(context.Background(), podName(cl.JobID),
		metav1.DeleteOptions{GracePeriodSeconds: &zero}); err != nil {
		t.Fatal(err)
	}
	_, retry := h.waitEnd(cl.JobID)
	if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure {
		t.Fatalf("retry %+v, want rule 5 infra-failure", retry)
	}
}

// TestCancelDuringStart (Spec 5.10.1): a cancel request that arrives during
// the start steps stops them. The controller revokes the minted tokens,
// creates no Pod and ends the job with cancelled.
func TestCancelDuringStart(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *harness, cl *queue.Claimed)
	}{
		{"during the mint", func(h *harness, cl *queue.Claimed) {
			h.iss.onMint = func() { h.q.setCancel(cl.JobID, model.CancelRequestUser) }
		}},
		{"during the Secret create", func(h *harness, cl *queue.Claimed) {
			h.kube.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				h.q.setCancel(cl.JobID, model.CancelRequestUser)
				return false, nil, nil
			})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, nil)
			cl := h.claim("app", 1)
			c.setup(h, cl)
			if res := h.start(cl); res != dispatch.StartEnded {
				t.Fatalf("Start = %v, want ended", res)
			}
			fin, retry := h.waitEnd(cl.JobID)
			if retry != nil || fin.Outcome != model.OutcomeCancelled {
				t.Fatalf("final %+v, retry %+v", fin, retry)
			}
			if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
				t.Fatal("an object of the job remains after the cancel")
			}
			for _, a := range h.kube.Actions() {
				if a.GetVerb() == "create" && a.GetResource().Resource == "pods" {
					t.Fatal("a Pod was created after the cancel request")
				}
			}
			if got := h.iss.revokedTokens(); len(got) != 2 {
				t.Fatalf("revoked %v, want both tokens", got)
			}
		})
	}
}

// TestLeaseMarginBeforePodCreate (Spec 5.10.5): the lease is checked again
// just before the Pod create. When the margin is gone after the Secret
// create, the controller deletes the Secret, revokes the tokens, releases
// the claim, creates no Pod and reports ErrNotLeader.
func TestLeaseMarginBeforePodCreate(t *testing.T) {
	var calls atomic.Int32
	h := newHarness(t, func(o *Options) {
		o.LeaseValid = func(time.Duration) bool { return calls.Add(1) <= 2 } // valid at the start and before the Secret
	})
	cl := h.claim("app", 1)
	_, err := h.c.Start(context.Background(), h.f, cl, "default")
	if !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Start = %v, want ErrNotLeader", err)
	}
	if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
		t.Fatal("an object of the job remains")
	}
	var order []string
	for _, a := range h.kube.Actions() {
		if a.GetVerb() == "create" || a.GetVerb() == "delete" {
			order = append(order, a.GetVerb()+" "+a.GetResource().Resource)
		}
	}
	if want := []string{"create secrets", "delete secrets"}; !slices.Equal(order, want) {
		t.Fatalf("Kubernetes writes %v, want %v", order, want)
	}
	if got := h.iss.revokedTokens(); !slices.Equal(got, []string{"ghs_jobtoken0001", "ghs_preset0002"}) {
		t.Fatalf("revoked %v, want both tokens", got)
	}
	if s := h.q.snapshot(); !slices.Equal(s.releases, []bool{false}) {
		t.Fatalf("releases %v", s.releases)
	}
}

type failingBot struct{}

func (failingBot) Bot(context.Context) (platform.Bot, error) { return platform.Bot{}, errBoom }

// failingSelection is a Facts whose read of org.repository_selection fails.
type failingSelection struct{ *fakeQueue }

func (failingSelection) RepositorySelection(context.Context, int64) (string, error) {
	return "", errBoom
}

// TestStartBuildFailures (Spec 10.4.5, Spec 5.1.5): a failed step between
// the mint and the Secret create that is no admission denial and no object
// that is not valid (a GitHub or database error, an unreadable CA file)
// ends the attempt with infra-failure but is no create-failed: Start
// reports StartEnded. A refused job Pod object stays StartFailed. Each case
// revokes the minted tokens and creates no object.
func TestStartBuildFailures(t *testing.T) {
	cases := []struct {
		name    string
		opts    func(*Options)
		attempt int
		want    dispatch.StartResult
	}{
		{"the bot lookup fails", func(o *Options) { o.Bot = failingBot{} }, 1, dispatch.StartEnded},
		{"the read of the repository selection fails", func(o *Options) { o.Facts = failingSelection{o.Facts.(*fakeQueue)} }, 1, dispatch.StartEnded},
		{"the CA file cannot be read", func(o *Options) {
			read := o.ReadFile
			o.ReadFile = func(p string) ([]byte, error) {
				if p == caFile {
					return nil, errBoom
				}
				return read(p)
			}
		}, 1, dispatch.StartEnded},
		{"the job Pod is not valid", nil, 3, dispatch.StartFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, c.opts)
			cl := h.claim("app", c.attempt)
			if res := h.start(cl); res != c.want {
				t.Fatalf("Start = %v, want %v", res, c.want)
			}
			if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
				t.Fatal("an object of the job exists")
			}
			for _, a := range h.kube.Actions() {
				if a.GetVerb() == "create" {
					t.Fatalf("create %s after a failed build step", a.GetResource().Resource)
				}
			}
			if got := h.iss.revokedTokens(); !slices.Equal(got, []string{"ghs_jobtoken0001", "ghs_preset0002"}) {
				t.Fatalf("revoked %v, want both minted tokens", got)
			}
			fin, retry := h.waitEnd(cl.JobID)
			out := model.Outcome("")
			if fin != nil {
				out = fin.Outcome
			} else {
				out = retry.Final.Outcome
			}
			if out != model.OutcomeInfraFailure {
				t.Fatalf("outcome %q, want infra-failure", out)
			}
		})
	}
}

// TestCATwoCertificatesInSecret (UT-06, Spec 5.2.5): the job Secret gets
// the internal CA file as it is, also with two certificates.
func TestCATwoCertificatesInSecret(t *testing.T) {
	two := caPEM + "-----BEGIN CERTIFICATE-----\nMIIBnew\n-----END CERTIFICATE-----\n"
	h := newHarness(t, func(o *Options) {
		read := o.ReadFile
		o.ReadFile = func(p string) ([]byte, error) {
			if p == caFile {
				return []byte(two), nil
			}
			return read(p)
		}
	})
	h.run() // Spec 5.10.5: a start runs in a leader term
	cl := h.claim("app", 1)
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start = %v", res)
	}
	if got := string(h.secret(cl.JobID).Data[jobconfig.KeyCA]); got != two {
		t.Fatalf("ca.crt = %q, want both certificates", got)
	}
}

// TestLeaseMarginAfterConflictWait (Spec 5.10.5: "The leader creates a Pod
// only while its lease is valid by its own clock. It keeps a margin of 5 s
// before the TTL ends"): the Pod create gets 409 for an old Pod of the job,
// and the delete and the wait take the margin away. The controller checks
// the lease again before the second Pod create: it creates no Pod, revokes
// the tokens before the delete of the Secret (Spec 5.2), releases the claim
// and reports ErrNotLeader.
func TestLeaseMarginAfterConflictWait(t *testing.T) {
	var calls atomic.Int32
	h := newHarness(t, func(o *Options) {
		// Valid at the check of the start, before the Secret and before the
		// Pod create; gone after the wait of the 409.
		o.LeaseValid = func(time.Duration) bool { return calls.Add(1) <= 3 }
	})
	cl := h.claim("app", 1)
	h.create(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: podName(cl.JobID), Namespace: jobpod.Namespace}})
	secretAtRevoke := true
	h.iss.onRevoke = func(string) { secretAtRevoke = secretAtRevoke && h.secret(cl.JobID) != nil }
	_, err := h.c.Start(context.Background(), h.f, cl, "default")
	if !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Start = %v, want ErrNotLeader", err)
	}
	var order []string
	for _, a := range h.kube.Actions() {
		if a.GetVerb() == "create" || a.GetVerb() == "delete" {
			order = append(order, a.GetVerb()+" "+a.GetResource().Resource)
		}
	}
	// The first create is the old Pod of the test.
	if want := []string{"create pods", "create secrets", "create pods", "delete pods", "delete secrets"}; !slices.Equal(order, want) {
		t.Fatalf("Kubernetes writes %v, want %v (no second Pod create)", order, want)
	}
	if h.pod(cl.JobID) != nil || h.secret(cl.JobID) != nil {
		t.Fatal("an object of the job remains")
	}
	if got := h.iss.revokedTokens(); !slices.Equal(got, []string{"ghs_jobtoken0001", "ghs_preset0002"}) || !secretAtRevoke {
		t.Fatalf("revoked %v (Secret there at each revoke: %v), want both tokens before the Secret delete", got, secretAtRevoke)
	}
	if s := h.q.snapshot(); !slices.Equal(s.releases, []bool{false}) || len(s.retries)+len(s.finals) != 0 {
		t.Fatalf("releases %v, retries %d, finals %d; want one release and no outcome", s.releases, len(s.retries), len(s.finals))
	}
}

// TestStartPodChangeBeforeTrack (Spec 5.1.5 steps 7 and 12, Spec 5.5.3): a
// Pod change that the watch delivers after the Pod create and before Start
// tracks the job (here during the owner patch of step 7) is not lost. The
// container end finalizes the job and revokes its job token at once.
func TestStartPodChangeBeforeTrack(t *testing.T) {
	h := newHarness(t, nil)
	// The claim comes after the first adoption: a claimed row without a Pod
	// that is not inside Start is a row of an old leader (Spec 5.10.6).
	h.run()
	cl := h.claim("app", 1)
	h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
	podsGVR := corev1.SchemeGroupVersion.WithResource("pods")
	var once atomic.Bool
	h.kube.PrependReactor("patch", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !once.Swap(true) {
			obj, err := h.kube.Tracker().Get(podsGVR, jobpod.Namespace, podName(cl.JobID))
			if err != nil {
				t.Error(err)
				return false, nil, nil
			}
			p := obj.(*corev1.Pod).DeepCopy()
			ended(corev1.PodSucceeded, 0, "Completed")(p)
			if err := h.kube.Tracker().Update(podsGVR, p, p.Namespace); err != nil {
				t.Error(err)
			}
			time.Sleep(200 * time.Millisecond) // the informer delivers the change
		}
		return false, nil, nil
	})
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start = %v", res)
	}
	fin, retry := h.waitEnd(cl.JobID)
	if fin == nil || fin.Outcome != model.OutcomeSuccess {
		t.Fatalf("final %+v, retry %+v", fin, retry)
	}
	if revoked := h.iss.revokedTokens(); !slices.Contains(revoked, "ghs_jobtoken0001") {
		t.Fatalf("job token not revoked; revoked %v", revoked)
	}
}
