package lifecycle

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/kvadmin"
	"github.com/coderpunch/plumbline/internal/dispatch"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// kvCreate is one KVUsers.Create call of fakeKV.
type kvCreate struct {
	job                      uuid.UUID
	domain, access, password string
}

// kvDelete is one KVUsers.Delete call with the count of Kubernetes actions
// before it, for the order against the Secret delete.
type kvDelete struct {
	job     uuid.UUID
	actions int
}

// fakeKV is the depot-kv monitor of the lifecycle (lifecycle.KVUsers).
type fakeKV struct {
	mu        sync.Mutex
	down      bool
	createErr error
	creates   []kvCreate
	deletes   []kvDelete
	ended     []kvCreate // job and domain of JobEnded
	started   []kvCreate // job and domain of Started
	actions   func() int
}

func (k *fakeKV) Down() bool { k.mu.Lock(); defer k.mu.Unlock(); return k.down }

func (k *fakeKV) Create(ctx context.Context, id uuid.UUID, domain, access, password string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("Create without a deadline")
	}
	k.creates = append(k.creates, kvCreate{id, domain, access, password})
	return k.createErr
}

func (k *fakeKV) Delete(ctx context.Context, id uuid.UUID) error {
	n := k.actions()
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("Delete without a deadline")
	}
	k.deletes = append(k.deletes, kvDelete{id, n})
	return nil
}

func (k *fakeKV) JobEnded(id uuid.UUID, domain string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.ended = append(k.ended, kvCreate{job: id, domain: domain})
}

func (k *fakeKV) Started(id uuid.UUID, domain string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.started = append(k.started, kvCreate{job: id, domain: domain})
}

func (k *fakeKV) startedJobs() []kvCreate {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.started)
}

func (k *fakeKV) snapshot() (creates []kvCreate, deletes []kvDelete, ended []kvCreate) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.creates), slices.Clone(k.deletes), slices.Clone(k.ended)
}

// withKV returns a harness whose controller has a fakeKV.
func withKV(t *testing.T, mod func(*Options)) (*harness, *fakeKV) {
	t.Helper()
	kv := &fakeKV{}
	h := newHarness(t, func(o *Options) {
		o.KV = kv
		if mod != nil {
			mod(o)
		}
	})
	kv.actions = func() int { return len(h.kube.Actions()) }
	return h, kv
}

func envLine(s *corev1.Secret, name string) (string, bool) {
	for l := range strings.SplitSeq(string(s.Data[jobconfig.KeyEnv]), "\n") {
		if v, ok := strings.CutPrefix(l, name+"="); ok {
			return v, true
		}
	}
	return "", false
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// TestKVUserAtStart (Spec 5.1.5 step 4, Spec 6.3 "Per-job ACL user", Spec
// 5.2.4, Spec 5.2.5 key redact, ST-16 M2 part at unit level): the controller
// creates plb-job-<jobId> with a password of 64 lowercase hex digits for the
// trust domain and the access of the job, before the job Secret exists. The
// plain password is only in RENOVATE_REDIS_URL, in the redact key and in
// the redaction of the component log; job.valkey_user gets the user name.
func TestKVUserAtStart(t *testing.T) {
	cases := []struct {
		name   string
		mod    func(h *harness)
		access string
	}{
		{"read and write (rule 4)", nil, jobconfig.KVReadWrite},
		{"untrusted tenant is read only (rule 3)", func(h *harness) { h.cfg.Tenants[0].TrustTier = "untrusted" }, jobconfig.KVReadOnly},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			var redacted []string
			var secretAtCreate bool
			h, kv := withKV(t, func(o *Options) {
				o.Redact = func(b []byte) { mu.Lock(); redacted = append(redacted, string(b)); mu.Unlock() }
			})
			if c.mod != nil {
				c.mod(h)
			}
			h.kube.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				creates, _, _ := kv.snapshot()
				secretAtCreate = len(creates) == 1
				return false, nil, nil
			})
			h.run()
			cl := h.claim("app", 1)
			if res := h.start(cl); res != dispatch.StartOK {
				t.Fatalf("Start = %v", res)
			}
			creates, deletes, _ := kv.snapshot()
			if len(creates) != 1 || len(deletes) != 0 {
				t.Fatalf("creates %+v, deletes %+v", creates, deletes)
			}
			cr := creates[0]
			if cr.job != cl.JobID || cr.domain != "coderpunch" || cr.access != c.access || !hex64.MatchString(cr.password) {
				t.Fatalf("create %+v", cr)
			}
			if !secretAtCreate {
				t.Fatal("the Valkey user must exist before the job Secret (Spec 6.3)")
			}
			sec := h.secret(cl.JobID)
			url, ok := envLine(sec, "RENOVATE_REDIS_URL")
			want := "rediss://plb-job-" + cl.JobID.String() + ":" + cr.password + "@" + h.cfg.Depot.KV.Address
			if !ok || url != want {
				t.Fatalf("RENOVATE_REDIS_URL = %q, want %q", url, want)
			}
			if !slices.Contains(redactLinesStr(sec.Data[jobconfig.KeyRedact]), cr.password) {
				t.Fatal("the Valkey password is not a line of the redact key (Spec 5.2.5)")
			}
			mu.Lock()
			got := slices.Contains(redacted, cr.password)
			mu.Unlock()
			if !got {
				t.Fatal("the Valkey password did not reach the component-log redaction (Spec 10.6 rule 5)")
			}
			if s := h.q.snapshot(); len(s.starting) != 1 || s.starting[0].ValkeyUser != "plb-job-"+cl.JobID.String() {
				t.Fatalf("starting %+v, want valkey_user plb-job-<jobId>", s.starting)
			}
		})
	}
}

