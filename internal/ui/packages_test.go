package ui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/restapi"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// PKG-09 / M5T-17, Spec 8.6 Packages row and rules (Design choice: M5
// Q-37): /ui/packages needs the system grant, /ui/orgs/{org}/-/packages
// org:write; the Run actions take the CSRF token; the server checks each
// grant.
func TestPackagesRoutes(t *testing.T) {
	want := map[string]Grant{
		"GET /ui/packages":                    GrantSystem,
		"POST /ui/packages/jobs":              GrantSystem,
		"GET /ui/orgs/{org}/-/packages":       GrantOrgWrite,
		"POST /ui/orgs/{org}/-/packages/jobs": GrantOrgWrite,
	}
	for _, rt := range Routes() {
		k := rt.Method + " " + rt.Template
		g, ok := want[k]
		if !ok {
			continue
		}
		delete(want, k)
		if g != rt.Grant || rt.CSRF != (rt.Method == http.MethodPost) {
			t.Errorf("%s: grant %d csrf %v, want %d", k, rt.Grant, rt.CSRF, g)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing routes %v", want)
	}

	writer := scoped(false, auth.Grant{Scope: auth.ScopeOrgWrite, Org: "acme"})
	reader := scoped(false, auth.Grant{Scope: auth.ScopeOrgRead, Org: "acme"})
	for _, tc := range []struct {
		name   string
		p      *auth.Principal
		method string
		path   string
		code   int
	}{
		{"admin system screen", uiPrincipal(auth.RoleAdmin), http.MethodGet, "/ui/packages", http.StatusOK},
		{"org:write on the system screen", writer, http.MethodGet, "/ui/packages", http.StatusForbidden},
		{"operator on the system screen", uiPrincipal(auth.RoleOperator), http.MethodGet, "/ui/packages", http.StatusForbidden},
		{"org:write on its org", writer, http.MethodGet, "/ui/orgs/acme/-/packages", http.StatusOK},
		{"org:write on another org", writer, http.MethodGet, "/ui/orgs/other/-/packages", http.StatusForbidden},
		{"org:read", reader, http.MethodGet, "/ui/orgs/acme/-/packages", http.StatusForbidden},
		{"operator on an org", uiPrincipal(auth.RoleOperator), http.MethodGet, "/ui/orgs/acme/-/packages", http.StatusOK},
		{"no role", uiPrincipal(""), http.MethodGet, "/ui/orgs/acme/-/packages", http.StatusForbidden},
		{"org:read run", reader, http.MethodPost, "/ui/orgs/acme/-/packages/jobs", http.StatusForbidden},
		{"wrong method", uiPrincipal(auth.RoleAdmin), http.MethodPut, "/ui/packages/jobs", http.StatusMethodNotAllowed},
	} {
		svc := &screenServices{}
		h, _ := screenUI(t, tc.p, svc, nil, false)
		var code int
		if tc.method == http.MethodPost {
			code = post(h, tc.path, url.Values{"datasource": {"npm"}, "packageName": {"lodash"}}).Code
		} else if tc.method == http.MethodGet {
			code = get(h, tc.path).Code
		} else {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			code = w.Code
			if w.Header().Get("Allow") != http.MethodPost {
				t.Errorf("%s: Allow %q", tc.name, w.Header().Get("Allow"))
			}
		}
		if code != tc.code {
			t.Errorf("%s: %d, want %d", tc.name, code, tc.code)
		}
		if tc.code == http.StatusForbidden && slices.ContainsFunc(svc.calls, func(c string) bool { return strings.HasPrefix(c, "Search") }) {
			t.Errorf("%s: a refused caller reached the search: %v", tc.name, svc.calls)
		}
	}
}

// PKG-09, Spec 8.6 Packages row: the packages table of searchPackages with
// the search form and links to the usages of each triple; ui.pageSize
// rows, "First" and "Next" links that keep the filters, no total; the
// page renders without JavaScript (plain links and forms).
func TestPackagesScreen(t *testing.T) {
	svc := &screenServices{pkgPage: restapi.PackagePage{
		Items: []pkgindex.PackageSummary{
			{Datasource: "npm", PackageName: "lodash", RegistryURL: "https://registry.npmjs.org"},
			{Datasource: "maven", PackageName: "org.a:b", RegistryURL: "__unknown__"},
		},
		Next: "c2",
	}}
	h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, func(c *config.Config) { c.UI.PageSize = 2 }, false)
	w := get(h, "/ui/packages?name=lo&deprecated=1&cursor=c1")
	if w.Code != http.StatusOK {
		t.Fatalf("%d", w.Code)
	}
	body := w.Body.String()
	checkBody(t, "packages", body, []string{
		`data-testid="packages-search"`, `name="name" value="lo"`, `name="deprecated" value="1" checked`,
		`data-testid="package-row"`, `href="/ui/packages?datasource=npm&amp;packageName=lodash&amp;registryUrl=https%3A%2F%2Fregistry.npmjs.org"`,
		`data-testid="page-first"`, `href="/ui/packages?cursor=c2&amp;deprecated=1&amp;name=lo"`,
		`<form method="post" action="/ui/packages/jobs"`, `<input type="hidden" name="_csrf" value="tok-1">`,
		`data-testid="nav-packages"`,
	}, []string{"<script>"})
	if svc.lastOrg != "" || svc.lastCursor != "c1" || svc.lastFirst != 2 {
		t.Errorf("call org %q cursor %q first %d", svc.lastOrg, svc.lastCursor, svc.lastFirst)
	}
	f, _ := svc.lastQuery.(pkgindex.PackageFilter)
	if f.PackageNameContains == nil || *f.PackageNameContains != "lo" || f.Deprecated == nil || !*f.Deprecated || f.Abandoned != nil || f.ReplacementAvailable != nil {
		t.Errorf("filter %+v", f)
	}
	// An empty search field is no filter.
	get(h, "/ui/packages?name=")
	if f, _ := svc.lastQuery.(pkgindex.PackageFilter); f.PackageNameContains != nil {
		t.Errorf("empty name: filter %+v", f)
	}
	// Each flag sets only its own filter member and checks only its own
	// box (Spec 8.6 Packages row: abandoned, deprecated, replacement).
	for _, tc := range []struct {
		query, box                         string
		abandoned, deprecated, replaceable bool
	}{
		{"abandoned=1", "abandoned", true, false, false},
		{"deprecated=1", "deprecated", false, true, false},
		{"replacement=1", "replacement", false, false, true},
	} {
		body := get(h, "/ui/packages?"+tc.query).Body.String()
		f, _ := svc.lastQuery.(pkgindex.PackageFilter)
		if (f.Abandoned != nil) != tc.abandoned || (f.Deprecated != nil) != tc.deprecated || (f.ReplacementAvailable != nil) != tc.replaceable ||
			(f.Abandoned != nil && !*f.Abandoned) || (f.Deprecated != nil && !*f.Deprecated) || (f.ReplacementAvailable != nil && !*f.ReplacementAvailable) {
			t.Errorf("%s: filter %+v", tc.query, f)
		}
		var want, absent []string
		for _, box := range []string{"abandoned", "deprecated", "replacement"} {
			checked := `name="` + box + `" value="1" checked`
			if box == tc.box {
				want = append(want, checked)
			} else {
				absent = append(absent, checked)
			}
		}
		checkBody(t, tc.query, body, want, absent)
	}

	// The organization screen calls the service with the organization.
	svc = &screenServices{}
	h, _ = screenUI(t, scoped(false, auth.Grant{Scope: auth.ScopeOrgWrite, Org: "acme"}), svc, nil, false)
	w = get(h, "/ui/orgs/acme/-/packages")
	checkBody(t, "org packages", w.Body.String(), []string{`acme packages`, `action="/ui/orgs/acme/-/packages/jobs"`, `data-testid="empty"`},
		[]string{`data-testid="nav-packages"`, `data-testid="page-next"`, `data-testid="page-first"`})
	if svc.lastOrg != "acme" || svc.lastFirst != defaultPageSize {
		t.Errorf("org call %q %d", svc.lastOrg, svc.lastFirst)
	}

	// Spec 8.6 Packages row (M5 Q-37): the rows of the organization screen
	// link to the usages on the organization screen (org:write), never to
	// the System screen /ui/packages.
	svc = &screenServices{pkgPage: restapi.PackagePage{Items: []pkgindex.PackageSummary{
		{Datasource: "npm", PackageName: "lodash", RegistryURL: "https://registry.npmjs.org"},
	}}}
	h, _ = screenUI(t, scoped(false, auth.Grant{Scope: auth.ScopeOrgWrite, Org: "acme"}), svc, nil, false)
	w = get(h, "/ui/orgs/acme/-/packages")
	checkBody(t, "org package rows", w.Body.String(), []string{
		`data-testid="package-row"`,
		`href="/ui/orgs/acme/-/packages?datasource=npm&amp;packageName=lodash&amp;registryUrl=https%3A%2F%2Fregistry.npmjs.org"`,
	}, []string{`href="/ui/packages?datasource=`})
	if w.Code != http.StatusOK || svc.lastOrg != "acme" {
		t.Errorf("org package rows: %d org %q", w.Code, svc.lastOrg)
	}
}

