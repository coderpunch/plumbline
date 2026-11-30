package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"syscall"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/coderpunch/plumbline/internal/config"
)

var podsGR = schema.GroupResource{Resource: "pods"}

// TestKubeAPIGateTiming: the gate kube-api closes after 3 failed calls in
// a row, sends one probe each 10 s while closed and opens after one good
// probe (Spec 4.9.2, ADR-026, R-02). Fake clock.
func TestKubeAPIGateTiming(t *testing.T) {
	clock := newFakeClock()
	g := NewKubeAPIGate(clock)
	g.Failed()
	g.Failed()
	g.Observe(nil) // an answer ends the row of failures
	g.Failed()
	g.Failed()
	if !g.Open() {
		t.Fatal("closed after 2 failures in a row")
	}
	g.Observe(apierrors.NewServiceUnavailable("down"))
	if g.Open() {
		t.Fatal("open after 3 failures in a row")
	}
	g.Observe(nil) // only a probe opens the gate
	if g.Open() {
		t.Fatal("an answer opened the gate")
	}
	probes := 0
	good := func(context.Context) error { probes++; return nil }
	bad := func(context.Context) error { probes++; return syscall.ECONNREFUSED }
	if g.Probe(context.Background(), good) || probes != 0 {
		t.Fatal("probe before 10 s")
	}
	clock.Advance(KubeAPIProbeEvery - time.Second)
	if g.ProbeDue() {
		t.Fatal("probe due after 9 s")
	}
	clock.Advance(time.Second)
	if g.Probe(context.Background(), bad) || g.Open() || probes != 1 {
		t.Fatal("a failed probe opened the gate")
	}
	if g.Probe(context.Background(), good) || probes != 1 {
		t.Fatal("second probe within 10 s of the first")
	}
	clock.Advance(KubeAPIProbeEvery)
	if !g.Probe(context.Background(), good) || !g.Open() || probes != 2 {
		t.Fatal("a good probe did not open the gate")
	}
	// After the open, the row of failures starts again at 0.
	g.Failed()
	g.Failed()
	if !g.Open() {
		t.Fatal("closed after 2 failures after the open")
	}
	// An open gate sends no probe.
	clock.Advance(time.Minute)
	if g.ProbeDue() {
		t.Fatal("probe due while open")
	}
	// A probe that the server answers with 403 is good (design choice).
	for range 3 {
		g.Failed()
	}
	clock.Advance(KubeAPIProbeEvery)
	if !g.Probe(context.Background(), func(context.Context) error { return apierrors.NewForbidden(podsGR, "x", errors.New("rbac")) }) {
		t.Fatal("a 403 probe did not open the gate")
	}
}

// TestKubeAPIGateLocalCancel (Spec 4.9.2: "A failed call is a timeout, a
// connection error, or an answer 429 or 5xx"): a call that this process
// cancels itself (client-go returns *url.Error with context.Canceled) is no
// failed call and no answer. It neither counts towards the close nor ends
// the row of failures, and a cancelled probe does not open the gate.
func TestKubeAPIGateLocalCancel(t *testing.T) {
	cancelled := &url.Error{Op: "Get", URL: "https://10.0.0.1/api/v1/namespaces/plumbline-jobs/pods/x", Err: context.Canceled}
	if !IsAPIUnavailable(cancelled) {
		t.Fatal("the create classification changed: a cancelled create stays createAPI (release)")
	}
	clock := newFakeClock()
	g := NewKubeAPIGate(clock)
	for range 5 {
		g.Observe(cancelled)
	}
	if !g.Open() {
		t.Fatal("local cancels closed the gate")
	}
	g.Failed()
	g.Failed()
	g.Observe(cancelled) // not an answer: the row of failures goes on
	g.Failed()
	if g.Open() {
		t.Fatal("a local cancel ended the row of failures")
	}
	clock.Advance(KubeAPIProbeEvery)
	if g.Probe(context.Background(), func(context.Context) error { return cancelled }) || g.Open() {
		t.Fatal("a cancelled probe opened the gate")
	}
	clock.Advance(KubeAPIProbeEvery)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if g.Probe(ctx, func(context.Context) error { return nil }) || g.Open() {
		t.Fatal("a probe of an ended context opened the gate")
	}
	clock.Advance(KubeAPIProbeEvery)
	if !g.Probe(context.Background(), func(context.Context) error { return nil }) {
		t.Fatal("a good probe did not open the gate")
	}
}

