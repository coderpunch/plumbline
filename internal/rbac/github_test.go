package rbac

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
)

// The users of the fake GitHub for UT-11.
var (
	alice = fakegh.User{ID: 101, Login: "alice", Token: "ghp_alice-token", // org owner of coderpunch
		Orgs:  map[string]string{"coderpunch": "admin", "other": "member"},
		Repos: map[string]fakegh.RepoAccess{"coderpunch/app": {RoleName: "admin"}, "coderpunch/lib": {RoleName: "admin"}}}
	bob = fakegh.User{ID: 102, Login: "bob", Token: "ghp_bob-token", // member with repository roles
		Orgs: map[string]string{"coderpunch": "member"},
		Repos: map[string]fakegh.RepoAccess{
			"coderpunch/app":    {RoleName: "write"},
			"coderpunch/lib":    {RoleName: "read"},
			"coderpunch/triage": {RoleName: "triage"},
			"coderpunch/custom": {RoleName: "releaser", Permission: "write"},
		}}
	carol = fakegh.User{ID: 103, Login: "carol", Token: "github_pat_carol", Kind: fakegh.TokenFineGrained, Owner: "other",
		Orgs:  map[string]string{"coderpunch": "admin", "other": "admin"},
		Repos: map[string]fakegh.RepoAccess{"coderpunch/app": {RoleName: "admin"}}}
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// publicRepos answers Visibility from a fixed set.
type publicRepos map[string]bool

func (p publicRepos) Public(_ context.Context, org, repo string) (bool, error) {
	return p[strings.ToLower(org+"/"+repo)], nil
}

type env struct {
	fake    *fakegh.Server
	g       *GitHub
	authz   auth.Authorizer
	clock   *fakeClock
	api     *metrics.API
	github  *prometheus.CounterVec
	logs    *bytes.Buffer
	options Options
}

func defaultRBAC() config.RBAC {
	return config.RBAC{Enabled: true, GitHubTriageScope: "repo:read",
		CacheTTL: config.RBACCacheTTL{RBAC: 5 * time.Minute, RBACIdentity: time.Hour}, CacheMaxEntries: 10000}
}

func newEnv(t *testing.T, fc fakegh.Config, mod func(*Options)) *env {
	t.Helper()
	if fc.Users == nil {
		fc.Users = []fakegh.User{alice, bob, carol}
	}
	fake := fakegh.New(t, fc)
	reg := prometheus.NewRegistry()
	api, err := metrics.NewAPI(reg, metrics.APISets{})
	if err != nil {
		t.Fatal(err)
	}
	gh := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "plumbline_github_requests_total"}, []string{"endpoint", "code"})
	clock := &fakeClock{t: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	logs := &bytes.Buffer{}
	o := Options{HTTP: fake.Client(), BaseURL: fake.Endpoint(), UserAgent: "plumbline/test", Config: defaultRBAC(),
		Metrics: api, GitHubRequests: gh, Log: slog.New(slog.NewTextHandler(logs, nil)), Now: clock.now,
		Visibility: publicRepos{}}
	if mod != nil {
		mod(&o)
	}
	g := New(o)
	return &env{fake: fake, g: g, authz: g.Authorizer(auth.StaticAuthorizer{}), clock: clock, api: api, github: gh, logs: logs, options: o}
}

func (e *env) principal(t *testing.T, u fakegh.User, system bool, grants []auth.Grant) *auth.Principal {
	t.Helper()
	pu, err := e.g.Resolve(context.Background(), u.Token)
	if err != nil {
		t.Fatalf("resolve %s: %v", u.Login, err)
	}
	return auth.NewPlatformPrincipal(pu, u.Token, system, grants)
}

func (e *env) cacheCount(cache, result string) float64 {
	return counterValue(e.api.RBACCacheRequests.WithLabelValues(cache, result))
}

// counterValue reads a counter through the client model (the project has
// no prometheus/testutil dependency).
func counterValue(c prometheus.Counter) float64 {
	var m dto.Metric
	if err := c.Write(&m); err != nil {
		panic(err)
	}
	return m.GetCounter().GetValue()
}

func repoReq(org, repo string, anyOf ...auth.Scope) auth.Requirement {
	return auth.Requirement{AnyOf: anyOf, Org: org, Repo: repo}
}

func orgReq(org string, anyOf ...auth.Scope) auth.Requirement {
	return auth.Requirement{AnyOf: anyOf, Org: org}
}

var (
	readOrOrgWrite  = []auth.Scope{auth.ScopeRepoRead, auth.ScopeOrgWrite}
	writeOrOrgWrite = []auth.Scope{auth.ScopeRepoWrite, auth.ScopeOrgWrite}
)

