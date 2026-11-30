package lifecycle

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
)

// oldSecret is the Secret of an old leader with its two tokens.
func oldSecret(id string, owner *corev1.Pod) *corev1.Secret {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: jobpod.JobName(id), Namespace: jobpod.Namespace, Labels: map[string]string{
			jobpod.LabelName: jobpod.NameValue, jobpod.LabelKind: jobpod.KindJob, jobpod.LabelJob: id,
		}},
		Data: map[string][]byte{
			jobconfig.KeyConfig: []byte(`{"token":"ghs_old_` + id[:4] + `","hostRules":[` +
				`{"hostType":"github","matchHost":"https://api.github.com/repos/coderpunch/renovate-config/","token":"ghs_oldpreset_` + id[:4] + `"},` +
				`{"matchHost":"ghcr.io","token":"not-a-github-token"}]}`),
			jobconfig.KeyRedact: []byte("ghs_old_" + id[:4] + "\n"),
		},
	}
	if owner != nil {
		s.OwnerReferences = []metav1.OwnerReference{jobpod.OwnerReference(owner)}
	}
	return s
}

func (h *harness) create(objs ...any) {
	h.t.Helper()
	ctx := context.Background()
	for _, o := range objs {
		var err error
		switch v := o.(type) {
		case *corev1.Pod:
			_, err = h.kube.CoreV1().Pods(jobpod.Namespace).Create(ctx, v, metav1.CreateOptions{})
		case *corev1.Secret:
			_, err = h.kube.CoreV1().Secrets(jobpod.Namespace).Create(ctx, v, metav1.CreateOptions{})
		}
		if err != nil {
			h.t.Fatal(err)
		}
	}
}

