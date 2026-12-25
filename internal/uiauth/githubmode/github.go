// Package githubmode is the sign-in mode github of the Web UI and the
// GitHub account link of the modes oidc and gateway (Spec 8.5, EE-180):
// the OAuth web flow of the GitHub App with PKCE S256, the user read with
// GET /user, the github session with the expiry cap of the user token, and
// the encrypted user token of a link. It implements uiauth.FlowMode and
// uiauth.GitHubLinker; the uiauth Service routes GET /oauth/github/start,
// GET /oauth/github/link and GET /oauth/github/callback to it.
package githubmode

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/oauth2"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

// Mode is the name of the mode (Spec 8.5, ui_session.mode).
const Mode = "github"

// The paths of the flow (Spec 8.5 "The sign-in paths").
const (
	StartPath    = "/oauth/github/start"
	LinkPath     = "/oauth/github/link"
	CallbackPath = "/oauth/github/callback"
)

// The endpoint labels of plumbline_github_requests_total (Spec 8.5, Spec
// 10.4.2): the code exchange; the user read is /user (package rbac).
const EndpointAccessToken = "/login/oauth/access_token"

// The causes of a denied session.sign-in row (Spec 8.3).
const (
	CauseState      = "state"
	CauseAuthCookie = "auth-cookie"
	CauseIdPError   = "idp-error"
	CauseExchange   = "exchange"
	CauseUserLookup = "user-lookup"
)

// UserResolver reads the GitHub user of a user token with GET /user:
// *rbac.GitHub (Spec 8.4), which counts the call with the endpoint /user.
type UserResolver interface {
	Resolve(ctx context.Context, token string) (*auth.PlatformUser, error)
}

// ErrorPage writes the error page of the UI with the status (Spec 8.7).
type ErrorPage func(w http.ResponseWriter, r *http.Request, status int)

// Options are the parts of the mode.
type Options struct {
	Config *config.Config
	// ClientSecret is the content of ui.github.clientSecretFile.
	ClientSecret config.Secret
	Store        uiauth.Store
	Keys         uiauth.Sealer
	// HTTPClient has the client HTTPS options (Spec 11.8.3).
	HTTPClient *http.Client
	// Users reads the user of a new token (*rbac.GitHub).
	Users UserResolver
	// GitHubRequests is plumbline_github_requests_total curried with the
	// role (labels endpoint, code); nil: no counts.
	GitHubRequests *prometheus.CounterVec
	// ErrorPage renders the error pages; nil: a plain text page.
	ErrorPage ErrorPage
	Log       *slog.Logger     // nil: slog.Default()
	Now       func() time.Time // nil: time.Now
	// CallTimeout bounds the code exchange and GET /user of a callback
	// together; 0: uiauth.CallbackTimeout. Tests shorten it.
	CallTimeout time.Duration
}

// GitHub is the mode github and the account link. It is safe for
// concurrent use.
type GitHub struct {
	o           Options
	oauth       oauth2.Config
	client      *http.Client // the HTTP client that counts the code exchange
	callTimeout time.Duration
}

var (
	_ uiauth.FlowMode     = (*GitHub)(nil)
	_ uiauth.GitHubLinker = (*GitHub)(nil)
)

// New returns the mode for o.Config.UI.GitHub and platform.webUrl.
func New(o Options) *GitHub {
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
	base := o.HTTPClient
	if base == nil {
		base = http.DefaultClient
	}
	c := *base
	rt := c.Transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	c.Transport = countingTransport{base: rt, counter: o.GitHubRequests}
	gh := o.Config.UI.GitHub
	web := strings.TrimSuffix(string(o.Config.Platform.WebURL), "/")
	callTimeout := o.CallTimeout
	if callTimeout <= 0 {
		callTimeout = uiauth.CallbackTimeout
	}
	return &GitHub{
		o:           o,
		client:      &c,
		callTimeout: callTimeout,
		// Spec 8.5: on github.com, <platform.webUrl>/login/oauth/authorize
		// and .../access_token; the flow asks for no scope (the permissions
		// of the GitHub App apply).
		oauth: oauth2.Config{
			ClientID: gh.ClientID, ClientSecret: o.ClientSecret.Value(), RedirectURL: string(gh.RedirectURI),
			Endpoint: oauth2.Endpoint{AuthURL: web + "/login/oauth/authorize", TokenURL: web + EndpointAccessToken,
				AuthStyle: oauth2.AuthStyleInParams},
		},
	}
}

// Name implements uiauth.FlowMode.
func (m *GitHub) Name() string { return Mode }

// SignOutTarget implements uiauth.FlowMode: the flow of the mode github
// has no sign-out at GitHub, so the target is /ui/sign-in ("") (Spec 8.5).
func (m *GitHub) SignOutTarget(context.Context, *auth.Session) string { return "" }

// Start implements uiauth.FlowMode: GET /oauth/github/start?return=<path>
// (Spec 8.5 mode github).
func (m *GitHub) Start(w http.ResponseWriter, r *http.Request) {
	m.begin(w, r, uiauth.PurposeGitHub, nil)
}

