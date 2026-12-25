package uiauth

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

// Spec 8.7 "Cookies": the session cookie is 32 random bytes in base64url
// (43 characters), a new value each time.
func TestNewSessionValue(t *testing.T) {
	a, err := NewSessionValue()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewSessionValue()
	raw, err := base64.RawURLEncoding.DecodeString(a)
	if err != nil || len(a) != 43 || len(raw) != 32 || a == b {
		t.Fatalf("values %q %q (%v)", a, b, err)
	}
}

// Spec 8.5 session table and Spec 8.7: csrf_hash is the SHA-256 of the
// token; the check compares the SHA-256 of the sent token with it.
func TestCSRFHashAndCheck(t *testing.T) {
	want := sha256.Sum256([]byte("tok"))
	stored := CSRFHash("tok")
	if string(stored) != string(want[:]) {
		t.Fatal("CSRFHash is not SHA-256")
	}
	for _, tc := range []struct {
		sent   string
		stored []byte
		ok     bool
	}{
		{"tok", stored, true},
		{"tok2", stored, false},
		{"", CSRFHash(""), false},
		{"tok", nil, false},
		{"tok", stored[:16], false},
	} {
		if got := CheckCSRF(tc.sent, tc.stored); got != tc.ok {
			t.Errorf("CheckCSRF(%q, %x) = %v", tc.sent, tc.stored, got)
		}
	}
}

// Spec 8.5: the token of a session is a secret; no formatted form of
// PlatformTokenData shows it.
func TestPlatformTokenDataFormat(t *testing.T) {
	d := PlatformTokenData{Token: "ghu_secret-token", UserID: 7, Login: "alice"}
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, v := range []any{d, &d} {
			if out := fmt.Sprintf(f, v); strings.Contains(out, "ghu_secret-token") {
				t.Fatalf("%s shows the token: %q", f, out)
			}
		}
	}
}