// UT-11 (Spec 8.4 "GitHub map", 8.2 step 6): GET /user gives login and id;
// the headers carry the token of the caller and the API version.
func TestResolve(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, nil)
	u, err := e.g.Resolve(context.Background(), alice.Token)
	if err != nil || *u != (auth.PlatformUser{ID: 101, Login: "alice"}) {
		t.Fatalf("%+v %v", u, err)
	}
	reqs := e.fake.Requests()
	if len(reqs) != 1 || reqs[0].Path != "/user" || reqs[0].Auth != "user" || reqs[0].APIVersion != "2022-11-28" ||
		reqs[0].UserAgent != "plumbline/test" || reqs[0].Accept != "application/vnd.github+json" {
		t.Fatalf("requests %+v", reqs)
	}
	if got := counterValue(e.github.WithLabelValues(EndpointUser, "200")); got != 1 {
		t.Fatalf("github requests %v", got)
	}
}

// UT-11 (Spec 8.4 "Caches", U-54): the identity entry answers without a
// call for the rbac-identity lifetime; then GET /user runs again.
func TestIdentityCacheLifetime(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, func(o *Options) { o.Config.CacheTTL.RBACIdentity = 30 * time.Minute })
	ctx := context.Background()
	for range 3 {
		if _, err := e.g.Resolve(ctx, bob.Token); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.fake.UserCalls(bob.Token, "GET /user"); n != 1 {
		t.Fatalf("calls %d", n)
	}
	if e.cacheCount("identity", "miss") != 1 || e.cacheCount("identity", "hit") != 2 {
		t.Fatal("identity counts")
	}
	e.clock.add(29 * time.Minute)
	_, _ = e.g.Resolve(ctx, bob.Token)
	e.clock.add(time.Minute)
	_, _ = e.g.Resolve(ctx, bob.Token)
	if n := e.fake.UserCalls(bob.Token, "GET /user"); n != 2 {
		t.Fatalf("calls after the lifetime %d", n)
	}
}

// UT-11 (Spec 8.4 answer table): 401, 403 and 404 of GET /user give 401
// and a refused-token entry for 5 minutes (counted as identity); a token
// that GitHub does not know never reaches GitHub again in that time.
func TestRefusedTokenCache(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, nil)
	ctx := context.Background()
	for range 3 {
		if _, err := e.g.Resolve(ctx, "ghp_unknown"); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Fatalf("err %v", err)
		}
	}
	if n := e.fake.UserCallsTotal("ghp_unknown"); n != 0 { // the fake counts only known tokens
		t.Fatalf("calls %d", n)
	}
	if got := counterValue(e.github.WithLabelValues(EndpointUser, "401")); got != 1 {
		t.Fatalf("GET /user calls %v", got)
	}
	if e.cacheCount("identity", "hit") != 2 || e.cacheCount("identity", "miss") != 1 {
		t.Fatal("a refused-token lookup counts as identity (Spec 10.4.2)")
	}
	e.clock.add(RefusedTTL)
	_, _ = e.g.Resolve(ctx, "ghp_unknown")
	if got := counterValue(e.github.WithLabelValues(EndpointUser, "401")); got != 2 {
		t.Fatalf("after 5 minutes: %v", got)
	}
	for _, st := range []int{http.StatusForbidden, http.StatusNotFound} {
		e.fake.FailNext("GET /user", st)
		if _, err := e.g.Resolve(ctx, carol.Token); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Fatalf("%d: %v", st, err)
		}
		e.clock.add(RefusedTTL)
	}
}

// UT-11 (Spec 8.4 answer table, ADR-034): 429, 5xx, a rate-limit 403 and the
// timeout give UnavailableError with the Retry-After of GitHub, else 60 s;
// no cache keeps the answer.
func TestUnavailable(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, nil)
	e.g.timeout = 200 * time.Millisecond
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		f    fakegh.Failure
		want time.Duration
	}{
		{"429 with Retry-After", fakegh.Failure{Status: 429, Header: map[string]string{"Retry-After": "30"}}, 30 * time.Second},
		{"429 without Retry-After", fakegh.Failure{Status: 429}, 60 * time.Second},
		{"500", fakegh.Failure{Status: 500}, 60 * time.Second},
		{"502 with Retry-After", fakegh.Failure{Status: 502, Header: map[string]string{"Retry-After": "7"}}, 7 * time.Second},
		{"403 with Retry-After", fakegh.Failure{Status: 403, Header: map[string]string{"Retry-After": "90"}}, 90 * time.Second},
		{"403 with remaining 0", fakegh.Failure{Status: 403, Header: map[string]string{"X-RateLimit-Remaining": "0"}}, 60 * time.Second},
		{"timeout", fakegh.Failure{Delay: time.Second}, 60 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.fake.FailNextWith("GET /user", tc.f)
			_, err := e.g.Resolve(ctx, bob.Token)
			var ue *auth.UnavailableError
			if !errors.As(err, &ue) || ue.RetryAfter != tc.want {
				t.Fatalf("err %v", err)
			}
			if u, err := e.g.Resolve(ctx, bob.Token); err != nil || u.Login != "bob" {
				t.Fatalf("not answered from a cache: %v", err)
			}
			e.clock.add(2 * time.Hour) // drop the identity entry
		})
	}
	if got := counterValue(e.github.WithLabelValues(EndpointUser, codeError)); got != 1 {
		t.Fatalf("a call without an answer counts with code error: %v", got)
	}
	if strings.Contains(e.logs.String(), bob.Token) {
		t.Fatal("a log line holds the token")
	}
}

