package lifecycle

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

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
			jobpod.LabelTenant: "coderpunch", jobpod.LabelPool: "default",
		}},
		Data: map[string][]byte{
			jobconfig.KeyConfig: []byte(`{"token":"ghs_old_` + id[:4] + `","endpoint":"https://api.github.com/",` +
				`"repositories":["coderpunch/job"],"hostRules":[` +
				`{"hostType":"github","matchHost":"https://api.github.com/repos/coderpunch/renovate-config/","token":"ghs_oldpreset_` + id[:4] + `"},` +
				`{"matchHost":"ghcr.io","token":"not-a-github-token"}]}`),
			jobconfig.KeyRedact:      []byte("ghs_old_" + id[:4] + "\nghs_oldpreset_" + id[:4] + "\n"),
			jobconfig.KeyPresetToken: []byte("ghs_oldpreset_" + id[:4]),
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
	// The loose Secret goes in the last loop of adopt, after the orphan Pod.
	for _, name := range []string{orphan.Name, jobpod.JobName(lost.JobID.String()), jobpod.JobName(loose)} {
		h.eventually("Secret "+name+" is gone", func() bool {
			_, err := h.kube.CoreV1().Secrets(jobpod.Namespace).Get(context.Background(), name, metav1.GetOptions{})
			return err != nil
		})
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

// TestAdoptionSecret (Spec 5.10.6): what the adoption takes from a job Secret
// beside its values. The tokens end with the time of the row, because a revoke
// in the background stops then (Spec 5.5.3). A Secret that has its Pod as owner
// gets no patch. A Secret with an owner and without a Pod goes with its owner.
// A Secret with the name of another object is not a job Secret.
func TestAdoptionSecret(t *testing.T) {
	h := newHarness(t, nil)
	row := h.addRow("app", model.JobRunning, 1)
	end := time.Now().Add(20 * time.Minute)
	h.q.mu.Lock()
	h.q.rows[row.JobID].TokenExpiresAt = &end
	h.q.mu.Unlock()
	pod := adoptablePod(t, h, row)
	running(pod)
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	other := oldSecret(id, nil)
	other.Name = "plumbline-job-other"
	h.create(pod, oldSecret(row.JobID.String(), pod), oldSecret(id, pod), other)
	h.run()
	select {
	case <-h.c.Adopted(h.f.Epoch):
	case <-time.After(5 * time.Second):
		t.Fatal("no adoption")
	}
	js := h.c.tracked(row.JobID)
	js.mu.Lock()
	tokens := slices.Clone(js.tokens)
	js.mu.Unlock()
	if len(tokens) != 2 || !tokens[0].ExpiresAt.Equal(end) || !tokens[1].ExpiresAt.Equal(end) {
		t.Errorf("tokens %+v, want 2 that end at %s", tokens, end)
	}
	for _, a := range h.kube.Actions() {
		if v := a.GetVerb(); v == "patch" || v == "delete" {
			t.Errorf("the adoption sent %s %s", v, a.GetResource().Resource)
		}
	}
	if r := h.iss.revokedTokens(); len(r) != 0 {
		t.Errorf("revoked tokens %v", r)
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

// TestAdoptionPresetTokenAfterConfigChange (Spec 5.5.8, Spec 5.10.6): the
// preset token comes from the Secret key preset-token, not from the
// configuration. A configuration change that removed all preset names of
// the tenant after the start does not hide it: adoption revokes it. A
// tenant host rule of the preset form is never sent to the revoke.
func TestAdoptionPresetTokenAfterConfigChange(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.Config.Tenants[0].PresetRepositories = nil })
	lost := h.addRow("lost", model.JobRunning, 1)
	id := lost.JobID.String()
	sec := oldSecret(id, nil)
	sec.Data[jobconfig.KeyConfig] = []byte(`{"token":"ghs_old","hostRules":[` +
		`{"hostType":"github","matchHost":"https://api.github.com/repos/coderpunch/tools/","token":"tenant-static-token"},` +
		`{"hostType":"github","matchHost":"https://api.github.com/repos/coderpunch/renovate-config/","token":"ghs_oldpreset"}]}`)
	sec.Data[jobconfig.KeyPresetToken] = []byte("ghs_oldpreset")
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

// TestSecretTokensPresetKey (Spec 5.2.5, Spec 5.5.8; Spec 5.10.6: "The
// tokens" are the job token and the preset token): the job token is the key
// token of config.json, the preset token is the Secret key preset-token. No
// host rule of config.json is taken, so a tenant credential never goes to
// the revoke of the job endpoint.
func TestSecretTokensPresetKey(t *testing.T) {
	const cfg = `{"token":"ghs_job","hostRules":[` +
		`{"hostType":"github","matchHost":"https://api.github.com/repos/a/b/","token":"tenant-pat"},` +
		`{"hostType":"github","matchHost":"https://api.github.com/repos/c/d/","token":"ghs_preset"}]}`
	cases := []struct {
		name string
		data map[string][]byte
		want []string
	}{
		{"no key preset-token", map[string][]byte{jobconfig.KeyConfig: []byte(cfg)}, []string{"ghs_job"}},
		{"key preset-token", map[string][]byte{jobconfig.KeyConfig: []byte(cfg), jobconfig.KeyPresetToken: []byte("ghs_preset")}, []string{"ghs_job", "ghs_preset"}},
		{"empty key preset-token", map[string][]byte{jobconfig.KeyConfig: []byte(cfg), jobconfig.KeyPresetToken: nil}, []string{"ghs_job"}},
		{"config.json not JSON", map[string][]byte{jobconfig.KeyConfig: []byte("{"), jobconfig.KeyPresetToken: []byte("ghs_preset")}, []string{"ghs_preset"}},
		{"preset token equals the job token", map[string][]byte{jobconfig.KeyConfig: []byte(cfg), jobconfig.KeyPresetToken: []byte("ghs_job")}, []string{"ghs_job"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			toks, _ := secretTokens(&corev1.Secret{Data: tc.data})
			for _, tk := range toks {
				got = append(got, tk.Value)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("tokens %v, want %v", got, tc.want)
			}
		})
	}
}

// TestOrphanSecretPresetKey (Spec 5.5.8, Spec 5.10.6 orphan rows): an
// orphan Pod and an orphan Secret have no row. Adoption revokes the job
// token of config.json and the preset token of the key preset-token; a
// tenant credential of the preset form is not sent to the revoke.
func TestOrphanSecretPresetKey(t *testing.T) {
	h := newHarness(t, nil)
	orphan := adoptablePod(t, h, queue.ActiveJob{JobID: [16]byte{7, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
		TenantID: "coderpunch", Pool: "default", RepoFullName: "coderpunch/gone", Attempt: 1})
	loose := "1f8fad5b-d9cb-469f-a165-70867728950e"
	for _, sec := range []*corev1.Secret{oldSecret(orphan.Labels[jobpod.LabelJob], orphan), oldSecret(loose, nil)} {
		sec.Data[jobconfig.KeyConfig] = []byte(`{"token":"ghs_job_` + sec.Labels[jobpod.LabelJob][:4] + `",` +
			`"endpoint":"https://api.github.com/","repositories":["coderpunch/gone"],"hostRules":[` +
			`{"hostType":"github","matchHost":"https://api.github.com/repos/coderpunch/tools/","token":"tenant-pat"},` +
			`{"hostType":"github","matchHost":"https://api.github.com/repos/coderpunch/renovate-config/","token":"ghs_preset_` +
			sec.Labels[jobpod.LabelJob][:4] + `"}]}`)
		sec.Data[jobconfig.KeyPresetToken] = []byte("ghs_preset_" + sec.Labels[jobpod.LabelJob][:4])
		h.create(sec)
	}
	h.create(orphan)
	h.run()
	for _, id := range []string{orphan.Labels[jobpod.LabelJob], loose} {
		for _, tok := range []string{"ghs_job_" + id[:4], "ghs_preset_" + id[:4]} {
			h.eventually("revoke of "+tok, func() bool { return slices.Contains(h.iss.revokedTokens(), tok) })
		}
	}
	if slices.Contains(h.iss.revokedTokens(), "tenant-pat") {
		t.Fatal("a tenant credential was sent to the revoke")
	}
}

// TestAdoptionPodChangeBeforeReserve (Spec 5.10.6 table row 3, Spec 3.4.6,
// Spec 5.5.3): a Pod change that the watch delivers after the Pod List of
// the adoption and before the job is tracked is not lost. The container end
// finalizes the job and revokes its tokens at once; a delete of the Pod by
// another client ends the job with rule 5. The change lands while adopt
// lists the Secrets, that is after its Pod List.
func TestAdoptionPodChangeBeforeReserve(t *testing.T) {
	podsGVR := corev1.SchemeGroupVersion.WithResource("pods")
	cases := []struct {
		name    string
		change  func(h *harness, p *corev1.Pod) error
		outcome model.Outcome
	}{
		{"container ended", func(h *harness, p *corev1.Pod) error {
			p = p.DeepCopy()
			ended(corev1.PodSucceeded, 0, "Completed")(p)
			return h.kube.Tracker().Update(podsGVR, p, p.Namespace)
		}, model.OutcomeSuccess},
		{"Pod deleted by another client", func(h *harness, p *corev1.Pod) error {
			return h.kube.Tracker().Delete(podsGVR, p.Namespace, p.Name)
		}, model.OutcomeInfraFailure},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			a := h.addRow("b", model.JobRunning, 1)
			started := time.Now().Add(-time.Minute)
			h.q.mu.Lock()
			h.q.rows[a.JobID].StartedAt = &started
			h.q.mu.Unlock()
			p := adoptablePod(t, h, a)
			running(p)
			h.create(p, oldSecret(a.JobID.String(), p))
			h.q.setResult(a.JobID, &queue.JobResultRow{JobID: a.JobID, Attempt: 1, CLIStatus: "activated", CLIResult: "done", ReportPresent: true})

			var once sync.Once
			h.kube.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
				once.Do(func() {
					if err := tc.change(h, p); err != nil {
						t.Error(err)
					}
					// The informer delivers the change while the job is not
					// tracked yet.
					time.Sleep(200 * time.Millisecond)
				})
				return false, nil, nil
			})
			h.run()

			fin, retry := h.waitEnd(a.JobID)
			got := model.Outcome("")
			if fin != nil {
				got = fin.Outcome
			} else if retry != nil {
				got = retry.Final.Outcome
			}
			if got != tc.outcome {
				t.Fatalf("outcome %q, want %q (final %+v, retry %+v)", got, tc.outcome, fin, retry)
			}
			id := a.JobID.String()
			revoked := h.iss.revokedTokens()
			for _, tok := range []string{"ghs_old_" + id[:4], "ghs_oldpreset_" + id[:4]} {
				if !slices.Contains(revoked, tok) {
					t.Fatalf("token %s not revoked; revoked %v", tok, revoked)
				}
			}
		})
	}
}