func redactLinesStr(b []byte) []string {
	var out []string
	for _, l := range redactLines(b) {
		out = append(out, string(l))
	}
	return out
}

// TestKVUserNotCreated (Spec 5.1.5 step 4 and its failure row, Spec 6.3
// rule 1 and "ACL SETUSER fails at dispatch", Spec 6.9, ADR-036): no user
// for a pool with depot.kv off, while depot-kv is down, and without the
// monitor (depot.kv.enabled false). A failed ACL SETUSER lets the job start
// without RENOVATE_REDIS_URL and without valkey_user; the password is not
// in the redact key.
func TestKVUserNotCreated(t *testing.T) {
	cases := []struct {
		name       string
		noKV       bool
		mod        func(h *harness, kv *fakeKV)
		wantCreate int
	}{
		{"no depot-kv monitor", true, nil, 0},
		{"pool depot.kv off", false, func(h *harness, _ *fakeKV) { h.cfg.Pools[0].Depot.KV = jobconfig.KVOff }, 0},
		{"depot.kv.enabled false", false, func(h *harness, _ *fakeKV) { h.cfg.Depot.KV.Enabled = false }, 0},
		{"depot-kv down", false, func(_ *harness, kv *fakeKV) { kv.down = true }, 0},
		{"ACL SETUSER fails (fail open)", false, func(_ *harness, kv *fakeKV) { kv.createErr = errBoom }, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, kv := withKV(t, func(o *Options) {
				if c.noKV {
					o.KV = nil
				}
			})
			if c.mod != nil {
				c.mod(h, kv)
			}
			h.run()
			cl := h.claim("app", 1)
			if res := h.start(cl); res != dispatch.StartOK {
				t.Fatalf("Start = %v; the job must start without depot-kv", res)
			}
			creates, _, _ := kv.snapshot()
			if len(creates) != c.wantCreate {
				t.Fatalf("%d creates, want %d", len(creates), c.wantCreate)
			}
			sec := h.secret(cl.JobID)
			if _, ok := envLine(sec, "RENOVATE_REDIS_URL"); ok {
				t.Fatal("the job got RENOVATE_REDIS_URL without a Valkey user")
			}
			if c.wantCreate == 1 && slices.Contains(redactLinesStr(sec.Data[jobconfig.KeyRedact]), creates[0].password) {
				t.Fatal("the password of a failed create is in the redact key")
			}
			if s := h.q.snapshot(); len(s.starting) != 1 || s.starting[0].ValkeyUser != "" {
				t.Fatalf("starting %+v, want no valkey_user", s.starting)
			}
		})
	}
}

