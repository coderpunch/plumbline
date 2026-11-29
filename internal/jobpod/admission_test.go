package jobpod

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/coderpunch/plumbline/internal/config"
)

// admit is a Go copy of the validations of the ValidatingAdmissionPolicy
// plumbline-job-pods of Spec 5.8.1, in the order of the policy. It returns
// the message of each validation that fails. fullImagePools is the list that
// Terraform renders. The chart test with a real API server runs the CEL
// text itself (Spec 5.8.1 notes, M1 dry run); this copy keeps the builders
// honest without a cluster.
func admit(pod *corev1.Pod, fullImagePools []string) []string {
	var failed []string
	check := func(ok bool, msg string) {
		if !ok {
			failed = append(failed, msg)
		}
	}
	m, s := pod.ObjectMeta, pod.Spec
	labels := m.Labels
	validate := labels != nil && labels[LabelKind] == KindValidate
	jobImage := regexp.MustCompile(`^ghcr\.io/coderpunch/plumbline-job:[0-9]+\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}$`)
	fullImage := regexp.MustCompile(`^ghcr\.io/coderpunch/plumbline-job:[0-9]+\.[0-9]+\.[0-9]+-full@sha256:[0-9a-f]{64}$`)
	labelKeys := []string{LabelName, LabelKind, LabelJob, LabelTenant, LabelPool, LabelClass, LabelEgress}
	validateLabelKeys := []string{LabelName, LabelKind, LabelPool, LabelClass}
	hasAll := func(keys []string) bool {
		for _, k := range keys {
			if _, ok := labels[k]; !ok {
				return false
			}
		}
		return true
	}

	// Identity: name, labels, annotations, owners.
	var shape bool
	if validate {
		shape = regexp.MustCompile(`^plumbline-validate-[0-9a-f]{16}$`).MatchString(m.Name) &&
			len(labels) == 4 && hasAll(validateLabelKeys) && labels[LabelClass] == "s"
	} else {
		shape = regexp.MustCompile(`^plumbline-job-[a-z0-9][a-z0-9-]{0,47}$`).MatchString(m.Name) &&
			labels != nil && hasAll(labelKeys) && labels[LabelKind] == KindJob &&
			"plumbline-job-"+labels[LabelJob] == m.Name &&
			slices.Contains([]string{"s", "m", "l"}, labels[LabelClass]) &&
			slices.Contains([]string{"public443", "allowlist"}, labels[LabelEgress])
	}
	noKata := true
	for k := range m.Annotations {
		if strings.HasPrefix(k, "io.katacontainers.") {
			noKata = false
		}
	}
	check(shape && labels[LabelName] == NameValue && len(m.OwnerReferences) == 0 && noKata, "identity")

	// Pod fields.
	check(s.RuntimeClassName != nil && *s.RuntimeClassName == "kata-ci" &&
		s.RestartPolicy == corev1.RestartPolicyNever &&
		s.ActiveDeadlineSeconds != nil && *s.ActiveDeadlineSeconds >= 60 && *s.ActiveDeadlineSeconds <= 3000 &&
		s.TerminationGracePeriodSeconds != nil && *s.TerminationGracePeriodSeconds <= 60 &&
		s.AutomountServiceAccountToken != nil && !*s.AutomountServiceAccountToken &&
		s.ServiceAccountName == "plumbline-job" &&
		s.EnableServiceLinks != nil && !*s.EnableServiceLinks &&
		s.DNSPolicy == corev1.DNSClusterFirst &&
		s.PriorityClassName == "plumbline-job" &&
		s.NodeName == "" && s.Affinity == nil && len(s.ImagePullSecrets) == 0 &&
		len(s.HostAliases) == 0 && len(s.ReadinessGates) == 0 &&
		!s.HostNetwork && !s.HostPID && !s.HostIPC &&
		s.HostUsers == nil && s.ShareProcessNamespace == nil &&
		(s.SchedulerName == "" || s.SchedulerName == "default-scheduler"), "pod fields")

	// Scheduling fields after the RuntimeClass and the default toleration plugin.
	sched := true
	for k, v := range s.NodeSelector {
		if !(k == "kubernetes.io/arch" && v == "amd64") && !(k == "h3xinfra.io/kata-ci" && v == "true") {
			sched = false
		}
	}
	for _, t := range s.Tolerations {
		if !slices.Contains([]string{"node.kubernetes.io/not-ready", "node.kubernetes.io/unreachable"}, t.Key) ||
			t.Effect != corev1.TaintEffectNoExecute {
			sched = false
		}
	}
	tsc := s.TopologySpreadConstraints
	check(sched && len(tsc) == 1 && tsc[0].MaxSkew == 1 && tsc[0].TopologyKey == "kubernetes.io/hostname" &&
		tsc[0].WhenUnsatisfiable == corev1.DoNotSchedule, "scheduling")

	// Pod security context.
	psc := s.SecurityContext
	check(psc != nil && psc.SeccompProfile != nil && psc.SeccompProfile.Type == corev1.SeccompProfileTypeRuntimeDefault &&
		len(psc.Sysctls) == 0 && psc.SELinuxOptions == nil && psc.AppArmorProfile == nil && psc.WindowsOptions == nil,
		"pod security context")

	// Containers: exactly prepare and renovate, the same pinned image.
	init := s.InitContainers
	if !(len(s.Containers) == 1 && s.Containers[0].Name == "renovate" && len(init) == 1 && init[0].Name == "prepare" &&
		len(s.EphemeralContainers) == 0) {
		// The later CEL rules index containers[0] and init[0]; a runtime
		// error there denies the Pod too.
		return append(failed, "containers")
	}
	c, ic := s.Containers[0], init[0]
	check((jobImage.MatchString(c.Image) || (fullImage.MatchString(c.Image) && slices.Contains(fullImagePools, labels[LabelPool]))) &&
		ic.Image == c.Image, "containers")

	// Commands, env and volume mounts.
	both := []corev1.Container{c, ic}
	plain := true
	for _, x := range both {
		if len(x.Args) > 0 || x.Lifecycle != nil || x.LivenessProbe != nil || x.ReadinessProbe != nil ||
			x.StartupProbe != nil || len(x.EnvFrom) > 0 || len(x.Ports) > 0 || x.WorkingDir != "" ||
			x.RestartPolicy != nil || len(x.VolumeDevices) > 0 {
			plain = false
		}
	}
	wantEnv := 1
	if validate {
		wantEnv = 2
	}
	envOK := len(c.Env) == wantEnv
	for _, e := range c.Env {
		if e.Value == "" || e.ValueFrom != nil {
			envOK = false
		}
	}
	envOK = envOK && c.Env[0].Name == "PLUMBLINE_JOB_DIR" && c.Env[0].Value == "/plumbline/job" &&
		(!validate || (c.Env[1].Name == "PLUMBLINE_MODE" && c.Env[1].Value == "validate"))
	hasMount := func(ms []corev1.VolumeMount, name, path string, ro bool) bool {
		return slices.ContainsFunc(ms, func(v corev1.VolumeMount) bool {
			return v.Name == name && v.MountPath == path && (!ro || v.ReadOnly)
		})
	}
	mountsOK := len(c.VolumeMounts) == 3 &&
		hasMount(c.VolumeMounts, "tmp", "/tmp", false) &&
		hasMount(c.VolumeMounts, "containerbase", "/opt/containerbase", false) &&
		hasMount(c.VolumeMounts, "job", "/plumbline/job", true) &&
		len(ic.VolumeMounts) == 2 &&
		hasMount(ic.VolumeMounts, "tmp", "/tmp", false) &&
		hasMount(ic.VolumeMounts, "containerbase", "/opt/containerbase", false)
	for _, v := range append(append([]corev1.VolumeMount{}, c.VolumeMounts...), ic.VolumeMounts...) {
		if v.SubPath != "" || v.SubPathExpr != "" || v.MountPropagation != nil {
			mountsOK = false
		}
	}
	check(slices.Equal(c.Command, []string{"/usr/local/sbin/renovate-entrypoint.sh", "/usr/local/sbin/plumbline-job"}) &&
		slices.Equal(ic.Command, []string{"/bin/chown", "12021:12021", "/tmp", "/opt/containerbase"}) &&
		plain && envOK && len(ic.Env) == 0 && mountsOK, "commands, env and mounts")

	// Container security contexts.
	sc, isc := c.SecurityContext, ic.SecurityContext
	eq64 := func(p *int64, v int64) bool { return p != nil && *p == v }
	eqB := func(p *bool, v bool) bool { return p != nil && *p == v }
	caps := func(cs []corev1.Capability, want ...corev1.Capability) bool { return slices.Equal(cs, want) }
	scOK := sc != nil && isc != nil &&
		eq64(sc.RunAsUser, 12021) && eq64(sc.RunAsGroup, 12021) && eqB(sc.RunAsNonRoot, true) &&
		eqB(sc.AllowPrivilegeEscalation, false) && eqB(sc.ReadOnlyRootFilesystem, true) &&
		sc.Capabilities != nil && caps(sc.Capabilities.Drop, "ALL") && sc.Capabilities.Add == nil &&
		eq64(isc.RunAsUser, 0) && eqB(isc.AllowPrivilegeEscalation, false) && eqB(isc.ReadOnlyRootFilesystem, true) &&
		isc.Capabilities != nil && caps(isc.Capabilities.Drop, "ALL") && caps(isc.Capabilities.Add, "CHOWN")
	if scOK {
		for _, x := range []*corev1.SecurityContext{sc, isc} {
			if x.Privileged != nil || x.ProcMount != nil || x.SELinuxOptions != nil || x.WindowsOptions != nil ||
				x.AppArmorProfile != nil || (x.SeccompProfile != nil && x.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault) {
				scOK = false
			}
		}
	}
	check(scOK, "container security contexts")

	// Resources: nothing above class l; memory request equals limit.
	q := func(s string) resource.Quantity { return resource.MustParse(s) }
	le := func(l corev1.ResourceList, k corev1.ResourceName, max string) bool {
		v, ok := l[k]
		mx := q(max)
		return ok && v.Cmp(mx) <= 0
	}
	resOK := true
	for _, x := range both {
		r := x.Resources
		keysOK := func(l corev1.ResourceList) bool {
			for k := range l {
				if k != corev1.ResourceCPU && k != corev1.ResourceMemory && k != corev1.ResourceEphemeralStorage {
					return false
				}
			}
			return len(l) == 3
		}
		if !(keysOK(r.Limits) && keysOK(r.Requests) && le(r.Limits, corev1.ResourceCPU, "2") &&
			le(r.Limits, corev1.ResourceMemory, "8Gi") && le(r.Limits, corev1.ResourceEphemeralStorage, "24Gi")) {
			resOK = false
		}
	}
	if resOK {
		cm, cl, im, icpu := c.Resources.Limits[corev1.ResourceMemory], c.Resources.Limits[corev1.ResourceCPU],
			ic.Resources.Limits[corev1.ResourceMemory], ic.Resources.Limits[corev1.ResourceCPU]
		rm := c.Resources.Requests[corev1.ResourceMemory]
		resOK = rm.Cmp(cm) == 0 && im.Cmp(cm) <= 0 && icpu.Cmp(cl) <= 0
	}
	check(resOK, "resources")

	// Configuration check Pod: a short deadline and class s at most.
	check(!validate || (s.ActiveDeadlineSeconds != nil && *s.ActiveDeadlineSeconds <= 300 &&
		le(c.Resources.Limits, corev1.ResourceCPU, "1") && le(c.Resources.Limits, corev1.ResourceMemory, "3Gi") &&
		le(c.Resources.Limits, corev1.ResourceEphemeralStorage, "8Gi")), "check pod")

	// Volumes: two ext4 work disks and the Secret of the same name.
	vol := func(name string, ok func(corev1.Volume) bool) bool {
		return slices.ContainsFunc(s.Volumes, func(v corev1.Volume) bool { return v.Name == name && ok(v) })
	}
	emptyDir := func(max string) func(corev1.Volume) bool {
		return func(v corev1.Volume) bool {
			if v.EmptyDir == nil || v.EmptyDir.SizeLimit == nil || v.EmptyDir.Medium != "" {
				return false
			}
			return v.EmptyDir.SizeLimit.Cmp(q(max)) <= 0
		}
	}
	volsOK := len(s.Volumes) == 3 &&
		!slices.ContainsFunc(s.Volumes, func(v corev1.Volume) bool {
			return !slices.Contains([]string{"tmp", "containerbase", "job"}, v.Name)
		}) &&
		vol("tmp", emptyDir("18Gi")) && vol("containerbase", emptyDir("4Gi")) &&
		vol("job", func(v corev1.Volume) bool {
			return v.Secret != nil && v.Secret.SecretName == m.Name && v.Secret.DefaultMode != nil &&
				*v.Secret.DefaultMode == 292 && len(v.Secret.Items) == 0
		})
	check(volsOK, "volumes")
	return failed
}

