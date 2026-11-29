package dispatch

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/coderpunch/plumbline/internal/config"
)

// The init container prepare of the job Pod (Spec 5.6.1, Spec 5.2.2):
// requests 100m CPU, the class memory and 64Mi; limits 1 CPU, the class
// memory and 64Mi.
var (
	prepareCPURequest = resource.MustParse("100m")
	prepareCPULimit   = resource.MustParse("1")
	prepareEphemeral  = resource.MustParse("64Mi")
)

// Quota resource names that count objects (Kubernetes ResourceQuota).
const (
	countPods    corev1.ResourceName = "count/pods"
	countSecrets corev1.ResourceName = "count/secrets"
)

// PodNeeds returns what one job Pod of the size class c takes from the
// ResourceQuota of plumbline-jobs, with the Pod overhead o (Spec 4.9.2,
// Spec 5.6.2): for each resource the larger of the init container prepare
// and the container renovate, plus the overhead for CPU and memory. It also
// holds one Pod and one Secret (the job Secret, Spec 5.2.4).
//
// The values agree with the table of Spec 5.6.2: class m takes requests.cpu
// 1, limits.cpu 2.5, memory 4736Mi and limits.ephemeral-storage 12Gi.
func PodNeeds(c config.SizeClass, o Overhead) (corev1.ResourceList, error) {
	q := func(name string, v config.Quantity) (resource.Quantity, error) {
		r, err := resource.ParseQuantity(string(v))
		if err != nil {
			return resource.Quantity{}, fmt.Errorf("dispatch: size class %s %q: %w", name, string(v), err)
		}
		return r, nil
	}
	cpuReq, err := q("cpuRequest", c.CPURequest)
	if err != nil {
		return nil, err
	}
	cpuLim, err := q("cpuLimit", c.CPULimit)
	if err != nil {
		return nil, err
	}
	mem, err := q("memory", c.Memory)
	if err != nil {
		return nil, err
	}
	ephReq, err := q("ephemeralRequest", c.EphemeralRequest)
	if err != nil {
		return nil, err
	}
	ephLim, err := q("ephemeralLimit", c.EphemeralLimit)
	if err != nil {
		return nil, err
	}
	plus := func(a, b resource.Quantity) resource.Quantity {
		a = a.DeepCopy()
		a.Add(b)
		return a
	}
	maxQ := func(a, b resource.Quantity) resource.Quantity {
		if a.Cmp(b) >= 0 {
			return a
		}
		return b
	}
	memAll := plus(mem, o.Memory)
	one := resource.MustParse("1")
	return corev1.ResourceList{
		corev1.ResourcePods:                     one,
		countPods:                               one,
		corev1.ResourceSecrets:                  one,
		countSecrets:                            one,
		corev1.ResourceRequestsCPU:              plus(maxQ(cpuReq, prepareCPURequest), o.CPU),
		corev1.ResourceCPU:                      plus(maxQ(cpuReq, prepareCPURequest), o.CPU),
		corev1.ResourceLimitsCPU:                plus(maxQ(cpuLim, prepareCPULimit), o.CPU),
		corev1.ResourceRequestsMemory:           memAll,
		corev1.ResourceMemory:                   memAll,
		corev1.ResourceLimitsMemory:             memAll,
		corev1.ResourceRequestsEphemeralStorage: maxQ(ephReq, prepareEphemeral),
		corev1.ResourceEphemeralStorage:         maxQ(ephReq, prepareEphemeral),
		corev1.ResourceLimitsEphemeralStorage:   maxQ(ephLim, prepareEphemeral),
	}, nil
}

// Fits reports whether the Pod need n fits hard - used of the status of q
// for each resource of the quota, also pods (Spec 4.9.2).
//
// Design choice: a resource of the quota that a job Pod does not use (for
// example services) does not limit the job.
func Fits(q *corev1.ResourceQuota, n corev1.ResourceList) bool {
	for name, hard := range q.Status.Hard {
		need, ok := n[name]
		if !ok || need.IsZero() {
			continue
		}
		free := hard.DeepCopy()
		if used, ok := q.Status.Used[name]; ok {
			free.Sub(used)
		}
		if need.Cmp(free) > 0 {
			return false
		}
	}
	return true
}
