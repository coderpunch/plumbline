package uiauth_test

import (
	"context"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
	fakegh "github.com/coderpunch/plumbline/internal/testfake/github"
	"github.com/coderpunch/plumbline/internal/uiauth"
)

// Spec 8.4 "Caches" ("The platform lookups of one request share one
// budget: the identity lookup, the permission lookups and the lookups of a
// list filter end 25 s after the start of the request, 5 s before the
// write deadline of 30 s"), Spec 7.1 (the Web UI has the same rules), M4
// round 4 M4R4-FP-1: the identity lookup of the stored GitHub token at the
// session check runs under the budget that the request context carries
// (restapi.WithLookupBudget), not under the request context alone. When
// the budget ends before GitHub answers, the session check does not wait
// and does not fail: the stored token is used unchecked (as for a GitHub
// that does not answer, M4R1-SEC-1), so the RBAC calls of the request map
// rbac-unavailable on their own.
func TestSessionCheckLookupBudget(t *testing.T) {
	const slow = 3 * time.Second
	for _, tc := range []struct {
		name string
		left time.Duration // of the budget at the request
	}{
		{"budget ends during the lookup", 200 * time.Millisecond},
		{"budget already ended", -time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, []string{"oidc", "github"})
			tok := func(u fakegh.User) *uiauth.PlatformTokenData {
				return &uiauth.PlatformTokenData{Token: u.Token, UserID: u.ID, Login: u.Login}
			}
			for _, s := range []struct{ mode, subject string }{{"oidc", "oidc:https://idp#l"}, {"github", "github:11"}} {
				u := other
				var groups []string
				if s.mode == "github" {
					u = octo
				} else {
					groups = []string{"view"}
				}
				c := e.session(s.mode, s.subject, groups, tok(u))
				// GitHub answers GET /user only after slow.
				e.gh.FailNextWith("GET /user", fakegh.Failure{Delay: slow})
				r := req("GET", "/ui/", c, nil, "")
				start := time.Now().Add(-restapi.AuthDeadline + tc.left)
				r = r.WithContext(restapi.WithLookupBudget(r.Context(), start))
				t0 := time.Now()
				rec, sn := e.do(r)
				if el := time.Since(t0); el >= slow {
					t.Fatalf("%s: the session check waited %v after the end of the budget", s.mode, el)
				}
				if rec.Code != 200 || !sn.called || sn.p == nil {
					t.Fatalf("%s: %d, pages %v", s.mode, rec.Code, e.pages)
				}
				if v, _, ok := auth.PlatformToken(sn.p); !ok || v != u.Token {
					t.Fatalf("%s: the stored token is not used unchecked", s.mode)
				}
			}
		})
	}
}

// Spec 8.4 "Caches": without a request budget (a caller other than the
// Web UI handler) the identity lookup still gets the budget AuthDeadline
// from its start; a GitHub that answers in time gives the checked user.
func TestSessionCheckWithoutBudget(t *testing.T) {
	e := newEnv(t, []string{"oidc", "github"})
	c := e.session("github", "github:11", nil, &uiauth.PlatformTokenData{Token: octo.Token, UserID: octo.ID, Login: octo.Login})
	rec, sn := e.do(req("GET", "/ui/", c, nil, "").WithContext(context.Background()))
	if rec.Code != 200 || sn.p == nil || sn.p.Platform == nil || sn.p.Platform.Login != octo.Login {
		t.Fatalf("%d %+v", rec.Code, sn.p)
	}
}
