// Package github is the fake GitHub API of the Plumbline tests (Spec 2.8.2,
// Spec 13.1.3). It ports the fake of prototype:internal/app/e2e_test.go:
// L49-L123 with its App JWT check, and adds the check of the mint body,
// DELETE /installation/token, GET /rate_limit, GET
// /installation/repositories and the hook delivery calls (Spec 2.8.3
// "internal/app"). It also serves a path prefix such as the GHES /api/v3 (UT-23).
//
// The fake keeps its state in memory and records each request, so a test
// can check the headers, the bodies and the order of the calls.
package github

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Installation is one App installation of the fake.
type Installation struct {
	ID                  int64
	Account             string
	RepositorySelection string // "all" (default) or "selected"
	SuspendedAt         *time.Time
	Repos               []Repo
}

// Repo is one repository of an installation.
type Repo struct {
	ID            int64
	FullName      string // "<owner>/<name>"
	DefaultBranch string
	Fork          bool
	Archived      bool
	Disabled      bool
	Private       bool
}

// Delivery is one hook delivery of GET /app/hook/deliveries.
type Delivery struct {
	ID          int64     `json:"id"`
	GUID        string    `json:"guid"`
	DeliveredAt time.Time `json:"delivered_at"`
	Redelivery  bool      `json:"redelivery"`
	Status      string    `json:"status"`
	StatusCode  int       `json:"status_code"`
	Event       string    `json:"event"`
	Action      string    `json:"action"`
}

// MintRequest is one recorded call of POST /app/installations/{id}/access_tokens.
type MintRequest struct {
	InstallationID int64
	// Raw is the request body as sent; empty for a call without a body.
	Raw          []byte
	Repositories []string          // "repositories" of the body
	Permissions  map[string]string // "permissions" of the body
	Token        string            // the minted token
}

// MintResponse is the 201 body of a mint. MintHook can change it.
type MintResponse struct {
	Token               string            `json:"token"`
	ExpiresAt           time.Time         `json:"expires_at"`
	Permissions         map[string]string `json:"permissions"`
	RepositorySelection string            `json:"repository_selection"`
	Repositories        []RepoJSON        `json:"repositories"`
}

// RepoJSON is the repository shape of the GitHub answers.
type RepoJSON struct {
	ID            int64       `json:"id"`
	Name          string      `json:"name"`
	FullName      string      `json:"full_name"`
	DefaultBranch string      `json:"default_branch,omitempty"`
	Fork          bool        `json:"fork"`
	Archived      bool        `json:"archived"`
	Disabled      bool        `json:"disabled"`
	Private       bool        `json:"private"`
	Owner         AccountJSON `json:"owner"`
}

// AccountJSON is the account shape of the GitHub answers.
type AccountJSON struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
	Type  string `json:"type,omitempty"`
}

// Request is one recorded request.
type Request struct {
	Method, Path, RawQuery string
	UserAgent              string
	Accept                 string
	APIVersion             string // X-GitHub-Api-Version
	Auth                   string // "app" (valid App JWT), "token" (valid installation token), "user" (user token) or "none"
}

// Config sets up a fake.
type Config struct {
	AppID     int64  // default 12345
	Slug      string // default "test-renovate"
	Name      string // default "Test Renovate"
	BotUserID int64  // default 777
	// Prefix is a path prefix, for example "/api/v3" for GHES (UT-23).
	Prefix        string
	Installations []Installation
	Deliveries    []Delivery
	// TokenLife is the life of a minted token. Default 1 hour (Spec 5.5.2).
	TokenLife time.Duration
	// RateLimit is the body of GET /rate_limit. Default: core and graphql with 5000.
	RateLimit map[string]any
	// Users are the users with a personal access token for the RBAC calls
	// of Spec 8.4 (users.go).
	Users []User
	// MembershipPageSize caps per_page of GET /user/memberships/orgs, so a
	// test can make many pages with few memberships. Default: per_page.
	MembershipPageSize int
	// CollaboratorPermissionNeedsPush makes GET
	// /repos/{owner}/{repo}/collaborators/{username}/permission answer 403
	// to a caller without push access (the refusal that spike SP-21 tests,
	// Spec 8.4 "Lookup method").
	CollaboratorPermissionNeedsPush bool
}

