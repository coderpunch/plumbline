package auth

import (
	"context"
	"crypto/sha256"
	"net/http"
	"slices"
	"time"
)

// The audit_log.actor_kind values of a UI session (Spec 3.2, Spec 8.3): the
// sign-in mode of the session. ActorKindGitHub is the kind of the mode
// github and of a REST caller with a GitHub token.
const (
	ActorKindOIDC    = "oidc"
	ActorKindGateway = "gateway"
)

// The UI roles of Spec 8.4 ("UI roles") and Spec 8.5 ("Group map").
const (
	RoleAdmin    = "admin"    // system and org:write@*
	RoleOperator = "operator" // org:write@*
	RoleViewer   = "viewer"   // org:read@*, repo:read@*/*
)

// roleRank is the order of the roles: the highest role applies (Spec 8.5
// "If a user has more than one mapped group, the highest role applies:
// admin, then operator, then viewer").
var roleRank = []string{RoleAdmin, RoleOperator, RoleViewer}

// Session is the non-secret view of a ui_session row (Spec 8.1
// AuthenticateUI, Spec 8.5 "Sessions"). It holds no cookie value, no CSRF
// token and no platform token.
type Session struct {
	IDHash           []byte   // HMAC-SHA-256 of the cookie value (Spec 8.5)
	Mode             string   // oidc | gateway | github
	Subject          string   // oidc:<iss>#<sub> | github:<user id>
	DisplayName      string   // preferred_username or the GitHub user name
	Groups           []string // the groups of the ID token (gateway: of the last request)
	Roles            []string // the mapped roles (snapshot; Design choice: M4 Q-25)
	PlatformLogin    string   // the GitHub user name of a session with a GitHub token
	HasPlatformToken bool
	CreatedAt        time.Time
	LastSeenAt       time.Time
	ExpiresAt        time.Time
}

// UIAuthenticator is the UI half of Authenticator (Spec 8.1): the UI paths
// /ui and /oauth read only the session cookie or the Gateway header, never
// the Authorization header. The uiauth package implements it. It returns
// ErrUnauthenticated for no or an invalid credential; any other error is a
// fault of the check (Spec 8.1: 500, the role logs the error).
type UIAuthenticator interface {
	AuthenticateUI(ctx context.Context, r *http.Request) (*Principal, *Session, error)
}

var (
	_ Authenticator = APIAuthenticator{}
	_ Authenticator = (*Chain)(nil)
)

// AuthenticateUI implements Authenticator. The M1 scheme has no UI
// sessions: every UI request gets ErrUnauthenticated.
func (APIAuthenticator) AuthenticateUI(context.Context, *http.Request) (*Principal, *Session, error) {
	return nil, nil, ErrUnauthenticated
}

// AuthenticateUI implements Authenticator: the UI half of the chain is
// Chain.UI (the uiauth service). Without it, every UI request gets
// ErrUnauthenticated. It never reads the Authorization header (Spec 8.1).
//
// Design choice: M4 C-5 (m4-decisions Q-4): the role wiring composes the
// API chain and the UI service into one Authenticator of Spec 8.1.
func (c *Chain) AuthenticateUI(ctx context.Context, r *http.Request) (*Principal, *Session, error) {
	if c.UI == nil {
		return nil, nil, ErrUnauthenticated
	}
	return c.UI.AuthenticateUI(ctx, r)
}

// MapGroups returns the roles that the group map m (rbac.oidcGroups) gives
// to groups (Spec 8.5 "Group map"): an exact, case-sensitive match of the
// map keys, no path stripping (Design choice: M4 Q-29). The result has each
// role once, highest first; a map value that is not a role is left out
// (CHK-13 refuses it at start).
func MapGroups(groups []string, m map[string]string) []string {
	have := map[string]bool{}
	for _, g := range groups {
		if r, ok := m[g]; ok {
			have[r] = true
		}
	}
	out := []string{}
	for _, r := range roleRank {
		if have[r] {
			out = append(out, r)
		}
	}
	return out
}

// HighestRole returns the highest role of roles (Spec 8.5: admin, then
// operator, then viewer), or "" when roles has no role.
func HighestRole(roles []string) string {
	for _, r := range roleRank {
		if slices.Contains(roles, r) {
			return r
		}
	}
	return ""
}

// RoleGrants returns the system flag and the static grants of a UI role
// (Spec 8.4 "UI roles"). An unknown role or "" gives none.
func RoleGrants(role string) (system bool, grants []Grant) {
	switch role {
	case RoleAdmin:
		return true, []Grant{{Scope: ScopeOrgWrite, Org: Any}}
	case RoleOperator:
		return false, []Grant{{Scope: ScopeOrgWrite, Org: Any}}
	case RoleViewer:
		return false, []Grant{{Scope: ScopeOrgRead, Org: Any}, {Scope: ScopeRepoRead, Org: Any, Repo: Any}}
	}
	return false, nil
}

// NewUIPrincipal returns the principal of a UI session (Spec 8.1, Spec
// 8.4 "Grants of each principal", row "UI user"): Kind ui-session, the
// audit actor s.Subject with the actor kind s.Mode (Spec 8.3). system and
// grants come from the role (and, in mode github, from the allowlist and
// the bypass list, U-35). u and token are the GitHub user and user token of
// a github session or of an account link; token "" means none. The token
// stays only in memory; PlatformToken returns it to the rbac package
// (Spec 8.1), and String never prints it.
func NewUIPrincipal(s *Session, system bool, grants []Grant, u *PlatformUser, token string) *Principal {
	p := &Principal{
		Kind:     KindUISession,
		System:   system,
		Grants:   grants,
		Platform: u,
	}
	if s != nil {
		p.Subject = s.Subject
		p.ActorKind = s.Mode
	}
	if token != "" {
		p.token = token
		p.tokenSum = sha256.Sum256([]byte(token))
	}
	return p
}
