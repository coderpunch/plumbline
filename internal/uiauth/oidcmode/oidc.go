// Package oidcmode is the sign-in mode oidc of the Web UI (Spec 8.5 mode
// oidc): the authorization code flow with PKCE S256 against
// ui.oidc.issuerUrl, the check of the ID token, the ui_session row and the
// sign-out target. It implements uiauth.FlowMode; the uiauth Service routes
// GET /oauth/oidc/start and GET /oauth/oidc/callback to it.
package oidcmode

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/uiauth"
	"github.com/coderpunch/plumbline/internal/uiauth/oidcdisc"
)

// Mode is the name of the mode (Spec 8.5, ui_session.mode).
const Mode = "oidc"

// The paths of the mode (Spec 8.5 "The sign-in paths").
const (
	StartPath    = "/oauth/oidc/start"
	CallbackPath = "/oauth/oidc/callback"
	signInPath   = "/ui/sign-in"
)

// The causes of a denied session.sign-in row (Spec 8.3).
const (
	CauseState      = "state"
	CauseAuthCookie = "auth-cookie"
	CauseIdPError   = "idp-error"
	CauseExchange   = "exchange"
	CauseIDToken    = "id-token"
	CauseNonce      = "nonce"
)

// ErrorPage writes the error page of the UI with the status (Spec 8.7: an
// error ID, never a stack trace, a database error or a token).
type ErrorPage func(w http.ResponseWriter, r *http.Request, status int)

// Options are the parts of the mode.
type Options struct {
	Config *config.Config
	// ClientSecret is the content of ui.oidc.clientSecretFile.
	ClientSecret config.Secret
	Store        uiauth.Store
	Keys         uiauth.Sealer
	// HTTPClient has the client HTTPS options (Spec 11.8.3).
	HTTPClient *http.Client
	// ErrorPage renders the error pages; nil: a plain text page.
	ErrorPage ErrorPage
	Log       *slog.Logger     // nil: slog.Default()
	Now       func() time.Time // nil: time.Now
	// CallTimeout bounds the issuer calls of a callback; 0:
	// uiauth.CallbackTimeout. Tests shorten it.
	CallTimeout time.Duration
}

// OIDC is the mode oidc. It is safe for concurrent use.
type OIDC struct {
	o           Options
	cfg         config.UIOIDC
	disc        *oidcdisc.Discovery
	base        string // ui.publicUrl without the final "/"
	callTimeout time.Duration
}

var _ uiauth.FlowMode = (*OIDC)(nil)

// New returns the mode for o.Config.UI.OIDC. It makes no call; Warm starts
// the discovery in the background.
func New(o Options) *OIDC {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.ErrorPage == nil {
		o.ErrorPage = func(w http.ResponseWriter, _ *http.Request, status int) {
			http.Error(w, http.StatusText(status), status)
		}
	}
	callTimeout := o.CallTimeout
	if callTimeout <= 0 {
		callTimeout = uiauth.CallbackTimeout
	}
	ui := o.Config.UI
	return &OIDC{
		o: o, cfg: ui.OIDC, base: strings.TrimSuffix(string(ui.PublicURL), "/"), callTimeout: callTimeout,
		disc: oidcdisc.New(oidcdisc.Options{Issuer: string(ui.OIDC.IssuerURL), HTTPClient: o.HTTPClient, Log: o.Log, Now: o.Now}),
	}
}

// Name implements uiauth.FlowMode.
func (m *OIDC) Name() string { return Mode }

// Warm runs the discovery of ui.oidc.issuerUrl in the background (Spec
// 8.5: "a background try at the start").
func (m *OIDC) Warm(ctx context.Context) { m.disc.Warm(ctx) }

// EndSessionOrigin is the origin of the end_session_endpoint once the
// discovery worked, for the CSP form-action (Spec 8.7). It makes no call.
func (m *OIDC) EndSessionOrigin(context.Context) (string, bool) { return m.disc.EndSessionOrigin() }

func (m *OIDC) oauth(meta *oidcdisc.Metadata) *oauth2.Config {
	return &oauth2.Config{
		ClientID: m.cfg.ClientID, ClientSecret: m.o.ClientSecret.Value(), Endpoint: meta.Endpoint,
		RedirectURL: m.base + CallbackPath, Scopes: m.cfg.Scopes,
	}
}

func (m *OIDC) clientContext(ctx context.Context) context.Context {
	if m.o.HTTPClient == nil {
		return ctx
	}
	return gooidc.ClientContext(ctx, m.o.HTTPClient)
}

