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
	if s := h.secret(cl.JobID); s == nil || len(s.Data) != 6 {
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
}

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
		o.LeaseValid = func(time.Duration) bool { return calls.Add(1) == 1 }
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
		// Valid at the check of the start and at the check before the Pod
		// create; gone after the wait of the 409.
		o.LeaseValid = func(time.Duration) bool { return calls.Add(1) <= 2 }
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
