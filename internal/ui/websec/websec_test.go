package websec

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// Spec 8.7 "Content Security Policy" (ST-06): the exact header for the
// defaults of ui.csp (EE-192), for custom values, and with the origins
// that the server adds after ui.csp.formAction.
func TestCSP(t *testing.T) {
	def := config.Defaults().UI.CSP
	for _, tc := range []struct {
		name  string
		c     config.UICSP
		extra []string
		want  string
	}{
		{"defaults", def, nil,
			"default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data: https:; connect-src 'self'; " +
				"font-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"},
		{"custom values", config.UICSP{FormAction: "'self' https://sso.example.com", ConnectSrc: "'self'  https://api.example.com", ImgSrc: "'self'"}, nil,
			"default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self' https://api.example.com; " +
				"font-src 'self'; form-action 'self' https://sso.example.com; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"},
		{"origins added once, configured origin not again", config.UICSP{FormAction: "'self' https://sso.example.com", ConnectSrc: "'self'", ImgSrc: "'self'"},
			[]string{"https://keycloak.example.com", "https://sso.example.com", "https://keycloak.example.com", "http://localhost:8080", "https://[::1]:8443"},
			"default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; font-src 'self'; " +
				"form-action 'self' https://sso.example.com https://keycloak.example.com http://localhost:8080 https://[::1]:8443; " +
				"frame-ancestors 'none'; base-uri 'none'; object-src 'none'"},
		{"a value that is not an origin is left out", def,
			[]string{"https://a.example.com; script-src *", "https://b.example.com/path", "javascript:x", "", "*", "https://ok.example.com"},
			"default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data: https:; connect-src 'self'; " +
				"font-src 'self'; form-action 'self' https://ok.example.com; frame-ancestors 'none'; base-uri 'none'; object-src 'none'"},
	} {
		if got := CSP(tc.c, tc.extra); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

// Spec 8.7 "Other headers and rules": the headers are on each response
// under /ui and /oauth, also on redirects and error pages; Cache-Control is
// no-store unless the handler sets its own (a static file); HSTS only for
// an https:// ui.publicUrl.
func TestHeaders(t *testing.T) {
	handlers := map[string]http.HandlerFunc{
		"200": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) },
		"302": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ui/", http.StatusFound) },
		"303": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ui/", http.StatusSeeOther) },
		"401": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) },
		"403": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
		"404": func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"500": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"static": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		},
	}
	for _, public := range []string{"https://plumbline.example.com", "http://localhost:8080"} {
		o := Options{
			CSP:       config.Defaults().UI.CSP,
			PublicURL: public,
			FormActionOrigins: func(context.Context) []string {
				return []string{"https://idp.example.com"}
			},
		}
		for name, h := range handlers {
			w := httptest.NewRecorder()
			Headers(o, h).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ui/x", nil))
			hd := w.Header()
			want := map[string]string{
				"Content-Security-Policy":    CSP(o.CSP, []string{"https://idp.example.com"}),
				"X-Content-Type-Options":     "nosniff",
				"Referrer-Policy":            "same-origin",
				"Cross-Origin-Opener-Policy": "same-origin",
				"Cache-Control":              "no-store",
				"Strict-Transport-Security":  "max-age=31536000",
			}
			if name == "static" {
				want["Cache-Control"] = "public, max-age=31536000, immutable"
			}
			if public == "http://localhost:8080" {
				want["Strict-Transport-Security"] = ""
			}
			for k, v := range want {
				if got := hd.Get(k); got != v {
					t.Errorf("%s %s: %s = %q, want %q", public, name, k, got, v)
				}
			}
		}
	}
}