// UT-11 (Spec 8.4 "GitHub map"): the organization scope from the
// memberships; the repository scope from the permission call with the
// role_name map, triage and custom roles; org:write includes repo:write;
// RBAC never gives System.
func TestCheckGitHubMap(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, nil)
	ctx := context.Background()
	a := e.principal(t, alice, false, nil)
	b := e.principal(t, bob, false, nil)
	for _, tc := range []struct {
		name string
		p    *auth.Principal
		req  auth.Requirement
		ok   bool
	}{
		{"owner org:write", a, orgReq("coderpunch", auth.ScopeOrgWrite), true},
		{"owner org:read", a, orgReq("coderpunch", auth.ScopeOrgRead), true},
		{"member org:read", a, orgReq("other", auth.ScopeOrgRead), true},
		{"member not org:write", a, orgReq("other", auth.ScopeOrgWrite), false},
		{"no membership", a, orgReq("unknown", auth.ScopeOrgRead), false},
		{"names ignore case", a, orgReq("CoderPunch", auth.ScopeOrgWrite), true},
		{"owner repo write", a, repoReq("coderpunch", "app", writeOrOrgWrite...), true},
		{"owner repo without a grant: org:write", a, repoReq("coderpunch", "nogrant", writeOrOrgWrite...), true},
		{"write role", b, repoReq("coderpunch", "app", writeOrOrgWrite...), true},
		{"read role read", b, repoReq("coderpunch", "lib", readOrOrgWrite...), true},
		{"read role not write", b, repoReq("coderpunch", "lib", writeOrOrgWrite...), false},
		{"triage is repo:read", b, repoReq("coderpunch", "triage", readOrOrgWrite...), true},
		{"triage is not repo:write", b, repoReq("coderpunch", "triage", writeOrOrgWrite...), false},
		{"custom role from permission", b, repoReq("coderpunch", "custom", writeOrOrgWrite...), true},
		{"404 is none", b, repoReq("coderpunch", "secret", readOrOrgWrite...), false},
		{"member not org:write", b, orgReq("coderpunch", auth.ScopeOrgWrite), false},
		{"no System", a, auth.Requirement{System: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := e.authz.Check(ctx, tc.p, tc.req)
			if tc.ok && err != nil || !tc.ok && !errors.Is(err, auth.ErrForbidden) {
				t.Fatalf("err %v", err)
			}
		})
	}
}

// UT-11 (Spec 8.4, U-33): rbac.githubTriageScope: repo:write gives the
// OpenAPI rule for triage.
func TestTriageScopeSetting(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, func(o *Options) { o.Config.GitHubTriageScope = "repo:write" })
	b := e.principal(t, bob, false, nil)
	if err := e.authz.Check(context.Background(), b, repoReq("coderpunch", "triage", writeOrOrgWrite...)); err != nil {
		t.Fatal(err)
	}
}

// UT-11 (Spec 8.4 "Lookup method", critic addition C-1): the default is
// the EE call; GET /repos/{owner}/{repo} with the permissions object is the
// second method behind the release constant; both maps give the same
// scopes, also when the EE call refuses a caller without push access.
func TestLookupMethods(t *testing.T) {
	if LookupMethod != LookupCollaboratorPermission {
		t.Fatal("the default lookup must be the EE call until a record of SP-21 shows the refusal (Spec 8.4)")
	}
	for _, tc := range []struct {
		name      string
		lookup    Lookup
		needsPush bool
		route     string
		readOK    bool
	}{
		{"EE call", LookupCollaboratorPermission, false, "GET /repos/{owner}/{repo}/collaborators/{username}/permission", true},
		{"EE call refused without push", LookupCollaboratorPermission, true, "GET /repos/{owner}/{repo}/collaborators/{username}/permission", false},
		{"repo permissions", LookupRepoPermissions, true, "GET /repos/{owner}/{repo}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, fakegh.Config{CollaboratorPermissionNeedsPush: tc.needsPush}, nil)
			e.g.lookup = tc.lookup
			b := e.principal(t, bob, false, nil)
			ctx := context.Background()
			if err := e.authz.Check(ctx, b, repoReq("coderpunch", "app", writeOrOrgWrite...)); err != nil {
				t.Fatalf("write: %v", err)
			}
			err := e.authz.Check(ctx, b, repoReq("coderpunch", "lib", readOrOrgWrite...))
			if (err == nil) != tc.readOK {
				t.Fatalf("read: %v", err)
			}
			if n := e.fake.UserCalls(bob.Token, tc.route); n < 2 {
				t.Fatalf("calls of %s: %d", tc.route, n)
			}
			ep := EndpointCollaboratorPermission
			if tc.lookup == LookupRepoPermissions {
				ep = EndpointRepo
			}
			if got := counterValue(e.github.WithLabelValues(ep, "200")); got < 1 {
				t.Fatalf("endpoint label %s: %v", ep, got)
			}
		})
	}
}

