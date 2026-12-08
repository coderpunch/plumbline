package dispatch

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

// Names of the job namespace and its quota (Spec 5.12.3) and the Kata node
// label (Spec 5.12.2).
const (
	JobNamespace = "plumbline-jobs"
	QuotaName    = "plumbline-jobs"
	KataLabel    = "h3xinfra.io/kata-ci"
)

// InformerCluster is the Cluster of client-go informers: a watch of the Kata
// nodes and of the ResourceQuotas of the job namespace. The controller RBAC
// of Spec 5.8.3 allows get, list and watch of both.
type InformerCluster struct {
	nodeFactory  informers.SharedInformerFactory
	quotaFactory informers.SharedInformerFactory
	nodes        corelisters.NodeLister
	quotas       corelisters.ResourceQuotaLister
	synced       []cache.InformerSynced
	namespace    string
	quotaName    string
	cancel       context.CancelFunc
}

// NewInformerCluster builds the informers. namespace and quotaName "" give
// JobNamespace and QuotaName. resync 0 turns the periodic resync off.
func NewInformerCluster(client kubernetes.Interface, namespace, quotaName string, resync time.Duration) *InformerCluster {
	if namespace == "" {
		namespace = JobNamespace
	}
	if quotaName == "" {
		quotaName = QuotaName
	}
	nf := informers.NewSharedInformerFactoryWithOptions(client, resync,
		informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = KataLabel + "=true" }))
	qf := informers.NewSharedInformerFactoryWithOptions(client, resync, informers.WithNamespace(namespace))
	ni := nf.Core().V1().Nodes()
	qi := qf.Core().V1().ResourceQuotas()
	return &InformerCluster{
		nodeFactory:  nf,
		quotaFactory: qf,
		nodes:        ni.Lister(),
		quotas:       qi.Lister(),
		synced:       []cache.InformerSynced{ni.Informer().HasSynced, qi.Informer().HasSynced},
		namespace:    namespace,
		quotaName:    quotaName,
	}
}

// Start starts the watches and waits until the first lists arrived. It
// reports false if ctx ended first. The watches stop when ctx ends or at
// Stop.
func (c *InformerCluster) Start(ctx context.Context) bool {
	ctx, c.cancel = context.WithCancel(ctx)
	c.nodeFactory.Start(ctx.Done())
	c.quotaFactory.Start(ctx.Done())
	return cache.WaitForCacheSync(ctx.Done(), c.synced...)
}

// Stop ends the watches and returns when their goroutines have returned.
// Thus no informer goroutine outlives the role, also not one that logs
// through the process-wide klog logger.
func (c *InformerCluster) Stop() {
	if c.cancel != nil {
		c.cancel()
	}
	c.nodeFactory.Shutdown()
	c.quotaFactory.Shutdown()
}

// KataNodes implements Cluster (Spec 5.12.2): a ready Kata node has the
// label h3xinfra.io/kata-ci=true and the condition Ready=True; a schedulable
// one also has no unschedulable flag.
func (c *InformerCluster) KataNodes() (ready, schedulable int) {
	sel := labels.SelectorFromSet(labels.Set{KataLabel: "true"})
	list, err := c.nodes.List(sel)
	if err != nil {
		return 0, 0
	}
	for _, n := range list {
		if !nodeReady(n) {
			continue
		}
		ready++
		if !n.Spec.Unschedulable {
			schedulable++
		}
	}
	return ready, schedulable
}

func nodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// Quota implements Cluster: the ResourceQuota from the watch, or nil.
func (c *InformerCluster) Quota() *corev1.ResourceQuota {
	q, err := c.quotas.ResourceQuotas(c.namespace).Get(c.quotaName)
	if err != nil {
		return nil
	}
	return q
}

// NamespaceProbe is the probe of the gate kube-api: a GET of the job
// namespace (Spec 4.9.2).
func NamespaceProbe(client kubernetes.Interface, namespace string) func(context.Context) error {
	if namespace == "" {
		namespace = JobNamespace
	}
	return func(ctx context.Context) error {
		_, err := client.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{})
		return err
	}
}
