package poolcheck

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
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
	"github.com/coderpunch/plumbline/internal/jobpod"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/model"
)

// gateState reads the gate config-check of the pool as the dispatcher
// does: dispatch.PGState with the checksums of the runner (Spec 4.9.2,
// Spec 5.16.7).
func (v *env) gateState(t *testing.T, r *Runner, pool string) (model.PoolCheckState, bool) {
	t.Helper()
	sum, ok := r.Checksums().Checksum(pool)
	if !ok {
		t.Fatalf("no checksum for pool %s", pool)
	}
	st, err := dispatch.PGState{Pool: v.pool}.Read(context.Background(), map[string]string{pool: sum})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := st.PoolChecks[pool]
	return s, ok
}

func sumOf(t *testing.T, r *Runner, pool string) (sum, name string) {
	t.Helper()
	sum, ok := r.Checksums().Checksum(pool)
	if !ok {
		t.Fatalf("no checksum for pool %s", pool)
	}
	name, err := jobpod.CheckName(sum)
	if err != nil {
		t.Fatal(err)
	}
	return sum, name
}

// TestCheckPassed (Spec 5.16.3 to 5.16.7, KT-02): a new checksum gets a
// pending row and a check Pod; the row is running while the Pod runs; exit
// code 0 gives passed with the termination message; the Pod and the Secret
// are deleted; the gauge and the gate follow. A restart with the same
// checksum and a passed row starts no new check (Spec 5.16.6).
func TestCheckPassed(t *testing.T) {
	v := newEnv(t)
	m := newMetrics(t)
	r := v.runner(t, baseYAML, testTimings(), m)
	sum, name := sumOf(t, r, "default")
	stop := run(t, r, v.fence)

	pod := v.waitPod(t, name)
	sec, ok := v.secret(name)
	if !ok {
		t.Fatal("no check Secret")
	}
	// Spec 5.16.4: the shape of the objects.
	if pod.Labels[jobpod.LabelKind] != jobpod.KindValidate || pod.Labels[jobpod.LabelPool] != "default" || pod.Labels[jobpod.LabelClass] != "s" {
		t.Errorf("Pod labels = %v", pod.Labels)
	}
	if pod.Annotations[jobpod.AnnotEpoch] == "" || pod.Annotations[jobpod.AnnotEpoch] != itoa(v.fence.Epoch) {
		t.Errorf("Pod epoch annotation = %q, want %d", pod.Annotations[jobpod.AnnotEpoch], v.fence.Epoch)
	}
	if len(sec.Data) != 1 || !json.Valid(sec.Data[jobpod.KeyConfig]) {
		t.Errorf("Secret keys = %v, want only a JSON %s", keys(sec.Data), jobpod.KeyConfig)
	}
	if strings.Contains(string(sec.Data[jobpod.KeyConfig]), ghcrToken) {
		t.Error("the check Secret holds a secret value (Spec 5.16.4)")
	}
	waitFor(t, "ownerReference of the Secret", func() bool {
		s, ok := v.secret(name)
		return ok && len(s.OwnerReferences) == 1 && s.OwnerReferences[0].UID == pod.UID
	})
	v.waitRow(t, "default", sum, model.PoolCheckRunning, 1)
	waitFor(t, "gauge running", func() bool { return gauge(t, m, "default", "running") == 1 })
	if s, ok := v.gateState(t, r, "default"); !ok || s.GateOpen() {
		t.Errorf("gate state = %q, %v; want running, closed", s, ok)
	}

	v.endPod(t, name, 0, "INFO: Config validated successfully")
	rv := v.waitRow(t, "default", sum, model.PoolCheckPassed, 1)
	if rv.exit == nil || *rv.exit != 0 || rv.message == nil || *rv.message != "INFO: Config validated successfully" {
		t.Errorf("row = exit %v, message %v", deref(rv.exit), rv.message)
	}
	v.waitGone(t, name)
	waitFor(t, "gauge passed", func() bool { return gauge(t, m, "default", "passed") == 1 })
	for _, s := range []string{"pending", "running", "failed", "error"} {
		if g := gauge(t, m, "default", s); g != 0 {
			t.Errorf("gauge %s = %v, want 0", s, g)
		}
	}
	if s, ok := v.gateState(t, r, "default"); !ok || !s.GateOpen() {
		t.Errorf("gate state = %q, %v; want passed, open", s, ok)
	}
	// The pool canary is independent: its check runs on its own.
	_, canary := sumOf(t, r, "canary")
	v.waitPod(t, canary)
	if err := stop(); err != nil {
		t.Fatalf("Run = %v", err)
	}

	// Spec 5.16.6: a restart with the same checksum and a passed row.
	r2 := v.runner(t, baseYAML, testTimings(), nil)
	run(t, r2, v.newLease(t))
	stays(t, 300*time.Millisecond, "the passed row", func() bool {
		_, exists := v.pod(name)
		rv, _ := v.row(t, "default", sum)
		return !exists && rv.state == model.PoolCheckPassed && rv.attempts == 1
	})
}