// UT-11 (Spec 8.4, EE-172): a public repository gives repo:read to every
// caller with a valid token without a permission call; repo:write still
// needs the call.
func TestPublicRepository(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, func(o *Options) { o.Visibility = publicRepos{"coderpunch/open": true} })
	ctx := context.Background()
	b := e.principal(t, bob, false, nil)
	if err := e.authz.Check(ctx, b, repoReq("coderpunch", "open", readOrOrgWrite...)); err != nil {
		t.Fatal(err)
	}
	if n := e.fake.UserCallsTotal(bob.Token) - e.fake.UserCalls(bob.Token, "GET /user"); n != 0 {
		t.Fatalf("permission calls for a public repository: %d", n)
	}
	if err := e.authz.Check(ctx, b, repoReq("coderpunch", "open", writeOrOrgWrite...)); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("write: %v", err)
	}
}

// UT-11 (Spec 8.2 githubRoleBasedAccessControl): a fine-grained token has
// one resource owner; another owner gives none.
func TestFineGrainedOwner(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, nil)
	ctx := context.Background()
	c := e.principal(t, carol, false, nil)
	if err := e.authz.Check(ctx, c, orgReq("other", auth.ScopeOrgWrite)); err != nil {
		t.Fatal(err)
	}
	if err := e.authz.Check(ctx, c, orgReq("coderpunch", auth.ScopeOrgRead)); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("other owner org: %v", err)
	}
	if err := e.authz.Check(ctx, c, repoReq("coderpunch", "app", readOrOrgWrite...)); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("other owner repo: %v", err)
	}
}

// UT-11 (Spec 8.4 "Grants of each principal", Spec 8.2): the server secret,
// API keys and bypass users never call GitHub; RBAC off gives no platform
// scope; an allowlist user with RBAC on has System and the platform scopes
// (critic addition C-7), with RBAC off System only.
func TestGrantsOfEachPrincipal(t *testing.T) {
	ctx := context.Background()
	t.Run("static principals", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{}, nil)
		bypass := auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 102, Login: "bob"}, bob.Token, false,
			[]auth.Grant{{Scope: auth.ScopeOrgWrite, Org: auth.Any}})
		key := &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:x", Grants: []auth.Grant{{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "lib"}}}
		for _, p := range []*auth.Principal{auth.ServerSecretPrincipal(), bypass} {
			if err := e.authz.Check(ctx, p, repoReq("coderpunch", "anything", writeOrOrgWrite...)); err != nil {
				t.Fatalf("%v: %v", p, err)
			}
		}
		if err := e.authz.Check(ctx, key, repoReq("coderpunch", "lib", readOrOrgWrite...)); err != nil {
			t.Fatal(err)
		}
		if err := e.authz.Check(ctx, key, repoReq("coderpunch", "app", readOrOrgWrite...)); !errors.Is(err, auth.ErrForbidden) {
			t.Fatalf("key: %v", err)
		}
		if n := e.fake.UserCallsTotal(bob.Token); n != 0 {
			t.Fatalf("calls %d", n)
		}
	})
	t.Run("rbac off", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{}, func(o *Options) { o.Config.Enabled = false })
		a := e.principal(t, alice, true, nil) // allowlist user
		if err := e.authz.Check(ctx, a, orgReq("coderpunch", auth.ScopeOrgWrite)); !errors.Is(err, auth.ErrForbidden) {
			t.Fatalf("rbac off scope: %v", err)
		}
		if err := e.authz.Check(ctx, a, auth.Requirement{System: true}); err != nil {
			t.Fatalf("allowlist System: %v", err)
		}
		if n := e.fake.UserCallsTotal(alice.Token) - e.fake.UserCalls(alice.Token, "GET /user"); n != 0 {
			t.Fatalf("permission calls with RBAC off: %d", n)
		}
	})
	t.Run("allowlist user with rbac on", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{}, nil)
		a := e.principal(t, alice, true, nil)
		if err := e.authz.Check(ctx, a, auth.Requirement{System: true}); err != nil {
			t.Fatal(err)
		}
		if err := e.authz.Check(ctx, a, orgReq("coderpunch", auth.ScopeOrgWrite)); err != nil {
			t.Fatal(err)
		}
		if err := e.authz.Check(ctx, a, orgReq("other", auth.ScopeOrgWrite)); !errors.Is(err, auth.ErrForbidden) {
			t.Fatalf("System gives no RBAC scope: %v", err)
		}
	})
}

