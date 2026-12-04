// Derived from mogenius/renovate-operator, commit b8be46c,
// file src/internal/renovate/jobDefinitions.go. Copyright (c) 2025 mogenius. MIT License.
// See THIRD_PARTY_NOTICES.md.

package jobpod

import corev1 "k8s.io/api/core/v1"

// Spec 2.8.5: the hardened Pod and container security context and the
// per-field merge of mog:src/internal/renovate/jobDefinitions.go:L356-L450,
// with the values of Spec 5.2.2 and the admission policy of Spec 5.8.1:
//
//   - The Pod context has only seccomp RuntimeDefault. The mogenius Pod
//     context also set the user, the group and fsGroup. Plumbline sets the
//     user on each container, because the init container prepare runs as 0,
//     and has no fsGroup until test T5 (Spec 5.8.2).
//   - The containers have no privileged and no seccompProfile field: the
//     admission policy refuses a privileged field of any value (Spec 5.8.1),
//     and the YAML of Spec 5.2.2 has no container seccomp profile.
//   - readOnlyRootFilesystem is true (EE-212); mogenius had false.
//
// The overrides come from this package only (the init container prepare):
// no configuration setting reaches a security context.

func hardenedPodSecurityContext() *corev1.PodSecurityContext {
	return &corev1.PodSecurityContext{
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
}

// hardenedContainerSecurityContext is the context of the container renovate
// (Spec 5.2.2): user and group 12021 of the image, no root, no privilege
// escalation, a read-only root file system and no capabilities.
func hardenedContainerSecurityContext() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		RunAsUser:                new(int64(12021)),
		RunAsGroup:               new(int64(12021)),
		RunAsNonRoot:             new(true),
		ReadOnlyRootFilesystem:   new(true),
		AllowPrivilegeEscalation: new(false),
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
	}
}

// prepareSecurityContextOverride is the override of the init container
// prepare (Spec 5.2.2): root inside the VM with CHOWN only. The group is not
// set: chown runs as root and needs no group.
func prepareSecurityContextOverride() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		RunAsUser:    new(int64(0)),
		RunAsNonRoot: new(false),
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
			Add:  []corev1.Capability{"CHOWN"},
		},
	}
}

// mergeContainerSecurityContext merges the override over the hardened
// defaults rather than replacing them: overriding one field (the user, say)
// must not silently drop the read-only root and the dropped capabilities
// with it. A field that the override sets wins; for the user fields
// (runAsUser, runAsGroup, runAsNonRoot) an override that sets runAsUser
// takes all three from the override, so that a root user never inherits the
// group or the non-root flag of the image user.
func mergeContainerSecurityContext(override *corev1.SecurityContext) *corev1.SecurityContext {
	defaults := hardenedContainerSecurityContext()
	if override == nil {
		return defaults
	}

	merged := override.DeepCopy()
	if merged.RunAsUser == nil {
		merged.RunAsUser = defaults.RunAsUser
		if merged.RunAsGroup == nil {
			merged.RunAsGroup = defaults.RunAsGroup
		}
		if merged.RunAsNonRoot == nil {
			merged.RunAsNonRoot = defaults.RunAsNonRoot
		}
	}
	if merged.ReadOnlyRootFilesystem == nil {
		merged.ReadOnlyRootFilesystem = defaults.ReadOnlyRootFilesystem
	}
	if merged.AllowPrivilegeEscalation == nil {
		merged.AllowPrivilegeEscalation = defaults.AllowPrivilegeEscalation
	}
	if merged.Capabilities == nil {
		merged.Capabilities = defaults.Capabilities
	}
	return merged
}
