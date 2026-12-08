package e2e

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/roles"
	ghfake "github.com/coderpunch/plumbline/internal/testfake/github"
)

// The platform users of IT-22. Each token is distinct and long, so the
// call counts of the fake (by the SHA-256 of the token) and the leak scan
// of IT-10 find each one.
const (
	it22Admin      = "it22-admin"  // rbac.systemAllowedUsers
	it22Bypass     = "it22-bypass" // rbac.bypassUsers
	it22AdminTok   = "ghp_it22Admin0000000000000000000000000000"
	it22BypassTok  = "ghp_it22Bypass000000000000000000000000000"
	it22ReaderTok  = "ghp_it22Reader000000000000000000000000000"
	it22FineTok    = "github_pat_it22FineGrained000000000000000000000000000000"
	it22ForeignTok = "github_pat_it22Foreign000000000000000000000000000000000"
	it22RevokedTok = "ghp_it22Revoked00000000000000000000000000"
	it22UnknownTok = "ghp_it22Unknown00000000000000000000000000"
	it22ServerTok  = "ghs_it22Installation0000000000000000000000"
)

// it22YAML turns on every API switch and RBAC with one allowlist user and
// one bypass user (Spec 8.4, Spec 9.2).
const it22YAML = `api:
  enabled: true
  enableSystem: true
  enableJobs: true
  enableReporting: true
  enableExtension: true
rbac:
  enabled: true
  systemAllowedUsers: [` + it22Admin + `]
  bypassUsers: [` + it22Bypass + `]
`

// it22Users are the users of the fake GitHub: the allowlist user with read
// on coderpunch/app (with RBAC its own platform scope, M3 C-7), the bypass
// user without repository access, a classic token with read on
// coderpunch/app, a fine-grained token of the owner coderpunch with write
// on coderpunch/app, a fine-grained token of another owner (GitHub answers
// 404 for coderpunch/app, Spec 8.2), and a revoked token.
func it22Users() []ghfake.User {
	return []ghfake.User{
		{ID: 2201, Login: it22Admin, Token: it22AdminTok,
			Repos: map[string]ghfake.RepoAccess{repoApp: {RoleName: "read"}}},
		{ID: 2202, Login: it22Bypass, Token: it22BypassTok},
		{ID: 2203, Login: "it22-reader", Token: it22ReaderTok,
			Repos: map[string]ghfake.RepoAccess{repoApp: {RoleName: "read"}}},
		{ID: 2204, Login: "it22-fine", Token: it22FineTok, Kind: ghfake.TokenFineGrained, Owner: org,
			Repos: map[string]ghfake.RepoAccess{repoApp: {RoleName: "write"}}},
		{ID: 2205, Login: "it22-foreign", Token: it22ForeignTok, Kind: ghfake.TokenFineGrained, Owner: "elsewhere",
			Repos: map[string]ghfake.RepoAccess{repoApp: {RoleName: "read"}}},
		{ID: 2206, Login: "it22-revoked", Token: it22RevokedTok, Revoked: true},
	}
}

// it22Fleet starts the controller (App Sync stores the repositories) and
// the api replicas: api-0 and api-1 with the configuration file, api-off
// with rbac.enabled false and the two lists, api-none with RBAC off and
// both lists empty (Spec 8.2 step 5).
func it22Fleet(t *testing.T) (f *fleet, api0, api1, apiOff, apiNone *running) {
	f = newFleet(t, fleetOptions{YAML: it22YAML})
	for _, u := range it22Users() {
		f.gh.AddUser(u)
	}
	f.start("controller-0", config.RoleController, nil)
	eventually(t, 30*time.Second, "App Sync stores the repositories", func() bool {
		return f.count(`SELECT count(*) FROM plumbline.repo WHERE state = 'installed'`) == 2
	})
	api0 = f.start("api-0", config.RoleAPI, nil)
	api1 = f.start("api-1", config.RoleAPI, nil)
	apiOff = f.start("api-off", config.RoleAPI, func(d *roles.Deps) { d.Config.RBAC.Enabled = false })
	apiNone = f.start("api-none", config.RoleAPI, func(d *roles.Deps) {
		d.Config.RBAC.Enabled = false
		d.Config.RBAC.SystemAllowedUsers, d.Config.RBAC.BypassUsers = nil, nil
	})
	return f, api0, api1, apiOff, apiNone
}

