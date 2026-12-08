package restapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/apikey"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// fullKeyRe is the format of Spec 8.3: plb_<16 hex>_<43 base64url>.
var fullKeyRe = regexp.MustCompile(`^plb_([0-9a-f]{16})_([A-Za-z0-9_-]{43})$`)

// Spec 7.4 "API keys", Spec 8.3 "Format and storage" and "Audit
// catalogue": the create answers 201 with the ApiKey fields and secret
// (the full key, only here); the scopes lose their duplicates and keep the
// order; expiresAt is the create time plus expiresIn; the row holds only
// the SHA-256 of the secret; one ok row api-key.create with the target
// api-key:<id> and the details name, scopes and expiresAt. The new key
// passes the key check. Both modes give the same answer (the extension API
// is always strict).
func TestCreateAPIKey(t *testing.T) {
	e := newEnv(t)
	for _, mode := range []string{"strict", "ee"} {
		h := g5Handler(e, mode, nil, nil)
		w := do(h, "POST", "/plumbline/v1/api-keys",
			`{"name": "dashboard reader", "scopes": ["org:read@coderpunch", "repo:write@coderpunch/h3xinfra", "org:read@coderpunch"], "expiresIn": "1h30m"}`,
			authBearer)
		if w.Code != 201 || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatalf("%s: %d %s", mode, w.Code, w.Body.String())
		}
		checkContract(t, opCreateAPIKey, w)
		var raw map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		want := []string{"createdAt", "createdBy", "expiresAt", "id", "lastUsedAt", "name", "revokedAt", "scopes", "secret"}
		if len(raw) != len(want) {
			t.Fatalf("%s: fields %v, want %v", mode, raw, want)
		}
		for _, k := range want {
			if _, ok := raw[k]; !ok {
				t.Fatalf("%s: field %s missing: %v", mode, k, raw)
			}
		}
		b := decode[APIKeyCreatedBody](t, w)
		m := fullKeyRe.FindStringSubmatch(b.Secret)
		if m == nil || m[1] != b.ID {
			t.Fatalf("%s: secret %q does not have the form plb_<id>_<secret> of id %q", mode, b.Secret, b.ID)
		}
		if b.Name != "dashboard reader" || strings.Join(b.Scopes, ",") != "org:read@coderpunch,repo:write@coderpunch/h3xinfra" ||
			b.CreatedBy != "server-secret" || b.CreatedAt != "2026-12-05T10:00:00.000Z" ||
			b.ExpiresAt != "2026-12-05T11:30:00.000Z" || b.LastUsedAt != nil || b.RevokedAt != nil {
			t.Fatalf("%s: body %+v", mode, b)
		}
		var hash []byte
		var scopes []string
		if err := e.Admin.QueryRow(context.Background(), `SELECT secret_hash, scopes FROM plumbline.api_key WHERE id = $1`,
			b.ID).Scan(&hash, &scopes); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(m[2]))
		if string(hash) != string(sum[:]) || len(scopes) != 2 {
			t.Fatalf("%s: stored hash or scopes wrong: %v", mode, scopes)
		}
		store := &apikey.Store{Pool: e.API, Now: func() time.Time { return g5Now }}
		p, err := store.CheckKey(context.Background(), m[1], m[2])
		if err != nil || p.Subject != "api-key:"+b.ID || len(p.Grants) != 2 {
			t.Fatalf("%s: the new key fails the check: %v %+v", mode, err, p)
		}
		rows := g5Audits(t, e, "api-key.create")
		a := rows[len(rows)-1]
		if a.Actor != "server-secret" || a.ActorKind != "server-secret" || a.Result != "ok" || strOf(a.Target) != "api-key:"+b.ID ||
			!equalJSON(a.Details, map[string]any{"name": "dashboard reader",
				"scopes":    []any{"org:read@coderpunch", "repo:write@coderpunch/h3xinfra"},
				"expiresAt": "2026-12-05T11:30:00.000Z"}) {
			t.Fatalf("%s: audit row %+v target %s", mode, a, strOf(a.Target))
		}
		if strings.Contains(w.Body.String(), "secret_hash") || strings.Contains(a.Details["name"].(string), "plb_") {
			t.Fatalf("%s: a hash or a secret leaked", mode)
		}
	}
}