// afterAdmissionPlugins adds what the mutating plugins add before the
// policy runs (Spec 5.2.2, Spec 5.8.1): the RuntimeClass node selector and
// overhead, and the two NoExecute tolerations of DefaultTolerationSeconds.
func afterAdmissionPlugins(p *corev1.Pod) *corev1.Pod {
	p = p.DeepCopy()
	p.Spec.NodeSelector = map[string]string{"kubernetes.io/arch": "amd64", "h3xinfra.io/kata-ci": "true"}
	p.Spec.Overhead = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("640Mi")}
	sec := int64(300)
	p.Spec.Tolerations = []corev1.Toleration{
		{Key: "node.kubernetes.io/not-ready", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &sec},
		{Key: "node.kubernetes.io/unreachable", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: &sec},
	}
	return p
}

// TestAdmissionAcceptsBuiltPods checks every Pod shape that the builders
// make against the policy of Spec 5.8.1: each class and egress profile, the
// full image of a listed pool, the maximum deadline, and the check Pod of
// Spec 5.16.4; each before and after the admission plugins.
func TestAdmissionAcceptsBuiltPods(t *testing.T) {
	classes := config.DefaultClasses()
	var pods []*corev1.Pod
	for _, class := range []string{"s", "m", "l"} {
		for _, egress := range []string{"public443", "allowlist"} {
			in := testJobPod()
			in.Class, in.Size, in.Egress = class, classes[class], egress
			pods = append(pods, mustJobPod(t, in))
		}
	}
	in := testJobPod()
	in.TimeoutMinutes, in.Attempt = MaxJobTimeoutMinutes, 2
	in.Image = "ghcr.io/coderpunch/plumbline-job:45.3.2-full@sha256:" + testDigest
	in.Pool = "full"
	pods = append(pods, mustJobPod(t, in))
	pods = append(pods, mustCheckPod(t, testCheckPod()))

	for _, p := range pods {
		for _, variant := range []*corev1.Pod{p, afterAdmissionPlugins(p)} {
			if failed := admit(variant, []string{"full"}); len(failed) > 0 {
				t.Errorf("Pod %s (class %s): the admission policy refuses it: %v", p.Name, p.Labels[LabelClass], failed)
			}
		}
	}
}

