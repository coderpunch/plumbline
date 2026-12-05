//go:build cluster

package cluster

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/rbac"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Environment variables of SP-13 (Spec 13.2, FR-AUTH-007).
const (
	envSP13Token = "H3X_SP13_TOKEN" // a token of the test user; never logged
	envSP13User  = "H3X_SP13_USER"  // the login of the test user
	envSP13Repo  = "H3X_SP13_REPO"  // an internal repository, <owner>/<repo>
)

// sp13Record is the record line of SP-13 when the organization has no
// internal repository (Spec 13.2: "if the organization has one").
const sp13Record = "SP-13 record: no internal repository. Copy this line into docs/milestones/M3.md; with an internal repository set " +
	envSP13Token + ", " + envSP13User + " and " + envSP13Repo + " (test/cluster/README.md)"

// TestSP13InternalRepoPermission records the GitHub permission answer for an
// internal repository (SP-13, FR-AUTH-007, Spec 8.4 "GitHub map"). With the
// token of H3X_SP13_USER it reads GET /repos/{owner}/{repo} (visibility
// internal; Spec 8.4: "GitHub gives private: true for an internal
// repository", so the public-repository rule never applies) and the
// collaborator-permission operation of Spec 8.4, and logs the permission,
// role_name, the permissions object and the scope of each lookup (rbac
// maps). With H3X_API_URL, GET /api/v1/repos/{orgRepo} with the same token
// must give 200 for repo:read or higher and 403 for none, with the scope of
// the lookup of the release ("For an internal repository, the permission
// answer decides"); the repository must be
// installed in the App. Without the variables the test skips with the
// record line of an organization without an internal repository. The token
// is never logged.
func TestSP13InternalRepoPermission(t *testing.T) {
	token, user, repo := os.Getenv(envSP13Token), os.Getenv(envSP13User), os.Getenv(envSP13Repo)
	if strings.TrimSpace(token) == "" || strings.TrimSpace(user) == "" || strings.TrimSpace(repo) == "" {
		t.Skip(sp13Record)
	}
	token, user, repo = strings.TrimSpace(token), strings.TrimSpace(user), strings.TrimSpace(repo)

	repoScope, visibility, private := githubRepoScope(t, token, repo)
	t.Logf("GET /repos/%s: visibility %q, private %v, scope from permissions %s", repo, visibility, private, repoScope)
	if visibility != "internal" {
		t.Fatalf("%s has the visibility %q: SP-13 needs an internal repository that the token can read", repo, visibility)
	}
	if !private {
		t.Errorf("%s: private is false for an internal repository; Spec 8.4 reads private = true for it (the public-repository rule must not apply)", repo)
	}

	status, body := githubAPI(t, token, http.MethodGet, "/repos/"+repo+"/collaborators/"+url.PathEscape(user)+"/permission", nil)
	permScope := auth.ScopeNone
	switch status {
	case http.StatusOK:
		var res struct {
			Permission string `json:"permission"`
			RoleName   string `json:"role_name"`
		}
		if err := json.Unmarshal(body, &res); err != nil {
			t.Fatalf("permission answer: %v", err)
		}
		permScope = rbac.RepoScope(res.RoleName, res.Permission, "")
		t.Logf("permission operation: 200, %s, scope %s", sp21Answer("permission", body), permScope)
	case http.StatusForbidden, http.StatusNotFound:
		t.Logf("permission operation: %d, %s, scope none (Spec 8.4: 403 or 404 gives none)", status, sp21Answer("permission", body))
	default:
		t.Fatalf("permission operation: %d: no usable answer", status)
	}
	if permScope != repoScope {
		t.Logf("the two lookups differ: the permission operation gives %s, GET /repos gives %s (record it; Spec 8.4 uses the permission operation)", permScope, repoScope)
	}

	base := strings.TrimRight(getenvDefault(envAPIURL, ""), "/")
	if base == "" {
		t.Logf("Plumbline check: skipped (set %s)", envAPIURL)
		return
	}
	got, answer := api{base: base}.callAuth(t, "Bearer "+token, http.MethodGet, "/api/v1/repos/"+repo)
	// The scope of the lookup that the release uses (Spec 8.4 "Lookup
	// method", the release constant rbac.LookupMethod).
	scope := permScope
	if rbac.LookupMethod == rbac.LookupRepoPermissions {
		scope = repoScope
	}
	want := http.StatusForbidden
	if scope >= auth.ScopeRepoRead {
		want = http.StatusOK
	}
	t.Logf("Plumbline GET /api/v1/repos/%s: %d, want %d", repo, got, want)
	if got != want {
		t.Errorf("Plumbline GET /api/v1/repos/%s with the token: %d %.300s, want %d (scope %s, Spec 8.4)", repo, got, answer, want, scope)
	}
}
