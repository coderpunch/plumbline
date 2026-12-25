package uiauth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/coderpunch/plumbline/internal/config"
)

// sealVersion is the first byte of a sealed value: 0x01 | nonce(12) | ct
// (M4 plan SI-2). A value with another first byte does not open.
const sealVersion = 0x01

// Keys are the session key and the one or two encryption keys of the UI
// (Spec 8.5 "Sessions"): each line of the key files is 64 hexadecimal
// characters, decoded to 32 bytes. The session key is the key of
// HMAC-SHA-256; each encryption key line is an AES-256-GCM key. Line 1
// seals; line 1, then line 2 open (the two-line rotation of Spec 8.5).
// Keys never prints a key.
type Keys struct {
	session []byte
	aeads   []cipher.AEAD // line 1, then line 2
}

var _ Sealer = (*Keys)(nil)

// String never prints a key.
func (k *Keys) String() string { return "uiauth.Keys([redacted])" }

// GoString never prints a key.
func (k *Keys) GoString() string { return k.String() }

// decodeKeyLine decodes one key line of 64 hexadecimal characters (Spec
// 8.5). The error never holds the line.
func decodeKeyLine(name string, n int, line string) ([]byte, error) {
	b, err := hex.DecodeString(strings.TrimSpace(line))
	if err != nil || len(b) != 32 {
		return nil, fmt.Errorf("uiauth: line %d of %s is not 64 hexadecimal characters", n, name)
	}
	return b, nil
}

// NewKeys decodes the keys of s (Spec 8.5: "Plumbline decodes the 64
// hexadecimal characters of each key line to 32 bytes"). The session key
// has one line, the encryption key one or two (CHK-11 checks the files at
// the start).
func NewKeys(s config.Secrets) (*Keys, error) {
	sl := nonEmptyLines(s.SessionKey.Lines())
	if len(sl) != 1 {
		return nil, errors.New("uiauth: ui.sessionKeyFile must have one key line")
	}
	sk, err := decodeKeyLine("ui.sessionKeyFile", 1, sl[0])
	if err != nil {
		return nil, err
	}
	el := nonEmptyLines(s.EncryptionKey.Lines())
	if len(el) < 1 || len(el) > 2 {
		return nil, errors.New("uiauth: ui.encryptionKeyFile must have one or two key lines")
	}
	k := &Keys{session: sk}
	for i, l := range el {
		ek, err := decodeKeyLine("ui.encryptionKeyFile", i+1, l)
		if err != nil {
			return nil, err
		}
		b, err := aes.NewCipher(ek)
		if err != nil {
			return nil, err
		}
		g, err := cipher.NewGCM(b)
		if err != nil {
			return nil, err
		}
		k.aeads = append(k.aeads, g)
	}
	return k, nil
}

// nonEmptyLines drops empty lines and a trailing CR (a file that ends
// with a newline).
func nonEmptyLines(ls []string) []string {
	var out []string
	for _, l := range ls {
		if l = strings.TrimRight(l, "\r"); strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func (k *Keys) mac(msg string) []byte {
	m := hmac.New(sha256.New, k.session)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

// IDHash implements Sealer: HMAC-SHA-256(session key, cookie) (Spec 8.5
// session table, id_hash).
func (k *Keys) IDHash(cookie string) []byte { return k.mac(cookie) }

// CSRFToken implements Sealer: base64url(HMAC-SHA-256(session key,
// "csrf:" + cookie)) (Spec 8.7 "CSRF").
func (k *Keys) CSRFToken(cookie string) string {
	return base64.RawURLEncoding.EncodeToString(k.mac("csrf:" + cookie))
}

// Seal implements Sealer: AES-256-GCM with the key of line 1, the purpose
// as the additional data, and the form 0x01 | nonce(12) | ciphertext.
func (k *Keys) Seal(purpose string, plaintext []byte) ([]byte, error) {
	return seal(k.aeads[0], purpose, plaintext)
}

// Open implements Sealer: line 1, then line 2 (Spec 8.5); ErrUndecryptable
// when no line opens the value.
func (k *Keys) Open(purpose string, sealed []byte) ([]byte, error) {
	for _, g := range k.aeads {
		if pt, err := open(g, purpose, sealed); err == nil {
			return pt, nil
		}
	}
	return nil, ErrUndecryptable
}

func seal(g cipher.AEAD, purpose string, plaintext []byte) ([]byte, error) {
	out := make([]byte, 1+g.NonceSize(), 1+g.NonceSize()+len(plaintext)+g.Overhead())
	out[0] = sealVersion
	if _, err := rand.Read(out[1:]); err != nil {
		return nil, err
	}
	return g.Seal(out, out[1:], plaintext, []byte(purpose)), nil
}

func open(g cipher.AEAD, purpose string, sealed []byte) ([]byte, error) {
	n := 1 + g.NonceSize()
	if len(sealed) < n+g.Overhead() || sealed[0] != sealVersion {
		return nil, ErrUndecryptable
	}
	pt, err := g.Open(nil, sealed[1:n], sealed[n:], []byte(purpose))
	if err != nil {
		return nil, ErrUndecryptable
	}
	return pt, nil
}
