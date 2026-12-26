package ui

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// The modes of ui.signInModes that the pages read (Spec 8.5).
const (
	modeGateway = "gateway"
	modeGitHub  = "github"
)

// The paths that the framework redirects to (Spec 8.5, Spec 8.6).
const (
	accountPath = "/ui/account"
	signInPath  = "/ui/sign-in"
)

// ErrNotFound is an error of a part of the UI that the 404 page answers,
// for example the delete of a session handle without a row (Spec 8.6
// Sessions screen). The uiauth service wraps its ErrNoSession with it.
var ErrNotFound = errors.New("ui: not found")

// errNoAuth and errNoServices are wiring errors (500): a route that needs
// Options.Auth or Options.Services without it.
var (
	errNoAuth     = errors.New("ui: Options.Auth is required")
	errNoServices = errors.New("ui: Options.Services is required")
)

// tokenRefuser is the part of the uiauth service that handles a stored
// GitHub token that GitHub refused at an RBAC call (Spec 8.5): a github
// session ends with 303 to the sign-in page (retry nil); a linked token
// goes, and retry is the request with the principal of the role grants
// ("The request continues with the role grants"). *uiauth.Service
// implements it; an Auth without it gives the 401 page.
type tokenRefuser interface {
	TokenRefused(w http.ResponseWriter, r *http.Request) (retry *http.Request)
}

// errorMessages are the fixed texts of the error pages. The UI shows an
// error ID, never a stack trace, a database error or a token (Spec 8.7
// "Other headers and rules"), so no page shows the text of an error.
var errorMessages = map[int]string{
	http.StatusBadRequest:          "The request is not valid.",
	http.StatusUnauthorized:        "You are not signed in, or your sign-in is no longer valid.",
	http.StatusForbidden:           "You do not have access to this page or action.",
	http.StatusNotFound:            "This page does not exist.",
	http.StatusMethodNotAllowed:    "This page does not accept this method.",
	http.StatusConflict:            "The action conflicts with the current state.",
	http.StatusInternalServerError: "An internal error occurred.",
	http.StatusBadGateway:          "A part of Plumbline did not answer completely.",
	http.StatusServiceUnavailable:  "A service that Plumbline needs did not answer. Try again later.",
}

// errorData is the data of the error pages (templates error and
// unauthorized).
type errorData struct {
	Status    int
	Text      string // the HTTP reason phrase
	Message   string // a fixed text
	Code      string // a machine code of Spec 7.2, from a fixed list
	RequestID string // Plumbline-Request-Id: the error ID (Spec 8.7)
	Reload    string // 401 in mode gateway: the link that reloads the page
	SignIn    string // 401 in the modes oidc and github: the sign-in link
}

// errorPage writes the error page of status (Spec 8.7: "The UI shows an
// error ID").
func (u *UI) errorPage(w http.ResponseWriter, r *http.Request, status int) {
	u.errorPageWith(w, r, status, "", "")
}

// errorPageWith writes the error page of status with a fixed message (""
// for the text of the status) and a machine code ("" for none).
func (u *UI) errorPageWith(w http.ResponseWriter, r *http.Request, status int, message, code string) {
	name, data := u.rd.errorPage(w, r, status, message, code)
	u.render(w, r, status, name, data)
}

// unauthorized writes the 401 page.
func (u *UI) unauthorized(w http.ResponseWriter, r *http.Request) {
	u.errorPage(w, r, http.StatusUnauthorized)
}

