package roles_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/dbtest"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
	"github.com/coderpunch/plumbline/internal/roles"
	oidcfake "github.com/coderpunch/plumbline/internal/testfake/oidc"
)

// staticRE finds the hashed style sheet in a page.
var staticRE = regexp.MustCompile(`/ui/static/app\.[0-9a-f]{8}\.css`)

// uiYAML is the configuration of the mode gateway of the role tests (Spec
// 8.5): the issuer is the fake OIDC provider.
func uiYAML(issuer string) string {
	return fmt.Sprintf(`depot:
  kv:
    enabled: false
  http:
    enabled: false
rbac:
  oidcGroups:
    plumbline-admins: admin
ui:
  signInModes: [gateway]
  publicUrl: https://plumbline.test
  gateway:
    issuerUrl: %s
    audience: plumbline
    idTokenHeader: X-Oidc-Id-Token
    signOutPath: /oauth2/sign_out
`, issuer)
}

// uiFixture is a fixture with the UI keys and the HTTPS listener of the
// example of Spec 11.8.4 (cert and key as file:// URLs, TLS 1.2 to 1.3).
func uiFixture(t *testing.T, issuer string, httpDisabled bool) *fixture {
	t.Helper()
	f := newFixture(t, uiYAML(issuer))
	write := func(name, content string) string {
		p := f.dir + "/" + name
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	f.env["PLUMBLINE_SESSION_KEY_FILE"] = write("session-key", strings.Repeat("1a", 32)+"\n")
	f.env["PLUMBLINE_ENCRYPTION_KEY_FILE"] = write("encryption-key", strings.Repeat("2b", 32)+"\n")
	// newFixture wrote the self-signed certificate of 127.0.0.1 there.
	certFile, keyFile := f.dir+"/tls.crt", f.dir+"/tls.key"
	f.env["PLUMBLINE_SERVER_HTTPS_CONFIG"] = fmt.Sprintf(`{"baseConfig":{"cert":"file://%s","key":"file://%s","minVersion":"TLSv1.2","maxVersion":"TLSv1.3"}}`,
		certFile, keyFile)
	if httpDisabled {
		f.env["PLUMBLINE_HTTP_SERVER_DISABLED"] = "true"
	}
	return f
}

// The headers of Spec 7.2 on every response (M4 critic C-21) and the CSP
// of Spec 8.7 on every UI response.
func checkUIHeaders(t *testing.T, what string, resp *http.Response) {
	t.Helper()
	if resp.Header.Get("Plumbline-Version") != "1.0.0-test" {
		t.Errorf("%s: Plumbline-Version %q", what, resp.Header.Get("Plumbline-Version"))
	}
	if len(resp.Header.Get("Plumbline-Request-Id")) != 36 {
		t.Errorf("%s: Plumbline-Request-Id %q", what, resp.Header.Get("Plumbline-Request-Id"))
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Security-Policy"), "default-src 'none'; script-src 'self'") {
		t.Errorf("%s: Content-Security-Policy %q", what, resp.Header.Get("Content-Security-Policy"))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("%s: X-Content-Type-Options %q", what, resp.Header.Get("X-Content-Type-Options"))
	}
}

// TestRoleUI is the role level of the UI (M4 plan G9 item 5; UT-22 at the
// role level and the FR-OPS-017 part of IT-23, Spec 13.2; Spec 11.8.1 to 11.8.4, FR-OPS-017; Spec 7.2 headers, M4
// critic C-21; Spec 8.7 "Order of the UI checks"; Spec 10.4.2):
//   - the UI answers on port 8080 and on the HTTPS listener of the 11.8.4
//     example, with Plumbline-Version, Plumbline-Request-Id and the CSP on
//     a page, a static file, an /oauth path, the 401 and 403 pages, the 404
//     page and the live log stream;
//   - with server.httpDisabled only the HTTPS listener serves;
//   - without a sign-in mode /ui gets the plain 404 of the REST handler;
//   - the UI requests count in plumbline_http_requests_total with the route
//     template, and plumbline_ui_sessions counts the session.
func TestRoleUI(t *testing.T) {
	db := logstoretest.New(t)
	idp := oidcfake.Start(t, oidcfake.Config{})
	token := func(t *testing.T) string {
		tok, err := idp.Mint(oidcfake.Claims{"sub": "role-ui", "groups": []any{"plumbline-admins"}},
			oidcfake.MintOptions{Aud: "plumbline"})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	job := db.ActiveJob(t, "coderpunch/app")

	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("httpDisabled %v", disabled), func(t *testing.T) {
			f := uiFixture(t, idp.Issuer(), disabled)
			want := []string{"https", "metrics"}
			if !disabled {
				want = append(want, "api")
			}
			r := start(t, config.RoleAPI, roles.Deps{Config: f.load(t, config.RoleAPI), OpenPool: openAs(db.URL, dbtest.RoleAPI, t)}, want...)
			waitBody(t, r.url("https", "/readyz"), 200, "ready")
			if disabled {
				r.mu.Lock()
				_, bound := r.addrs["api"]
				r.mu.Unlock()
				if bound {
					t.Error("server.httpDisabled: port 8080 is bound")
				}
			}
			listeners := []string{"https"}
			if !disabled {
				listeners = append(listeners, "api")
			}
			tok := token(t)
			// The hashed name of the style sheet (Spec 8.6 "Technology").
			req, _ := http.NewRequest(http.MethodGet, r.url("https", "/ui/"), nil)
			req.Header.Set("X-Oidc-Id-Token", tok)
			resp, err := insecure.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			page, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			css := staticRE.FindString(string(page))
			if css == "" {
				t.Fatalf("no style sheet in the page: %d %.300s", resp.StatusCode, page)
			}
			for _, l := range listeners {
				for _, c := range []struct {
					name, method, path string
					gateway            bool
					want               int
				}{
					{"page", http.MethodGet, "/ui/", true, http.StatusOK},
					{"static file", http.MethodGet, css, false, http.StatusOK},
					{"unknown static file", http.MethodGet, "/ui/static/app.css", false, http.StatusNotFound},
					{"oauth path", http.MethodGet, "/oauth/oidc/start", true, http.StatusNotFound},
					{"401 page", http.MethodGet, "/ui/", false, http.StatusUnauthorized},
					{"403 page", http.MethodPost, "/ui/sign-out", true, http.StatusForbidden},
					{"404 page", http.MethodGet, "/ui/nope", true, http.StatusNotFound},
					{"/ui redirect (followed)", http.MethodGet, "/ui", true, http.StatusOK},
				} {
					req, _ := http.NewRequest(c.method, r.url(l, c.path), nil)
					req.Header.Set("Accept", "text/html")
					if c.gateway {
						req.Header.Set("X-Oidc-Id-Token", tok)
					}
					resp, err := insecure.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					_ = resp.Body.Close()
					if resp.StatusCode != c.want {
						t.Errorf("%s %s on %s: %d, want %d", c.method, c.path, l, resp.StatusCode, c.want)
					}
					checkUIHeaders(t, l+" "+c.name, resp)
				}
				// The live log stream of the UI (Spec 8.6): headers, then
				// the keep-alive comments of the running job.
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet,
					r.url(l, "/ui/repos/coderpunch/app/-/jobs/"+job.ID.String()+"/log/stream"), nil)
				req.Header.Set("X-Oidc-Id-Token", tok)
				resp, err := insecure.Do(req)
				if err != nil {
					cancel()
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
					b, _ := io.ReadAll(io.LimitReader(resp.Body, 400))
					t.Errorf("stream on %s: %d %q %s", l, resp.StatusCode, resp.Header.Get("Content-Type"), b)
				}
				checkUIHeaders(t, l+" stream", resp)
				_ = resp.Body.Close()
				cancel()
			}
			m := waitBody(t, r.url("metrics", "/metrics"), 200, `route="/ui/"`)
			for _, w := range []string{
				`plumbline_http_requests_total{code="200",listener="https",method="GET",role="api",route="/ui/"}`,
				`plumbline_http_requests_total{code="404",listener="https",method="GET",role="api",route="other"}`,
			} {
				if !strings.Contains(m, w) {
					t.Errorf("metrics have no %s\n%s", w, seriesOf(m, "plumbline_http_requests_total"))
				}
			}
			waitBody(t, r.url("metrics", "/metrics"), 200, "plumbline_ui_sessions 1")
		})
	}

	t.Run("UI off", func(t *testing.T) {
		f := newFixture(t, "depot:\n  kv:\n    enabled: false\n  http:\n    enabled: false\n")
		r := start(t, config.RoleAPI, roles.Deps{Config: f.load(t, config.RoleAPI), OpenPool: openAs(db.URL, dbtest.RoleAPI, t)},
			"api", "metrics")
		waitBody(t, r.url("api", "/readyz"), 200, "ready")
		for _, p := range []string{"/ui", "/ui/", "/ui/sign-in", "/oauth/oidc/start"} {
			resp, err := insecure.Get(r.url("api", p))
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Content-Security-Policy") != "" {
				t.Errorf("UI off: GET %s: %d, CSP %q; want the plain 404 of the REST handler", p, resp.StatusCode,
					resp.Header.Get("Content-Security-Policy"))
			}
		}
	})
}
