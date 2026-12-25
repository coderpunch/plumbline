package uiauth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// ErrAuthExpired is the error of OpenAuth for a state after its Exp (Spec
// 8.7: "The server checks the expiry time in the auth cookie and refuses
// the cookie after it"). The callers map it, as ErrUndecryptable, to the
// cause auth-cookie (Spec 8.3).
var ErrAuthExpired = errors.New("uiauth: the auth cookie expired")

// authStateV1 is the JSON form of AuthState, version 1 (Spec 8.7; Design
// choice: M4 Q-21).
type authStateV1 struct {
	V           int    `json:"v"`
	Purpose     string `json:"purpose"`
	State       string `json:"state"`
	Nonce       string `json:"nonce,omitempty"`
	Verifier    string `json:"verifier"`
	Return      string `json:"return"`
	LinkSession []byte `json:"linkSession,omitempty"`
	Exp         int64  `json:"exp"`
}

// authAAD is the additional data of the auth cookie: the cookie name and
// the purpose (Spec 8.7), so a value of another purpose does not decrypt.
func authAAD(purpose string) string { return CookieAuth + ":" + purpose }

var purposes = []string{PurposeOIDC, PurposeGitHub, PurposeLink}

// random returns n random bytes in base64url without padding.
func random(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// NewAuthState returns the state of a new flow (Spec 8.5 mode oidc step
// 2, mode github): a random state and nonce of 128 bits each, a PKCE
// verifier of 32 random bytes, the return path after SafeReturn, and
// Exp = now + 600 s. linkSession is the id_hash of the current session for
// PurposeLink, else nil.
func NewAuthState(purpose, ret string, linkSession []byte, now time.Time) (AuthState, error) {
	st := AuthState{Purpose: purpose, Return: SafeReturn(ret), LinkSession: linkSession,
		Exp: now.Add(AuthCookieAge).Unix()}
	var err error
	if st.State, err = random(16); err != nil {
		return AuthState{}, err
	}
	if st.Nonce, err = random(16); err != nil {
		return AuthState{}, err
	}
	if st.Verifier, err = random(32); err != nil {
		return AuthState{}, err
	}
	return st, nil
}

// SealAuth seals st as the value of __Host-plb_auth (Spec 8.7): JSON v1,
// AES-256-GCM with the additional data cookie name and purpose, in
// base64url.
func SealAuth(s Sealer, st AuthState) (string, error) {
	if !slices.Contains(purposes, st.Purpose) {
		return "", errors.New("uiauth: unknown auth purpose")
	}
	b, err := json.Marshal(authStateV1{V: 1, Purpose: st.Purpose, State: st.State, Nonce: st.Nonce,
		Verifier: st.Verifier, Return: st.Return, LinkSession: st.LinkSession, Exp: st.Exp})
	if err != nil {
		return "", err
	}
	sealed, err := s.Seal(authAAD(st.Purpose), b)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// OpenAuth opens the value of __Host-plb_auth (Spec 8.7). It returns
// ErrUndecryptable for a value that no key and purpose opens or whose JSON
// purpose differs from the additional data, and ErrAuthExpired at or after
// Exp. The caller checks AuthState.Purpose against its callback. Return
// passes SafeReturn again.
func OpenAuth(s Sealer, v string, now time.Time) (AuthState, error) {
	sealed, err := base64.RawURLEncoding.DecodeString(v)
	if err != nil {
		return AuthState{}, ErrUndecryptable
	}
	for _, p := range purposes {
		b, err := s.Open(authAAD(p), sealed)
		if err != nil {
			continue
		}
		var j authStateV1
		if err := json.Unmarshal(b, &j); err != nil || j.V != 1 || j.Purpose != p {
			return AuthState{}, ErrUndecryptable
		}
		if now.Unix() >= j.Exp {
			return AuthState{}, ErrAuthExpired
		}
		return AuthState{Purpose: j.Purpose, State: j.State, Nonce: j.Nonce, Verifier: j.Verifier,
			Return: SafeReturn(j.Return), LinkSession: j.LinkSession, Exp: j.Exp}, nil
	}
	return AuthState{}, ErrUndecryptable
}

// EqualSecret compares two values of a flow (state, nonce) in constant
// time (Spec 8.5: "compares state in constant time"). An empty value never
// matches.
func EqualSecret(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// tokenV1 is the JSON form of PlatformTokenData, version 1 (Spec 8.5:
// "a versioned JSON object with the token, its expiry, the GitHub user ID
// and the login").
type tokenV1 struct {
	V      int        `json:"v"`
	Token  string     `json:"token"`
	Expiry *time.Time `json:"expiry,omitempty"`
	UserID int64      `json:"userId"`
	Login  string     `json:"login"`
}

// tokenAAD binds platform_token_enc to the id_hash of its row (Spec 8.5),
// so a value copied to another row does not decrypt.
func tokenAAD(idHash []byte) string { return "platform_token_enc:" + hex.EncodeToString(idHash) }

// SealToken seals t as platform_token_enc of the row idHash (Spec 8.5).
func SealToken(s Sealer, idHash []byte, t PlatformTokenData) ([]byte, error) {
	j := tokenV1{V: 1, Token: t.Token, UserID: t.UserID, Login: t.Login}
	if !t.Expiry.IsZero() {
		e := t.Expiry.UTC()
		j.Expiry = &e
	}
	b, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	return s.Seal(tokenAAD(idHash), b)
}

// OpenToken opens platform_token_enc of the row idHash; ErrUndecryptable
// when no key line opens it (Spec 8.5: Plumbline then deletes the token).
func OpenToken(s Sealer, idHash []byte, sealed []byte) (PlatformTokenData, error) {
	b, err := s.Open(tokenAAD(idHash), sealed)
	if err != nil {
		return PlatformTokenData{}, ErrUndecryptable
	}
	var j tokenV1
	if err := json.Unmarshal(b, &j); err != nil || j.V != 1 || j.Token == "" {
		return PlatformTokenData{}, ErrUndecryptable
	}
	t := PlatformTokenData{Token: j.Token, UserID: j.UserID, Login: j.Login}
	if j.Expiry != nil {
		t.Expiry = *j.Expiry
	}
	return t, nil
}
