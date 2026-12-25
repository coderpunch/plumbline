//go:build cluster

package cluster

import (
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestET10GatewaySignIn is ET-10 "UI sign-in through the Gateway" (Spec
// 13.2; FR-UI-003, FR-UI-005, FR-UI-006; M4 Q-89, Q-96): a cookie-jar
// client follows Envoy Gateway and the Keycloak login form, as a member and
// as a non-member of k8s-admins. Only the member gets the UI: 200, the
// session cookie with the attributes of Spec 8.7, the Account role admin.
// The non-member gets the 403 of Envoy, not a Plumbline answer. With
// H3X_KUBE_CONTEXT the test records the alg of the ID token from the log
// line of Spec 8.5. The member keeps the session past one ID token
// lifetime and loads a page and posts a form again (refreshToken, Spec
// 12.5.2; ADR-038); then the sign-out goes over /oauth2/sign_out to the
// end_session_endpoint of Keycloak. The passwords are never logged.
func TestET10GatewaySignIn(t *testing.T) {
	env := need(t, envPublicURL, envET10Member, envET10MemberPass, envET10Outsider, envET10OutsiderPwd)
	base := strings.TrimRight(env[envPublicURL], "/")
	issuer := strings.TrimRight(getenvDefault(envOIDCIssuer, defaultIssuer), "/")
	lifetime, err := time.ParseDuration(getenvDefault(envET10Lifetime, "5m"))
	if err != nil || lifetime <= 0 {
		t.Fatalf("%s: a positive duration, for example 5m", envET10Lifetime)
	}
	start := time.Now()

	t.Run("non-member", func(t *testing.T) {
		b := newBrowser(t)
		hops, body := keycloakSignIn(t, b, base, issuer, env[envET10Outsider], env[envET10OutsiderPwd])
		last := hops[len(hops)-1]
		if last.status != http.StatusForbidden || !strings.HasPrefix(last.url, base+"/") {
			t.Errorf("non-member: %s; want 403 of the gateway at %s", chain(hops), base)
		}
		if looksLikePlumbline(body) || strings.Contains(string(body), `data-testid=`) {
			t.Errorf("the non-member got an answer of Plumbline: %.200s", body)
		}
		for _, h := range hops {
			for _, c := range h.cookies {
				if c.Name == sessionCookie {
					t.Errorf("the non-member got a Plumbline session cookie at %s", redact(h.url))
				}
			}
		}
	})

	t.Run("member", func(t *testing.T) {
		b := newBrowser(t)
		hops, body := keycloakSignIn(t, b, base, issuer, env[envET10Member], env[envET10MemberPass])
		last := hops[len(hops)-1]
		if last.status != http.StatusOK || !strings.HasPrefix(last.url, base+"/ui/") || !strings.Contains(string(body), `data-testid="session-user"`) {
			t.Fatalf("member: %s; want 200 of the UI", chain(hops))
		}
		checkSessionCookie(t, hops, base)
		accountPage(t, b, base)

		if ctx := strings.TrimSpace(os.Getenv(envContext)); ctx != "" {
			recordAlg(t, kube{context: ctx}, start)
		} else {
			t.Logf("ET-10 record: set %s to record the alg of the ID token (Spec 8.5 log line)", envContext)
		}

		hold := lifetime + 30*time.Second
		t.Logf("holding the session for %s (one ID token lifetime and 30 s)", hold)
		time.Sleep(hold)
		hops, _ = b.do(t, http.MethodGet, base+"/ui/account", nil, nil)
		for _, h := range hops {
			if strings.HasPrefix(h.url, issuer+"/") {
				t.Errorf("after one token lifetime the gateway sent the browser to Keycloak: %s", chain(hops))
			}
		}
		if hops[len(hops)-1].status != http.StatusOK {
			t.Fatalf("GET /ui/account after one token lifetime: %s", chain(hops))
		}

		// The sign-out, a form POST after the token lifetime: 303 to
		// /oauth2/sign_out, then the end_session_endpoint of Keycloak.
		_, body = b.do(t, http.MethodGet, base+"/ui/account", nil, nil)
		token := csrfMeta(t, body)
		hops, _ = b.do(t, http.MethodPost, base+"/ui/sign-out", url.Values{"_csrf": {token}}, http.Header{"Origin": {base}})
		if hops[0].status != http.StatusSeeOther || hops[0].header.Get("Location") != "/oauth2/sign_out" {
			t.Errorf("POST /ui/sign-out: %s; want 303 to /oauth2/sign_out", chain(hops))
		}
		reached := false
		for _, h := range hops {
			reached = reached || strings.HasPrefix(h.url, issuer+"/protocol/openid-connect/logout")
		}
		if !reached {
			t.Errorf("the sign-out did not reach the end_session_endpoint of Keycloak: %s", chain(hops))
		}
		hops, _ = b.do(t, http.MethodGet, base+"/ui/", nil, nil)
		if hops[0].status != http.StatusFound || !strings.HasPrefix(hops[0].header.Get("Location"), issuer+"/") {
			t.Errorf("GET /ui/ after the sign-out: %s; want 302 to Keycloak", chain(hops))
		}
	})
}

// keycloakSignIn opens /ui/ (302 of Envoy to Keycloak), fills the Keycloak
// login form and follows the redirects back. It returns the hops after the
// form POST and the last body.
func keycloakSignIn(t *testing.T, b browser, base, issuer, user, password string) ([]hop, []byte) {
	t.Helper()
	hops, body := b.do(t, http.MethodGet, base+"/ui/", nil, nil)
	first := hops[0]
	loc, _ := url.Parse(first.header.Get("Location"))
	if first.status != http.StatusFound || loc == nil || !strings.HasPrefix(loc.String(), issuer+"/protocol/openid-connect/auth") ||
		loc.Query().Get("client_id") != "plumbline" {
		t.Fatalf("GET /ui/ without a session: %s; want 302 to %s with client_id=plumbline", chain(hops), issuer)
	}
	last := hops[len(hops)-1]
	if last.status != http.StatusOK {
		t.Fatalf("Keycloak login page: %s", chain(hops))
	}
	action, fields, err := parseLoginForm(body)
	if err != nil {
		t.Fatalf("Keycloak login page: %v", err)
	}
	from, _ := url.Parse(last.url)
	to, err := from.Parse(action)
	if err != nil {
		t.Fatalf("login form action: %v", err)
	}
	fields.Set("username", user)
	fields.Set("password", password)
	return b.do(t, http.MethodPost, to.String(), fields, http.Header{"Origin": {from.Scheme + "://" + from.Host}})
}

// checkSessionCookie checks the attributes of __Host-plb_session (Spec 8.7
// "Cookies"): Secure, HttpOnly, SameSite=Lax, Path=/, no Domain.
func checkSessionCookie(t *testing.T, hops []hop, base string) {
	t.Helper()
	for _, h := range hops {
		if !strings.HasPrefix(h.url, base+"/") {
			continue
		}
		for _, c := range h.cookies {
			if c.Name != sessionCookie || c.MaxAge < 0 {
				continue
			}
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
				t.Errorf("%s: Secure %v, HttpOnly %v, SameSite %v, Path %q, Domain %q", c.Name, c.Secure, c.HttpOnly, c.SameSite, c.Path, c.Domain)
			}
			return
		}
	}
	t.Errorf("the sign-in set no %s cookie: %s", sessionCookie, chain(hops))
}

var (
	roleRE = regexp.MustCompile(`data-testid="account-role">([^<]*)<`)
	modeRE = regexp.MustCompile(`data-testid="account-mode">([^<]*)<`)
	metaRE = regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)">`)
)