// Server is a running fake GitHub API.
type Server struct {
	*httptest.Server
	Key    *rsa.PrivateKey
	KeyPEM []byte // PKCS#1 PEM

	cfg Config

	mu          sync.Mutex
	tokens      map[string]*issued
	mints       []MintRequest
	revoked     []string
	redelivered []int64
	requests    []Request
	nextToken   int
	failures    map[string][]Failure // "METHOD path" → answers to give first
	userCalls   map[string]int       // "<SHA-256 of the token> METHOD path" → calls

	// MintHook can change a mint answer before the fake sends it, for the
	// checks of Spec 5.5.2. It runs under the lock of the fake.
	MintHook func(*MintResponse)

	// The hook target of Send and of a redelivery (SetHookTarget).
	hookURL    string
	hookSecret []byte
	hookClient *http.Client
	payloads   map[int64]payload // by delivery ID
	nextID     int64

	// GET /rate_limit (IT-14): the body of each installation, the status
	// of the next answers, and the calls of each installation.
	rateBodies map[int64]map[string]any
	rateStatus []rateStatus
	rateCalls  map[int64]int
}

// rateStatus is one answer of SetRateLimitStatus.
type rateStatus struct {
	code       int
	retryAfter string
}

// payload is the event and the body of one delivery, for its redelivery.
type payload struct {
	event string
	body  []byte
}

type issued struct {
	installation int64
	repos        []string // names without the owner; nil for all repositories
	expiresAt    time.Time
	revoked      bool
}

// New starts a fake for the test. It closes at the end of the test.
func New(t testing.TB, cfg Config) *Server {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AppID == 0 {
		cfg.AppID = 12345
	}
	if cfg.Slug == "" {
		cfg.Slug = "test-renovate"
	}
	if cfg.Name == "" {
		cfg.Name = "Test Renovate"
	}
	if cfg.BotUserID == 0 {
		cfg.BotUserID = 777
	}
	if cfg.TokenLife == 0 {
		cfg.TokenLife = time.Hour
	}
	if cfg.RateLimit == nil {
		reset := time.Now().Add(time.Hour).Unix()
		res := map[string]any{"limit": 5000, "used": 1, "remaining": 4999, "reset": reset}
		cfg.RateLimit = map[string]any{
			"resources": map[string]any{"core": res, "graphql": map[string]any{"limit": 5000, "used": 0, "remaining": 5000, "reset": reset}},
			"rate":      res,
		}
	}
	s := &Server{
		Key:       key,
		KeyPEM:    pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}),
		cfg:       cfg,
		tokens:    map[string]*issued{},
		failures:  map[string][]Failure{},
		userCalls: map[string]int{},
		payloads:  map[int64]payload{},
		nextID:    1_000_000,

		rateBodies: map[int64]map[string]any{},
		rateCalls:  map[int64]int{},
	}
	for _, d := range cfg.Deliveries {
		s.nextID = max(s.nextID, d.ID+1)
	}
	s.Server = httptest.NewServer(s.routes())
	t.Cleanup(s.Close)
	return s
}

// Endpoint returns the endpoint of the fake for the setting `endpoint`:
// the URL with the prefix and a "/" at the end.
func (s *Server) Endpoint() string { return s.URL + s.cfg.Prefix + "/" }

// AppID returns the App ID of the fake.
func (s *Server) AppID() int64 { return s.cfg.AppID }

// BotLogin returns "<slug>[bot]".
func (s *Server) BotLogin() string { return s.cfg.Slug + "[bot]" }

// BotUserID returns the user ID of the bot.
func (s *Server) BotUserID() int64 { return s.cfg.BotUserID }

// WriteKeyFile writes the PEM key into dir and returns the path.
func (s *Server) WriteKeyFile(t testing.TB, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "app-key.pem")
	if err := os.WriteFile(p, s.KeyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// FailNext makes the next calls of "METHOD path" (path without the prefix,
// for example "GET /app/installations") answer the given status codes, one
// for each call.
func (s *Server) FailNext(route string, statuses ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, st := range statuses {
		s.failures[route] = append(s.failures[route], Failure{Status: st})
	}
}

// Failure is one injected answer of FailNextWith.
type Failure struct {
	Status int               // 0 with a Delay: the route answers normally after the delay
	Header map[string]string // for example Retry-After or X-RateLimit-Remaining
	Delay  time.Duration     // wait before the answer (the request context ends it)
}

// FailNextWith makes the next calls of "METHOD path" (the pattern of the
// route, for example "GET /user/memberships/orgs") give the failures in
// order, one for each call.
func (s *Server) FailNextWith(route string, failures ...Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[route] = append(s.failures[route], failures...)
}

// Mints returns the recorded mint calls.
func (s *Server) Mints() []MintRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.mints)
}