// checkKVDelete checks that the Valkey user of job was deleted exactly once
// and before each delete of the job Secret (Spec 6.3: "Send ACL DELUSER
// plb-job-<jobId> in the same step as the token revoke, before the delete of
// the job Secret").
func checkKVDelete(t *testing.T, h *harness, kv *fakeKV, job uuid.UUID) {
	t.Helper()
	_, deletes, _ := kv.snapshot()
	var mine []kvDelete
	for _, d := range deletes {
		if d.job == job {
			mine = append(mine, d)
		}
	}
	if len(mine) != 1 {
		t.Fatalf("%d deletes of the Valkey user of %s, want 1 (all: %+v)", len(mine), job, deletes)
	}
	name := jobpod.JobName(job.String())
	for i, a := range h.kube.Actions() {
		d, ok := a.(k8stesting.DeleteAction)
		if ok && a.GetResource().Resource == "secrets" && d.GetName() == name && i < mine[0].actions {
			t.Fatalf("Secret delete (action %d) before ACL DELUSER (after action %d)", i, mine[0].actions)
		}
	}
}

// TestKVUserDeletedOnEachEnd (Spec 6.3 table row "Pod end, cancel,
// maxPending, node loss, release, retry, admission refusal"; Spec 5.1.5
// step 12 and failure rows 5 or 6; Spec 5.10.1 step 2; Spec 5.10.4 step 1):
// each end path deletes the Valkey user once, before the job Secret goes.
func TestKVUserDeletedOnEachEnd(t *testing.T) {
	cases := []struct {
		name string
		run  bool
		opts func(*Options)
		pre  func(h *harness) // before the term starts
		do   func(h *harness) uuid.UUID
	}{
		{name: "Pod end", run: true, do: func(h *harness) uuid.UUID {
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
			h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
			return cl.JobID
		}},
		{name: "retry after infra-failure", run: true, do: func(h *harness) uuid.UUID {
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.setStatus(cl.JobID, ended(corev1.PodFailed, 137, "Error"))
			return cl.JobID
		}},
		{name: "cancel", run: true, do: func(h *harness) uuid.UUID {
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.q.setCancel(cl.JobID, model.CancelRequestUser)
			return cl.JobID
		}},
		{name: "maxPending", run: true, pre: func(h *harness) { h.cfg.Limits.MaxPending = 200 * time.Millisecond }, do: func(h *harness) uuid.UUID {
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, pending)
			return cl.JobID
		}},
		{name: "node loss", run: true, pre: (*harness).lostNode, do: func(h *harness) uuid.UUID {
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			return cl.JobID
		}},
		{name: "release after a quota refusal", do: func(h *harness) uuid.UUID {
			refuse("pods", apierrors.NewForbidden(podsGR, "x", errors.New("exceeded quota: plumbline-jobs")))(h)
			cl := h.claim("app", 1)
			h.start(cl)
			return cl.JobID
		}},
		{name: "admission refusal", do: func(h *harness) uuid.UUID {
			refuse("pods", apierrors.NewForbidden(podsGR, "x", errors.New("denied")))(h)
			cl := h.claim("app", 1)
			h.start(cl)
			return cl.JobID
		}},
		{name: "release at the lease end", opts: func(o *Options) {
			n := 0
			var mu sync.Mutex
			o.LeaseValid = func(time.Duration) bool { mu.Lock(); defer mu.Unlock(); n++; return n <= 2 }
		}, do: func(h *harness) uuid.UUID {
			cl := h.claim("app", 1)
			_, _ = h.c.Start(context.Background(), h.f, cl, "default")
			return cl.JobID
		}},
		{name: "build failure after step 4", do: func(h *harness) uuid.UUID {
			h.cfg.Server.InternalCAFile = "/missing/ca.crt"
			cl := h.claim("app", 1)
			h.start(cl)
			return cl.JobID
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, kv := withKV(t, c.opts)
			if c.pre != nil {
				c.pre(h)
			}
			if c.run {
				h.run()
			}
			id := c.do(h)
			h.eventually("the end of the job", func() bool {
				h.q.mu.Lock()
				defer h.q.mu.Unlock()
				return h.q.rows[id] == nil || h.q.rows[id].State == model.JobPending
			})
			creates, _, _ := kv.snapshot()
			if len(creates) != 1 {
				t.Fatalf("%d creates", len(creates))
			}
			h.eventually("the Valkey user is deleted", func() bool {
				_, d, _ := kv.snapshot()
				return len(d) > 0
			})
			checkKVDelete(t, h, kv, id)
		})
	}
}