// TestAdoption covers the table of Spec 5.10.6 (U-14) at the lease take.
func TestAdoption(t *testing.T) {
	h := newHarness(t, nil)

	// Pod and a claimed row, Pod not ended, Secret without an owner: adopt,
	// patch the ownerReference, write starting from the objects.
	claimed := h.addRow("claimed", model.JobClaimed, 1)
	cPod := adoptablePod(t, h, claimed)
	h.create(cPod, oldSecret(claimed.JobID.String(), nil))

	// Pod and a running row, Pod ended: finalize.
	done := h.addRow("done", model.JobRunning, 1)
	dPod := adoptablePod(t, h, done)
	ended(corev1.PodSucceeded, 0, "Completed")(dPod)
	h.create(dPod, oldSecret(done.JobID.String(), dPod))
	h.q.setResult(done.JobID, &queue.JobResultRow{JobID: done.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})

	// Pod without an active row: revoke from the Secret, delete both.
	orphan := adoptablePod(t, h, queue.ActiveJob{JobID: [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		TenantID: "coderpunch", Pool: "default", RepoFullName: "coderpunch/gone", Attempt: 1})
	h.create(orphan, oldSecret(orphan.Labels[jobpod.LabelJob], orphan))

	// Running row without a Pod, Secret exists: revoke, delete, infra-failure, retry.
	lost := h.addRow("lost", model.JobRunning, 1)
	h.create(oldSecret(lost.JobID.String(), nil))

	// Claimed row without a Pod: infra-failure, retry.
	cnp := h.addRow("nopod", model.JobClaimed, 1)

	// Secret without an owner and without a Pod or row: revoke, delete.
	loose := "0f8fad5b-d9cb-469f-a165-70867728950e"
	h.create(oldSecret(loose, nil))

	// A configuration check Pod is not a job (label kind=validate).
	check := adoptablePod(t, h, queue.ActiveJob{JobID: [16]byte{9}, TenantID: "coderpunch", Pool: "default",
		RepoFullName: "coderpunch/x", Attempt: 1})
	check.Name, check.Labels[jobpod.LabelKind] = "plumbline-validate-0123456789abcdef", jobpod.KindValidate
	h.create(check)

	h.run()

	h.eventually("the claimed row is starting", func() bool { return len(h.q.snapshot().starting) == 1 })
	st := h.q.snapshot().starting[0]
	if st.JobID != claimed.JobID || st.PodName != cPod.Name || st.RenovateVersion != "45.3.2" || st.SizeClass != model.SizeM ||
		time.Until(st.TokenExpiresAt) < 59*time.Minute {
		t.Fatalf("starting at adoption %+v", st)
	}
	if s := h.secret(claimed.JobID); len(s.OwnerReferences) != 1 || s.OwnerReferences[0].UID != cPod.UID {
		t.Fatalf("owner of the adopted Secret %v", s.OwnerReferences)
	}
	if h.c.tracked(claimed.JobID) == nil {
		t.Fatal("the adopted claimed job is not watched")
	}

	fin, _ := h.waitEnd(done.JobID)
	if fin.Outcome != model.OutcomeSuccess {
		t.Fatalf("ended Pod: final %+v", fin)
	}
	_, retry := h.waitEnd(lost.JobID)
	if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure {
		t.Fatalf("row without a Pod: retry %+v", retry)
	}
	_, retry = h.waitEnd(cnp.JobID)
	if retry == nil || retry.Final.Outcome != model.OutcomeInfraFailure {
		t.Fatalf("claimed row without a Pod: retry %+v", retry)
	}
	h.eventually("the orphan Pod is gone", func() bool {
		_, err := h.kube.CoreV1().Pods(jobpod.Namespace).Get(context.Background(), orphan.Name, metav1.GetOptions{})
		return err != nil
	})
	for _, name := range []string{orphan.Name, jobpod.JobName(lost.JobID.String()), jobpod.JobName(loose)} {
		if _, err := h.kube.CoreV1().Secrets(jobpod.Namespace).Get(context.Background(), name, metav1.GetOptions{}); err == nil {
			t.Fatalf("Secret %s remains", name)
		}
	}
	if _, err := h.kube.CoreV1().Pods(jobpod.Namespace).Get(context.Background(), check.Name, metav1.GetOptions{}); err != nil {
		t.Fatal("adoption touched a configuration check Pod")
	}
	revoked := h.iss.revokedTokens()
	for _, id := range []string{orphan.Labels[jobpod.LabelJob], lost.JobID.String(), loose, done.JobID.String()} {
		for _, tok := range []string{"ghs_old_" + id[:4], "ghs_oldpreset_" + id[:4]} {
			if !slices.Contains(revoked, tok) {
				t.Fatalf("token %s not revoked; revoked %v", tok, revoked)
			}
		}
	}
	if slices.Contains(revoked, "not-a-github-token") {
		t.Fatal("a tenant host rule was taken for a preset token")
	}
	if err := h.c.Adopt(context.Background(), h.f.Epoch+1); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Adopt with another epoch = %v", err)
	}
	// A second adoption in the same term leaves the tracked jobs alone.
	if err := h.c.Adopt(context.Background(), h.f.Epoch); err != nil {
		t.Fatal(err)
	}
	if n := len(h.q.snapshot().starting); n != 1 {
		t.Fatalf("%d starting writes after the second adoption", n)
	}
}

// TestLauncherInterface: Launch, Cancel and Finalize of Spec 5.1.7.
func TestLauncherInterface(t *testing.T) {
	h := newHarness(t, nil)
	h.run()
	a := h.addRow("app", model.JobClaimed, 1)
	job := ClaimedJob{
		ID: a.JobID.String(), Epoch: h.f.Epoch, Tenant: a.TenantID, Pool: "default", SizeClass: "m",
		Repository: a.RepoFullName, InstallationID: a.InstallationID, Reason: a.Reason, Attempt: 1,
		RepoID: a.RepoID, OrgID: a.OrgID, Priority: a.Priority, TimeoutMinutes: 30,
	}
	if err := h.c.Launch(context.Background(), ClaimedJob{ID: job.ID, Epoch: 99}); !errors.Is(err, queue.ErrNotLeader) {
		t.Fatalf("Launch with another epoch = %v", err)
	}
	if err := h.c.Launch(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if _, err := h.c.Finalize(context.Background(), job.ID); !errors.Is(err, ErrNotEnded) {
		t.Fatalf("Finalize of a running job = %v", err)
	}
	if err := h.c.Cancel(context.Background(), job.ID, CancelByUser); err != nil {
		t.Fatal(err)
	}
	fin, _ := h.waitEnd(a.JobID)
	if fin.Outcome != model.OutcomeCancelled {
		t.Fatalf("final %+v", fin)
	}
	if err := h.c.Cancel(context.Background(), job.ID, CancelByUser); !errors.Is(err, ErrUnknownJob) {
		t.Fatalf("Cancel of an ended job = %v", err)
	}
}

// TestAdoptedSignal is Spec 10.1.1 rule 7: the channel of Adopted closes
// after the first adoption of the term (with the claimed row already
// marked starting), so the wiring can start dispatch after it.
func TestAdoptedSignal(t *testing.T) {
	h := newHarness(t, nil)
	claimed := h.addRow("claimed", model.JobClaimed, 1)
	h.create(adoptablePod(t, h, claimed), oldSecret(claimed.JobID.String(), nil))
	ch := h.c.Adopted(h.f.Epoch)
	select {
	case <-ch:
		t.Fatal("Adopted closed before Run")
	default:
	}
	h.run()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("Adopted did not close after the first adoption")
	}
	if s := h.q.snapshot(); len(s.starting) != 1 {
		t.Fatalf("starting writes %d at the signal, want the adoption of the claimed row first", len(s.starting))
	}
	if other := h.c.Adopted(h.f.Epoch + 1); func() bool {
		select {
		case <-other:
			return true
		default:
			return false
		}
	}() {
		t.Fatal("Adopted of another epoch is closed")
	}
}