// Link implements uiauth.GitHubLinker: GET /oauth/github/link?return=<path>
// with the session s of the request (Spec 8.5 "GitHub account link"). The
// auth cookie holds the id_hash of s.
func (m *GitHub) Link(w http.ResponseWriter, r *http.Request, s *auth.Session) {
	if m.oauth.ClientID == "" {
		m.o.ErrorPage(w, r, http.StatusNotFound)
		return
	}
	if s == nil || s.Mode == Mode {
		// Only a session of the mode oidc or gateway links an account.
		m.o.ErrorPage(w, r, http.StatusForbidden)
		return
	}
	m.begin(w, r, uiauth.PurposeLink, s.IDHash)
}

// begin seals the state of a new flow into __Host-plb_auth and redirects
// to the authorization endpoint with state and the S256 challenge (Spec
// 8.5, Spec 8.7).
func (m *GitHub) begin(w http.ResponseWriter, r *http.Request, purpose string, link []byte) {
	st, err := uiauth.NewAuthState(purpose, r.URL.Query().Get("return"), link, m.o.Now())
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
	http.Redirect(w, r, m.oauth.AuthCodeURL(st.State, oauth2.S256ChallengeOption(st.Verifier)), http.StatusSeeOther)
}

// Callback implements uiauth.FlowMode: GET /oauth/github/callback for the
// sign-in and for the link; the auth cookie tells which flow (Spec 8.5).
// It deletes the auth cookie, checks it, state (constant time) and the
// error parameter, exchanges the code with the verifier, reads the user and
// then makes the github session or stores the token of the link.
func (m *GitHub) Callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := m.o.Now()
	// Spec 7.1, Spec 8.7: the code exchange and GET /user end within the
	// callback budget from the start of the callback, so that the denied
	// row and the error page come before the write deadline of the page.
	callCtx, cancel := context.WithTimeout(ctx, m.callTimeout)
	defer cancel()
	uiauth.ClearAuthCookie(w)
	raw, ok := uiauth.AuthCookie(r)
	if !ok {
		m.deny(w, r, "", CauseAuthCookie)
		return
	}
	st, err := uiauth.OpenAuth(m.o.Keys, raw, now)
	// A sign-in of the mode github needs the mode in ui.signInModes; else
	// the callback serves only the link (Spec 8.5).
	if err != nil || (st.Purpose != uiauth.PurposeGitHub && st.Purpose != uiauth.PurposeLink) ||
		(st.Purpose == uiauth.PurposeGitHub && !m.signInMode()) {
		m.deny(w, r, "", CauseAuthCookie)
		return
	}
	q := r.URL.Query()
	if !uiauth.EqualSecret(q.Get("state"), st.State) {
		m.deny(w, r, st.Purpose, CauseState)
		return
	}
	if q.Get("error") != "" {
		m.deny(w, r, st.Purpose, CauseIdPError)
		return
	}
	// Spec 8.7: "A callback of the purpose link needs a session whose
	// id_hash equals the one in the cookie." The check runs before the
	// exchange, so a foreign callback spends no code.
	var linked *auth.Session
	if st.Purpose == uiauth.PurposeLink {
		cookie, ok := uiauth.SessionCookie(r)
		if !ok {
			m.refuseLink(w, r, "no session")
			return
		}
		s, _, _, err := m.o.Store.Lookup(ctx, cookie)
		switch {
		case errors.Is(err, uiauth.ErrNoSession):
			m.refuseLink(w, r, "no session")
			return
		case err != nil:
			m.internal(w, r, err)
			return
		case subtle.ConstantTimeCompare(s.IDHash, st.LinkSession) != 1:
			m.refuseLink(w, r, "another session")
			return
		}
		linked = s
	}
	tok, err := m.oauth.Exchange(context.WithValue(callCtx, oauth2.HTTPClient, m.client), q.Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil || tok.AccessToken == "" {
		m.o.Log.Info("the GitHub code exchange failed", "error", exchangeError(err))
		m.deny(w, r, st.Purpose, CauseExchange)
		return
	}
	user, err := m.o.Users.Resolve(callCtx, tok.AccessToken)
	if err != nil {
		var ue *auth.UnavailableError
		m.o.Log.Info("GET /user with a new GitHub user token failed", "unavailable", errors.As(err, &ue))
		if st.Purpose == uiauth.PurposeLink {
			m.refuseLink(w, r, "user lookup")
			return
		}
		m.deny(w, r, st.Purpose, CauseUserLookup)
		return
	}
	data := uiauth.PlatformTokenData{Token: tok.AccessToken, Expiry: tok.Expiry, UserID: user.ID, Login: user.Login}
	if linked != nil {
		m.link(w, r, linked, data, st.Return, now)
		return
	}
	// Spec 8.5: a github session ends at the expiry of the user token if
	// that comes before created_at + ui.sessionAge.
	expires := now.Add(m.o.Config.UI.SessionAge)
	if !data.Expiry.IsZero() && data.Expiry.Before(expires) {
		expires = data.Expiry
	}
	replace, _ := uiauth.SessionCookie(r)
	cookie, s, err := m.o.Store.Create(ctx, uiauth.NewSession{
		Mode: Mode, Subject: "github:" + strconv.FormatInt(user.ID, 10), DisplayName: user.Login,
		Groups: []string{}, Roles: []string{}, Token: &data, ExpiresAt: expires, ReplaceCookie: replace,
	})
	if err != nil {
		m.internal(w, r, err)
		return
	}
	uiauth.CallbackResult(ctx, true) // Spec 8.1, Spec 10.10.22
	uiauth.SetSessionCookie(w, cookie, s.ExpiresAt, now)
	http.Redirect(w, r, uiauth.SafeReturn(st.Return), http.StatusSeeOther)
}

