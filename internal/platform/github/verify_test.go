package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"testing"

	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
)

// TestVerifySignature is the port of the prototype test (UT-05, Spec 4.5.1
// step 2; prototype:internal/httpserver/httpserver_test.go).
func TestVerifySignature(t *testing.T) {
	secret := []byte("topsecret")
	body := []byte(`{"hello":"world"}`)
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	valid := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if !VerifySignature(secret, body, valid) {
		t.Error("valid signature rejected")
	}
	if VerifySignature(secret, body, "sha256="+strings.Repeat("0", 64)) {
		t.Error("wrong digest accepted")
	}
	if VerifySignature(secret, body, "sha1=abcdef") {
		t.Error("sha1 header accepted")
	}
	if VerifySignature(secret, body, "") {
		t.Error("missing header accepted")
	}
	if VerifySignature([]byte("wrong"), body, valid) {
		t.Error("wrong secret accepted")
	}
	if VerifySignature(secret, body, "sha256=zz") {
		t.Error("non-hex signature accepted")
	}
	if VerifySignature(secret, append([]byte(" "), body...), valid) {
		t.Error("changed body accepted")
	}
}

// TestVerifierIntake: Spec 4.5.1 steps 2 and 3. The signature is checked
// first (401), then the two headers (400). The verifier does not parse the
// body: a body that is not JSON passes (ADR-029).
func TestVerifierIntake(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	v, err := NewVerifier(secret)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("not json at all")
	headers := func(sig, event, id string) http.Header {
		h := http.Header{}
		if sig != "" {
			h.Set(HeaderSignature, sig)
		}
		if event != "" {
			h.Set(HeaderEvent, event)
		}
		if id != "" {
			h.Set(HeaderDelivery, id)
		}
		return h
	}
	good := fakegh.Sign(secret, body)
	cases := []struct {
		name string
		h    http.Header
		want error
	}{
		{"valid", headers(good, "push", "d-1"), nil},
		{"no signature", headers("", "push", "d-1"), ErrBadSignature},
		{"wrong signature", headers(fakegh.Sign([]byte("other"), body), "push", "d-1"), ErrBadSignature},
		{"bad signature before missing header", headers("sha256=00", "", ""), ErrBadSignature},
		{"no event", headers(good, "", "d-1"), ErrMissingHeader},
		{"no delivery", headers(good, "push", ""), ErrMissingHeader},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, err := v.Verify(c.h, body)
			if !errors.Is(err, c.want) || (err == nil) != (c.want == nil) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if err == nil && (d.ID != "d-1" || d.Event != "push") {
				t.Errorf("delivery = %+v", d)
			}
		})
	}
	if _, err := NewVerifier(nil); err == nil {
		t.Error("an empty secret must be refused")
	}
	// Dev mode (EE-038): only the headers count.
	if d, err := NewUnsignedVerifier().Verify(headers("", "ping", "d-2"), body); err != nil || d.ID != "d-2" {
		t.Errorf("unsigned verifier: %+v %v", d, err)
	}
	if _, err := NewUnsignedVerifier().Verify(headers("", "", "d-2"), body); !errors.Is(err, ErrMissingHeader) {
		t.Errorf("unsigned verifier without event: %v", err)
	}
}
