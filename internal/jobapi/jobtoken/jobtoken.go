// Package jobtoken creates and hashes the job API tokens of Spec 7.5. It
// is a leaf package with only standard-library imports, so the controller
// can mint a token without linking the job API decoders of internal/jobapi
// (ST-15, Spec 11.10, ADR-013).
package jobtoken

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
)

// TokenBytes is the size of a job API token: 256 random bits (Spec 7.5).
const TokenBytes = 32

// NewToken returns a new job API token and the hash that the controller
// stores in job_token.token_hash (Spec 3.3.6, ADR-008). The token is the
// base64url text (no padding) of 256 random bits; it goes into the key
// job-token of the job Secret (Spec 5.2.4).
func NewToken() (token string, hash [32]byte, err error) {
	var raw [TokenBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", hash, err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), sha256.Sum256(raw[:]), nil
}

// HashToken returns the job_token.token_hash of a presented token: the
// SHA-256 of the 256 random bits that the base64url text encodes. ok is
// false for a text that is not a token.
//
// Design choice: Spec 3.2.6 says "SHA-256 of 256 random bits"; the hash is
// of the decoded bits, not of the text.
func HashToken(token string) (hash [32]byte, ok bool) {
	if len(token) != base64.RawURLEncoding.EncodedLen(TokenBytes) {
		return hash, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != TokenBytes {
		return hash, false
	}
	return sha256.Sum256(raw), true
}
