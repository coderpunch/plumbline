// Package auth is the authentication and authorization seam of the REST
// paths of plumbline-api (Spec 8.1, Spec 8.2). Milestone M1 has one scheme:
// the server API secret (EE-167). The Plumbline API keys (Spec 8.3) and the
// platform RBAC (Spec 8.4) come in M3; they plug into Authenticator and
// Authorizer without a change of the handlers.
//
// Design choice: Spec 8.1 names the package auth; it lives under
// internal/restapi because only the REST handlers use it in M1.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// Scope is an RBAC scope (Spec 8.1, EE-171).
type Scope uint8

const (
	ScopeNone Scope = iota
	ScopeRepoRead
	ScopeRepoWrite
	ScopeOrgRead
	ScopeOrgWrite
)

// String is the wire form of the scope (Spec 8.3 grammar).
func (s Scope) String() string {
	switch s {
	case ScopeRepoRead:
		return "repo:read"
	case ScopeRepoWrite:
		return "repo:write"
	case ScopeOrgRead:
		return "org:read"
	case ScopeOrgWrite:
		return "org:write"
	}
	return "none"
}

// Any is the wildcard of Grant.Org and Grant.Repo (Spec 8.3).
const Any = "*"

// Grant is one static scope. Org and Repo can be "*" (Spec 8.1).
type Grant struct {
	Scope Scope
	Org   string
	Repo  string // "" for an organization scope
}

// Principal kinds (Spec 8.1 Principal.Kind).
const (
	KindServerSecret  = "server-secret"
	KindAPIKey        = "api-key"
	KindPlatformToken = "platform-token"
	KindUISession     = "ui-session"
)

// Principal is the caller of a request (Spec 8.1). The UI and the REST
// handlers use the same type (ADR-014).
//
// Design choice: Spec 8.1 has no ActorKind; it is the audit_log.actor_kind
// of the caller (Spec 8.3 "Audit catalogue"), set by the Authenticator that
// knows the credential kind.
type Principal struct {
	Kind      string  // KindServerSecret, ...
	Subject   string  // audit name, never a secret
	ActorKind string  // audit_log.actor_kind
	System    bool    // System API and the admin operations of /plumbline/v1
	Grants    []Grant // API key scopes, UI role, bypass list
}

// Requirement is what an operation needs (Spec 8.1).
type Requirement struct {
	System bool    // only a System principal passes
	AnyOf  []Scope // one scope is sufficient (EE-171)
	Org    string
	Repo   string // "" for an organization operation
}

// Errors of the two steps. ErrUnauthenticated gives 401 without a body;
// ErrForbidden gives 403 with an ErrorResponse (Spec 8.1, EE-106).
var (
	ErrUnauthenticated = errors.New("auth: no valid credential")
	ErrForbidden       = errors.New("auth: the credential does not have the scope")
)

// Authenticator checks the credential of a REST request (Spec 8.1). It reads
// only the Authorization header and ignores all cookies.
//
// Design choice: Spec 8.1 also has AuthenticateUI; the Web UI is M4, so the
// seam of M1 has only the REST method.
type Authenticator interface {
	AuthenticateAPI(ctx context.Context, r *http.Request) (*Principal, error)
}

// Authorizer decides whether a principal meets a requirement (Spec 8.1).
type Authorizer interface {
	Check(ctx context.Context, p *Principal, req Requirement) error // nil or ErrForbidden
}

// MinSecretBytes is the length rule of the server API secret (Spec 8.2).
const MinSecretBytes = 32

// PublicDefaults are the values that stop the start (Spec 8.2): the EE chart
// default, the EE webhook secret default and the OpenAPI example.
var PublicDefaults = []string{"abc123", "renovate", "renovate-api-secret"}

// CheckServerSecret applies the start checks of Spec 8.2 to one line of the
// secret file. The configuration check CHK-04 applies the same rules at
// start (ST-04); the scheme checks again so that a weak value can never
// authenticate.
func CheckServerSecret(line string) error {
	if slices.Contains(PublicDefaults, line) {
		return errors.New("the server API secret is a known public default value")
	}
	if len(line) < MinSecretBytes {
		return fmt.Errorf("the server API secret has %d bytes; it needs %d bytes or more", len(line), MinSecretBytes)
	}
	return nil
}

// ServerSecret is the scheme serverApiSecret (Spec 8.2, EE-167). It holds
// the SHA-256 of each line of api.serverSecretFile, never the value.
type ServerSecret struct {
	sums [][32]byte
}

