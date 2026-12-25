// Package auth is the authentication and authorization seam of the REST
// paths of plumbline-api (Spec 8.1, Spec 8.2): the principal, the scopes
// and the grants, the server API secret (EE-167), the order of the checks of
// Spec 8.2 (Chain) and the permission matrix of Spec 8.4. The Plumbline API
// keys (package apikey, Spec 8.3) and the platform RBAC (package rbac,
// Spec 8.4) plug into Authenticator and Authorizer.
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
	"strconv"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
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

// PlatformUser is the platform user that Plumbline resolved from a platform
// token (Spec 8.1, Spec 8.4: GET /user).
type PlatformUser struct {
	ID    int64  // GitHub user id: the audit actor github:<id> (Spec 8.3)
	Login string // the allowlist and the bypass list compare it (exact, case-sensitive)
}

// Principal is the caller of a request (Spec 8.1). The UI and the REST
// handlers use the same type (ADR-014).
//
// ActorKind is the audit_log.actor_kind of the caller (Spec 8.1, Spec 8.3
// "Audit catalogue"), set by the Authenticator that knows the credential
// kind.
type Principal struct {
	Kind      string  // KindServerSecret, ...
	Subject   string  // audit name, never a secret
	ActorKind string  // audit_log.actor_kind
	System    bool    // System API and the admin operations of /plumbline/v1
	Grants    []Grant // API key scopes, UI role, bypass list
	// Platform is set when Plumbline resolved a platform user (Spec 8.1).
	Platform *PlatformUser
	// tokenSum is the SHA-256 of the platform token: the RBAC cache key
	// (Spec 8.1, U-54).
	tokenSum [32]byte
	// token is the platform token of the caller for the RBAC calls of the
	// request (Spec 8.1). Only PlatformToken returns it; it is never logged,
	// printed or cached.
	token string
}

// NewPlatformPrincipal returns the principal of a caller with a platform
// token (Spec 8.2 step 7): Kind platform-token, the audit actor
// github:<user id> with the actor kind github (Spec 8.3), the System flag of
// the allowlist and the static grants of the bypass list. It keeps the token
// and its SHA-256 for the RBAC calls (Spec 8.1).
func NewPlatformPrincipal(u *PlatformUser, token string, system bool, grants []Grant) *Principal {
	p := &Principal{
		Kind:      KindPlatformToken,
		ActorKind: ActorKindGitHub,
		System:    system,
		Grants:    grants,
		Platform:  u,
		tokenSum:  sha256.Sum256([]byte(token)),
		token:     token,
	}
	if u != nil {
		p.Subject = "github:" + strconv.FormatInt(u.ID, 10)
	}
	return p
}

// PlatformToken returns the platform token of p and its SHA-256 for the
// RBAC calls of the rbac package (Spec 8.1: only the rbac package reads
// it). ok is false for a principal without a platform token. The caller
// never logs the token.
func PlatformToken(p *Principal) (token string, sum [32]byte, ok bool) {
	if p == nil || p.token == "" {
		return "", [32]byte{}, false
	}
	return p.token, p.tokenSum, true
}

// String hides the token from a %v or %s of the principal (also of a
// *Principal): it shows only the kind and the audit name. Spec 8.1: a log
// line never holds a token.
func (p Principal) String() string { return p.Kind + ":" + p.Subject }

// GoString hides the token from a %#v of the principal.
func (p Principal) GoString() string { return p.String() }

// ActorKindGitHub is audit_log.actor_kind of a platform token caller
// (Spec 3.2, Spec 8.3).
const ActorKindGitHub = "github"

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

// DefaultRetryAfter is the Retry-After of rbac-unavailable when the
// platform gave none (Spec 8.4: "else 60 (initial)").
const DefaultRetryAfter = 60 * time.Second

// UnavailableError is the error of an identity or permission lookup that the
// platform did not answer: 429, 5xx, a rate-limit 403 or the timeout of 10 s
// (Spec 8.4, ADR-034). restapi maps it to rbac-unavailable: 503 in strict
// mode and on the extension API, 500 in ee mode, each with Retry-After
// (Spec 7.2, Spec 8.1). No cache keeps it.
type UnavailableError struct {
	// RetryAfter is the Retry-After of the platform, or DefaultRetryAfter.
	RetryAfter time.Duration
}

func (e *UnavailableError) Error() string {
	return "auth: the platform did not answer the permission lookup"
}

