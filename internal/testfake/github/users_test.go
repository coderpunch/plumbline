package github

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func userGet(t *testing.T, s *Server, token, path string) (*http.Response, any) {
	t.Helper()
	u := path
	if !strings.HasPrefix(path, "http") {
		u = s.URL + s.cfg.Prefix + path
	}
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp, body
}

var fakeUsers = []User{
	{ID: 1, Login: "owner", Token: "ghp_owner", Orgs: map[string]string{"acme": "admin", "beta": "member", "corp": "billing_manager"},
		Repos: map[string]RepoAccess{"acme/app": {RoleName: "admin"}}},
	{ID: 2, Login: "reader", Token: "ghp_reader", Orgs: map[string]string{"acme": "member"},
		Repos: map[string]RepoAccess{"acme/app": {RoleName: "read"}, "acme/tool": {RoleName: "maintain"}, "acme/x": {RoleName: "auditor", Permission: "read"}}},
	{ID: 3, Login: "fine", Token: "github_pat_fine", Kind: TokenFineGrained, Owner: "beta",
		Orgs: map[string]string{"acme": "admin", "beta": "admin"}, Repos: map[string]RepoAccess{"acme/app": {RoleName: "admin"}}},
}

// The user-token routes of the RBAC calls (Spec 8.4): GET /user, the
// memberships with Link pagination and the page-size knob, the token kinds,
// the two repository lookups and the SP-21 refusal knob.
func TestUserRoutes(t *testing.T) {
	s := New(t, Config{Users: fakeUsers, MembershipPageSize: 2,
		Installations: []Installation{{ID: 9, Account: "acme", Repos: []Repo{{ID: 90, FullName: "acme/open"}, {ID: 91, FullName: "acme/app", Private: true}}}}})

	resp, body := userGet(t, s, "ghp_owner", "/user")
	if resp.StatusCode != 200 || body.(map[string]any)["login"] != "owner" || body.(map[string]any)["id"] != float64(1) {
		t.Fatalf("GET /user %d %v", resp.StatusCode, body)
	}
	if resp, _ := userGet(t, s, "ghp_nobody", "/user"); resp.StatusCode != 401 {
		t.Fatalf("unknown token %d", resp.StatusCode)
	}

	resp, body = userGet(t, s, "ghp_owner", "/user/memberships/orgs?state=active&per_page=100")
	link := resp.Header.Get("Link")
	if items := body.([]any); len(items) != 2 || !strings.Contains(link, `rel="next"`) || !strings.Contains(link, "page=2") {
		t.Fatalf("page 1: %v %q", body, link)
	}
	next := strings.Trim(strings.Split(link, ";")[0], "<>")
	resp, body = userGet(t, s, "ghp_owner", next)
	items := body.([]any)
	if len(items) != 1 || resp.Header.Get("Link") != "" || items[0].(map[string]any)["role"] != "billing_manager" {
		t.Fatalf("page 2: %v", body)
	}
	if _, body := userGet(t, s, "github_pat_fine", "/user/memberships/orgs"); len(body.([]any)) != 1 {
		t.Fatalf("a fine-grained token sees only its owner: %v", body)
	}

	for _, tc := range []struct {
		token, path string
		status      int
		perm, role  string
	}{
		{"ghp_reader", "/repos/acme/app/collaborators/reader/permission", 200, "read", "read"},
		{"ghp_reader", "/repos/acme/tool/collaborators/reader/permission", 200, "write", "maintain"},
		{"ghp_reader", "/repos/acme/x/collaborators/reader/permission", 200, "read", "auditor"},
		{"ghp_reader", "/repos/acme/open/collaborators/reader/permission", 200, "read", "read"},
		{"ghp_reader", "/repos/acme/secret/collaborators/reader/permission", 404, "", ""},
		{"github_pat_fine", "/repos/acme/app/collaborators/fine/permission", 404, "", ""},
	} {
		resp, body := userGet(t, s, tc.token, tc.path)
		if resp.StatusCode != tc.status {
			t.Fatalf("%s: %d", tc.path, resp.StatusCode)
		}
		if tc.status == 200 {
			m := body.(map[string]any)
			if m["permission"] != tc.perm || m["role_name"] != tc.role {
				t.Fatalf("%s: %v", tc.path, m)
			}
		}
	}
	resp, body = userGet(t, s, "ghp_reader", "/repos/acme/tool")
	perms := body.(map[string]any)["permissions"].(map[string]any)
	if resp.StatusCode != 200 || perms["maintain"] != true || perms["admin"] != false || body.(map[string]any)["private"] != true {
		t.Fatalf("GET /repos: %v", body)
	}
	_, body = userGet(t, s, "ghp_reader", "/repos/acme/open")
	if body.(map[string]any)["private"] != false || body.(map[string]any)["permissions"].(map[string]any)["pull"] != true {
		t.Fatalf("public repo: %v", body)
	}

	s.SetCollaboratorPermissionNeedsPush(true)
	if resp, _ := userGet(t, s, "ghp_reader", "/repos/acme/app/collaborators/reader/permission"); resp.StatusCode != 403 {
		t.Fatalf("SP-21 refusal knob: %d", resp.StatusCode)
	}
	if resp, _ := userGet(t, s, "ghp_reader", "/repos/acme/tool/collaborators/reader/permission"); resp.StatusCode != 200 {
		t.Fatalf("push access: %d", resp.StatusCode)
	}
	if n := s.UserCalls("ghp_reader", "GET /repos/{owner}/{repo}/collaborators/{username}/permission"); n != 7 {
		t.Fatalf("calls %d", n)
	}

	revoked := fakeUsers[1]
	revoked.Revoked = true
	s.SetUser(revoked)
	if resp, _ := userGet(t, s, "ghp_reader", "/user"); resp.StatusCode != 401 {
		t.Fatalf("revoked token %d", resp.StatusCode)
	}
}

// FailNextWith gives the status, the headers and the delay of an injected
// failure; a delay without a status answers normally after the delay; the
// GHES prefix works for the user routes.
func TestUserRouteFailures(t *testing.T) {
	s := New(t, Config{Users: fakeUsers, Prefix: "/api/v3"})
	s.FailNextWith("GET /user", Failure{Status: 403, Header: map[string]string{"Retry-After": "12", "X-RateLimit-Remaining": "0"}},
		Failure{Delay: 50 * time.Millisecond})
	resp, _ := userGet(t, s, "ghp_owner", "/user")
	if resp.StatusCode != 403 || resp.Header.Get("Retry-After") != "12" || resp.Header.Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("injected %d %v", resp.StatusCode, resp.Header)
	}
	start := time.Now()
	if resp, _ := userGet(t, s, "ghp_owner", "/user"); resp.StatusCode != 200 || time.Since(start) < 50*time.Millisecond {
		t.Fatalf("delay %d %v", resp.StatusCode, time.Since(start))
	}
	s.FailNextWith("GET /user", Failure{Status: 500, Delay: time.Minute})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.URL+"/api/v3/user", nil)
	req.Header.Set("Authorization", "Bearer ghp_owner")
	if _, err := s.Client().Do(req); err == nil {
		t.Fatal("the delay must outlast the client timeout")
	}
	if n := s.UserCalls("ghp_owner", "GET /user"); n != 3 {
		t.Fatalf("calls %d", n)
	}
}