// accountPage checks the Account page of the member: the mode gateway and
// the role admin (rbac.oidcGroups k8s-admins: admin, Spec 12.10).
func accountPage(t *testing.T, b browser, base string) []byte {
	t.Helper()
	hops, body := b.do(t, http.MethodGet, base+"/ui/account", nil, nil)
	if hops[len(hops)-1].status != http.StatusOK {
		t.Fatalf("GET /ui/account: %s", chain(hops))
	}
	role, mode := roleRE.FindSubmatch(body), modeRE.FindSubmatch(body)
	if role == nil || string(role[1]) != "admin" || mode == nil || string(mode[1]) != "gateway" {
		t.Errorf("Account page: role %q, mode %q; want admin, gateway", role, mode)
	}
	return body
}

// csrfMeta returns the CSRF token of a page; the caller never logs it.
func csrfMeta(t *testing.T, body []byte) string {
	t.Helper()
	m := metaRE.FindSubmatch(body)
	if m == nil {
		t.Fatal("the page has no csrf-token meta")
	}
	return string(m[1])
}

// recordAlg reads the log line "a gateway session was created" of the api
// Pods since start and logs alg and kid for the M4 record (M4 Q-89).
func recordAlg(t *testing.T, k kube, start time.Time) {
	t.Helper()
	since := time.Since(start).Round(time.Second) + time.Minute
	out, err := k.run(nil, "-n", appsNS, "logs", "-l", "app.kubernetes.io/name=plumbline-api", "--all-containers",
		"--since", since.String(), "--tail", "-1", "--max-log-requests", "10")
	if err != nil {
		t.Fatalf("api logs: %v", err)
	}
	var found []algRecord
	for _, r := range parseGatewaySessionLogs(out) {
		if ts, err := time.Parse(time.RFC3339Nano, r.Time); err == nil && ts.Before(start.Add(-5*time.Second)) {
			continue
		}
		found = append(found, r)
	}
	if len(found) == 0 {
		t.Fatalf("no log line %q of the api since %s", gatewaySessionMsg, start.Format(time.RFC3339))
	}
	for _, r := range found {
		if r.Alg == "" {
			t.Errorf("a gateway session line without alg at %s", r.Time)
		}
		t.Logf("ET-10 record: alg %s, kid %s, at %s", r.Alg, r.Kid, r.Time)
	}
}
