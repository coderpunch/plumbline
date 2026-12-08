package uiauth

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/audit"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/ui"
)

// The sign-in modes of ui.signInModes (Spec 8.5): the values of
// ui_session.mode and of audit_log.actor_kind.
const (
	ModeOIDC    = auth.ActorKindOIDC
	ModeGateway = auth.ActorKindGateway
	ModeGitHub  = auth.ActorKindGitHub
)

// The paths of Spec 8.5 "The sign-in paths" and of the sign-in page.
const (
	SignInPath         = "/ui/sign-in"
	pathOIDCStart      = "/oauth/oidc/start"
	pathOIDCCallback   = "/oauth/oidc/callback"
	pathGitHubStart    = "/oauth/github/start"
	pathGitHubLink     = "/oauth/github/link"
	pathGitHubCallback = "/oauth/github/callback"
	staticPrefix       = "/ui/static/"
	accountPath        = "/ui/account"
)

// IssuerRetryAfter is the Retry-After of the 503 page when the issuer of
// the modes oidc and gateway does not answer (Spec 8.1, Spec 8.5: "the 503
// error page with Retry-After").
//
// Design choice: 30 s, the order of the discovery backoff; the spec gives
// no value.
const IssuerRetryAfter = 30 * time.Second

// CallbackTimeout bounds the calls of a callback of the modes oidc and
// github to the identity provider: in the mode oidc the discovery, the
// code exchange and a key fetch of the ID token check together, in the
// mode github the code exchange and GET /user together. It counts from
// the start of the callback.
//
// Design choice (M4 review rounds 4 and 5): 10 s, the bound of one
// discovery or JWKS call of oidcdisc. The Middleware runs the session
// check before a callback, and its identity lookup of a linked token can
// take up to rbac.CallTimeout (10 s) first. So the mode oidc also ends its
// issuer calls at the end of the lookup budget of the request
// (restapi.LookupContext, 25 s after its start), and a caller stops
// waiting for a shared discovery or JWKS call at that end. The denied row
// or the 503 page with its error ID (Spec 8.7) then comes before the 30 s
// write deadline of a page (Spec 7.1). The mode github needs no more: the
// session check and its callback calls end within 20 s.
const CallbackTimeout = 10 * time.Second

// maxBody is the body limit of a UI request (Spec 7.1, Spec 8.7: 1 MiB;
// above it the 400 page).
const maxBody = 1 << 20

// UnavailableError is a fault of the check that is not a credential: the
// discovery document or the JWKS of the issuer is not reachable (Spec 8.1,
// M4 critic C-11). The UI answers the 503 page with Retry-After, never
// 401, counts no invalid result and writes no audit row.
type UnavailableError struct {
	RetryAfter time.Duration
	Err        error
}

func (e *UnavailableError) Error() string {
	return "uiauth: the issuer is not available: " + e.Err.Error()
}

// Unwrap returns the cause.
func (e *UnavailableError) Unwrap() error { return e.Err }

// SignOutURLer is a FlowMode whose sign-out target can fail: mode oidc
// before the discovery worked answers the 503 page (Spec 8.5). The Service
// uses it instead of FlowMode.SignOutTarget when the mode has it.
type SignOutURLer interface {
	SignOutURL(ctx context.Context) (string, error)
}

// EndSessionOriginer is a mode that knows the origin of the
// end_session_endpoint of its issuer (CSP form-action, Spec 8.7).
type EndSessionOriginer interface {
	EndSessionOrigin(ctx context.Context) (string, bool)
}

// reqAuth is the authentication of one UI request in its context.
type reqAuth struct {
	p        *auth.Principal
	s        *auth.Session
	csrf     string // the CSRF token of the session (Spec 8.7)
	csrfHash []byte // ui_session.csrf_hash
}

type ctxKey struct{}

func withAuth(ctx context.Context, a *reqAuth) context.Context {
	return context.WithValue(ctx, ctxKey{}, a)
}

func authFrom(ctx context.Context) *reqAuth {
	a, _ := ctx.Value(ctxKey{}).(*reqAuth)
	return a
}

// PrincipalFrom returns the principal of the session of the request, nil
// without a session. The sign-in modes (package oidcmode, githubmode) use
// the package functions; ui uses the methods of ui.Auth.
func PrincipalFrom(ctx context.Context) *auth.Principal {
	if a := authFrom(ctx); a != nil {
		return a.p
	}
	return nil
}

// SessionFrom returns the session of the request, nil without a session.
// Its Roles are the roles that the current group map gives (Spec 8.4).
func SessionFrom(ctx context.Context) *auth.Session {
	if a := authFrom(ctx); a != nil {
		return a.s
	}
	return nil
}

// CSRFTokenFrom returns the CSRF token of the session of the request for
// the field _csrf and the meta tag csrf-token (Spec 8.7), "" without a
// session.
func CSRFTokenFrom(ctx context.Context) string {
	if a := authFrom(ctx); a != nil {
		return a.csrf
	}
	return ""
}

// Service is the UI authentication (Spec 8.1 AuthenticateUI, Spec 8.5,
// Spec 8.7): the session and Gateway checks, the guard of the unsafe
// methods, sign-out, unlink, the Sessions screen and the dispatch of
// /oauth to the sign-in modes. It implements auth.UIAuthenticator and
// ui.Auth.
type Service struct {
	o      Options
	store  Store
	modes  map[string]FlowMode
	origin string // the origin of ui.publicUrl
}