// PKG-09, Spec 8.6 Packages row (searchUsages): the usages of one triple
// with repository, file, manager, current value, the update targets with
// their pull request links, and the index time as <time datetime> in UTC.
func TestPackagesUsages(t *testing.T) {
	pr := int64(42)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.FixedZone("x", 3600))
	svc := &screenServices{usagePage: restapi.UsagePage{Items: []pkgindex.Usage{{
		ID: 7, Repository: "acme/web", PackageFilePath: "package.json", Manager: "npm", CurrentValue: strp("^4.17.0"),
		BaseBranch: "main", IndexedAt: at,
		UpdateTargets: []pkgindex.UpdateTarget{{UpdateType: strp("minor"), ToVersion: strp("4.18.0"), PRNumber: &pr, State: "open"},
			{ToVersion: strp("5.0.0"), State: "unknown"}},
	}}, Next: "c2"}}
	h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, func(c *config.Config) { c.UI.PageSize = 2 }, true)
	w := get(h, "/ui/packages?datasource=npm&packageName=lodash&registryUrl=https%3A%2F%2Fregistry.npmjs.org&cursor=c1")
	checkBody(t, "usages", w.Body.String(), []string{
		`data-testid="usages-table"`, `href="/ui/repos/acme/web/-/jobs"`, `<code>package.json</code>`, `<code>^4.17.0</code>`,
		`minor 4.18.0`, `href="https://github.com/acme/web/pull/42"`, `#42`, `<time datetime="2026-12-01T09:00:00Z">`,
		`name="datasource" value="npm"`, `name="packageName" value="lodash"`, `name="registryUrl" value="https://registry.npmjs.org"`,
	}, []string{`data-testid="packages-table"`, `nil`, `no value`})
	f, _ := svc.lastQuery.(pkgindex.UsageFilter)
	if f.Datasource == nil || *f.Datasource != "npm" || f.PackageName == nil || *f.PackageName != "lodash" ||
		f.RegistryURL == nil || *f.RegistryURL != "https://registry.npmjs.org" {
		t.Errorf("usage filter %+v", f)
	}
	if !slices.Contains(svc.calls, "SearchUsages ") {
		t.Errorf("calls %v", svc.calls)
	}
	// Spec 8.6 "ui.pageSize applies to each table with pages" with the
	// cursor of Spec 7.2 (M5 plan G3 item 4): the usages table passes the
	// cursor and ui.pageSize, and its "First" and "Next" links keep the
	// triple.
	for _, tc := range []struct{ name, path, org string }{
		{"system usages", "/ui/packages", ""},
		{"org usages", "/ui/orgs/acme/-/packages", "acme"},
	} {
		svc.lastOrg, svc.lastCursor, svc.lastFirst = "-", "", 0
		triple := "datasource=npm&packageName=lodash&registryUrl=https%3A%2F%2Fregistry.npmjs.org"
		w := get(h, tc.path+"?"+triple+"&cursor=c1")
		if w.Code != http.StatusOK || svc.lastOrg != tc.org || svc.lastCursor != "c1" || svc.lastFirst != 2 {
			t.Errorf("%s: %d org %q cursor %q first %d", tc.name, w.Code, svc.lastOrg, svc.lastCursor, svc.lastFirst)
		}
		esc := strings.ReplaceAll(triple, "&", "&amp;")
		checkBody(t, tc.name, w.Body.String(), []string{
			`<a href="` + tc.path + `?` + esc + `" data-testid="page-first">`,
			`<a href="` + tc.path + `?cursor=c2&amp;` + esc + `" data-testid="page-next">`,
		}, nil)
	}
}