// Revoked returns the revoked tokens in order.
func (s *Server) Revoked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.revoked)
}

// Redelivered returns the delivery IDs of the redelivery calls in order.
func (s *Server) Redelivered() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.redelivered)
}

// Requests returns the recorded requests in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// TokenValid reports whether a token was minted, is not revoked and has not expired.
func (s *Server) TokenValid(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.validToken(token)
	return ok
}

// AddInstallation adds an installation of the App while the fake runs, for
// example to test an App without an installation at the start (Spec 4.1.2
// step 3) that gets one later.
func (s *Server) AddInstallation(in Installation) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Installations = append(s.cfg.Installations, in)
}

// SetRepos replaces the repositories of an installation while the fake
// runs, for example to remove a repository before an App Sync (Spec 4.2).
func (s *Server) SetRepos(id int64, repos []Repo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.cfg.Installations {
		if s.cfg.Installations[i].ID == id {
			s.cfg.Installations[i].Repos = append([]Repo(nil), repos...)
		}
	}
}

// SetSuspended changes the suspend state of an installation.
func (s *Server) SetSuspended(id int64, at *time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.cfg.Installations {
		if s.cfg.Installations[i].ID == id {
			s.cfg.Installations[i].SuspendedAt = at
		}
	}
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func message(w http.ResponseWriter, status int, msg string) {
	respond(w, status, map[string]string{"message": msg})
}

// handler is one route of the fake.
type handler func(w http.ResponseWriter, r *http.Request, auth authResult)

type authResult struct {
	kind  string // "app", "token", "user" or "none"
	token *issued
	user  *User
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	p := s.cfg.Prefix
	route := func(pattern string, need string, h handler) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+p+path, func(w http.ResponseWriter, r *http.Request) {
			a := s.record(r)
			if a.user != nil {
				s.countUserCall(a.user.Token, pattern)
			}
			if f, ok := s.takeFailure(pattern); ok {
				if f.Delay > 0 {
					select {
					case <-time.After(f.Delay):
					case <-r.Context().Done():
						return
					}
				}
				if f.Status != 0 {
					for k, v := range f.Header {
						w.Header().Set(k, v)
					}
					message(w, f.Status, "injected failure")
					return
				}
			}
			switch {
			case need == "app" && a.kind != "app":
				message(w, http.StatusUnauthorized, "A JSON web token could not be decoded")
				return
			case need == "token" && a.kind != "token":
				message(w, http.StatusUnauthorized, "Bad credentials")
				return
			case need == "user" && a.kind != "user":
				message(w, http.StatusUnauthorized, "Bad credentials")
				return
			}
			h(w, r, a)
		})
	}
	route("GET /app", "app", s.getApp)
	route("GET /app/installations", "app", s.listInstallations)
	route("POST /app/installations/{id}/access_tokens", "app", s.mintToken)
	route("GET /repos/{owner}/{repo}/installation", "app", s.repoInstallation)
	route("GET /users/{login}", "token", s.getUser)
	route("GET /installation/repositories", "token", s.listRepositories)
	route("GET /rate_limit", "token", s.rateLimit)
	route("DELETE /installation/token", "", s.revokeToken)
	route("GET /user", "user", s.authenticatedUser)
	route("GET /user/memberships/orgs", "user", s.memberships)
	route("GET /repos/{owner}/{repo}/collaborators/{username}/permission", "user", s.collaboratorPermission)
	route("GET /repos/{owner}/{repo}", "user", s.getRepo)
	route("GET /app/hook/deliveries", "app", s.listDeliveries)
	route("POST /app/hook/deliveries/{id}/attempts", "app", s.redeliver)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.record(r)
		message(w, http.StatusNotFound, "no fake for "+r.Method+" "+r.URL.Path)
	})
	return mux
}

func (s *Server) takeFailure(route string) (Failure, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.failures[route]
	if len(q) == 0 {
		return Failure{}, false
	}
	s.failures[route] = q[1:]
	return q[0], true
}

