package uiauth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// hexKey is a key line of 32 bytes b.
func hexKey(b byte) string { return strings.Repeat(fmt.Sprintf("%02x", b), 32) }

func newTestKeys(t *testing.T, session string, enc ...string) *Keys {
	t.Helper()
	k, err := NewKeys(config.Secrets{SessionKey: config.NewSecret(session),
		EncryptionKey: config.NewSecret(strings.Join(enc, "\n"))})
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// Spec 8.5 "Sessions": each key line is 64 hexadecimal characters decoded
// to 32 bytes; the session file has one line and the encryption file one
// or two (ADR-034). The error never holds the key.
func TestNewKeys(t *testing.T) {
	good := hexKey(1)
	for _, tc := range []struct {
		name     string
		session  string
		enc      string
		wantFail bool
	}{
		{"one line each", good, good, false},
		{"two encryption lines", good, good + "\n" + hexKey(2), false},
		{"trailing newline", good + "\n", good + "\n", false},
		{"CRLF", good + "\r\n", good + "\r\n" + hexKey(2) + "\r\n", false},
		{"no session key", "", good, true},
		{"no encryption key", good, "", true},
		{"three encryption lines", good, good + "\n" + good + "\n" + good, true},
		{"two session lines", good + "\n" + good, good, true},
		{"short session key", good[:62], good, true},
		{"not hex", strings.Repeat("zz", 32), good, true},
		{"ASCII 32 bytes", strings.Repeat("a", 32), good, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k, err := NewKeys(config.Secrets{SessionKey: config.NewSecret(tc.session), EncryptionKey: config.NewSecret(tc.enc)})
			if (err != nil) != tc.wantFail {
				t.Fatalf("err = %v, want fail %v", err, tc.wantFail)
			}
			for _, s := range []string{tc.session, tc.enc} {
				if err != nil && len(s) >= 16 && strings.Contains(err.Error(), s[:16]) {
					t.Errorf("the error %q shows a key", err)
				}
			}
			if err == nil && (strings.Contains(fmt.Sprint(k), good[:16]) || strings.Contains(fmt.Sprintf("%#v", k), good[:16])) {
				t.Error("a formatted Keys shows a key")
			}
		})
	}
}

// Spec 8.5 session table: id_hash = HMAC-SHA-256(session key, cookie);
// Spec 8.7 "CSRF": token = base64url(HMAC-SHA-256(session key, "csrf:" +
// cookie)). The key is the decoded 32 bytes, not the hex text (M4 Q-19).
func TestIDHashAndCSRFDerivation(t *testing.T) {
	k := newTestKeys(t, hexKey(7), hexKey(8))
	raw, _ := hex.DecodeString(hexKey(7))
	mac := func(msg string) []byte {
		m := hmac.New(sha256.New, raw)
		m.Write([]byte(msg))
		return m.Sum(nil)
	}
	if got := k.IDHash("cookie-a"); !bytes.Equal(got, mac("cookie-a")) {
		t.Errorf("IDHash = %x, want the HMAC of the decoded key", got)
	}
	if got, want := k.CSRFToken("cookie-a"), base64.RawURLEncoding.EncodeToString(mac("csrf:cookie-a")); got != want {
		t.Errorf("CSRFToken = %q, want %q", got, want)
	}
	if k.CSRFToken("cookie-a") == k.CSRFToken("cookie-b") {
		t.Error("two cookies have one CSRF token")
	}
	// Spec 8.5: a new session key ends all sessions (no id_hash matches).
	k2 := newTestKeys(t, hexKey(9), hexKey(8))
	if bytes.Equal(k.IDHash("cookie-a"), k2.IDHash("cookie-a")) {
		t.Error("another session key gives the same id_hash")
	}
}