// hostileUsage returns a usage with the largest values of the index (Spec
// 7.7 "Index writes": 4096 bytes for a value, 100 bytes for the manager,
// at most 1 MiB of update target text for one usage) on each field that the
// usages table shows, filled with "'", which HTML writes with 5 bytes
// (&#39;). Each update target has a pull request number.
func hostileUsage(targets int) pkgindex.Usage {
	long := strings.Repeat("'", pkgindex.MaxValueBytes)
	pr := int64(123)
	u := pkgindex.Usage{ID: 1, Repository: "acme/web", Datasource: "npm", PackageName: "lodash", RegistryURL: pkgindex.UnknownRegistry,
		BaseBranch: long, PackageFilePath: long, Manager: long[:pkgindex.MaxManagerBytes], CurrentValue: &long, LockedVersion: &long,
		IndexedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	for range targets {
		u.UpdateTargets = append(u.UpdateTargets, pkgindex.UpdateTarget{UpdateType: &long, ToVersion: &long, BranchName: "renovate/x",
			State: long, PRNumber: &pr})
	}
	return u
}

// Spec 8.6 "Memory of the pages" (Spec 11.5.2 TM-11; m5s4 finding
// ui-packages-memory): the usages table shows at most 256 characters of
// each value of the package index, with "…" after a cut value, and at most
// 10 update targets of one usage, with "and N more". So one usage has at
// most 48 KiB of HTML for each content of the index, and the page has a
// bound. The first page is the largest page that the store gives (Spec 7.7
// "Pagination": 8 MiB of Usage.Bytes) with usages of 85 update targets
// (1 MiB of target text); before the cut it had about 37 MB of HTML. The
// second page has ui.pageSize (at most 100) usages.
func TestPackagesHostileUsages(t *testing.T) {
	const shownChars, shownTargets, usageHTML = 256, 10, 48 << 10
	// The index keeps the update targets of a usage up to 1 MiB of their
	// values (updateType, toVersion, branchName and state here), and a page
	// of the store ends before the usage that goes above 8 MiB.
	storeTargets := pkgindex.MaxTargetBytes / (3*pkgindex.MaxValueBytes + len("renovate/x"))
	big := hostileUsage(storeTargets)
	storeUsages := pkgindex.MaxPageBytes / big.Bytes()
	for _, tc := range []struct {
		name            string
		usages, targets int // ui.pageSize is usages
		wantMore        bool
	}{
		{"the largest page of the store", storeUsages, storeTargets, true},
		{"ui.pageSize usages", 100, shownTargets + 2, true},
		{"10 update targets", 3, shownTargets, false},
	} {
		page := restapi.UsagePage{Next: "c2"}
		for range tc.usages {
			page.Items = append(page.Items, hostileUsage(tc.targets))
		}
		size := func(c *config.Config) { c.UI.PageSize = tc.usages }
		h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), &screenServices{usagePage: page}, size, true)
		empty, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), &screenServices{}, size, true)
		w := get(h, "/ui/packages?datasource=npm&packageName=lodash")
		body, layout := w.Body.String(), get(empty, "/ui/packages?datasource=npm&packageName=lodash").Body.Len()
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", tc.name, w.Code)
		}
		if n := strings.Count(body, `data-testid="usage-row"`); n != tc.usages {
			t.Errorf("%s: %d usages, want %d", tc.name, n, tc.usages)
		}
		if n, want := strings.Count(body, `data-testid="usage-target"`), tc.usages*min(tc.targets, shownTargets); n != want {
			t.Errorf("%s: %d update targets, want %d", tc.name, n, want)
		}
		more := fmt.Sprintf(`<span class="muted" data-testid="usage-more">and %d more</span>`, tc.targets-shownTargets)
		if n := strings.Count(body, more); tc.wantMore && n != tc.usages || !tc.wantMore && strings.Contains(body, `data-testid="usage-more"`) {
			t.Errorf("%s: %d usages tell the number of their other targets (want them: %v)", tc.name, n, tc.wantMore)
		}
		if n := strings.Count(body, `data-testid="usage-pr">#123</a>`); n != tc.usages*min(tc.targets, shownTargets) {
			t.Errorf("%s: %d pull request links", tc.name, n)
		}
		cut := strings.Repeat("&#39;", shownChars) + "…"
		for _, v := range []string{"<code>" + cut + "</code>", `<span class="muted">` + cut + "</span>", "locked " + cut,
			`data-testid="usage-target">` + cut + " " + cut + "</span>", "<td>" + strings.Repeat("&#39;", pkgindex.MaxManagerBytes) + "</td>"} {
			if !strings.Contains(body, v) {
				t.Errorf("%s: the page has no %.80q", tc.name, v)
			}
		}
		if strings.Contains(body, strings.Repeat("&#39;", shownChars+1)) {
			t.Errorf("%s: the page shows a value with more than %d characters", tc.name, shownChars)
		}
		if limit := layout + tc.usages*usageHTML; len(body) > limit {
			t.Errorf("%s: the page has %d bytes, want at most %d (%d usages of 48 KiB)", tc.name, len(body), limit, tc.usages)
		}
	}
}

