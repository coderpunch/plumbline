package auth

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	secretA = "0123456789abcdef0123456789abcdef-a" // 34 bytes
	secretB = "fedcba9876543210fedcba9876543210-b"
)

// UT-12, Spec 8.2 "Checks at start": each line 32 bytes or more; the three
// public defaults are refused.
func TestCheckServerSecret(t *testing.T) {
	tests := []struct {
		name string
		line string
		ok   bool
	}{
		{"32 bytes", strings.Repeat("x", 32), true},
		{"31 bytes", strings.Repeat("x", 31), false},
		{"empty", "", false},
		{"EE chart default", "abc123", false},
		{"EE webhook default", "renovate", false},
		{"OpenAPI example", "renovate-api-secret", false},
		{"long", secretA, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckServerSecret(tc.line)
			if (err == nil) != tc.ok {
				t.Fatalf("CheckServerSecret(%q) = %v, want ok %v", tc.line, err, tc.ok)
			}
			if err != nil && strings.Contains(err.Error(), tc.line) && tc.line != "" {
				t.Fatalf("the error names the secret value: %v", err)
			}
		})
	}
}

// UT-12, Spec 8.2 "File format": one or two lines; the scheme refuses a bad
// line, and no line turns it off.
func TestNewServerSecret(t *testing.T) {
	if _, err := NewServerSecret([]string{secretA, secretB, secretA + "c"}); err == nil {
		t.Fatal("three lines accepted")
	}
	if _, err := NewServerSecret([]string{secretA, "renovate"}); err == nil {
		t.Fatal("a public default on line 2 accepted")
	}
	off, err := NewServerSecret(nil)
	if err != nil || off.Enabled() || off.Match(secretA) {
		t.Fatalf("absent file: %v, enabled %v", err, off.Enabled())
	}
	var nilSecret *ServerSecret
	if nilSecret.Match(secretA) {
		t.Fatal("a nil scheme matched")
	}
}

// UT-12, Spec 8.2 "Comparison": each line matches; nothing else does, also
// not a prefix, an extension or an empty value.
func TestServerSecretMatch(t *testing.T) {
	s, err := NewServerSecret([]string{secretA, secretB})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		v    string
		want bool
	}{
		{secretA, true},
		{secretB, true},
		{"", false},
		{secretA[:33], false},
		{secretA + "x", false},
		{strings.ToUpper(secretA), false},
	}
	for _, tc := range tests {
		if got := s.Match(tc.v); got != tc.want {
			t.Errorf("Match(%q) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

// UT-12, Spec 8.2 "Header": Authorization: Bearer <secret> or
// Authorization: <secret>; the scheme name is case-insensitive.
func TestCredential(t *testing.T) {
	tests := []struct{ in, want string }{
		{"Bearer " + secretA, secretA},
		{"bearer " + secretA, secretA},
		{"BEARER   " + secretA, secretA},
		{secretA, secretA},
		{"Bearer", ""},
		{"Bearer ", ""},
		{"", ""},
		{"Bearerx" + secretA, "Bearerx" + secretA},
		{"Basic " + secretA, "Basic " + secretA},
	}
	for _, tc := range tests {
		if got := Credential(tc.in); got != tc.want {
			t.Errorf("Credential(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// UT-12, Spec 8.2 "Order of the checks" (steps 1 to 5 of M1): the secret
// with and without the prefix gives full access; an API key, a ghs_ token,
// another value and no header give 401 while RBAC and the API keys are not
// there.
func TestAPIAuthenticator(t *testing.T) {
	s, err := NewServerSecret([]string{secretA, secretB})
	if err != nil {
		t.Fatal(err)
	}
	a := APIAuthenticator{Secret: s}
	tests := []struct {
		name, header string
		ok           bool
	}{
		{"bearer line 1", "Bearer " + secretA, true},
		{"plain line 2", secretB, true},
		{"lower-case bearer", "bearer " + secretB, true},
		{"no header", "", false},
		{"empty bearer", "Bearer ", false},
		{"other value", "Bearer " + strings.Repeat("y", 40), false},
		{"api key", "Bearer plb_3f9c0a7e5d1b2c48_" + strings.Repeat("a", 43), false},
		{"installation token", "Bearer ghs_" + strings.Repeat("a", 36), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/system/v1/status", nil)
			if tc.header != "" {
				r.Header.Set("Authorization", tc.header)
			}
			p, err := a.AuthenticateAPI(context.Background(), r)
			if tc.ok {
				if err != nil || p == nil || !p.System || p.Kind != KindServerSecret || p.Subject != "server-secret" ||
					p.ActorKind != "server-secret" {
					t.Fatalf("got %+v, %v", p, err)
				}
				return
			}
			if !errors.Is(err, ErrUnauthenticated) || p != nil {
				t.Fatalf("got %+v, %v; want ErrUnauthenticated", p, err)
			}
		})
	}
	// Spec 8.1: the REST paths read only the Authorization header, never a cookie.
	r := httptest.NewRequest("GET", "/system/v1/status", nil)
	r.Header.Set("Cookie", "plumbline_session="+secretA)
	if _, err := a.AuthenticateAPI(context.Background(), r); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("a cookie authenticated: %v", err)
	}
}

// Spec 8.4 "Scopes and the rule": the inclusions of the scopes, the
// wildcard, the case-insensitive names and the System flag.
func TestStaticAuthorizer(t *testing.T) {
	ctx := context.Background()
	secret := ServerSecretPrincipal()
	reader := &Principal{Grants: []Grant{{Scope: ScopeRepoRead, Org: "coderpunch", Repo: "h3xinfra"}}}
	writer := &Principal{Grants: []Grant{{Scope: ScopeRepoWrite, Org: "CoderPunch", Repo: Any}}}
	orgReader := &Principal{Grants: []Grant{{Scope: ScopeOrgRead, Org: Any}}}
	tests := []struct {
		name string
		p    *Principal
		req  Requirement
		ok   bool
	}{
		{"secret system", secret, Requirement{System: true}, true},
		{"secret repo write", secret, Requirement{AnyOf: []Scope{ScopeRepoWrite}, Org: "a", Repo: "b"}, true},
		{"reader no system", reader, Requirement{System: true}, false},
		{"reader read", reader, Requirement{AnyOf: []Scope{ScopeRepoRead, ScopeOrgWrite}, Org: "coderpunch", Repo: "h3xinfra"}, true},
		{"reader other repo", reader, Requirement{AnyOf: []Scope{ScopeRepoRead}, Org: "coderpunch", Repo: "warren"}, false},
		{"reader write", reader, Requirement{AnyOf: []Scope{ScopeRepoWrite, ScopeOrgWrite}, Org: "coderpunch", Repo: "h3xinfra"}, false},
		{"writer read, case", writer, Requirement{AnyOf: []Scope{ScopeRepoRead}, Org: "coderpunch", Repo: "x"}, true},
		{"writer org write", writer, Requirement{AnyOf: []Scope{ScopeOrgWrite}, Org: "coderpunch"}, false},
		{"org read no repo", orgReader, Requirement{AnyOf: []Scope{ScopeRepoRead}, Org: "o", Repo: "r"}, false},
		{"org read org", orgReader, Requirement{AnyOf: []Scope{ScopeOrgRead}, Org: "o"}, true},
		{"nil principal", nil, Requirement{System: true}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := StaticAuthorizer{}.Check(ctx, tc.p, tc.req)
			if (err == nil) != tc.ok || (err != nil && !errors.Is(err, ErrForbidden)) {
				t.Fatalf("Check = %v, want ok %v", err, tc.ok)
			}
		})
	}
}