// RetryAfterSeconds is the header value of e: whole seconds, at least 1;
// DefaultRetryAfter for a zero value.
func (e *UnavailableError) RetryAfterSeconds() int {
	d := e.RetryAfter
	if d <= 0 {
		d = DefaultRetryAfter
	}
	return max(1, int((d+time.Second-1)/time.Second))
}

// Authenticator checks the credential of a request (Spec 8.1).
// AuthenticateAPI serves the REST paths: it reads only the Authorization
// header and ignores all cookies. AuthenticateUI serves the UI paths /ui and
// /oauth: it reads only the session cookie or the Gateway header (see
// UIAuthenticator).
type Authenticator interface {
	AuthenticateAPI(ctx context.Context, r *http.Request) (*Principal, error)          // Authorization header only
	AuthenticateUI(ctx context.Context, r *http.Request) (*Principal, *Session, error) // cookie or Gateway header only
}

// Authorizer decides whether a principal meets a requirement (Spec 8.1).
//
// Check returns nil, ErrForbidden or *UnavailableError (Spec 8.1); the
// rbac Authorizer also returns ErrUnauthenticated when the platform refuses
// the token at a refresh (Spec 8.4 "Caches", U-54: the request gets 401).
// The filters keep the names on which the principal holds one scope of
// anyOf, in the input order (U-34); a name without a scope is left out
// (never a 403), and a lookup that the platform does not answer fails the
// whole list with *UnavailableError (Spec 8.4 "List filters").
type Authorizer interface {
	Check(ctx context.Context, p *Principal, req Requirement) error
	FilterOrgs(ctx context.Context, p *Principal, anyOf []Scope, orgs []string) ([]string, error)
	FilterRepos(ctx context.Context, p *Principal, anyOf []Scope, org string, repos []string) ([]string, error)
}

// KeyChecker is the API key check of Spec 8.2 step 2 and Spec 8.3:
// apikey.Store implements it. Every refusal is ErrUnauthenticated; a fault
// (for example a database that is not reachable) is another error. The id
// "" stands for a plb_ value of the wrong form, which the Chain passes
// without its secret: it is refused and audited as an unknown id (Spec 8.3
// "Audit catalogue").
type KeyChecker interface {
	CheckKey(ctx context.Context, id, secret string) (*Principal, error)
}

// PlatformResolver resolves the platform user of a token (Spec 8.2 step 6,
// Spec 8.4 GET /user): ErrUnauthenticated when the platform refuses the
// token, *UnavailableError when it does not answer. The rbac package
// implements it.
type PlatformResolver interface {
	Resolve(ctx context.Context, token string) (*PlatformUser, error)
}

// CheckServerSecret applies the start checks of Spec 8.2 to one line of the
// secret file. The rules have one source, config.CheckServerSecret, which
// the configuration check CHK-04 applies at start (ST-04); the scheme checks
// again so that a weak value can never authenticate.
func CheckServerSecret(line string) error {
	if err := config.CheckServerSecret(line); err != nil {
		return fmt.Errorf("the server API secret %w", err)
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
// that is the Authorizer of the rbac package, which falls back to it.
type StaticAuthorizer struct{}

var _ Authorizer = StaticAuthorizer{}

// FilterOrgs implements Authorizer over the static grants: the
// organizations on which p holds one scope of anyOf (U-34).
func (StaticAuthorizer) FilterOrgs(_ context.Context, p *Principal, anyOf []Scope, orgs []string) ([]string, error) {
	out := []string{}
	if p == nil {
		return out, nil
	}
	for _, o := range orgs {
		if holdsAny(p, anyOf, o, "") {
			out = append(out, o)
		}
	}
	return out, nil
}

// FilterRepos implements Authorizer over the static grants: the
// repositories of org (names without the organization) on which p holds one
// scope of anyOf (U-34). An organization scope of anyOf on org keeps every
// repository.
func (StaticAuthorizer) FilterRepos(_ context.Context, p *Principal, anyOf []Scope, org string, repos []string) ([]string, error) {
	out := []string{}
	if p == nil {
		return out, nil
	}
	for _, r := range repos {
		if holdsAny(p, anyOf, org, r) {
			out = append(out, r)
		}
	}
	return out, nil
}

// holdsAny reports whether p holds one scope of anyOf on org and repo
// ("" for the organization).
func holdsAny(p *Principal, anyOf []Scope, org, repo string) bool {
	for _, s := range anyOf {
		r := repo
		if s == ScopeOrgRead || s == ScopeOrgWrite {
			r = ""
		}
		if Holds(p, s, org, r) {
			return true
		}
	}
	return false
}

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
	if holdsAny(p, req.AnyOf, req.Org, req.Repo) {
		return nil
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
