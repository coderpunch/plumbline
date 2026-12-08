// Package uiauth is the authentication of the Web UI (Spec 8.5, Spec 8.7):
// the sign-in modes oidc, gateway and github, the account link, the
// ui_session rows, the cookies, the CSRF token and the guard of the UI
// paths. Only plumbline-api uses it.
//
// This file is the contract of the M4 plan (Section 2.5): group F declared
// it, group G1 implements the service (service.go), keys (keys.go), the
// sealed values (sealed.go), cookies (cookie.go), the return path
// (returnpath.go) and the store (store.go); group G2 the mode interfaces
// (packages oidcmode, gatewaymode, githubmode).
package uiauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/rbac"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// The cookies of the UI (Spec 8.7 "Cookies").
const (
	CookieSession = "__Host-plb_session" // 32 random bytes, base64url (43 characters)
	CookieAuth    = "__Host-plb_auth"    // the sealed AuthState, Max-Age=600
)

// The errors of the package (ErrInvalidCursor, ErrAuthExpired: store.go,
// sealed.go).
var (
	// ErrNoSession: the cookie has no ui_session row, or the row expired.
	ErrNoSession = errors.New("uiauth: no session")
	// ErrUndecryptable: a sealed value does not open (other key, other
	// purpose or binding, changed bytes, or an unknown version).
	ErrUndecryptable = errors.New("uiauth: the value does not decrypt")
	// ErrInvalidToken: the Gateway token is not valid (Spec 8.5).
	ErrInvalidToken = errors.New("uiauth: invalid gateway token")
)

// Sealer holds the keys of the UI (Spec 8.5, Spec 8.7): *Keys, and
// uiauthtest.Sealer with fixed keys in tests.
type Sealer interface {
	// IDHash is HMAC-SHA-256(session key, cookie): ui_session.id_hash.
	IDHash(cookie string) []byte
	// CSRFToken is base64url(HMAC-SHA-256(session key, "csrf:" + cookie))
	// (Spec 8.7).
	CSRFToken(cookie string) string
	// Seal encrypts plaintext with AES-256-GCM; purpose is the additional
	// data (the cookie name and purpose, or the id_hash binding).
	Seal(purpose string, plaintext []byte) ([]byte, error)
	// Open decrypts a sealed value of purpose; ErrUndecryptable otherwise.
	Open(purpose string, sealed []byte) ([]byte, error)
}

// NewSessionValue returns a new session cookie value: 32 random bytes in
// base64url without padding (Spec 8.7 "Cookies").
func NewSessionValue() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// CSRFHash is ui_session.csrf_hash: the SHA-256 of the CSRF token (Spec
// 8.5 session table, Spec 8.7).
func CSRFHash(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}

// CheckCSRF reports whether the sent token matches the stored csrf_hash:
// the SHA-256 of the sent token compared in constant time (Spec 8.7). An
// empty token never matches.
func CheckCSRF(sent string, stored []byte) bool {
	if sent == "" || len(stored) != sha256.Size {
		return false
	}
	return subtle.ConstantTimeCompare(CSRFHash(sent), stored) == 1
}

// The purposes of the auth cookie (Spec 8.7 "Cookies"; Design choice: M4
// Q-21).
const (
	PurposeOIDC   = "oidc"
	PurposeGitHub = "github"
	PurposeLink   = "link"
)

// AuthState is the payload of __Host-plb_auth: a versioned JSON object
// (Spec 8.7; Design choice: M4 Q-21). The server refuses it after Exp.
type AuthState struct {
	Purpose     string // PurposeOIDC, PurposeGitHub or PurposeLink
	State       string
	Nonce       string
	Verifier    string // the PKCE verifier
	Return      string // SafeReturn form
	LinkSession []byte // the id_hash of the current session for PurposeLink
	Exp         int64  // unix seconds
}

// PlatformTokenData is the payload of ui_session.platform_token_enc: a
// versioned JSON object, its AES-256-GCM additional data bound to the
// id_hash of the row (Spec 8.5; Design choice: M4 Q-20).
type PlatformTokenData struct {
	Token  string
	Expiry time.Time // zero: no expiry
	UserID int64
	Login  string
}

// String never prints the token.
func (d PlatformTokenData) String() string { return "token of " + d.Login }

// GoString never prints the token.
func (d PlatformTokenData) GoString() string { return d.String() }

// NewSession is a new ui_session row (Spec 8.5 "Sessions").
type NewSession struct {
	Mode, Subject, DisplayName string
	Groups, Roles              []string
	Token                      *PlatformTokenData // mode github
	ExpiresAt                  time.Time
	// ReplaceCookie is the session cookie of the request; its row is
	// deleted in the same transaction (Design choice: M4 Q-28).
	ReplaceCookie string
}