// Start implements uiauth.FlowMode: GET /oauth/oidc/start?return=<path>
// (Spec 8.5 mode oidc step 2). It makes state, nonce and the PKCE verifier,
// seals them with the checked return path into __Host-plb_auth and
// redirects to the authorization endpoint. Until the discovery works, it
// answers the 503 page.
func (m *OIDC) Start(w http.ResponseWriter, r *http.Request) {
	meta, err := m.disc.Metadata(r.Context())
	if err != nil {
		m.fault(w, r, err)
		return
	}
	st, err := uiauth.NewAuthState(uiauth.PurposeOIDC, r.URL.Query().Get("return"), nil, m.o.Now())
	if err != nil {
		m.internal(w, r, err)
		return
	}
	v, err := uiauth.SealAuth(m.o.Keys, st)
	if err != nil {
		m.internal(w, r, err)
		return
	}
	uiauth.SetAuthCookie(w, v)
	// Spec 8.5: response_type=code, the scopes ui.oidc.scopes and
	// code_challenge_method=S256; the response mode stays query (Spec 8.7).
	u := m.oauth(meta).AuthCodeURL(st.State, gooidc.Nonce(st.Nonce), oauth2.S256ChallengeOption(st.Verifier))
	http.Redirect(w, r, u, http.StatusSeeOther)
}

// Callback implements uiauth.FlowMode: GET /oauth/oidc/callback (Spec 8.5
// mode oidc steps 3 to 6). It deletes __Host-plb_auth, checks the cookie,
// state (constant time) and the error parameter, exchanges the code with
// the verifier and the client secret, verifies the ID token and its nonce,
// makes the session and redirects with 303 to the return path. A refusal
// writes a limited denied session.sign-in row with its cause (Spec 8.3)
// and answers the 403 page; a fault of the issuer answers the 503 page and
// writes no row.
func (m *OIDC) Callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := m.o.Now()
	// Spec 7.1, Spec 8.7: the calls to the issuer (the discovery, the code
	// exchange and a key fetch of the ID token check) end within the
	// callback budget from the start of the callback, and at the latest at
	// the end of the lookup budget of the request (25 s after its start),
	// so that the row and the page come before the write deadline of 30 s
	// also after a slow session check of the Middleware.
	//
	// Design choice (M4 round 5, M4R5-SI-1): the issuer calls are no
	// platform lookups of Spec 8.4, but they share the end of that budget
	// (restapi.LookupContext), which keeps 5 s for the database writes
	// and the page.
	lctx, cancelBudget := restapi.LookupContext(ctx)
	defer cancelBudget()
	callCtx, cancel := context.WithTimeout(lctx, m.callTimeout)
	defer cancel()
	uiauth.ClearAuthCookie(w)
	raw, ok := uiauth.AuthCookie(r)
	if !ok {
		m.deny(w, r, CauseAuthCookie, "")
		return
	}
	st, err := uiauth.OpenAuth(m.o.Keys, raw, now)
	if err != nil || st.Purpose != uiauth.PurposeOIDC {
		m.deny(w, r, CauseAuthCookie, "")
		return
	}
	q := r.URL.Query()
	if !uiauth.EqualSecret(q.Get("state"), st.State) {
		m.deny(w, r, CauseState, "")
		return
	}
	if q.Get("error") != "" {
		m.deny(w, r, CauseIdPError, "")
		return
	}
	meta, err := m.disc.Metadata(callCtx)
	if err != nil {
		m.fault(w, r, err)
		return
	}
	tok, err := m.oauth(meta).Exchange(m.clientContext(callCtx), q.Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil && restapi.BudgetEnded(ctx, lctx) {
		// The request spent its budget before the issuer answered (a slow
		// session check came first): a fault, not a refusal of the issuer
		// (Spec 8.1), so no denied row and no count.
		m.fault(w, r, fmt.Errorf("the code exchange: %s", exchangeError(err)))
		return
	}
	if err != nil {
		m.o.Log.Info("the OIDC code exchange failed", "error", exchangeError(err))
		m.deny(w, r, CauseExchange, "")
		return
	}
	rawID, _ := tok.Extra("id_token").(string)
	if rawID == "" {
		m.deny(w, r, CauseIDToken, "")
		return
	}
	// Spec 8.5 step 4: the algorithms of the discovery document, else
	// RS256; no clock skew in the mode oidc.
	idt, err := m.disc.Verify(callCtx, rawID, gooidc.Config{ClientID: m.cfg.ClientID, SupportedSigningAlgs: meta.Algs, SkipExpiryCheck: true})
	if err != nil {
		if oidcdisc.IsFault(err) {
			m.fault(w, r, err)
			return
		}
		m.o.Log.Info("an OIDC ID token was refused", "error", err)
		m.deny(w, r, CauseIDToken, "")
		return
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		m.deny(w, r, CauseIDToken, "")
		return
	}
	if err := oidcdisc.CheckTimes(claims, now, 0); err != nil || idt.Subject == "" {
		m.deny(w, r, CauseIDToken, "")
		return
	}
	subject := oidcdisc.Subject(idt.Issuer, idt.Subject)
	if !uiauth.EqualSecret(idt.Nonce, st.Nonce) {
		m.deny(w, r, CauseNonce, subject)
		return
	}
	groups := oidcdisc.Groups(claims, m.cfg.GroupsClaim)
	replace, _ := uiauth.SessionCookie(r)
	cookie, s, err := m.o.Store.Create(ctx, uiauth.NewSession{
		Mode: Mode, Subject: subject, DisplayName: oidcdisc.String(claims, "preferred_username"),
		Groups: groups, Roles: auth.MapGroups(groups, m.o.Config.RBAC.OIDCGroups),
		ExpiresAt: now.Add(m.o.Config.UI.SessionAge), ReplaceCookie: replace,
	})
	if err != nil {
		m.internal(w, r, err)
		return
	}
	uiauth.CallbackResult(ctx, true) // Spec 8.1, Spec 10.10.22
	uiauth.SetSessionCookie(w, cookie, s.ExpiresAt, now)
	// Spec 8.5 step 6: the return path is checked again.
	http.Redirect(w, r, uiauth.SafeReturn(st.Return), http.StatusSeeOther)
}

