package auth_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// UT-11 (Spec 8.4 "Permission matrix"): each route of restapi.Routes() has
// the grant of the matrix: the System routes need System, the public
// routes need no credential, every EE operation has a row, and an extension
// operation without a row needs System (it fails closed).
func TestPermissionMatrixMatchesRoutes(t *testing.T) {
	for _, rt := range restapi.Routes() {
		n, known := auth.Permission(rt.Method, rt.Template)
		name := rt.Op + " " + rt.Method + " " + rt.Template
		if !rt.Ext && !known {
			t.Errorf("%s: an EE operation without a row of the matrix", name)
		}
		if public := rt.Gate == "none" || rt.Gate == "metrics"; public != n.Public {
			t.Errorf("%s: public %v, matrix %v", name, public, n.Public)
		}
		if !n.Public && rt.System != n.System {
			t.Errorf("%s: route System %v, matrix System %v", name, rt.System, n.System)
		}
		if !n.Public && !n.System && len(n.AnyOf) == 0 {
			t.Errorf("%s: a scoped row without a scope", name)
		}
	}
	if n, known := auth.Permission("GET", "/plumbline/v1/not-in-the-table"); known || !n.System {
		t.Fatal("an operation without a row must need System (Spec 8.4)")
	}
}

// UT-11: the matrix names each of the 35 operations of the MIT OpenAPI file
// (OD-3), with the grants of Spec 8.4.
func TestPermissionMatrixNamesEveryEEOperation(t *testing.T) {
	b, err := os.ReadFile("../../../third_party/mend/openapi-enterprise.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var oa struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := yaml.Unmarshal(b, &oa); err != nil {
		t.Fatal(err)
	}
	ops := 0
	for path, methods := range oa.Paths {
		for m := range methods {
			if !slices.Contains([]string{"get", "post", "put", "patch", "delete"}, m) {
				continue
			}
			ops++
			if _, known := auth.Permission(strings.ToUpper(m), path); !known {
				t.Errorf("%s %s has no row", strings.ToUpper(m), path)
			}
		}
	}
	if ops != 35 {
		t.Fatalf("the OpenAPI file has %d operations, want 35", ops)
	}
	for _, tc := range []struct {
		key  string
		want auth.Need
	}{
		{"GET /api/v1/orgs", auth.Need{AnyOf: []auth.Scope{auth.ScopeOrgWrite}, Filtered: true}},
		{"GET /api/v1/orgs/-/rate-limit", auth.Need{AnyOf: []auth.Scope{auth.ScopeOrgRead}, Filtered: true}},
		{"GET /api/v1/orgs/{org}/-/repos", auth.Need{AnyOf: []auth.Scope{auth.ScopeRepoRead, auth.ScopeOrgWrite}, Filtered: true}},
		{"POST /api/v1/repos/{orgRepo}/-/jobs/run", auth.Need{AnyOf: []auth.Scope{auth.ScopeRepoWrite, auth.ScopeOrgWrite}}},
		{"POST /api/v1beta1/repos/{orgRepo}/-/packages/graphql", auth.Need{AnyOf: []auth.Scope{auth.ScopeRepoWrite}}},
		{"GET /api/v1/orgs/{org}", auth.Need{AnyOf: []auth.Scope{auth.ScopeOrgWrite}}},
		{"POST /plumbline/v1/jobs/{jobId}/cancel", auth.Need{AnyOf: []auth.Scope{auth.ScopeRepoWrite, auth.ScopeOrgWrite}}},
		{"GET /plumbline/v1/repos/{orgRepo}/-/post-run", auth.Need{AnyOf: []auth.Scope{auth.ScopeRepoRead, auth.ScopeOrgWrite}}},
		{"DELETE /plumbline/v1/api-keys/{id}", auth.Need{System: true}},
		{"POST /system/v1/jobs/purge", auth.Need{System: true}},
		{"GET /metrics", auth.Need{Public: true}},
	} {
		m, path, _ := strings.Cut(tc.key, " ")
		got, _ := auth.Permission(m, path)
		if got.Public != tc.want.Public || got.System != tc.want.System || got.Filtered != tc.want.Filtered ||
			!slices.Equal(got.AnyOf, tc.want.AnyOf) {
			t.Errorf("%s: %+v, want %+v", tc.key, got, tc.want)
		}
	}
}
