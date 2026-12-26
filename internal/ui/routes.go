package ui

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Grant is the server check of a route (Spec 8.4, Spec 8.6 "The server
// checks each grant"; M4 plan Section 2.6). The framework of group G3
// applies it; a handler checks the scope on the named organization or
// repository through the service layer.
type Grant uint8

const (
	GrantPublic    Grant = iota // no session (static files, sign-in; M4 Q-31)
	GrantSession                // any valid session
	GrantAnyScope               // any scope; no role: 303 /ui/account (M4 Q-16)
	GrantOrgAny                 // any scope on the organization
	GrantOrgWrite               // org:write
	GrantRepoRead               // repo:read or org:write
	GrantRepoWrite              // repo:write or org:write
	GrantSystem                 // the system grant
	GrantScoped                 // any scope; no role: the 403 page (About; Spec 8.6 rules, M4 Q-16)
)

// Params are the escaped path parameters of a route, by name. param and
// orgRepoParam decode them.
type Params map[string]string

// handlerFunc is the handler of one route.
type handlerFunc func(u *UI, w http.ResponseWriter, r *http.Request, ps Params)

// route is one row of the route table of the M4 plan (Section 2.6).
type route struct {
	method   string
	template string // the path template: the metric label route (Spec 10.4.2)
	grant    Grant
	csrf     bool // a POST with the CSRF token (Spec 8.7)
	serve    handlerFunc
}

// routes is the route table of /ui (Spec 8.6 "Screens" and the action
// paths; M4 Q-14). The /oauth paths go to Auth.OAuthHandler (oauthPaths).
// init fills it: the handlers log with RouteOf, which reads the table.
var routes []route

func init() {
	routes = []route{
		{http.MethodGet, "/ui/static/{name}", GrantPublic, false, (*UI).static},
		{http.MethodGet, "/ui/sign-in", GrantPublic, false, (*UI).signIn},
		{http.MethodGet, "/ui/account", GrantSession, false, (*UI).account},
		{http.MethodPost, "/ui/account/unlink", GrantSession, true, (*UI).unlink},
		{http.MethodPost, "/ui/sign-out", GrantSession, true, (*UI).signOut},
		{http.MethodGet, "/ui/about", GrantScoped, false, (*UI).about},
		{http.MethodGet, "/ui/", GrantAnyScope, false, (*UI).orgs},
		{http.MethodGet, "/ui/orgs/{org}", GrantOrgAny, false, (*UI).repos},
		{http.MethodGet, "/ui/orgs/{org}/-/report", GrantOrgWrite, false, (*UI).orgReport},
		{http.MethodGet, "/ui/orgs/{org}/-/libyears", GrantOrgWrite, false, (*UI).orgLibYears},
		{http.MethodGet, "/ui/orgs/{org}/-/packages", GrantOrgWrite, false, (*UI).orgPackages},
		{http.MethodPost, "/ui/orgs/{org}/-/packages/jobs", GrantOrgWrite, true, (*UI).runOrgPackageJobs},
		{http.MethodGet, "/ui/packages", GrantSystem, false, (*UI).packages},
		{http.MethodPost, "/ui/packages/jobs", GrantSystem, true, (*UI).runPackageJobs},
		{http.MethodGet, "/ui/repos/{orgRepo}/-/libyears", GrantRepoRead, false, (*UI).repoLibYears},
		{http.MethodGet, "/ui/repos/{orgRepo}/-/pulls", GrantRepoRead, false, (*UI).pulls},
		{http.MethodGet, "/ui/repos/{orgRepo}/-/jobs", GrantRepoRead, false, (*UI).jobs},
		{http.MethodPost, "/ui/repos/{orgRepo}/-/jobs/run", GrantRepoWrite, true, (*UI).runJob},
		{http.MethodGet, "/ui/repos/{orgRepo}/-/jobs/{jobId}", GrantRepoRead, false, (*UI).jobLog},
		{http.MethodGet, "/ui/repos/{orgRepo}/-/jobs/{jobId}/log", GrantRepoRead, false, (*UI).jobLogDownload},
		{http.MethodGet, "/ui/repos/{orgRepo}/-/jobs/{jobId}/log/stream", GrantRepoRead, false, (*UI).jobLogStream},
		{http.MethodPost, "/ui/repos/{orgRepo}/-/jobs/{jobId}/cancel", GrantRepoWrite, true, (*UI).cancelJob},
		{http.MethodGet, "/ui/repos/{orgRepo}/-/dashboard", GrantRepoRead, false, (*UI).dashboard},
		{http.MethodGet, "/ui/admin/queues", GrantSystem, false, (*UI).adminQueues},
		{http.MethodPost, "/ui/admin/queues", GrantSystem, true, (*UI).createQueue},
		{http.MethodPost, "/ui/admin/queues/{name}/update", GrantSystem, true, (*UI).updateQueue},
		{http.MethodPost, "/ui/admin/queues/{name}/delete", GrantSystem, true, (*UI).deleteQueue},
		{http.MethodPost, "/ui/admin/assignments/org/{org}", GrantSystem, true, (*UI).assignOrg},
		{http.MethodPost, "/ui/admin/assignments/repo/{org}/{repo}", GrantSystem, true, (*UI).assignRepo},
		{http.MethodGet, "/ui/admin/limits", GrantSystem, false, (*UI).adminLimits},
		{http.MethodPost, "/ui/admin/limits/purge", GrantSystem, true, (*UI).purgeDepot},
		{http.MethodGet, "/ui/admin/api-keys", GrantSystem, false, (*UI).adminKeys},
		{http.MethodPost, "/ui/admin/api-keys", GrantSystem, true, (*UI).createKey},
		{http.MethodPost, "/ui/admin/api-keys/{id}/revoke", GrantSystem, true, (*UI).revokeKey},
		{http.MethodGet, "/ui/admin/sessions", GrantSystem, false, (*UI).adminSessions},
		{http.MethodPost, "/ui/admin/sessions/{handle}/delete", GrantSystem, true, (*UI).deleteSession},
		{http.MethodGet, "/ui/admin/audit", GrantSystem, false, (*UI).adminAudit},
	}
}

// oauthPaths are the paths of Auth.OAuthHandler (Spec 8.5; M4 Q-14), all
// GET; each is its own metric route.
var oauthPaths = []string{
	"/oauth/oidc/start", "/oauth/oidc/callback",
	"/oauth/github/start", "/oauth/github/link", "/oauth/github/callback",
}

// RouteInfo describes one route of the UI table (tests, metrics).
type RouteInfo struct {
	Method, Template string
	Grant            Grant
	CSRF             bool
}

// Routes returns the route table of /ui in match order.
func Routes() []RouteInfo {
	out := make([]RouteInfo, 0, len(routes))
	for _, rt := range routes {
		out = append(out, RouteInfo{Method: rt.method, Template: rt.template, Grant: rt.grant, CSRF: rt.csrf})
	}
	return out
}

// match matches the escaped path p against the template t. {orgRepo}
// takes one or more segments up to the next "-" segment (Spec 7.2 rule 3:
// the name can contain /); every other parameter takes one non-empty
// segment.
func match(t, p string) (Params, bool) {
	ts, ps := strings.Split(t, "/"), strings.Split(p, "/")
	var out Params
	for len(ts) > 0 {
		seg := ts[0]
		if len(ps) == 0 {
			return nil, false
		}
		switch {
		case seg == "{orgRepo}":
			end := slices.Index(ps, "-")
			if end < 2 || len(ts) < 2 || ts[1] != "-" {
				return nil, false
			}
			if slices.Contains(ps[:end], "") {
				return nil, false
			}
			out = setParam(out, "orgRepo", strings.Join(ps[:end], "/"))
			ts, ps = ts[1:], ps[end:]
			continue
		case strings.HasPrefix(seg, "{"):
			if ps[0] == "" {
				return nil, false
			}
			out = setParam(out, strings.Trim(seg, "{}"), ps[0])
		case seg != ps[0]:
			return nil, false
		}
		ts, ps = ts[1:], ps[1:]
	}
	return out, len(ps) == 0
}

func setParam(ps Params, k, v string) Params {
	if ps == nil {
		ps = Params{}
	}
	ps[k] = v
	return ps
}

// find returns the route of the escaped path and the method; HEAD uses the
// GET route. A path that a route matches with another method gives the
// allowed methods.
func find(path, method string) (*route, Params, []string) {
	var allow []string
	for i := range routes {
		rt := &routes[i]
		ps, ok := match(rt.template, path)
		if !ok {
			continue
		}
		if rt.method == method || (method == http.MethodHead && rt.method == http.MethodGet) {
			return rt, ps, nil
		}
		if !slices.Contains(allow, rt.method) {
			allow = append(allow, rt.method)
		}
	}
	return nil, nil, allow
}

// RouteOf is the route template of a request of /ui or /oauth for the
// label route of plumbline_http_requests_total (Spec 10.4.2), or "other".
func RouteOf(r *http.Request) string {
	p := r.URL.EscapedPath()
	if slices.Contains(oauthPaths, p) {
		return p
	}
	for i := range routes {
		if _, ok := match(routes[i].template, p); ok {
			return routes[i].template
		}
	}
	return "other"
}

// unescapeSegment decodes one escaped path segment one time.
func unescapeSegment(s string) (string, error) { return url.PathUnescape(s) }

// param returns the decoded path parameter name; ok is false when it does
// not decode or is empty. The path check of the chain (badPath) has
// already refused an encoded "/", "\", "." and "..".
func param(ps Params, name string) (string, bool) {
	v, err := unescapeSegment(ps[name])
	if err != nil || v == "" {
		return "", false
	}
	return v, true
}

// orgRepoParam returns the decoded orgRepo of the path, its organization
// (all segments but the last) and its repository name (the last segment;
// Spec 8.3: "the last segment is always the repository").
func orgRepoParam(ps Params) (orgRepo, org, repo string, ok bool) {
	segs := strings.Split(ps["orgRepo"], "/")
	if len(segs) < 2 {
		return "", "", "", false
	}
	for i, s := range segs {
		d, err := unescapeSegment(s)
		if err != nil || d == "" || d == "-" {
			return "", "", "", false
		}
		segs[i] = d
	}
	n := len(segs) - 1
	return strings.Join(segs, "/"), strings.Join(segs[:n], "/"), segs[n], true
}

// routeCtx is the matched route of a request; the token-refused retry of
// fail runs it once more (Spec 8.5).
type routeCtx struct {
	rt      *route
	ps      Params
	retried bool
	placed  bool // the request holds a place of the pages (dispatch)
}

type routeKey struct{}

func withRoute(ctx context.Context, rc *routeCtx) context.Context {
	return context.WithValue(ctx, routeKey{}, rc)
}

func routeFrom(ctx context.Context) *routeCtx {
	rc, _ := ctx.Value(routeKey{}).(*routeCtx)
	return rc
}

// serve is step 7 of Spec 8.7 "Order of the UI checks" (the route: the 404
// page for an unknown path, 405 with Allow for a wrong method) and hands
// the request to dispatch (steps 8 and 9). /oauth goes to
// Auth.OAuthHandler.
func (u *UI) serve(w http.ResponseWriter, r *http.Request) {
	r = withScopeMemo(r)
	path := r.URL.EscapedPath()
	if strings.HasPrefix(path, "/oauth/") {
		if u.o.Auth == nil {
			u.errorPage(w, r, http.StatusNotFound)
			return
		}
		u.o.Auth.OAuthHandler().ServeHTTP(w, r)
		return
	}
	rt, ps, allow := find(path, r.Method)
	switch {
	case rt == nil && len(allow) > 0:
		w.Header().Set("Allow", strings.Join(allow, ", "))
		u.errorPage(w, r, http.StatusMethodNotAllowed)
	case rt == nil:
		u.errorPage(w, r, http.StatusNotFound)
	default:
		u.dispatch(w, r.WithContext(withRoute(r.Context(), &routeCtx{rt: rt, ps: ps})), rt, ps)
	}
}

// dispatch runs step 8 (authorization: the 403 page) and step 9 (the
// handler) of Spec 8.7 "Order of the UI checks". After the authorization,
// a page takes one of the places of the pages and keeps it until its
// handler returns, which is after the page is written (Spec 8.6 "Memory of
// the pages"); a request that gets no place in time gets the 503 page with
// Retry-After. The second run of a route after a refused token
// (tokenRefused) runs inside the first one and uses its place: a second
// place could wait for the first one forever.
func (u *UI) dispatch(w http.ResponseWriter, r *http.Request, rt *route, ps Params) {
	if !u.authorize(w, r, rt, ps) {
		return
	}
	rc := routeFrom(r.Context())
	if isPage(rt) && (rc == nil || !rc.placed) {
		if !u.places.Take(r.Context()) {
			w.Header().Set("Retry-After", strconv.Itoa(pageRetryAfter))
			u.errorPageWith(w, r, http.StatusServiceUnavailable, tooManyPages, "")
			return
		}
		// The page is in memory until it is written; the write deadline of
		// guard ends the write to a slow client.
		defer u.places.Leave()
		if rc != nil {
			rc.placed = true
		}
	}
	rt.serve(u, w, r, ps)
}

// authorize checks the grant of the route (Spec 8.4, Spec 8.6 "The server
// checks each grant"). It answers the refusal itself and returns false.
//
//   - GrantPublic: no check.
//   - GrantSession: a session (the Auth middleware made sure of it).
//   - GrantAnyScope: a principal without any scope (hasScope: a role,
//     the system grant, or a GitHub scope; a token alone is none) gets 303
//     to /ui/account (Spec 8.6 rules); a fault of the GitHub read gets its
//     error page (fail).
//   - GrantOrgAny, GrantScoped: a principal without any scope gets the 403
//     page (Spec 8.6 rules: "Each other screen gives this user the 403
//     page"); for GrantOrgAny the service layer filters the repositories
//     (Spec 8.4 "List filters").
//   - GrantOrgWrite, GrantRepoRead, GrantRepoWrite: the scopes of Spec 8.6
//     on the organization or repository of the path.
//   - GrantSystem: the system grant. For a POST System action, a caller
//     without it gets the 403 page before the handler reads the form
//     (Spec 8.7 "Order of the UI checks": step 8 before step 9), and
//     systemDenied runs the service operation of the route, which refuses
//     it and writes the denied audit row with its target (Spec 8.3: "A
//     System operation of the table that gets 403 writes one row with the
//     result denied").
func (u *UI) authorize(w http.ResponseWriter, r *http.Request, rt *route, ps Params) bool {
	if rt.grant == GrantPublic {
		return true
	}
	p := u.principal(r)
	if p == nil {
		u.unauthorized(w, r)
		return false
	}
	var req auth.Requirement
	switch rt.grant {
	case GrantSession:
		return true
	case GrantAnyScope, GrantOrgAny, GrantScoped:
		ok, err := u.hasScope(r)
		switch {
		case err != nil:
			u.fail(w, r, err)
		case !ok && rt.grant == GrantAnyScope:
			http.Redirect(w, r, accountPath, http.StatusSeeOther)
		case !ok:
			u.errorPage(w, r, http.StatusForbidden)
		}
		return err == nil && ok
	case GrantOrgWrite:
		org, ok := param(ps, "org")
		if !ok {
			u.errorPage(w, r, http.StatusNotFound)
			return false
		}
		req = auth.Requirement{AnyOf: []auth.Scope{auth.ScopeOrgWrite}, Org: org}
	case GrantRepoRead, GrantRepoWrite:
		_, org, repo, ok := orgRepoParam(ps)
		if !ok {
			u.errorPage(w, r, http.StatusNotFound)
			return false
		}
		scope := auth.ScopeRepoRead
		if rt.grant == GrantRepoWrite {
			scope = auth.ScopeRepoWrite
		}
		req = auth.Requirement{AnyOf: []auth.Scope{scope, auth.ScopeOrgWrite}, Org: org, Repo: repo}
	case GrantSystem:
		req = auth.Requirement{System: true}
	}
	if u.o.Services == nil {
		u.fail(w, r, errNoServices)
		return false
	}
	err := u.o.Services.Authorize(r.Context(), p, req)
	if err != nil && rt.grant == GrantSystem && rt.method != http.MethodGet && errors.Is(err, auth.ErrForbidden) {
		err = u.systemDenied(r, rt, ps)
	}
	if err != nil {
		u.fail(w, r, err)
		return false
	}
	return true
}

// errDeniedRan is the fault of a System action whose service operation did
// not refuse a caller that Authorize refused.
var errDeniedRan = errors.New("ui: the service operation did not refuse a caller without the system grant")

// systemDenied runs the service operation of the POST System route rt for a
// caller that Authorize refused, with the target of the path and the form
// as it is (no form check): the operation checks the system grant first,
// refuses the call with auth.ErrForbidden and writes its denied audit row
// (Spec 8.3). Both checks use the same Authorizer and principal, so the
// operation refuses too; a nil error is a fault (errDeniedRan).
func (u *UI) systemDenied(r *http.Request, rt *route, ps Params) error {
	ctx, p, svc := r.Context(), u.principal(r), u.o.Services
	pv := func(name string) string {
		v, _ := param(ps, name)
		return v
	}
	field := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	var err error
	switch rt.template {
	case "/ui/admin/queues":
		_, err = svc.CreateQueue(ctx, p, restapi.QueueInput{Name: field("name")})
	case "/ui/admin/queues/{name}/update":
		_, err = svc.UpdateQueue(ctx, p, pv("name"), restapi.QueueUpdate{})
	case "/ui/admin/queues/{name}/delete":
		err = svc.DeleteQueue(ctx, p, pv("name"))
	case "/ui/admin/assignments/org/{org}":
		if field("action") == "clear" {
			err = svc.ClearOrg(ctx, p, pv("org"))
		} else {
			err = svc.AssignOrg(ctx, p, pv("org"), field("queue"))
		}
	case "/ui/admin/assignments/repo/{org}/{repo}":
		if field("action") == "clear" {
			err = svc.ClearRepo(ctx, p, pv("org")+"/"+pv("repo"))
		} else {
			err = svc.AssignRepo(ctx, p, pv("org")+"/"+pv("repo"), field("queue"))
		}
	case "/ui/admin/limits/purge":
		_, err = svc.PurgeDepot(ctx, p, restapi.DepotPurgeInput{})
	case "/ui/admin/api-keys":
		_, err = svc.CreateAPIKey(ctx, p, restapi.APIKeyInput{Name: field("name")})
	case "/ui/admin/api-keys/{id}/revoke":
		_, err = svc.RevokeAPIKey(ctx, p, pv("id"))
	case "/ui/packages/jobs":
		// Spec 8.3: the denied row package-jobs.enqueue with the decoded
		// target of the form (M5 Q-34, Q-37).
		_ = r.ParseForm() // a form that does not parse gives empty fields: a NULL target
		_, err = svc.EnqueuePackageJobs(ctx, p, "", packageTrigger(r.PostForm), restapi.RequestIDFrom(ctx))
	case "/ui/admin/sessions/{handle}/delete":
		if u.o.Auth == nil {
			return errNoAuth
		}
		err = u.o.Auth.DeleteSession(ctx, p, pv("handle"))
	default:
		// A route without an operation: the refusal of Authorize.
		return auth.ErrForbidden
	}
	if err == nil {
		u.o.Log.Error(errDeniedRan.Error(), "route", rt.template, "requestId", restapi.RequestIDFrom(r.Context()))
		return errDeniedRan
	}
	return err
}

// scopeKey is the context key of the scope memo of a request.
type scopeKey struct{}

// scopeMemo holds the answer of hasScope for one principal of one request:
// the authorization, the navigation and the Account page read it once
// (the token-refused retry of fail brings another principal).
type scopeMemo struct {
	p   *auth.Principal
	ok  bool
	err error
}

// withScopeMemo gives the request an empty scope memo.
func withScopeMemo(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), scopeKey{}, &scopeMemo{}))
}

