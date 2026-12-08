package github

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// The user-token routes of the fake: the four GitHub calls of the RBAC of
// Spec 8.4 with the personal access token of a caller (GET /user, GET
// /user/memberships/orgs, the collaborator permission and GET
// /repos/{owner}/{repo}), with Link pagination, the two token kinds and the
// failure injection of FailNextWith.

// TokenKind is the kind of a personal access token (Spec 8.2
// githubRoleBasedAccessControl).
type TokenKind string

const (
	// TokenClassic sees every organization and repository of the user.
	TokenClassic TokenKind = "classic"
	// TokenFineGrained has one resource owner (User.Owner). It sees only
	// the membership of that owner and the repositories of that owner; a
	// private repository of another owner answers 404 (Spec 8.2: an outside
	// collaborator must use a classic token).
	TokenFineGrained TokenKind = "fine-grained"
)

// User is a GitHub user of the fake with a personal access token.
type User struct {
	ID    int64
	Login string
	Token string
	Kind  TokenKind // default TokenClassic
	Owner string    // the resource owner of a fine-grained token
	// Orgs maps an organization login to the membership role: admin,
	// member or billing_manager (active memberships only).
	Orgs map[string]string
	// Repos maps a full name "<owner>/<name>" to the access of the user.
	// A public repository of an installation (Repo.Private false) gives
	// read to every user without an entry.
	Repos map[string]RepoAccess
	// Revoked makes each call with the token answer 401.
	Revoked bool
}

// RepoAccess is the access of a user on one repository.
type RepoAccess struct {
	// RoleName is the GitHub role_name: admin, maintain, write, triage,
	// read or a custom role.
	RoleName string
	// Permission is the GitHub permission: admin, write, read or none.
	// Empty: derived from RoleName (maintain gives write, triage read).
	Permission string
}

func (a RepoAccess) permission() string {
	if a.Permission != "" {
		return a.Permission
	}
	switch a.RoleName {
	case "admin":
		return "admin"
	case "maintain", "write":
		return "write"
	case "triage", "read":
		return "read"
	}
	return "none"
}

// permissions is the permissions object of GET /repos/{owner}/{repo}.
func (a RepoAccess) permissions() map[string]bool {
	p := map[string]bool{"admin": false, "maintain": false, "push": false, "triage": false, "pull": false}
	role := a.RoleName
	switch role {
	case "admin", "maintain", "write", "triage", "read":
	default: // a custom role: the base permission
		role = a.permission()
	}
	switch role {
	case "admin":
		p["admin"], p["maintain"], p["push"], p["triage"], p["pull"] = true, true, true, true, true
	case "maintain":
		p["maintain"], p["push"], p["triage"], p["pull"] = true, true, true, true
	case "write":
		p["push"], p["triage"], p["pull"] = true, true, true
	case "triage":
		p["triage"], p["pull"] = true, true
	case "read":
		p["pull"] = true
	}
	return p
}

// AddUser adds a user while the fake runs.
func (s *Server) AddUser(u User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Users = append(s.cfg.Users, u)
}

// SetUser replaces the user with the login of u (for example to change a
// role or to revoke the token).
func (s *Server) SetUser(u User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.cfg.Users {
		if s.cfg.Users[i].Login == u.Login {
			s.cfg.Users[i] = u
			return
		}
	}
	s.cfg.Users = append(s.cfg.Users, u)
}

// SetCollaboratorPermissionNeedsPush changes
// Config.CollaboratorPermissionNeedsPush while the fake runs.
func (s *Server) SetCollaboratorPermissionNeedsPush(v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.CollaboratorPermissionNeedsPush = v
}

// UserCalls returns the calls of the route pattern (for example "GET
// /user") with the token. The fake counts by the SHA-256 of the token.
func (s *Server) UserCalls(token, route string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.userCalls[tokenHash(token)+" "+route]
}

// UserCallsTotal returns all calls of the user-token routes with the token.
func (s *Server) UserCallsTotal(token string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	prefix := tokenHash(token) + " "
	for k, v := range s.userCalls {
		if strings.HasPrefix(k, prefix) {
			n += v
		}
	}
	return n
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Server) countUserCall(token, route string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.userCalls[tokenHash(token)+" "+route]++
}

// userByToken needs s.mu. A revoked token has no user.
func (s *Server) userByToken(token string) *User {
	for i := range s.cfg.Users {
		u := &s.cfg.Users[i]
		if u.Token != "" && u.Token == token && !u.Revoked {
			c := *u
			return &c
		}
	}
	return nil
}

// authenticatedUser serves GET /user.
func (s *Server) authenticatedUser(w http.ResponseWriter, _ *http.Request, a authResult) {
	respond(w, http.StatusOK, map[string]any{"login": a.user.Login, "id": a.user.ID, "type": "User"})
}