// TestKVUserFailedCreateStillDeleted (Spec 6.3: a missing user is no error;
// design choice of createKVUser; Spec 6.7 cold-L1 rule step 4 and its
// details): a SETUSER that failed can have created the user (a lost
// answer), so the end of the attempt sends ACL DELUSER. The job still is
// the job that the dispatcher started for the domain (Spec 5.1.5 fail
// open), and its Pod ran, so the end of its Pod reports the job and its
// trust domain to the monitor: the domain becomes warm when that first job
// ends.
func TestKVUserFailedCreateStillDeleted(t *testing.T) {
	h, kv := withKV(t, nil)
	kv.createErr = context.DeadlineExceeded
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
	h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
	h.waitEnd(cl.JobID)
	checkKVDelete(t, h, kv, cl.JobID)
	_, _, ended := kv.snapshot()
	if len(ended) != 1 || ended[0].job != cl.JobID || ended[0].domain != jobconfig.DomainID("coderpunch", nil) {
		t.Fatalf("JobEnded %+v after a failed create, want the job and its domain once (Spec 6.7 step 4)", ended)
	}
}

// TestKVUserNotDeletedWhileDown (design choice of deleteKVUser, Spec 6.3
// "depot-kv down: the reconcile does nothing"): while depot-kv is down the
// end sends no ACL DELUSER; the reconcile after the outage deletes the user
// of a job without an active row.
func TestKVUserNotDeletedWhileDown(t *testing.T) {
	h, kv := withKV(t, nil)
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	kv.mu.Lock()
	kv.down = true
	kv.mu.Unlock()
	h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
	h.waitEnd(cl.JobID)
	if _, d, _ := kv.snapshot(); len(d) != 0 {
		t.Fatalf("deletes %+v while depot-kv is down", d)
	}
}

// TestKVUserNewPasswordEachAttempt (Spec 5.10.2: "Each attempt ... also gets
// a new Valkey user"; Spec 6.3: the same user name with resetpass): the
// retry creates the user again with a new password.
func TestKVUserNewPasswordEachAttempt(t *testing.T) {
	h, kv := withKV(t, nil)
	h.run()
	cl := h.claim("app", 1)
	h.q.mu.Lock()
	row := *h.q.rows[cl.JobID]
	h.q.mu.Unlock()
	h.start(cl)
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
	h.setStatus(cl.JobID, ended(corev1.PodFailed, 137, "Error"))
	if _, retry := h.waitEnd(cl.JobID); retry == nil {
		t.Fatal("no retry")
	}
	h.eventually("attempt 1 is untracked", func() bool { return h.c.tracked(cl.JobID) == nil })
	// The dispatcher claims attempt 2.
	next := row
	next.Attempt = 2
	h.q.mu.Lock()
	h.q.rows[cl.JobID] = &next
	h.q.mu.Unlock()
	cl2 := *cl
	cl2.Attempt = 2
	if res := h.start(&cl2); res != dispatch.StartOK {
		t.Fatalf("Start of attempt 2 = %v", res)
	}
	creates, deletes, _ := kv.snapshot()
	if len(creates) != 2 || creates[0].job != creates[1].job || creates[0].password == creates[1].password {
		t.Fatalf("creates %+v: want two creates of one user with two passwords", creates)
	}
	if len(deletes) != 1 {
		t.Fatalf("deletes %+v: the end of attempt 1 deletes its user once", deletes)
	}
}

// kvSecret is an old Secret whose env key has the RENOVATE_REDIS_URL line.
func kvSecret(id string, owner *corev1.Pod) *corev1.Secret {
	s := oldSecret(id, owner)
	s.Data[jobconfig.KeyEnv] = []byte("LOG_LEVEL=info\nRENOVATE_REDIS_URL=rediss://plb-job-" + id + ":" +
		strings.Repeat("ab", 32) + "@depot-kv.plumbline.svc:6379\n")
	return s
}