// TestCheckFailed (Spec 5.16.5, Spec 5.16.6): exit code 1 gives failed with
// the output of the validator; failed gets no retry, also after a restart.
func TestCheckFailed(t *testing.T) {
	v := newEnv(t)
	m := newMetrics(t)
	r := v.runner(t, baseYAML, testTimings(), m)
	sum, name := sumOf(t, r, "default")
	stop := run(t, r, v.fence)
	v.waitPod(t, name)
	v.waitRow(t, "default", sum, model.PoolCheckRunning, 1)
	v.endPod(t, name, 1, "ERROR: Found errors in configuration")
	rv := v.waitRow(t, "default", sum, model.PoolCheckFailed, 1)
	if rv.exit == nil || *rv.exit != 1 || rv.message == nil || *rv.message != "ERROR: Found errors in configuration" {
		t.Errorf("row = exit %v, message %v", deref(rv.exit), rv.message)
	}
	v.waitGone(t, name)
	waitFor(t, "gauge failed", func() bool { return gauge(t, m, "default", "failed") == 1 })
	if s, _ := v.gateState(t, r, "default"); s.GateOpen() {
		t.Error("gate open after failed")
	}
	noNewCheck := func() bool {
		_, exists := v.pod(name)
		rv, _ := v.row(t, "default", sum)
		return !exists && rv.state == model.PoolCheckFailed && rv.attempts == 1
	}
	stays(t, 300*time.Millisecond, "the failed row", noNewCheck)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	run(t, v.runner(t, baseYAML, testTimings(), nil), v.newLease(t))
	stays(t, 300*time.Millisecond, "the failed row after a restart", noNewCheck)
}

// TestCheckErrorEnds checks the rows of Spec 5.16.5 that give error, each
// with its message; the gate stays closed.
func TestCheckErrorEnds(t *testing.T) {
	tests := []struct {
		name    string
		end     func(v *env, t *testing.T, pod string)
		exit    *int
		message string
	}{
		{"exit code 80", func(v *env, t *testing.T, pod string) { v.endPod(t, pod, 80, "plumbline-job: bad mode") }, intp(80), "plumbline-job: bad mode"},
		{"exit code 99", func(v *env, t *testing.T, pod string) { v.endPod(t, pod, 99, "unexpected error") }, intp(99), "unexpected error"},
		{"exit code 137 without a message", func(v *env, t *testing.T, pod string) {
			v.setStatus(t, pod, corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{Name: jobpod.ContainerName,
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}}}}})
		}, intp(137), "OOMKilled"},
		{"DeadlineExceeded", func(v *env, t *testing.T, pod string) {
			v.setStatus(t, pod, corev1.PodStatus{Phase: corev1.PodFailed, Reason: "DeadlineExceeded",
				Message: "Pod was active on the node longer than the specified deadline"})
		}, nil, "DeadlineExceeded: Pod was active on the node longer than the specified deadline"},
		{"eviction", func(v *env, t *testing.T, pod string) {
			v.setStatus(t, pod, corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"})
		}, nil, "Evicted"},
		{"deleted Pod", func(v *env, t *testing.T, pod string) {
			if err := v.client.CoreV1().Pods(jobpod.Namespace).Delete(context.Background(), pod, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}, nil, msgPodDeleted},
		{"not Running within maxPending", func(v *env, t *testing.T, pod string) {
			v.setStatus(t, pod, corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled,
				Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available"}}})
		}, nil, "Unschedulable: 0/3 nodes are available"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := newEnv(t)
			cfg, b := loadConfig(t, baseYAML, baseFiles())
			cfg.Limits.MaxPending = 300 * time.Millisecond
			tm := testTimings()
			tm.Retries = []time.Duration{} // no retry: the first result stays
			r := v.runnerFor(t, cfg, b, tm, nil)
			sum, name := sumOf(t, r, "default")
			run(t, r, v.fence)
			v.waitPod(t, name)
			v.waitRow(t, "default", sum, model.PoolCheckRunning, 1)
			if tt.name != "not Running within maxPending" {
				v.setStatus(t, name, corev1.PodStatus{Phase: corev1.PodRunning})
			}
			tt.end(v, t, name)
			rv := v.waitRow(t, "default", sum, model.PoolCheckError, 1)
			if !sameExit(rv.exit, tt.exit) || rv.message == nil || *rv.message != tt.message {
				t.Errorf("row = exit %v, message %v; want exit %v, message %q", deref(rv.exit), str(rv.message), deref(tt.exit), tt.message)
			}
			v.waitGone(t, name)
			if s, _ := v.gateState(t, r, "default"); s.GateOpen() {
				t.Error("gate open after error")
			}
		})
	}
}

