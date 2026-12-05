package rbac

import (
	"testing"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// UT-11 (Spec 8.4 "GitHub map"): the membership roles.
func TestOrgScope(t *testing.T) {
	for role, want := range map[string]auth.Scope{
		"admin": auth.ScopeOrgWrite, "member": auth.ScopeOrgRead, "billing_manager": auth.ScopeOrgRead,
		"": auth.ScopeNone, "owner": auth.ScopeNone,
	} {
		if got := OrgScope(role); got != want {
			t.Errorf("%q: %v, want %v", role, got, want)
		}
	}
}

// UT-11 (Spec 8.4 "GitHub map", U-33): role_name first; triage follows
// rbac.githubTriageScope; a custom role maps from permission.
func TestRepoScope(t *testing.T) {
	for _, tc := range []struct {
		role, perm, triage string
		want               auth.Scope
	}{
		{"admin", "admin", "repo:read", auth.ScopeRepoWrite},
		{"maintain", "write", "repo:read", auth.ScopeRepoWrite},
		{"write", "write", "repo:read", auth.ScopeRepoWrite},
		{"triage", "read", "repo:read", auth.ScopeRepoRead},
		{"triage", "read", "", auth.ScopeRepoRead},
		{"triage", "read", "repo:write", auth.ScopeRepoWrite},
		{"read", "read", "repo:write", auth.ScopeRepoRead},
		{"security-manager", "admin", "repo:read", auth.ScopeRepoWrite},
		{"releaser", "write", "repo:read", auth.ScopeRepoWrite},
		{"auditor", "read", "repo:read", auth.ScopeRepoRead},
		{"nobody", "none", "repo:read", auth.ScopeNone},
		{"", "", "repo:read", auth.ScopeNone},
	} {
		if got := RepoScope(tc.role, tc.perm, tc.triage); got != tc.want {
			t.Errorf("%q/%q/%q: %v, want %v", tc.role, tc.perm, tc.triage, got, tc.want)
		}
	}
}

// UT-11 (Spec 8.4 "Lookup method"): the highest true value of the
// permissions object gives the scope.
func TestRepoScopeFromPermissions(t *testing.T) {
	for _, tc := range []struct {
		p      Permissions
		triage string
		want   auth.Scope
	}{
		{Permissions{Admin: true, Pull: true}, "repo:read", auth.ScopeRepoWrite},
		{Permissions{Maintain: true}, "repo:read", auth.ScopeRepoWrite},
		{Permissions{Push: true, Triage: true, Pull: true}, "repo:read", auth.ScopeRepoWrite},
		{Permissions{Triage: true, Pull: true}, "repo:read", auth.ScopeRepoRead},
		{Permissions{Triage: true, Pull: true}, "repo:write", auth.ScopeRepoWrite},
		{Permissions{Pull: true}, "repo:write", auth.ScopeRepoRead},
		{Permissions{}, "repo:read", auth.ScopeNone},
	} {
		if got := RepoScopeFromPermissions(tc.p, tc.triage); got != tc.want {
			t.Errorf("%+v/%s: %v, want %v", tc.p, tc.triage, got, tc.want)
		}
	}
}

// UT-11 (Spec 8.4 "Bitbucket Data Center map", ADR-037): the pure map and
// the rule of the lowest permission of several repositories.
func TestBitbucketMap(t *testing.T) {
	for perm, want := range map[string]auth.Scope{
		"REPO_READ": auth.ScopeRepoRead, "REPO_WRITE": auth.ScopeRepoWrite, "REPO_ADMIN": auth.ScopeRepoWrite,
		"PROJECT_READ": auth.ScopeOrgRead, "PROJECT_WRITE": auth.ScopeOrgWrite, "PROJECT_ADMIN": auth.ScopeOrgWrite,
		"repo_read": auth.ScopeNone, "": auth.ScopeNone, "SYS_ADMIN": auth.ScopeNone,
	} {
		if got := BitbucketScope(perm); got != want {
			t.Errorf("%q: %v, want %v", perm, got, want)
		}
	}
	for _, tc := range []struct {
		in   []auth.Scope
		want auth.Scope
	}{
		{nil, auth.ScopeNone},
		{[]auth.Scope{auth.ScopeRepoWrite}, auth.ScopeRepoWrite},
		{[]auth.Scope{auth.ScopeRepoWrite, auth.ScopeRepoRead, auth.ScopeRepoWrite}, auth.ScopeRepoRead},
		{[]auth.Scope{auth.ScopeRepoWrite, auth.ScopeNone}, auth.ScopeNone},
		{[]auth.Scope{auth.ScopeOrgWrite, auth.ScopeRepoWrite}, auth.ScopeRepoWrite},
		{[]auth.Scope{auth.ScopeOrgRead, auth.ScopeRepoWrite}, auth.ScopeNone},
	} {
		if got := LowestRepoScope(tc.in...); got != tc.want {
			t.Errorf("%v: %v, want %v", tc.in, got, tc.want)
		}
	}
}