// TestKVUserAdoption (Spec 5.10.6): a claimed row with a Pod gets
// valkey_user plb-job-<jobId> when its Secret has RENOVATE_REDIS_URL; the
// finalize of an adopted ended Pod, a Pod without an active row and a
// Secret without an owner, Pod and row with RENOVATE_REDIS_URL delete the
// Valkey user before the Secret; a Pod without an active row deletes it
// also when its Secret has no RENOVATE_REDIS_URL. A Secret without an
// owner, Pod and RENOVATE_REDIS_URL gives no delete.
func TestKVUserAdoption(t *testing.T) {
	h, kv := withKV(t, nil)

	claimed := h.addRow("claimed", model.JobClaimed, 1)
	h.create(adoptablePod(t, h, claimed), kvSecret(claimed.JobID.String(), nil))

	plain := h.addRow("plain", model.JobClaimed, 1)
	h.create(adoptablePod(t, h, plain), oldSecret(plain.JobID.String(), nil))

	done := h.addRow("done", model.JobRunning, 1)
	dPod := adoptablePod(t, h, done)
	ended(corev1.PodSucceeded, 0, "Completed")(dPod)
	h.create(dPod, kvSecret(done.JobID.String(), dPod))
	h.q.setResult(done.JobID, &queue.JobResultRow{JobID: done.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})

	orphanID := uuid.MustParse("01020304-0506-0708-090a-0b0c0d0e0f10")
	orphan := adoptablePod(t, h, queue.ActiveJob{JobID: orphanID, TenantID: "coderpunch", Pool: "default",
		RepoFullName: "coderpunch/gone", Attempt: 1})
	h.create(orphan, oldSecret(orphanID.String(), orphan))

	loose := uuid.MustParse("0f8fad5b-d9cb-469f-a165-70867728950e")
	h.create(kvSecret(loose.String(), nil))
	loosePlain := uuid.MustParse("1f8fad5b-d9cb-469f-a165-70867728950e")
	h.create(oldSecret(loosePlain.String(), nil))

	h.run()
	h.eventually("two starting writes", func() bool { return len(h.q.snapshot().starting) == 2 })
	for _, st := range h.q.snapshot().starting {
		want := ""
		if st.JobID == claimed.JobID {
			want = "plb-job-" + claimed.JobID.String()
		}
		if st.ValkeyUser != want {
			t.Fatalf("starting of %s has valkey_user %q, want %q", st.JobID, st.ValkeyUser, want)
		}
	}
	h.waitEnd(done.JobID)
	h.eventually("the loose Secret is gone", func() bool { return h.secret(loose) == nil && h.secret(loosePlain) == nil })
	for _, id := range []uuid.UUID{done.JobID, orphanID, loose} {
		checkKVDelete(t, h, kv, id)
	}
	_, deletes, ended := kv.snapshot()
	if len(deletes) != 3 {
		t.Fatalf("deletes %+v, want the three jobs with a Valkey user", deletes)
	}
	// The monitor of this term created no user for the adopted job.
	if len(ended) != 1 || ended[0].job != done.JobID || ended[0].domain != "coderpunch" {
		t.Fatalf("JobEnded %+v", ended)
	}
}

// TestKVJobEnded (Spec 6.7 cold-L1 rule step 4; C-2 of the M2 plan): the
// end of a job with a Valkey user reports the job and its trust domain to
// the monitor once. An attempt without a Pod (a refused create) reports
// nothing.
func TestKVJobEnded(t *testing.T) {
	h, kv := withKV(t, nil)
	h.run()
	cl := h.claim("app", 1)
	h.start(cl)
	h.setStatus(cl.JobID, running)
	h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
	h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
	h.waitEnd(cl.JobID)
	_, _, ended := kv.snapshot()
	if len(ended) != 1 || ended[0].job != cl.JobID || ended[0].domain != jobconfig.DomainID("coderpunch", nil) {
		t.Fatalf("JobEnded %+v", ended)
	}

	h2, kv2 := withKV(t, nil)
	refuse("pods", apierrors.NewForbidden(podsGR, "x", errors.New("denied")))(h2)
	cl2 := h2.claim("app", 1)
	h2.start(cl2)
	h2.waitEnd(cl2.JobID)
	if _, _, ended := kv2.snapshot(); len(ended) != 0 {
		t.Fatalf("JobEnded %+v for an attempt without a Pod", ended)
	}
}