// Spec 8.6 "Memory of the pages": the packages table also shows at most 256
// characters of each value of the index (Spec 7.7 "Index writes":
// packageName and registryUrl have at most 300 bytes); the link to the
// usages keeps the full values.
func TestPackagesListCut(t *testing.T) {
	name := strings.Repeat("n", pkgindex.MaxNameBytes)
	registry := "https://r.example/" + strings.Repeat("p", pkgindex.MaxNameBytes-len("https://r.example/"))
	svc := &screenServices{pkgPage: restapi.PackagePage{Items: []pkgindex.PackageSummary{{Datasource: "npm", PackageName: name, RegistryURL: registry}}}}
	h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
	w := get(h, "/ui/packages")
	link := url.Values{"datasource": {"npm"}, "packageName": {name}, "registryUrl": {registry}}.Encode()
	checkBody(t, "packages", w.Body.String(), []string{
		`<a href="/ui/packages?` + strings.ReplaceAll(link, "&", "&amp;") + `" data-testid="package-link">` + name[:256] + "…</a>",
		"<td>" + registry[:256] + "…</td>",
		"<td><code>npm</code></td>",
	}, []string{name + "</a>", registry + "</td>"})
}

// PKG-09, Spec 8.6 "Packages run" (Design choice: M5 Q-37): the form
// fields datasource, packageName and the optional registryUrl,
// currentValue, currentDigest and lockedVersion, no organization field;
// 303 to the screen with result=queued&matched=<n>, result=none or the
// fixed error value; the dedup key uses the request ID; the screen shows
// the fixed text of the result and never the raw query.
func TestPackagesRun(t *testing.T) {
	form := url.Values{"datasource": {"npm"}, "packageName": {"lodash"}, "currentValue": {"^4.17.0"}, "registryUrl": {""}, "org": {"other"}}
	for _, tc := range []struct {
		name, path, org string
		p               *auth.Principal
		matched         int
		err             error
		code            int
		location        string
	}{
		{"system run", "/ui/packages/jobs", "", uiPrincipal(auth.RoleAdmin), 3, nil, http.StatusSeeOther, "/ui/packages?result=queued&matched=3"},
		{"system no match", "/ui/packages/jobs", "", uiPrincipal(auth.RoleAdmin), 0, nil, http.StatusSeeOther, "/ui/packages?result=none"},
		{"org run", "/ui/orgs/acme/-/packages/jobs", "acme", scoped(false, auth.Grant{Scope: auth.ScopeOrgWrite, Org: "acme"}), 1, nil,
			http.StatusSeeOther, "/ui/orgs/acme/-/packages?result=queued&matched=1"},
		{"invalid", "/ui/orgs/acme/-/packages/jobs", "acme", uiPrincipal(auth.RoleOperator), 0,
			apierr.New(apierr.CodeInvalidParameter, "bad"), http.StatusSeeOther, "/ui/orgs/acme/-/packages?result=invalid"},
		{"fault", "/ui/packages/jobs", "", uiPrincipal(auth.RoleAdmin), 0, apierr.New(apierr.CodeInternal, "x"), http.StatusInternalServerError, ""},
	} {
		svc := &screenServices{matched: tc.matched, err: tc.err}
		h, _ := screenUI(t, tc.p, svc, nil, false)
		w := post(h, tc.path, form)
		if w.Code != tc.code || w.Header().Get("Location") != tc.location {
			t.Errorf("%s: %d %q, want %d %q", tc.name, w.Code, w.Header().Get("Location"), tc.code, tc.location)
		}
		want := pkgindex.TriggerFilter{Datasource: "npm", PackageName: "lodash", CurrentValue: strp("^4.17.0")}
		got := svc.lastTrigger
		if svc.lastOrg != tc.org || got.Datasource != want.Datasource || got.PackageName != want.PackageName ||
			got.CurrentValue == nil || *got.CurrentValue != "^4.17.0" || got.RegistryURL != nil || got.CurrentDigest != nil || got.LockedVersion != nil {
			t.Errorf("%s: org %q trigger %+v", tc.name, svc.lastOrg, got)
		}
	}

	// Each optional field lands in its own filter member (Spec 8.6
	// "Packages run": registryUrl, currentValue, currentDigest and
	// lockedVersion), on the System path and the organization path.
	full := url.Values{"datasource": {"npm"}, "packageName": {"lodash"},
		"registryUrl": {"r1"}, "currentValue": {"v1"}, "currentDigest": {"d1"}, "lockedVersion": {"l1"}}
	for _, tc := range []struct{ path, org string }{{"/ui/packages/jobs", ""}, {"/ui/orgs/acme/-/packages/jobs", "acme"}} {
		svc := &screenServices{matched: 1}
		h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
		w := post(h, tc.path, full)
		got := svc.lastTrigger
		if w.Code != http.StatusSeeOther || svc.lastOrg != tc.org || got.Datasource != "npm" || got.PackageName != "lodash" ||
			!eqp(got.RegistryURL, "r1") || !eqp(got.CurrentValue, "v1") || !eqp(got.CurrentDigest, "d1") || !eqp(got.LockedVersion, "l1") {
			t.Errorf("%s all fields: %d org %q trigger %s", tc.path, w.Code, svc.lastOrg, triggerText(got))
		}
	}

	// Spec 7.7 and Spec 4.10.2: the dedup key of the fan-out task is
	// package-fanout:<Plumbline-Request-Id>, so the run passes the ID of
	// its own request; two runs with different IDs pass different IDs.
	for _, tc := range []struct{ path, org string }{{"/ui/packages/jobs", ""}, {"/ui/orgs/acme/-/packages/jobs", "acme"}} {
		svc := &screenServices{matched: 1}
		h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
		for _, id := range []string{"req-a", "req-b"} {
			w := postID(h, tc.path, form, id)
			if w.Code != http.StatusSeeOther || svc.lastReqID != id {
				t.Errorf("%s: %d request ID %q, want %q", tc.path, w.Code, svc.lastReqID, id)
			}
		}
	}

	h, _ := screenUI(t, uiPrincipal(auth.RoleAdmin), &screenServices{}, nil, false)
	for target, text := range map[string]string{
		"/ui/packages?result=queued&matched=3":   "Package jobs are queued for 3 repositories.",
		"/ui/packages?result=none":               "No repository uses this package",
		"/ui/packages?result=invalid":            "The run is refused",
		"/ui/packages?result=queued&matched=<b>": "",
		"/ui/packages?result=<b>":                "",
	} {
		body := get(h, target).Body.String()
		if text != "" && !strings.Contains(body, text) {
			t.Errorf("%s: no %q", target, text)
		}
		if strings.Contains(body, "<b>") {
			t.Errorf("%s: the page shows the raw query", target)
		}
	}

	// Spec 8.6 "Packages run" and Spec 7.7 "Index writes": the run form
	// takes each value that the index can store, so that each filter can
	// match a stored usage. A browser cuts typed and pasted text at
	// maxlength without a message, and the cut value matches nothing
	// (result=none). The caps of the index count bytes and maxlength counts
	// UTF-16 code units; a string never has more code units than UTF-8
	// bytes, so a maxlength of at least the cap admits every stored value.
	// No field has a pattern or a type other than text, which a browser
	// would also check (a stored registryUrl can be __unknown__).
	caps := map[string]int{
		"datasource": pkgindex.MaxDatasourceBytes, "packageName": pkgindex.MaxNameBytes, "registryUrl": pkgindex.MaxNameBytes,
		"currentValue": pkgindex.MaxValueBytes, "currentDigest": pkgindex.MaxValueBytes, "lockedVersion": pkgindex.MaxValueBytes,
	}
	for _, target := range []string{"/ui/packages", "/ui/packages?datasource=npm&packageName=lodash", "/ui/orgs/acme/-/packages"} {
		w := get(h, target)
		var run string
		for _, m := range formRE.FindAllStringSubmatch(w.Body.String(), -1) {
			if strings.Contains(m[1], `data-testid="packages-run-form"`) {
				run = m[2]
			}
		}
		if w.Code != http.StatusOK || run == "" {
			t.Fatalf("%s: %d, no run form", target, w.Code)
		}
		seen := map[string]int{}
		for _, tag := range inputTagRE.FindAllString(run, -1) {
			a := tagAttrs(tag)
			limit, ok := caps[a["name"]]
			if !ok {
				continue
			}
			seen[a["name"]]++
			if v, has := a["maxlength"]; has {
				if n, err := strconv.Atoi(v); err != nil || n < limit {
					t.Errorf("%s: field %s has maxlength %q, below the index cap of %d bytes", target, a["name"], v, limit)
				}
			}
			if _, has := a["pattern"]; has {
				t.Errorf("%s: field %s has a pattern", target, a["name"])
			}
			if typ, has := a["type"]; has && typ != "text" {
				t.Errorf("%s: field %s has the type %q", target, a["name"], typ)
			}
		}
		for name := range caps {
			if seen[name] != 1 {
				t.Errorf("%s: the run form has %d fields %s, want 1", target, seen[name], name)
			}
		}
	}
}