// Store is the ui_session table with its audit rows (Spec 3.2, Spec 8.3,
// Spec 8.5). DBStore is the PostgreSQL Store; uiauthtest.Store is an
// in-memory Store for tests.
type Store interface {
	// Create inserts the row and the audit row session.sign-in ok; it
	// returns the new cookie value.
	Create(ctx context.Context, ns NewSession) (cookie string, s *auth.Session, err error)
	// Lookup returns the session of the cookie, its token (nil if none)
	// and its csrf_hash; ErrNoSession for no or an expired row. A stored
	// token that no key line decrypts gives a nil token with
	// Session.HasPlatformToken true (Spec 8.5, cause token-decrypt).
	Lookup(ctx context.Context, cookie string) (*auth.Session, *PlatformTokenData, []byte, error)
	// Touch sets last_seen_at at most once a minute.
	Touch(ctx context.Context, idHash []byte, now time.Time) error
	// UpdateGroups writes groups and roles only when they changed.
	UpdateGroups(ctx context.Context, idHash []byte, groups, roles []string) error
	// SetToken stores the token of an account link, rotates id_hash and
	// csrf_hash in the same UPDATE and writes account.link (Spec 8.5); it
	// returns the new cookie value.
	SetToken(ctx context.Context, idHash []byte, t PlatformTokenData) (newCookie string, err error)
	// ClearToken removes the token and writes account.unlink with cause;
	// a session without a stored token is left as it is, without an audit
	// row. ErrNoSession when the row is gone.
	ClearToken(ctx context.Context, idHash []byte, cause string) error
	// Delete removes the row and writes action (session.sign-out or
	// session.delete) for actor. ErrNoSession when the row is gone; a
	// session.delete then writes a failed row with the target NULL (Spec
	// 8.3).
	Delete(ctx context.Context, idHash []byte, actor *auth.Principal, action string) error
	// EndSession removes the row because Plumbline ended the session and
	// writes session.sign-out with cause (token-refused, token-decrypt) for
	// the session subject (Spec 8.3, Spec 8.5).
	EndSession(ctx context.Context, idHash []byte, cause string) error
	// Remove deletes the row without an audit row (a session whose mode is
	// no longer in ui.signInModes, Spec 8.5).
	Remove(ctx context.Context, idHash []byte) error
	// DenyDelete writes the denied session.delete row of a caller without
	// system (Spec 8.3): target session:<subject> of the row, else NULL.
	DenyDelete(ctx context.Context, idHash []byte, actor *auth.Principal) error
	// List returns a page of the sessions that did not expire, newest
	// first, and the next cursor ("" on the last page); ErrInvalidCursor
	// for a cursor it did not give.
	List(ctx context.Context, cursor string, limit int) ([]auth.Session, string, error)
	// Count is the number of sessions (plumbline_ui_sessions).
	Count(ctx context.Context) (int64, error)
	// AuditDenied writes a denied session.sign-in row with audit.InsertLimited
	// (Spec 8.3).
	AuditDenied(ctx context.Context, mode, cause, subject string) error
}

// FlowMode is a sign-in mode with a redirect flow: oidc and github (Spec
// 8.5). Group G2 implements it; the Service routes /oauth to it.
type FlowMode interface {
	Name() string
	Start(w http.ResponseWriter, r *http.Request)    // GET /oauth/<mode>/start
	Callback(w http.ResponseWriter, r *http.Request) // GET /oauth/<mode>/callback
	// SignOutTarget is the URL after the sign-out ("" for /ui/sign-in).
	SignOutTarget(ctx context.Context, s *auth.Session) string
}

// GitHubLinker serves GET /oauth/github/link (Spec 8.5 account link).
type GitHubLinker interface {
	Link(w http.ResponseWriter, r *http.Request, s *auth.Session)
}

// GatewayClaims are the claims of a valid Gateway token (Spec 8.5).
type GatewayClaims struct {
	Issuer, Subject, PreferredUsername string
	Groups                             []string
	Alg, Kid                           string
}

// GatewayVerifier checks the token of the Gateway header (Spec 8.5 mode
// gateway).
type GatewayVerifier interface {
	// Verify returns the claims, ErrInvalidToken for a token that is not
	// valid, or another error for a fault (discovery or JWKS; M4 C-11).
	Verify(ctx context.Context, raw string, now time.Time) (GatewayClaims, error)
	// EndSessionOrigin is the origin of the end-session endpoint of the
	// issuer, if it has one (CSP form-action, Spec 8.7).
	EndSessionOrigin(ctx context.Context) (string, bool)
}

// Options are the parts of the Service.
type Options struct {
	Config *config.Config
	Pool   *pgxpool.Pool
	Keys   Sealer
	// HTTPClient has the client HTTPS options (Spec 11.8.3); never
	// http.DefaultClient.
	HTTPClient *http.Client
	// RBAC resolves the stored GitHub tokens (refused-token check, Spec
	// 8.4) and gives the lists of the mode github (UIGrants, U-35).
	RBAC *rbac.GitHub
	// Authorizer checks the System grant of the Sessions screen (Spec 8.4).
	Authorizer auth.Authorizer
	Metrics    *metrics.API // plumbline_auth_requests_total{scheme="ui-session"}
	Log        *slog.Logger
	Now        func() time.Time
	// Store is the ui_session store; nil: NewDBStore(Pool, Keys, Now).
	Store Store
	// Modes are the flows of the modes oidc and github (group G2): each
	// mode of ui.signInModes needs its FlowMode; the mode github also
	// serves the callback of the account link.
	Modes []FlowMode
	// Gateway verifies the token of the mode gateway (group G2).
	Gateway GatewayVerifier
	// Linker starts the GitHub account link (group G2); nil: no link.
	Linker GitHubLinker
	// ErrorPage writes the error page of the UI with status (Spec 8.7: an
	// error ID, never an error text; the 401 page of mode gateway has a
	// reload link). Nil: a plain text page.
	ErrorPage func(w http.ResponseWriter, r *http.Request, status int)
}