// TestKVJobStartedWhileDown (Spec 6.7 cold-L1 rule step 4 and its details:
// "That first job" of step 4 is the one job that the dispatcher started for
// the domain after the cold mark; Spec 6.9 depot-kv down): a job that
// starts while depot-kv is down gets no Valkey user and no ACL SETUSER, but
// the controller reports it to the monitor (KVUsers.Started) with its trust
// domain, and the end of its Pod reports JobEnded, so a cold domain becomes
// warm. While down, the end sends no ACL DELUSER. A pool with depot.kv off
// reports nothing: the cold gate does not apply to it.
func TestKVJobStartedWhileDown(t *testing.T) {
	domain := jobconfig.DomainID("coderpunch", nil)
	h, kv := withKV(t, nil)
	kv.down = true
	h.run()
	cl := h.claim("app", 1)
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start = %v", res)
	}
	if got := kv.startedJobs(); len(got) != 1 || got[0].job != cl.JobID || got[0].domain != domain {
		t.Fatalf("Started %+v, want the job and its domain %q", got, domain)
	}
	h.setStatus(cl.JobID, running)
	h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
	h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
	h.waitEnd(cl.JobID)
	creates, deletes, ends := kv.snapshot()
	if len(creates) != 0 || len(deletes) != 0 {
		t.Fatalf("creates %+v, deletes %+v while depot-kv is down, want none", creates, deletes)
	}
	if len(ends) != 1 || ends[0].job != cl.JobID || ends[0].domain != domain {
		t.Fatalf("JobEnded %+v, want the job and its domain %q", ends, domain)
	}

	// Spec 6.3 rule 1: a pool with depot.kv off has no Valkey user and is
	// outside the cold gate; nothing is reported.
	h2, kv2 := withKV(t, nil)
	kv2.down = true
	h2.cfg.Pools[0].Depot.KV = jobconfig.KVOff
	h2.run()
	cl2 := h2.claim("app", 1)
	h2.start(cl2)
	h2.setStatus(cl2.JobID, running)
	h2.q.setResult(cl2.JobID, &queue.JobResultRow{JobID: cl2.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})
	h2.setStatus(cl2.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
	h2.waitEnd(cl2.JobID)
	if _, _, ends := kv2.snapshot(); len(ends) != 0 || len(kv2.startedJobs()) != 0 {
		t.Fatalf("Started %+v, JobEnded %+v for a pool with depot.kv off", kv2.startedJobs(), ends)
	}

	// An attempt that ends before its Pod create ran no CLI: it does not
	// make the domain warm (design choice of podEnded).
	h3, kv3 := withKV(t, nil)
	kv3.down = true
	refuse("pods", apierrors.NewForbidden(podsGR, "x", errors.New("denied")))(h3)
	cl3 := h3.claim("app", 1)
	h3.start(cl3)
	h3.waitEnd(cl3.JobID)
	if _, _, ends := kv3.snapshot(); len(ends) != 0 {
		t.Fatalf("JobEnded %+v for an attempt without a Pod", ends)
	}
}

// TestHostRuleValueGauge (Spec 10.4.5 plumbline_host_rule_value, Spec 6.7
// computed host rules; design choice M2 Q-52): the controller sets the gauge
// from the computed values of each job build; the label host is the host
// name of matchHost, and a host outside the allowed set is "other".
func TestHostRuleValueGauge(t *testing.T) {
	h := newHarness(t, nil)
	h.m.SetHostRuleHosts(metrics.HostRuleHosts(h.cfg))
	h.c.setHostRuleValues([]jobconfig.HostRuleValue{
		{Host: "api.github.com", Option: "concurrentRequestLimit", Value: 3},
		{Host: "https://github.com/", Option: "maxRequestsPerSecond", Value: 2},
		{Host: "registry.example.org", Option: "concurrentRequestLimit", Value: 5},
	})
	want := []struct {
		host, option string
		v            float64
	}{
		{"api.github.com", "concurrentRequestLimit", 3},
		{"github.com", "maxRequestsPerSecond", 2},
		{metrics.HostOther, "concurrentRequestLimit", 5},
	}
	for _, w := range want {
		if got := h.gauge("plumbline_host_rule_value", map[string]string{"host": w.host, "option": w.option}); got != w.v {
			t.Fatalf("plumbline_host_rule_value{host=%q,option=%q} = %v, want %v", w.host, w.option, got, w.v)
		}
	}
}

// gauge returns the value of the gauge series of the registry that matches
// labels, or -1.
func (h *harness) gauge(name string, labels map[string]string) float64 {
	h.t.Helper()
	mfs, err := h.reg.Gather()
	if err != nil {
		h.t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
		for _, m := range mf.Metric {
			if matchLabels(m, labels) {
				return m.GetGauge().GetValue()
			}
		}
	}
	return -1
}