var (
	// inputTagRE matches an <input> tag of a page.
	inputTagRE = regexp.MustCompile(`(?i)<input\b[^>]*>`)
	// attrRE matches one attribute of a tag that html/template wrote: a
	// name and an optional value in double quotes (html/template escapes a
	// double quote in a value).
	attrRE = regexp.MustCompile(`\s([a-zA-Z_:][-a-zA-Z0-9_:.]*)(?:="([^"]*)")?`)
)

// tagAttrs returns the attributes of a tag by name; a boolean attribute
// has the value "".
func tagAttrs(tag string) map[string]string {
	out := map[string]string{}
	for _, m := range attrRE.FindAllStringSubmatch(strings.TrimSuffix(tag, ">"), -1) {
		out[strings.ToLower(m[1])] = m[2]
	}
	return out
}

// PKG-09, Spec 8.3 and Spec 8.7 "Order of the UI checks": a POST of the
// System run without the system grant gets the 403 page after the service
// operation wrote its denied row (systemDenied); a foreign POST that the
// CSRF check refuses reaches no service.
func TestPackagesRunDenied(t *testing.T) {
	svc := &screenServices{err: auth.ErrForbidden}
	h, _ := screenUI(t, uiPrincipal(auth.RoleOperator), svc, nil, false)
	w := post(h, "/ui/packages/jobs", url.Values{"datasource": {"npm"}, "packageName": {"lodash"}})
	if w.Code != http.StatusForbidden || !slices.Equal(svc.calls, []string{"EnqueuePackageJobs "}) ||
		svc.lastTrigger.Datasource != "npm" || svc.lastTrigger.PackageName != "lodash" {
		t.Errorf("operator system run: %d %v %+v", w.Code, svc.calls, svc.lastTrigger)
	}
	// The denied row of the System run carries the request ID (Spec 7.7).
	svc = &screenServices{err: auth.ErrForbidden}
	h, _ = screenUI(t, uiPrincipal(auth.RoleOperator), svc, nil, false)
	if w := postID(h, "/ui/packages/jobs", url.Values{"datasource": {"npm"}, "packageName": {"lodash"}}, "req-d"); w.Code != http.StatusForbidden || svc.lastReqID != "req-d" {
		t.Errorf("operator system run: %d request ID %q", w.Code, svc.lastReqID)
	}
	svc = &screenServices{}
	h, a := screenUI(t, uiPrincipal(auth.RoleAdmin), svc, nil, false)
	a.refuseUnsafe = true
	for _, p := range []string{"/ui/packages/jobs", "/ui/orgs/acme/-/packages/jobs"} {
		if w := post(h, p, url.Values{"datasource": {"npm"}, "packageName": {"lodash"}}); w.Code != http.StatusForbidden || len(svc.calls) != 0 {
			t.Errorf("%s without the CSRF check passing: %d %v", p, w.Code, svc.calls)
		}
	}
}

// postID posts the form with the request ID id: server.Headers sets the
// Plumbline-Request-Id header before the UI handler runs (Spec 7.2).
func postID(h http.Handler, path string, v url.Values, id string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	w.Header().Set(apierr.HeaderRequestID, id)
	h.ServeHTTP(w, r)
	return w
}

// eqp reports whether p points to want.
func eqp(p *string, want string) bool { return p != nil && *p == want }

// triggerText returns the trigger filter with its optional members as text.
func triggerText(f pkgindex.TriggerFilter) string {
	s := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	return f.Datasource + " " + f.PackageName + " registryUrl=" + s(f.RegistryURL) + " currentValue=" + s(f.CurrentValue) +
		" currentDigest=" + s(f.CurrentDigest) + " lockedVersion=" + s(f.LockedVersion)
}
