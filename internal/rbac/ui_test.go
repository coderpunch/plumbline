package rbac

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
)

// uiPrincipal is the principal of a UI session of mode with the GitHub
// token of u ("" token: no link).
func uiPrincipal(mode string, u fakegh.User, token string, system bool, grants []auth.Grant) *auth.Principal {
	s := &auth.Session{Mode: mode, Subject: "oidc:https://idp#" + u.Login}
	if mode == auth.ActorKindGitHub {
		s.Subject = "github:" + u.Login
	}
	var pu *auth.PlatformUser
	if token != "" {
		pu = &auth.PlatformUser{ID: u.ID, Login: u.Login}
	}
	return auth.NewUIPrincipal(s, system, grants, pu, token)
}

// UT-11 extension (U-35 rule, Spec 8.5 mode github, Spec 8.4 "Grants of
// each principal" row "UI user"): a UI session with a GitHub token gets the
// scopes of the GitHub map also with rbac.enabled false; without a token it
// has only its role grants; a platform token with RBAC off keeps no scope.
func TestUISessionPlatformScopes(t *testing.T) {
	ctx := context.Background()
	for _, enabled := range []bool{false, true} {
		e := newEnv(t, fakegh.Config{}, func(o *Options) { o.Config.Enabled = enabled })
		for _, mode := range []string{auth.ActorKindGitHub, auth.ActorKindOIDC, auth.ActorKindGateway} {
			p := uiPrincipal(mode, alice, alice.Token, false, nil)
			if err := e.authz.Check(ctx, p, orgReq("coderpunch", auth.ScopeOrgWrite)); err != nil {
				t.Errorf("rbac.enabled=%v mode %s: org:write from the GitHub map: %v", enabled, mode, err)
			}
			if err := e.authz.Check(ctx, p, repoReq("other", "x", writeOrOrgWrite...)); !errors.Is(err, auth.ErrForbidden) {
				t.Errorf("rbac.enabled=%v mode %s: member of other gets repo:write: %v", enabled, mode, err)
			}
			orgs, err := e.authz.FilterOrgs(ctx, p, []auth.Scope{auth.ScopeOrgRead, auth.ScopeOrgWrite}, []string{"coderpunch", "nobody", "other"})
			if err != nil || len(orgs) != 2 || orgs[0] != "coderpunch" || orgs[1] != "other" {
				t.Errorf("FilterOrgs = %v %v", orgs, err)
			}
		}
		// Without a token: the role grants only, no GitHub call.
		calls := e.fake.UserCallsTotal(alice.Token)
		viewer := uiPrincipal(auth.ActorKindOIDC, alice, "", false, []auth.Grant{{Scope: auth.ScopeOrgRead, Org: auth.Any}})
		if err := e.authz.Check(ctx, viewer, orgReq("coderpunch", auth.ScopeOrgWrite)); !errors.Is(err, auth.ErrForbidden) {
			t.Errorf("a session without a token gets a platform scope: %v", err)
		}
		if err := e.authz.Check(ctx, viewer, orgReq("coderpunch", auth.ScopeOrgRead)); err != nil {
			t.Errorf("role grant: %v", err)
		}
		if e.fake.UserCallsTotal(alice.Token) != calls {
			t.Error("a session without a token called GitHub")
		}
		// A platform token keeps the M3 rule.
		pt := auth.NewPlatformPrincipal(&auth.PlatformUser{ID: alice.ID, Login: alice.Login}, alice.Token, false, nil)
		err := e.authz.Check(ctx, pt, orgReq("coderpunch", auth.ScopeOrgWrite))
		if enabled && err != nil || !enabled && !errors.Is(err, auth.ErrForbidden) {
			t.Errorf("platform token with rbac.enabled=%v: %v", enabled, err)
		}
	}
}

// UT-11 extension (U-35, Spec 8.4 UI user rules; M4 Q-23): UIGrants gives
// system to an allowlist user and org:write@* to a bypass user, also with
// rbac.enabled false; exact match with case.
func TestUIGrants(t *testing.T) {
	e := newEnv(t, fakegh.Config{}, func(o *Options) {
		o.Config.Enabled = false
		o.Config.SystemAllowedUsers = []string{"alice"}
		o.Config.BypassUsers = []string{"bob"}
	})
	for _, tc := range []struct {
		login  string
		system bool
		bypass bool
	}{{"alice", true, false}, {"bob", false, true}, {"Alice", false, false}, {"carol", false, false}} {
		system, grants := e.g.UIGrants(tc.login)
		if system != tc.system || (len(grants) == 1) != tc.bypass {
			t.Errorf("UIGrants(%q) = %v %v", tc.login, system, grants)
		}
		if tc.bypass && grants[0] != (auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any}) {
			t.Errorf("bypass grant %v", grants[0])
		}
	}
}

// UT-11 extension (Spec 8.4 UI user rules and "Caches"; M4 Q-24): a
// session of the mode github with the allowlist system passes a System
// check only with an identity entry younger than the rbac lifetime, as a
// platform token; a refused token gives 401 (the UI then ends the
// session). An admin role of the mode oidc with a link needs no identity
// call. The platform-token 403 rules of restapi do not apply to a UI
// session (its Kind is ui-session).
func TestUISessionSystemFreshness(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, fakegh.Config{}, func(o *Options) { o.Config.Enabled = false })
	sys := auth.Requirement{System: true}
	if _, err := e.g.Resolve(ctx, alice.Token); err != nil {
		t.Fatal(err)
	}
	gh := uiPrincipal(auth.ActorKindGitHub, alice, alice.Token, true, nil)
	if err := e.authz.Check(ctx, gh, sys); err != nil || e.fake.UserCalls(alice.Token, "GET /user") != 1 {
		t.Fatalf("fresh entry: %v, calls %d", err, e.fake.UserCalls(alice.Token, "GET /user"))
	}
	e.clock.add(5 * time.Minute)
	if err := e.authz.Check(ctx, gh, sys); err != nil || e.fake.UserCalls(alice.Token, "GET /user") != 2 {
		t.Fatalf("old entry: %v", err)
	}
	admin := uiPrincipal(auth.ActorKindOIDC, alice, alice.Token, true, []auth.Grant{{Scope: auth.ScopeOrgWrite, Org: auth.Any}})
	e.clock.add(5 * time.Minute)
	if err := e.authz.Check(ctx, admin, sys); err != nil || e.fake.UserCalls(alice.Token, "GET /user") != 2 {
		t.Fatalf("an oidc admin with a link: %v, calls %d", err, e.fake.UserCalls(alice.Token, "GET /user"))
	}
	revoked := alice
	revoked.Revoked = true
	e.fake.SetUser(revoked)
	if err := e.authz.Check(ctx, gh, sys); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("revoked: %v", err)
	}
	if _, err := e.g.Resolve(ctx, alice.Token); !errors.Is(err, auth.ErrUnauthenticated) {
		t.Fatalf("the refused token is not kept: %v", err)
	}
	noSys := uiPrincipal(auth.ActorKindGitHub, bob, bob.Token, false, nil)
	if err := e.authz.Check(ctx, noSys, sys); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("no system: %v", err)
	}
}