// record classifies the authentication and records the request.
func (s *Server) record(r *http.Request) authResult {
	a := authResult{kind: "none"}
	authz := r.Header.Get("Authorization")
	if bearer, ok := strings.CutPrefix(authz, "Bearer "); ok {
		if s.verifyAppJWT(bearer) {
			a.kind = "app"
		} else {
			s.mu.Lock()
			if t, ok := s.validToken(bearer); ok {
				a = authResult{kind: "token", token: t}
			} else if u := s.userByToken(bearer); u != nil {
				a = authResult{kind: "user", user: u}
			}
			s.mu.Unlock()
		}
	}
	s.mu.Lock()
	s.requests = append(s.requests, Request{
		Method: r.Method, Path: strings.TrimPrefix(r.URL.Path, s.cfg.Prefix), RawQuery: r.URL.RawQuery,
		UserAgent: r.Header.Get("User-Agent"), Accept: r.Header.Get("Accept"),
		APIVersion: r.Header.Get("X-GitHub-Api-Version"), Auth: a.kind,
	})
	s.mu.Unlock()
	return a
}

// validToken needs s.mu.
func (s *Server) validToken(token string) (*issued, bool) {
	t, ok := s.tokens[token]
	if !ok || t.revoked || !time.Now().Before(t.expiresAt) {
		return nil, false
	}
	return t, true
}

// JWTClaims are the claims of an App JWT.
type JWTClaims struct {
	IAT int64  `json:"iat"`
	EXP int64  `json:"exp"`
	ISS string `json:"iss"`
}

// ParseAppJWT checks the RS256 signature of an App JWT with pub and returns
// its header and claims (prototype:internal/app/e2e_test.go:L59-L71).
func ParseAppJWT(pub *rsa.PublicKey, token string) (header map[string]string, claims JWTClaims, err error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, claims, fmt.Errorf("JWT has %d parts", len(parts))
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, claims, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return nil, claims, err
	}
	hdr, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, claims, err
	}
	if err := json.Unmarshal(hdr, &header); err != nil {
		return nil, claims, err
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, claims, err
	}
	if err := json.Unmarshal(body, &claims); err != nil {
		return nil, claims, err
	}
	return header, claims, nil
}

// verifyAppJWT is the App JWT check of the prototype fake, with the claim
// rules of GitHub: iss is the App ID, iat is not in the future, and the life
// is at most 10 minutes.
func (s *Server) verifyAppJWT(token string) bool {
	hdr, c, err := ParseAppJWT(&s.Key.PublicKey, token)
	if err != nil || hdr["alg"] != "RS256" {
		return false
	}
	now := time.Now().Unix()
	return c.ISS == strconv.FormatInt(s.cfg.AppID, 10) && c.IAT <= now && c.EXP > now && c.EXP-c.IAT <= 600
}

func (s *Server) getApp(w http.ResponseWriter, _ *http.Request, _ authResult) {
	respond(w, http.StatusOK, map[string]any{"id": s.cfg.AppID, "slug": s.cfg.Slug, "name": s.cfg.Name})
}

func (s *Server) installation(id int64) (Installation, bool) {
	for _, in := range s.cfg.Installations {
		if in.ID == id {
			return in, true
		}
	}
	return Installation{}, false
}

func installationJSON(in Installation) map[string]any {
	sel := in.RepositorySelection
	if sel == "" {
		sel = "all"
	}
	return map[string]any{
		"id":                   in.ID,
		"account":              AccountJSON{Login: in.Account, ID: in.ID * 10, Type: "Organization"},
		"repository_selection": sel,
		"suspended_at":         in.SuspendedAt,
	}
}

// page returns the page of items for per_page and page (1-based).
func page[T any](r *http.Request, items []T) []T {
	per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if per <= 0 {
		per = 30
	}
	n, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if n <= 0 {
		n = 1
	}
	start := (n - 1) * per
	if start >= len(items) {
		return []T{}
	}
	return items[start:min(start+per, len(items))]
}

func (s *Server) listInstallations(w http.ResponseWriter, r *http.Request, _ authResult) {
	s.mu.Lock()
	out := make([]map[string]any, 0, len(s.cfg.Installations))
	for _, in := range s.cfg.Installations {
		out = append(out, installationJSON(in))
	}
	s.mu.Unlock()
	respond(w, http.StatusOK, page(r, out))
}

func repoJSON(r Repo) RepoJSON {
	owner, name, _ := strings.Cut(r.FullName, "/")
	return RepoJSON{
		ID: r.ID, Name: name, FullName: r.FullName, DefaultBranch: r.DefaultBranch,
		Fork: r.Fork, Archived: r.Archived, Disabled: r.Disabled, Private: r.Private,
		Owner: AccountJSON{Login: owner},
	}
}

