//go:build cluster

package cluster

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Environment of the M4 tests (README.md, "M4 tests").
const (
	envOIDCIssuer      = "H3X_OIDC_ISSUER"                          // ET-10, ST-03: issuer of the Keycloak realm (default below)
	envET10Member      = "H3X_ET10_MEMBER_USER"                     // ET-10: a Keycloak user in the group k8s-admins
	envET10MemberPass  = "H3X_ET10_MEMBER_PASSWORD"                 // never logged
	envET10Outsider    = "H3X_ET10_NONMEMBER_USER"                  // ET-10: a Keycloak user not in k8s-admins
	envET10OutsiderPwd = "H3X_ET10_NONMEMBER_PASSWORD"              // never logged
	envET10Lifetime    = "H3X_ET10_ID_TOKEN_LIFETIME"               // ET-10: the ID token lifespan of the realm (default 5m)
	defaultIssuer      = "https://auth.app.h3x.cat/realms/h3xinfra" // Spec 12.5.2 SecurityPolicy plumbline-ui
	sessionCookie      = "__Host-plb_session"
	gatewayIDHeader    = "X-Oidc-Id-Token"
)

// doHTTPHeader is doHTTP that also returns the header of the answer
// (ST-03: the Location of a redirect is part of the check).
func doHTTPHeader(method, u string, header http.Header, body []byte) (int, http.Header, []byte, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, u, r)
	if err != nil {
		return 0, nil, nil, err
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s %s: %w", method, redact(u), err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, resp.Header, b, err
}

// rawRequest sends method and path exactly as given (no cleaning, no
// escaping) over TLS to the host of base, and returns the answer. ST-03
// sends path tricks this way.
func rawRequest(base, method, path string) (int, http.Header, []byte, error) {
	u, err := url.Parse(base)
	if err != nil {
		return 0, nil, nil, err
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "443")
	}
	d := &net.Dialer{Timeout: 15 * time.Second}
	conn, err := tls.DialWithDialer(d, "tcp", host, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
	if err != nil {
		return 0, nil, nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if _, err := fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: plumbline-h3x-test\r\nAccept: text/html\r\nConnection: close\r\n\r\n",
		method, path, u.Host); err != nil {
		return 0, nil, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, resp.Header, b, nil
}

var queryPart = regexp.MustCompile(`(https?://[^\s"'?]+)\?[^\s"']*`)

// redact removes the query of URLs in a text that a test logs: a query can
// hold a code, a state or a session code of Keycloak.
func redact(s string) string { return queryPart.ReplaceAllString(s, "$1?<query>") }

// browser is a cookie jar client that follows redirects hop by hop, as a
// browser does, and keeps each hop for the checks.
type browser struct {
	c *http.Client
}

func newBrowser(t *testing.T) browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return browser{c: &http.Client{
		Timeout:       30 * time.Second,
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// hop is one answer of a redirect chain.
type hop struct {
	method, url string
	status      int
	header      http.Header
	cookies     []*http.Cookie
}

// do sends req and follows up to 15 redirects (a 307 or 308 repeats the
// method and body; the others become a GET). It returns each hop and the
// body of the last one.
func (b browser) do(t *testing.T, method, rawURL string, form url.Values, hdr http.Header) ([]hop, []byte) {
	t.Helper()
	var hops []hop
	for range 15 {
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequest(method, rawURL, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/html")
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for k, v := range hdr {
			req.Header[k] = v
		}
		resp, err := b.c.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, redact(rawURL), err)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		hops = append(hops, hop{method, rawURL, resp.StatusCode, resp.Header, resp.Cookies()})
		loc := resp.Header.Get("Location")
		if resp.StatusCode < 300 || resp.StatusCode > 399 || loc == "" {
			return hops, data
		}
		next, err := req.URL.Parse(loc)
		if err != nil {
			t.Fatalf("Location after %s: %v", redact(rawURL), err)
		}
		rawURL = next.String()
		if resp.StatusCode != http.StatusTemporaryRedirect && resp.StatusCode != http.StatusPermanentRedirect {
			method, form, hdr = http.MethodGet, nil, nil
		}
	}
	t.Fatalf("more than 15 redirects from %s", redact(hops[0].url))
	return nil, nil
}

// chain returns the hops as "status method url" lines without queries, for
// a failure message.
func chain(hops []hop) string {
	var s []string
	for _, h := range hops {
		s = append(s, fmt.Sprintf("%d %s %s", h.status, h.method, redact(h.url)))
	}
	return strings.Join(s, "; ")
}
