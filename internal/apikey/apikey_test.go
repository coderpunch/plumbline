package apikey

import (
	"context"
	"crypto/sha256"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Spec 8.3 "Format and storage": plb_<id>_<secret> with 16 lower-case hex
// characters, 43 base64url characters without padding, and the SHA-256 of
// the secret as the stored hash.
func TestGenerateAndParse(t *testing.T) {
	full := regexp.MustCompile(`^plb_[0-9a-f]{16}_[A-Za-z0-9_-]{43}$`)
	seen := map[string]bool{}
	for range 50 {
		k, err := Generate()
		if err != nil {
			t.Fatal(err)
		}
		if !full.MatchString(k.Full) || k.Hash != sha256.Sum256([]byte(k.Secret)) || seen[k.ID] {
			t.Fatalf("key %q", k.ID)
		}
		seen[k.ID] = true
		id, secret, ok := Parse(k.Full)
		if !ok || id != k.ID || secret != k.Secret {
			t.Fatalf("Parse(%q) = %q %v", k.ID, id, ok)
		}
	}
	for _, v := range []string{"", "plb_", "plb_0123456789abcdef_short", "plc_0123456789abcdef_" + string(make([]byte, 43))} {
		if _, _, ok := Parse(v); ok {
			t.Fatalf("Parse(%q) ok", v)
		}
	}
}

// Spec 8.3 scope grammar: <scope>@<org> and <scope>@<org>/<repo>.
func TestFormatScope(t *testing.T) {
	for _, tc := range []struct {
		g    auth.Grant
		want string
	}{
		{auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any}, "org:write@*"},
		{auth.Grant{Scope: auth.ScopeOrgRead, Org: "coderpunch"}, "org:read@coderpunch"},
		{auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "h3xinfra"}, "repo:read@coderpunch/h3xinfra"},
		{auth.Grant{Scope: auth.ScopeRepoWrite, Org: "coderpunch", Repo: auth.Any}, "repo:write@coderpunch/*"},
	} {
		if got := FormatScope(tc.g); got != tc.want {
			t.Fatalf("%+v: %q, want %q", tc.g, got, tc.want)
		}
	}
}

// Spec 8.3 scope grammar: each form, the multi-segment org of GitLab, the
// last segment as the repository, and the refusals (UT-12 M3 part).
func TestParseScope(t *testing.T) {
	for _, tc := range []struct {
		in     string
		want   auth.Grant
		system bool
		bad    bool
	}{
		{in: "system", system: true},
		{in: "org:read@coderpunch", want: auth.Grant{Scope: auth.ScopeOrgRead, Org: "coderpunch"}},
		{in: "org:write@*", want: auth.Grant{Scope: auth.ScopeOrgWrite, Org: "*"}},
		{in: "org:read@infrastructure/renovate", want: auth.Grant{Scope: auth.ScopeOrgRead, Org: "infrastructure/renovate"}},
		{in: "repo:read@coderpunch/h3xinfra", want: auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "h3xinfra"}},
		{in: "repo:write@*/*", want: auth.Grant{Scope: auth.ScopeRepoWrite, Org: "*", Repo: "*"}},
		{in: "repo:write@coderpunch/*", want: auth.Grant{Scope: auth.ScopeRepoWrite, Org: "coderpunch", Repo: "*"}},
		{in: "repo:read@a/b/c.d", want: auth.Grant{Scope: auth.ScopeRepoRead, Org: "a/b", Repo: "c.d"}},
		{in: "", bad: true},
		{in: "System", bad: true},
		{in: "org:admin@x", bad: true},
		{in: "org:read@", bad: true},
		{in: "org:read", bad: true},
		{in: "org:read@x/", bad: true},
		{in: "org:read@x//y", bad: true},
		{in: "org:read@*/x", bad: true},
		{in: "repo:read@x", bad: true},
		{in: "repo:read@*/x/y", bad: true},
		{in: "repo:read@x/y z", bad: true},
		{in: "repo:read@x/y\n", bad: true},
		{in: " org:read@x", bad: true},
	} {
		g, sys, err := ParseScope(tc.in)
		if tc.bad {
			if !errors.Is(err, ErrInvalidScope) {
				t.Fatalf("%q: err %v", tc.in, err)
			}
			continue
		}
		if err != nil || sys != tc.system || g != tc.want {
			t.Fatalf("%q: %+v %v %v", tc.in, g, sys, err)
		}
		if !sys && FormatScope(g) != tc.in {
			t.Fatalf("FormatScope(ParseScope(%q)) = %q", tc.in, FormatScope(g))
		}
	}
}

// Spec 7.4 and Spec 8.3: duplicates are removed and the order of the first
// occurrences stays; a key has one or more scopes; one bad scope fails all.
func TestParseScopes(t *testing.T) {
	in := []string{"org:read@b", "system", "org:read@b", "repo:read@a/x", "system"}
	if got := Dedupe(in); !slices.Equal(got, []string{"org:read@b", "system", "repo:read@a/x"}) {
		t.Fatalf("Dedupe %v", got)
	}
	g, sys, err := ParseScopes(in)
	if err != nil || !sys || len(g) != 2 || g[0].Org != "b" || g[1].Repo != "x" {
		t.Fatalf("%+v %v %v", g, sys, err)
	}
	for _, bad := range [][]string{nil, {}, {"org:read@a", "nope"}} {
		if _, _, err := ParseScopes(bad); !errors.Is(err, ErrInvalidScope) {
			t.Fatalf("%v: %v", bad, err)
		}
	}
}