// TestCheckErrorRetries (Spec 5.16.6): error gets three retries, each a new
// Pod with the same name; then the state stays error. A leader change
// continues the retries from attempts; the next start of the controller
// sets pending and attempts = 0 and starts the check again.
func TestCheckErrorRetries(t *testing.T) {
	v := newEnv(t)
	r := v.runner(t, baseYAML, testTimings(), nil)
	sum, name := sumOf(t, r, "default")
	stop := run(t, r, v.fence)
	for attempt := 1; attempt <= 2; attempt++ {
		v.waitRow(t, "default", sum, model.PoolCheckRunning, attempt)
		v.waitPod(t, name)
		v.endPod(t, name, 99, "boom")
		v.waitRow(t, "default", sum, model.PoolCheckError, attempt)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	// A leader change in the same process is not a start: attempts go on.
	stop = run(t, r, v.newLease(t))
	for attempt := 3; attempt <= 4; attempt++ {
		v.waitRow(t, "default", sum, model.PoolCheckRunning, attempt)
		v.waitPod(t, name)
		v.endPod(t, name, 99, "boom")
		v.waitRow(t, "default", sum, model.PoolCheckError, attempt)
	}
	v.waitGone(t, name)
	stays(t, 300*time.Millisecond, "the error row after the third retry", func() bool {
		_, exists := v.pod(name)
		rv, _ := v.row(t, "default", sum)
		return !exists && rv.state == model.PoolCheckError && rv.attempts == 4
	})
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// Another leader change: still no retry.
	stop = run(t, r, v.newLease(t))
	stays(t, 200*time.Millisecond, "the error row after a leader change", func() bool {
		_, exists := v.pod(name)
		return !exists
	})
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	// Spec 5.16.3: the next start of the controller (a new process).
	run(t, v.runner(t, baseYAML, testTimings(), nil), v.newLease(t))
	v.waitRow(t, "default", sum, model.PoolCheckRunning, 1)
	v.waitPod(t, name)
	v.endPod(t, name, 0, "ok")
	v.waitRow(t, "default", sum, model.PoolCheckPassed, 1)
}

// TestStandbyTakeIsNoStart (Spec 5.16.6: "A leader change is not a start.
// The new leader reads the rows and continues the retries of an error row
// from its attempts value"; "A replica counts as started at its process
// start"): a replica that started before the row went to error and then
// takes the lease keeps the row error with its attempts. As in the
// controller, the standby makes its Runner (New) only at its first lease
// take, after the error; its process start is earlier.
func TestStandbyTakeIsNoStart(t *testing.T) {
	v := newEnv(t)
	tm := testTimings()
	tm.Retries = []time.Duration{} // no retry: the error row stays
	processStart := time.Now()     // the standby process starts and waits for the lease
	leaderRunner := v.runner(t, baseYAML, tm, nil)
	sum, name := sumOf(t, leaderRunner, "default")
	stop := run(t, leaderRunner, v.fence)
	v.waitRow(t, "default", sum, model.PoolCheckRunning, 1)
	v.waitPod(t, name)
	v.endPod(t, name, 99, "boom")
	v.waitRow(t, "default", sum, model.PoolCheckError, 1)
	v.waitGone(t, name)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// The leader ends; the standby takes the lease and makes its Runner
	// now. Its first term is no start.
	cfg, b := loadConfig(t, baseYAML, baseFiles())
	standby, err := New(Options{Config: cfg, Builder: b, Platform: checkPlatform(), Client: v.client, Fencer: v.fencer,
		Images: images(nil), Log: quiet(), Timings: tm, ProcessStart: processStart})
	if err != nil {
		t.Fatal(err)
	}
	run(t, standby, v.newLease(t))
	stays(t, 300*time.Millisecond, "the error row after the take of the standby", func() bool {
		_, exists := v.pod(name)
		rv, _ := v.row(t, "default", sum)
		return !exists && rv.state == model.PoolCheckError && rv.attempts == 1
	})
}

// TestCreateRefused checks the table "Create failure of the Secret or the
// Pod" of Spec 5.16.5: the row stays pending with attempts 0, the Secret is
// deleted, and the controller tries again after 30 s (initial). An
// admission denial also counts create-failed. At a retry, the row stays
// error with its attempts.
func TestCreateRefused(t *testing.T) {
	tests := []struct {
		name        string
		kind        string // the refused object: pods or secrets
		err         func(kind, name string) error
		createCount float64
	}{
		{"quota refuses the Pod", "pods", quotaErr, 0},
		{"API server not available", "pods", func(kind, name string) error {
			return apierrors.NewInternalError(errors.New("etcdserver: request timed out"))
		}, 0},
		{"too many requests", "secrets", func(kind, name string) error { return apierrors.NewTooManyRequests("slow down", 1) }, 0},
		{"admission denial", "pods", func(kind, name string) error {
			return apierrors.NewForbidden(schema.GroupResource{Resource: kind}, name,
				errors.New("ValidatingAdmissionPolicy 'plumbline-job-pods' denied request"))
		}, 1},
		{"object not valid", "pods", func(kind, name string) error {
			return apierrors.NewInvalid(schema.GroupKind{Kind: "Pod"}, name, nil)
		}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := newEnv(t)
			m := newMetrics(t)
			v.refuseCreates(func(kind, name string) error {
				if kind == tt.kind {
					return tt.err(kind, name)
				}
				return nil
			})
			r := v.runner(t, baseYAML, testTimings(), m)
			sum, name := sumOf(t, r, "default")
			run(t, r, v.fence)
			v.waitRow(t, "default", sum, model.PoolCheckPending, 0)
			// Several create tries (CreateRetry is 60 ms) leave no Pod, and
			// the Secret of a try is deleted again.
			stays(t, 300*time.Millisecond, "the pending row", func() bool {
				rv, _ := v.row(t, "default", sum)
				_, p := v.pod(name)
				return rv.state == model.PoolCheckPending && rv.attempts == 0 && !p
			})
			waitFor(t, "delete of the Secret", func() bool { _, s := v.secret(name); return !s })
			if got := counter(t, m, "default", "create-failed"); (got > 0) != (tt.createCount > 0) {
				t.Errorf("create-failed = %v, want counted %v", got, tt.createCount > 0)
			}
			if gauge(t, m, "default", "pending") != 1 {
				t.Error("gauge pending is not 1")
			}
			// Spec 10.4.5 plumbline_kube_requests_total: "Kubernetes API
			// calls of the controller" include the calls of the runner.
			var st apierrors.APIStatus
			if !errors.As(tt.err(tt.kind, name), &st) {
				t.Fatal("the refusal has no status")
			}
			code := strconv.Itoa(int(st.Status().Code))
			if got := kubeRequests(t, m, "create", tt.kind, code); got < 1 {
				t.Errorf("kube_requests_total{create,%s,%s} = %v, want the refused creates", tt.kind, code, got)
			}
			v.refuseCreates(nil)
			v.waitRow(t, "default", sum, model.PoolCheckRunning, 1)
			v.waitPod(t, name)
		})
	}

	t.Run("at a retry the row stays error", func(t *testing.T) {
		v := newEnv(t)
		r := v.runner(t, baseYAML, testTimings(), nil)
		sum, name := sumOf(t, r, "default")
		run(t, r, v.fence)
		v.waitPod(t, name)
		v.waitRow(t, "default", sum, model.PoolCheckRunning, 1)
		v.refuseCreates(func(kind, name string) error {
			if kind == "pods" {
				return quotaErr(kind, name)
			}
			return nil
		})
		v.endPod(t, name, 99, "boom")
		v.waitRow(t, "default", sum, model.PoolCheckError, 1)
		stays(t, 300*time.Millisecond, "the error row", func() bool {
			rv, _ := v.row(t, "default", sum)
			return rv.state == model.PoolCheckError && rv.attempts == 1
		})
		v.refuseCreates(nil)
		v.waitRow(t, "default", sum, model.PoolCheckRunning, 2)
	})
}