// NewServerSecret returns the scheme for the lines of the secret file (one
// or two, Spec 8.2). No line means that the scheme is off. A line that fails
// CheckServerSecret is an error.
func NewServerSecret(lines []string) (*ServerSecret, error) {
	if len(lines) > 2 {
		return nil, fmt.Errorf("the server API secret file has %d lines; at most 2", len(lines))
	}
	s := &ServerSecret{}
	for i, l := range lines {
		if err := CheckServerSecret(l); err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		s.sums = append(s.sums, sha256.Sum256([]byte(l)))
	}
	return s, nil
}

// Enabled reports whether the file had a secret (Spec 8.2 "Absent file").
func (s *ServerSecret) Enabled() bool { return s != nil && len(s.sums) > 0 }

// Match compares v with each line (Spec 8.2 "Comparison"). It compares the
// SHA-256 values with crypto/subtle.ConstantTimeCompare, so neither the
// content nor the length of a line shows in the time, and it always
// compares against every line.
func (s *ServerSecret) Match(v string) bool {
	if !s.Enabled() || v == "" {
		return false
	}
	sum := sha256.Sum256([]byte(v))
	ok := 0
	for i := range s.sums {
		ok |= subtle.ConstantTimeCompare(sum[:], s.sums[i][:])
	}
	return ok == 1
}

// ServerSecretPrincipal is the principal of the server API secret: full
// access (Spec 8.2 "Grant", Spec 8.4: system and org:write@*). Its audit
// actor is server-secret (Spec 8.3).
func ServerSecretPrincipal() *Principal {
	return &Principal{
		Kind:      KindServerSecret,
		Subject:   KindServerSecret,
		ActorKind: KindServerSecret,
		System:    true,
		Grants:    []Grant{{Scope: ScopeOrgWrite, Org: Any}},
	}
}

// Credential returns the credential of an Authorization value: step 1 of
// the order of the checks of Spec 8.2. It removes the scheme name Bearer
// (case-insensitive) if it is there. Both forms work in both modes
// (OA:L1555-L1568).
func Credential(authorization string) string {
	v := strings.TrimSpace(authorization)
	if len(v) >= 6 && strings.EqualFold(v[:6], "bearer") && (len(v) == 6 || v[6] == ' ' || v[6] == '\t') {
		v = strings.TrimSpace(v[6:])
	}
	return v
}

// APIAuthenticator is the Authenticator of M1 (Spec 8.2 "Order of the
// checks"): step 1 (credential), step 3 (server secret). Every other value
// gives ErrUnauthenticated: step 2 (API keys, plb_) and steps 4 to 7 (ghs_
// and platform tokens) belong to M3 and give 401 until then, as step 5 does
// with RBAC off and empty lists.
type APIAuthenticator struct {
	Secret *ServerSecret
}

// AuthenticateAPI implements Authenticator. It reads only the Authorization
// header (Spec 8.1).
func (a APIAuthenticator) AuthenticateAPI(_ context.Context, r *http.Request) (*Principal, error) {
	v := Credential(r.Header.Get("Authorization"))
	if v == "" {
		return nil, ErrUnauthenticated
	}
	if a.Secret.Match(v) {
		return ServerSecretPrincipal(), nil
	}
	return nil, ErrUnauthenticated
}

// StaticAuthorizer checks the System flag and the static grants of a
// principal (Spec 8.4 "Scopes and the rule"). It resolves no platform RBAC;
// that is the Authorizer of M3.
type StaticAuthorizer struct{}

// Check implements Authorizer.
func (StaticAuthorizer) Check(_ context.Context, p *Principal, req Requirement) error {
	if p == nil {
		return ErrForbidden
	}
	if req.System {
		if p.System {
			return nil
		}
		return ErrForbidden
	}
	for _, s := range req.AnyOf {
		if Holds(p, s, req.Org, req.Repo) {
			return nil
		}
	}
	return ErrForbidden
}

// Holds reports whether a static grant of p gives scope s on the
// organization org and the repository repo ("" for an organization scope).
// The rules of Spec 8.4: repo:write includes repo:read; org:write includes
// org:read; org:write on an organization includes repo:write on each of its
// repositories. RBAC never gives System access. On GitHub the names compare
// case-insensitively (Spec 7.2 rule 6).
func Holds(p *Principal, s Scope, org, repo string) bool {
	for _, g := range p.Grants {
		if !nameMatch(g.Org, org) {
			continue
		}
		switch g.Scope {
		case ScopeOrgWrite:
			return true
		case ScopeOrgRead:
			if s == ScopeOrgRead {
				return true
			}
		case ScopeRepoWrite, ScopeRepoRead:
			if repo == "" || !nameMatch(g.Repo, repo) {
				continue
			}
			if s == ScopeRepoRead || (s == ScopeRepoWrite && g.Scope == ScopeRepoWrite) {
				return true
			}
		}
	}
	return false
}

func nameMatch(pattern, name string) bool {
	return pattern == Any || strings.EqualFold(pattern, name)
}