// hasScope reports whether the principal of the request holds a scope
// (Spec 8.4: "A user without a role and without a GitHub scope gets the
// Account page at /ui/, and the 403 page on each other screen"; Spec 8.5
// "Group map": "unless a GitHub account link gives scopes"): the system
// grant or a static grant (a role, the bypass list) without a GitHub read;
// else a GitHub token whose GitHub map gives a scope on an installed
// organization or one of its repositories. A token alone is not a scope.
//
// Design choice: the GitHub part is the rule of the Organizations screen,
// OrgsForUI with one row (the visible and anyVisibleRepo checks with the
// rbac caches): a user with a GitHub scope is one whose Organizations
// screen lists an organization. The answer is kept for the request, so the
// authorization, the navigation and the Account page read it once.
func (u *UI) hasScope(r *http.Request) (bool, error) {
	p := u.principal(r)
	switch {
	case p == nil:
		return false, nil
	case p.System || len(p.Grants) > 0:
		return true, nil
	}
	if _, _, token := auth.PlatformToken(p); !token {
		return false, nil
	}
	m, _ := r.Context().Value(scopeKey{}).(*scopeMemo)
	if m != nil && m.p == p {
		return m.ok, m.err
	}
	ok, err := u.githubScope(r.Context(), p)
	if m != nil {
		*m = scopeMemo{p: p, ok: ok, err: err}
	}
	return ok, err
}

