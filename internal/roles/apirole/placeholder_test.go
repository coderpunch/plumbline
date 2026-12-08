package apirole

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/server"
	"github.com/coderpunch/plumbline/internal/ui/websec"
)

// TestPlaceholderUIHeaders: Spec 8.7 "Other headers and rules" ("The
// headers of this section and of the CSP are on each response under /ui
// and /oauth, also on ... the error pages") and "Order of the UI checks"
// step 2, M4 Q-40. Port 8080 answers with the placeholder before the pool
// is open (Spec 10.1.4). With the UI on, a request under /ui or /oauth then
// gets the 503 error page of the UI with the headers of Spec 8.7 and
// Retry-After; the probes and the REST paths keep their plain answers.
// With the UI off, /ui gets the plain answer too (step 1: no UI headers).
func TestPlaceholderUIHeaders(t *testing.T) {
	probes := server.NewProbesFunc(func(context.Context) (int, string) {
		return http.StatusServiceUnavailable, "not ready"
	})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	uiCfg := config.Defaults()
	uiCfg.UI.SignInModes = []string{"oidc"}
	uiCfg.UI.PublicURL = "https://plumbline.test"
	offCfg := config.Defaults()
	offCfg.UI.SignInModes = nil

	for _, c := range []struct {
		name    string
		cfg     *config.Config
		method  string
		path    string
		status  int
		uiPage  bool   // the UI error page with the Spec 8.7 headers
		body    string // the plain body, when uiPage is false
		noUIHdr bool
	}{
		{"ui start page", uiCfg, http.MethodGet, "/ui/", http.StatusServiceUnavailable, true, "", false},
		{"ui root", uiCfg, http.MethodGet, "/ui", http.StatusServiceUnavailable, true, "", false},
		{"ui static file", uiCfg, http.MethodGet, "/ui/static/app.css", http.StatusServiceUnavailable, true, "", false},
		{"oauth callback", uiCfg, http.MethodGet, "/oauth/callback", http.StatusServiceUnavailable, true, "", false},
		{"ui post", uiCfg, http.MethodPost, "/ui/sign-out", http.StatusServiceUnavailable, true, "", false},
		{"rest path", uiCfg, http.MethodGet, "/api/v1/orgs", http.StatusServiceUnavailable, false, "starting\n", true},
		{"probe livez", uiCfg, http.MethodGet, "/livez", http.StatusOK, false, "ok", true},
		{"probe readyz", uiCfg, http.MethodGet, "/readyz", http.StatusServiceUnavailable, false, "not ready", true},
		{"ui off", offCfg, http.MethodGet, "/ui/", http.StatusServiceUnavailable, false, "starting\n", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, err := placeholder(probes, c.cfg, "1.0.0-test", log)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
			if rec.Code != c.status {
				t.Fatalf("status %d, want %d", rec.Code, c.status)
			}
			hd := rec.Header()
			if c.uiPage {
				want := map[string]string{
					"Content-Security-Policy":    websec.CSP(c.cfg.UI.CSP, nil),
					"X-Content-Type-Options":     websec.NoSniff,
					"Referrer-Policy":            websec.ReferrerPolicy,
					"Cross-Origin-Opener-Policy": websec.OpenerPolicy,
					"Cache-Control":              websec.NoStore,
					"Strict-Transport-Security":  websec.HSTS,
					"Content-Type":               "text/html; charset=utf-8",
				}
				for k, v := range want {
					if hd.Get(k) != v {
						t.Errorf("%s = %q, want %q", k, hd.Get(k), v)
					}
				}
				if !strings.Contains(hd.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
					t.Errorf("CSP without frame-ancestors 'none': %q", hd.Get("Content-Security-Policy"))
				}
				if hd.Get("Retry-After") == "" {
					t.Error("no Retry-After")
				}
				if b := rec.Body.String(); !strings.Contains(b, `data-testid="error-title">503 Service Unavailable<`) {
					t.Errorf("body is not the 503 error page of the UI: %q", b)
				}
				return
			}
			if got := rec.Body.String(); got != c.body {
				t.Errorf("body %q, want %q", got, c.body)
			}
			if c.noUIHdr && hd.Get("Content-Security-Policy") != "" {
				t.Errorf("a non-UI answer has a CSP: %q", hd.Get("Content-Security-Policy"))
			}
		})
	}
}
