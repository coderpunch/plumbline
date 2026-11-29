package httpserver

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestVerifySignature(t *testing.T) {
	secret := "topsecret"
	body := []byte(`{"hello":"world"}`)
	mac := hmac.New(sha256.New, []byte(secret))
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
	if VerifySignature("wrong", body, valid) {
		t.Error("wrong secret accepted")
	}
	if VerifySignature(secret, body, "sha256=zz") {
		t.Error("non-hex signature accepted")
	}
}