// TestKVUserOfEarlierAttemptAfterOutage (Spec 6.3 "Per-job ACL user", rows
// "depot-kv down": "The end of a job sends no ACL DELUSER. The first ACL
// reconcile after the outage deletes the user." and "Pod end, ... retry";
// rule I2; review finding m2r5 E2E-R5-01) with the real depot-kv monitor:
// attempt 1 has a Valkey user and ends while depot-kv is down; attempt 2 of
// the same job is claimed while depot-kv is still down, so its Secret has no
// RENOVATE_REDIS_URL. The first good INFO read deletes plb-job-<jobId>
// (the user of attempt 1), although the job is active again, and the
// reconcile does not create it again.
func TestKVUserOfEarlierAttemptAfterOutage(t *testing.T) {
	admin := kvadmin.NewFake()
	var mon *kvadmin.Monitor
	h := newHarness(t, func(o *Options) {
		var err error
		mon, err = kvadmin.NewMonitor(kvadmin.MonitorOptions{
			Admin: admin, Active: o.Queue.(kvadmin.ActiveLister),
			JobUsers: kvadmin.SecretUsers{Kube: o.Kube,
				Access: func(queue.ActiveJob) (string, error) { return jobconfig.KVReadWrite, nil }},
			KV:  config.DepotKV{Enabled: true, JobCommands: config.DefaultJobCommands(), InfoInterval: 30 * time.Second},
			Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		})
		if err != nil {
			t.Fatal(err)
		}
		mon.ResetTerm()
		mon.MarkTermCold()
		o.KV = mon
	})
	ctx := context.Background()
	user := func(id uuid.UUID) bool { _, ok := admin.User(kvUserName(id.String())); return ok }
	mon.Tick(ctx)
	h.run()

	// Attempt 1 gets its user.
	cl := h.claim("app", 1)
	h.q.mu.Lock()
	row := *h.q.rows[cl.JobID]
	h.q.mu.Unlock()
	if res := h.start(cl); res != dispatch.StartOK {
		t.Fatalf("Start of attempt 1 = %v", res)
	}
	if !user(cl.JobID) {
		t.Fatal("attempt 1 has no Valkey user")
	}
	h.setStatus(cl.JobID, running)
	h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })

	// depot-kv goes down; attempt 1 ends with a retry: no ACL DELUSER.
	admin.SetDown(true)
	mon.Tick(ctx)
	mon.Tick(ctx)
	if !mon.Down() {
		t.Fatal("depot-kv is not down after 2 failed INFO reads")
	}
	h.setStatus(cl.JobID, ended(corev1.PodFailed, 137, "Error"))
	if _, retry := h.waitEnd(cl.JobID); retry == nil {
		t.Fatal("no retry")
	}
	h.eventually("attempt 1 is untracked", func() bool { return h.c.tracked(cl.JobID) == nil })

	// The dispatcher claims attempt 2 while depot-kv is still down.
	next := row
	next.Attempt = 2
	h.q.mu.Lock()
	h.q.rows[cl.JobID] = &next
	h.q.mu.Unlock()
	cl2 := *cl
	cl2.Attempt = 2
	if res := h.start(&cl2); res != dispatch.StartOK {
		t.Fatalf("Start of attempt 2 = %v", res)
	}
	sec, err := h.kube.CoreV1().Secrets(jobpod.Namespace).Get(ctx, jobpod.JobName(cl.JobID.String()), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := envLine(sec, "RENOVATE_REDIS_URL"); ok {
		t.Fatal("attempt 2 claimed while depot-kv is down has RENOVATE_REDIS_URL")
	}
	h.q.mu.Lock()
	state := h.q.rows[cl.JobID].State
	h.q.mu.Unlock()
	if state != model.JobStarting {
		t.Fatalf("attempt 2 row is %s, want starting", state)
	}
	if !user(cl.JobID) {
		t.Fatal("test setup: the user of attempt 1 is gone before the outage ends")
	}

	// depot-kv answers again: the first reconcile deletes the user.
	admin.SetDown(false)
	mon.Tick(ctx)
	if user(cl.JobID) {
		t.Fatal("the user of attempt 1 outlives the outage while attempt 2 runs")
	}
	mon.Tick(ctx)
	if user(cl.JobID) {
		t.Error("the reconcile created the user again for attempt 2, whose Secret has no RENOVATE_REDIS_URL")
	}
}