// TestAdmissionRefusesChangedPods shows that the Go copy of the policy is
// not vacuous: one change for each validation of Spec 5.8.1 is refused
// (Spec 5.8.1 notes: one Pod for each refused rule).
func TestAdmissionRefusesChangedPods(t *testing.T) {
	cases := []struct {
		name   string
		check  bool
		change func(*corev1.Pod)
		want   string
	}{
		{"job label differs from the name", false, func(p *corev1.Pod) { p.Labels[LabelJob] = "other" }, "identity"},
		{"extra label on a check Pod", true, func(p *corev1.Pod) { p.Labels[LabelTenant] = "coderpunch" }, "identity"},
		{"kata annotation", false, func(p *corev1.Pod) { p.Annotations["io.katacontainers.config.hypervisor.x"] = "1" }, "identity"},
		{"deadline above 3000", false, func(p *corev1.Pod) { p.Spec.ActiveDeadlineSeconds = new(int64(3060)) }, "pod fields"},
		{"service account token", false, func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = new(true) }, "pod fields"},
		{"host network", false, func(p *corev1.Pod) { p.Spec.HostNetwork = true }, "pod fields"},
		{"other node selector", false, func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"x": "y"} }, "scheduling"},
		{"no topology spread", false, func(p *corev1.Pod) { p.Spec.TopologySpreadConstraints = nil }, "scheduling"},
		{"pod sysctls", false, func(p *corev1.Pod) { p.Spec.SecurityContext.Sysctls = []corev1.Sysctl{{Name: "a", Value: "b"}} }, "pod security context"},
		{"unpinned image", false, func(p *corev1.Pod) { p.Spec.Containers[0].Image = "ghcr.io/coderpunch/plumbline-job:45.3.2" }, "containers"},
		{"full image of an unlisted pool", false, func(p *corev1.Pod) {
			img := "ghcr.io/coderpunch/plumbline-job:45.3.2-full@sha256:" + testDigest
			p.Spec.Containers[0].Image, p.Spec.InitContainers[0].Image = img, img
		}, "containers"},
		{"second env entry on a job Pod", false, func(p *corev1.Pod) {
			p.Spec.Containers[0].Env = append(p.Spec.Containers[0].Env, corev1.EnvVar{Name: "PLUMBLINE_MODE", Value: "validate"})
		}, "commands, env and mounts"},
		{"args", false, func(p *corev1.Pod) { p.Spec.Containers[0].Args = []string{"x"} }, "commands, env and mounts"},
		{"privileged false", false, func(p *corev1.Pod) { p.Spec.Containers[0].SecurityContext.Privileged = new(false) }, "container security contexts"},
		{"capability on renovate", false, func(p *corev1.Pod) {
			p.Spec.Containers[0].SecurityContext.Capabilities.Add = []corev1.Capability{"CHOWN"}
		}, "container security contexts"},
		{"memory above class l", false, func(p *corev1.Pod) {
			p.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = resource.MustParse("9Gi")
		}, "resources"},
		{"check Pod above class s", true, func(p *corev1.Pod) {
			p.Spec.Containers[0].Resources.Limits[corev1.ResourceCPU] = resource.MustParse("2")
		}, "check pod"},
		{"secret of another name", false, func(p *corev1.Pod) { p.Spec.Volumes[2].Secret.SecretName = "x" }, "volumes"},
		{"memory medium", false, func(p *corev1.Pod) { p.Spec.Volumes[0].EmptyDir.Medium = corev1.StorageMediumMemory }, "volumes"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p *corev1.Pod
			if tc.check {
				p = mustCheckPod(t, testCheckPod())
			} else {
				p = mustJobPod(t, testJobPod())
			}
			tc.change(p)
			if failed := admit(p, nil); !slices.Contains(failed, tc.want) {
				t.Fatalf("admit() = %v, want the validation %q to fail", failed, tc.want)
			}
		})
	}
}