// link stores the token in the session s with a new session ID (Spec 8.5:
// "one UPDATE sets the new id_hash, the new csrf_hash and the token, and
// the response sets the new cookie"); Store.SetToken writes account.link.
func (m *GitHub) link(w http.ResponseWriter, r *http.Request, s *auth.Session, data uiauth.PlatformTokenData, ret string, now time.Time) {
	cookie, err := m.o.Store.SetToken(r.Context(), s.IDHash, data)
	if errors.Is(err, uiauth.ErrNoSession) {
		m.refuseLink(w, r, "the session ended")
		return
	}
	if err != nil {
		m.internal(w, r, err)
		return
	}
	uiauth.CallbackResult(r.Context(), true) // Spec 8.1, Spec 10.10.22
	uiauth.SetSessionCookie(w, cookie, s.ExpiresAt, now)
	http.Redirect(w, r, uiauth.SafeReturn(ret), http.StatusSeeOther)
}

// signInMode reports whether github is a sign-in mode (ui.signInModes).
// Without it, /oauth/github/callback serves only the account link.
func (m *GitHub) signInMode() bool { return slices.Contains(m.o.Config.UI.SignInModes, Mode) }

// deny refuses a callback. For the sign-in (and a callback whose purpose is
// unknown while github is a sign-in mode) it writes the limited denied
// session.sign-in row with the mode github and the cause (Spec 8.3); for a
// link, and for a callback whose purpose is unknown while github is no
// sign-in mode, it writes no row. It records the count result invalid
// (Spec 8.1, Spec 10.10.22) and answers the 403 page.
//
// Design choice: a refused callback answers the 403 page; Spec 8.5 names
// no status. A refused link writes no audit row, because Spec 8.3 has no
// denied form of account.link and a link is no sign-in. Spec 8.3 writes
// session.sign-in only at "the callback of the mode oidc or github", so a
// deployment without the mode github writes none (M4 round 1 M4R1-SI-3).
func (m *GitHub) deny(w http.ResponseWriter, r *http.Request, purpose, cause string) {
	if purpose == uiauth.PurposeLink || (purpose == "" && !m.signInMode()) {
		m.refuseLink(w, r, cause)
		return
	}
	m.o.Log.Info("a UI sign-in was refused", "mode", Mode, "cause", cause)
	uiauth.CallbackResult(r.Context(), false)
	if err := m.o.Store.AuditDenied(r.Context(), Mode, cause, ""); err != nil {
		m.o.Log.Error("the audit row of a refused UI sign-in failed", "mode", Mode, "cause", cause, "error", err,
			"requestId", apierr.RequestID(w))
	}
	m.o.ErrorPage(w, r, http.StatusForbidden)
}

// refuseLink refuses a link callback: the count result invalid (Spec 8.1,
// Spec 10.10.22) and the 403 page.
func (m *GitHub) refuseLink(w http.ResponseWriter, r *http.Request, reason string) {
	m.o.Log.Info("a GitHub account link was refused", "reason", reason)
	uiauth.CallbackResult(r.Context(), false)
	m.o.ErrorPage(w, r, http.StatusForbidden)
}

func (m *GitHub) internal(w http.ResponseWriter, r *http.Request, err error) {
	m.o.Log.Error("a GitHub sign-in or link failed", "error", err, "requestId", apierr.RequestID(w))
	m.o.ErrorPage(w, r, http.StatusInternalServerError)
}

// exchangeError returns the error code of the token endpoint, never the
// body or a URL query.
func exchangeError(err error) string {
	if err == nil {
		return "no access token"
	}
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

// countingTransport counts each code exchange in
// plumbline_github_requests_total with the endpoint
// /login/oauth/access_token and the status, or "error" without an answer
// (Spec 8.5, Spec 10.4.2; M4 critic C-17).
type countingTransport struct {
	base    http.RoundTripper
	counter *prometheus.CounterVec
}

func (t countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if t.counter != nil {
		code := "error"
		if err == nil {
			code = strconv.Itoa(resp.StatusCode)
		}
		t.counter.WithLabelValues(EndpointAccessToken, code).Inc()
	}
	return resp, err
}