// TestQuotaGateTiming: the gate quota closes at a refusal and opens when the
// status shows room for a Pod of each class in use and 30 s passed after
// the last refusal (Spec 4.9.2, ADR-026, R-02). Fake clock.
func TestQuotaGateTiming(t *testing.T) {
	clock := newFakeClock()
	g := NewQuotaGate(clock)
	m := mustNeeds(t, "m")
	l := mustNeeds(t, "l")
	room := quotaWithFree(t, 2)
	if !g.Open() || !g.Allows(nil, m) {
		t.Fatal("a new gate is not open")
	}
	g.Refused()
	if g.Open() {
		t.Fatal("open after a refusal")
	}
	g.Update(room, []corev1.ResourceList{m})
	if g.Open() {
		t.Fatal("open at once after the refusal")
	}
	clock.Advance(QuotaHoldAfterRefusal - time.Second)
	g.Update(room, []corev1.ResourceList{m})
	if g.Open() {
		t.Fatal("open after 29 s")
	}
	clock.Advance(time.Second)
	g.Update(quotaWithFree(t, 0), []corev1.ResourceList{m})
	if g.Open() {
		t.Fatal("open without room")
	}
	g.Update(nil, []corev1.ResourceList{m})
	if g.Open() {
		t.Fatal("open without a status")
	}
	// Room for m but not for l: classes in use m and l keep it closed.
	one := quotaWithFree(t, 1)
	g.Update(one, []corev1.ResourceList{m, l})
	if g.Open() {
		t.Fatal("open without room for the class l")
	}
	if !g.Allows(one, m) || g.Allows(one, l) || g.Allows(nil, m) {
		t.Fatal("Allows does not follow hard - used while closed")
	}
	g.Update(room, []corev1.ResourceList{m, l})
	if !g.Open() {
		t.Fatal("not open with room for m and l after 30 s")
	}
	// A new refusal restarts the 30 s.
	g.Refused()
	clock.Advance(10 * time.Second)
	g.Update(room, []corev1.ResourceList{m})
	if g.Open() {
		t.Fatal("open 10 s after a second refusal")
	}
}

