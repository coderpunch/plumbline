// Package cursor is the opaque page cursor of Spec 7.2 "Pagination": the
// base64url text without padding of the JSON {"v","op","k","f"}. The REST
// operations (package restapi), the GraphQL Package API (Spec 7.7 "after")
// and the UI use this one codec. It imports only the standard library and
// internal/apierr (for the strict JSON decode, which has no internal
// imports), so every user can import it without a cycle.
//
// Design choice: M5 Q-12. The JSON has no HTML escape (json.Marshal would
// write <, > and & as six bytes each), so the searchPackages cursor of the
// largest triple of the index caps stays below the limit of 1024 bytes; an
// encoded cursor above the limit is an error, never a cursor that the
// decoder refuses later.
package cursor

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/coderpunch/plumbline/internal/apierr"
)

// Version is the field v of the cursors of this release (Spec 7.2).
const Version = 1

// MaxBytes is the limit of a cursor (Spec 7.2: "A cursor longer than 1024
// bytes also gets 400").
const MaxBytes = 1024

// Errors of Encode and Decode. restapi maps both to 400 invalid-cursor and
// the GraphQL Package API to extensions.code INVALID_CURSOR.
var (
	// ErrInvalid: the cursor is empty, above MaxBytes, not base64url, not the
	// JSON of a cursor, of another version, or a keyset value is not text.
	ErrInvalid = errors.New("cursor: invalid")
	// ErrMismatch: the op, the filter hash or the number of keyset values
	// differ from the request.
	ErrMismatch = errors.New("cursor: mismatch")
)

// body is the JSON of a cursor (Spec 7.2): v the format version, op the
// operation of the first page, k the keyset values of the last row of the
// page, f the first 16 hex digits of the SHA-256 of the canonical filter.
type body struct {
	V  int      `json:"v"`
	Op string   `json:"op"`
	K  []string `json:"k"`
	F  string   `json:"f"`
}

// Hash returns the field f for a canonical filter string: the first 16 hex
// digits of its SHA-256 (Spec 7.2).
func Hash(canonicalFilter string) string {
	sum := sha256.Sum256([]byte(canonicalFilter))
	return hex.EncodeToString(sum[:])[:16]
}

// Encode returns the cursor of the page after the row with the keyset
// values k, for the operation op and the filter hash filterHash (Hash). It
// returns ErrInvalid if the cursor would exceed MaxBytes or a keyset value
// is not text (valid UTF-8 without U+0000), because Decode refuses both.
func Encode(op, filterHash string, k []string) (string, error) {
	for _, v := range k {
		if !isText(v) {
			return "", ErrInvalid
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body{V: Version, Op: op, K: k, F: filterHash}); err != nil {
		return "", ErrInvalid
	}
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	c := base64.RawURLEncoding.EncodeToString(raw)
	if len(c) > MaxBytes {
		return "", ErrInvalid
	}
	return c, nil
}

// EncodedLen returns the length of the cursor that Encode would return,
// without the limit check. The index writer of Spec 7.7 uses it to skip a
// triple whose searchPackages cursor would exceed MaxBytes.
func EncodedLen(op, filterHash string, k []string) int {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(body{V: Version, Op: op, K: k, F: filterHash}) != nil {
		return MaxBytes + 1
	}
	return base64.RawURLEncoding.EncodedLen(buf.Len() - 1)
}

// Decode returns the keyset values of the cursor c of op with the filter
// hash filterHash; want is the number of keyset values of the operation. A
// cursor that is empty, above MaxBytes, not base64url, not the strict JSON
// of a cursor (an unknown member, data after the value), of another
// version, or with a keyset value that is not text gives ErrInvalid. A
// cursor of another op, with another f or with another number of keyset
// values gives ErrMismatch.
func Decode(c, op, filterHash string, want int) ([]string, error) {
	if c == "" || len(c) > MaxBytes {
		return nil, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return nil, ErrInvalid
	}
	// apierr.DecodeStrictBytes refuses an unknown member and data after the
	// value, and compares the member names exactly: encoding/json alone
	// matches "V" or "K" to v or k, and a case variant after a member would
	// replace its value (Spec 7.2; the decoder of M3).
	var b body
	if err := apierr.DecodeStrictBytes(raw, &b); err != nil {
		return nil, ErrInvalid
	}
	if b.V != Version {
		return nil, ErrInvalid
	}
	// The cursor is not signed: a keyset value with U+0000 or invalid
	// UTF-8 never decodes to the keyset of a row (M3 round 3 RPT-02).
	for _, v := range b.K {
		if !isText(v) {
			return nil, ErrInvalid
		}
	}
	if b.Op != op || b.F != filterHash || len(b.K) != want {
		return nil, ErrMismatch
	}
	return b.K, nil
}

func isText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }
