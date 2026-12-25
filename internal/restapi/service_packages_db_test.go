package restapi

import (
	"context"
	"errors"
	"testing"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// pkgService is a Service on the database of e with the package store st.
func pkgService(e *env, st pkgindex.Store) *Service {
	o := testOptions(e.API, testConfig("strict"))
	o.Packages = st
	return NewHandler(o).Service()
}

// wantAPICode checks that err is an *apierr.Error with code.
func wantAPICode(t *testing.T, err error, code apierr.Code) {
	t.Helper()
	if e, ok := asAPIError(err); !ok || e.Code != code {
		t.Fatalf("error %v, want %s", err, code)
	}
}

// TestServiceSearchPackages: Spec 8.6 Packages screen, Spec 7.7 searches
// (Design choice: M5 Q-37): the System scope needs System, the organization
// scope org:write (Spec 8.4 rows 5 and 23); an organization without a row
// gives empty lists to a caller with a grant on every name and 403 to any
// other caller (Spec 7.2 rule 5); pages follow the opaque cursor of Spec
// 7.2, which names the scope and the filters; no total.
func TestServiceSearchPackages(t *testing.T) {
	e := newEnv(t)
	orgID, _ := e.Repo(t, "coderpunch/svc")
	st := &pkgStore{packages: []pkgindex.PackageSummary{
		{Datasource: "npm", PackageName: "a", RegistryURL: "__unknown__"},
		{Datasource: "npm", PackageName: "b", RegistryURL: "__unknown__"},
		{Datasource: "npm", PackageName: "c", RegistryURL: "https://registry.npmjs.org"},
	}}
	s := pkgService(e, st)
	ctx := context.Background()
	sys := uiUser(auth.ActorKindOIDC, true)
	pg, err := s.SearchPackages(ctx, sys, "", pkgindex.PackageFilter{}, "", 2)
	if err != nil || len(pg.Items) != 2 || pg.Next == "" {
		t.Fatalf("first page %+v %v", pg, err)
	}
	pg2, err := s.SearchPackages(ctx, sys, "", pkgindex.PackageFilter{}, pg.Next, 2)
	if err != nil || len(pg2.Items) != 1 || pg2.Items[0].PackageName != "c" || pg2.Next != "" {
		t.Fatalf("second page %+v %v", pg2, err)
	}
	// The cursor names the filters and the scope (Spec 7.2, Spec 7.7).
	other := "x"
	_, err = s.SearchPackages(ctx, sys, "", pkgindex.PackageFilter{PackageNameContains: &other}, pg.Next, 2)
	wantAPICode(t, err, apierr.CodeInvalidCursor)
	admin := uiUser(auth.ActorKindOIDC, true, auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any})
	_, err = s.SearchPackages(ctx, admin, "coderpunch", pkgindex.PackageFilter{}, pg.Next, 2)
	wantAPICode(t, err, apierr.CodeInvalidCursor)
	bad := "a\x00b"
	_, err = s.SearchPackages(ctx, sys, "", pkgindex.PackageFilter{RegistryURL: &bad}, "", 2)
	wantAPICode(t, err, apierr.CodeInvalidParameter)

	// System scope without System: 403.
	writer := uiUser(auth.ActorKindOIDC, false, auth.Grant{Scope: auth.ScopeOrgWrite, Org: "coderpunch"})
	if _, err := s.SearchPackages(ctx, writer, "", pkgindex.PackageFilter{}, "", 2); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("org:write on the System scope: %v, want ErrForbidden", err)
	}
	// Organization scope: org:write.
	n := len(st.recorded())
	if _, err := s.SearchPackages(ctx, writer, "coderpunch", pkgindex.PackageFilter{}, "", 2); err != nil {
		t.Fatal(err)
	}
	calls := st.recorded()
	if len(calls) != n+1 || calls[n].scope != (pkgindex.Scope{Kind: pkgindex.ScopeOrg, OrgID: orgID}) {
		t.Fatalf("calls %+v, want the org scope %d", calls[n:], orgID)
	}
	reader := uiUser(auth.ActorKindOIDC, false, auth.Grant{Scope: auth.ScopeOrgRead, Org: "coderpunch"})
	if _, err := s.SearchPackages(ctx, reader, "coderpunch", pkgindex.PackageFilter{}, "", 2); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("org:read: %v, want ErrForbidden (Spec 8.4: org:write)", err)
	}
	// Rule 5 for a name without a row.
	all := uiUser(auth.ActorKindOIDC, false, auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any})
	if _, err := s.SearchPackages(ctx, all, "nope-org", pkgindex.PackageFilter{}, "", 2); err != nil {
		t.Fatal(err)
	}
	calls = st.recorded()
	if calls[len(calls)-1].scope.Kind != pkgindex.ScopeEmpty {
		t.Fatalf("scope %+v, want empty (Spec 7.2 rule 5)", calls[len(calls)-1].scope)
	}
	one := uiUser(auth.ActorKindOIDC, false, auth.Grant{Scope: auth.ScopeOrgWrite, Org: "nope-org"})
	if _, err := s.SearchPackages(ctx, one, "nope-org", pkgindex.PackageFilter{}, "", 2); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("grant on one unknown name: %v, want ErrForbidden", err)
	}
	if _, err := s.SearchPackages(ctx, all, "a//b", pkgindex.PackageFilter{}, "", 2); err == nil {
		t.Fatal("a bad org name passed")
	}
	// Without the store: a wiring error.
	if _, err := pkgService(e, nil).SearchPackages(ctx, sys, "", pkgindex.PackageFilter{}, "", 2); !errors.Is(err, errPackagesNotWired) {
		t.Fatalf("no store: %v", err)
	}
}

