package jobpod

import (
	"fmt"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/coderpunch/plumbline/internal/config"
)

// JobPod is the input of the Pod of one job attempt (Spec 5.2.2).
type JobPod struct {
	JobID      string // the job ID; must match ^[a-z0-9][a-z0-9-]{0,47}$
	Tenant     string // label plumbline.h3x.cat/tenant
	Pool       string // label plumbline.h3x.cat/pool
	Repository string // annotation plumbline.h3x.cat/repository, <org>/<repo>
	Attempt    int    // annotation plumbline.h3x.cat/attempt: 1 or 2
	Epoch      int64  // annotation plumbline.h3x.cat/epoch: leader epoch of the create
	Egress     string // label plumbline.h3x.cat/egress: public443 or allowlist

	Class string           // label plumbline.h3x.cat/class: s, m or l
	Size  config.SizeClass // limits.classes[Class] (Spec 5.6.1)

	// Image is the image reference of the pool with its digest, for both
	// containers (Spec 5.2.3).
	Image string
	// TimeoutMinutes is the effective jobTimeoutMinutes of the job (Spec 5.6.3).
	TimeoutMinutes int
	// TerminationGrace is limits.jobTerminationGrace (Spec 5.1.6).
	TerminationGrace time.Duration
}

// BuildJobPod returns the Pod of Spec 5.2.2 for one job attempt.
func BuildJobPod(in JobPod) (*corev1.Pod, error) {
	if err := validJobID(in.JobID); err != nil {
		return nil, err
	}
	if in.Class != "s" && in.Class != "m" && in.Class != "l" {
		return nil, fmt.Errorf("jobpod: size class %q is not s, m or l (Spec 5.6.1)", in.Class)
	}
	if in.Egress != "public443" && in.Egress != "allowlist" {
		return nil, fmt.Errorf("jobpod: egress profile %q is not public443 or allowlist (Spec 5.7)", in.Egress)
	}
	if in.Attempt != 1 && in.Attempt != 2 {
		return nil, fmt.Errorf("jobpod: attempt %d is not 1 or 2 (Spec 5.10.2)", in.Attempt)
	}
	if in.Repository == "" {
		return nil, fmt.Errorf("jobpod: the repository is empty")
	}
	for k, v := range map[string]string{LabelTenant: in.Tenant, LabelPool: in.Pool} {
		if errs := validation.IsValidLabelValue(v); len(errs) > 0 || v == "" {
			return nil, fmt.Errorf("jobpod: label %s value %q is not valid: %v", k, v, errs)
		}
	}
	deadline, err := ActiveDeadlineSeconds(in.TimeoutMinutes)
	if err != nil {
		return nil, err
	}
	res, err := resourcesOf(in.Size, jobCaps)
	if err != nil {
		return nil, err
	}
	name := JobName(in.JobID)
	meta := metav1.ObjectMeta{
		Name:      name,
		Namespace: Namespace,
		Labels: map[string]string{
			LabelName:   NameValue,
			LabelKind:   KindJob,
			LabelJob:    in.JobID,
			LabelTenant: in.Tenant,
			LabelPool:   in.Pool,
			LabelClass:  in.Class,
			LabelEgress: in.Egress,
		},
		Annotations: map[string]string{
			AnnotRepo:    in.Repository,
			AnnotAttempt: strconv.Itoa(in.Attempt),
			AnnotEpoch:   itoa(in.Epoch),
		},
	}
	return buildPod(meta, in.Image, deadline, in.TerminationGrace, res, nil)
}

// CheckPod is the input of the configuration check Pod of one pool (Spec 5.16.4).
type CheckPod struct {
	Pool     string // label plumbline.h3x.cat/pool
	Checksum string // the pool checksum of Spec 5.16.2, 64 lower-case hex characters
	Epoch    int64  // annotation plumbline.h3x.cat/epoch
	Image    string // the image reference of the pool, for both containers
	// SizeS is limits.classes.s: a check Pod always has the size class s.
	SizeS            config.SizeClass
	TerminationGrace time.Duration
}