func repoName(full string) string {
	_, name, _ := strings.Cut(full, "/")
	return name
}

// knownPermissions are the permission keys of an installation token that
// the fake accepts: the keys of the GitHub App permission list that the
// mint of Spec 5.5.2 and the preset token of Spec 5.5.8 can name.
var knownPermissions = map[string]bool{
	"actions": true, "administration": true, "checks": true, "contents": true, "deployments": true,
	"environments": true, "issues": true, "members": true, "merge_queues": true, "metadata": true,
	"packages": true, "pages": true, "pull_requests": true, "repository_projects": true, "secrets": true,
	"security_events": true, "statuses": true, "vulnerability_alerts": true, "workflows": true,
	"organization_administration": true, "organization_projects": true,
}

// mintToken checks the body as GitHub does: strict JSON, each repository in
// the installation, and the values "read" or "write" (Spec 5.5.2).
func (s *Server) mintToken(w http.ResponseWriter, r *http.Request, _ authResult) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		message(w, http.StatusNotFound, "Not Found")
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		message(w, http.StatusBadRequest, "read error")
		return
	}
	var body struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	if len(raw) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			message(w, http.StatusUnprocessableEntity, "Invalid request body")
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in, ok := s.installation(id)
	if !ok {
		message(w, http.StatusNotFound, "Not Found")
		return
	}
	if in.SuspendedAt != nil {
		message(w, http.StatusForbidden, "This installation has been suspended")
		return
	}
	for k, v := range body.Permissions {
		if v != "read" && v != "write" {
			message(w, http.StatusUnprocessableEntity, "Invalid permission value")
			return
		}
		if !knownPermissions[k] {
			message(w, http.StatusUnprocessableEntity, "Invalid permission: "+k)
			return
		}
		// GitHub: "workflows" accepts only write (Spec 5.5.2).
		if k == "workflows" && v != "write" {
			message(w, http.StatusUnprocessableEntity, "workflows accepts only write")
			return
		}
	}
	for _, name := range body.Repositories {
		// GitHub: a list of repository names without the owner (Spec 5.5.2).
		if name == "" || strings.Contains(name, "/") {
			message(w, http.StatusUnprocessableEntity, "Invalid repository name: "+name)
			return
		}
	}
	var repos []RepoJSON
	for _, name := range body.Repositories {
		found := false
		for _, rp := range in.Repos {
			if strings.EqualFold(repoName(rp.FullName), name) {
				repos = append(repos, repoJSON(rp))
				found = true
			}
		}
		if !found {
			message(w, http.StatusUnprocessableEntity, "There is at least one repository that does not exist or is not accessible to the parent installation.")
			return
		}
	}
	s.nextToken++
	token := fmt.Sprintf("ghs_fake%04d", s.nextToken)
	t := &issued{installation: id, repos: body.Repositories, expiresAt: time.Now().Add(s.cfg.TokenLife)}
	s.tokens[token] = t
	s.mints = append(s.mints, MintRequest{InstallationID: id, Raw: raw, Repositories: body.Repositories, Permissions: body.Permissions, Token: token})
	perms := body.Permissions
	if perms == nil {
		perms = map[string]string{"metadata": "read", "contents": "write"}
	}
	sel := in.RepositorySelection
	if sel == "" {
		sel = "all"
	}
	if len(body.Repositories) > 0 {
		sel = "selected"
	}
	resp := MintResponse{Token: token, ExpiresAt: t.expiresAt.UTC().Truncate(time.Second), Permissions: perms, RepositorySelection: sel, Repositories: repos}
	if s.MintHook != nil {
		s.MintHook(&resp)
	}
	respond(w, http.StatusCreated, resp)
}

func (s *Server) repoInstallation(w http.ResponseWriter, r *http.Request, _ authResult) {
	full := r.PathValue("owner") + "/" + r.PathValue("repo")
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, in := range s.cfg.Installations {
		for _, rp := range in.Repos {
			if strings.EqualFold(rp.FullName, full) {
				respond(w, http.StatusOK, installationJSON(in))
				return
			}
		}
	}
	message(w, http.StatusNotFound, "Not Found")
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request, _ authResult) {
	if !strings.EqualFold(r.PathValue("login"), s.BotLogin()) {
		message(w, http.StatusNotFound, "Not Found")
		return
	}
	respond(w, http.StatusOK, map[string]any{"id": s.cfg.BotUserID, "login": s.BotLogin(), "type": "Bot"})
}

