package rbac

import (
	"context"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Authorizer returns the Authorizer of Spec 8.4 over the static grants of
// static plus the platform scopes of a platform token with rbac.enabled.
// Check returns nil, auth.ErrForbidden, *auth.UnavailableError (the
// platform did not answer) or auth.ErrUnauthenticated (the platform refused
// the token at a refresh: the request gets 401, U-54).
func (g *GitHub) Authorizer(static auth.StaticAuthorizer) auth.Authorizer {
	return &authorizer{g: g, static: static}
}

type authorizer struct {
	g      *GitHub
	static auth.StaticAuthorizer
}

// platform reports whether p resolves platform RBAC (Spec 8.4 "Grants of
// each principal"): a platform token with rbac.enabled, or a UI session
// with a GitHub token (mode github or an account link) also with RBAC off
// (U-35 rule, Spec 8.5: rbac.enabled turns on only platform tokens on the
// REST API). An API key, the server secret and a platform token with RBAC
// off never do; a bypass user holds org:write@* statically, so the platform
// is not used.
func (a *authorizer) platform(p *auth.Principal) bool {
	if p == nil || p.Platform == nil {
		return false
	}
	switch {
	case p.Kind == auth.KindPlatformToken && a.g.o.Config.Enabled:
	case p.Kind == auth.KindUISession:
	default:
		return false
	}
	_, _, ok := auth.PlatformToken(p)
	return ok
}

// freshSystem reports whether a System check of p needs an identity entry
// younger than the rbac lifetime (Spec 8.4 "Caches"): a platform token (an
// allowlist user), and a session of the mode github, whose system comes
// only from the allowlist (Spec 8.4 UI user rules, U-35; Design choice: M4
// Q-24 applied at the System operation, as for a platform token). A UI
// session of the modes oidc and gateway has system from its role; its
// GitHub account link never gives system, so it needs no identity check.
func freshSystem(p *auth.Principal) bool {
	switch p.Kind {
	case auth.KindPlatformToken:
		return true
	case auth.KindUISession:
		_, _, ok := auth.PlatformToken(p)
		return ok && p.ActorKind == auth.ActorKindGitHub
	}
	return false
}

// Check implements auth.Authorizer (Spec 8.1, Spec 8.4).
//
//   - A System requirement needs p.System (RBAC never gives System,
//     EE-171). For a platform token (an allowlist user) and a session of
//     the mode github the identity entry counts only if it is younger than
//     the rbac lifetime; else GET /user runs again (Spec 8.4 "Caches").
//   - Else a static grant that holds one scope of req.AnyOf passes
//     (auth.StaticAuthorizer).
//   - Else, for a platform token with rbac.enabled, the platform scopes on
//     the repository and on the organization: one scope of req.AnyOf is
//     sufficient (EE-171).
func (a *authorizer) Check(ctx context.Context, p *auth.Principal, req auth.Requirement) error {
	if p == nil {
		return auth.ErrForbidden
	}
	if req.System {
		if !p.System {
			return auth.ErrForbidden
		}
		if freshSystem(p) {
			return a.g.freshIdentity(ctx, p)
		}
		return nil
	}
	if a.static.Check(ctx, p, req) == nil {
		return nil
	}
	ok, err := a.platformHolds(ctx, p, req.AnyOf, req.Org, req.Repo)
	if err != nil {
		return err
	}
	if !ok {
		return auth.ErrForbidden
	}
	return nil
}

// FilterOrgs implements auth.Authorizer: the organizations on which p holds
// one scope of anyOf, in the input order (U-34). A name without a scope is
// left out; a lookup without an answer fails the whole list (Spec 8.4 "List
// filters").
func (a *authorizer) FilterOrgs(ctx context.Context, p *auth.Principal, anyOf []auth.Scope, orgs []string) ([]string, error) {
	out := []string{}
	for _, o := range orgs {
		ok := staticHolds(p, anyOf, o, "")
		if !ok {
			var err error
			if ok, err = a.platformHolds(ctx, p, anyOf, o, ""); err != nil {
				return nil, err
			}
		}
		if ok {
			out = append(out, o)
		}
	}
	return out, nil
}

// FilterRepos implements auth.Authorizer: the repositories of org on which
// p holds one scope of anyOf, in the input order (U-34). With org:write on
// the organization, every repository stays (getOrgRepos, Spec 8.4); else
// each repository that is not in the cache costs one permission call. A
// lookup without an answer fails the whole list.
func (a *authorizer) FilterRepos(ctx context.Context, p *auth.Principal, anyOf []auth.Scope, org string, repos []string) ([]string, error) {
	out := []string{}
	plat := a.platform(p)
	needRepo, needOrg := needs(anyOf)
	orgOK := false
	if plat && (needOrg > 0 || needRepo > 0) {
		var err error
		if orgOK, err = a.orgOK(ctx, p, needRepo, needOrg, org); err != nil {
			return nil, err
		}
	}
	for _, r := range repos {
		ok := orgOK || staticHolds(p, anyOf, org, r)
		if !ok && plat && needRepo > 0 {
			var err error
			if ok, err = a.repoOK(ctx, p, needRepo, org, r); err != nil {
				return nil, err
			}
		}
		if ok {
			out = append(out, r)
		}
	}
	return out, nil
}

// staticHolds reports whether a static grant of p gives one scope of anyOf
// on org and repo ("" for the organization).
func staticHolds(p *auth.Principal, anyOf []auth.Scope, org, repo string) bool {
	if p == nil {
		return false
	}
	for _, s := range anyOf {
		r := repo
		if s == auth.ScopeOrgRead || s == auth.ScopeOrgWrite {
			r = ""
		}
		if auth.Holds(p, s, org, r) {
			return true
		}
	}
	return false
}

// needs returns the lowest repository level (1 repo:read, 2 repo:write)
// and the lowest organization level (1 org:read, 2 org:write) that one
// scope of anyOf asks for; 0 when anyOf has no scope of that kind.
func needs(anyOf []auth.Scope) (needRepo, needOrg int) {
	low := func(cur, v int) int {
		if cur == 0 || v < cur {
			return v
		}
		return cur
	}
	for _, s := range anyOf {
		switch s {
		case auth.ScopeRepoRead, auth.ScopeRepoWrite:
			needRepo = low(needRepo, repoLevel(s))
		case auth.ScopeOrgRead, auth.ScopeOrgWrite:
			needOrg = low(needOrg, orgLevel(s))
		}
	}
	return needRepo, needOrg
}

// platformHolds reports whether the platform scopes of p give one scope of
// anyOf on org and repo ("" for an organization operation). Plumbline takes
// the highest scope of the caller on the repository and on the organization
// (EE-171): the repository scope first, then the organization scope, where
// org:write includes repo:write on each repository (Spec 8.4).
func (a *authorizer) platformHolds(ctx context.Context, p *auth.Principal, anyOf []auth.Scope, org, repo string) (bool, error) {
	if !a.platform(p) || org == "" {
		return false, nil
	}
	needRepo, needOrg := needs(anyOf)
	if repo == "" {
		needRepo = 0
	}
	if needRepo > 0 {
		ok, err := a.repoOK(ctx, p, needRepo, org, repo)
		if ok || err != nil {
			return ok, err
		}
	}
	if needOrg > 0 || needRepo > 0 {
		return a.orgOK(ctx, p, needRepo, needOrg, org)
	}
	return false, nil
}

// orgOK reports whether the organization scope of p meets needOrg, or gives
// the repository level needRepo through org:write.
func (a *authorizer) orgOK(ctx context.Context, p *auth.Principal, needRepo, needOrg int, org string) (bool, error) {
	token, sum, _ := auth.PlatformToken(p)
	s, err := a.g.orgScope(ctx, token, sum, org)
	if err != nil {
		return false, err
	}
	return (needOrg > 0 && orgLevel(s) >= needOrg) || (needRepo > 0 && s == auth.ScopeOrgWrite), nil
}

// repoOK reports whether the repository scope of p meets needRepo. A public
// repository gives repo:read to every caller with a valid token, without a
// call (Spec 8.4, EE-172).
func (a *authorizer) repoOK(ctx context.Context, p *auth.Principal, needRepo int, org, repo string) (bool, error) {
	if needRepo == 1 && a.g.o.Visibility != nil {
		public, err := a.g.o.Visibility.Public(ctx, org, repo)
		if err != nil {
			return false, err
		}
		if public {
			return true, nil
		}
	}
	token, sum, _ := auth.PlatformToken(p)
	s, err := a.g.repoScope(ctx, token, sum, p.Platform.Login, org, repo)
	if err != nil {
		return false, err
	}
	return repoLevel(s) >= needRepo, nil
}