// BuildCheckPod returns the check Pod of Spec 5.16.4: the job Pod of Spec
// 5.2.2 with the name plumbline-validate-<16 hex>, the four labels of the
// second admission shape, only the epoch annotation, the deadline of 300 s,
// the env entry PLUMBLINE_MODE=validate and the resources of class s.
func BuildCheckPod(in CheckPod) (*corev1.Pod, error) {
	name, err := CheckName(in.Checksum)
	if err != nil {
		return nil, err
	}
	if errs := validation.IsValidLabelValue(in.Pool); len(errs) > 0 || in.Pool == "" {
		return nil, fmt.Errorf("jobpod: label %s value %q is not valid: %v", LabelPool, in.Pool, errs)
	}
	res, err := resourcesOf(in.SizeS, checkCaps)
	if err != nil {
		return nil, err
	}
	meta := metav1.ObjectMeta{
		Name:      name,
		Namespace: Namespace,
		Labels: map[string]string{
			LabelName:  NameValue,
			LabelKind:  KindValidate,
			LabelPool:  in.Pool,
			LabelClass: "s",
		},
		Annotations: map[string]string{AnnotEpoch: itoa(in.Epoch)},
	}
	mode := []corev1.EnvVar{{Name: envMode, Value: modeValidate}}
	return buildPod(meta, in.Image, CheckDeadlineSeconds, in.TerminationGrace, res, mode)
}

// buildPod is the template of Spec 5.2.2. extraEnv follows the one entry
// PLUMBLINE_JOB_DIR (Spec 5.8.1: the check Pod has PLUMBLINE_MODE second).
func buildPod(meta metav1.ObjectMeta, image string, deadline int64, grace time.Duration,
	res classResources, extraEnv []corev1.EnvVar) (*corev1.Pod, error) {
	if err := validImage(image); err != nil {
		return nil, err
	}
	graceSec, err := graceSeconds(grace)
	if err != nil {
		return nil, err
	}
	if deadline < minDeadlineSeconds {
		return nil, fmt.Errorf("jobpod: activeDeadlineSeconds %d is below %d (Spec 5.8.1)", deadline, minDeadlineSeconds)
	}
	workMounts := []corev1.VolumeMount{
		{Name: volumeTmp, MountPath: pathTmp},
		{Name: volumeContainerbase, MountPath: pathContainerbase},
	}
	env := append([]corev1.EnvVar{{Name: envJobDir, Value: JobDir}}, extraEnv...)
	return &corev1.Pod{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: meta,
		Spec: corev1.PodSpec{
			RuntimeClassName:              new(RuntimeClass),
			RestartPolicy:                 corev1.RestartPolicyNever,
			ActiveDeadlineSeconds:         new(deadline),
			TerminationGracePeriodSeconds: new(graceSec),
			ServiceAccountName:            ServiceAccount,
			AutomountServiceAccountToken:  new(false),
			EnableServiceLinks:            new(false),
			DNSPolicy:                     corev1.DNSClusterFirst,
			PriorityClassName:             PriorityClass,
			// Spec 5.12.2: the per-node cap with the cluster cap.
			TopologySpreadConstraints: []corev1.TopologySpreadConstraint{{
				MaxSkew:           1,
				TopologyKey:       "kubernetes.io/hostname",
				WhenUnsatisfiable: corev1.DoNotSchedule,
				NodeTaintsPolicy:  new(corev1.NodeInclusionPolicyHonor),
				LabelSelector: &metav1.LabelSelector{
					MatchLabels: map[string]string{LabelName: NameValue},
				},
			}},
			SecurityContext: hardenedPodSecurityContext(),
			InitContainers: []corev1.Container{{
				Name:            InitContainerName,
				Image:           image,
				Command:         []string{"/bin/chown", "12021:12021", pathTmp, pathContainerbase},
				SecurityContext: mergeContainerSecurityContext(prepareSecurityContextOverride()),
				Resources:       res.prepare,
				VolumeMounts:    workMounts,
			}},
			Containers: []corev1.Container{{
				Name:            ContainerName,
				Image:           image,
				Command:         []string{"/usr/local/sbin/renovate-entrypoint.sh", "/usr/local/sbin/plumbline-job"},
				Env:             env,
				SecurityContext: mergeContainerSecurityContext(nil),
				Resources:       res.main,
				VolumeMounts: append(append([]corev1.VolumeMount{}, workMounts...),
					corev1.VolumeMount{Name: volumeJob, MountPath: JobDir, ReadOnly: true}),
			}},
			Volumes: []corev1.Volume{
				{Name: volumeTmp, VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: new(res.tmp)}}},
				{Name: volumeContainerbase, VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: new(res.containerbase)}}},
				{Name: volumeJob, VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{SecretName: meta.Name, DefaultMode: new(secretFileMode)}}},
			},
		},
	}, nil
}
