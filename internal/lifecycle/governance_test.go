package lifecycle

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/coderpunch/plumbline/internal/queue"
)

// govCall is one call of fakeGov.
type govCall struct {
	method        string // before, after, hold, job, drop
	job           uuid.UUID
	org, inst     int64
	cliResult     string
	podAtCall     bool // the job Pod existed at the call
	secretAtCall  bool // the job Secret existed at the call
	revokedAtCall int  // tokens revoked before the call
	endAtCall     bool // the finalize or the retry of the job was written at the call
}

// fakeGov is the rate part of the lifecycle (lifecycle.Governance).
type fakeGov struct {
	mu    sync.Mutex
	h     *harness
	calls []govCall
}

func (g *fakeGov) record(c govCall) {
	if c.job != uuid.Nil {
		c.podAtCall = g.h.pod(c.job) != nil
		c.secretAtCall = g.h.secret(c.job) != nil
	}
	c.revokedAtCall = len(g.h.iss.revokedTokens())
	if c.job != uuid.Nil {
		qs := g.h.q.snapshot()
		for _, f := range qs.finals {
			c.endAtCall = c.endAtCall || f.JobID == c.job
		}
		for _, r := range qs.retries {
			c.endAtCall = c.endAtCall || r.Final.JobID == c.job
		}
	}
	g.mu.Lock()
	g.calls = append(g.calls, c)
	g.mu.Unlock()
}

func (g *fakeGov) SecondaryHold(_ context.Context, id uuid.UUID, org int64, cli string) {
	g.record(govCall{method: "hold", job: id, org: org, cliResult: cli})
}

func (g *fakeGov) AfterJob(id uuid.UUID, org, inst int64) {
	g.record(govCall{method: "job", job: id, org: org, inst: inst})
}

func (g *fakeGov) BeforePod(_ context.Context, id uuid.UUID, org, inst int64) {
	g.record(govCall{method: "before", job: id, org: org, inst: inst})
}

func (g *fakeGov) AfterPod(_ context.Context, id uuid.UUID, org, inst int64) {
	g.record(govCall{method: "after", job: id, org: org, inst: inst})
}

func (g *fakeGov) DropBefore(id uuid.UUID) {
	g.record(govCall{method: "drop", job: id})
}

func (g *fakeGov) snapshot() []govCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls)
}

func withGov(t *testing.T) (*harness, *fakeGov) {
	t.Helper()
	g := &fakeGov{}
	h := newHarness(t, func(o *Options) { o.Governance = g })
	g.h = h
	return h, g
}

func methods(calls []govCall) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.method)
	}
	return out
}

