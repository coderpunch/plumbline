package dispatch

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/coderpunch/plumbline/internal/config"
)

func node(name string, kata, ready, unschedulable bool) *corev1.Node {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{}}}
	if kata {
		n.Labels[KataLabel] = "true"
	}
	st := corev1.ConditionFalse
	if ready {
		st = corev1.ConditionTrue
	}
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: st}}
	n.Spec.Unschedulable = unschedulable
	return n
}

// TestInformerCluster reads the Kata nodes and the ResourceQuota through
// client-go informers on the fake clientset (Spec 5.12.2, Spec 4.9.2).
func TestInformerCluster(t *testing.T) {
	quota := &corev1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{Name: QuotaName, Namespace: JobNamespace},
		Status: corev1.ResourceQuotaStatus{
			Hard: corev1.ResourceList{corev1.ResourcePods: resource.MustParse("8")},
			Used: corev1.ResourceList{corev1.ResourcePods: resource.MustParse("2")},
		},
	}
	client := fake.NewClientset(
		node("h3xsrv01", true, true, false),
		node("h3xsrv02", true, true, true),   // cordoned
		node("h3xsrv03", true, false, false), // NotReady
		node("pi01", false, true, false),     // no Kata
		quota,
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := NewInformerCluster(client, "", "", 0)
	if !c.Start(ctx) {
		t.Fatal("informers did not sync")
	}
	ready, schedulable := c.KataNodes()
	if ready != 2 || schedulable != 1 {
		t.Errorf("KataNodes = %d, %d, want 2 ready and 1 schedulable", ready, schedulable)
	}
	q := c.Quota()
	if q == nil || q.Status.Used.Pods().Value() != 2 {
		t.Fatalf("Quota = %v", q)
	}
	// The watch sees a new node.
	if _, err := client.CoreV1().Nodes().Create(ctx, node("h3xsrv04", true, true, false), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "new node", func() bool { _, s := c.KataNodes(); return s == 2 })
	// No quota object gives nil.
	c2 := NewInformerCluster(fake.NewClientset(), "other", "", 0)
	if !c2.Start(ctx) || c2.Quota() != nil {
		t.Error("a missing quota is not nil")
	}

	// The dispatcher with the informer cluster: cap = 1 schedulable x 2.
	h := newHarness(t, func(c *config.Config) { bigTenant(c) })
	h.d.cluster = c
	waitFor(t, "node", func() bool { _, s := c.KataNodes(); return s == 2 })
	for range 6 {
		h.q.add("t1", 1, "main")
	}
	h.pass()
	if got := h.q.activeCount(); got != 4 {
		t.Errorf("active = %d, want 4 (2 schedulable nodes x 2)", got)
	}
}

// TestNamespaceProbe: the probe is a GET of the namespace plumbline-jobs;
// with the gate it opens kube-api only when the API server answers.
// TestInformerClusterStop: Stop ends the watches while the context of Start
// is still live, and returns only when the informer goroutines returned
// (the role stops them before it returns; Spec 10.6 rule 1: they log
// through the process-wide klog logger of the role).
func TestInformerClusterStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := NewInformerCluster(fake.NewClientset(node("h3xsrv01", true, true, false)), "", "", 0)
	if !c.Start(ctx) {
		t.Fatal("informers did not sync")
	}
	done := make(chan struct{})
	go func() { c.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return while the context of Start is live")
	}
	c.Stop()                                                  // a second Stop is harmless
	NewInformerCluster(fake.NewClientset(), "", "", 0).Stop() // Stop without Start returns
}

func TestNamespaceProbe(t *testing.T) {
	client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: JobNamespace}})
	down := true
	var gets []string
	client.PrependReactor("get", "namespaces", func(a k8stesting.Action) (bool, runtime.Object, error) {
		gets = append(gets, a.(k8stesting.GetAction).GetName())
		if down {
			return true, nil, apierrors.NewServiceUnavailable("etcd")
		}
		return false, nil, nil
	})
	probe := NamespaceProbe(client, "")
	clock := newFakeClock()
	g := NewKubeAPIGate(clock)
	for range KubeAPIFailuresToClose {
		g.Failed()
	}
	clock.Advance(KubeAPIProbeEvery)
	if g.Probe(context.Background(), probe) {
		t.Fatal("opened while the API server answers 503")
	}
	down = false
	clock.Advance(KubeAPIProbeEvery)
	if !g.Probe(context.Background(), probe) {
		t.Fatal("did not open after a good probe")
	}
	if len(gets) != 2 || gets[0] != JobNamespace {
		t.Errorf("probe GETs = %v", gets)
	}
}
