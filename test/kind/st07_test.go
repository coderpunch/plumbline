//go:build kind

package kind

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/jobpod"
)

// ktConfig loads the configuration file that setup.sh installed.
func ktConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, problems := config.LoadWith(filepath.Join(kt.work, "config.yaml"),
		config.Options{Role: config.RoleCheck, Getenv: func(string) string { return "" }, Environ: []string{}})
	if err := config.Err(problems); err != nil || cfg == nil {
		t.Fatalf("the kind configuration does not load: %v", err)
	}
	return cfg
}

// exactJobPod is the job Pod of Spec 5.2.2 as the controller builds it.
func exactJobPod(t *testing.T, jobID string) *corev1.Pod {
	t.Helper()
	cfg := ktConfig(t)
	p, err := jobpod.BuildJobPod(jobpod.JobPod{
		JobID: jobID, Tenant: "kt", Pool: "default", Repository: "kt/st07", Attempt: 1, Epoch: 1,
		Egress: "public443", Class: "s", Size: cfg.Limits.Classes["s"], Image: kt.jobImage,
		TimeoutMinutes: 5, TerminationGrace: cfg.Limits.JobTerminationGrace,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// exactCheckPod is the configuration check Pod of Spec 5.16.4.
func exactCheckPod(t *testing.T, checksum string) *corev1.Pod {
	t.Helper()
	cfg := ktConfig(t)
	p, err := jobpod.BuildCheckPod(jobpod.CheckPod{Pool: "default", Checksum: checksum, Epoch: 1, Image: kt.jobImage,
		SizeS: cfg.Limits.Classes["s"], TerminationGrace: cfg.Limits.JobTerminationGrace})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// admit sends a server-side dry-run create of the Pod: the admission chain,
// with the ValidatingAdmissionPolicy plumbline-job-pods, runs, and nothing
// is stored.
func admit(t *testing.T, p *corev1.Pod) error {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	_, err = kubectl(t, b, "create", "--dry-run=server", "-o", "name", "-f", "-")
	return err
}

func q(s string) resource.Quantity { return resource.MustParse(s) }

// TestST07AdmissionPolicy creates the exact Pod and one Pod for each refused
// rule of the policy of Spec 5.8.1, installed from the chart
// plumbline-job-namespace (ST-07). The policy must admit only the exact
// Pods: the job Pod and the validate Pod of Spec 5.16.
func TestST07AdmissionPolicy(t *testing.T) {
	const jobID = "st07-0123456789abcdef"
	checksum := strings.Repeat("ab", 32)
	ctr := func(p *corev1.Pod) *corev1.Container { return &p.Spec.Containers[0] }
	ini := func(p *corev1.Pod) *corev1.Container { return &p.Spec.InitContainers[0] }
	vol := func(p *corev1.Pod, name string) *corev1.Volume {
		for i := range p.Spec.Volumes {
			if p.Spec.Volumes[i].Name == name {
				return &p.Spec.Volumes[i]
			}
		}
		t.Fatalf("no volume %s", name)
		return nil
	}
	yes := true
	no := false

	if err := admit(t, exactJobPod(t, jobID)); err != nil {
		t.Fatalf("the exact job Pod is refused: %v", err)
	}
	if err := admit(t, exactCheckPod(t, checksum)); err != nil {
		t.Fatalf("the exact validate Pod is refused: %v", err)
	}

	jobCases := []struct {
		name   string
		mutate func(*corev1.Pod)
	}{
		// Identity.
		{"name pattern", func(p *corev1.Pod) { p.Name = "renovate-" + jobID }},
		{"job label not the name", func(p *corev1.Pod) { p.Labels["plumbline.h3x.cat/job"] = "other" }},
		{"label missing", func(p *corev1.Pod) { delete(p.Labels, "plumbline.h3x.cat/tenant") }},
		{"kind label", func(p *corev1.Pod) { p.Labels["plumbline.h3x.cat/kind"] = "debug" }},
		{"class label", func(p *corev1.Pod) { p.Labels["plumbline.h3x.cat/class"] = "xl" }},
		{"egress label", func(p *corev1.Pod) { p.Labels["plumbline.h3x.cat/egress"] = "open" }},
		{"name label", func(p *corev1.Pod) { p.Labels["app.kubernetes.io/name"] = "renovate" }},
		{"owner reference", func(p *corev1.Pod) {
			p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "x", UID: "1"}}
		}},
		{"kata annotation", func(p *corev1.Pod) { p.Annotations["io.katacontainers.config.hypervisor.kernel_params"] = "x" }},
		// Pod fields.
		{"runtime class", func(p *corev1.Pod) { p.Spec.RuntimeClassName = nil }},
		{"restart policy", func(p *corev1.Pod) { p.Spec.RestartPolicy = corev1.RestartPolicyOnFailure }},
		{"deadline above 3000", func(p *corev1.Pod) { p.Spec.ActiveDeadlineSeconds = new(int64(3001)) }},
		{"deadline below 60", func(p *corev1.Pod) { p.Spec.ActiveDeadlineSeconds = new(int64(59)) }},
		{"grace above 60", func(p *corev1.Pod) { p.Spec.TerminationGracePeriodSeconds = new(int64(61)) }},
		{"service account token", func(p *corev1.Pod) { p.Spec.AutomountServiceAccountToken = &yes }},
		{"service account", func(p *corev1.Pod) { p.Spec.ServiceAccountName = "default" }},
		{"service links", func(p *corev1.Pod) { p.Spec.EnableServiceLinks = &yes }},
		{"dns policy", func(p *corev1.Pod) { p.Spec.DNSPolicy = corev1.DNSDefault }},
		{"priority class", func(p *corev1.Pod) { p.Spec.PriorityClassName = "kt-other" }},
		{"node name", func(p *corev1.Pod) { p.Spec.NodeName = "plumbline-kt-control-plane" }},
		{"affinity", func(p *corev1.Pod) { p.Spec.Affinity = &corev1.Affinity{} }},
		{"image pull secret", func(p *corev1.Pod) { p.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "x"}} }},
		{"host aliases", func(p *corev1.Pod) {
			p.Spec.HostAliases = []corev1.HostAlias{{IP: "10.0.0.1", Hostnames: []string{"x"}}}
		}},
		{"host network", func(p *corev1.Pod) { p.Spec.HostNetwork = true }},
		{"host PID", func(p *corev1.Pod) { p.Spec.HostPID = true }},
		{"host IPC", func(p *corev1.Pod) { p.Spec.HostIPC = true }},
		{"host users", func(p *corev1.Pod) { p.Spec.HostUsers = &no }},
		{"share process namespace", func(p *corev1.Pod) { p.Spec.ShareProcessNamespace = &yes }},
		{"scheduler name", func(p *corev1.Pod) { p.Spec.SchedulerName = "other-scheduler" }},
		// Scheduling.
		{"node selector", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"kubernetes.io/hostname": "x"} }},
		{"toleration", func(p *corev1.Pod) {
			p.Spec.Tolerations = []corev1.Toleration{{Key: "node-role.kubernetes.io/control-plane", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
		}},
		{"no topology spread", func(p *corev1.Pod) { p.Spec.TopologySpreadConstraints = nil }},
		{"topology skew", func(p *corev1.Pod) { p.Spec.TopologySpreadConstraints[0].MaxSkew = 2 }},
		// Pod security context.
		{"seccomp unconfined", func(p *corev1.Pod) {
			p.Spec.SecurityContext.SeccompProfile = &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeUnconfined}
		}},
		{"sysctls", func(p *corev1.Pod) {
			p.Spec.SecurityContext.Sysctls = []corev1.Sysctl{{Name: "net.ipv4.ip_unprivileged_port_start", Value: "0"}}
		}},
		// Containers and image.
		{"second container", func(p *corev1.Pod) {
			c := *ctr(p).DeepCopy()
			c.Name = "sidecar"
			p.Spec.Containers = append(p.Spec.Containers, c)
		}},
		{"container name", func(p *corev1.Pod) { ctr(p).Name = "cli" }},
		{"init container name", func(p *corev1.Pod) { ini(p).Name = "setup" }},
		{"image of another registry", func(p *corev1.Pod) {
			ctr(p).Image = strings.Replace(kt.jobImage, "ghcr.io/coderpunch/plumbline-job", "docker.io/renovate/renovate", 1)
			ini(p).Image = ctr(p).Image
		}},
		{"image without digest", func(p *corev1.Pod) {
			img, _, _ := strings.Cut(kt.jobImage, "@")
			ctr(p).Image, ini(p).Image = img, img
		}},
		{"full image of a pool not in the list", func(p *corev1.Pod) {
			// The -full variant of the tag of the stub (Spec 5.3.1), so the
			// case follows a Renovate update of the pin (Spec 5.3.6).
			ref, digest, _ := strings.Cut(kt.jobImage, "@")
			img := ref + "-full@" + digest
			ctr(p).Image, ini(p).Image = img, img
		}},
		{"init image differs", func(p *corev1.Pod) {
			ini(p).Image = "ghcr.io/coderpunch/plumbline-job:45.3.1@sha256:" + strings.Repeat("0", 64)
		}},
		// Commands, env and mounts.
		{"command", func(p *corev1.Pod) { ctr(p).Command = []string{"/bin/sh", "-c", "renovate"} }},
		{"init command", func(p *corev1.Pod) { ini(p).Command = []string{"/bin/chown", "-R", "12021:12021", "/tmp"} }},
		{"args", func(p *corev1.Pod) { ctr(p).Args = []string{"--debug"} }},
		{"envFrom", func(p *corev1.Pod) {
			ctr(p).EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "x"}}}}
		}},
		{"extra env", func(p *corev1.Pod) { ctr(p).Env = append(ctr(p).Env, corev1.EnvVar{Name: "LOG_LEVEL", Value: "debug"}) }},
		{"env value", func(p *corev1.Pod) { ctr(p).Env[0].Value = "/tmp/job" }},
		{"env valueFrom", func(p *corev1.Pod) {
			ctr(p).Env[0] = corev1.EnvVar{Name: "PLUMBLINE_JOB_DIR", ValueFrom: &corev1.EnvVarSource{
				FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}}
		}},
		{"init env", func(p *corev1.Pod) { ini(p).Env = []corev1.EnvVar{{Name: "X", Value: "1"}} }},
		{"ports", func(p *corev1.Pod) { ctr(p).Ports = []corev1.ContainerPort{{ContainerPort: 8080}} }},
		{"working dir", func(p *corev1.Pod) { ctr(p).WorkingDir = "/tmp" }},
		{"liveness probe", func(p *corev1.Pod) {
			ctr(p).LivenessProbe = &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"true"}}}}
		}},
		{"job mount not read-only", func(p *corev1.Pod) {
			for i := range ctr(p).VolumeMounts {
				if ctr(p).VolumeMounts[i].Name == "job" {
					ctr(p).VolumeMounts[i].ReadOnly = false
				}
			}
		}},
		{"sub path", func(p *corev1.Pod) { ctr(p).VolumeMounts[0].SubPath = "x" }},
		// Container security contexts.
		{"run as root", func(p *corev1.Pod) { ctr(p).SecurityContext.RunAsUser = new(int64(0)) }},
		// The API refuses privileged with allowPrivilegeEscalation false, and
		// Unmasked without hostUsers false, before admission runs.
		{"privileged", func(p *corev1.Pod) {
			ctr(p).SecurityContext.Privileged = &yes
			ctr(p).SecurityContext.AllowPrivilegeEscalation = &yes
		}},
		{"privilege escalation", func(p *corev1.Pod) { ctr(p).SecurityContext.AllowPrivilegeEscalation = &yes }},
		{"writable root", func(p *corev1.Pod) { ctr(p).SecurityContext.ReadOnlyRootFilesystem = &no }},
		{"capability added", func(p *corev1.Pod) {
			ctr(p).SecurityContext.Capabilities.Add = []corev1.Capability{"NET_ADMIN"}
		}},
		{"init capability", func(p *corev1.Pod) {
			ini(p).SecurityContext.Capabilities.Add = []corev1.Capability{"CHOWN", "SYS_ADMIN"}
		}},
		{"proc mount", func(p *corev1.Pod) {
			pm := corev1.UnmaskedProcMount
			ctr(p).SecurityContext.ProcMount = &pm
			p.Spec.HostUsers = &no
		}},
		// Resources.
		{"no memory limit", func(p *corev1.Pod) { delete(ctr(p).Resources.Limits, corev1.ResourceMemory) }},
		{"cpu above class l", func(p *corev1.Pod) { ctr(p).Resources.Limits[corev1.ResourceCPU] = q("3") }},
		{"memory above class l", func(p *corev1.Pod) {
			ctr(p).Resources.Limits[corev1.ResourceMemory] = q("9Gi")
			ctr(p).Resources.Requests[corev1.ResourceMemory] = q("9Gi")
		}},
		{"memory request below limit", func(p *corev1.Pod) { ctr(p).Resources.Requests[corev1.ResourceMemory] = q("256Mi") }},
		{"extra resource", func(p *corev1.Pod) { ctr(p).Resources.Limits["nvidia.com/gpu"] = q("1") }},
		{"init memory above main", func(p *corev1.Pod) {
			ini(p).Resources.Limits[corev1.ResourceMemory] = q("4Gi")
			ini(p).Resources.Requests[corev1.ResourceMemory] = q("4Gi")
		}},
		// Volumes.
		{"host path volume", func(p *corev1.Pod) {
			p.Spec.Volumes = append(p.Spec.Volumes, corev1.Volume{Name: "host", VolumeSource: corev1.VolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/"}}})
		}},
		{"tmp in memory", func(p *corev1.Pod) { vol(p, "tmp").EmptyDir.Medium = corev1.StorageMediumMemory }},
		{"tmp above class l", func(p *corev1.Pod) { vol(p, "tmp").EmptyDir.SizeLimit = new(q("20Gi")) }},
		{"containerbase without size limit", func(p *corev1.Pod) { vol(p, "containerbase").EmptyDir.SizeLimit = nil }},
		{"secret of another name", func(p *corev1.Pod) { vol(p, "job").Secret.SecretName = "plumbline-job-other" }},
		{"secret mode", func(p *corev1.Pod) { vol(p, "job").Secret.DefaultMode = new(int32(0o644)) }},
		{"secret items", func(p *corev1.Pod) {
			vol(p, "job").Secret.Items = []corev1.KeyToPath{{Key: "env", Path: "env"}}
		}},
	}
	for _, c := range jobCases {
		t.Run("job/"+c.name, func(t *testing.T) {
			t.Parallel()
			p := exactJobPod(t, jobID)
			c.mutate(p)
			expectRefused(t, p)
		})
	}

	checkCases := []struct {
		name   string
		mutate func(*corev1.Pod)
	}{
		{"other command", func(p *corev1.Pod) {
			ctr(p).Command = []string{"/usr/local/sbin/renovate-entrypoint.sh", "renovate-config-validator"}
		}},
		{"other env", func(p *corev1.Pod) { ctr(p).Env[1].Value = "job" }},
		{"extra env", func(p *corev1.Pod) { ctr(p).Env = append(ctr(p).Env, corev1.EnvVar{Name: "LOG_LEVEL", Value: "debug"}) }},
		{"no mode env", func(p *corev1.Pod) { ctr(p).Env = ctr(p).Env[:1] }},
		{"other secret", func(p *corev1.Pod) { vol(p, "job").Secret.SecretName = "plumbline-validate-" + strings.Repeat("0", 16) }},
		{"job label", func(p *corev1.Pod) { p.Labels["plumbline.h3x.cat/job"] = "x" }},
		{"class m", func(p *corev1.Pod) { p.Labels["plumbline.h3x.cat/class"] = "m" }},
		{"deadline above 300", func(p *corev1.Pod) { p.Spec.ActiveDeadlineSeconds = new(int64(301)) }},
		{"memory above class s", func(p *corev1.Pod) {
			ctr(p).Resources.Limits[corev1.ResourceMemory] = q("4Gi")
			ctr(p).Resources.Requests[corev1.ResourceMemory] = q("4Gi")
		}},
	}
	for _, c := range checkCases {
		t.Run("validate/"+c.name, func(t *testing.T) {
			t.Parallel()
			p := exactCheckPod(t, checksum)
			c.mutate(p)
			expectRefused(t, p)
		})
	}
}

// expectRefused checks that the policy plumbline-job-pods, not another
// admission step, refuses the Pod: each message of Spec 5.8.1 starts with
// "plumbline-jobs:".
func expectRefused(t *testing.T, p *corev1.Pod) {
	t.Helper()
	var err error
	for try := 0; try < 3; try++ {
		if err = admit(t, p); err == nil || !strings.Contains(err.Error(), "connection refused") {
			break
		}
		time.Sleep(time.Second)
	}
	if err == nil {
		t.Fatalf("the policy admitted the Pod")
	}
	if !strings.Contains(err.Error(), "plumbline-job-pods") || !strings.Contains(err.Error(), "plumbline-jobs:") {
		t.Fatalf("refused, but not by the policy plumbline-job-pods: %v", err)
	}
}