// TestAdoptionPresetTokenAfterTenantRule (Spec 5.5.8, Spec 5.10.6):
// adoption reads the preset token from the host rules of the preset form.
// A tenant host rule of the same form placed before the preset rule is not
// taken for the preset token: the minted preset token is revoked, and the
// tenant credential is not sent to the revoke.
func TestAdoptionPresetTokenAfterTenantRule(t *testing.T) {
	h := newHarness(t, nil)
	lost := h.addRow("lost", model.JobRunning, 1)
	id := lost.JobID.String()
	sec := oldSecret(id, nil)
	sec.Data[jobconfig.KeyConfig] = []byte(`{"token":"ghs_old","hostRules":[` +
		`{"hostType":"github","matchHost":"https://api.github.com/repos/coderpunch/tools/","token":"tenant-static-token"},` +
		`{"hostType":"github","matchHost":"https://api.github.com/repos/coderpunch/renovate-config/","token":"ghs_oldpreset"}]}`)
	h.create(sec)
	h.run()
	_, retry := h.waitEnd(lost.JobID)
	if retry == nil {
		t.Fatal("no retry for the row without a Pod")
	}
	revoked := h.iss.revokedTokens()
	for _, tok := range []string{"ghs_old", "ghs_oldpreset"} {
		if !slices.Contains(revoked, tok) {
			t.Fatalf("token %s not revoked; revoked %d tokens", tok, len(revoked))
		}
	}
	if slices.Contains(revoked, "tenant-static-token") {
		t.Fatal("a tenant host rule was taken for the preset token")
	}
}

// TestSecretTokensFallback (Spec 5.5.8): without the preset repositories of
// the tenant (an orphan Secret), adoption revokes the token of each host
// rule of the preset form, so the preset token is never skipped.
func TestSecretTokensFallback(t *testing.T) {
	sec := &corev1.Secret{Data: map[string][]byte{jobconfig.KeyConfig: []byte(`{"token":"ghs_job","hostRules":[` +
		`{"hostType":"github","matchHost":"https://api.github.com/repos/a/b/","token":"t1"},` +
		`{"hostType":"github","matchHost":"https://api.github.com/repos/c/d/","token":"ghs_preset"},` +
		`{"hostType":"github","matchHost":"https://api.github.com/repos/e/f/","token":"ghs_preset"},` +
		`{"matchHost":"ghcr.io","token":"x"}]}`)}}
	var got []string
	toks, _ := secretTokens(sec, nil, nil)
	for _, tk := range toks {
		got = append(got, tk.Value)
	}
	if want := []string{"ghs_job", "t1", "ghs_preset"}; !slices.Equal(got, want) {
		t.Fatalf("tokens %v, want %v", got, want)
	}
	got = nil
	toks, _ = secretTokens(sec, nil, []string{"c/d", "e/f"})
	for _, tk := range toks {
		got = append(got, tk.Value)
	}
	if want := []string{"ghs_job", "ghs_preset"}; !slices.Equal(got, want) {
		t.Fatalf("tokens with the preset repositories %v, want %v", got, want)
	}
}