// it22Case is one call and its expected status.
type it22Case struct {
	name, method, path, body, auth string
	want                           int
}

func runIT22(t *testing.T, api *running, cases []it22Case) {
	t.Helper()
	for _, c := range cases {
		if got, b := apiCall(t, api, c.method, c.path, c.body, c.auth); got != c.want {
			t.Errorf("%s %s: %s %s: %d, want %d: %s", api.name, c.name, c.method, c.path, got, c.want, b)
		}
	}
}

// wrongSecret changes the last character of a key.
func wrongSecret(key string) string {
	last := byte('A')
	if key[len(key)-1] == last {
		last = 'B'
	}
	return key[:len(key)-1] + string(last)
}

const (
	pathStatus  = "/system/v1/status"
	pathApp     = "/api/v1/repos/" + repoApp
	pathLib     = "/api/v1/repos/" + repoLib
	pathAppRun  = "/api/v1/repos/" + repoApp + "/-/jobs/run"
	pathOrg     = "/api/v1/orgs/" + org
	pathAPIKeys = "/plumbline/v1/api-keys"
	pathPools   = "/plumbline/v1/pools"
)

// TestRBACWithFakeGitHub is IT-22 (Spec 8.2, Spec 8.3, Spec 8.4;
// FR-AUTH-003, FR-AUTH-004, FR-AUTH-005, FR-AUTH-009, FR-AUTH-013): the
// API with GitHub fine-grained, classic, invalid, revoked and installation
// tokens; the allowlist (System, and with RBAC its own platform scopes,
// C-7), the bypass users (org:write on every item, without System), the
// switch rbac.enabled, and the Plumbline API keys: created with the server
// secret, used, expired and revoked on two replicas of one database. The
// GitHub call counts show the caches and that ghs_ tokens and the switch
// off (with both lists empty) make no call.
func TestRBACWithFakeGitHub(t *testing.T) {
	t.Parallel()
	f, api0, api1, apiOff, apiNone := it22Fleet(t)
	b := func(tok string) string { return "Bearer " + tok }

	// RBAC on (FR-AUTH-003, FR-AUTH-004, FR-AUTH-009).
	on := []it22Case{
		{"server secret", "GET", pathStatus, "", systemAuth, 200},
		{"server secret repo", "GET", pathApp, "", systemAuth, 200},
		{"allowlist System", "GET", pathStatus, "", b(it22AdminTok), 200},
		// M3 C-7, Spec 8.4 grants table: with rbac.enabled an allowlist
		// user also gets its own platform scopes.
		{"allowlist own platform scope", "GET", pathApp, "", b(it22AdminTok), 200},
		{"allowlist no scope on lib", "GET", pathLib, "", b(it22AdminTok), 403},
		{"allowlist cannot create a key (C-6)", "POST", pathAPIKeys, `{"name":"by-admin","scopes":["system"]}`, b(it22AdminTok), 403},
		{"allowlist gets no extension System row (C-6)", "GET", pathPools, "", b(it22AdminTok), 403},
		{"bypass has no System", "GET", pathStatus, "", b(it22BypassTok), 403},
		{"bypass repo app", "GET", pathApp, "", b(it22BypassTok), 200},
		{"bypass repo lib", "GET", pathLib, "", b(it22BypassTok), 200},
		{"bypass org", "GET", pathOrg, "", b(it22BypassTok), 200},
		{"classic read", "GET", pathApp, "", b(it22ReaderTok), 200},
		{"classic read again (cache)", "GET", pathApp, "", b(it22ReaderTok), 200},
		{"classic no access", "GET", pathLib, "", b(it22ReaderTok), 403},
		{"classic read cannot enqueue", "POST", pathAppRun, `{}`, b(it22ReaderTok), 403},
		{"classic no System", "GET", pathStatus, "", b(it22ReaderTok), 403},
		{"fine-grained write", "GET", pathApp, "", b(it22FineTok), 200},
		{"fine-grained of another owner", "GET", pathApp, "", b(it22ForeignTok), 403},
		{"invalid token", "GET", pathApp, "", b(it22UnknownTok), 401},
		{"revoked token", "GET", pathApp, "", b(it22RevokedTok), 401},
		{"installation token", "GET", pathApp, "", b(it22ServerTok), 401},
		{"empty token", "GET", pathApp, "", "Bearer ", 401},
	}
	runIT22(t, api0, on)

	// The identity cache and the scope cache of api-0: one GET /user and one
	// permission call for the two reads of the classic token (Spec 8.4
	// "Caches"); the bypass user needs no scope call; the installation token
	// makes no call (Spec 8.2 step 4).
	perm := "GET /repos/{owner}/{repo}/collaborators/{username}/permission"
	for _, c := range []struct {
		name, token, route string
		want               int
	}{
		{"classic GET /user", it22ReaderTok, "GET /user", 1},
		{"classic permission", it22ReaderTok, perm, 2}, // app (cached for the second read) and lib
		{"bypass GET /user", it22BypassTok, "GET /user", 1},
		{"bypass permission", it22BypassTok, perm, 0},
		{"allowlist GET /user", it22AdminTok, "GET /user", 1},
		{"allowlist permission", it22AdminTok, perm, 2}, // app and lib: platform RBAC is consulted (C-7)
	} {
		if got := f.gh.UserCalls(c.token, c.route); got != c.want {
			t.Errorf("%s: %d calls, want %d", c.name, got, c.want)
		}
	}
	if n := f.gh.UserCallsTotal(it22ServerTok); n != 0 {
		t.Errorf("the installation token made %d GitHub calls", n)
	}

	// RBAC off (FR-AUTH-005): the allowlist keeps System; the bypass list
	// and the platform scopes give nothing; only the identity is read. The
	// allowlist user gets 403 on the repository it reads with RBAC on: the
	// two answers differ by the switch alone (M3 C-7).
	readerBefore := f.gh.UserCallsTotal(it22ReaderTok)
	adminPermBefore := f.gh.UserCalls(it22AdminTok, perm)
	runIT22(t, apiOff, []it22Case{
		{"allowlist System", "GET", pathStatus, "", b(it22AdminTok), 200},
		{"allowlist no repo", "GET", pathApp, "", b(it22AdminTok), 403},
		{"bypass without RBAC", "GET", pathApp, "", b(it22BypassTok), 403},
		{"classic without RBAC", "GET", pathApp, "", b(it22ReaderTok), 403},
		{"classic without RBAC again", "GET", pathApp, "", b(it22ReaderTok), 403},
		{"server secret", "GET", pathApp, "", systemAuth, 200},
	})
	if got := f.gh.UserCallsTotal(it22ReaderTok) - readerBefore; got != 1 {
		t.Errorf("RBAC off: the classic token made %d GitHub calls, want the one GET /user", got)
	}
	if got := f.gh.UserCalls(it22AdminTok, perm) - adminPermBefore; got != 0 {
		t.Errorf("RBAC off: the allowlist token made %d permission calls, want 0", got)
	}
	// RBAC off and both lists empty: a platform token gets 401 without a
	// GitHub call (Spec 8.2 step 5).
	before := f.gh.UserCallsTotal(it22AdminTok) + f.gh.UserCallsTotal(it22ReaderTok)
	runIT22(t, apiNone, []it22Case{
		{"allowlist token", "GET", pathStatus, "", b(it22AdminTok), 401},
		{"classic token", "GET", pathApp, "", b(it22ReaderTok), 401},
		{"server secret", "GET", pathStatus, "", systemAuth, 200},
	})
	if after := f.gh.UserCallsTotal(it22AdminTok) + f.gh.UserCallsTotal(it22ReaderTok); after != before {
		t.Errorf("RBAC off with empty lists made %d GitHub calls", after-before)
	}

	// The Plumbline API keys (FR-AUTH-013, Spec 8.3): created with the
	// server secret on api-0, used on api-1, then expired and revoked.
	create := func(name, scopes string) (id, full string) {
		t.Helper()
		code, body := apiCall(t, api0, "POST", pathAPIKeys, `{"name":"`+name+`","scopes":`+scopes+`,"expiresIn":"1h"}`, systemAuth)
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", name, code, body)
		}
		var k struct{ ID, Secret string }
		if err := json.Unmarshal(body, &k); err != nil || k.ID == "" || k.Secret == "" {
			t.Fatalf("create %s: %s", name, body)
		}
		return k.ID, k.Secret
	}
	readID, readKey := create("it22-read", `["repo:read@`+repoApp+`"]`)
	sysID, sysKey := create("it22-system", `["system"]`)
	for _, api := range []*running{api0, api1, apiOff} {
		runIT22(t, api, []it22Case{
			{"read key", "GET", pathApp, "", b(readKey), 200},
			{"read key other repo", "GET", pathLib, "", b(readKey), 403},
			{"read key no System", "GET", pathStatus, "", b(readKey), 403},
			{"system key", "GET", pathStatus, "", b(sysKey), 200},
			{"wrong secret", "GET", pathStatus, "", b(wrongSecret(sysKey)), 401},
		})
	}
	// A system key cannot create a key with a scope it does not hold.
	runIT22(t, api1, []it22Case{
		{"system key creates org:write", "POST", pathAPIKeys, `{"name":"wider","scopes":["org:write@*"]}`, b(sysKey), 403},
	})
	// Revoke on api-0: the key fails on both replicas at once.
	runIT22(t, api0, []it22Case{{"revoke", "DELETE", pathAPIKeys + "/" + sysID, "", systemAuth, 204}})
	for _, api := range []*running{api0, api1} {
		runIT22(t, api, []it22Case{{"revoked key", "GET", pathStatus, "", b(sysKey), 401}})
	}
	// Expiry: the read key fails on both replicas after expires_at.
	f.exec(`UPDATE plumbline.api_key SET expires_at = now() - interval '1 minute' WHERE id = $1`, readID)
	for _, api := range []*running{api0, api1} {
		runIT22(t, api, []it22Case{{"expired key", "GET", pathApp, "", b(readKey), 401}})
	}
	// Spec 8.3: the audit rows of the key operations, and no secret in them.
	if n := f.count(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'api-key.create' AND result = 'ok'`); n != 2 {
		t.Errorf("%d ok rows api-key.create, want 2", n)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'api-key.revoke' AND result = 'ok' AND target = $1`, "api-key:"+sysID); n != 1 {
		t.Errorf("%d ok rows api-key.revoke, want 1", n)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.audit_log WHERE action = 'api-key.create' AND result = 'denied'`); n < 2 {
		t.Errorf("%d denied rows api-key.create, want 2 (allowlist user, narrower key)", n)
	}
	if n := f.count(`SELECT count(*) FROM plumbline.audit_log WHERE details::text LIKE '%' || $1 || '%' OR details::text LIKE '%' || $2 || '%'`,
		readKey[len(readKey)-43:], sysKey[len(sysKey)-43:]); n != 0 {
		t.Errorf("%d audit rows hold a key secret", n)
	}
}