// githubScope reports whether the GitHub map gives p a scope: the
// Organizations screen of p lists an organization. auth.ErrForbidden (no
// list access, U-34) is no scope.
func (u *UI) githubScope(ctx context.Context, p *auth.Principal) (bool, error) {
	if u.o.Services == nil {
		return false, errNoServices
	}
	page, err := u.o.Services.OrgsForUI(ctx, p, restapi.OrgListQuery{Limit: 1})
	switch {
	case errors.Is(err, auth.ErrForbidden):
		return false, nil
	case err != nil:
		return false, err
	}
	return len(page.Items) > 0, nil
}

// knownScope is hasScope for the navigation and the Account page: a fault
// of the GitHub read counts as no scope (the navigation is not the control;
// the server checks each grant, Spec 8.6 "Screens").
func (u *UI) knownScope(r *http.Request) bool {
	ok, err := u.hasScope(r)
	return ok && err == nil
}

// signOut is POST /ui/sign-out: the sign-out of the uiauth service (Spec
// 8.5; M4 Q-14).
func (u *UI) signOut(w http.ResponseWriter, r *http.Request, _ Params) {
	if u.o.Auth == nil {
		u.fail(w, r, errNoAuth)
		return
	}
	u.o.Auth.SignOut(w, r)
}

// unlink is POST /ui/account/unlink: the unlink of the GitHub account
// (Spec 8.5; M4 Q-14).
func (u *UI) unlink(w http.ResponseWriter, r *http.Request, _ Params) {
	if u.o.Auth == nil {
		u.fail(w, r, errNoAuth)
		return
	}
	u.o.Auth.Unlink(w, r)
}
