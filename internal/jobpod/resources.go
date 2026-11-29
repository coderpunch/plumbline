package jobpod

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/coderpunch/plumbline/internal/config"
)

// Spec 5.6.3 and Spec 5.8.1: deadlines of the Pods.
const (
	// MaxJobTimeoutMinutes is the maximum of limits.jobTimeoutMinutes and of
	// its pool and rule values (Spec 5.6.3): 3000 s / 60.
	MaxJobTimeoutMinutes = 50
	// CheckDeadlineSeconds is activeDeadlineSeconds of a check Pod (Spec 5.16.4, initial).
	CheckDeadlineSeconds = int64(300)
	// maxGrace is the admission maximum of terminationGracePeriodSeconds (Spec 5.8.1).
	maxGrace = 60 * time.Second
	// minDeadlineSeconds is the admission minimum of activeDeadlineSeconds (Spec 5.8.1).
	minDeadlineSeconds = int64(60)
)

// ActiveDeadlineSeconds is activeDeadlineSeconds of a job Pod: the
// effective jobTimeoutMinutes x 60 (Spec 5.6.3). A value outside 1 to 50
// minutes is an error, because the admission policy refuses a deadline
// outside 60 to 3000 s.
func ActiveDeadlineSeconds(timeoutMinutes int) (int64, error) {
	if timeoutMinutes < 1 || timeoutMinutes > MaxJobTimeoutMinutes {
		return 0, fmt.Errorf("jobpod: jobTimeoutMinutes %d is outside 1 to %d; the token life of 3600 s limits it (Spec 5.6.3)",
			timeoutMinutes, MaxJobTimeoutMinutes)
	}
	return int64(timeoutMinutes) * 60, nil
}

func graceSeconds(grace time.Duration) (int64, error) {
	if grace < 0 || grace > maxGrace {
		return 0, fmt.Errorf("jobpod: jobTerminationGrace %s is outside 0s to 60s (Spec 5.8.1)", grace)
	}
	return int64(grace / time.Second), nil
}

// Upper bounds of the admission policy (Spec 5.8.1): class l for a job Pod,
// class s for a check Pod.
type sizeCaps struct {
	cpu, memory, ephemeral, tmp, containerbase string
}

var (
	jobCaps   = sizeCaps{cpu: "2", memory: "8Gi", ephemeral: "24Gi", tmp: "18Gi", containerbase: "4Gi"}
	checkCaps = sizeCaps{cpu: "1", memory: "3Gi", ephemeral: "8Gi", tmp: "18Gi", containerbase: "4Gi"}
)

// Init container prepare (Spec 5.6.1): requests 100m, the class memory and
// 64Mi; limits 1 CPU, the class memory and 64Mi.
var (
	prepareCPURequest = resource.MustParse("100m")
	prepareCPULimit   = resource.MustParse("1")
	prepareEphemeral  = resource.MustParse("64Mi")
)

// classResources holds the Kubernetes values of one size class (Spec 5.6.1).
type classResources struct {
	main, prepare      corev1.ResourceRequirements
	tmp, containerbase resource.Quantity
}

// resourcesOf converts a size class of limits.classes (Spec 9.2) into the
// resources of the two containers and the two sizeLimit values. It refuses a
// class above the caps of the admission policy, so that a configuration
// error does not reach the API server as an admission denial (an
// infra-failure with an alert, Spec 5.1.5).
func resourcesOf(sc config.SizeClass, caps sizeCaps) (classResources, error) {
	var out classResources
	q := map[string]*resource.Quantity{}
	for _, f := range []struct {
		key string
		v   config.Quantity
	}{
		{"cpuRequest", sc.CPURequest}, {"cpuLimit", sc.CPULimit}, {"memory", sc.Memory},
		{"tmp", sc.Tmp}, {"containerbase", sc.Containerbase},
		{"ephemeralRequest", sc.EphemeralRequest}, {"ephemeralLimit", sc.EphemeralLimit},
	} {
		v, err := resource.ParseQuantity(string(f.v))
		if err != nil {
			return out, fmt.Errorf("jobpod: size class %s: %w", f.key, err)
		}
		q[f.key] = &v
	}
	for _, c := range []struct {
		key, max string
	}{
		{"cpuLimit", caps.cpu}, {"memory", caps.memory}, {"ephemeralLimit", caps.ephemeral},
		{"tmp", caps.tmp}, {"containerbase", caps.containerbase},
	} {
		if q[c.key].Cmp(resource.MustParse(c.max)) > 0 {
			return out, fmt.Errorf("jobpod: size class %s %s is above the admission cap %s (Spec 5.8.1)", c.key, q[c.key], c.max)
		}
	}
	// The admission policy requires the init CPU limit at or below the main
	// CPU limit (Spec 5.8.1). The init limit is fixed at 1 (Spec 5.6.1).
	if q["cpuLimit"].Cmp(prepareCPULimit) < 0 {
		return out, fmt.Errorf("jobpod: size class cpuLimit %s is below the 1 CPU of the init container prepare (Spec 5.6.1, Spec 5.8.1)", q["cpuLimit"])
	}
	out.main = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:              *q["cpuRequest"],
			corev1.ResourceMemory:           *q["memory"],
			corev1.ResourceEphemeralStorage: *q["ephemeralRequest"],
		},
		// Spec 5.6.1: the memory request equals the limit (Kata sizes the VM before boot).
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:              *q["cpuLimit"],
			corev1.ResourceMemory:           *q["memory"],
			corev1.ResourceEphemeralStorage: *q["ephemeralLimit"],
		},
	}
	out.prepare = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:              prepareCPURequest,
			corev1.ResourceMemory:           *q["memory"],
			corev1.ResourceEphemeralStorage: prepareEphemeral,
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:              prepareCPULimit,
			corev1.ResourceMemory:           *q["memory"],
			corev1.ResourceEphemeralStorage: prepareEphemeral,
		},
	}
	out.tmp = *q["tmp"]
	out.containerbase = *q["containerbase"]
	return out, nil
}