// Spec 7.4: a name has 1 to 100 Unicode code points and no control
// character.
func TestCheckName(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"ci", true}, {strings.Repeat("ä", 100), true}, {"tab\tname", false}, {"line\nbreak", false},
		{"", false}, {strings.Repeat("x", 101), false}, {"del\x7f", false}, {"c1\u0085", false}, {"bad\xff", false},
		{"emoji 🚀", true},
	} {
		if err := CheckName(tc.name); (err == nil) != tc.ok {
			t.Fatalf("%q: %v", tc.name, err)
		}
	}
}

func scopes(t *testing.T, s ...string) ([]auth.Grant, bool) {
	t.Helper()
	g, sys, err := ParseScopes(s)
	if err != nil {
		t.Fatal(err)
	}
	return g, sys
}

// Spec 8.3 "Held scopes" (Design decision, ADR-037): system needs system;
// a scope is held when a static grant with an equal or higher scope covers
// each name; org:write covers org:read and the repo scopes of its org; *
// only by *; the server secret and system plus org:write@* hold all;
// platform RBAC scopes do not count.
func TestCovers(t *testing.T) {
	key := func(s ...string) *auth.Principal {
		g, sys := scopes(t, s...)
		return &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:x", System: sys, Grants: g}
	}
	for _, tc := range []struct {
		name   string
		caller *auth.Principal
		want   []string
		ok     bool
	}{
		{"secret holds all", auth.ServerSecretPrincipal(), []string{"system", "org:write@*", "repo:write@*/*"}, true},
		{"full key holds all", key("system", "org:write@*"), []string{"system", "repo:read@x/y", "org:write@*"}, true},
		{"system needs system", key("org:write@*"), []string{"system"}, false},
		{"system only", key("system"), []string{"system"}, true},
		{"system gives no scope", key("system"), []string{"org:read@a"}, false},
		{"org:write covers org:read", key("org:write@a"), []string{"org:read@a"}, true},
		{"org:write covers repo scopes", key("org:write@a"), []string{"repo:write@a/x", "repo:read@a/*"}, true},
		{"org:write is per org", key("org:write@a"), []string{"repo:read@b/x"}, false},
		{"org:read is not org:write", key("org:read@a"), []string{"org:write@a"}, false},
		{"org:read gives no repo scope", key("org:read@a"), []string{"repo:read@a/x"}, false},
		{"name compare ignores case", key("org:write@Coderpunch"), []string{"org:read@coderpunch"}, true},
		{"star only by star", key("org:write@a"), []string{"org:read@*"}, false},
		{"star covers names", key("org:read@*"), []string{"org:read@a"}, true},
		{"repo star only by star", key("repo:write@a/x"), []string{"repo:read@a/*"}, false},
		{"repo star covers repos", key("repo:write@a/*"), []string{"repo:read@a/x", "repo:write@a/y"}, true},
		{"repo:read is not repo:write", key("repo:read@a/x"), []string{"repo:write@a/x"}, false},
		{"repo:write covers repo:read", key("repo:write@*/x"), []string{"repo:read@a/x"}, true},
		{"repo scope gives no org scope", key("repo:write@a/*"), []string{"org:read@a"}, false},
		{"each scope must be held", key("org:write@a"), []string{"org:read@a", "org:read@b"}, false},
		{"platform rbac does not count", auth.NewPlatformPrincipal(&auth.PlatformUser{ID: 1, Login: "u"}, "gho_x", true, nil), []string{"org:read@a"}, false},
		{"nil caller", nil, []string{"org:read@a"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, sys := scopes(t, tc.want...)
			if got := Covers(tc.caller, g, sys); got != tc.ok {
				t.Fatalf("Covers = %v", got)
			}
		})
	}
}

// Spec 7.2 (500 "Any internal fault, for example a database that is not
// reachable"), Spec 8.1 (401 only for a credential that Plumbline cannot
// verify), Spec 10.6 rule 6: a failed read of the api_key row is not
// auth.ErrUnauthenticated, so the REST layer answers 500 internal and logs
// it; the error names the key id and never the secret.
func TestCheckKeyReadFault(t *testing.T) {
	pool, err := pgxpool.New(context.Background(), "postgres://plumbline@127.0.0.1:1/plumbline?connect_timeout=1&sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	k, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{Pool: pool}
	for _, id := range []string{k.ID, ""} {
		p, err := s.CheckKey(context.Background(), id, k.Secret)
		if id == "" {
			// A value of the wrong form needs no read: the store refuses it
			// (the audit write fails and goes to the log).
			if !errors.Is(err, auth.ErrUnauthenticated) || p != nil {
				t.Fatalf("malformed: %v %v", p, err)
			}
			continue
		}
		if err == nil || p != nil || errors.Is(err, auth.ErrUnauthenticated) {
			t.Fatalf("%v %v", p, err)
		}
		if !strings.Contains(err.Error(), k.ID) || strings.Contains(err.Error(), k.Secret) {
			t.Fatalf("error %q: want the key id, never the secret", err)
		}
	}
}