// listRepositories serves GET /installation/repositories: the repositories
// of the installation of the token, only the token's repositories for a
// token with a repository list.
func (s *Server) listRepositories(w http.ResponseWriter, r *http.Request, a authResult) {
	s.mu.Lock()
	in, _ := s.installation(a.token.installation)
	var repos []RepoJSON
	for _, rp := range in.Repos {
		if a.token.repos == nil || slices.ContainsFunc(a.token.repos, func(n string) bool { return strings.EqualFold(n, repoName(rp.FullName)) }) {
			repos = append(repos, repoJSON(rp))
		}
	}
	s.mu.Unlock()
	sel := in.RepositorySelection
	if sel == "" {
		sel = "all"
	}
	respond(w, http.StatusOK, map[string]any{"total_count": len(repos), "repository_selection": sel, "repositories": page(r, repos)})
}

// SetRateLimit sets the body of GET /rate_limit for the installation
// installationID (IT-14). The other installations keep Config.RateLimit.
func (s *Server) SetRateLimit(installationID int64, body map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rateBodies[installationID] = body
}

// SetRateLimitStatus makes the next call of GET /rate_limit answer code with
// a message body (IT-14: a failed call keeps the last snapshot, Spec 6.9).
// A retryAfter that is not empty is sent as the header Retry-After. Each
// call adds one answer; the calls after them answer the body again.
func (s *Server) SetRateLimitStatus(code int, retryAfter string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rateStatus = append(s.rateStatus, rateStatus{code: code, retryAfter: retryAfter})
}

// RateLimitCalls returns the number of GET /rate_limit calls with a token of
// the installation installationID (Spec 6.7: one call for each organization
// at a time; IT-14).
func (s *Server) RateLimitCalls(installationID int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rateCalls[installationID]
}

// RateLimitBody returns a GET /rate_limit body with core and graphql: limit,
// remaining and reset (Unix seconds) of each; used is limit - remaining.
// rate is the core resource, as GitHub sends it.
func RateLimitBody(limit, coreRemaining, graphqlRemaining int, coreReset, graphqlReset int64) map[string]any {
	res := func(remaining int, reset int64) map[string]any {
		return map[string]any{"limit": limit, "used": limit - remaining, "remaining": remaining, "reset": reset}
	}
	core := res(coreRemaining, coreReset)
	return map[string]any{
		"resources": map[string]any{"core": core, "graphql": res(graphqlRemaining, graphqlReset)},
		"rate":      core,
	}
}

func (s *Server) rateLimit(w http.ResponseWriter, _ *http.Request, a authResult) {
	s.mu.Lock()
	inst := a.token.installation
	s.rateCalls[inst]++
	var st *rateStatus
	if len(s.rateStatus) > 0 {
		st = &s.rateStatus[0]
		s.rateStatus = s.rateStatus[1:]
	}
	body, ok := s.rateBodies[inst]
	if !ok {
		body = s.cfg.RateLimit
	}
	s.mu.Unlock()
	if st != nil {
		if st.retryAfter != "" {
			w.Header().Set("Retry-After", st.retryAfter)
		}
		message(w, st.code, "injected rate_limit answer")
		return
	}
	respond(w, http.StatusOK, body)
}