// errorPage returns the template and the page of an error page; it sets
// Cache-Control: no-store (Spec 8.6: an unknown static file gets 404 with
// no-store; an error page holds no cacheable content).
func (rd *renderer) errorPage(w http.ResponseWriter, r *http.Request, status int, message, code string) (string, Page) {
	if message == "" {
		message = errorMessages[status]
	}
	d := errorData{
		Status:    status,
		Text:      http.StatusText(status),
		Message:   message,
		Code:      code,
		RequestID: apierr.RequestID(w),
	}
	name := "error"
	if status == http.StatusUnauthorized {
		name = "unauthorized"
		if rd.gateway {
			// Spec 8.5 mode gateway: "401 page with a reload link. The
			// Gateway then signs the user in again."
			d.Reload = reloadTarget(r)
		} else {
			d.SignIn = signInPath
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	return name, Page{Title: strconv.Itoa(status) + " " + d.Text, Data: d}
}

// reloadTarget is the link of the reload: the path of a GET or HEAD under
// /ui/ (the chain has checked the path, step 3), else /ui/.
func reloadTarget(r *http.Request) string {
	p := r.URL.EscapedPath()
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(p, "/ui/") && !badPath(r) {
		return p
	}
	return "/ui/"
}

// ErrorPage returns the error page writer of the UI for the parts that
// answer before the UI handler, the uiauth service (uiauth.Options.ErrorPage):
// the layout with the status, a fixed text and the error ID, no error text
// (Spec 8.7). The 401 page has the reload link in mode gateway and the
// sign-in link in the modes oidc and github (Spec 8.5).
func ErrorPage(cfg *config.Config, version string, log *slog.Logger) (func(w http.ResponseWriter, r *http.Request, status int), error) {
	if log == nil {
		log = slog.Default()
	}
	rd, err := newRenderer(cfg, version, log)
	if err != nil {
		return nil, err
	}
	return func(w http.ResponseWriter, r *http.Request, status int) {
		name, data := rd.errorPage(w, r, status, "", "")
		rd.execute(w, r, status, name, data)
	}, nil
}

// logAttrs returns the attributes of a UI error log line: the route, the
// request ID that the error page shows as its error ID, the method and
// the path (as apierr.WriteInternal logs them), then kv. Spec 7.2
// "Errors": "plumbline-api writes the full internal error and the request
// ID to its log"; Spec 8.7 "Errors": "The UI shows an error ID". The
// listener sets Plumbline-Request-Id on w before the UI handler runs.
func logAttrs(w http.ResponseWriter, r *http.Request, kv ...any) []any {
	return append([]any{"route", RouteOf(r), "requestId", apierr.RequestID(w),
		"method", r.Method, "path", r.URL.EscapedPath()}, kv...)
}

// fail answers the error of a service call or of a part of the framework
// with its page (M4 plan Section 1.5 item 2):
//   - auth.ErrForbidden: the 403 page;
//   - auth.ErrUnauthenticated: GitHub refused the stored token (Spec 8.5),
//     see tokenRefused;
//   - *auth.UnavailableError: the 503 page with Retry-After and the code
//     rbac-unavailable (Spec 7.2, Spec 8.4);
//   - ErrNotFound: the 404 page;
//   - *apierr.Error: the page of the status of its code (Spec 7.2, strict
//     mode) with the code and Retry-After;
//   - a body above 1 MiB: the 400 page (Spec 8.7 "CSRF");
//   - any other error: the 500 page; the role logs the error with the
//     route and the request ID (Spec 7.2 "Errors", Spec 10.6 rule 6), the
//     page shows only the error ID.
func (u *UI) fail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		ue *auth.UnavailableError
		ae *apierr.Error
		me *http.MaxBytesError
	)
	switch {
	case errors.Is(err, auth.ErrForbidden):
		u.errorPage(w, r, http.StatusForbidden)
	case errors.Is(err, auth.ErrUnauthenticated):
		u.tokenRefused(w, r)
	case errors.As(err, &ue):
		w.Header().Set("Retry-After", strconv.Itoa(ue.RetryAfterSeconds()))
		u.errorPageWith(w, r, http.StatusServiceUnavailable, "", string(apierr.CodeRBACUnavailable))
	case errors.Is(err, ErrNotFound):
		u.errorPage(w, r, http.StatusNotFound)
	case errors.As(err, &me):
		u.errorPage(w, r, http.StatusBadRequest)
	case errors.As(err, &ae):
		status := ae.Code.Status(apierr.ModeStrict)
		if status >= http.StatusInternalServerError && ae.Code != apierr.CodeRBACUnavailable && ae.Code != apierr.CodeTooManyStreams {
			u.o.Log.Error("ui request failed", logAttrs(w, r, "error", err.Error())...)
		}
		if ae.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(ae.RetryAfter))
		}
		code := string(ae.Code)
		if ae.Code == apierr.CodeInternal {
			code = ""
		}
		u.errorPageWith(w, r, status, "", code)
	default:
		u.o.Log.Error("ui request failed", logAttrs(w, r, "error", err.Error())...)
		u.errorPage(w, r, http.StatusInternalServerError)
	}
}

// tokenRefused handles auth.ErrUnauthenticated of a service call: the
// uiauth service ends the github session or removes the linked token
// (Spec 8.5). For a link, the route runs once more with the principal of
// the role grants; a second refusal, a request outside a route or an Auth
// without the handler gives the 401 page.
func (u *UI) tokenRefused(w http.ResponseWriter, r *http.Request) {
	rc := routeFrom(r.Context())
	tr, ok := u.o.Auth.(tokenRefuser)
	if !ok || rc == nil || rc.retried {
		u.unauthorized(w, r)
		return
	}
	retry := tr.TokenRefused(w, r)
	if retry == nil {
		return
	}
	next := &routeCtx{rt: rc.rt, ps: rc.ps, retried: true, placed: rc.placed}
	u.dispatch(w, retry.WithContext(withRoute(retry.Context(), next)), next.rt, next.ps)
}