var (
	_ auth.UIAuthenticator = (*Service)(nil)
	_ ui.Auth              = (*Service)(nil)
)

// New returns the Service of o. Each mode of ui.signInModes needs its
// part: a FlowMode named oidc or github in Modes, Gateway for gateway.
func New(o Options) (*Service, error) {
	if o.Config == nil || o.Keys == nil {
		return nil, errors.New("uiauth: Options.Config and Options.Keys are required")
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ErrorPage == nil {
		o.ErrorPage = plainErrorPage
	}
	s := &Service{o: o, store: o.Store, modes: map[string]FlowMode{}}
	if s.store == nil {
		if o.Pool == nil {
			return nil, errors.New("uiauth: Options.Store or Options.Pool is required")
		}
		s.store = NewDBStore(o.Pool, o.Keys, o.Now)
	}
	for _, m := range o.Modes {
		s.modes[m.Name()] = m
	}
	for _, m := range o.Config.UI.SignInModes {
		switch {
		case m == ModeGateway && o.Gateway == nil:
			return nil, errors.New("uiauth: mode gateway needs Options.Gateway")
		case m != ModeGateway && s.modes[m] == nil:
			return nil, fmt.Errorf("uiauth: mode %s needs its FlowMode in Options.Modes", m)
		}
	}
	u, err := url.Parse(string(o.Config.UI.PublicURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("uiauth: ui.publicUrl is not an absolute URL")
	}
	s.origin = originOf(u)
	return s, nil
}

// originOf is the serialized origin of u (RFC 6454): scheme and host in
// lower case, without the default port.
func originOf(u *url.URL) string {
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" && !(scheme == "https" && p == "443") && !(scheme == "http" && p == "80") {
		host += ":" + p
	}
	return scheme + "://" + host
}

// plainErrorPage is the error page without the UI renderer (tests, and a
// wiring without ErrorPage): the status text only, no error detail.
func plainErrorPage(w http.ResponseWriter, _ *http.Request, status int) {
	http.Error(w, http.StatusText(status), status)
}

func (s *Service) hasMode(m string) bool { return slices.Contains(s.o.Config.UI.SignInModes, m) }

func (s *Service) gatewayMode() bool { return s.hasMode(ModeGateway) }

// count writes plumbline_auth_requests_total{scheme="ui-session"} (Spec
// 10.4.2): ok for an authenticated request, invalid for no or an invalid
// credential, denied for a refused origin or CSRF token.
func (s *Service) count(result string) {
	if s.o.Metrics != nil && s.o.Metrics.AuthRequests != nil {
		s.o.Metrics.AuthRequests.WithLabelValues(auth.KindUISession, result).Inc()
	}
}

// callbackPaths are the callbacks of the modes oidc and github: the
// requests whose credential is the answer of the identity provider (Spec
// 8.5).
var callbackPaths = []string{pathOIDCCallback, pathGitHubCallback}

// callbackKey holds the *callbackResult of a callback request.
type callbackKey struct{}

type callbackResult struct{ result string }

// WithCallbackResult returns ctx with a holder for the result of a
// callback, and a function that returns the recorded result: "ok",
// "invalid", or "" when the callback recorded none. Middleware uses it on
// the callback paths; the tests of the modes use it.
func WithCallbackResult(ctx context.Context) (context.Context, func() string) {
	h := &callbackResult{}
	return context.WithValue(ctx, callbackKey{}, h), func() string { return h.result }
}

// CallbackResult records the result of a callback of the modes oidc and
// github for the count of Middleware (Spec 8.1 "The UI middleware counts
// each UI request one time"; Spec 10.10.22): ok when the callback makes a
// session or a GitHub account link, invalid when it refuses the answer of
// the identity provider. A fault (the 503 or 500 page) records nothing:
// it is no credential that Plumbline cannot verify (Spec 8.1). Without the
// holder of WithCallbackResult it does nothing.
func CallbackResult(ctx context.Context, ok bool) {
	h, _ := ctx.Value(callbackKey{}).(*callbackResult)
	if h == nil {
		return
	}
	h.result = "invalid"
	if ok {
		h.result = "ok"
	}
}

// serveCallback runs a callback of the modes oidc and github and counts
// its recorded result, once (Spec 8.1, Spec 10.10.22). The session cookie
// of the request, if any, is not counted in addition.
func (s *Service) serveCallback(next http.Handler, w http.ResponseWriter, r *http.Request) {
	ctx, result := WithCallbackResult(r.Context())
	next.ServeHTTP(w, r.WithContext(ctx))
	if res := result(); res != "" {
		s.count(res)
	}
}

// AuthenticateUI implements auth.UIAuthenticator (Spec 8.1): the session
// cookie in the modes oidc and github, the Gateway header in the mode
// gateway; never the Authorization header. It returns
// auth.ErrUnauthenticated for no or an invalid credential,
// *UnavailableError when the issuer of the mode gateway did not answer,
// and any other error for a fault. GitHub need not answer (see principal). It cannot set a cookie,
// so the UI uses Middleware.
func (s *Service) AuthenticateUI(ctx context.Context, r *http.Request) (*auth.Principal, *auth.Session, error) {
	a, err := s.authenticate(nil, r.WithContext(ctx))
	if errors.Is(err, errSessionEnded) {
		return nil, nil, auth.ErrUnauthenticated
	}
	if err != nil {
		return nil, nil, err
	}
	if a == nil {
		return nil, nil, auth.ErrUnauthenticated
	}
	return a.p, a.s, nil
}

// errSessionEnded is the result of the session check when Plumbline
// ended a valid session itself: GitHub refused the stored token of a
// github session, or no key line decrypts it (Spec 8.5). The session row
// and the cookie are gone, and the sign-out row is written.
var errSessionEnded = errors.New("uiauth: Plumbline ended the session")

// authenticate checks the credential of r (Spec 8.5). A nil result
// without an error is no valid credential; errSessionEnded is a session
// that the check ended. w gets the cookie changes; it is nil for
// AuthenticateUI.
func (s *Service) authenticate(w http.ResponseWriter, r *http.Request) (*reqAuth, error) {
	if s.gatewayMode() {
		return s.authGateway(w, r)
	}
	return s.authCookie(w, r)
}

// authCookie is the session check of the modes oidc and github (Spec 8.5
// "Sessions"). A session whose mode is no longer in ui.signInModes is
// not valid: its row and the cookie go (Spec 8.5; M4 Q-28).
func (s *Service) authCookie(w http.ResponseWriter, r *http.Request) (*reqAuth, error) {
	ctx := r.Context()
	cookie, ok := SessionCookie(r)
	if !ok {
		return nil, nil
	}
	sess, tok, csrfHash, err := s.store.Lookup(ctx, cookie)
	if errors.Is(err, ErrNoSession) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !s.hasMode(sess.Mode) {
		if err := s.store.Remove(ctx, sess.IDHash); err != nil {
			return nil, err
		}
		clearCookie(w)
		return nil, nil
	}
	if err := s.store.Touch(ctx, sess.IDHash, s.o.Now()); err != nil {
		return nil, err
	}
	return s.principal(w, r, cookie, sess, tok, csrfHash)
}

func clearCookie(w http.ResponseWriter) {
	if w != nil {
		ClearSessionCookie(w)
	}
}

// authGateway is the check of the mode gateway (Spec 8.5): the ID token of
// the Gateway header for each request; a ui_session row for the pair (iss,
// sub), made at the first valid request with its own cookie; a new session
// when the subject changes; groups and roles from the token of each
// request, written only when they differ. A token that fails a check
// writes no audit row (Spec 8.3); a fault of the issuer is
// *UnavailableError (M4 critic C-11).
func (s *Service) authGateway(w http.ResponseWriter, r *http.Request) (*reqAuth, error) {
	ctx := r.Context()
	raw := r.Header.Get(s.o.Config.UI.Gateway.IDTokenHeader)
	if raw == "" {
		return nil, nil
	}
	now := s.o.Now()
	c, err := s.o.Gateway.Verify(ctx, raw, now)
	if errors.Is(err, ErrInvalidToken) {
		return nil, nil
	}
	if err != nil {
		return nil, &UnavailableError{RetryAfter: IssuerRetryAfter, Err: err}
	}
	subject := "oidc:" + c.Issuer + "#" + c.Subject
	groups := nonNil(c.Groups)
	roles := auth.MapGroups(groups, s.o.Config.RBAC.OIDCGroups)
	cookie, hasCookie := SessionCookie(r)
	if hasCookie {
		sess, tok, csrfHash, err := s.store.Lookup(ctx, cookie)
		switch {
		case err == nil && sess.Mode == ModeGateway && sess.Subject == subject:
			if !slices.Equal(sess.Groups, groups) || !slices.Equal(sess.Roles, roles) {
				if err := s.store.UpdateGroups(ctx, sess.IDHash, groups, roles); err != nil {
					return nil, err
				}
				sess.Groups, sess.Roles = groups, roles
			}
			if err := s.store.Touch(ctx, sess.IDHash, now); err != nil {
				return nil, err
			}
			return s.principal(w, r, cookie, sess, tok, csrfHash)
		case err != nil && !errors.Is(err, ErrNoSession):
			return nil, err
		}
	} else {
		cookie = ""
	}
	nc, sess, err := s.store.Create(ctx, NewSession{Mode: ModeGateway, Subject: subject, DisplayName: c.PreferredUsername,
		Groups: groups, Roles: roles, ExpiresAt: now.Add(s.o.Config.UI.SessionAge), ReplaceCookie: cookie})
	if err != nil {
		return nil, err
	}
	// Spec 8.5: the creation logs alg and kid at info, never the token
	// (record of ET-10).
	s.o.Log.Info("a gateway session was created", "alg", c.Alg, "kid", c.Kid)
	if w != nil {
		SetSessionCookie(w, nc, sess.ExpiresAt, now)
	}
	return s.principal(w, r, nc, sess, nil, CSRFHash(s.o.Keys.CSRFToken(nc)))
}

// principal builds the principal of a valid session (Spec 8.1, Spec 8.4
// "Grants of each principal" row "UI user", Spec 8.5):
//
//   - modes oidc and gateway: the role from the stored groups with the
//     current rbac.oidcGroups (Spec 8.4: mapped again at each request);
//     a GitHub account link adds only the scopes of the GitHub map;
//   - mode github: no role; the allowlist gives system and the bypass list
//     org:write@* (U-35, rbac.UIGrants); the scopes of the GitHub map.
//
// The stored token is checked first: a value that no key line decrypts is
// removed (cause token-decrypt), a token that GitHub refused (the refused
// token cache of the rbac package, Spec 8.4) is removed (cause
// token-refused). A github session then ends (errSessionEnded); a link
// ends and the request continues with the role grants (Spec 8.5). A token
// whose expiry passed is not used (the link ends at the expiry of the
// user token, Spec 8.5): the Session of the request then shows no link,
// so the Account page offers the link again.
//
// Design choice: an expired link token stays in the row without an audit
// row until unlink, a new link or the end of the session; Spec 8.3 lists
// no action for it.
//
// Design choice (M4 round 1 M4R1-SEC-1): the session check needs no answer
// of GitHub. When the identity lookup gets no answer (*auth.UnavailableError:
// 429, 5xx, a rate-limit 403, the timeout or the end of the lookup budget
// of the request), the stored token is used
// unchecked for this request and stays in the row, without an audit row.
// An RBAC call of the request that needs GitHub then maps rbac-unavailable
// itself (Spec 8.4), and sign-out and unlink still work (Spec 8.5). Only a
// 401 of GitHub (or the token of another user) removes the token.
func (s *Service) principal(w http.ResponseWriter, r *http.Request, cookie string, sess *auth.Session,
	tok *PlatformTokenData, csrfHash []byte) (*reqAuth, error) {
	ctx := r.Context()
	if sess.Mode != ModeGitHub {
		sess.Roles = auth.MapGroups(sess.Groups, s.o.Config.RBAC.OIDCGroups)
	} else {
		sess.Roles = []string{}
	}
	system, grants := auth.RoleGrants(auth.HighestRole(sess.Roles))
	var user *auth.PlatformUser
	token := ""
	if sess.HasPlatformToken {
		cause := ""
		switch {
		case tok == nil:
			cause = audit.CauseTokenDecrypt
		case !tok.Expiry.IsZero() && !s.o.Now().Before(tok.Expiry):
			// Spec 8.5: the link ended at the expiry of the user token.
			sess.HasPlatformToken, sess.PlatformLogin = false, ""
		default:
			resolved, refused, err := s.refusedToken(ctx, tok)
			var ue *auth.UnavailableError
			if err != nil && !errors.As(err, &ue) {
				return nil, err
			}
			switch {
			case refused:
				cause = audit.CauseTokenRefused
			case resolved != nil:
				// Spec 8.2 "Plumbline resolves the user name from the
				// platform token": the login of the identity lookup, not
				// the login stored at sign-in (a GitHub account can be
				// renamed, Spec 8.4 UI user rules).
				user, token = &auth.PlatformUser{ID: resolved.ID, Login: resolved.Login}, tok.Token
			default:
				// No answer of GitHub: the stored token unchecked (see above).
				user, token = &auth.PlatformUser{ID: tok.UserID, Login: tok.Login}, tok.Token
			}
		}
		if cause != "" {
			ended, err := s.dropToken(ctx, sess, cause)
			if err != nil {
				return nil, err
			}
			if ended {
				clearCookie(w)
				return nil, errSessionEnded
			}
		}
	}
	if sess.Mode == ModeGitHub {
		if token == "" {
			return nil, nil // a github session without a usable token is no session
		}
		if s.o.RBAC != nil {
			system, grants = s.o.RBAC.UIGrants(user.Login)
		}
	}
	p := auth.NewUIPrincipal(sess, system, grants, user, token)
	return &reqAuth{p: p, s: sess, csrf: s.o.Keys.CSRFToken(cookie), csrfHash: csrfHash}, nil
}

// refusedToken checks the stored token with the identity lookup of the
// rbac package (Spec 8.4: at most rbac-identity old) and returns the
// current GitHub user of the token. It reports refused when the lookup
// answers 401 from its refused-token cache (filled by a 401 at any RBAC
// call, Spec 8.4) or from GET /user, or names another user id.
// *auth.UnavailableError (principal uses the token unchecked) and other
// errors (500 page) are returned with a nil user. Without RBAC the user is
// nil.
//
// The lookup runs under the lookup budget of the request (Spec 8.4
// "Caches": the identity lookup, the permission lookups and the lookups of
// a list filter of one request share one budget that ends 25 s after its
// start; Spec 7.1: the Web UI has the same rules). A lookup that the end
// of the budget stops is no answer of GitHub: *auth.UnavailableError with
// the Retry-After of 60 s (M4 round 4 M4R4-FP-1).
func (s *Service) refusedToken(ctx context.Context, tok *PlatformTokenData) (*auth.PlatformUser, bool, error) {
	if s.o.RBAC == nil {
		return nil, false, nil
	}
	lctx, cancel := restapi.LookupContext(ctx)
	defer cancel()
	u, err := s.o.RBAC.Resolve(lctx, tok.Token)
	switch {
	case errors.Is(err, auth.ErrUnauthenticated):
		return nil, true, nil
	case err != nil && restapi.BudgetEnded(ctx, lctx):
		return nil, false, &auth.UnavailableError{RetryAfter: auth.DefaultRetryAfter}
	case err != nil:
		return nil, false, err
	case u == nil || u.ID != tok.UserID:
		return nil, true, nil
	}
	return u, false, nil
}

// dropToken removes a stored token that GitHub refused or that no key line
// decrypts (Spec 8.5): mode github ends the session (session.sign-out with
// cause); a link ends (account.unlink with cause) and the session stays.
// It reports whether the session ended.
func (s *Service) dropToken(ctx context.Context, sess *auth.Session, cause string) (bool, error) {
	s.o.Log.Info("a stored GitHub token of a UI session was removed", "mode", sess.Mode, "cause", cause)
	if sess.Mode == ModeGitHub {
		if err := s.store.EndSession(ctx, sess.IDHash, cause); err != nil && !errors.Is(err, ErrNoSession) {
			return true, err
		}
		return true, nil
	}
	if err := s.store.ClearToken(ctx, sess.IDHash, cause); err != nil && !errors.Is(err, ErrNoSession) {
		return false, err
	}
	sess.HasPlatformToken, sess.PlatformLogin = false, ""
	return false, nil
}

// TokenRefused handles auth.ErrUnauthenticated of a service call of a UI
// request: GitHub refused the stored token at an RBAC call (Spec 8.4
// "Caches", Spec 8.5). Mode github: the session ends (session.sign-out,
// cause token-refused) and the answer is 303 to the sign-in page; retry is
// nil. A GitHub account link: the token goes (account.unlink, cause
// token-refused), and retry is r with the principal of the role grants, so
// the caller runs the handler once more ("The request continues with the
// role grants"). Without a session it answers the 401 page.
func (s *Service) TokenRefused(w http.ResponseWriter, r *http.Request) (retry *http.Request) {
	a := authFrom(r.Context())
	if a == nil {
		s.o.ErrorPage(w, r, http.StatusUnauthorized)
		return nil
	}
	ended, err := s.dropToken(r.Context(), a.s, audit.CauseTokenRefused)
	switch {
	case err != nil:
		s.fault(w, r, err)
		return nil
	case ended:
		ClearSessionCookie(w)
		http.Redirect(w, r, s.signInURL(r), http.StatusSeeOther)
		return nil
	}
	system, grants := auth.RoleGrants(auth.HighestRole(a.s.Roles))
	na := *a
	na.p = auth.NewUIPrincipal(a.s, system, grants, nil, "")
	return r.WithContext(withAuth(r.Context(), &na))
}

// unsafeMethod reports the methods that the guard checks (Spec 8.7).
func unsafeMethod(m string) bool {
	return m == http.MethodPost || m == http.MethodPut || m == http.MethodPatch || m == http.MethodDelete
}

// signInPaths are the paths whose authentication is optional for a GET or
// HEAD in the modes oidc and github (Spec 8.7 "Order of the UI checks" step
// 5). A session, if any, still goes into the context (the callback deletes
// its row, Spec 8.5).
var signInPaths = []string{SignInPath, pathOIDCStart, pathOIDCCallback, pathGitHubStart, pathGitHubCallback}

// sameOrigin is step 4 of Spec 8.7 "Order of the UI checks": an unsafe
// request with Sec-Fetch-Site cross-site, or with an Origin other than the
// origin of ui.publicUrl (also "null"), is refused.
func (s *Service) sameOrigin(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		return false
	}
	o, ok := r.Header["Origin"]
	return !ok || (len(o) == 1 && o[0] == s.origin)
}

