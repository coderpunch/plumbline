// Package websec sets the security headers of the Web UI (Spec 8.7 "Content
// Security Policy" and "Other headers and rules"): the CSP with the values
// of ui.csp, X-Content-Type-Options, Referrer-Policy,
// Cross-Origin-Opener-Policy, the default Cache-Control and HSTS. The ui
// package puts Headers first in the chain of /ui and /oauth (Spec 8.7
// "Order of the UI checks" step 2), so every response has them: pages,
// static files, redirects and error pages.
package websec

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/coderpunch/plumbline/internal/config"
)

// The header values of Spec 8.7 "Other headers and rules".
const (
	NoSniff = "nosniff"
	// ReferrerPolicy is the Referrer-Policy value.
	ReferrerPolicy = "same-origin"
	// OpenerPolicy is the Cross-Origin-Opener-Policy value.
	OpenerPolicy = "same-origin"
	// NoStore is the Cache-Control of the pages with user data. Headers
	// sets it on every response; a static file sets its own value (Spec
	// 8.7: "A static file keeps its own Cache-Control").
	NoStore = "no-store"
	// HSTS is the Strict-Transport-Security value (initial max-age).
	HSTS = "max-age=31536000"
)

// originRE is an origin that the server may add to form-action (Spec 8.7):
// a scheme, a host of the CSP host-source grammar and an optional port.
// Anything else (for example a value of a discovery document with a space
// or a ";") would change the policy, so CSP leaves it out.
var originRE = regexp.MustCompile(`^https?://(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9.-]+)(:[0-9]{1,5})?$`)

// CSP returns the Content-Security-Policy of Spec 8.7 for the values of
// ui.csp. extraFormAction are the origins that the server adds after the
// value of ui.csp.formAction (the end_session_endpoint of the identity
// provider and an absolute ui.gateway.signOutPath, Spec 8.7): each origin
// is added once, an origin that the configured value already has is not
// added again, and a value that is not an origin is left out.
func CSP(c config.UICSP, extraFormAction []string) string {
	formAction := strings.Fields(c.FormAction)
	for _, o := range extraFormAction {
		if originRE.MatchString(o) && !slices.Contains(formAction, o) {
			formAction = append(formAction, o)
		}
	}
	return "default-src 'none'; script-src 'self'; style-src 'self'; " +
		"img-src " + strings.Join(strings.Fields(c.ImgSrc), " ") + "; " +
		"connect-src " + strings.Join(strings.Fields(c.ConnectSrc), " ") + "; " +
		"font-src 'self'; " +
		"form-action " + strings.Join(formAction, " ") + "; " +
		"frame-ancestors 'none'; base-uri 'none'; object-src 'none'"
}

// Options are the inputs of Headers.
type Options struct {
	// CSP is ui.csp.
	CSP config.UICSP
	// PublicURL is ui.publicUrl: HSTS only when it starts with https://
	// (Spec 8.7).
	PublicURL string
	// FormActionOrigins returns the origins that the CSP form-action adds
	// for the request (ui.Auth.FormActionOrigins); nil adds none.
	FormActionOrigins func(ctx context.Context) []string
}

// Headers sets the headers of Spec 8.7 on every response of next before
// next runs. Cache-Control is no-store unless next sets another value.
func Headers(o Options, next http.Handler) http.Handler {
	hsts := strings.HasPrefix(o.PublicURL, "https://")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var extra []string
		if o.FormActionOrigins != nil {
			extra = o.FormActionOrigins(r.Context())
		}
		h := w.Header()
		h.Set("Content-Security-Policy", CSP(o.CSP, extra))
		h.Set("X-Content-Type-Options", NoSniff)
		h.Set("Referrer-Policy", ReferrerPolicy)
		h.Set("Cross-Origin-Opener-Policy", OpenerPolicy)
		h.Set("Cache-Control", NoStore)
		if hsts {
			h.Set("Strict-Transport-Security", HSTS)
		}
		next.ServeHTTP(w, r)
	})
}
