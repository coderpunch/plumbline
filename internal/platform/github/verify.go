package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/coderpunch/plumbline/internal/platform"
)

// Errors of the webhook intake (Spec 4.5.1 steps 2 and 3). The webhook
// handler answers 401 for ErrBadSignature and 400 for ErrMissingHeader.
var (
	ErrBadSignature  = errors.New("github: bad or absent X-Hub-Signature-256")
	ErrMissingHeader = errors.New("github: X-GitHub-Event or X-GitHub-Delivery is absent or empty")
)

// Headers of a GitHub delivery (Spec 4.5.1).
const (
	HeaderSignature = "X-Hub-Signature-256"
	HeaderEvent     = "X-GitHub-Event"
	HeaderDelivery  = "X-GitHub-Delivery"
)

// VerifySignature checks an X-Hub-Signature-256 header against the raw body:
// the prefix "sha256=", the hex HMAC-SHA256 of the body and a constant-time
// comparison with hmac.Equal (Spec 4.5.1 step 2; port of
// prototype:internal/httpserver/httpserver.go:L34-L47).
func VerifySignature(secret, body []byte, header string) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	provided, err := hex.DecodeString(header[len(prefix):])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), provided)
}

// Verifier is the GitHub WebhookVerifier of plumbline-webhook. It reads the
// headers and the raw body; it does not parse the body (ADR-029).
type Verifier struct {
	secret []byte
	skip   bool
}

var _ platform.WebhookVerifier = (*Verifier)(nil)

// NewVerifier returns a verifier with the webhook secret (Spec 4.5.1).
func NewVerifier(secret []byte) (*Verifier, error) {
	if len(secret) == 0 {
		return nil, errors.New("github: the webhook secret is empty")
	}
	return &Verifier{secret: append([]byte(nil), secret...)}, nil
}

// NewUnsignedVerifier returns a verifier that checks only the headers. It is
// the verifier of PLUMBLINE_WEBHOOK_SKIP_SIGNATURE_VERIFICATION, which works
// only with PLUMBLINE_DEV_MODE=true (Spec 4.5.1 settings, EE-038). The
// configuration load enforces that rule.
func NewUnsignedVerifier() *Verifier { return &Verifier{skip: true} }

// Verify does steps 2 and 3 of Spec 4.5.1: the signature first, then the
// headers X-GitHub-Event and X-GitHub-Delivery.
func (v *Verifier) Verify(h http.Header, body []byte) (platform.Delivery, error) {
	if !v.skip && !VerifySignature(v.secret, body, h.Get(HeaderSignature)) {
		return platform.Delivery{}, ErrBadSignature
	}
	d := platform.Delivery{ID: h.Get(HeaderDelivery), Event: h.Get(HeaderEvent)}
	if d.ID == "" || d.Event == "" {
		return platform.Delivery{}, ErrMissingHeader
	}
	return d, nil
}