// TestChecksumChange (Spec 5.16.2, Spec 5.16.3): a new configuration gives
// a new checksum at the next start; it gets its own row and check, and the
// gate reads the row of the current checksum only. The runner deletes the
// row of the old checksum (D-4), so a return to the old configuration needs
// a new check.
func TestChecksumChange(t *testing.T) {
	v := newEnv(t)
	r1 := v.runner(t, baseYAML, testTimings(), nil)
	oldSum, oldName := sumOf(t, r1, "default")
	stop := run(t, r1, v.fence)
	v.waitPod(t, oldName)
	v.endPod(t, oldName, 0, "ok")
	v.waitRow(t, "default", oldSum, model.PoolCheckPassed, 1)
	v.waitGone(t, oldName)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	r2 := v.runner(t, changedYAML, testTimings(), nil)
	newSum, newName := sumOf(t, r2, "default")
	if newSum == oldSum || newName == oldName {
		t.Fatal("the new layer did not change the checksum")
	}
	if cs, _ := sumOf(t, r2, "canary"); cs != func() string { s, _ := sumOf(t, r1, "canary"); return s }() {
		t.Error("the checksum of the pool canary changed")
	}
	stop = run(t, r2, v.newLease(t))
	v.waitRow(t, "default", newSum, model.PoolCheckRunning, 1)
	v.waitPod(t, newName)
	if s, _ := v.gateState(t, r2, "default"); s.GateOpen() {
		t.Error("gate open with a passed row of the old checksum")
	}
	v.waitNoRow(t, "default", oldSum) // D-4: the row of the old checksum goes
	v.endPod(t, newName, 1, "invalid")
	v.waitRow(t, "default", newSum, model.PoolCheckFailed, 1)
	v.waitGone(t, newName)
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	// Back to the old configuration: its row is gone, so a new check runs,
	// and the failed row of the other checksum goes.
	r3 := v.runner(t, baseYAML, testTimings(), nil)
	run(t, r3, v.newLease(t))
	v.waitRow(t, "default", oldSum, model.PoolCheckRunning, 1)
	if s, _ := v.gateState(t, r3, "default"); s.GateOpen() {
		t.Errorf("gate state = %q, want closed until the new check passed", s)
	}
	v.waitNoRow(t, "default", newSum)
	v.endPod(t, oldName, 0, "ok")
	v.waitRow(t, "default", oldSum, model.PoolCheckPassed, 1)
	if s, _ := v.gateState(t, r3, "default"); !s.GateOpen() {
		t.Errorf("gate state = %q, want passed", s)
	}
}