// UT-11 (Spec 8.4 "Caches"): a System operation uses an identity entry only
// if it is younger than the rbac lifetime, else GET /user runs again; a
// refused token then gets 401 and no identity entry stays; an unavailable
// GitHub gives UnavailableError and removes no identity entry.
func TestSystemIdentityFreshness(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, nil)
	ctx := context.Background()
	a := e.principal(t, alice, true, nil)
	sys := auth.Requirement{System: true}
	if err := e.authz.Check(ctx, a, sys); err != nil || e.fake.UserCalls(alice.Token, "GET /user") != 1 {
		t.Fatalf("fresh entry: %v", err)
	}
	e.clock.add(5 * time.Minute) // as old as the rbac lifetime: a new call
	if err := e.authz.Check(ctx, a, sys); err != nil || e.fake.UserCalls(alice.Token, "GET /user") != 2 {
		t.Fatalf("old entry: %v", err)
	}
	e.clock.add(5 * time.Minute)
	e.fake.FailNext("GET /user", http.StatusServiceUnavailable)
	var ue *auth.UnavailableError
	if err := e.authz.Check(ctx, a, sys); !errors.As(err, &ue) {
		t.Fatalf("unavailable: %v", err)
	}
	if _, ok := e.g.cache.get(cacheKey{ns: nsIdentity, sum: sha256.Sum256([]byte(alice.Token))}, e.clock.now()); !ok {
		t.Fatal("an unavailable GitHub must not remove the identity entry (Spec 8.4)")
	}
	revoked := alice
	revoked.Revoked = true
	e.fake.SetUser(revoked)
	if err := e.authz.Check(ctx, a, sys); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("revoked: %v", err)
	}
	if _, err := e.g.Resolve(ctx, alice.Token); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("resolve after the refusal: %v", err)
	}
}

// UT-11 (Spec 8.2 systemApiAllowedUser, Spec 8.4 UI user rules and
// "Caches"): the system flag came from the login of the principal; when
// the fresh identity check of a System operation sees the same id with
// another login (a renamed GitHub account), the operation gets 403, not
// 401 (the token stays valid).
func TestSystemIdentityRename(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, nil)
	ctx := context.Background()
	a := e.principal(t, alice, true, nil)
	sys := auth.Requirement{System: true}
	if err := e.authz.Check(ctx, a, sys); err != nil {
		t.Fatal(err)
	}
	renamed := alice
	renamed.Token = "ghp_alice-old"
	e.fake.SetUser(renamed)
	e.fake.AddUser(fakegh.User{ID: alice.ID, Login: "alice-new", Token: alice.Token, Orgs: alice.Orgs})
	e.clock.add(5 * time.Minute)
	if err := e.authz.Check(ctx, a, sys); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("System after a rename: %v", err)
	}
	if u, err := e.g.Resolve(ctx, alice.Token); err != nil || u.Login != "alice-new" {
		t.Fatalf("the identity entry is not renewed: %+v %v", u, err)
	}
}

// UT-11 (Spec 8.4 "Caches", U-54): each scope refresh calls GitHub with the
// token; a 401 there deletes the identity entry and the request gets 401;
// 403/404 give none and the cache keeps it; 429/5xx is not kept.
func TestScopeCache(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, nil)
	ctx := context.Background()
	b := e.principal(t, bob, false, nil)
	perm := "GET /repos/{owner}/{repo}/collaborators/{username}/permission"
	for range 3 {
		if err := e.authz.Check(ctx, b, repoReq("coderpunch", "app", writeOrOrgWrite...)); err != nil {
			t.Fatal(err)
		}
		_ = e.authz.Check(ctx, b, repoReq("coderpunch", "secret", readOrOrgWrite...))
	}
	if n := e.fake.UserCalls(bob.Token, perm); n != 2 {
		t.Fatalf("permission calls %d (404 must be cached as none)", n)
	}
	if n := e.fake.UserCalls(bob.Token, "GET /user/memberships/orgs"); n != 1 {
		t.Fatalf("membership calls %d", n)
	}
	if e.cacheCount("scope", "miss") != 3 || e.cacheCount("scope", "hit") != 6 {
		t.Fatalf("scope counts miss %v hit %v", e.cacheCount("scope", "miss"), e.cacheCount("scope", "hit"))
	}

	e.clock.add(5 * time.Minute)
	e.fake.FailNext(perm, http.StatusBadGateway)
	var ue *auth.UnavailableError
	if err := e.authz.Check(ctx, b, repoReq("coderpunch", "app", writeOrOrgWrite...)); !errors.As(err, &ue) {
		t.Fatalf("502: %v", err)
	}
	if err := e.authz.Check(ctx, b, repoReq("coderpunch", "app", writeOrOrgWrite...)); err != nil {
		t.Fatalf("after 502 (not cached): %v", err)
	}

	e.clock.add(5 * time.Minute)
	revoked := bob
	revoked.Revoked = true
	e.fake.SetUser(revoked)
	if err := e.authz.Check(ctx, b, repoReq("coderpunch", "app", writeOrOrgWrite...)); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("revoked token on a refresh: %v", err)
	}
	if _, ok := e.g.cache.get(cacheKey{ns: nsIdentity, sum: sha256.Sum256([]byte(bob.Token))}, e.clock.now()); ok {
		t.Fatal("a 401 on a refresh must delete the identity entry (U-54)")
	}
}

