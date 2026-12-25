package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// Spec 8.4 "UI roles": admin has system and org:write@*, operator
// org:write@*, viewer org:read@* and repo:read@*/*; no role gives nothing.
func TestRoleGrants(t *testing.T) {
	for _, tc := range []struct {
		role   string
		system bool
		grants []Grant
	}{
		{RoleAdmin, true, []Grant{{Scope: ScopeOrgWrite, Org: Any}}},
		{RoleOperator, false, []Grant{{Scope: ScopeOrgWrite, Org: Any}}},
		{RoleViewer, false, []Grant{{Scope: ScopeOrgRead, Org: Any}, {Scope: ScopeRepoRead, Org: Any, Repo: Any}}},
		{"", false, nil},
		{"root", false, nil},
	} {
		system, grants := RoleGrants(tc.role)
		if system != tc.system || !reflect.DeepEqual(grants, tc.grants) {
			t.Errorf("RoleGrants(%q) = %v, %v; want %v, %v", tc.role, system, grants, tc.system, tc.grants)
		}
	}
}

// Spec 8.4: the static grants of each role meet the scopes of the table
// (viewer reads every organization and repository, writes nothing).
func TestRoleGrantsMeetScopes(t *testing.T) {
	for _, tc := range []struct {
		role string
		want map[Scope]bool
	}{
		{RoleAdmin, map[Scope]bool{ScopeRepoRead: true, ScopeRepoWrite: true, ScopeOrgRead: true, ScopeOrgWrite: true}},
		{RoleOperator, map[Scope]bool{ScopeRepoRead: true, ScopeRepoWrite: true, ScopeOrgRead: true, ScopeOrgWrite: true}},
		{RoleViewer, map[Scope]bool{ScopeRepoRead: true, ScopeOrgRead: true}},
	} {
		system, grants := RoleGrants(tc.role)
		p := NewUIPrincipal(&Session{Subject: "oidc:i#s", Mode: ActorKindOIDC}, system, grants, nil, "")
		for _, s := range []Scope{ScopeRepoRead, ScopeRepoWrite, ScopeOrgRead, ScopeOrgWrite} {
			repo := "r"
			if s == ScopeOrgRead || s == ScopeOrgWrite {
				repo = ""
			}
			if got := Holds(p, s, "Acme", repo); got != tc.want[s] {
				t.Errorf("%s holds %s = %v, want %v", tc.role, s, got, tc.want[s])
			}
		}
	}
}

// Spec 8.5 "Group map" (Design choice: M4 Q-29): exact, case-sensitive
// match of the map keys; each role once, highest first; the highest role
// applies.
func TestMapGroupsAndHighestRole(t *testing.T) {
	m := map[string]string{"k8s-admins": RoleAdmin, "k8s-viewers": RoleViewer, "ops": RoleOperator, "bad": "root"}
	for _, tc := range []struct {
		name    string
		groups  []string
		roles   []string
		highest string
	}{
		{"none", nil, []string{}, ""},
		{"unmapped", []string{"devs"}, []string{}, ""},
		{"case-sensitive", []string{"K8S-Admins"}, []string{}, ""},
		{"no path stripping", []string{"/k8s-admins"}, []string{}, ""},
		{"viewer", []string{"k8s-viewers"}, []string{RoleViewer}, RoleViewer},
		{"highest first", []string{"k8s-viewers", "ops", "k8s-admins", "ops"}, []string{RoleAdmin, RoleOperator, RoleViewer}, RoleAdmin},
		{"operator over viewer", []string{"k8s-viewers", "ops"}, []string{RoleOperator, RoleViewer}, RoleOperator},
		{"not a role", []string{"bad"}, []string{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := MapGroups(tc.groups, m)
			if !reflect.DeepEqual(got, tc.roles) {
				t.Fatalf("MapGroups = %v, want %v", got, tc.roles)
			}
			if h := HighestRole(got); h != tc.highest {
				t.Fatalf("HighestRole = %q, want %q", h, tc.highest)
			}
		})
	}
	if h := HighestRole([]string{RoleViewer, "x", RoleAdmin}); h != RoleAdmin {
		t.Fatalf("HighestRole = %q", h)
	}
}

// Spec 8.1, Spec 8.3: a UI principal has the kind ui-session, the session
// subject as audit actor and the mode as actor kind; the token stays in
// memory for the rbac package and no formatted form shows it.
func TestNewUIPrincipal(t *testing.T) {
	s := &Session{Mode: ActorKindGitHub, Subject: "github:7", DisplayName: "alice"}
	p := NewUIPrincipal(s, true, nil, &PlatformUser{ID: 7, Login: "alice"}, "ghu_secret-token")
	if p.Kind != KindUISession || p.Subject != "github:7" || p.ActorKind != ActorKindGitHub || !p.System {
		t.Fatalf("principal = %+v", p)
	}
	tok, sum, ok := PlatformToken(p)
	if !ok || tok != "ghu_secret-token" || sum == [32]byte{} {
		t.Fatal("PlatformToken does not return the token of a github session")
	}
	for _, f := range []string{"%v", "%+v", "%#v", "%s"} {
		for _, v := range []any{p, *p} {
			if out := fmt.Sprintf(f, v); strings.Contains(out, "ghu_secret-token") || !strings.Contains(out, "github:7") {
				t.Fatalf("%s gives %q", f, out)
			}
		}
	}
	g := NewUIPrincipal(&Session{Mode: ActorKindGateway, Subject: "oidc:https://i#s"}, false, nil, nil, "")
	if _, _, ok := PlatformToken(g); ok || g.ActorKind != ActorKindGateway || g.Subject != "oidc:https://i#s" {
		t.Fatalf("gateway principal = %+v, token %v", g, ok)
	}
}

type uiStub struct {
	p *Principal
	s *Session
}

func (u uiStub) AuthenticateUI(context.Context, *http.Request) (*Principal, *Session, error) {
	return u.p, u.s, nil
}

// Spec 8.1: the Authenticator has the UI method; the API chain delegates
// it to the UI service (M4 C-5) and never reads the Authorization header
// for it. Without a UI service, every UI request is unauthenticated.
func TestAuthenticateUI(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/ui/", nil)
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("s", 40))
	secret, err := NewServerSecret([]string{strings.Repeat("s", 40)})
	if err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]Authenticator{
		"api":         APIAuthenticator{Secret: secret},
		"chain no ui": &Chain{Secret: secret},
	} {
		if p, s, err := a.AuthenticateUI(context.Background(), r); !errors.Is(err, ErrUnauthenticated) || p != nil || s != nil {
			t.Errorf("%s: AuthenticateUI = %v, %v, %v", name, p, s, err)
		}
	}
	want := uiStub{p: &Principal{Kind: KindUISession}, s: &Session{Mode: ActorKindOIDC}}
	p, s, err := (&Chain{Secret: secret, UI: want}).AuthenticateUI(context.Background(), r)
	if err != nil || p != want.p || s != want.s {
		t.Fatalf("chain with ui = %v, %v, %v", p, s, err)
	}
}
