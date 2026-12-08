package restapi

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/apikey"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// The test helpers of the G5 operations (API keys, audit list, pools; M3
// plan C-11: each group has its own helpers file).

// g5Now is the clock of the G5 handlers.
var g5Now = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

// principalAuth authenticates each request with an Authorization header as
// p (the Authenticator seam of Options).
type principalAuth struct{ p *auth.Principal }

// AuthenticateUI implements auth.Authenticator (Spec 8.1): the REST tests
// send no UI request.
func (principalAuth) AuthenticateUI(context.Context, *http.Request) (*auth.Principal, *auth.Session, error) {
	return nil, nil, auth.ErrUnauthenticated
}

func (a principalAuth) AuthenticateAPI(_ context.Context, r *http.Request) (*auth.Principal, error) {
	if r.Header.Get("Authorization") == "" {
		return nil, auth.ErrUnauthenticated
	}
	return a.p, nil
}

// keyPrincipal is the principal of an API key with the scopes (Spec 8.3).
func keyPrincipal(t *testing.T, id string, scopes ...string) *auth.Principal {
	t.Helper()
	grants, system, err := apikey.ParseScopes(scopes)
	if err != nil {
		t.Fatal(err)
	}
	return &auth.Principal{Kind: auth.KindAPIKey, Subject: "api-key:" + id, ActorKind: auth.KindAPIKey,
		System: system, Grants: grants}
}

// g5Handler is a handler on the database of e in mode, with the key store,
// the clock g5Now and, if p is not nil, the principal p for each request
// with an Authorization header. cfg nil is testConfig(mode).
func g5Handler(e *env, mode string, cfg *config.Config, p *auth.Principal) http.Handler {
	if cfg == nil {
		cfg = testConfig(mode)
	}
	o := testOptions(e.API, cfg)
	o.Keys = &apikey.Store{Pool: e.API, Now: func() time.Time { return g5Now }}
	o.Now = func() time.Time { return g5Now }
	if p != nil {
		o.Authenticator = principalAuth{p: p}
	}
	return New(o)
}

// g5Audit is one audit_log row.
type g5Audit struct {
	ID                               int64
	At                               time.Time
	Actor, ActorKind, Action, Result string
	Target                           *string
	Details                          map[string]any
}

// g5Audits returns the audit rows of action, oldest first; action "" gives
// all rows.
func g5Audits(t *testing.T, e *env, action string) []g5Audit {
	t.Helper()
	rows, err := e.Admin.Query(context.Background(), `SELECT id, at, actor, actor_kind, action, result, target, details
  FROM plumbline.audit_log WHERE $1 = '' OR action = $1 ORDER BY id`, action)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []g5Audit
	for rows.Next() {
		var a g5Audit
		if err := rows.Scan(&a.ID, &a.At, &a.Actor, &a.ActorKind, &a.Action, &a.Result, &a.Target, &a.Details); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func strOf(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}
