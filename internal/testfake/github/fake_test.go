package github

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// jwtFor signs a JWT with key, in the form of the prototype client.
func jwtFor(t *testing.T, key *rsa.PrivateKey, iss string, iat, exp time.Time) string {
	t.Helper()
	c := testClientJWT{key: key}
	return c.sign(t, fmt.Sprintf(`{"iat":%d,"exp":%d,"iss":%q}`, iat.Unix(), exp.Unix(), iss))
}

func do(t *testing.T, s *Server, method, path, token, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, s.Endpoint()+strings.TrimPrefix(path, "/"), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// TestFakeAppJWT: the fake accepts only an App JWT of its key and App ID
// with a life of at most 10 minutes (prototype:internal/app/e2e_test.go:L59-L71).
func TestFakeAppJWT(t *testing.T) {
	s := New(t, Config{Installations: []Installation{{ID: 101, Account: "acme"}}})
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cases := []struct {
		name  string
		token string
		want  int
	}{
		{"valid", jwtFor(t, s.Key, "12345", now.Add(-time.Minute), now.Add(9*time.Minute)), 200},
		{"other key", jwtFor(t, other, "12345", now.Add(-time.Minute), now.Add(9*time.Minute)), 401},
		{"other app", jwtFor(t, s.Key, "1", now.Add(-time.Minute), now.Add(9*time.Minute)), 401},
		{"too long", jwtFor(t, s.Key, "12345", now.Add(-time.Minute), now.Add(11*time.Minute)), 401},
		{"expired", jwtFor(t, s.Key, "12345", now.Add(-20*time.Minute), now.Add(-11*time.Minute)), 401},
		{"none", "", 401},
	}
	for _, c := range cases {
		if got := do(t, s, "GET", "/app", c.token, "").StatusCode; got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
	}
}

// TestFakeTokens: the mint body check, the installation token calls and
// DELETE /installation/token (Spec 2.8.3 "internal/app", Spec 5.5.2, 5.5.3).
func TestFakeTokens(t *testing.T) {
	s := New(t, Config{Installations: []Installation{{ID: 101, Account: "acme", Repos: []Repo{{ID: 1, FullName: "acme/app"}, {ID: 2, FullName: "acme/lib"}}}}})
	app := jwtFor(t, s.Key, "12345", time.Now().Add(-time.Minute), time.Now().Add(9*time.Minute))
	if got := do(t, s, "POST", "/app/installations/101/access_tokens", app, `{"repositories":["app"],"extra":1}`).StatusCode; got != 422 {
		t.Errorf("unknown field: %d", got)
	}
	if got := do(t, s, "POST", "/app/installations/101/access_tokens", app, `{"repositories":["nope"],"permissions":{"contents":"read"}}`).StatusCode; got != 422 {
		t.Errorf("unknown repository: %d", got)
	}
	if got := do(t, s, "POST", "/app/installations/101/access_tokens", app, `{"permissions":{"contents":"admin"}}`).StatusCode; got != 422 {
		t.Errorf("bad permission value: %d", got)
	}
	resp := do(t, s, "POST", "/app/installations/101/access_tokens", app, `{"repositories":["app"],"permissions":{"contents":"read"}}`)
	var mr MintResponse
	if resp.StatusCode != 201 || json.NewDecoder(resp.Body).Decode(&mr) != nil {
		t.Fatalf("mint: %d", resp.StatusCode)
	}
	if mr.RepositorySelection != "selected" || len(mr.Repositories) != 1 || mr.Repositories[0].FullName != "acme/app" || mr.Permissions["contents"] != "read" {
		t.Errorf("mint answer %+v", mr)
	}
	if m := s.Mints(); len(m) != 1 || m[0].Repositories[0] != "app" || m[0].Token != mr.Token {
		t.Errorf("mints %+v", m)
	}
	resp = do(t, s, "GET", "/installation/repositories?per_page=100", mr.Token, "")
	var list struct {
		TotalCount   int        `json:"total_count"`
		Repositories []RepoJSON `json:"repositories"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&list) != nil || list.TotalCount != 1 {
		t.Errorf("repositories of a one-repository token: %d %+v", resp.StatusCode, list)
	}
	if got := do(t, s, "GET", "/rate_limit", mr.Token, "").StatusCode; got != 200 {
		t.Errorf("rate limit: %d", got)
	}
	if got := do(t, s, "GET", "/rate_limit", app, "").StatusCode; got != 401 {
		t.Errorf("rate limit with the App JWT: %d", got)
	}
	if got := do(t, s, "GET", "/users/"+s.BotLogin(), app, "").StatusCode; got != 401 {
		t.Errorf("the bot lookup needs an installation token: %d", got)
	}
	if got := do(t, s, "DELETE", "/installation/token", mr.Token, "").StatusCode; got != 204 {
		t.Errorf("revoke: %d", got)
	}
	if got := do(t, s, "DELETE", "/installation/token", mr.Token, "").StatusCode; got != 401 {
		t.Errorf("second revoke: %d", got)
	}
	if s.TokenValid(mr.Token) || len(s.Revoked()) != 1 {
		t.Error("revoked token still valid")
	}
}

// TestSign: the X-Hub-Signature-256 helper of Spec 13.1.3.
func TestSign(t *testing.T) {
	// RFC 4231-style fixed vector: HMAC-SHA256("key", "The quick brown fox jumps over the lazy dog").
	got := Sign([]byte("key"), []byte("The quick brown fox jumps over the lazy dog"))
	if got != "sha256=f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8" {
		t.Errorf("Sign = %s", got)
	}
	req := SignedWebhook(t, "http://example.invalid/webhook", []byte("key"), "push", "d-1", []byte("{}"))
	if req.Header.Get("X-GitHub-Event") != "push" || req.Header.Get("X-GitHub-Delivery") != "d-1" || req.Header.Get("X-Hub-Signature-256") != Sign([]byte("key"), []byte("{}")) {
		t.Errorf("headers %v", req.Header)
	}
}

// TestFakeMintBodyChecks: the mint refuses what GitHub refuses (Spec 5.5.2):
// an unknown permission key, workflows other than write, and a repository
// name with the owner part.
func TestFakeMintBodyChecks(t *testing.T) {
	s := New(t, Config{Installations: []Installation{{ID: 101, Account: "acme", Repos: []Repo{{ID: 1, FullName: "acme/app"}}}}})
	now := time.Now()
	jwt := jwtFor(t, s.Key, "12345", now.Add(-time.Minute), now.Add(9*time.Minute))
	cases := []struct {
		name, body string
		want       int
	}{
		{"good", `{"repositories":["app"],"permissions":{"contents":"write","workflows":"write","metadata":"read"}}`, 201},
		{"unknown key", `{"repositories":["app"],"permissions":{"contentz":"write"}}`, 422},
		{"workflows read", `{"repositories":["app"],"permissions":{"workflows":"read"}}`, 422},
		{"owner in the name", `{"repositories":["acme/app"],"permissions":{"contents":"write"}}`, 422},
		{"unknown field", `{"repositories":["app"],"repository_ids":[1]}`, 422},
	}
	for _, c := range cases {
		if got := do(t, s, "POST", "/app/installations/101/access_tokens", jwt, c.body).StatusCode; got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

// TestFakeSendAndRedeliver: Send records the result of each delivery to
// the hook target; a redelivery sends the same GUID and body again and adds
// a delivery with redelivery true (Spec 4.2.6).
func TestFakeSendAndRedeliver(t *testing.T) {
	s := New(t, Config{})
	var mu sync.Mutex
	var got []string
	fail := true
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r.Header.Get("X-GitHub-Delivery")+" "+string(b)+" "+r.Header.Get("X-Hub-Signature-256"))
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(hook.Close)
	s.SetHookTarget(hook.URL, []byte("secret"))
	d := s.Send("ping", "g-1", []byte(`{"zen":"z"}`), false)
	if d.Status == "OK" || d.StatusCode != http.StatusBadGateway || d.Redelivery {
		t.Errorf("failed delivery %+v", d)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	now := time.Now()
	jwt := jwtFor(t, s.Key, "12345", now.Add(-time.Minute), now.Add(9*time.Minute))
	if c := do(t, s, "POST", fmt.Sprintf("/app/hook/deliveries/%d/attempts", d.ID), jwt, "").StatusCode; c != http.StatusAccepted {
		t.Fatalf("redeliver: %d", c)
	}
	all := s.Deliveries()
	if len(all) != 2 || all[1].GUID != "g-1" || !all[1].Redelivery || all[1].Status != "OK" {
		t.Errorf("deliveries %+v", all)
	}
	sig := Sign([]byte("secret"), []byte(`{"zen":"z"}`))
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != got[1] || !strings.HasSuffix(got[1], sig) {
		t.Errorf("hook requests %q", got)
	}
}

// mintFor mints an installation token of installation id with the App JWT.
func mintFor(t *testing.T, s *Server, id int64) string {
	t.Helper()
	app := jwtFor(t, s.Key, "12345", time.Now().Add(-time.Minute), time.Now().Add(9*time.Minute))
	resp := do(t, s, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", id), app, "")
	var m MintResponse
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil || m.Token == "" {
		t.Fatalf("mint of %d: %v %+v", id, err, m)
	}
	return m.Token
}

// TestFakeRateLimit (IT-14, Spec 6.7, M2 plan RG-07): GET /rate_limit
// answers the body of the installation of the token (SetRateLimit), else
// Config.RateLimit; SetRateLimitStatus injects the next answers with
// Retry-After; RateLimitCalls counts the calls of each installation.
func TestFakeRateLimit(t *testing.T) {
	s := New(t, Config{Installations: []Installation{{ID: 101, Account: "acme"}, {ID: 102, Account: "beta"}}})
	acme, beta := mintFor(t, s, 101), mintFor(t, s, 102)
	s.SetRateLimit(101, RateLimitBody(5000, 400, 4999, 1764417600, 1764417601))

	read := func(token string) (int, map[string]any, http.Header) {
		resp := do(t, s, "GET", "/rate_limit", token, "")
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body, resp.Header
	}
	remaining := func(body map[string]any, res string) float64 {
		return body["resources"].(map[string]any)[res].(map[string]any)["remaining"].(float64)
	}
	if code, body, _ := read(acme); code != 200 || remaining(body, "core") != 400 || remaining(body, "graphql") != 4999 {
		t.Errorf("acme: %d %v, want 200 with core 400", code, body)
	}
	if code, body, _ := read(beta); code != 200 || remaining(body, "core") != 4999 {
		t.Errorf("beta: %d %v, want the default body", code, body)
	}
	s.SetRateLimitStatus(http.StatusForbidden, "")
	s.SetRateLimitStatus(http.StatusTooManyRequests, "7")
	if code, _, _ := read(acme); code != http.StatusForbidden {
		t.Errorf("first injected answer %d, want 403", code)
	}
	if code, _, h := read(beta); code != http.StatusTooManyRequests || h.Get("Retry-After") != "7" {
		t.Errorf("second injected answer %d, Retry-After %q, want 429 and 7", code, h.Get("Retry-After"))
	}
	if code, _, _ := read(acme); code != 200 {
		t.Errorf("after the injected answers %d, want 200", code)
	}
	if got := do(t, s, "GET", "/rate_limit", "", "").StatusCode; got != 401 {
		t.Errorf("without a token %d, want 401", got)
	}
	if a, b := s.RateLimitCalls(101), s.RateLimitCalls(102); a != 3 || b != 2 {
		t.Errorf("calls acme %d, beta %d, want 3 and 2", a, b)
	}
}
