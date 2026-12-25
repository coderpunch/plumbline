package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/testfake/mend"
)

// TestMendMode checks the mode mend of ET-14 (Spec 13.1.3 "Fake Mend
// server", M5 Q-102) without a cluster: the two paths under the base path
// answer as programmed through PUT /_fake/answers; GET /_fake/requests
// records them with the credential only as its SHA-256 (Spec 11.12: the
// key never leaves the stub); other paths are 404.
func TestMendMode(t *testing.T) {
	const key = "et14-dummy-key"
	s := mend.New("/")
	srv := httptest.NewTLSServer(mendHandler(s))
	defer srv.Close()
	c := srv.Client()

	put, err := http.NewRequest(http.MethodPut, srv.URL+"/_fake/answers",
		strings.NewReader(`{"api/mc/json/npm/low/1.0.0/1.1.0":{"Status":200,"Body":"{\"confidence\":\"low\"}"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := c.Do(put); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT /_fake/answers: %v %v", resp, err)
	}
	get := func(path string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get("/api/mc/json/npm/low/1.0.0/1.1.0"); code != 200 || body != `{"confidence":"low"}` {
		t.Errorf("programmed path: %d %q", code, body)
	}
	if code, body := get("/api/mc/json/npm/other/1.0.0/1.1.0"); code != 200 || body != mend.DefaultJSON {
		t.Errorf("default path: %d %q", code, body)
	}
	if code, _ := get("/api/mc/availability"); code != 200 {
		t.Errorf("availability: %d", code)
	}
	if code, _ := get("/other"); code != 404 {
		t.Errorf("other path: %d", code)
	}

	resp, err := c.Get(srv.URL + "/_fake/requests")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var reqs []mend.Request
	if err := json.NewDecoder(resp.Body).Decode(&reqs); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(key))
	want := "Bearer sha256:" + hex.EncodeToString(sum[:])
	if len(reqs) != 4 {
		t.Fatalf("%d recorded requests, want 4", len(reqs))
	}
	for _, r := range reqs {
		if got := r.Header.Get("Authorization"); got != want {
			t.Errorf("%s: Authorization %q, want the hash form", r.RequestURI, got)
		}
	}
	// The fake keeps the raw value for the unit tests; only the view hashes.
	if s.Requests()[0].Header.Get("Authorization") != "Bearer "+key {
		t.Error("the view changed the records of the fake")
	}
	if CredentialHash("token") != "- sha256:"+hex.EncodeToString(func() []byte { h := sha256.Sum256([]byte("token")); return h[:] }()) {
		t.Error("a value without a scheme")
	}
	if _, err := decodeAnswers(strings.NewReader(`{"x":{"Bogus":1}}`)); err == nil {
		t.Error("an unknown answer field must fail")
	}
}
