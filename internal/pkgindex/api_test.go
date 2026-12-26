package pkgindex

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// Spec 7.7 "Pagination": f is the hash of the filters and of the scope;
// the scope part names the kind and the ID.
func TestScopeCanonical(t *testing.T) {
	for _, tc := range []struct {
		s    Scope
		want string
	}{
		{Scope{Kind: ScopeSystem}, "system"},
		{Scope{Kind: ScopeOrg, OrgID: 7}, "org:7"},
		{Scope{Kind: ScopeRepo, OrgID: 7, RepoID: 9}, "repo:9"},
		{Scope{Kind: ScopeEmpty}, "empty"},
		{Scope{}, "empty"},
	} {
		if got := tc.s.Canonical(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.s, got, tc.want)
		}
	}
}

// Spec 7.7 "Pagination": a cursor with other filters gets INVALID_CURSOR,
// so the canonical filter separates an absent argument, an empty string and
// each argument; it has a fixed order.
func TestFilterCanonical(t *testing.T) {
	s := func(v string) *string { return &v }
	b := func(v bool) *bool { return &v }
	if got, want := (UsageFilter{}).Canonical(), `{"datasource":null,"packageName":null,"packageNameContains":null,"registryUrl":null,"currentValue":null,"currentDigest":null,"lockedVersion":null,"abandoned":null,"deprecated":null,"replacementAvailable":null}`; got != want {
		t.Fatalf("empty UsageFilter: %s", got)
	}
	if got, want := (PackageFilter{}).Canonical(), `{"packageNameContains":null,"registryUrl":null,"abandoned":null,"deprecated":null,"replacementAvailable":null}`; got != want {
		t.Fatalf("empty PackageFilter: %s", got)
	}
	seen := map[string]string{}
	for name, f := range map[string]UsageFilter{
		"none":             {},
		"empty datasource": {Datasource: s("")},
		"datasource":       {Datasource: s("npm")},
		"packageName":      {PackageName: s("npm")},
		"contains":         {PackageNameContains: s("npm")},
		"registry":         {RegistryURL: s("npm")},
		"currentValue":     {CurrentValue: s("npm")},
		"digest":           {CurrentDigest: s("npm")},
		"locked":           {LockedVersion: s("npm")},
		"abandoned true":   {Abandoned: b(true)},
		"abandoned false":  {Abandoned: b(false)},
		"deprecated":       {Deprecated: b(true)},
		"replacement":      {ReplacementAvailable: b(true)},
		"quote":            {Datasource: s(`a","packageName":"b`)},
	} {
		c := f.Canonical()
		if other, dup := seen[c]; dup {
			t.Errorf("%s and %s have the same canonical filter %s", name, other, c)
		}
		seen[c] = name
		if !json.Valid([]byte(c)) {
			t.Errorf("%s: not JSON: %s", name, c)
		}
	}
}

// Spec 7.7 "Transport and limits" (Design choice: M5 Q-30): the response
// media type follows the Accept header.
func TestResponseContentType(t *testing.T) {
	for _, tc := range []struct {
		accept []string
		want   string
	}{
		{nil, ContentTypeJSON},
		{[]string{"application/json"}, ContentTypeJSON},
		{[]string{"*/*"}, ContentTypeJSON},
		{[]string{"application/graphql-response+json"}, ContentTypeGraphQL},
		{[]string{"application/json, application/graphql-response+json;q=0.9"}, ContentTypeGraphQL},
		{[]string{"Application/GraphQL-Response+JSON"}, ContentTypeGraphQL},
		{[]string{"text/html", "application/graphql-response+json"}, ContentTypeGraphQL},
		{[]string{"application/graphql-response+json;q=0"}, ContentTypeJSON},
		{[]string{"application/graphql-response+jsonx"}, ContentTypeJSON},
	} {
		r := httptest.NewRequest("POST", "/system/v1beta1/packages/graphql", nil)
		for _, a := range tc.accept {
			r.Header.Add("Accept", a)
		}
		if got := ResponseContentType(r); got != tc.want {
			t.Errorf("Accept %q: %q, want %q", tc.accept, got, tc.want)
		}
	}
	if ContentTypeGraphQL != "application/graphql-response+json; charset=utf-8" {
		t.Fatalf("ContentTypeGraphQL = %q (Spec 7.2 header table)", ContentTypeGraphQL)
	}
}

// Spec 7.7 "Request errors" (Design choice: M5 Q-23): a bad path on the
// GraphQL operations gets 400 with a GraphqlResponse without data and
// extensions.code BAD_REQUEST, with the negotiated media type.
func TestWriteBadRequest(t *testing.T) {
	for _, accept := range []string{"", MediaTypeGraphQLResponse} {
		r := httptest.NewRequest("POST", "/api/v1beta1/orgs/-/-/packages/graphql", nil)
		if accept != "" {
			r.Header.Set("Accept", accept)
		}
		w := httptest.NewRecorder()
		WriteBadRequest(w, r, `bad "org"`)
		if w.Code != 400 {
			t.Fatalf("status %d", w.Code)
		}
		want := ContentTypeJSON
		if accept != "" {
			want = ContentTypeGraphQL
		}
		if ct := w.Header().Get("Content-Type"); ct != want {
			t.Errorf("Accept %q: Content-Type %q, want %q", accept, ct, want)
		}
		if got := w.Body.String(); got != `{"errors":[{"message":"bad \"org\"","extensions":{"code":"BAD_REQUEST"}}]}` {
			t.Errorf("body %s", got)
		}
	}
}

// Spec 7.7 "Pagination", "Memory budget": the size of a usage counts each
// value of the usage and of its update targets, so a new field cannot stay
// out of the limits.
func TestBytesCountsEachValue(t *testing.T) {
	const n = 1000
	grow := func(name string, v reflect.Value, size func() int) {
		t.Helper()
		for i := range v.NumField() {
			f, before := v.Field(i), size()
			switch s := strings.Repeat("x", n); f.Interface().(type) {
			case string:
				f.SetString(s)
			case *string:
				f.Set(reflect.ValueOf(&s))
			default:
				continue
			}
			if d := size() - before; d < n || d > n+2 {
				t.Errorf("%s.%s: %d bytes more for a value of %d bytes", name, v.Type().Field(i).Name, d, n)
			}
		}
	}
	var u Usage
	grow("Usage", reflect.ValueOf(&u).Elem(), u.Bytes)
	u = Usage{UpdateTargets: make([]UpdateTarget, 2)}
	grow("UpdateTarget", reflect.ValueOf(&u.UpdateTargets[1]).Elem(), u.Bytes)
	var p PackageSummary
	grow("PackageSummary", reflect.ValueOf(&p).Elem(), p.Bytes)
	if one, two := (&Usage{UpdateTargets: make([]UpdateTarget, 1)}).Bytes(), (&Usage{UpdateTargets: make([]UpdateTarget, 2)}).Bytes(); two-one < 512 {
		t.Errorf("an empty update target has %d bytes", two-one)
	}
}
