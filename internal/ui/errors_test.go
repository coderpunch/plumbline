package ui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// secretText is an internal error text that no page may show (Spec 8.7
// "Errors": "The UI shows an error ID, never a stack trace, a database
// error or a token").
const secretText = "pq: password authentication failed for user plumbline token=ghu_secret"

// M4 plan Section 1.5 item 2 and Spec 8.7 "Errors": the page of each error
// of the service layer; each page shows the error ID and never the error
// text; Retry-After for 503 (Spec 7.2 rbac-unavailable, too-many-streams).
func TestFail(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        error
		code       int
		retryAfter string
		show       string // text the page shows
		logged     bool
	}{
		{"forbidden", fmt.Errorf("x: %w", auth.ErrForbidden), http.StatusForbidden, "", "You do not have access", false},
		{"unauthenticated without the token handler", auth.ErrUnauthenticated, http.StatusUnauthorized, "", "Sign in", false},
		{"rbac unavailable", &auth.UnavailableError{RetryAfter: 30 * time.Second}, http.StatusServiceUnavailable, "30", "rbac-unavailable", false},
		{"not found", fmt.Errorf("%w: %s", ErrNotFound, secretText), http.StatusNotFound, "", "This page does not exist.", false},
		{"apierr 404", apierr.New(apierr.CodeJobNotFound, secretText), http.StatusNotFound, "", "job-not-found", false},
		{"apierr 409", apierr.New(apierr.CodeQueueExists, secretText), http.StatusConflict, "", "queue-exists", false},
		{"apierr 400", apierr.New(apierr.CodeInvalidCursor, secretText), http.StatusBadRequest, "", "invalid-cursor", false},
		{"too many streams", &apierr.Error{Code: apierr.CodeTooManyStreams, Message: secretText, RetryAfter: 10}, http.StatusServiceUnavailable, "10", "too-many-streams", false},
		{"apierr internal", &apierr.Error{Code: apierr.CodeInternal, Message: "internal error", Err: errors.New(secretText)}, http.StatusInternalServerError, "", "An internal error occurred.", true},
		{"body too large", &http.MaxBytesError{Limit: 1 << 20}, http.StatusBadRequest, "", "The request is not valid.", false},
		{"fault", errors.New(secretText), http.StatusInternalServerError, "", "An internal error occurred.", true},
	} {
		_, u, logs := newUI(t, Options{Auth: &fakeAuth{}})
		w := httptest.NewRecorder()
		w.Header().Set(apierr.HeaderRequestID, "0193c5a4-7b6e-7c3d-9a0f-000000000001")
		u.fail(w, httptest.NewRequest(http.MethodGet, "/ui/about", nil), tc.err)
		body := w.Body.String()
		if w.Code != tc.code || w.Header().Get("Retry-After") != tc.retryAfter {
			t.Errorf("%s: %d Retry-After %q, want %d %q", tc.name, w.Code, w.Header().Get("Retry-After"), tc.code, tc.retryAfter)
		}
		if !strings.Contains(body, tc.show) || !strings.Contains(body, "0193c5a4-7b6e-7c3d-9a0f-000000000001") {
			t.Errorf("%s: the page has no %q or no error ID", tc.name, tc.show)
		}
		if strings.Contains(body, "secret") || strings.Contains(body, "password") {
			t.Errorf("%s: the page shows the error text", tc.name)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control %q", tc.name, w.Header().Get("Cache-Control"))
		}
		if got := strings.Contains(logs.String(), "route=/ui/about"); got != tc.logged {
			t.Errorf("%s: logged %v, want %v (%s)", tc.name, got, tc.logged, logs.String())
		}
		// Spec 7.2 "Errors": the log line has the request ID that the
		// page shows as its error ID.
		if tc.logged && !strings.Contains(logs.String(), "requestId=0193c5a4-7b6e-7c3d-9a0f-000000000001") {
			t.Errorf("%s: the log line has no request ID: %s", tc.name, logs.String())
		}
	}
}

// refusingAuth is an Auth with the token handler of the uiauth service.
type refusingAuth struct {
	*fakeAuth
	ended bool // mode github: the session ends
	calls int
}

func (a *refusingAuth) TokenRefused(w http.ResponseWriter, r *http.Request) *http.Request {
	a.calls++
	if a.ended {
		http.Redirect(w, r, signInPath, http.StatusSeeOther)
		return nil
	}
	return r.WithContext(context.WithValue(r.Context(), retryKey{}, true))
}