// UT-11 (Spec 8.4 "Caches", Spec 9.2 rbac.cacheTtl): a lifetime of 0s
// turns its cache off and is never replaced by the default. rbac: 0s makes
// each scope check call GitHub, so a removed permission takes effect at
// once, and each System operation of an allowlist user calls GET /user
// again (the entry must be younger than the rbac lifetime). rbacIdentity:
// 0s makes each resolution call GET /user. No entry of a 0s namespace stays
// in the cache.
func TestZeroLifetimeTurnsCacheOff(t *testing.T) {
	ctx := context.Background()
	perm := "GET /repos/{owner}/{repo}/collaborators/{username}/permission"
	t.Run("rbac 0s", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{}, func(o *Options) { o.Config.CacheTTL.RBAC = 0 })
		b := e.principal(t, bob, false, nil)
		for range 2 {
			if err := e.authz.Check(ctx, b, repoReq("coderpunch", "app", writeOrOrgWrite...)); err != nil {
				t.Fatal(err)
			}
			_ = e.authz.Check(ctx, b, orgReq("coderpunch", auth.ScopeOrgRead))
		}
		if n := e.fake.UserCalls(bob.Token, perm); n != 2 {
			t.Fatalf("permission calls %d, want one for each check", n)
		}
		if n := e.fake.UserCalls(bob.Token, "GET /user/memberships/orgs"); n != 2 {
			t.Fatalf("membership calls %d, want one for each check", n)
		}
		if e.cacheCount("scope", "hit") != 0 {
			t.Fatal("a scope check was answered from the cache")
		}
		lost := bob
		lost.Repos = map[string]fakegh.RepoAccess{"coderpunch/app": {RoleName: "read"}}
		e.fake.SetUser(lost) // the clock does not move
		if err := e.authz.Check(ctx, b, repoReq("coderpunch", "app", writeOrOrgWrite...)); !errors.Is(err, auth.ErrForbidden) {
			t.Fatalf("a removed permission must take effect at once: %v", err)
		}

		a := e.principal(t, alice, true, nil)
		sys := auth.Requirement{System: true}
		for i := range 2 {
			if err := e.authz.Check(ctx, a, sys); err != nil {
				t.Fatal(err)
			}
			if n := e.fake.UserCalls(alice.Token, "GET /user"); n != i+2 {
				t.Fatalf("System check %d: GET /user calls %d", i, n)
			}
		}
		revoked := alice
		revoked.Revoked = true
		e.fake.SetUser(revoked)
		if err := e.authz.Check(ctx, a, sys); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Fatalf("a revoked token must lose System at once: %v", err)
		}
		for _, k := range e.g.cache.keys() {
			if k.ns == nsScope {
				t.Fatalf("a scope entry stayed: %+v", k)
			}
		}
	})
	t.Run("rbacIdentity 0s", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{}, func(o *Options) { o.Config.CacheTTL.RBACIdentity = 0 })
		for range 3 {
			if _, err := e.g.Resolve(ctx, bob.Token); err != nil {
				t.Fatal(err)
			}
		}
		if n := e.fake.UserCalls(bob.Token, "GET /user"); n != 3 {
			t.Fatalf("GET /user calls %d, want one for each resolution", n)
		}
		if e.cacheCount("identity", "hit") != 0 || e.g.cache.len() != 0 {
			t.Fatalf("identity hits %v, entries %d", e.cacheCount("identity", "hit"), e.g.cache.len())
		}
	})
}