// TestGovernanceHooks (Spec 6.7 "After each job end", Spec 6.7 Secondary
// limits, Spec 6.10 step 2 measurePerJob; design choices M2 Q-57 and Q-59):
// the controller calls BeforePod after the Secret create and before the Pod
// create, AfterPod after the container end and after the revoke,
// SecondaryHold with job_result.cli_result before the finalize or the retry
// that frees the slot of the job (Spec 6.7 Secondary limits: no claim of
// the organization between the job end and the hold), and AfterJob once
// after the conclude of each attempt with the organization and the
// installation. The governor decides what the calls do (the switches of
// Spec 6.7).
func TestGovernanceHooks(t *testing.T) {
	cases := []struct {
		name    string
		exit    int32
		phase   corev1.PodPhase
		cli     string
		attempt bool // a retry follows
	}{
		{"secondary limit", 0, corev1.PodSucceeded, "rate-limit-exceeded", false},
		{"done", 0, corev1.PodSucceeded, "done", false},
		{"infra-failure with retry, no result", 137, corev1.PodFailed, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, g := withGov(t)
			h.run()
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			if c.cli != "" {
				h.q.setResult(cl.JobID, &queue.JobResultRow{JobID: cl.JobID, Attempt: 1, CLIStatus: "activated",
					CLIResult: c.cli, ReportPresent: true})
			}
			h.setStatus(cl.JobID, ended(c.phase, c.exit, "Completed"))
			_, retry := h.waitEnd(cl.JobID)
			if (retry != nil) != c.attempt {
				t.Fatalf("retry %+v", retry)
			}
			h.eventually("AfterJob", func() bool { return len(g.snapshot()) == 4 })
			calls := g.snapshot()
			if got := methods(calls); !slices.Equal(got, []string{"before", "after", "hold", "job"}) {
				t.Fatalf("calls %v", got)
			}
			b, a, hd, j := calls[0], calls[1], calls[2], calls[3]
			if b.job != cl.JobID || b.org != 7 || b.inst != 1001 || !b.secretAtCall || b.podAtCall {
				t.Fatalf("BeforePod %+v: want the Secret and no Pod at the call", b)
			}
			if a.job != cl.JobID || a.org != 7 || a.inst != 1001 || a.revokedAtCall != 2 {
				t.Fatalf("AfterPod %+v: want it after the revoke", a)
			}
			if hd.job != cl.JobID || hd.org != 7 || hd.cliResult != c.cli || hd.endAtCall {
				t.Fatalf("SecondaryHold %+v, want the job and cli_result %q before the finalize or the retry", hd, c.cli)
			}
			if j.job != cl.JobID || j.org != 7 || j.inst != 1001 || !j.endAtCall {
				t.Fatalf("AfterJob %+v, want the job after the finalize or the retry", j)
			}
		})
	}
}

// TestGovernanceNoPod (Spec 6.7, Spec 6.10 step 2 "A job attempt without a
// Pod gets no line", design choice of podEnded): an attempt whose Pod
// create was refused gets AfterJob (a job end) but no AfterPod; a release
// (no end of an attempt, Spec 5.1.5) gets neither. Each attempt that read
// the snapshot before the Pod and ends without a Pod drops that snapshot
// (DropBefore) once, so that a later attempt of the same job never measures
// against it (M2 Q-57).
func TestGovernanceNoPod(t *testing.T) {
	h, g := withGov(t)
	refuse("pods", apierrors.NewForbidden(podsGR, "x", errors.New("denied")))(h)
	cl := h.claim("app", 1)
	h.start(cl)
	h.waitEnd(cl.JobID)
	if got := methods(g.snapshot()); !slices.Equal(got, []string{"before", "drop", "hold", "job"}) {
		t.Fatalf("calls %v, want BeforePod, DropBefore, SecondaryHold and AfterJob", got)
	}

	h2, g2 := withGov(t)
	refuse("pods", apierrors.NewForbidden(podsGR, "x", errors.New("exceeded quota: plumbline-jobs")))(h2)
	cl2 := h2.claim("app", 1)
	h2.start(cl2)
	if got := methods(g2.snapshot()); !slices.Equal(got, []string{"before", "drop"}) {
		t.Fatalf("calls %v after a release, want BeforePod and DropBefore only", got)
	}

	// Spec 5.10.5: the lease check after BeforePod fails; the claim is
	// released without a Pod.
	g3 := &fakeGov{}
	var checks atomic.Int32
	h3 := newHarness(t, func(o *Options) {
		o.Governance = g3
		o.LeaseValid = func(time.Duration) bool { return checks.Add(1) <= 2 } // valid at the start and before the Secret
	})
	g3.h = h3
	cl3 := h3.claim("app", 1)
	if _, err := h3.c.Start(context.Background(), h3.f, cl3, "default"); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Start at the lease end: %v, want ErrNotLeader", err)
	}
	if got := methods(g3.snapshot()); !slices.Equal(got, []string{"before", "drop"}) {
		t.Fatalf("calls %v after a release at the lease end, want BeforePod and DropBefore", got)
	}
	for _, c := range g3.snapshot() {
		if c.job != cl3.JobID {
			t.Fatalf("call %+v for another job", c)
		}
	}
}