// acceptsHTML reports a page request: a GET or HEAD whose Accept has
// text/html (Spec 8.7 step 5).
func acceptsHTML(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

// signInURL is /ui/sign-in?return=<path> with the return path rule (Spec
// 8.7).
func (s *Service) signInURL(r *http.Request) string {
	ret := DefaultReturn
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		ret = SafeReturn(r.URL.RequestURI())
	}
	return SignInPath + "?return=" + url.QueryEscape(ret)
}

// fault answers a fault of the check: the 503 page with Retry-After when
// the issuer did not answer, else the 500 page; it logs the error (Spec
// 8.1, Spec 10.6), never a token.
func (s *Service) fault(w http.ResponseWriter, r *http.Request, err error) {
	var ue *UnavailableError
	switch {
	case errors.As(err, &ue):
		s.o.Log.Warn("the UI authentication is not available", "error", err.Error(),
			"requestId", apierr.RequestID(w), "method", r.Method, "path", r.URL.EscapedPath())
		w.Header().Set("Retry-After", strconv.Itoa(int(ue.RetryAfter/time.Second)))
		s.o.ErrorPage(w, r, http.StatusServiceUnavailable)
	default:
		s.o.Log.Error("the UI authentication failed", "error", err.Error(),
			"requestId", apierr.RequestID(w), "method", r.Method, "path", r.URL.EscapedPath())
		s.o.ErrorPage(w, r, http.StatusInternalServerError)
	}
}

