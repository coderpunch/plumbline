package restapi

import (
	"net/http"
	"testing"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Spec 8.1 and Spec 8.4 "Caches": when the platform refuses a token at a
// scope refresh, the Authorizer returns ErrUnauthenticated and the request
// gets 401 without a body, on the System routes of /system and /plumbline,
// in both modes. A list filter (visible) fails the full request the same
// way.
func TestAuthorizeUnauthenticated(t *testing.T) {
	for _, mode := range []string{"strict", "ee"} {
		for _, path := range []string{"/system/v1/status", "/plumbline/v1/pools", "/system/v1/queues"} {
			o := testOptions(nil, testConfig(mode))
			o.Authenticator = fakeAuthn{}
			o.Authorizer = &fakeAuthz{err: auth.ErrUnauthenticated}
			w := do(New(o), "GET", path, "", "key")
			if w.Code != http.StatusUnauthorized || w.Body.Len() != 0 {
				t.Fatalf("%s %s: %d %q", mode, path, w.Code, w.Body.String())
			}
		}
	}
	o := testOptions(nil, testConfig("ee"))
	o.Authorizer = &fakeAuthz{err: auth.ErrUnauthenticated}
	h := New(o).(*Handler)
	ok, err := h.visible(&call{r: testRequest(), p: &auth.Principal{}, mode: apierr.ModeEE},
		auth.Requirement{AnyOf: []auth.Scope{auth.ScopeOrgRead}, Org: "coderpunch"})
	if _, unauth := err.(errUnauthenticated); ok || !unauth {
		t.Fatalf("visible: %v %v", ok, err)
	}
}

// Spec 8.3: a denied row of a System route carries its target. ServeHTTP
// runs the target function of the route before the authorization. Without
// a database (no row) the target has the spelling of the request;
// TestAssignmentTargetStoredName checks the stored name of a row.
func TestRouteTargets(t *testing.T) {
	for _, tc := range []struct{ method, path, op, target string }{
		{"PATCH", "/system/v1/queues/q-open", "updateWorkerQueue", "queue:q-open"},
		{"DELETE", "/system/v1/queues/q-open", "deleteWorkerQueue", "queue:q-open"},
		{"DELETE", "/system/v1/queues/main", "deleteWorkerQueue", "queue:main"},
		{"PATCH", "/system/v1/orgs/coderpunch/queue", "assignOrgQueue", "org:coderpunch"},
		{"DELETE", "/system/v1/orgs/group%2Fsub/queue", "clearOrgQueue", "org:group/sub"},
		{"PATCH", "/system/v1/repos/coderpunch/h3xinfra/queue", "assignRepoQueue", "repo:coderpunch/h3xinfra"},
		{"DELETE", "/system/v1/repos/coderpunch/h3xinfra/queue", "clearRepoQueue", "repo:coderpunch/h3xinfra"},
		{"DELETE", "/plumbline/v1/api-keys/0123456789abcdef", opRevokeAPIKey, "api-key:0123456789abcdef"},
		{"DELETE", "/plumbline/v1/api-keys/NOT-AN-ID", opRevokeAPIKey, ""},
	} {
		rt, params, _ := find(tc.path, tc.method)
		if rt == nil || rt.op != tc.op || rt.target == nil {
			t.Fatalf("%s %s: route %+v", tc.method, tc.path, rt)
		}
		c := &call{r: testRequest(), rt: rt, params: params}
		rt.target(&Handler{}, c)
		if c.target != tc.target {
			t.Errorf("%s %s: target %q, want %q", tc.method, tc.path, c.target, tc.target)
		}
	}
	// Every System route with an audit action and a path parameter has a
	// target function, except the routes whose handler reads the target
	// from the body (createWorkerQueue) or that have no parameter.
	for _, rt := range routes {
		if rt.system && rt.audit != "" && rt.target == nil {
			if rt.op == opRollbackRC || rt.op == opDeleteRC {
				continue // M2: the handler sets the target before the depot call
			}
			if rt, params, _ := find(examplePath(rt.template), rt.method); rt != nil && len(params) > 0 {
				t.Errorf("%s has a path parameter and no target function", rt.op)
			}
		}
	}
}

// examplePath fills the parameters of a template with sample values.
func examplePath(template string) string {
	r := []byte{}
	for i := 0; i < len(template); i++ {
		if template[i] == '{' {
			for template[i] != '}' {
				i++
			}
			r = append(r, "coderpunch/h3xinfra"...)
			continue
		}
		r = append(r, template[i])
	}
	return string(r)
}
