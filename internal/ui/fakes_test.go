package ui

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// fakeAuth is the Auth of the tests: its middleware records the call and
// lets every request through; the context lookups return its fields.
type fakeAuth struct {
	calls   []string
	p       *auth.Principal
	s       *auth.Session
	csrf    string
	origins []string
	links   []SignInLink
	linkURL string
	// refuseUnsafe makes the middleware answer 403 to each method other
	// than GET and HEAD, as the origin, session and CSRF checks of the
	// uiauth service do for a foreign request (Spec 8.7 "Order of the UI
	// checks" steps 4 to 6).
	refuseUnsafe bool
}

func (f *fakeAuth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls = append(f.calls, "middleware")
		if f.refuseUnsafe && r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (f *fakeAuth) OAuthHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls = append(f.calls, "oauth "+r.URL.Path)
		w.WriteHeader(http.StatusFound)
	})
}
func (f *fakeAuth) PrincipalFrom(context.Context) *auth.Principal { return f.p }
func (f *fakeAuth) SessionFrom(context.Context) *auth.Session     { return f.s }
func (f *fakeAuth) CSRFTokenFrom(context.Context) string          { return f.csrf }
func (f *fakeAuth) FormActionOrigins(context.Context) []string    { return f.origins }
func (f *fakeAuth) SignOut(w http.ResponseWriter, _ *http.Request) {
	f.calls = append(f.calls, "sign-out")
}
func (f *fakeAuth) Unlink(w http.ResponseWriter, _ *http.Request) {
	f.calls = append(f.calls, "unlink")
}
func (f *fakeAuth) SignInLinks(ret string) []SignInLink {
	f.calls = append(f.calls, "links "+ret)
	return f.links
}
func (f *fakeAuth) LinkURL(ret string) string {
	if f.linkURL == "" {
		return ""
	}
	return f.linkURL + "?return=" + ret
}
func (f *fakeAuth) ListSessions(context.Context, string, int) ([]auth.Session, string, error) {
	return nil, "", nil
}
func (f *fakeAuth) DeleteSession(context.Context, *auth.Principal, string) error { return nil }

// fakeServices is the service layer of the tests: Authorize uses the
// static grants unless authErr is set; PoolImages returns pools.
type fakeServices struct {
	Services // nil: any other method panics
	authErr  error
	reqs     []auth.Requirement
	pools    []restapi.PoolImage
	poolsErr error
	// orgs and orgsErr are the answer of OrgsForUI; orgCalls counts its
	// calls.
	orgs     []restapi.UIOrg
	orgsErr  error
	orgCalls int
}

func (f *fakeServices) OrgsForUI(context.Context, *auth.Principal, restapi.OrgListQuery) (restapi.Page[restapi.UIOrg], error) {
	f.orgCalls++
	return restapi.Page[restapi.UIOrg]{Items: f.orgs}, f.orgsErr
}

func (f *fakeServices) Authorize(ctx context.Context, p *auth.Principal, req auth.Requirement) error {
	f.reqs = append(f.reqs, req)
	if f.authErr != nil {
		return f.authErr
	}
	return auth.StaticAuthorizer{}.Check(ctx, p, req)
}

func (f *fakeServices) PoolImages(context.Context) ([]restapi.PoolImage, error) {
	return f.pools, f.poolsErr
}

// newUI returns the handler and the *UI of o with the test defaults: the
// default configuration, the version v-test and a log buffer.
func newUI(t *testing.T, o Options) (http.Handler, *UI, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	if o.Config == nil {
		o.Config = config.Defaults()
	}
	if o.Version == "" {
		o.Version = "v-test"
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	o.Log = slog.New(slog.NewTextHandler(&logs, nil))
	h, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	rd, err := newRenderer(o.Config, o.Version, o.Log)
	if err != nil {
		t.Fatal(err)
	}
	return h, &UI{o: o, rd: rd}, &logs
}

// viewer, admin and noRole are principals of UI sessions.
func uiPrincipal(role string) *auth.Principal {
	s := &auth.Session{Mode: "oidc", Subject: "oidc:https://idp.example.com#u1", Roles: []string{role}}
	system, grants := auth.RoleGrants(role)
	return auth.NewUIPrincipal(s, system, grants, nil, "")
}