// TestPruneRows is D-4 (Spec 5.16.3): the runner deletes, in its fenced
// loop, each row whose checksum is not the current checksum of its pool and
// each row of a pool that the configuration does not have, once no check
// Pod of that row runs. The rows of the current checksums stay.
func TestPruneRows(t *testing.T) {
	v := newEnv(t)
	r := v.runner(t, baseYAML, testTimings(), nil)
	defSum, defName := sumOf(t, r, "default")
	canSum, _ := sumOf(t, r, "canary")
	oldPassed, oldFailed, oldError := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	gonePool := strings.Repeat("d", 64)
	v.db.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state, attempts, finished_at) VALUES
  ('default', $1, 'passed', 1, now()), ('default', $2, 'failed', 1, now()), ('canary', $3, 'error', 3, now()),
  ('removed', $4, 'passed', 1, now()), ('default', $5, 'passed', 1, now()), ('canary', $6, 'failed', 1, now())`,
		oldPassed, oldFailed, oldError, gonePool, defSum, canSum)

	run(t, r, v.fence)
	for _, k := range []struct{ pool, sum string }{
		{"default", oldPassed}, {"default", oldFailed}, {"canary", oldError}, {"removed", gonePool},
	} {
		v.waitNoRow(t, k.pool, k.sum)
	}
	// The rows of the current checksums stay; passed and failed start no check.
	stays(t, 200*time.Millisecond, "the current rows stay", func() bool {
		d, okD := v.row(t, "default", defSum)
		c, okC := v.row(t, "canary", canSum)
		_, pod := v.pod(defName)
		return okD && okC && d.state == model.PoolCheckPassed && c.state == model.PoolCheckFailed && !pod
	})
}

// TestPruneWaitsForThePod is D-4 (Spec 5.16.3): a row of an old checksum
// whose check Pod still exists stays until the Pod is gone.
func TestPruneWaitsForThePod(t *testing.T) {
	v := newEnv(t)
	r := v.runner(t, baseYAML, testTimings(), nil)
	oldSum := strings.Repeat("a", 64)
	oldName, _ := jobpod.CheckName(oldSum)
	v.db.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state, attempts, started_at)
VALUES ('default', $1, 'running', 1, now())`, oldSum)
	p, err := jobpod.BuildCheckPod(jobpod.CheckPod{Pool: "default", Checksum: oldSum, Epoch: 1, Image: testImage,
		SizeS: r.cfg.Limits.Classes["s"], TerminationGrace: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.client.CoreV1().Pods(jobpod.Namespace).Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	v.setStatus(t, oldName, corev1.PodStatus{Phase: corev1.PodRunning})
	blockDelete := v.blockPodDelete(oldName)

	run(t, r, v.fence)
	stays(t, 200*time.Millisecond, "the running row of the old checksum stays", func() bool {
		rv, ok := v.row(t, "default", oldSum)
		return ok && rv.state == model.PoolCheckRunning
	})
	v.endPod(t, oldName, 99, "boom")
	v.waitRow(t, "default", oldSum, model.PoolCheckError, 1)
	stays(t, 200*time.Millisecond, "the row stays while its Pod exists", func() bool {
		_, ok := v.row(t, "default", oldSum)
		_, pod := v.pod(oldName)
		return ok && pod
	})
	blockDelete.Store(false)
	v.waitGone(t, oldName)
	v.waitNoRow(t, "default", oldSum)
}

// TestRebuild is D-5 (Spec 5.16.2, Spec 5.16.3): a new bot identity gives
// new checksums in the same term. The dispatcher reads the new checksum, its
// gate waits for a check of it, and the loop runs the start table for it;
// the row of the old checksum goes (D-4). The same identity changes nothing.
func TestRebuild(t *testing.T) {
	v := newEnv(t)
	r := v.runner(t, baseYAML, testTimings(), nil)
	oldSum, oldName := sumOf(t, r, "default")
	run(t, r, v.fence)
	v.waitPod(t, oldName)
	v.endPod(t, oldName, 0, "ok")
	v.waitRow(t, "default", oldSum, model.PoolCheckPassed, 1)
	v.waitGone(t, oldName)
	if s, _ := v.gateState(t, r, "default"); !s.GateOpen() {
		t.Fatalf("gate state = %q, want passed", s)
	}

	if r.Rebuild(checkPlatform()) {
		t.Error("Rebuild with the same bot identity reported a change")
	}
	if s, _ := sumOf(t, r, "default"); s != oldSum {
		t.Error("the checksum changed without a new bot identity")
	}

	plat := checkPlatform()
	plat.GitAuthor = "coderpunch-plumbline[bot] <4242+coderpunch-plumbline[bot]@users.noreply.github.com>"
	if !r.Rebuild(plat) {
		t.Fatal("Rebuild with a new bot user ID reported no change")
	}
	newSum, newName := sumOf(t, r, "default")
	if newSum == oldSum {
		t.Fatal("the bot user ID is not part of the checksum")
	}
	if s, _ := v.gateState(t, r, "default"); s.GateOpen() {
		t.Error("gate open for the new checksum before its check")
	}
	v.waitRow(t, "default", newSum, model.PoolCheckRunning, 1)
	v.waitPod(t, newName)
	v.waitNoRow(t, "default", oldSum)
	v.endPod(t, newName, 0, "ok")
	v.waitRow(t, "default", newSum, model.PoolCheckPassed, 1)
	if s, _ := v.gateState(t, r, "default"); !s.GateOpen() {
		t.Errorf("gate state = %q, want passed", s)
	}
}

// TestAdoption checks the adoption table of Spec 5.16.6 at a lease take.
func TestAdoption(t *testing.T) {
	v := newEnv(t)
	tm := testTimings()
	tm.Retries = []time.Duration{}
	r := v.runner(t, baseYAML, tm, nil)
	defSum, defName := sumOf(t, r, "default")
	canSum, canName := sumOf(t, r, "canary")
	ctx := context.Background()

	// Rows of an old leader: default running with its Pod, canary running
	// without a Pod.
	v.db.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state, attempts, started_at)
VALUES ('default', $1, 'running', 1, now()), ('canary', $2, 'running', 1, now())`, defSum, canSum)
	mkPod := func(pool, sum string) *corev1.Pod {
		p, err := jobpod.BuildCheckPod(jobpod.CheckPod{Pool: pool, Checksum: sum, Epoch: 1, Image: testImage,
			SizeS: r.cfg.Limits.Classes["s"], TerminationGrace: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		p, err = v.client.CoreV1().Pods(jobpod.Namespace).Create(ctx, p, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	mkSecret := func(pool, sum string) {
		s, err := jobpod.BuildCheckSecret(jobpod.CheckSecret{Pool: pool, Checksum: sum, Config: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.client.CoreV1().Secrets(jobpod.Namespace).Create(ctx, s, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	adopted := mkPod("default", defSum)
	mkSecret("default", defSum) // the old leader stopped before the owner patch
	v.setStatus(t, defName, corev1.PodStatus{Phase: corev1.PodRunning})
	orphanSum := strings.Repeat("f", 64)
	orphanName, _ := jobpod.CheckName(orphanSum)
	mkPod("default", orphanSum) // a check Pod without a running row
	mkSecret("default", orphanSum)
	loneSum := strings.Repeat("e", 64)
	loneName, _ := jobpod.CheckName(loneSum)
	mkSecret("canary", loneSum) // a check Secret without a Pod

	run(t, r, v.fence)
	// A Pod without a running row and a Secret without a Pod are deleted.
	v.waitGone(t, orphanName)
	v.waitGone(t, loneName)
	// A running row without a Pod: error "pod lost" (no retry in this test).
	rv := v.waitRow(t, "canary", canSum, model.PoolCheckError, 1)
	if rv.message == nil || *rv.message != msgPodLost || rv.exit != nil {
		t.Errorf("canary row = exit %v, message %v; want pod lost", deref(rv.exit), str(rv.message))
	}
	stays(t, 100*time.Millisecond, "no retry", func() bool { _, ok := v.pod(canName); return !ok })
	// The adopted Pod is watched: no new create, the owner patch is added,
	// and its end gives the result.
	waitFor(t, "owner patch of the adopted Secret", func() bool {
		s, ok := v.secret(defName)
		return ok && len(s.OwnerReferences) == 1 && s.OwnerReferences[0].UID == adopted.UID
	})
	if p, _ := v.pod(defName); p.UID != adopted.UID {
		t.Fatal("the adopted Pod was replaced")
	}
	v.endPod(t, defName, 0, "ok")
	v.waitRow(t, "default", defSum, model.PoolCheckPassed, 1)
	v.waitGone(t, defName)
}

// TestAdoptionOfAnOldChecksum (Spec 5.16.6, Spec 5.16.1): a running row of
// another checksum with its Pod is watched to its end, without a retry, and
// the check of the current checksum waits for it: at most one check runs at
// a time for each pool. Once its Pod is gone, the row goes (D-4).
func TestAdoptionOfAnOldChecksum(t *testing.T) {
	v := newEnv(t)
	r := v.runner(t, baseYAML, testTimings(), nil)
	curSum, curName := sumOf(t, r, "default")
	oldSum := strings.Repeat("a", 64)
	oldName, _ := jobpod.CheckName(oldSum)
	v.db.Exec(`INSERT INTO plumbline.pool_check (pool, config_checksum, state, attempts, started_at)
VALUES ('default', $1, 'running', 1, now())`, oldSum)
	p, err := jobpod.BuildCheckPod(jobpod.CheckPod{Pool: "default", Checksum: oldSum, Epoch: 1, Image: testImage,
		SizeS: r.cfg.Limits.Classes["s"], TerminationGrace: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.client.CoreV1().Pods(jobpod.Namespace).Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	v.setStatus(t, oldName, corev1.PodStatus{Phase: corev1.PodRunning})
	// The delete of the old Pod waits, so the test sees the result row.
	blockDelete := v.blockPodDelete(oldName)

	run(t, r, v.fence)
	stays(t, 300*time.Millisecond, "no second check of the pool", func() bool { _, ok := v.pod(curName); return !ok })
	v.endPod(t, oldName, 99, "boom")
	v.waitRow(t, "default", oldSum, model.PoolCheckError, 1)
	stays(t, 200*time.Millisecond, "no check while the old Pod exists", func() bool { _, ok := v.pod(curName); return !ok })
	blockDelete.Store(false)
	v.waitGone(t, oldName)
	v.waitRow(t, "default", curSum, model.PoolCheckRunning, 1)
	v.waitPod(t, curName)
	v.waitNoRow(t, "default", oldSum)
	stays(t, 200*time.Millisecond, "no retry of the old checksum", func() bool {
		_, row := v.row(t, "default", oldSum)
		_, ok := v.pod(oldName)
		return !row && !ok
	})
}

// TestStaleFence (Spec 3.4.3, Spec 5.10.5): with a fence that failed, Run
// returns leader.ErrNotLeader and creates nothing; a lease lost in the term
// stops the runner at the next write, and the row stays for the adoption.
func TestStaleFence(t *testing.T) {
	v := newEnv(t)
	r := v.runner(t, baseYAML, testTimings(), nil)
	sum, name := sumOf(t, r, "default")
	stale := v.fence
	stale.Epoch--
	err := r.Run(context.Background(), stale)
	if !errors.Is(err, leader.ErrNotLeader) {
		t.Fatalf("Run with a stale fence = %v, want ErrNotLeader", err)
	}
	if _, ok := v.pod(name); ok {
		t.Error("a Pod was created with a stale fence")
	}
	if _, ok := v.row(t, "default", sum); ok {
		t.Error("a row was written with a stale fence")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx, v.fence) }()
	v.waitRow(t, "default", sum, model.PoolCheckRunning, 1)
	v.waitPod(t, name)
	v.db.ExpireLease(leader.LeaseController)
	v.endPod(t, name, 0, "ok")
	select {
	case err := <-done:
		if !errors.Is(err, leader.ErrNotLeader) {
			t.Fatalf("Run after the lease loss = %v, want ErrNotLeader", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not stop after the lease loss")
	}
	if rv, _ := v.row(t, "default", sum); rv.state != model.PoolCheckRunning {
		t.Errorf("row = %s, want running (the next leader adopts the Pod)", rv.state)
	}

	// The next leader adopts the ended Pod and writes its result.
	run(t, r, v.newLease(t))
	v.waitRow(t, "default", sum, model.PoolCheckPassed, 1)
}

// TestLeaseMargin (Spec 5.10.5): no Pod create while the lease is not valid
// with the margin of 5 s.
func TestLeaseMargin(t *testing.T) {
	v := newEnv(t)
	cfg, b := loadConfig(t, baseYAML, baseFiles())
	lease := &fakeLease{}
	r, err := New(Options{Config: cfg, Builder: b, Platform: checkPlatform(), Client: v.client, Fencer: v.fencer,
		Images: images(nil), Lease: lease, Log: quiet(), Timings: testTimings()})
	if err != nil {
		t.Fatal(err)
	}
	_, name := sumOf(t, r, "default")
	run(t, r, v.fence)
	stays(t, 200*time.Millisecond, "no create", func() bool { _, ok := v.pod(name); return !ok })
	lease.valid.Store(true)
	v.waitPod(t, name)
}

// TestLeaseMarginBeforePodCreate (Spec 5.10.5): the lease is checked again
// after the Secret create, just before the Pod create. When the margin is
// gone, no Pod is created and the Secret is deleted; the check runs once
// the lease is valid again.
func TestLeaseMarginBeforePodCreate(t *testing.T) {
	v := newEnv(t)
	cfg, b := loadConfig(t, baseYAML, baseFiles())
	lease := &fakeLease{}
	lease.valid.Store(true)
	var secretCreates atomic.Int32
	var renewFails atomic.Bool
	renewFails.Store(true)
	v.client.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		secretCreates.Add(1)
		if renewFails.Load() {
			lease.valid.Store(false) // the lease renew fails while the create is slow
		}
		return false, nil, nil
	})
	r, err := New(Options{Config: cfg, Builder: b, Platform: checkPlatform(), Client: v.client, Fencer: v.fencer,
		Images: images(nil), Lease: lease, Log: quiet(), Timings: testTimings()})
	if err != nil {
		t.Fatal(err)
	}
	sum, name := sumOf(t, r, "default")
	run(t, r, v.fence)
	waitFor(t, "the Secret create", func() bool { return secretCreates.Load() > 0 })
	v.waitGone(t, name)
	stays(t, 200*time.Millisecond, "no Pod create", func() bool {
		_, ok := v.pod(name)
		return !ok
	})
	if rv, ok := v.row(t, "default", sum); ok && rv.state != model.PoolCheckPending {
		t.Fatalf("row state %s, want pending", rv.state)
	}
	renewFails.Store(false)
	lease.valid.Store(true)
	v.waitPod(t, name)
}

// TestImageRefused (Spec 5.16.2): a pool whose image does not pass the
// image check gets no configuration check and no row.
func TestImageRefused(t *testing.T) {
	v := newEnv(t)
	cfg, b := loadConfig(t, baseYAML, baseFiles())
	r, err := New(Options{Config: cfg, Builder: b, Platform: checkPlatform(), Client: v.client, Fencer: v.fencer,
		Images: images{"canary": true}, Log: quiet(), Timings: testTimings()})
	if err != nil {
		t.Fatal(err)
	}
	defSum, defName := sumOf(t, r, "default")
	_, canName := sumOf(t, r, "canary")
	run(t, r, v.fence)
	v.waitPod(t, canName)
	stays(t, 200*time.Millisecond, "no check of the pool default", func() bool {
		_, ok := v.pod(defName)
		_, row := v.row(t, "default", defSum)
		return !ok && !row
	})
}

type fakeLease struct{ valid atomic.Bool }

func (l *fakeLease) ValidFor(margin time.Duration) bool {
	return margin == leader.CreateMargin && l.valid.Load()
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func str(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