// UT-11 (U-54): the cache key is the SHA-256 of the token; no key holds the
// token; cacheMaxEntries bounds the entries (LRU).
func TestCacheKeysAndBound(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, func(o *Options) { o.Config.CacheMaxEntries = 3 })
	ctx := context.Background()
	b := e.principal(t, bob, false, nil)
	for _, r := range []string{"app", "lib", "triage", "custom"} {
		_ = e.authz.Check(ctx, b, repoReq("coderpunch", r, readOrOrgWrite...))
	}
	if n := e.g.cache.len(); n != 3 {
		t.Fatalf("entries %d, want the bound 3", n)
	}
	sum := sha256.Sum256([]byte(bob.Token))
	for _, k := range e.g.cache.keys() {
		if k.sum != sum || strings.Contains(k.obj, bob.Token) || strings.Contains(k.obj, "ghp_") {
			t.Fatalf("key %+v", k)
		}
	}
	// The least recently used entry went first: app is no longer cached.
	if _, ok := e.g.cache.get(cacheKey{ns: nsScope, sum: sum, obj: "r:coderpunch/app"}, e.clock.now()); ok {
		t.Fatal("the LRU kept the oldest entry")
	}
	if _, ok := e.g.cache.get(cacheKey{ns: nsScope, sum: sum, obj: "r:coderpunch/custom"}, e.clock.now()); !ok {
		t.Fatal("the newest entry is missing")
	}
}

// UT-11 (Spec 8.4 "List filters", U-34): the filters keep the order, leave
// out names without a scope, follow the Link header of the memberships,
// keep every repository with org:write, and fail the whole list when one
// lookup gets no answer.
func TestFilters(t *testing.T) {
	ctx := context.Background()
	t.Run("orgs with pagination", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{MembershipPageSize: 1}, nil)
		a := e.principal(t, alice, false, nil)
		got, err := e.authz.FilterOrgs(ctx, a, []auth.Scope{auth.ScopeOrgRead}, []string{"unknown", "other", "coderpunch"})
		if err != nil || !slices.Equal(got, []string{"other", "coderpunch"}) {
			t.Fatalf("%v %v", got, err)
		}
		got, err = e.authz.FilterOrgs(ctx, a, []auth.Scope{auth.ScopeOrgWrite}, []string{"unknown", "other", "coderpunch"})
		if err != nil || !slices.Equal(got, []string{"coderpunch"}) {
			t.Fatalf("%v %v", got, err)
		}
		if n := e.fake.UserCalls(alice.Token, "GET /user/memberships/orgs"); n != 2 {
			t.Fatalf("pages %d, want 2 (one list for all orgs)", n)
		}
	})
	t.Run("at most 10 pages", func(t *testing.T) {
		many := fakegh.User{ID: 200, Login: "many", Token: "ghp_many", Orgs: map[string]string{}}
		var names []string
		for i := range 12 {
			o := "org" + string(rune('a'+i))
			many.Orgs[o] = "member"
			names = append(names, o)
		}
		e := newEnv(t, fakegh.Config{MembershipPageSize: 1, Users: []fakegh.User{many}}, nil)
		p := e.principal(t, many, false, nil)
		got, err := e.authz.FilterOrgs(ctx, p, []auth.Scope{auth.ScopeOrgRead}, names)
		if err != nil || len(got) != 10 || got[9] != "orgj" {
			t.Fatalf("%v %v", got, err)
		}
		if n := e.fake.UserCalls(many.Token, "GET /user/memberships/orgs"); n != 10 {
			t.Fatalf("pages %d", n)
		}
		if c := strings.Count(e.logs.String(), "more pages than the limit"); c != 1 {
			t.Fatalf("warnings %d", c)
		}
	})
	t.Run("repos with org:write", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{}, nil)
		a := e.principal(t, alice, false, nil)
		repos := []string{"x", "y", "z"}
		got, err := e.authz.FilterRepos(ctx, a, readOrOrgWrite, "coderpunch", repos)
		if err != nil || !slices.Equal(got, repos) {
			t.Fatalf("%v %v", got, err)
		}
		if n := e.fake.UserCalls(alice.Token, "GET /repos/{owner}/{repo}/collaborators/{username}/permission"); n != 0 {
			t.Fatalf("permission calls %d", n)
		}
	})
	t.Run("repos of a member", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{}, nil)
		b := e.principal(t, bob, false, nil)
		got, err := e.authz.FilterRepos(ctx, b, readOrOrgWrite, "coderpunch", []string{"secret", "lib", "app", "triage"})
		if err != nil || !slices.Equal(got, []string{"lib", "app", "triage"}) {
			t.Fatalf("%v %v", got, err)
		}
	})
	t.Run("one failure fails the list", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{}, nil)
		b := e.principal(t, bob, false, nil)
		perm := "GET /repos/{owner}/{repo}/collaborators/{username}/permission"
		e.fake.FailNextWith(perm, fakegh.Failure{Delay: time.Millisecond}, fakegh.Failure{Status: 503})
		got, err := e.authz.FilterRepos(ctx, b, readOrOrgWrite, "coderpunch", []string{"lib", "app", "triage"})
		var ue *auth.UnavailableError
		if !errors.As(err, &ue) || got != nil {
			t.Fatalf("%v %v", got, err)
		}
		e.fake.FailNext("GET /user/memberships/orgs", 500)
		e.clock.add(5 * time.Minute)
		if got, err := e.authz.FilterOrgs(ctx, b, []auth.Scope{auth.ScopeOrgRead}, []string{"coderpunch"}); !errors.As(err, &ue) || got != nil {
			t.Fatalf("orgs %v %v", got, err)
		}
	})
	t.Run("static and nil principals", func(t *testing.T) {
		e := newEnv(t, fakegh.Config{}, nil)
		key := &auth.Principal{Kind: auth.KindAPIKey, Grants: []auth.Grant{{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "b"}}}
		got, err := e.authz.FilterRepos(ctx, key, readOrOrgWrite, "coderpunch", []string{"a", "b"})
		if err != nil || !slices.Equal(got, []string{"b"}) {
			t.Fatalf("%v %v", got, err)
		}
		got, err = e.authz.FilterOrgs(ctx, nil, []auth.Scope{auth.ScopeOrgRead}, []string{"a"})
		if err != nil || len(got) != 0 {
			t.Fatalf("%v %v", got, err)
		}
	})
}