// APIKeyCreatedBody decodes the 201 body with the timestamps as strings.
type APIKeyCreatedBody struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Scopes     []string `json:"scopes"`
	CreatedBy  string   `json:"createdBy"`
	CreatedAt  string   `json:"createdAt"`
	ExpiresAt  string   `json:"expiresAt"`
	LastUsedAt *string  `json:"lastUsedAt"`
	RevokedAt  *string  `json:"revokedAt"`
	Secret     string   `json:"secret"`
}

// Spec 7.4 and Spec 8.3 "Lifetime and management": without expiresIn the
// lifetime is api.keys.defaultLifetime; each positive duration up to
// api.keys.maxLifetime is valid (M3 critic addition C-4: also below one
// minute); a name of exactly 100 code points is valid.
func TestCreateAPIKeyLifetimeAndName(t *testing.T) {
	e := newEnv(t)
	cfg := testConfig("strict")
	cfg.API.Keys.DefaultLifetime = 48 * time.Hour
	cfg.API.Keys.MaxLifetime = 72 * time.Hour
	h := g5Handler(e, "strict", cfg, nil)
	for _, tc := range []struct{ name, body, expires string }{
		{"default lifetime", `{"name": "a", "scopes": ["system"]}`, "2026-12-07T10:00:00.000Z"},
		{"the maximum", `{"name": "a", "scopes": ["system"], "expiresIn": "72h"}`, "2026-12-08T10:00:00.000Z"},
		{"one second", `{"name": "a", "scopes": ["system"], "expiresIn": "1s"}`, "2026-12-05T10:00:01.000Z"},
		{"100 code points", `{"name": "` + strings.Repeat("ä", 100) + `", "scopes": ["org:write@*"]}`, "2026-12-07T10:00:00.000Z"},
	} {
		w := do(h, "POST", "/plumbline/v1/api-keys", tc.body, authBearer)
		if w.Code != 201 {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
		if b := decode[APIKeyCreatedBody](t, w); b.ExpiresAt != tc.expires {
			t.Errorf("%s: expiresAt %s, want %s", tc.name, b.ExpiresAt, tc.expires)
		}
	}
}

// Spec 7.4 create checks and Spec 8.3 "Audit catalogue": each body that
// fails a check gets 400 invalid-body, stores no key and writes one failed
// row with the code and the target NULL.
func TestCreateAPIKeyInvalidBody(t *testing.T) {
	e := newEnv(t)
	h := g5Handler(e, "strict", nil, nil)
	for _, tc := range []struct{ name, body string }{
		{"not JSON", `{"name": `},
		{"not an object", `["a"]`},
		{"null", `null`},
		{"unknown field", `{"name": "a", "scopes": ["system"], "owner": "x"}`},
		{"field case", `{"Name": "a", "scopes": ["system"]}`},
		{"no name", `{"scopes": ["system"]}`},
		{"name null", `{"name": null, "scopes": ["system"]}`},
		{"name number", `{"name": 5, "scopes": ["system"]}`},
		{"empty name", `{"name": "", "scopes": ["system"]}`},
		{"101 code points", `{"name": "` + strings.Repeat("ä", 101) + `", "scopes": ["system"]}`},
		{"control character", `{"name": "a\u0007b", "scopes": ["system"]}`},
		{"line feed", `{"name": "a\nb", "scopes": ["system"]}`},
		{"no scopes", `{"name": "a"}`},
		{"scopes null", `{"name": "a", "scopes": null}`},
		{"empty scopes", `{"name": "a", "scopes": []}`},
		{"scopes string", `{"name": "a", "scopes": "system"}`},
		{"scope null item", `{"name": "a", "scopes": ["system", null]}`},
		{"bad grammar", `{"name": "a", "scopes": ["org:admin@coderpunch"]}`},
		{"repo scope without repo", `{"name": "a", "scopes": ["repo:read@coderpunch"]}`},
		{"empty segment", `{"name": "a", "scopes": ["org:read@coder//punch"]}`},
		{"above the maximum", `{"name": "a", "scopes": ["system"], "expiresIn": "8761h"}`},
		{"zero", `{"name": "a", "scopes": ["system"], "expiresIn": "0s"}`},
		{"negative", `{"name": "a", "scopes": ["system"], "expiresIn": "-1h"}`},
		{"not a duration", `{"name": "a", "scopes": ["system"], "expiresIn": "90d"}`},
		{"expiresIn null", `{"name": "a", "scopes": ["system"], "expiresIn": null}`},
		{"expiresIn number", `{"name": "a", "scopes": ["system"], "expiresIn": 3600}`},
	} {
		w := do(h, "POST", "/plumbline/v1/api-keys", tc.body, authBearer)
		wantError(t, w, 400, "invalid-body")
		checkContract(t, opCreateAPIKey, w)
		rows := g5Audits(t, e, "api-key.create")
		a := rows[len(rows)-1]
		if a.Result != "failed" || a.Target != nil || !equalJSON(a.Details, map[string]any{"code": "invalid-body"}) {
			t.Fatalf("%s: audit row %+v", tc.name, a)
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.api_key`); n != 0 {
		t.Fatalf("%d keys stored", n)
	}
}

// Spec 8.3 "Held scopes" and Spec 8.4: a caller can give only scopes that
// it holds; another scope gets 403 with the denied row (the details that
// the checks gave, no code: a 403 has no plumblineCode). system needs the
// system grant; org:write@<org> covers each repo scope in <org>; * is
// covered only by *. A key without system cannot reach the operation.
func TestCreateAPIKeyHeldScopes(t *testing.T) {
	e := newEnv(t)
	caller := keyPrincipal(t, "3f9c0a7e5d1b2c48", "system", "org:write@coderpunch")
	h := g5Handler(e, "strict", nil, caller)
	for _, tc := range []struct {
		scope string
		code  int
	}{
		{"repo:read@coderpunch/h3xinfra", 201},
		{"org:read@coderpunch", 201},
		{"system", 201},
		{"org:read@*", 403},
		{"org:write@other", 403},
		{"repo:write@*/h3xinfra", 403},
	} {
		w := do(h, "POST", "/plumbline/v1/api-keys", `{"name": "k", "scopes": ["`+tc.scope+`"]}`, "Bearer x")
		if w.Code != tc.code {
			t.Fatalf("%s: %d %s", tc.scope, w.Code, w.Body.String())
		}
		rows := g5Audits(t, e, "api-key.create")
		a := rows[len(rows)-1]
		if a.Actor != "api-key:3f9c0a7e5d1b2c48" || a.ActorKind != "api-key" {
			t.Fatalf("%s: actor %s %s", tc.scope, a.Actor, a.ActorKind)
		}
		if tc.code == 201 {
			if b := decode[APIKeyCreatedBody](t, w); b.CreatedBy != "api-key:3f9c0a7e5d1b2c48" || a.Result != "ok" {
				t.Fatalf("%s: createdBy %s, row %+v", tc.scope, b.CreatedBy, a)
			}
			continue
		}
		wantError(t, w, 403, "")
		checkContract(t, opCreateAPIKey, w)
		if a.Result != "denied" || a.Target != nil || !equalJSON(a.Details, map[string]any{"name": "k",
			"scopes": []any{tc.scope}, "expiresAt": "2027-03-05T10:00:00.000Z"}) {
			t.Fatalf("%s: audit row %+v", tc.scope, a)
		}
	}
	// A key with system only gives no org scope.
	h = g5Handler(e, "strict", nil, keyPrincipal(t, "aaaaaaaaaaaaaaaa", "system"))
	wantError(t, do(h, "POST", "/plumbline/v1/api-keys", `{"name": "k", "scopes": ["org:read@coderpunch"]}`, "Bearer x"), 403, "")
	// Full access (system and org:write@*) holds every scope.
	h = g5Handler(e, "strict", nil, keyPrincipal(t, "bbbbbbbbbbbbbbbb", "system", "org:write@*"))
	if w := do(h, "POST", "/plumbline/v1/api-keys", `{"name": "k", "scopes": ["org:write@*", "repo:read@*/*"]}`, "Bearer x"); w.Code != 201 {
		t.Fatalf("full access: %d %s", w.Code, w.Body.String())
	}
}

// Spec 7.4 and Spec 8.4: the three key operations need system; a caller
// without it gets 403, and the create and the revoke write a denied row
// (Spec 8.3); the list writes none. A platform token gets 403 on the System
// rows of /plumbline/v1, also for an allowlist user with system (Spec 8.4,
// M3 critic addition C-6).
func TestAPIKeysNeedSystem(t *testing.T) {
	e := newEnv(t)
	platform := auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 42, Login: "octo"}, "ghp_test", true, nil)
	for _, tc := range []struct {
		name string
		p    *auth.Principal
		kind string
	}{
		{"key without system", keyPrincipal(t, "3f9c0a7e5d1b2c48", "org:write@*"), "api-key"},
		{"allowlist platform token", platform, "github"},
	} {
		h := g5Handler(e, "strict", nil, tc.p)
		before := len(g5Audits(t, e, ""))
		wantError(t, do(h, "GET", "/plumbline/v1/api-keys", "", "Bearer x"), 403, "")
		wantError(t, do(h, "POST", "/plumbline/v1/api-keys", `{"name": "k", "scopes": ["system"]}`, "Bearer x"), 403, "")
		wantError(t, do(h, "DELETE", "/plumbline/v1/api-keys/0123456789abcdef", "", "Bearer x"), 403, "")
		rows := g5Audits(t, e, "")[before:]
		if len(rows) != 2 || rows[0].Action != "api-key.create" || rows[1].Action != "api-key.revoke" ||
			rows[0].Result != "denied" || rows[1].Result != "denied" || rows[0].ActorKind != tc.kind {
			t.Fatalf("%s: audit rows %+v", tc.name, rows)
		}
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.api_key`); n != 0 {
		t.Fatalf("%d keys stored", n)
	}
}

// Spec 7.4 and Spec 8.3: the revoke answers 204 without a body, also for a
// key that is revoked already (revoked_at stays); each call writes one ok
// row api-key.revoke with the target api-key:<id> and no details. An id
// without a row gets 404 api-key-not-found and a failed row with the code;
// an id that no row can have has the target NULL. A revoked key fails the
// check at once.
func TestRevokeAPIKey(t *testing.T) {
	e := newEnv(t)
	h := g5Handler(e, "ee", nil, nil)
	w := do(h, "POST", "/plumbline/v1/api-keys", `{"name": "ci", "scopes": ["system"]}`, authBearer)
	if w.Code != 201 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	b := decode[APIKeyCreatedBody](t, w)
	path := "/plumbline/v1/api-keys/" + b.ID
	for i := range 2 {
		w := do(h, "DELETE", path, "", authBearer)
		if w.Code != 204 || w.Body.Len() != 0 {
			t.Fatalf("revoke %d: %d %q", i, w.Code, w.Body.String())
		}
	}
	var revoked time.Time
	if err := e.Admin.QueryRow(context.Background(), `SELECT revoked_at FROM plumbline.api_key WHERE id = $1`, b.ID).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if !revoked.Equal(g5Now) {
		t.Fatalf("revoked_at %v", revoked)
	}
	rows := g5Audits(t, e, "api-key.revoke")
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	for _, a := range rows {
		if a.Result != "ok" || strOf(a.Target) != "api-key:"+b.ID || len(a.Details) != 0 || a.Actor != "server-secret" {
			t.Fatalf("row %+v target %s", a, strOf(a.Target))
		}
	}
	id, secret, _ := apikey.Parse(b.Secret)
	if _, err := (&apikey.Store{Pool: e.API}).CheckKey(context.Background(), id, secret); err == nil {
		t.Fatal("a revoked key passes the check")
	}

	for _, tc := range []struct{ path, target string }{
		{"/plumbline/v1/api-keys/0123456789abcdef", "api-key:0123456789abcdef"},
		{"/plumbline/v1/api-keys/NOT%20A%20KEY", "<nil>"},
		{"/plumbline/v1/api-keys/" + strings.Repeat("a", 33), "<nil>"},
	} {
		w := do(h, "DELETE", tc.path, "", authBearer)
		wantError(t, w, 404, "api-key-not-found")
		checkContract(t, opRevokeAPIKey, w)
		rows := g5Audits(t, e, "api-key.revoke")
		a := rows[len(rows)-1]
		if a.Result != "failed" || strOf(a.Target) != tc.target || !equalJSON(a.Details, map[string]any{"code": "api-key-not-found"}) {
			t.Fatalf("%s: row %+v target %s", tc.path, a, strOf(a.Target))
		}
	}
}

// Spec 7.4: the list has every key, the newest createdAt first, without a
// cursor; an item never has the secret or the hash; lastUsedAt and
// revokedAt are null until set. An empty list is []. A read writes no
// audit row (Spec 8.3).
func TestListAPIKeys(t *testing.T) {
	e := newEnv(t)
	h := g5Handler(e, "strict", nil, nil)
	if w := do(h, "GET", "/plumbline/v1/api-keys", "", authBearer); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	e.Exec(t, `INSERT INTO plumbline.api_key (id, name, secret_hash, scopes, created_by, created_at, expires_at, last_used_at, revoked_at) VALUES
  ('1111111111111111', 'old', '\x00', '{system}', 'server-secret', '2026-11-01T00:00:00Z', '2027-01-01T00:00:00Z', NULL, NULL),
  ('2222222222222222', 'new', '\x00', '{org:read@coderpunch,repo:read@coderpunch/h3xinfra}', 'api-key:1111111111111111',
   '2026-12-01T08:00:00.123456Z', '2027-03-01T00:00:00Z', '2026-12-02T00:00:00Z', '2026-12-03T00:00:00Z'),
  ('3333333333333333', 'mid', '\x00', '{system}', 'server-secret', '2026-11-15T00:00:00Z', '2027-01-01T00:00:00Z', NULL, NULL)`)
	w := do(h, "GET", "/plumbline/v1/api-keys", "", authBearer)
	if w.Code != 200 || w.Header().Get(HeaderNextCursor) != "" || w.Header().Get("Link") != "" {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	checkContract(t, opListAPIKeys, w)
	var raw []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, it := range raw {
		if _, ok := it["secret"]; ok || len(it) != 8 {
			t.Fatalf("item %v", it)
		}
	}
	got := decode[[]APIKeyCreatedBody](t, w)
	if len(got) != 3 || got[0].ID != "2222222222222222" || got[1].ID != "3333333333333333" || got[2].ID != "1111111111111111" {
		t.Fatalf("order %+v", got)
	}
	n := got[0]
	if n.CreatedAt != "2026-12-01T08:00:00.123Z" || n.ExpiresAt != "2027-03-01T00:00:00.000Z" || n.CreatedBy != "api-key:1111111111111111" ||
		n.LastUsedAt == nil || *n.LastUsedAt != "2026-12-02T00:00:00.000Z" || n.RevokedAt == nil ||
		*n.RevokedAt != "2026-12-03T00:00:00.000Z" || len(n.Scopes) != 2 || got[1].LastUsedAt != nil || got[1].RevokedAt != nil {
		t.Fatalf("item %+v", n)
	}
	if rows := g5Audits(t, e, ""); len(rows) != 0 {
		t.Fatalf("a read wrote audit rows: %+v", rows)
	}
}

// M3 plan Section 2.6: without Options.Keys the key operations answer 500
// internal (a wiring error), and the answer holds no detail.
func TestAPIKeysWithoutStore(t *testing.T) {
	e := newEnv(t)
	o := testOptions(e.API, testConfig("strict"))
	h := New(o)
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/plumbline/v1/api-keys", ""},
		{"POST", "/plumbline/v1/api-keys", `{"name": "a", "scopes": ["system"]}`},
		{"DELETE", "/plumbline/v1/api-keys/0123456789abcdef", ""},
	} {
		b := wantError(t, do(h, tc.method, tc.path, tc.body, authBearer), 500, "internal")
		if b.Message != "internal error" {
			t.Fatalf("%s %s: %+v", tc.method, tc.path, b)
		}
	}
}
