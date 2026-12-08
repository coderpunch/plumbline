//go:build cluster

package cluster

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/rbac"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Helpers of the RBAC tests with real GitHub tokens: SP-21, ET-09 and SP-13
// (Spec 8.4). The tokens are never logged and never part of an error.

// accessRepos parses a value of the form read=<owner>/<repo>,write=<owner>/<repo>,...
// of the variable name and fails if one of the required access names has no
// repository.
func accessRepos(t *testing.T, name, value string, required ...string) map[string]string {
	t.Helper()
	repos := map[string]string{}
	for _, item := range list(value) {
		access, repo, ok := strings.Cut(item, "=")
		if !ok || strings.Count(repo, "/") != 1 {
			t.Fatalf("%s: %q is not <access>=<owner>/<repo>", name, item)
		}
		repos[access] = repo
	}
	for _, access := range required {
		if repos[access] == "" {
			t.Fatalf("%s has no %s=<owner>/<repo>", name, access)
		}
	}
	return repos
}

// callAuth sends one request to plumbline-api with the Authorization value
// authz (Spec 8.2: "Bearer <token>"; "" sends no header).
func (a api) callAuth(t *testing.T, authz, method, path string) (int, []byte) {
	t.Helper()
	h := http.Header{}
	if authz != "" {
		h.Set("Authorization", authz)
	}
	status, body, err := doHTTP(method, a.base+path, h, nil)
	if err != nil {
		t.Fatalf("plumbline-api: %v", err)
	}
	return status, body
}

// githubRepoScope is the scope of the token owner on repo from the
// permissions object of GET /repos/{owner}/{repo} (Spec 8.4 "Lookup method";
// rbac.RepoScopeFromPermissions with the U-33 default for triage). A 403 or
// 404 gives none. It also returns the visibility and private fields.
func githubRepoScope(t *testing.T, token, repo string) (scope auth.Scope, visibility string, private bool) {
	t.Helper()
	status, body := githubAPI(t, token, http.MethodGet, "/repos/"+repo, nil)
	switch status {
	case http.StatusOK:
	case http.StatusForbidden, http.StatusNotFound:
		return auth.ScopeNone, "", false
	default:
		t.Fatalf("GitHub GET /repos/%s: %d", repo, status)
	}
	var res struct {
		Visibility  string           `json:"visibility"`
		Private     bool             `json:"private"`
		Permissions rbac.Permissions `json:"permissions"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("GitHub GET /repos/%s: %v", repo, err)
	}
	return rbac.RepoScopeFromPermissions(res.Permissions, ""), res.Visibility, res.Private
}

// githubOrgScope is the scope of the token owner on org from GET
// /user/memberships/orgs?state=active&per_page=100 (Spec 8.4 "GitHub map",
// rbac.OrgScope). No active membership gives none.
func githubOrgScope(t *testing.T, token, org string) auth.Scope {
	t.Helper()
	status, body := githubAPI(t, token, http.MethodGet, "/user/memberships/orgs?state=active&per_page=100", nil)
	if status != http.StatusOK {
		t.Fatalf("GitHub GET /user/memberships/orgs: %d (a fine-grained token needs the organization permission Members: Read-only, Spec 8.2)", status)
	}
	var res []struct {
		Role         string `json:"role"`
		Organization struct {
			Login string `json:"login"`
		} `json:"organization"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("GitHub GET /user/memberships/orgs: %v", err)
	}
	for _, m := range res {
		if strings.EqualFold(m.Organization.Login, org) {
			return rbac.OrgScope(m.Role)
		}
	}
	return auth.ScopeNone
}

// ownerOf returns the organization part of <owner>/<repo>.
func ownerOf(repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}