// UT-11 (Spec 4.1.2, UT-23): the calls work below the GHES path /api/v3,
// and a Link header to another host is not followed (the token stays on
// the API host).
func TestGHESPrefixAndLinkHost(t *testing.T) {
	e := newEnv(t, fakegh.Config{Prefix: "/api/v3", MembershipPageSize: 1}, nil)
	a := e.principal(t, alice, false, nil)
	if err := e.authz.Check(context.Background(), a, orgReq("other", auth.ScopeOrgRead)); err != nil {
		t.Fatal(err)
	}
	for _, r := range e.fake.Requests() {
		if r.Auth != "user" {
			t.Fatalf("request %+v", r)
		}
	}
	if got := e.g.nextPage(`<https://evil.example/user/memberships/orgs?page=2>; rel="next"`); got != nil {
		t.Fatalf("followed %v", got)
	}
}

// Spec 8.2 "Order of the checks" with the GitHub resolver: ghs_ and step 5
// make no call; a refused token gets 401 and is not called again within 5
// minutes; an allowlist user gets System; a bypass user gets org:write@*
// only with RBAC on; an unavailable GitHub gives UnavailableError (Q-17).
func TestChainWithGitHub(t *testing.T) {
	ctx := context.Background()
	authn := func(c *auth.Chain, token string) (*auth.Principal, error) {
		r, _ := http.NewRequest(http.MethodGet, "http://plumbline/api/v1/orgs", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return c.AuthenticateAPI(ctx, r)
	}
	e := newEnv(t, fakegh.Config{}, nil)
	c := &auth.Chain{Platform: e.g, RBAC: config.RBAC{Enabled: true, SystemAllowedUsers: []string{"alice"}, BypassUsers: []string{"bob"}}}
	if _, err := authn(c, "ghs_installation"); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatal(err)
	}
	a, err := authn(c, alice.Token)
	if err != nil || !a.System || a.Subject != "github:101" || a.ActorKind != "github" || len(a.Grants) != 0 {
		t.Fatalf("allowlist %+v %v", a, err)
	}
	if err := e.authz.Check(ctx, a, auth.Requirement{System: true}); err != nil {
		t.Fatalf("allowlist System: %v", err)
	}
	b, err := authn(c, bob.Token)
	if err != nil || b.System || len(b.Grants) != 1 || b.Grants[0] != (auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any}) {
		t.Fatalf("bypass %+v %v", b, err)
	}
	for range 2 {
		if _, err := authn(c, "ghp_nobody"); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Fatal(err)
		}
	}
	if got := counterValue(e.github.WithLabelValues(EndpointUser, "401")); got != 1 {
		t.Fatalf("GET /user 401 calls %v", got)
	}
	e.fake.FailNext("GET /user", http.StatusTooManyRequests)
	var ue *auth.UnavailableError
	if _, err := authn(c, carol.Token); !errors.As(err, &ue) {
		t.Fatalf("unavailable: %v", err)
	}

	off := newEnv(t, fakegh.Config{}, func(o *Options) { o.Config.Enabled = false })
	c = &auth.Chain{Platform: off.g, RBAC: config.RBAC{}}
	if _, err := authn(c, alice.Token); !errors.Is(err, auth.ErrUnauthenticated) || len(off.fake.Requests()) != 0 {
		t.Fatalf("step 5: %v, %d calls", err, len(off.fake.Requests()))
	}
	c = &auth.Chain{Platform: off.g, RBAC: config.RBAC{BypassUsers: []string{"bob"}}}
	b, err = authn(c, bob.Token)
	if err != nil || len(b.Grants) != 0 {
		t.Fatalf("bypass with RBAC off: %+v %v", b, err)
	}
	if err := off.authz.Check(ctx, b, repoReq("coderpunch", "app", writeOrOrgWrite...)); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("bypass with RBAC off must get 403 (ADR-034): %v", err)
	}
}
