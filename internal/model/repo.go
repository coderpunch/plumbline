package model

import (
	"regexp"
	"strings"
)

// RepoStatus is the column repo.status (Spec 3.2.4). "new" and
// "kernel-out-of-memory" are internal values; EEStatus gives the EE view.
type RepoStatus string

const (
	RepoStatusNew               RepoStatus = "new" // no finished job (U-07)
	RepoStatusActivated         RepoStatus = "activated"
	RepoStatusDisabled          RepoStatus = "disabled"
	RepoStatusOnboarded         RepoStatus = "onboarded"
	RepoStatusOnboarding        RepoStatus = "onboarding"
	RepoStatusUnknown           RepoStatus = "unknown"
	RepoStatusFailed            RepoStatus = "failed"
	RepoStatusResourceLimit     RepoStatus = "resource-limit"
	RepoStatusTimeout           RepoStatus = "timeout"
	RepoStatusKernelOutOfMemory RepoStatus = "kernel-out-of-memory" // internal (ADR-022)
)

// RepoStatuses lists the values in the order of the CHECK list of repo.status.
var RepoStatuses = []RepoStatus{
	RepoStatusNew, RepoStatusActivated, RepoStatusDisabled, RepoStatusOnboarded, RepoStatusOnboarding,
	RepoStatusUnknown, RepoStatusFailed, RepoStatusResourceLimit, RepoStatusTimeout, RepoStatusKernelOutOfMemory,
}

// Valid reports whether s is a value of the CHECK list of repo.status.
func (s RepoStatus) Valid() bool { return contains(RepoStatuses, s) }

// EEStatus is the EE RepositoryStatus of s (Spec 5.9.5, EE-080): "new" shows
// as "unknown" and "kernel-out-of-memory" as "resource-limit".
func (s RepoStatus) EEStatus() RepoStatus {
	switch s {
	case RepoStatusNew:
		return RepoStatusUnknown
	case RepoStatusKernelOutOfMemory:
		return RepoStatusResourceLimit
	}
	return s
}

// RepoStatusesForEE is the inverse of EEStatus for a filter on the EE
// RepositoryStatus (Spec 7.3.5; Design choice: M3 Q-41): "unknown" selects
// the internal values new and unknown, "resource-limit" selects
// resource-limit and kernel-out-of-memory, and each other EE value selects
// itself. ok is false for a value that is not an EE RepositoryStatus (new
// and kernel-out-of-memory are internal values).
func RepoStatusesForEE(ee string) ([]RepoStatus, bool) {
	switch s := RepoStatus(ee); s {
	case RepoStatusUnknown:
		return []RepoStatus{RepoStatusNew, RepoStatusUnknown}, true
	case RepoStatusResourceLimit:
		return []RepoStatus{RepoStatusResourceLimit, RepoStatusKernelOutOfMemory}, true
	case RepoStatusNew, RepoStatusKernelOutOfMemory:
		return nil, false
	default:
		if s.Valid() {
			return []RepoStatus{s}, true
		}
		return nil, false
	}
}

// RepoState is the column repo.state (Spec 3.2.4). The EE value
// "org-suspended" is derived by the API, not stored.
type RepoState string

const (
	RepoInstalled RepoState = "installed"
	RepoRemoved   RepoState = "removed"
)

// RepoStates lists the values of the CHECK list of repo.state.
var RepoStates = []RepoState{RepoInstalled, RepoRemoved}

// Valid reports whether s is a value of the CHECK list of repo.state.
func (s RepoState) Valid() bool { return contains(RepoStates, s) }

// DisabledReason is the column repo.disabled_reason (Spec 3.2.4, Spec 4.3).
type DisabledReason string

const (
	DisabledByFilter   DisabledReason = "filter"
	DisabledArchived   DisabledReason = "archived"
	DisabledByPlatform DisabledReason = "platform-disabled"
	DisabledByRule     DisabledReason = "rule"
)

// DisabledReasons lists the values of the CHECK list of repo.disabled_reason.
var DisabledReasons = []DisabledReason{DisabledByFilter, DisabledArchived, DisabledByPlatform, DisabledByRule}

// Valid reports whether r is a value of the CHECK list of repo.disabled_reason.
func (r DisabledReason) Valid() bool { return contains(DisabledReasons, r) }

var (
	// repoNameTwo is the GitHub and Bitbucket DC rule of Spec 4.5.2 step 2
	// (prototype:internal/hook/hook.go:L193-L218).
	repoNameTwo = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	// repoNameMany is the GitLab rule of Spec 4.5.2 step 2 (ADR-032) and the
	// CHECK of repo.full_name (Spec 3.2.4).
	repoNameMany = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)
)

// ValidRepoName reports whether name is a safe repository full name
// (Spec 4.5.2 step 2, Spec 3.2.4 CHECK of repo.full_name). The name is not
// the queue key: the queue keys a repository by repo.id (Spec 4.5.9 RepoKey,
// Spec 3.3.13). With nested false,
// the name has exactly two segments (GitHub, Bitbucket DC). With nested true,
// it has two or more (GitLab groups). No segment can be "." or "..": each
// segment is a safe path segment of the log key (Spec 3.5.3).
func ValidRepoName(name string, nested bool) bool {
	re := repoNameTwo
	if nested {
		re = repoNameMany
	}
	if !re.MatchString(name) {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// tenantIDRe is the tenant ID rule of tenants[].id (Spec 9.2). It also meets
// the CHECK of tenant.id (Spec 3.2.4).
var tenantIDRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidTenantID reports whether id is a valid tenants[].id (Spec 9.2).
func ValidTenantID(id string) bool { return tenantIDRe.MatchString(id) }

// MainQueue is the default worker queue (Spec 3.2.5, U-22).
const MainQueue = "main"

// queueNameRe is the CHECK of worker_queue.name (Spec 3.2.5, OA QueueName).
var queueNameRe = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// ValidQueueName reports whether name is a valid worker queue name: the
// pattern of OA QueueName and not one of the reserved names "all" and "null"
// (Spec 3.2.5, OA:L2344-L2363).
func ValidQueueName(name string) bool {
	return queueNameRe.MatchString(name) && name != "all" && name != "null"
}
