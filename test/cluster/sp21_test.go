//go:build cluster

package cluster

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestSP21PermissionLookup records the permission lookup with a user token
// (SP-21, FR-AUTH-007). With a fine-grained token and a classic token of the
// test user H3X_SP21_USER, it calls the collaborator-permission operation
// (GET /repos/{owner}/{repo}/collaborators/{username}/permission) for that
// user and GET /repos/{owner}/{repo}, for one repository with read, one with
// write and one without access (H3X_SP21_REPOS: read=<repo>,write=<repo>,
// none=<repo>). It logs each status and the permissions object. The result
// selects the lookup method of Spec 8.4 before the RBAC work of M3
// (ADR-034). SP-21 is a record: the test fails only if a call gives no
// answer. The tokens are never logged.
func TestSP21PermissionLookup(t *testing.T) {
	v := need(t, envSP21FineToken, envSP21Classic, envSP21User, envSP21Repos)
	repos := map[string]string{}
	for _, item := range list(v[envSP21Repos]) {
		access, repo, ok := strings.Cut(item, "=")
		if !ok {
			t.Fatalf("%s: %q is not <access>=<owner>/<repo>", envSP21Repos, item)
		}
		repos[access] = repo
	}
	for _, access := range []string{"read", "write", "none"} {
		if repos[access] == "" {
			t.Fatalf("%s has no %s=<owner>/<repo>", envSP21Repos, access)
		}
	}
	user := v[envSP21User]
	tokens := []struct{ kind, value string }{{"fine-grained", v[envSP21FineToken]}, {"classic", v[envSP21Classic]}}
	t.Logf("%-13s %-6s %-40s %-14s %6s %s", "token", "access", "repository", "operation", "status", "answer")
	for _, tok := range tokens {
		for _, access := range []string{"read", "write", "none"} {
			repo := repos[access]
			calls := []struct{ name, path string }{
				{"permission", "/repos/" + repo + "/collaborators/" + url.PathEscape(user) + "/permission"},
				{"repository", "/repos/" + repo},
			}
			for _, c := range calls {
				status, body := githubAPI(t, tok.value, http.MethodGet, c.path, nil)
				t.Logf("%-13s %-6s %-40s %-14s %6d %s", tok.kind, access, repo, c.name, status, sp21Answer(c.name, body))
			}
		}
	}
}

// sp21Answer keeps the parts of an answer that SP-21 records: permission and
// role_name of the permission operation, the permissions object of the
// repository, or the message of an error.
func sp21Answer(op string, body []byte) string {
	var res struct {
		Permission  string          `json:"permission"`
		RoleName    string          `json:"role_name"`
		Permissions json.RawMessage `json:"permissions"`
		Message     string          `json:"message"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return "no JSON answer"
	}
	switch {
	case res.Message != "":
		return "message " + res.Message
	case op == "permission":
		return "permission " + res.Permission + ", role_name " + res.RoleName + ", user.permissions " + string(res.Permissions)
	default:
		return "permissions " + string(res.Permissions)
	}
}