// Middleware implements ui.Auth: steps 4 to 6 of Spec 8.7 "Order of the
// UI checks" for /ui and /oauth (the headers, the path check, the route
// and the authorization are the steps of the ui package):
//
//  4. Sec-Fetch-Site and Origin on POST, PUT, PATCH and DELETE: 403;
//  5. authentication, except /ui/static/ and, in the modes oidc and
//     github, the sign-in paths: mode gateway answers the 401 page; the
//     modes oidc and github answer 303 to the sign-in page for a GET or
//     HEAD that accepts text/html, 401 for another GET or HEAD, and 403 for
//     an unsafe method without a session; an unsafe method whose session
//     the check ended (the stored GitHub token refused, Spec 8.5) gets 303
//     to the sign-in page;
//  6. the CSRF token of X-CSRF-Token or of the form field _csrf (body up
//     to 1 MiB, else the 400 page) on each unsafe method: 403.
//
// The static files need no credential in any mode (Spec 8.5).
//
// Each request counts at most one result in plumbline_auth_requests_total
// {scheme="ui-session"} (Spec 8.1): ok only when it reaches the handler,
// denied for a refusal of step 4 or 6 (also the 400 page of the body),
// invalid for a refusal of step 5. In the modes oidc and github a GET or
// HEAD of a callback counts the result that the callback records with
// CallbackResult (Spec 10.10.22); the sign-in page and the start of a flow
// carry no credential and count nothing.
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		unsafe := unsafeMethod(r.Method)
		if unsafe && !s.sameOrigin(r) {
			s.count("denied")
			s.o.ErrorPage(w, r, http.StatusForbidden)
			return
		}
		if strings.HasPrefix(r.URL.Path, staticPrefix) && !unsafe {
			next.ServeHTTP(w, r)
			return
		}
		optional := !s.gatewayMode() && slices.Contains(signInPaths, r.URL.Path)
		// Spec 8.1, Spec 10.10.22: in the modes oidc and github a callback
		// counts its own result. In the mode gateway the Gateway token of
		// the request is the credential that counts.
		callback := optional && !unsafe && slices.Contains(callbackPaths, r.URL.Path)
		a, err := s.authenticate(w, r)
		ended := errors.Is(err, errSessionEnded)
		if err != nil && !ended {
			s.fault(w, r, err)
			return
		}
		if a == nil {
			switch {
			case callback:
				s.serveCallback(next, w, r)
			case optional && !unsafe:
				next.ServeHTTP(w, r)
			case s.gatewayMode():
				// Spec 8.7 step 5: the mode gateway answers the 401 page
				// for each method; the Gateway signs the user in again.
				s.count("invalid")
				s.o.ErrorPage(w, r, http.StatusUnauthorized)
			case unsafe && ended:
				// Spec 8.5 mode github: GitHub refused the stored token, so
				// Plumbline ended the session and redirects to the sign-in
				// page, as TokenRefused does for a refusal at a service
				// call; also a sign-out ends there (Spec 8.5 Sign-out).
				// The return path is the default one (Spec 8.7). M4 round 5
				// M4R5-SI-2.
				//
				// Design choice: a token that no key line decrypts ends
				// the session the same way (Spec 8.5 names no answer).
				s.count("invalid")
				http.Redirect(w, r, s.signInURL(r), http.StatusSeeOther)
			case unsafe:
				s.count("invalid")
				s.o.ErrorPage(w, r, http.StatusForbidden)
			case acceptsHTML(r):
				s.count("invalid")
				http.Redirect(w, r, s.signInURL(r), http.StatusSeeOther)
			default:
				s.count("invalid")
				s.o.ErrorPage(w, r, http.StatusUnauthorized)
			}
			return
		}
		if callback {
			s.serveCallback(next, w, r.WithContext(withAuth(r.Context(), a)))
			return
		}
		if unsafe {
			// Spec 8.7: a body above 1 MiB gets the 400 page. A declared
			// length is refused here; the reader stops a longer chunked
			// body. Design choice (M4 review round 4): a 400 refusal of
			// the body counts denied, the one result of the request (Spec
			// 8.1): the session is valid, but the request is refused
			// before its CSRF token can pass.
			if r.ContentLength > maxBody {
				s.count("denied")
				s.o.ErrorPage(w, r, http.StatusBadRequest)
				return
			}
			// The body is read here for each unsafe request, also when the
			// token comes in the header and the handler reads no body
			// (M4 critic C-14); the handler reads the buffered copy.
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
			if err != nil {
				s.count("denied")
				s.o.ErrorPage(w, r, http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			// Design choice (G1): net/http reads the form field _csrf
			// of POST, PUT and PATCH; a DELETE sends the header.
			sent := r.Header.Get("X-CSRF-Token")
			if sent == "" {
				if err := r.ParseForm(); err != nil {
					s.count("denied")
					s.o.ErrorPage(w, r, http.StatusBadRequest)
					return
				}
				sent = r.PostForm.Get("_csrf")
			}
			if !CheckCSRF(sent, a.csrfHash) {
				s.count("denied")
				s.o.ErrorPage(w, r, http.StatusForbidden)
				return
			}
		}
		// Spec 8.1: only a request that passes every check counts ok.
		s.count("ok")
		next.ServeHTTP(w, r.WithContext(withAuth(r.Context(), a)))
	})
}

