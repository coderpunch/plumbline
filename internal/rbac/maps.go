package rbac

import (
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// The pure maps of Spec 8.4 from platform answers to scopes.

// OrgScope maps the role of an active GitHub organization membership
// (Spec 8.4 "GitHub map"): admin gives org:write; member and
// billing_manager give org:read; no active membership (any other value,
// also "") gives none.
func OrgScope(role string) auth.Scope {
	switch role {
	case "admin":
		return auth.ScopeOrgWrite
	case "member", "billing_manager":
		return auth.ScopeOrgRead
	}
	return auth.ScopeNone
}

// triageScope is the scope of the GitHub role triage: repo:read (U-33),
// or repo:write with rbac.githubTriageScope: repo:write (the OpenAPI rule).
func triageScope(githubTriageScope string) auth.Scope {
	if githubTriageScope == "repo:write" {
		return auth.ScopeRepoWrite
	}
	return auth.ScopeRepoRead
}

// RepoScope maps the answer of GET
// /repos/{owner}/{repo}/collaborators/{username}/permission (Spec 8.4):
// role_name admin, maintain and write give repo:write; triage follows
// githubTriageScope (U-33); read gives repo:read; another value (a custom
// role) maps from permission: admin and write give repo:write, read gives
// repo:read, none (or another value) gives none.
func RepoScope(roleName, permission, githubTriageScope string) auth.Scope {
	switch roleName {
	case "admin", "maintain", "write":
		return auth.ScopeRepoWrite
	case "triage":
		return triageScope(githubTriageScope)
	case "read":
		return auth.ScopeRepoRead
	}
	switch permission {
	case "admin", "write":
		return auth.ScopeRepoWrite
	case "read":
		return auth.ScopeRepoRead
	}
	return auth.ScopeNone
}

// Permissions is the permissions object of GET /repos/{owner}/{repo}.
type Permissions struct {
	Admin    bool `json:"admin"`
	Maintain bool `json:"maintain"`
	Push     bool `json:"push"`
	Triage   bool `json:"triage"`
	Pull     bool `json:"pull"`
}

// RepoScopeFromPermissions maps the permissions object of GET
// /repos/{owner}/{repo} (Spec 8.4 "Lookup method"): the highest value that
// is true gives the scope; admin, maintain and push give repo:write; triage
// follows the U-33 rule; pull gives repo:read; no true value gives none.
func RepoScopeFromPermissions(p Permissions, githubTriageScope string) auth.Scope {
	switch {
	case p.Admin, p.Maintain, p.Push:
		return auth.ScopeRepoWrite
	case p.Triage:
		return triageScope(githubTriageScope)
	case p.Pull:
		return auth.ScopeRepoRead
	}
	return auth.ScopeNone
}

// BitbucketScope maps a Bitbucket Data Center permission (Spec 8.4
// "Bitbucket Data Center map", M7): REPO_READ gives repo:read; REPO_WRITE
// and REPO_ADMIN give repo:write; PROJECT_READ gives org:read;
// PROJECT_WRITE and PROJECT_ADMIN give org:write; another value gives none.
// The calls come in M7; the map is a pure function from M3 (ADR-037).
func BitbucketScope(permission string) auth.Scope {
	switch permission {
	case "REPO_READ":
		return auth.ScopeRepoRead
	case "REPO_WRITE", "REPO_ADMIN":
		return auth.ScopeRepoWrite
	case "PROJECT_READ":
		return auth.ScopeOrgRead
	case "PROJECT_WRITE", "PROJECT_ADMIN":
		return auth.ScopeOrgWrite
	}
	return auth.ScopeNone
}

// LowestRepoScope is the rule of Bitbucket Data Center for a request about
// more than one repository: the lowest permission applies (Spec 8.2,
// Spec 8.4, r1 EE-173). Each item is the scope of the caller on one
// repository; the result is a repository scope (none, repo:read or
// repo:write). No item gives none.
//
// Design choice: an item org:write counts as repo:write and an item
// org:read as none, the rules of Spec 8.4 "Scopes and the rule" (org:write
// includes repo:write on each repository; org:read gives no repository
// scope).
func LowestRepoScope(scopes ...auth.Scope) auth.Scope {
	if len(scopes) == 0 {
		return auth.ScopeNone
	}
	low := repoLevel(scopes[0])
	for _, s := range scopes[1:] {
		low = min(low, repoLevel(s))
	}
	return [...]auth.Scope{auth.ScopeNone, auth.ScopeRepoRead, auth.ScopeRepoWrite}[low]
}

// repoLevel is the repository level of a scope: 0 none, 1 repo:read, 2
// repo:write (org:write includes repo:write, Spec 8.4).
func repoLevel(s auth.Scope) int {
	switch s {
	case auth.ScopeRepoRead:
		return 1
	case auth.ScopeRepoWrite, auth.ScopeOrgWrite:
		return 2
	}
	return 0
}

// orgLevel is the organization level of a scope: 0 none, 1 org:read, 2
// org:write.
func orgLevel(s auth.Scope) int {
	switch s {
	case auth.ScopeOrgRead:
		return 1
	case auth.ScopeOrgWrite:
		return 2
	}
	return 0
}
