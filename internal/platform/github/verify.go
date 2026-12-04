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

// Errors of the webhook intake (Spec 4.5.1 steps 2 and 3). They wrap the
// platform-neutral errors: errors.Is(ErrBadSignature,
// platform.ErrBadSignature) and errors.Is(ErrMissingHeader,
// platform.ErrMissingHeader) are true. The webhook handler answers 401 for
// the first and 400 for the second.
var (
	ErrBadSignature  error = &verifyError{"github: bad or absent X-Hub-Signature-256", platform.ErrBadSignature}
	ErrMissingHeader error = &verifyError{"github: X-GitHub-Event or X-GitHub-Delivery is absent or empty", platform.ErrMissingHeader}
)

// verifyError is a GitHub error text over a platform error.
type verifyError struct {
	msg  string
	base error
}

func (e *verifyError) Error() string { return e.msg }
func (e *verifyError) Unwrap() error { return e.base }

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

var _ platform.DeliveryPeeker = (*Verifier)(nil)

// Peek reads X-GitHub-Event and X-GitHub-Delivery without a check, for the
// metric label and the log of a refused delivery (platform.DeliveryPeeker).
func (v *Verifier) Peek(h http.Header) platform.Delivery {
	return platform.Delivery{ID: h.Get(HeaderDelivery), Event: h.Get(HeaderEvent)}
}

// Verify does steps 2 and 3 of Spec 4.5.1: the signature first, then the
// headers X-GitHub-Event and X-GitHub-Delivery.
func (v *Verifier) Verify(h http.Header, body []byte) (platform.Delivery, error) {
	if !v.skip && !VerifySignature(v.secret, body, h.Get(HeaderSignature)) {
		return platform.Delivery{}, ErrBadSignature
	}
	d := v.Peek(h)
	if d.ID == "" || d.Event == "" {
		return platform.Delivery{}, ErrMissingHeader
	}
	return d, nil
}
