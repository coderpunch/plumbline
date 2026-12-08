package uiauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// setCookies returns the Set-Cookie lines that f writes.
func setCookies(f func(w http.ResponseWriter)) []string {
	rec := httptest.NewRecorder()
	f(rec)
	return rec.Result().Header.Values("Set-Cookie")
}

// Spec 8.7 "Cookies": both cookies have Secure; HttpOnly; SameSite=Lax;
// Path=/ and no Domain (prefix __Host-). The session cookie has Expires
// and Max-Age from expires_at (M4 critic C-16); the auth cookie Max-Age=600;
// both are deleted with Max-Age=0.
func TestCookieAttributes(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	exp := now.Add(12 * time.Hour)
	for _, tc := range []struct {
		name string
		f    func(w http.ResponseWriter)
		want []string
	}{
		{"session", func(w http.ResponseWriter) { SetSessionCookie(w, "v", exp, now) },
			[]string{"__Host-plb_session=v", "Max-Age=43200", "Expires=Tue, 08 Dec 2026 22:00:00 GMT"}},
		{"session expired", func(w http.ResponseWriter) { SetSessionCookie(w, "v", now, now) },
			[]string{"__Host-plb_session=v", "Max-Age=0"}},
		{"clear session", ClearSessionCookie, []string{"__Host-plb_session=", "Max-Age=0"}},
		{"auth", func(w http.ResponseWriter) { SetAuthCookie(w, "sealed") }, []string{"__Host-plb_auth=sealed", "Max-Age=600"}},
		{"clear auth", ClearAuthCookie, []string{"__Host-plb_auth=", "Max-Age=0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := setCookies(tc.f)
			if len(lines) != 1 {
				t.Fatalf("Set-Cookie = %q", lines)
			}
			l := lines[0]
			for _, w := range append(tc.want, "Path=/", "HttpOnly", "Secure", "SameSite=Lax") {
				if !strings.Contains(l, w) {
					t.Errorf("%q lacks %q", l, w)
				}
			}
			if strings.Contains(strings.ToLower(l), "domain=") {
				t.Errorf("%q has a Domain", l)
			}
		})
	}
}

// M4 plan SI-2: the parser refuses a session value that is not 43
// base64url characters of 32 bytes, before any database call.
func TestSessionCookieParser(t *testing.T) {
	good, _ := NewSessionValue()
	for _, tc := range []struct {
		value string
		ok    bool
	}{
		{good, true},
		{good[:42], false},
		{good + "A", false},
		{strings.Repeat("+", 43), false},
		{strings.Repeat("A", 42) + "B", false}, // 43 characters whose last one has bits outside 32 bytes
		{"", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "/ui/", nil)
		r.Header.Set("Cookie", CookieSession+"="+tc.value)
		got, ok := SessionCookie(r)
		if ok != tc.ok || (ok && got != tc.value) {
			t.Errorf("SessionCookie(%q) = %q, %v", tc.value, got, ok)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/ui/", nil)
	if _, ok := SessionCookie(r); ok {
		t.Error("no cookie gives a session")
	}
	r.Header.Set("Cookie", CookieAuth+"=x")
	if v, ok := AuthCookie(r); !ok || v != "x" {
		t.Errorf("AuthCookie = %q %v", v, ok)
	}
}
