package uiauth

import (
	"encoding/base64"
	"net/http"
	"time"
)

// AuthCookieAge is the lifetime of __Host-plb_auth (Spec 8.7 "Cookies":
// Max-Age=600). The server also refuses the cookie after the Exp of its
// state (OpenAuth).
const AuthCookieAge = 600 * time.Second

// sessionValueLen is the length of a session cookie value: 32 bytes in
// base64url without padding (Spec 8.7).
const sessionValueLen = 43

// SessionCookie returns the session cookie value of r. A value that is not
// 43 base64url characters of 32 bytes is no session: the caller never
// sends it to the database (M4 plan SI-2).
func SessionCookie(r *http.Request) (string, bool) {
	c, err := r.Cookie(CookieSession)
	if err != nil || len(c.Value) != sessionValueLen {
		return "", false
	}
	if b, err := base64.RawURLEncoding.Strict().DecodeString(c.Value); err != nil || len(b) != 32 {
		return "", false
	}
	return c.Value, true
}

// AuthCookie returns the value of __Host-plb_auth of r.
func AuthCookie(r *http.Request) (string, bool) {
	c, err := r.Cookie(CookieAuth)
	if err != nil || c.Value == "" {
		return "", false
	}
	return c.Value, true
}

// hostCookie is a cookie with the attributes of Spec 8.7: the prefix
// __Host- needs Secure, no Domain and Path=/; HttpOnly and SameSite=Lax.
// Secure stays also with PLUMBLINE_DEV_MODE (Spec 8.7).
func hostCookie(name, value string) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
}

// SetSessionCookie sets the session cookie with Expires and Max-Age from
// expiresAt of the row (Spec 8.7 "Cookies": "Until expires_at of the
// session"; M4 critic C-16): at the creation, after a new session ID, and
// at the cap of a github session by its token expiry.
func SetSessionCookie(w http.ResponseWriter, value string, expiresAt, now time.Time) {
	c := hostCookie(CookieSession, value)
	c.Expires = expiresAt.UTC()
	c.MaxAge = int(expiresAt.Sub(now) / time.Second)
	if c.MaxAge <= 0 {
		c.MaxAge = -1 // an expired row: delete the cookie
	}
	http.SetCookie(w, c)
}

// ClearSessionCookie deletes the session cookie (Max-Age=0).
func ClearSessionCookie(w http.ResponseWriter) {
	c := hostCookie(CookieSession, "")
	c.MaxAge = -1
	http.SetCookie(w, c)
}

// SetAuthCookie sets __Host-plb_auth to the sealed value of SealAuth with
// Max-Age=600 (Spec 8.7).
func SetAuthCookie(w http.ResponseWriter, value string) {
	c := hostCookie(CookieAuth, value)
	c.MaxAge = int(AuthCookieAge / time.Second)
	http.SetCookie(w, c)
}

// ClearAuthCookie deletes __Host-plb_auth: each callback does it (Spec
// 8.7: "deleted at the callback").
func ClearAuthCookie(w http.ResponseWriter) {
	c := hostCookie(CookieAuth, "")
	c.MaxAge = -1
	http.SetCookie(w, c)
}
