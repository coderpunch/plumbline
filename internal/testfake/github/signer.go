package github

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
)

// Sign returns the X-Hub-Signature-256 value of body (Spec 4.5.1 step 2):
// "sha256=" and the hex HMAC-SHA256 with the secret.
func Sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// SignedWebhook builds a signed delivery request to url, the signed webhook
// helper of Spec 13.1.3 (prototype:internal/app/e2e_test.go:L271-L286).
func SignedWebhook(t testing.TB, url string, secret []byte, event, deliveryID string, body []byte) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", deliveryID)
	req.Header.Set("X-Hub-Signature-256", Sign(secret, body))
	return req
}
