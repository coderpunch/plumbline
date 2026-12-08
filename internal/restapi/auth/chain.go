package auth

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/coderpunch/plumbline/internal/config"
)

// KeyPrefix is the prefix of a Plumbline API key (Spec 8.3).
const KeyPrefix = "plb_"

// keyRE is the form plb_<id>_<secret> of Spec 8.3: 16 lower-case hex
// characters and 43 base64url characters without padding.
var keyRE = regexp.MustCompile(`^plb_([0-9a-f]{16})_([A-Za-z0-9_-]{43})$`)

// SplitKey returns the id and the secret of a plb_ value (Spec 8.3
// "Format"). ok is false for a value of another form.
func SplitKey(v string) (id, secret string, ok bool) {
	m := keyRE.FindStringSubmatch(v)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// ServerToServerPrefix is the prefix of a GitHub installation token, which
// the API refuses (Spec 8.2 step 4).
const ServerToServerPrefix = "ghs_"

// Chain is the Authenticator of milestone M3: the order of the checks of
// Spec 8.2, steps 1 to 7.
//
// Design choice: the server secret is the hashed scheme of M1
// (*ServerSecret), not the raw lines, so that no other value of the process
// holds the secret.
type Chain struct {
	Secret   *ServerSecret    // nil or empty: the scheme is off (Spec 8.2 "Absent file")
	Keys     KeyChecker       // nil: every plb_ value gets 401 (M1 behaviour)
	Platform PlatformResolver // nil: every platform token gets 401
	RBAC     config.RBAC
	// UI is the UI half of the Authenticator (Spec 8.1 AuthenticateUI): the
	// uiauth service. Nil: every UI request gets ErrUnauthenticated.
	UI UIAuthenticator
}

// AuthenticateAPI implements Authenticator (Spec 8.2 "Order of the checks").
// It reads only the Authorization header (Spec 8.1). The first rule that
// applies gives the result:
//
//  1. remove Bearer; an empty value gives 401;
//  2. plb_ goes to the API key check;
//  3. a server secret gives the secret principal;
//  4. ghs_ gives 401;
//  5. RBAC off and both lists empty gives 401 without a platform call;
//  6. the platform resolves the user; a refused token gives 401;
//  7. the principal: the allowlist gives System; with RBAC on, the bypass
//     list gives org:write@*. The platform scopes come from the Authorizer.
//
// An error that is not ErrUnauthenticated (a fault of the key store or of
// the platform lookup) is returned as it is: the REST layer answers
// rbac-unavailable for *UnavailableError and 500 internal for any other
// error, and logs it (Spec 7.2, Spec 10.6 rule 6).
func (c *Chain) AuthenticateAPI(ctx context.Context, r *http.Request) (*Principal, error) {
	v := Credential(r.Header.Get("Authorization"))
	if v == "" {
		return nil, ErrUnauthenticated
	}
	if strings.HasPrefix(v, KeyPrefix) {
		if c.Keys == nil {
			return nil, ErrUnauthenticated
		}
		// Spec 8.3 "Audit catalogue": each failed check of a plb_ value
		// writes api-key.check-failed. A value of the wrong form has no id
		// that can have a row: it goes to the key store as the id "" and
		// without its secret (KeyChecker), which gives api-key:unknown.
		id, secret, ok := SplitKey(v)
		if !ok {
			id, secret = "", ""
		}
		return c.Keys.CheckKey(ctx, id, secret)
	}
	if c.Secret.Match(v) {
		return ServerSecretPrincipal(), nil
	}
	if strings.HasPrefix(v, ServerToServerPrefix) {
		return nil, ErrUnauthenticated
	}
	if !c.RBAC.Enabled && len(c.RBAC.SystemAllowedUsers) == 0 && len(c.RBAC.BypassUsers) == 0 {
		return nil, ErrUnauthenticated
	}
	if c.Platform == nil {
		return nil, ErrUnauthenticated
	}
	u, err := c.Platform.Resolve(ctx, v)
	switch {
	case errors.Is(err, ErrUnauthenticated) || (err == nil && u == nil):
		return nil, ErrUnauthenticated
	case err != nil:
		// *UnavailableError gives rbac-unavailable; any other error is an
		// internal fault (500 internal, Spec 7.2), not a refused token.
		return nil, err
	}
	system := slices.Contains(c.RBAC.SystemAllowedUsers, u.Login)
	var grants []Grant
	if c.RBAC.Enabled && slices.Contains(c.RBAC.BypassUsers, u.Login) {
		grants = []Grant{{Scope: ScopeOrgWrite, Org: Any}}
	}
	return NewPlatformPrincipal(u, v, system, grants), nil
}
