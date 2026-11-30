package lifecycle

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/google/uuid"
)

// TestConcludeRevokesWhenFinishingFails (Spec 5.5.3: "Revoke at the
// container end"; Spec 5.1.5 step 12; Spec 4.9.6: active jobs continue while
// PostgreSQL is down): the write finishing of an attempt end fails with a
// database error that is no fence failure. The controller still revokes the
// job token and the preset token at once; it does not wait for a later
// adoption, which needs the database too.
func TestConcludeRevokesWhenFinishingFails(t *testing.T) {
	cases := []struct {
		name string
		// do makes the end of the attempt and returns the job and its two tokens.
		do func(h *harness) (uuid.UUID, []string)
	}{
		{"container ended", func(h *harness) (uuid.UUID, []string) {
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.q.mu.Lock()
			h.q.finishingErrs = []error{errBoom}
			h.q.mu.Unlock()
			h.setStatus(cl.JobID, ended(corev1.PodSucceeded, 0, "Completed"))
			return cl.JobID, []string{"ghs_jobtoken0001", "ghs_preset0002"}
		}},
		{"another client deleted the Pod", func(h *harness) (uuid.UUID, []string) {
			cl := h.claim("app", 1)
			h.start(cl)
			h.setStatus(cl.JobID, running)
			h.eventually("running", func() bool { return len(h.q.snapshot().running) == 1 })
			h.q.mu.Lock()
			h.q.finishingErrs = []error{errBoom}
			h.q.mu.Unlock()
			if err := h.kube.CoreV1().Pods(jobpod.Namespace).Delete(context.Background(), podName(cl.JobID), metav1.DeleteOptions{}); err != nil {
				h.t.Fatal(err)
			}
			return cl.JobID, []string{"ghs_jobtoken0001", "ghs_preset0002"}
		}},
		{"adopted row without a Pod", func(h *harness) (uuid.UUID, []string) {
			a := h.addRow("lost", model.JobRunning, 1)
			id := a.JobID.String()
			h.create(oldSecret(id, nil))
			h.q.finishingErrs = []error{errBoom}
			h.run()
			return a.JobID, []string{"ghs_old_" + id[:4], "ghs_oldpreset_" + id[:4]}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil) // Resync is one hour: no second adoption repairs the revoke
			if tc.name != "adopted row without a Pod" {
				h.run()
				h.waitAdopted() // the first adoption ran before the job starts
			}
			_, want := tc.do(h)
			h.eventually("the revoke of both tokens", func() bool {
				got := h.iss.revokedTokens()
				return slices.Contains(got, want[0]) && slices.Contains(got, want[1])
			})
		})
	}
}

// waitAdopted waits for the first adoption of the running term.
func (h *harness) waitAdopted() {
	h.t.Helper()
	select {
	case <-h.c.Adopted(h.f.Epoch):
	case <-time.After(5 * time.Second):
		h.t.Fatal("timeout: the first adoption")
	}
}