// revokeToken serves DELETE /installation/token: 204 for a valid token, 401
// for each other token (Spec 5.5.3).
func (s *Server) revokeToken(w http.ResponseWriter, _ *http.Request, a authResult) {
	if a.kind != "token" {
		message(w, http.StatusUnauthorized, "Bad credentials")
		return
	}
	s.mu.Lock()
	a.token.revoked = true
	for v, t := range s.tokens {
		if t == a.token {
			s.revoked = append(s.revoked, v)
		}
	}
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// listDeliveries serves the deliveries newest first, with per_page and a
// cursor in the Link header (Spec 4.2.6 step 1).
func (s *Server) listDeliveries(w http.ResponseWriter, r *http.Request, _ authResult) {
	s.mu.Lock()
	all := slices.Clone(s.cfg.Deliveries)
	s.mu.Unlock()
	sort.SliceStable(all, func(i, j int) bool { return all[i].DeliveredAt.After(all[j].DeliveredAt) })
	per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if per <= 0 {
		per = 30
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
	if start > len(all) {
		start = len(all)
	}
	end := min(start+per, len(all))
	if end < len(all) {
		next := fmt.Sprintf("http://%s%s/app/hook/deliveries?per_page=%d&cursor=%d", r.Host, s.cfg.Prefix, per, end)
		w.Header().Set("Link", `<`+next+`>; rel="next"`)
	}
	respond(w, http.StatusOK, all[start:end])
}

func (s *Server) redeliver(w http.ResponseWriter, r *http.Request, _ authResult) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		message(w, http.StatusNotFound, "Not Found")
		return
	}
	s.mu.Lock()
	var found *Delivery
	for i := range s.cfg.Deliveries {
		if s.cfg.Deliveries[i].ID == id {
			d := s.cfg.Deliveries[i]
			found = &d
			s.redelivered = append(s.redelivered, id)
		}
	}
	p, hasPayload := s.payloads[id]
	target := s.hookURL
	s.mu.Unlock()
	if found == nil {
		message(w, http.StatusNotFound, "Not Found")
		return
	}
	// GitHub sends the delivery again with the same GUID (Spec 4.2.6); the
	// fake sends it before the answer, so a test sees the result at once.
	if target != "" && hasPayload {
		s.Send(p.event, found.GUID, p.body, true)
	}
	respond(w, http.StatusAccepted, map[string]any{})
}

// SetHookTarget sets the webhook URL of the App and its secret: Send and
// each redelivery POST the signed delivery there, as GitHub does.
func (s *Server) SetHookTarget(url string, secret []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hookURL, s.hookSecret = url, append([]byte(nil), secret...)
	if s.hookClient == nil {
		s.hookClient = &http.Client{Timeout: 10 * time.Second}
	}
}

// AddDelivery adds a delivery to the list of GET /app/hook/deliveries. The
// event and body are what a redelivery sends again. A zero ID gets the next
// free ID.
func (s *Server) AddDelivery(d Delivery, event string, body []byte) Delivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addDeliveryLocked(d, event, body)
}

func (s *Server) addDeliveryLocked(d Delivery, event string, body []byte) Delivery {
	if d.ID == 0 {
		d.ID = s.nextID
	}
	s.nextID = max(s.nextID, d.ID+1)
	if d.Event == "" {
		d.Event = event
	}
	s.cfg.Deliveries = append(s.cfg.Deliveries, d)
	s.payloads[d.ID] = payload{event: event, body: append([]byte(nil), body...)}
	return d
}

// Deliveries returns the deliveries of the hook in the order they were added.
func (s *Server) Deliveries() []Delivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.cfg.Deliveries)
}

// Send delivers one event to the hook target as GitHub does: a signed POST
// with the GUID in X-GitHub-Delivery. It records the delivery with its
// result: status "OK" for a 2xx answer, else a failed status with the code
// (0 for a connection error). redelivery marks a redelivery. It returns
// the delivery.
func (s *Server) Send(event, guid string, body []byte, redelivery bool) Delivery {
	s.mu.Lock()
	url, secret, client := s.hookURL, s.hookSecret, s.hookClient
	s.mu.Unlock()
	d := Delivery{GUID: guid, Event: event, Redelivery: redelivery, Status: "Invalid HTTP Response: 0"}
	if url != "" {
		req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(string(body)))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "GitHub-Hookshot/fake")
			req.Header.Set("X-GitHub-Event", event)
			req.Header.Set("X-GitHub-Delivery", guid)
			req.Header.Set("X-Hub-Signature-256", Sign(secret, body))
			if resp, err := client.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				d.StatusCode = resp.StatusCode
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					d.Status = "OK"
				} else {
					d.Status = fmt.Sprintf("Invalid HTTP Response: %d", resp.StatusCode)
				}
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d.DeliveredAt = time.Now().UTC()
	return s.addDeliveryLocked(d, event, body)
}

// Transport returns a round tripper that sends each request to the fake,
// whatever its host. A test can thus use an endpoint with a GHE.com host
// name, for example "http://api.acme.ghe.com/" (Spec 13.1.3, UT-23). The
// Host header keeps the name of the request.
func (s *Server) Transport() http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		if r.Host == "" {
			r.Host = r.URL.Host
		}
		r.URL.Scheme = "http"
		r.URL.Host = s.Listener.Addr().String()
		return http.DefaultTransport.RoundTrip(r)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