// PrincipalFrom implements ui.Auth.
func (s *Service) PrincipalFrom(ctx context.Context) *auth.Principal { return PrincipalFrom(ctx) }

// SessionFrom implements ui.Auth.
func (s *Service) SessionFrom(ctx context.Context) *auth.Session { return SessionFrom(ctx) }

// CSRFTokenFrom implements ui.Auth.
func (s *Service) CSRFTokenFrom(ctx context.Context) string { return CSRFTokenFrom(ctx) }

// FormActionOrigins implements ui.Auth: the origins that the CSP
// form-action adds after ui.csp.formAction (Spec 8.7): the origin of the
// end_session_endpoint of the issuer of the mode oidc or gateway (once the
// discovery worked), and the origin of ui.gateway.signOutPath when it is
// an absolute URL. Each origin is there once.
func (s *Service) FormActionOrigins(ctx context.Context) []string {
	var out []string
	add := func(o string, ok bool) {
		if ok && o != "" && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	if m, ok := s.modes[ModeOIDC].(EndSessionOriginer); ok && s.hasMode(ModeOIDC) {
		add(m.EndSessionOrigin(ctx))
	}
	if s.gatewayMode() {
		add(s.o.Gateway.EndSessionOrigin(ctx))
		if u, err := url.Parse(s.o.Config.UI.Gateway.SignOutPath); err == nil && u.IsAbs() && u.Host != "" {
			add(originOf(u), true)
		}
	}
	return out
}

// SignOut implements ui.Auth: POST /ui/sign-out (Spec 8.5). It deletes the
// session (session.sign-out {mode}), deletes the cookie and redirects with
// 303: mode oidc to the end_session_endpoint with client_id and
// post_logout_redirect_uri (503 page until the discovery worked), mode
// gateway to ui.gateway.signOutPath, mode github and an oidc issuer
// without an end_session_endpoint to /ui/sign-in.
func (s *Service) SignOut(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	a := authFrom(ctx)
	if a == nil {
		http.Redirect(w, r, SignInPath, http.StatusSeeOther)
		return
	}
	target := SignInPath
	switch a.s.Mode {
	case ModeGateway:
		target = s.o.Config.UI.Gateway.SignOutPath
	case ModeOIDC:
		m := s.modes[ModeOIDC]
		if su, ok := m.(SignOutURLer); ok {
			u, err := su.SignOutURL(ctx)
			if err != nil {
				s.fault(w, r, &UnavailableError{RetryAfter: IssuerRetryAfter, Err: err})
				return
			}
			if u != "" {
				target = u
			}
		} else if m != nil {
			if u := m.SignOutTarget(ctx, a.s); u != "" {
				target = u
			}
		}
	}
	if err := s.store.Delete(ctx, a.s.IDHash, a.p, audit.ActionSessionSignOut); err != nil && !errors.Is(err, ErrNoSession) {
		s.fault(w, r, err)
		return
	}
	ClearSessionCookie(w)
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// UnlinkedResult is the result value of the Account page after an unlink
// (Spec 8.6 Post/Redirect/Get: a value from a fixed list).
const UnlinkedResult = "unlinked"

// Unlink implements ui.Auth: POST /ui/account/unlink (Spec 8.5) deletes
// the stored GitHub token of a session of the modes oidc and gateway at
// once (account.unlink) and redirects with 303 to the Account page. A
// github session has no link: the 404 page.
func (s *Service) Unlink(w http.ResponseWriter, r *http.Request) {
	a := authFrom(r.Context())
	if a == nil || a.s.Mode == ModeGitHub {
		s.o.ErrorPage(w, r, http.StatusNotFound)
		return
	}
	if err := s.store.ClearToken(r.Context(), a.s.IDHash, ""); err != nil {
		if errors.Is(err, ErrNoSession) {
			ClearSessionCookie(w)
			http.Redirect(w, r, SignInPath, http.StatusSeeOther)
			return
		}
		s.fault(w, r, err)
		return
	}
	http.Redirect(w, r, accountPath+"?result="+UnlinkedResult, http.StatusSeeOther)
}

// signInLabels are the button texts of the sign-in page (Spec 8.6).
var signInLabels = map[string]string{ModeOIDC: "Sign in with OpenID Connect", ModeGitHub: "Sign in with GitHub"}

// SignInLinks implements ui.Auth: one GET link for each mode of
// ui.signInModes with a flow, in the order of the list (Spec 8.5, Spec
// 8.7: the buttons are links, not forms); none in the mode gateway.
func (s *Service) SignInLinks(ret string) []ui.SignInLink {
	var out []ui.SignInLink
	q := "?return=" + url.QueryEscape(SafeReturn(ret))
	for _, m := range s.o.Config.UI.SignInModes {
		if l, ok := signInLabels[m]; ok {
			out = append(out, ui.SignInLink{Mode: m, Label: l, URL: "/oauth/" + m + "/start" + q})
		}
	}
	return out
}

// LinkURL implements ui.Auth: GET /oauth/github/link?return=<path> when
// ui.github.clientId has a value and the link has its flow, else "" (Spec
// 8.5 "GitHub account link"). The Account page shows it only for a
// session of the modes oidc and gateway.
func (s *Service) LinkURL(ret string) string {
	if s.o.Config.UI.GitHub.ClientID == "" || s.o.Linker == nil {
		return ""
	}
	return pathGitHubLink + "?return=" + url.QueryEscape(SafeReturn(ret))
}

// ListSessions implements ui.Auth: the Sessions screen (Spec 8.6).
// A cursor that the store did not give is the 400 page with the code
// invalid-parameter (Spec 7.2).
func (s *Service) ListSessions(ctx context.Context, cursor string, limit int) ([]auth.Session, string, error) {
	list, next, err := s.store.List(ctx, cursor, limit)
	if errors.Is(err, ErrInvalidCursor) {
		return nil, "", &apierr.Error{Code: apierr.CodeInvalidParameter, Message: "invalid cursor", Err: err}
	}
	return list, next, err
}

// Handle is the handle of a session on the Sessions screen: the base64url
// form of id_hash, never the cookie value (Spec 8.6).
func Handle(s *auth.Session) string { return base64.RawURLEncoding.EncodeToString(s.IDHash) }

// DeleteSession implements ui.Auth: the delete of the Sessions screen
// (Spec 8.6). A caller without system gets auth.ErrForbidden and a denied
// session.delete row; a handle without a row gives ErrNoSession (the 404
// page) and a failed row with the target NULL; else the row goes with an
// ok row (Spec 8.3, ADR-038). An authorizer that did not decide (GitHub did
// not answer, or the lookup budget of the request ended, Spec 8.4) writes
// no row (Spec 8.3).
func (s *Service) DeleteSession(ctx context.Context, p *auth.Principal, handle string) error {
	id, err := base64.RawURLEncoding.Strict().DecodeString(handle)
	if err != nil {
		id = nil
	}
	allowed := p != nil && p.System
	if allowed && s.o.Authorizer != nil {
		// Spec 8.4 "Caches": the System check (GET /user for a mode-github
		// principal) shares the lookup budget of the request; a lookup that
		// the budget ends is no decision (M4 round 5 M4R5-UI-1).
		lctx, cancel := restapi.LookupContext(ctx)
		defer cancel()
		err := s.o.Authorizer.Check(lctx, p, auth.Requirement{System: true})
		var ue *auth.UnavailableError
		switch {
		case errors.As(err, &ue), errors.Is(err, auth.ErrUnauthenticated):
			return err
		case err != nil && !errors.Is(err, auth.ErrForbidden) && restapi.BudgetEnded(ctx, lctx):
			return &auth.UnavailableError{RetryAfter: auth.DefaultRetryAfter}
		case err != nil:
			allowed = false
		}
	}
	if !allowed {
		if err := s.store.DenyDelete(ctx, id, p); err != nil {
			return err
		}
		return auth.ErrForbidden
	}
	err = s.store.Delete(ctx, id, p, audit.ActionSessionDelete)
	if errors.Is(err, ErrNoSession) {
		// The UI maps ui.ErrNotFound to the 404 page (Spec 8.6).
		return fmt.Errorf("%w: %w", ErrNoSession, ui.ErrNotFound)
	}
	return err
}

// OAuthHandler implements ui.Auth: the GET paths of /oauth (Spec 8.5 "The
// sign-in paths"). A path of a mode that ui.signInModes does not have
// gives the 404 page. GET /oauth/github/callback serves the sign-in of the
// mode github and the account link; the auth cookie tells which flow.
// Spec 8.7 "Order of the UI checks" step 7: an unknown path is the 404 page
// for each method; a known path answers another method than GET and HEAD
// with 405 and Allow.
func (s *Service) OAuthHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.oauthPathServed(r.URL.Path) {
			s.o.ErrorPage(w, r, http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", http.MethodGet+", "+http.MethodHead)
			s.o.ErrorPage(w, r, http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case pathOIDCStart:
			s.modes[ModeOIDC].Start(w, r)
		case pathOIDCCallback:
			s.modes[ModeOIDC].Callback(w, r)
		case pathGitHubStart:
			s.modes[ModeGitHub].Start(w, r)
		case pathGitHubCallback:
			s.modes[ModeGitHub].Callback(w, r)
		case pathGitHubLink:
			s.link(w, r)
		}
	})
}

// oauthPathServed reports whether path is one of the /oauth paths that
// this configuration serves (Spec 8.5): the start and callback of a mode
// of ui.signInModes with a flow, the GitHub callback also for the account
// link, and the link path when the link is configured.
func (s *Service) oauthPathServed(path string) bool {
	flow := func(name string) bool { return s.modes[name] != nil && s.hasMode(name) }
	switch path {
	case pathOIDCStart, pathOIDCCallback:
		return flow(ModeOIDC)
	case pathGitHubStart:
		return flow(ModeGitHub)
	case pathGitHubCallback:
		return s.modes[ModeGitHub] != nil && (s.hasMode(ModeGitHub) || s.LinkURL("") != "")
	case pathGitHubLink:
		return s.LinkURL("") != ""
	}
	return false
}

// link is GET /oauth/github/link (Spec 8.5): the start of the account link
// of a session of the modes oidc and gateway. Middleware has already sent
// a request without a session to the sign-in page (or the 401 page).
func (s *Service) link(w http.ResponseWriter, r *http.Request) {
	a := authFrom(r.Context())
	switch {
	case s.LinkURL("") == "" || (a != nil && a.s.Mode == ModeGitHub):
		s.o.ErrorPage(w, r, http.StatusNotFound)
	case a == nil:
		http.Redirect(w, r, s.signInURL(r), http.StatusSeeOther)
	default:
		s.o.Linker.Link(w, r, a.s)
	}
}