// SignOutTarget implements uiauth.FlowMode (Spec 8.5 mode oidc sign-out):
// the end_session_endpoint with client_id and
// post_logout_redirect_uri=<ui.publicUrl>/ui/sign-in, without id_token_hint;
// "" (/ui/sign-in) without an end_session_endpoint or before the discovery
// worked. SignOutURL also reports the fault.
func (m *OIDC) SignOutTarget(ctx context.Context, _ *auth.Session) string {
	u, _ := m.SignOutURL(ctx)
	return u
}

// SignOutURL is SignOutTarget with the fault of the discovery (Spec 8.5:
// "Until the discovery works, the sign-in and the sign-out of the mode oidc
// answer the 503 error page"). It runs the discovery if it has not worked
// yet.
func (m *OIDC) SignOutURL(ctx context.Context) (string, error) {
	meta, err := m.disc.Metadata(ctx)
	if err != nil {
		return "", err
	}
	if meta.EndSession == "" {
		return "", nil
	}
	u, err := url.Parse(meta.EndSession)
	if err != nil {
		return "", nil
	}
	q := u.Query()
	q.Set("client_id", m.cfg.ClientID)
	q.Set("post_logout_redirect_uri", m.base+signInPath)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// deny writes the limited denied session.sign-in row (Spec 8.3), records
// the count result invalid (Spec 8.1, Spec 10.10.22) and answers the 403
// page.
//
// Design choice: a refused callback answers the 403 page with the error
// ID and a sign-in link; Spec 8.5 names no status for it.
func (m *OIDC) deny(w http.ResponseWriter, r *http.Request, cause, subject string) {
	m.o.Log.Info("a UI sign-in was refused", "mode", Mode, "cause", cause)
	uiauth.CallbackResult(r.Context(), false)
	if err := m.o.Store.AuditDenied(r.Context(), Mode, cause, subject); err != nil {
		m.o.Log.Error("the audit row of a refused UI sign-in failed", "mode", Mode, "cause", cause, "error", err,
			"requestId", apierr.RequestID(w))
	}
	m.o.ErrorPage(w, r, http.StatusForbidden)
}

// fault answers the 503 page for a fault of the issuer (Spec 8.5; M4
// critic C-11). The discovery logged it.
func (m *OIDC) fault(w http.ResponseWriter, r *http.Request, err error) {
	m.o.Log.Warn("the OIDC issuer is not available for a UI sign-in", "mode", Mode, "error", err, "requestId", apierr.RequestID(w))
	m.o.ErrorPage(w, r, http.StatusServiceUnavailable)
}

func (m *OIDC) internal(w http.ResponseWriter, r *http.Request, err error) {
	m.o.Log.Error("a UI sign-in failed", "mode", Mode, "error", err, "requestId", apierr.RequestID(w))
	m.o.ErrorPage(w, r, http.StatusInternalServerError)
}

// exchangeError returns the error code of the token endpoint, never the
// body or a URL query.
func exchangeError(err error) string {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		if re.ErrorCode != "" {
			return re.ErrorCode
		}
		if re.Response != nil {
			return re.Response.Status
		}
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + ": " + ue.Err.Error()
	}
	return "exchange failed"
}