type retryKey struct{}

// Spec 8.5: GitHub refuses the stored token at an RBAC call. A github
// session ends (the uiauth service answers 303 to the sign-in page); a
// linked token goes and "the request continues with the role grants": the
// route runs once more; a second refusal gives the 401 page.
func TestTokenRefused(t *testing.T) {
	for _, tc := range []struct {
		name          string
		ended         bool
		refuseAgain   bool
		code, handled int
	}{
		{"github session ends", true, false, http.StatusSeeOther, 0},
		{"link removed, the route runs again", false, false, http.StatusNoContent, 1},
		{"refused again", false, true, http.StatusUnauthorized, 1},
	} {
		a := &refusingAuth{fakeAuth: &fakeAuth{p: uiPrincipal(auth.RoleViewer)}, ended: tc.ended}
		_, u, _ := newUI(t, Options{Auth: a})
		handled := 0
		rt := &route{method: http.MethodGet, grant: GrantSession, serve: func(u *UI, w http.ResponseWriter, r *http.Request, _ Params) {
			if r.Context().Value(retryKey{}) == nil || tc.refuseAgain {
				if r.Context().Value(retryKey{}) != nil {
					handled++
				}
				u.fail(w, r, auth.ErrUnauthenticated)
				return
			}
			handled++
			w.WriteHeader(http.StatusNoContent)
		}}
		r := httptest.NewRequest(http.MethodGet, "/ui/account", nil)
		w := httptest.NewRecorder()
		u.dispatch(w, r.WithContext(withRoute(r.Context(), &routeCtx{rt: rt})), rt, nil)
		if w.Code != tc.code || handled != tc.handled || a.calls != 1 {
			t.Errorf("%s: %d, the retry ran %d times, TokenRefused %d times; want %d, %d, 1", tc.name, w.Code, handled, a.calls, tc.code, tc.handled)
		}
	}
}

// Spec 8.5 mode gateway ("401 page with a reload link") and Spec 8.7: the
// error page writer for the uiauth service shows the layout with the
// status, a fixed text and the error ID; the 401 page has the reload link
// in mode gateway and the sign-in link in the modes oidc and github.
func TestErrorPage(t *testing.T) {
	for _, tc := range []struct {
		modes  []string
		method string
		target string
		status int
		want   []string
		absent []string
	}{
		{[]string{"gateway"}, http.MethodGet, "/ui/orgs/acme?x=1", http.StatusUnauthorized,
			[]string{`data-testid="reload"`, `href="/ui/orgs/acme"`, "401 Unauthorized", "req-1"}, []string{`data-testid="sign-in-link"`}},
		{[]string{"gateway"}, http.MethodPost, "/ui/sign-out", http.StatusUnauthorized, []string{`href="/ui/"`}, nil},
		{[]string{"oidc", "github"}, http.MethodGet, "/ui/about", http.StatusUnauthorized,
			[]string{`data-testid="sign-in-link"`, `href="/ui/sign-in"`}, []string{`data-testid="reload"`}},
		{[]string{"oidc"}, http.MethodPost, "/ui/x", http.StatusForbidden, []string{"403 Forbidden", "You do not have access", "req-1"}, nil},
		{[]string{"oidc"}, http.MethodGet, "/ui/x", http.StatusServiceUnavailable, []string{"503 Service Unavailable"}, nil},
	} {
		cfg := config.Defaults()
		cfg.UI.SignInModes = tc.modes
		page, err := ErrorPage(cfg, "v9", slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		w.Header().Set(apierr.HeaderRequestID, "req-1")
		page(w, httptest.NewRequest(tc.method, tc.target, nil), tc.status)
		body := w.Body.String()
		if w.Code != tc.status || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%v %s: %d %q %q", tc.modes, tc.target, w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
		}
		for _, s := range append(tc.want, "Plumbline v9") {
			if !strings.Contains(body, s) {
				t.Errorf("%v %s %d: the page has no %q", tc.modes, tc.target, tc.status, s)
			}
		}
		for _, s := range tc.absent {
			if strings.Contains(body, s) {
				t.Errorf("%v %s %d: the page has %q", tc.modes, tc.target, tc.status, s)
			}
		}
	}
}
