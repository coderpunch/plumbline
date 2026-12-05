package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// fakeKeys records the CheckKey calls. The id "" (a plb_ value of the
// wrong form) is refused.
type fakeKeys struct {
	calls      int
	id, secret string
}

func (f *fakeKeys) CheckKey(_ context.Context, id, secret string) (*Principal, error) {
	f.calls++
	f.id, f.secret = id, secret
	if id == "" {
		return nil, ErrUnauthenticated
	}
	return &Principal{Kind: KindAPIKey, Subject: "api-key:" + id, ActorKind: KindAPIKey}, nil
}

// fakePlatform resolves the token "gho_alice" to alice, "gho_bob" to bob;
// "gho_down" gives an UnavailableError, "gho_fault" a plain error (an
// answer that the resolver does not know), any other token is refused.
type fakePlatform struct{ calls int }

func (f *fakePlatform) Resolve(_ context.Context, token string) (*PlatformUser, error) {
	f.calls++
	switch token {
	case "gho_alice":
		return &PlatformUser{ID: 101, Login: "alice"}, nil
	case "gho_bob":
		return &PlatformUser{ID: 102, Login: "bob"}, nil
	case "gho_down":
		return nil, &UnavailableError{RetryAfter: 30 * time.Second}
	case "gho_fault":
		return nil, errPlatformFault
	}
	return nil, ErrUnauthenticated
}

var errPlatformFault = errors.New("rbac: GET /user answered 302")

const chainSecret = "0123456789abcdef0123456789abcdef-chain"

func newChain(t *testing.T, rbac config.RBAC) (*Chain, *fakeKeys, *fakePlatform) {
	t.Helper()
	s, err := NewServerSecret([]string{chainSecret})
	if err != nil {
		t.Fatal(err)
	}
	k, p := &fakeKeys{}, &fakePlatform{}
	return &Chain{Secret: s, Keys: k, Platform: p, RBAC: rbac}, k, p
}

func authn(t *testing.T, c *Chain, authorization string) (*Principal, error) {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/v1/orgs", nil)
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	return c.AuthenticateAPI(context.Background(), r)
}

// Spec 8.2 "Order of the checks", steps 1 to 4: Bearer, plb_, the server
// secret, ghs_.
func TestChainSteps1To4(t *testing.T) {
	c, keys, plat := newChain(t, config.RBAC{Enabled: true})
	for _, a := range []string{"", "Bearer ", "Bearer    "} {
		if _, err := authn(t, c, a); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("step 1 %q: %v", a, err)
		}
	}
	// Step 2 and Spec 8.3 "Audit catalogue" (api-key.check-failed for each
	// failed check of a plb_ value): a plb_ value of the wrong form goes to
	// the key store as the id "" without its secret, so that the store
	// writes the row api-key:unknown; a plb_ value never reaches the server
	// secret or the platform.
	malformed := []string{"plb_", "plb_0123_abc", "plb_0123456789ABCDEF_" + strings.Repeat("a", 43),
		"plb_0123456789abcde_" + strings.Repeat("a", 43), "plb_0123456789abcdef_" + strings.Repeat("a", 42)}
	for i, a := range malformed {
		if _, err := authn(t, c, a); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("step 2 %q: %v", a, err)
		}
		if keys.calls != i+1 || keys.id != "" || keys.secret != "" {
			t.Fatalf("step 2 %q: key store calls %d id %q secret %q", a, keys.calls, keys.id, keys.secret)
		}
	}
	if plat.calls != 0 {
		t.Fatalf("platform calls %d", plat.calls)
	}
	keys.calls = 0
	key := "plb_0123456789abcdef_" + strings.Repeat("A", 43)
	p, err := authn(t, c, "Bearer "+key)
	if err != nil || p.Kind != KindAPIKey || keys.id != "0123456789abcdef" || keys.secret != strings.Repeat("A", 43) {
		t.Fatalf("step 2: %v %v %+v", p, err, keys)
	}
	// Step 3: the server secret in both header forms.
	for _, a := range []string{chainSecret, "Bearer " + chainSecret} {
		p, err := authn(t, c, a)
		if err != nil || p.Kind != KindServerSecret || !p.System {
			t.Fatalf("step 3 %v %v", p, err)
		}
	}
	// Step 4: ghs_ gets 401 without a platform call.
	if _, err := authn(t, c, "ghs_0123456789"); !errors.Is(err, ErrUnauthenticated) || plat.calls != 0 {
		t.Fatalf("step 4: %v, %d calls", err, plat.calls)
	}
	// Without a key store, every plb_ value gets 401 (M1 behaviour).
	c.Keys = nil
	for _, a := range []string{key, malformed[1]} {
		if _, err := authn(t, c, a); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("no key store %q: %v", a, err)
		}
	}
}

// faultKeys fails each check as a key store that cannot read its table.
type faultKeys struct{}

var errKeyStoreFault = errors.New("read api_key 0123456789abcdef: connection refused")

func (faultKeys) CheckKey(context.Context, string, string) (*Principal, error) {
	return nil, errKeyStoreFault
}