// Spec 8.5: line 1 encrypts, both lines decrypt (key rotation); a value
// that no line opens, of another purpose, tampered, or with another
// version byte gives ErrUndecryptable.
func TestSealOpen(t *testing.T) {
	old := newTestKeys(t, hexKey(1), hexKey(2))
	rotated := newTestKeys(t, hexKey(1), hexKey(3), hexKey(2))
	other := newTestKeys(t, hexKey(1), hexKey(4))
	v, err := old.Seal("p", []byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	if v[0] != 0x01 || len(v) != 1+12+len("secret")+16 {
		t.Fatalf("sealed form %x is not 0x01 | nonce(12) | ct", v)
	}
	if pt, err := rotated.Open("p", v); err != nil || string(pt) != "secret" {
		t.Errorf("line 2 does not open a value of the old key: %q %v", pt, err)
	}
	nv, _ := rotated.Seal("p", []byte("new"))
	if _, err := old.Open("p", nv); !errors.Is(err, ErrUndecryptable) {
		t.Error("line 1 of the rotated file does not seal")
	}
	tampered := bytes.Clone(v)
	tampered[len(tampered)-1] ^= 1
	version := bytes.Clone(v)
	version[0] = 0x02
	for name, f := range map[string]func() ([]byte, error){
		"other key":     func() ([]byte, error) { return other.Open("p", v) },
		"other purpose": func() ([]byte, error) { return old.Open("q", v) },
		"tampered":      func() ([]byte, error) { return old.Open("p", tampered) },
		"version":       func() ([]byte, error) { return old.Open("p", version) },
		"short":         func() ([]byte, error) { return old.Open("p", v[:10]) },
		"empty":         func() ([]byte, error) { return old.Open("p", nil) },
	} {
		if _, err := f(); !errors.Is(err, ErrUndecryptable) {
			t.Errorf("%s: err = %v, want ErrUndecryptable", name, err)
		}
	}
}

// Spec 8.7 "Cookies": the auth cookie is a versioned JSON object with the
// purpose, sealed with the cookie name and purpose as additional data; the
// server refuses it after its expiry.
func TestAuthState(t *testing.T) {
	k := newTestKeys(t, hexKey(1), hexKey(2))
	now := time.Unix(1_800_000_000, 0)
	st, err := NewAuthState(PurposeLink, "/ui/account?x=1", []byte{1, 2, 3}, now)
	if err != nil {
		t.Fatal(err)
	}
	// Spec 8.5 mode oidc step 2: state and nonce of 128 bits, a verifier
	// of 32 bytes; Exp = now + 600 s.
	for name, v := range map[string]string{"state": st.State, "nonce": st.Nonce, "verifier": st.Verifier} {
		b, err := base64.RawURLEncoding.DecodeString(v)
		want := 16
		if name == "verifier" {
			want = 32
		}
		if err != nil || len(b) != want {
			t.Errorf("%s %q is not %d random bytes", name, v, want)
		}
	}
	if st.Exp != now.Unix()+600 {
		t.Errorf("Exp = %d", st.Exp)
	}
	v, err := SealAuth(k, st)
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenAuth(k, v, now.Add(599*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got.Purpose != PurposeLink || got.State != st.State || got.Nonce != st.Nonce || got.Verifier != st.Verifier ||
		got.Return != "/ui/account?x=1" || !bytes.Equal(got.LinkSession, []byte{1, 2, 3}) || got.Exp != st.Exp {
		t.Errorf("OpenAuth = %+v, want %+v", got, st)
	}
	if _, err := OpenAuth(k, v, now.Add(600*time.Second)); !errors.Is(err, ErrAuthExpired) {
		t.Errorf("an expired auth cookie: err = %v", err)
	}
	// A value sealed as one purpose and presented as another does not
	// open: the additional data differs.
	raw, _ := base64.RawURLEncoding.DecodeString(v)
	pt, _ := k.Open(authAAD(PurposeLink), raw)
	forged, _ := k.Seal(authAAD(PurposeOIDC), pt) // JSON says link, AAD says oidc
	if _, err := OpenAuth(k, base64.RawURLEncoding.EncodeToString(forged), now); !errors.Is(err, ErrUndecryptable) {
		t.Errorf("purpose mismatch: err = %v", err)
	}
	for name, bad := range map[string]string{"not base64": "%%%", "other key": func() string {
		v2, _ := SealAuth(newTestKeys(t, hexKey(1), hexKey(9)), st)
		return v2
	}(), "empty": ""} {
		if _, err := OpenAuth(k, bad, now); !errors.Is(err, ErrUndecryptable) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// A hostile return value is replaced at the start and at the callback.
	st.Return = "https://evil.example/"
	v, _ = SealAuth(k, st)
	if got, _ := OpenAuth(k, v, now); got.Return != "/ui/" {
		t.Errorf("return = %q, want /ui/", got.Return)
	}
	if _, err := SealAuth(k, AuthState{Purpose: "other"}); err == nil {
		t.Error("an unknown purpose seals")
	}
}

// Spec 8.5 mode github: platform_token_enc is a versioned JSON object
// with the token, expiry, user ID and login; its additional data is bound
// to id_hash, so a value copied to another row does not decrypt (M4 Q-20).
func TestTokenData(t *testing.T) {
	k := newTestKeys(t, hexKey(1), hexKey(2))
	exp := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	td := PlatformTokenData{Token: "ghu_x", Expiry: exp, UserID: 42, Login: "octo"}
	idA, idB := k.IDHash("a"), k.IDHash("b")
	v, err := SealToken(k, idA, td)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(v, []byte("ghu_x")) {
		t.Fatal("the sealed value holds the token")
	}
	got, err := OpenToken(k, idA, v)
	if err != nil || got != td {
		t.Fatalf("OpenToken = %+v, %v", got, err)
	}
	if _, err := OpenToken(k, idB, v); !errors.Is(err, ErrUndecryptable) {
		t.Errorf("a value copied to another row: err = %v", err)
	}
	noExp, _ := SealToken(k, idA, PlatformTokenData{Token: "t", UserID: 1, Login: "l"})
	if got, err := OpenToken(k, idA, noExp); err != nil || !got.Expiry.IsZero() {
		t.Errorf("no expiry: %+v %v", got, err)
	}
	// Spec 8.5: a key that no line matches does not decrypt.
	if _, err := OpenToken(newTestKeys(t, hexKey(1), hexKey(3)), idA, v); !errors.Is(err, ErrUndecryptable) {
		t.Errorf("other key: err = %v", err)
	}
	if s := fmt.Sprintf("%v %+v %#v", got, got, got); strings.Contains(s, "ghu_x") {
		t.Errorf("formatted token data shows the token: %s", s)
	}
}

// Spec 8.5: state and nonce are compared in constant time; empty values
// never match.
func TestEqualSecret(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		ok   bool
	}{{"x", "x", true}, {"x", "y", false}, {"", "", false}, {"x", "", false}, {"xy", "x", false}} {
		if EqualSecret(tc.a, tc.b) != tc.ok {
			t.Errorf("EqualSecret(%q, %q) != %v", tc.a, tc.b, tc.ok)
		}
	}
}