// TestServiceSearchUsages: Spec 8.6 (the usages of one triple with their
// update targets) and Spec 7.7: the keyset (repository full name, usage id)
// pages through the opaque cursor; the targets are read.
func TestServiceSearchUsages(t *testing.T) {
	e := newEnv(t)
	e.Repo(t, "coderpunch/svc")
	st := &pkgStore{usages: []pkgindex.Usage{
		{ID: 3, Repository: "coderpunch/a"}, {ID: 1, Repository: "coderpunch/b"}, {ID: 2, Repository: "coderpunch/b"},
	}}
	s := pkgService(e, st)
	ctx := context.Background()
	sys := uiUser(auth.ActorKindOIDC, true)
	ds, pn := "npm", "lodash"
	f := pkgindex.UsageFilter{Datasource: &ds, PackageName: &pn}
	var got []int64
	cur := ""
	for range 5 {
		pg, err := s.SearchUsages(ctx, sys, "", f, cur, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range pg.Items {
			got = append(got, u.ID)
		}
		if pg.Next == "" {
			break
		}
		cur = pg.Next
	}
	if len(got) != 3 || got[0] != 3 || got[1] != 1 || got[2] != 2 {
		t.Fatalf("pages %v, want 3 1 2", got)
	}
	for _, c := range st.recorded() {
		if !c.targets {
			t.Fatal("the screen reads the update targets (Spec 8.6)")
		}
	}
	_, err := s.SearchUsages(ctx, sys, "", pkgindex.UsageFilter{}, cur, 1)
	wantAPICode(t, err, apierr.CodeInvalidCursor)
	// The cursor names the scope (Spec 7.7 Pagination: f is the hash of the
	// filters and of the scope; Spec 7.2: another f gets invalid-cursor):
	// the System cursor with the same filters in the organization scope.
	admin := uiUser(auth.ActorKindOIDC, true, auth.Grant{Scope: auth.ScopeOrgWrite, Org: auth.Any})
	_, err = s.SearchUsages(ctx, admin, "coderpunch", f, cur, 1)
	wantAPICode(t, err, apierr.CodeInvalidCursor)

	// Spec 7.2 "Filters", Spec 7.7: each text filter that is not UTF-8 text
	// without U+0000 gets 400 invalid-parameter, before any store call.
	bad := "a\x00b"
	for name, set := range map[string]func(*pkgindex.UsageFilter){
		"datasource":          func(u *pkgindex.UsageFilter) { u.Datasource = &bad },
		"packageName":         func(u *pkgindex.UsageFilter) { u.PackageName = &bad },
		"packageNameContains": func(u *pkgindex.UsageFilter) { u.PackageNameContains = &bad },
		"registryUrl":         func(u *pkgindex.UsageFilter) { u.RegistryURL = &bad },
		"currentValue":        func(u *pkgindex.UsageFilter) { u.CurrentValue = &bad },
		"currentDigest":       func(u *pkgindex.UsageFilter) { u.CurrentDigest = &bad },
		"lockedVersion":       func(u *pkgindex.UsageFilter) { u.LockedVersion = &bad },
	} {
		uf := pkgindex.UsageFilter{Datasource: &ds, PackageName: &pn}
		set(&uf)
		n := len(st.recorded())
		_, err := s.SearchUsages(ctx, sys, "", uf, "", 1)
		if e, ok := asAPIError(err); !ok || e.Code != apierr.CodeInvalidParameter {
			t.Fatalf("%s with U+0000: %v, want invalid-parameter", name, err)
		}
		if len(st.recorded()) != n {
			t.Fatalf("%s with U+0000: the store ran", name)
		}
	}
}

// TestServiceEnqueuePackageJobs: Spec 8.6 Run action and Spec 8.3 (Design
// choice: M5 Q-34, Q-37): the System scope needs System and writes the
// audit row package-jobs.enqueue with the actor of the session through the
// service layer; the dedup key uses the request ID of the UI request; the
// organization scope needs org:write and writes no row; empty or non-text
// values get 400 invalid-parameter.
func TestServiceEnqueuePackageJobs(t *testing.T) {
	e := newEnv(t)
	orgID, repoID := e.Repo(t, "coderpunch/svc")
	st := &pkgStore{repos: []pkgindex.RepoRef{{ID: repoID, OrgID: orgID, FullName: "coderpunch/svc"}}}
	s := pkgService(e, st)
	ctx := context.Background()
	sys := uiUser(auth.ActorKindOIDC, true)
	n, err := s.EnqueuePackageJobs(ctx, sys, "", pkgindex.TriggerFilter{Datasource: "npm", PackageName: "lodash"}, "ui-req-1")
	if err != nil || n != 1 {
		t.Fatalf("system run: %d %v", n, err)
	}
	tasks := e.pkgTasks(t)
	if len(tasks) != 1 || tasks[0].DedupKey != "package-fanout:ui-req-1" || tasks[0].Type != "internal" ||
		tasks[0].Payload["requestedBy"] != "oidc:alice" {
		t.Fatalf("tasks %+v", tasks)
	}
	a := e.lastAudit(t, "package-jobs.enqueue")
	if a.Result != "ok" || a.Actor != "oidc:alice" || a.ActorKind != auth.ActorKindOIDC || a.target() != "package:npm/lodash" ||
		a.Details["repositories"] != float64(1) {
		t.Fatalf("audit %+v", a)
	}

	writer := uiUser(auth.ActorKindOIDC, false, auth.Grant{Scope: auth.ScopeOrgWrite, Org: "coderpunch"})
	if _, err := s.EnqueuePackageJobs(ctx, writer, "", pkgindex.TriggerFilter{Datasource: "npm", PackageName: "lodash"}, "ui-req-2"); !errors.Is(err, auth.ErrForbidden) {
		t.Fatalf("System run without System: %v", err)
	}
	if a := e.lastAudit(t, "package-jobs.enqueue"); a.Result != "denied" || a.target() != "package:npm/lodash" {
		t.Fatalf("denied row %+v", a)
	}
	rows := len(e.audits(t, "package-jobs.enqueue"))
	n, err = s.EnqueuePackageJobs(ctx, writer, "coderpunch", pkgindex.TriggerFilter{Datasource: "npm", PackageName: "lodash"}, "ui-req-3")
	if err != nil || n != 1 {
		t.Fatalf("org run: %d %v", n, err)
	}
	tasks = e.pkgTasks(t)
	if k := tasks[len(tasks)-1]; k.Type != "external" || k.OrgID == nil || *k.OrgID != orgID || k.DedupKey != "package-fanout:ui-req-3" {
		t.Fatalf("org task %+v", k)
	}
	if got := len(e.audits(t, "package-jobs.enqueue")); got != rows {
		t.Fatalf("the org run wrote %d rows (Spec 8.3: none)", got-rows)
	}
	empty, nul := "", "a\x00"
	for _, f := range []pkgindex.TriggerFilter{
		{Datasource: "", PackageName: "lodash"}, {Datasource: "npm", PackageName: ""},
		{Datasource: "npm", PackageName: "lodash", CurrentValue: &nul},
	} {
		_, err := s.EnqueuePackageJobs(ctx, sys, "", f, "ui-req-4")
		wantAPICode(t, err, apierr.CodeInvalidParameter)
		_, err = s.EnqueuePackageJobs(ctx, writer, "coderpunch", f, "ui-req-4")
		wantAPICode(t, err, apierr.CodeInvalidParameter)
	}
	// An empty optional value is an exact filter on '' (Q-38).
	if _, err := s.EnqueuePackageJobs(ctx, writer, "coderpunch", pkgindex.TriggerFilter{Datasource: "npm", PackageName: "lodash", RegistryURL: &empty}, "ui-req-5"); err != nil {
		t.Fatal(err)
	}
	calls := st.recorded()
	if f := calls[len(calls)-1].trigger; f.RegistryURL == nil || *f.RegistryURL != "" {
		t.Fatalf("filter %+v", f)
	}
}