// memberships serves GET /user/memberships/orgs?state=active: the active
// memberships of the user in login order, with per_page (capped by
// Config.MembershipPageSize), page and the Link header of GitHub.
func (s *Server) memberships(w http.ResponseWriter, r *http.Request, a authResult) {
	u := a.user
	var orgs []string
	for o := range u.Orgs {
		if u.Kind == TokenFineGrained && !strings.EqualFold(o, u.Owner) {
			continue
		}
		orgs = append(orgs, o)
	}
	slices.SortFunc(orgs, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	if st := r.URL.Query().Get("state"); st != "" && st != "active" {
		orgs = nil
	}
	q := r.URL.Query()
	per, _ := strconv.Atoi(q.Get("per_page"))
	if per <= 0 {
		per = 30
	}
	s.mu.Lock()
	if c := s.cfg.MembershipPageSize; c > 0 && per > c {
		per = c
	}
	s.mu.Unlock()
	n, _ := strconv.Atoi(q.Get("page"))
	if n <= 0 {
		n = 1
	}
	start := min((n-1)*per, len(orgs))
	end := min(start+per, len(orgs))
	out := make([]map[string]any, 0, end-start)
	for _, o := range orgs[start:end] {
		out = append(out, map[string]any{
			"state": "active", "role": u.Orgs[o],
			"organization": map[string]any{"login": o, "id": len(o)},
			"user":         map[string]any{"login": u.Login, "id": u.ID},
		})
	}
	if end < len(orgs) {
		next := *r.URL
		nq := next.Query()
		nq.Set("page", strconv.Itoa(n+1))
		nq.Set("per_page", strconv.Itoa(per))
		next.RawQuery = nq.Encode()
		w.Header().Set("Link", fmt.Sprintf(`<%s>; rel="next"`, s.URL+next.RequestURI()))
	}
	respond(w, http.StatusOK, out)
}

// repoAccess returns the access of u on owner/repo and whether the user
// sees the repository; a public repository of an installation gives read.
func (s *Server) repoAccess(u *User, owner, repo string) (RepoAccess, bool) {
	acc, _, ok := s.repoAccessPublic(u, owner, repo)
	return acc, ok
}

// repoAccessPublic is repoAccess that also reports whether the repository
// is public.
func (s *Server) repoAccessPublic(u *User, owner, repo string) (acc RepoAccess, public, ok bool) {
	full := owner + "/" + repo
	s.mu.Lock()
	for _, in := range s.cfg.Installations {
		for _, rp := range in.Repos {
			if strings.EqualFold(rp.FullName, full) && !rp.Private {
				public = true
			}
		}
	}
	s.mu.Unlock()
	if u.Kind == TokenFineGrained && !strings.EqualFold(owner, u.Owner) && !public {
		return RepoAccess{}, public, false
	}
	for k, v := range u.Repos {
		if strings.EqualFold(k, full) {
			return v, public, true
		}
	}
	if public {
		return RepoAccess{RoleName: "read"}, public, true
	}
	return RepoAccess{}, public, false
}

// collaboratorPermission serves GET
// /repos/{owner}/{repo}/collaborators/{username}/permission.
func (s *Server) collaboratorPermission(w http.ResponseWriter, r *http.Request, a authResult) {
	own, ok := s.repoAccess(a.user, r.PathValue("owner"), r.PathValue("repo"))
	if !ok {
		message(w, http.StatusNotFound, "Not Found")
		return
	}
	s.mu.Lock()
	needsPush := s.cfg.CollaboratorPermissionNeedsPush
	var target *User
	for i := range s.cfg.Users {
		if strings.EqualFold(s.cfg.Users[i].Login, r.PathValue("username")) {
			c := s.cfg.Users[i]
			target = &c
		}
	}
	s.mu.Unlock()
	if p := own.permission(); needsPush && p != "admin" && p != "write" {
		message(w, http.StatusForbidden, "Must have push access to view repository collaborators.")
		return
	}
	if target == nil {
		message(w, http.StatusNotFound, "Not Found")
		return
	}
	acc, ok := s.repoAccess(target, r.PathValue("owner"), r.PathValue("repo"))
	if !ok {
		acc = RepoAccess{RoleName: "none", Permission: "none"}
	}
	respond(w, http.StatusOK, map[string]any{
		"permission": acc.permission(), "role_name": acc.RoleName,
		"user": map[string]any{"login": target.Login, "id": target.ID},
	})
}

// getRepo serves GET /repos/{owner}/{repo} with the permissions object of
// the caller.
func (s *Server) getRepo(w http.ResponseWriter, r *http.Request, a authResult) {
	owner, repo := r.PathValue("owner"), r.PathValue("repo")
	acc, public, ok := s.repoAccessPublic(a.user, owner, repo)
	if !ok {
		message(w, http.StatusNotFound, "Not Found")
		return
	}
	respond(w, http.StatusOK, map[string]any{
		"name": repo, "full_name": owner + "/" + repo, "private": !public,
		"owner": map[string]any{"login": owner}, "permissions": acc.permissions(),
	})
}