// Spec 7.2 (500 "Any internal fault, for example a database that is not
// reachable") and Spec 8.1 (401 only for a credential that Plumbline cannot
// verify): a fault of the key store or an answer of the platform that is
// neither a refusal nor *UnavailableError is not ErrUnauthenticated, so
// the REST layer answers 500 internal and logs it.
func TestChainInternalFault(t *testing.T) {
	c, _, _ := newChain(t, config.RBAC{Enabled: true})
	c.Keys = faultKeys{}
	_, err := authn(t, c, "plb_0123456789abcdef_"+strings.Repeat("A", 43))
	if err == nil || errors.Is(err, ErrUnauthenticated) || !errors.Is(err, errKeyStoreFault) {
		t.Fatalf("key store fault: %v", err)
	}
	_, err = authn(t, c, "Bearer gho_fault")
	var ue *UnavailableError
	if err == nil || errors.Is(err, ErrUnauthenticated) || errors.As(err, &ue) || !errors.Is(err, errPlatformFault) {
		t.Fatalf("platform fault: %v", err)
	}
}

// Spec 8.2 steps 5 to 7 and Spec 8.4: RBAC off with both lists empty gives
// 401 without a platform call; the allowlist gives System; the bypass list
// gives org:write on * only with RBAC on; a refused token gets 401; a
// platform without an answer gives the UnavailableError.
func TestChainSteps5To7(t *testing.T) {
	c, _, plat := newChain(t, config.RBAC{})
	if _, err := authn(t, c, "gho_alice"); !errors.Is(err, ErrUnauthenticated) || plat.calls != 0 {
		t.Fatalf("step 5: %v, %d calls", err, plat.calls)
	}

	for _, tc := range []struct {
		name        string
		rbac        config.RBAC
		token       string
		system      bool
		bypassAll   bool
		wantErr     error
		unavailable bool
	}{
		{name: "allowlist, rbac off", rbac: config.RBAC{SystemAllowedUsers: []string{"alice"}}, token: "gho_alice", system: true},
		{name: "allowlist compare is exact", rbac: config.RBAC{SystemAllowedUsers: []string{"Alice"}}, token: "gho_alice"},
		{name: "bypass needs rbac on", rbac: config.RBAC{BypassUsers: []string{"bob"}}, token: "gho_bob"},
		{name: "bypass, rbac on", rbac: config.RBAC{Enabled: true, BypassUsers: []string{"bob"}}, token: "gho_bob", bypassAll: true},
		{name: "plain user, rbac on", rbac: config.RBAC{Enabled: true}, token: "gho_alice"},
		{name: "refused token", rbac: config.RBAC{Enabled: true}, token: "gho_nobody", wantErr: ErrUnauthenticated},
		{name: "platform down", rbac: config.RBAC{Enabled: true}, token: "gho_down", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _, _ := newChain(t, tc.rbac)
			p, err := authn(t, c, "Bearer "+tc.token)
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err %v", err)
				}
				return
			case tc.unavailable:
				var ue *UnavailableError
				if !errors.As(err, &ue) || ue.RetryAfterSeconds() != 30 {
					t.Fatalf("err %v", err)
				}
				return
			case err != nil:
				t.Fatal(err)
			}
			if p.Kind != KindPlatformToken || p.ActorKind != ActorKindGitHub || !strings.HasPrefix(p.Subject, "github:10") {
				t.Fatalf("principal %+v", p)
			}
			if p.System != tc.system {
				t.Fatalf("system %v", p.System)
			}
			all := len(p.Grants) == 1 && p.Grants[0] == (Grant{Scope: ScopeOrgWrite, Org: Any})
			if all != tc.bypassAll || (!tc.bypassAll && len(p.Grants) != 0) {
				t.Fatalf("grants %+v", p.Grants)
			}
			tok, sum, ok := PlatformToken(p)
			if !ok || tok != tc.token || sum == ([32]byte{}) {
				t.Fatal("PlatformToken does not return the token of the principal")
			}
		})
	}
}

// Spec 8.1: a log line never holds a token; the formatted principal shows
// only the kind and the audit name.
func TestPrincipalHidesToken(t *testing.T) {
	p := NewPlatformPrincipal(&PlatformUser{ID: 7, Login: "alice"}, "gho_secret-token", false, nil)
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, v := range []any{p, *p} {
			if s := fmt.Sprintf(f, v); strings.Contains(s, "gho_secret-token") || !strings.Contains(s, "github:7") {
				t.Fatalf("%s gives %q", f, s)
			}
		}
	}
	if _, _, ok := PlatformToken(ServerSecretPrincipal()); ok {
		t.Fatal("a server secret principal has no platform token")
	}
}

// Spec 7.2 rbac-unavailable: Retry-After is the platform value, else 60 s,
// in whole seconds and at least 1.
func TestUnavailableRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		d    time.Duration
		want int
	}{{0, 60}, {-time.Second, 60}, {time.Millisecond, 1}, {1500 * time.Millisecond, 2}, {120 * time.Second, 120}} {
		if got := (&UnavailableError{RetryAfter: tc.d}).RetryAfterSeconds(); got != tc.want {
			t.Fatalf("%v: %d, want %d", tc.d, got, tc.want)
		}
	}
}