func mustNeeds(t *testing.T, class string) corev1.ResourceList {
	t.Helper()
	n, err := PodNeeds(config.DefaultClasses()[class], DefaultOverhead())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPodNeeds: the Pod of each class with the overhead, as in the table of
// Spec 5.6.2, and the quota of Spec 5.12.3 holds exactly 6 Pods of class m.
func TestPodNeeds(t *testing.T) {
	cases := []struct {
		class                       string
		cpuReq, cpuLim, mem, ephLim string
	}{
		{"s", "1", "1500m", "3712Mi", "8Gi"},
		{"m", "1", "2500m", "4736Mi", "12Gi"},
		{"l", "1", "2500m", "8832Mi", "24Gi"},
	}
	for _, tc := range cases {
		n := mustNeeds(t, tc.class)
		for name, want := range map[corev1.ResourceName]string{
			corev1.ResourceRequestsCPU: tc.cpuReq, corev1.ResourceLimitsCPU: tc.cpuLim,
			corev1.ResourceRequestsMemory: tc.mem, corev1.ResourceLimitsMemory: tc.mem,
			corev1.ResourceLimitsEphemeralStorage: tc.ephLim, corev1.ResourceRequestsEphemeralStorage: "2Gi",
			corev1.ResourcePods: "1",
		} {
			got := n[name]
			if got.Cmp(resource.MustParse(want)) != 0 {
				t.Errorf("class %s %s = %s, want %s", tc.class, name, got.String(), want)
			}
		}
	}
	m := mustNeeds(t, "m")
	if !Fits(quotaWithFree(t, 6), m) {
		t.Error("an empty quota does not fit one m")
	}
	full := quotaWithFree(t, 6)
	for name := range full.Status.Used {
		u := full.Status.Used[name]
		for range 6 {
			u.Add(m[name])
		}
		full.Status.Used[name] = u
	}
	if Fits(full, m) {
		t.Error("the quota fits a seventh m")
	}
	// pods counts too: the last free Pod slot.
	q := quotaWithFree(t, 6)
	q.Status.Used[corev1.ResourcePods] = resource.MustParse("8")
	if Fits(q, m) {
		t.Error("fits without a free Pod")
	}
	// A resource of the quota that a job does not use does not limit it.
	q = quotaWithFree(t, 6)
	q.Status.Hard[corev1.ResourceServices] = resource.MustParse("0")
	if !Fits(q, m) {
		t.Error("services limits the job")
	}
	if _, err := PodNeeds(config.SizeClass{CPURequest: "x"}, DefaultOverhead()); err == nil {
		t.Error("PodNeeds accepts a bad quantity")
	}
}

// TestErrorClasses: the three create cases of Spec 5.1.5 (ADR-026).
func TestErrorClasses(t *testing.T) {
	quota := apierrors.NewForbidden(podsGR, "plumbline-job-x",
		errors.New(`exceeded quota: plumbline-jobs, requested: limits.memory=4736Mi`))
	cases := []struct {
		name        string
		err         error
		unavailable bool
		quota       bool
	}{
		{"nil", nil, false, false},
		{"timeout", context.DeadlineExceeded, true, false},
		{"connection refused", &url.Error{Op: "Post", URL: "https://api", Err: syscall.ECONNREFUSED}, true, false},
		{"net error", &net.OpError{Op: "dial", Err: errors.New("no route")}, true, false},
		{"429", apierrors.NewTooManyRequests("slow down", 1), true, false},
		{"500", apierrors.NewInternalError(errors.New("etcd")), true, false},
		{"503", apierrors.NewServiceUnavailable("down"), true, false},
		{"504", apierrors.NewTimeoutError("timeout", 1), true, false},
		{"quota 403", quota, false, true},
		{"wrapped quota", fmt.Errorf("create pod: %w", quota), false, true},
		{"admission 403", apierrors.NewForbidden(podsGR, "x", errors.New("denied by policy")), false, false},
		{"422", apierrors.NewInvalid(schema.GroupKind{Kind: "Pod"}, "x", nil), false, false},
		{"409", apierrors.NewAlreadyExists(podsGR, "x"), false, false},
	}
	for _, tc := range cases {
		if got := IsAPIUnavailable(tc.err); got != tc.unavailable {
			t.Errorf("%s: IsAPIUnavailable = %v", tc.name, got)
		}
		if got := IsQuotaRefusal(tc.err); got != tc.quota {
			t.Errorf("%s: IsQuotaRefusal = %v", tc.name, got)
		}
	}
}

// TestStartResultLabels: the result label of plumbline_dispatch_total for
// each start result (Spec 10.4.5). A job that ended before a create
// (StartEnded) is not create-failed, so it fires no
// PlumblineJobPodCreateDenied (Spec 10.5).
func TestStartResultLabels(t *testing.T) {
	for r, want := range map[StartResult]string{
		StartOK: "pod-created", StartReleasedQuota: "released", StartReleasedAPI: "released", StartFailed: "create-failed",
		StartEnded: "",
	} {
		got, ok := r.dispatchResult()
		if got != want || ok != (want != "") {
			t.Errorf("%s: %q %v, want %q", r, got, ok, want)
		}
	}
	if StartResult(9).String() != "unknown" {
		t.Error("String of an unknown result")
	}
}
