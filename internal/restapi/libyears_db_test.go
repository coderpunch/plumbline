package restapi

import (
	"bytes"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// lib is a LibYearsWithStatus value of the tests.
func lib(total float64, managers map[string]float64, outdated, all int64) LibYearsWithStatus {
	if managers == nil {
		managers = map[string]float64{}
	}
	return LibYearsWithStatus{LibYears: LibYears{Total: total, Managers: managers},
		DependencyStatus: DependencyStatus{Outdated: outdated, Total: all}}
}

func sameLib(a, b LibYearsWithStatus) bool {
	return a.LibYears.Total == b.LibYears.Total && maps.Equal(a.LibYears.Managers, b.LibYears.Managers) &&
		a.DependencyStatus == b.DependencyStatus
}

// UT-13 (M3 critic addition C-10), Spec 7.6 "LibYears" (U-28): the system
// value sums the totals and the counts, and each manager key over the
// visible organizations; no organization gives 0 with managers {}.
func TestSumLibYears(t *testing.T) {
	got := sumLibYears([]LibYearsWithStatus{
		lib(1.5, map[string]float64{"npm": 1, "maven": 0.5}, 3, 10),
		lib(2, map[string]float64{"npm": 1.5, "gomod": 0.5}, 1, 5),
		lib(0, nil, 0, 0),
	})
	want := lib(3.5, map[string]float64{"npm": 2.5, "maven": 0.5, "gomod": 0.5}, 4, 15)
	if !sameLib(got, want) {
		t.Fatalf("sumLibYears = %+v, want %+v", got, want)
	}
	if z := sumLibYears(nil); !sameLib(z, lib(0, nil, 0, 0)) || z.LibYears.Managers == nil {
		t.Fatalf("sumLibYears(nil) = %+v", z)
	}
	// Spec 7.6 "LibYears" and "Limits of the report data", Spec 7.2 (500
	// only for an internal fault), M3 round 4 R4-FP-02: a sum that is not
	// finite fails the check of the value, so the answer gets the value 0
	// (Spec 7.3.5) and never a body that json.Marshal refuses.
	for name, parts := range map[string][]LibYearsWithStatus{
		"total": {lib(1e308, nil, 0, 0), lib(1e308, nil, 0, 0)},
		"manager": {lib(1, map[string]float64{"npm": math.MaxFloat64}, 0, 0),
			lib(1, map[string]float64{"npm": math.MaxFloat64}, 0, 0)},
	} {
		if got := sumLibYears(parts); got.valid() {
			t.Errorf("%s: an overflowing sum passes the check: %+v", name, got)
		}
	}
}

// Spec 7.2 (500 internal: "plumbline-api writes the full internal error
// and the request ID to its log"), Spec 10.6 rule 6, M3 round 4
// R4-FP-02: an answer that json.Marshal refuses gives 500 internal and one
// log line with the request ID.
func TestWriteJSONMarshalFailure(t *testing.T) {
	var logs bytes.Buffer
	o := testOptions(nil, testConfig("ee"))
	o.Log = slog.New(slog.NewTextHandler(&logs, nil))
	h := New(o).(*Handler)
	w := httptest.NewRecorder()
	w.Header().Set(apierr.HeaderRequestID, "req-1")
	c := &call{w: w, r: testRequest(), rt: &route{op: "systemLibYears"}, mode: apierr.ModeEE}
	h.writeJSON(c, http.StatusOK, lib(math.Inf(1), nil, 0, 0))
	if w.Code != 500 {
		t.Fatalf("status %d; body %s", w.Code, w.Body.String())
	}
	if b := decode[errBody](t, w); b.PlumblineCode != "internal" || b.Message != apierr.MessageInternal {
		t.Fatalf("body %+v", b)
	}
	line := logs.String()
	if strings.Count(line, "\n") != 1 || !strings.Contains(line, "requestId=req-1") || !strings.Contains(line, "systemLibYears") ||
		!strings.Contains(line, "unsupported value") {
		t.Fatalf("log %q", line)
	}
	w = httptest.NewRecorder()
	h.writeJSON(&call{w: w, r: testRequest(), rt: &route{op: "x"}}, http.StatusCreated, lib(1, nil, 0, 1))
	if w.Code != 201 || w.Header().Get("Content-Type") != apierr.ContentTypeJSON ||
		w.Body.String() != `{"libYears":{"total":1,"managers":{}},"dependencyStatus":{"outdated":0,"total":1}}`+"\n" ||
		w.Header().Get("Content-Length") != strconv.Itoa(w.Body.Len()) {
		t.Fatalf("%d %q %q", w.Code, w.Header(), w.Body.String())
	}
}

// UT-13 (C-10), Spec 7.3.5 LibYears rules (M3 Q-42): an organization
// without an aggregate row has 0 and updatedAt coalesce(installed_at,
// created_at); a repository without a report has 0 and updatedAt
// coalesce(installed_at, created_at); installed is removed_at IS NULL and
// suspended is org.suspended.
func TestLibYearsEdgeValues(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	installed := created.Add(time.Hour)
	agg := installed.Add(time.Hour)
	removed := agg.Add(time.Hour)
	o := orgRow{ID: 7, Name: "coderpunch", CreatedAt: created}
	cases := []struct {
		name string
		got  LibYearsWithContext
		want LibYearsWithContext
	}{
		{"org without a row, not installed", orgEntry(o, zeroLibYears(), nil),
			LibYearsWithContext{ID: "7", Type: "org", Name: "coderpunch", Installed: true, UpdatedAt: Time(created)}},
		{"org without a row", orgEntry(orgRow{ID: 7, Name: "coderpunch", CreatedAt: created, InstalledAt: &installed,
			Suspended: true}, zeroLibYears(), nil),
			LibYearsWithContext{ID: "7", Type: "org", Name: "coderpunch", Installed: true, Suspended: true,
				UpdatedAt: Time(installed)}},
		{"org with a row, removed", orgEntry(orgRow{ID: 7, Name: "coderpunch", CreatedAt: created, InstalledAt: &installed,
			RemovedAt: &removed}, zeroLibYears(), &agg),
			LibYearsWithContext{ID: "7", Type: "org", Name: "coderpunch", UpdatedAt: Time(agg)}},
		{"repo without a report", repoEntry(repoLibRow{ID: 9, FullName: "coderpunch/a", CreatedAt: created,
			InstalledAt: &installed, Suspended: true}, zeroLibYears()),
			LibYearsWithContext{ID: "9", Type: "repo", Name: "coderpunch/a", Installed: true, Suspended: true,
				UpdatedAt: Time(installed)}},
		{"repo without a report, never installed", repoEntry(repoLibRow{ID: 9, FullName: "coderpunch/a",
			CreatedAt: created}, zeroLibYears()),
			LibYearsWithContext{ID: "9", Type: "repo", Name: "coderpunch/a", Installed: true, UpdatedAt: Time(created)}},
		{"removed repo with a report", repoEntry(repoLibRow{ID: 9, FullName: "coderpunch/a", CreatedAt: created,
			InstalledAt: &installed, RemovedAt: &removed, ReportAt: &agg}, zeroLibYears()),
			LibYearsWithContext{ID: "9", Type: "repo", Name: "coderpunch/a", UpdatedAt: Time(agg)}},
	}
	for _, tc := range cases {
		g, w := tc.got, tc.want
		if g.ID != w.ID || g.Type != w.Type || g.Name != w.Name || g.Installed != w.Installed ||
			g.Suspended != w.Suspended || time.Time(g.UpdatedAt) != time.Time(w.UpdatedAt) ||
			!sameLib(g.LibYearsWithStatus, zeroLibYears()) || g.Details != nil {
			t.Errorf("%s: %+v, want %+v", tc.name, g, w)
		}
	}
}

// UT-13 (C-10), Spec 7.3.5 (M3 Q-43): details by total, highest first,
// cut at limit; the same total in name order.
func TestSortDetails(t *testing.T) {
	e := func(name string, total float64) LibYearsWithContext {
		return LibYearsWithContext{Name: name, ID: name, LibYearsWithStatus: lib(total, nil, 0, 0)}
	}
	got := sortDetails([]LibYearsWithContext{e("b", 1), e("a", 3), e("d", 1), e("c", 2), e("e", 0)}, 4)
	var names []string
	for _, d := range got {
		names = append(names, d.Name)
	}
	if want := "a c b d"; strings.Join(names, " ") != want {
		t.Fatalf("sortDetails = %q, want %q", strings.Join(names, " "), want)
	}
	// Spec 7.3.5 "In details, entries with the same total are in name
	// order, then id order" (M3 round 3 RPT-03): two rows can have one name
	// (Spec 7.2 rule 6); id order is the order of the number, so id 9 comes
	// before id 10, and limit cuts id 10. Name order is the order of
	// name_lower, as in the other lists (Spec 7.2 keyset).
	id := func(name, id string) LibYearsWithContext {
		return LibYearsWithContext{Name: name, ID: id, LibYearsWithStatus: lib(0, nil, 0, 0)}
	}
	got = sortDetails([]LibYearsWithContext{id("acme", "10"), id("Zeta", "2"), id("acme", "9"), id("alpha", "100")}, 3)
	var ids []string
	for _, d := range got {
		ids = append(ids, d.Name+":"+d.ID)
	}
	if want := "acme:9 acme:10 alpha:100"; strings.Join(ids, " ") != want {
		t.Fatalf("sortDetails ties = %q, want %q", strings.Join(ids, " "), want)
	}
}

// Spec 7.6 "LibYears": the read check of a stored value; a value that
// fails gives 0 (Spec 7.3.5 "stored JSON").
func TestLibYearsValid(t *testing.T) {
	cases := []struct {
		v    LibYearsWithStatus
		want bool
	}{
		{lib(1, map[string]float64{"npm": 1}, 1, 2), true},
		{lib(0, nil, 0, 0), true},
		{lib(-1, nil, 0, 0), false},
		{lib(1, map[string]float64{"npm": -0.5}, 0, 0), false},
		{lib(1, nil, 3, 2), false},
		{lib(1, nil, -1, 2), false},
	}
	for i, tc := range cases {
		if got := tc.v.valid(); got != tc.want {
			t.Errorf("case %d: valid = %v, want %v", i, got, tc.want)
		}
	}
}

// RPT-11 (R-06), EE-134, EE-138, EE-141, Spec 7.3.5 LibYears operations and
// Spec 7.6 "LibYears": repoLibYears is the CLI value of the report;
// orgLibYears is the aggregate value with details of the installed
// repositories (highest total first, cut at limit); systemLibYears sums
// the organizations of the state filter with details of the
// organizations; the edge values of Q-42; a stored value of a bad shape
// gives 0; the 404 and 403 rules (Spec 7.2 org rule 5).
func TestLibYearsOperations(t *testing.T) {
	e := newEnv(t)
	cp, apps := e.Repo(t, "coderpunch/apps")
	_, web := e.Repo(t, "coderpunch/web")
	e.Repo(t, "coderpunch/bare")
	_, gone := e.Repo(t, "coderpunch/gone")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, gone)
	_, bad := e.Repo(t, "coderpunch/bad")
	reportAt := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	e.report(t, apps, nil, nil, ptr(`{"libYears":{"total":1.5,"managers":{"npm":1.5}},"dependencyStatus":{"outdated":2,"total":9}}`), reportAt)
	e.report(t, web, nil, nil, ptr(`{"libYears":{"total":4,"managers":{"npm":3,"dockerfile":1}},"dependencyStatus":{"outdated":5,"total":6}}`), reportAt)
	e.report(t, gone, nil, nil, ptr(`{"libYears":{"total":9,"managers":{}},"dependencyStatus":{"outdated":1,"total":1}}`), reportAt)
	e.report(t, bad, nil, nil, ptr(`{"libYears":{"total":"x"}}`), reportAt)
	aggAt := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)
	e.aggregate(t, cp, `{}`, `{}`, `{}`,
		`{"libYears":{"total":5.5,"managers":{"npm":4.5,"dockerfile":1}},"dependencyStatus":{"outdated":7,"total":15}}`, aggAt)
	other := e.org(t, "other")
	e.aggregate(t, other, `{}`, `{}`, `{}`,
		`{"libYears":{"total":2,"managers":{"npm":1,"gomod":1}},"dependencyStatus":{"outdated":1,"total":3}}`, aggAt.Add(time.Hour))
	frozen := e.org(t, "frozen")
	e.Exec(t, `UPDATE plumbline.org SET suspended = true WHERE id = $1`, frozen)
	emptyAt := e.Int(t, `SELECT floor(extract(epoch FROM installed_at))::bigint FROM plumbline.org WHERE id = $1`, frozen)
	old := e.org(t, "old")
	e.Exec(t, `UPDATE plumbline.org SET removed_at = now(), installation_id = NULL WHERE id = $1`, old)
	e.aggregate(t, old, `{}`, `{}`, `{}`, `{"libYears":{"total":100,"managers":{}},"dependencyStatus":{"outdated":0,"total":0}}`, aggAt)

	for mode, h := range e.handlers() {
		// repoLibYears.
		r := want200[libYearsT](t, get(h, "/api/v1/repos/coderpunch/web/-/libyears"))
		if r.Type != "repo" || r.ID != strconv.FormatInt(web, 10) || r.Name != "coderpunch/web" || !r.Installed ||
			r.Suspended || r.Details != nil ||
			!sameLib(r.LibYearsWithStatus, lib(4, map[string]float64{"npm": 3, "dockerfile": 1}, 5, 6)) {
			t.Fatalf("%s repo %+v", mode, r)
		}
		if parseT(t, r.UpdatedAt) != reportAt {
			t.Fatalf("%s repo updatedAt %s", mode, r.UpdatedAt)
		}
		for _, name := range []string{"bare", "bad"} {
			z := want200[libYearsT](t, get(h, "/api/v1/repos/coderpunch/"+name+"/-/libyears"))
			if !sameLib(z.LibYearsWithStatus, lib(0, nil, 0, 0)) {
				t.Fatalf("%s %s %+v", mode, name, z)
			}
		}
		raw := want200[map[string]any](t, get(h, "/api/v1/repos/coderpunch/bare/-/libyears"))
		if ly, _ := raw["libYears"].(map[string]any); ly["managers"] == nil {
			t.Fatalf("%s bare: managers absent: %v", mode, raw)
		}
		if g := want200[libYearsT](t, get(h, "/api/v1/repos/coderpunch/gone/-/libyears")); g.Installed {
			t.Fatalf("%s gone %+v", mode, g)
		}
		wantError(t, get(h, "/api/v1/repos/coderpunch/none/-/libyears"), 404, "repo-not-installed")

		// orgLibYears.
		o := want200[libYearsT](t, get(h, "/api/v1/orgs/coderpunch/-/libyears"))
		if o.Type != "org" || o.ID != strconv.FormatInt(cp, 10) || o.Name != "coderpunch" || !o.Installed || o.Details != nil ||
			!sameLib(o.LibYearsWithStatus, lib(5.5, map[string]float64{"npm": 4.5, "dockerfile": 1}, 7, 15)) ||
			parseT(t, o.UpdatedAt) != aggAt {
			t.Fatalf("%s org %+v", mode, o)
		}
		d := want200[libYearsT](t, get(h, "/api/v1/orgs/coderpunch/-/libyears?details=true&limit=3"))
		if d.Details == nil || len(*d.Details) != 3 {
			t.Fatalf("%s org details %+v", mode, d.Details)
		}
		var names []string
		for _, x := range *d.Details {
			names = append(names, x.Name)
		}
		if strings.Join(names, " ") != "coderpunch/web coderpunch/apps coderpunch/bad" {
			t.Fatalf("%s org details %v", mode, names)
		}
		if !sameLib(d.LibYearsWithStatus, o.LibYearsWithStatus) {
			t.Fatalf("%s limit changed the totals: %+v", mode, d.LibYearsWithStatus)
		}
		if (*d.Details)[0].Type != "repo" {
			t.Fatalf("%s detail type %q", mode, (*d.Details)[0].Type)
		}
		f := want200[libYearsT](t, get(h, "/api/v1/orgs/frozen/-/libyears?details=true"))
		if !f.Suspended || !sameLib(f.LibYearsWithStatus, lib(0, nil, 0, 0)) || parseT(t, f.UpdatedAt).Unix() != emptyAt ||
			f.Details == nil || len(*f.Details) != 0 {
			t.Fatalf("%s frozen %+v", mode, f)
		}
		wantError(t, get(h, "/api/v1/orgs/nobody/-/libyears"), 404, "org-not-found")
		wantError(t, get(h, "/api/v1/orgs/coderpunch/-/libyears?details=yes"), 400, "invalid-parameter")
		wantError(t, get(h, "/api/v1/orgs/coderpunch/-/libyears?limit=0"), 400, "invalid-limit")

		// systemLibYears: installed = coderpunch, frozen, other; updatedAt is
		// the newest: frozen has no row, so its installed_at (now).
		s := want200[libYearsT](t, get(h, "/api/v1/orgs/-/libyears"))
		if s.Type != "system" || s.ID != "system" || s.Name != "system" || !s.Installed || s.Suspended || s.Details != nil ||
			!sameLib(s.LibYearsWithStatus, lib(7.5, map[string]float64{"npm": 5.5, "dockerfile": 1, "gomod": 1}, 8, 18)) ||
			parseT(t, s.UpdatedAt).Unix() != emptyAt {
			t.Fatalf("%s system %+v", mode, s)
		}
		sd := want200[libYearsT](t, get(h, "/api/v1/orgs/-/libyears?details=true&limit=2"))
		if sd.Details == nil || len(*sd.Details) != 2 || (*sd.Details)[0].Name != "coderpunch" || (*sd.Details)[1].Name != "other" ||
			(*sd.Details)[0].Type != "org" || !sameLib(sd.LibYearsWithStatus, s.LibYearsWithStatus) {
			t.Fatalf("%s system details %+v", mode, sd.Details)
		}
		act := want200[libYearsT](t, get(h, "/api/v1/orgs/-/libyears?state=suspended"))
		if !sameLib(act.LibYearsWithStatus, lib(0, nil, 0, 0)) {
			t.Fatalf("%s suspended %+v", mode, act)
		}
		wantError(t, get(h, "/api/v1/orgs/-/libyears?state=all"), 400, "invalid-parameter")
		wantError(t, get(h, "/api/v1/orgs/-/libyears?state=uninstalled"), 400, "invalid-parameter")

		// Spec 8.4: one name.
		one := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "nobody"}), nil)
		wantError(t, get(one, "/api/v1/orgs/nobody/-/libyears"), 403, "")
		wantError(t, get(one, "/api/v1/orgs/coderpunch/-/libyears"), 403, "")
		oneRepo := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "none"}), nil)
		wantError(t, get(oneRepo, "/api/v1/repos/coderpunch/none/-/libyears"), 403, "")
	}
}

// Spec 7.3.5 and U-53: with RBAC, systemLibYears sums only the
// organizations where the caller has org:write; a caller without any
// visible organization gets 0, not 404; U-34 gives 403 without any grant.
func TestSystemLibYearsFilter(t *testing.T) {
	e := newEnv(t)
	a := e.org(t, "alpha")
	e.aggregate(t, a, `{}`, `{}`, `{}`, `{"libYears":{"total":1,"managers":{"npm":1}},"dependencyStatus":{"outdated":1,"total":1}}`, time.Now())
	b := e.org(t, "beta")
	e.aggregate(t, b, `{}`, `{}`, `{}`, `{"libYears":{"total":2,"managers":{"npm":2}},"dependencyStatus":{"outdated":2,"total":2}}`, time.Now())
	for _, mode := range []string{"strict", "ee"} {
		rbac := rbacFake(func(req auth.Requirement) bool { return req.Org == "beta" })
		s := want200[libYearsT](t, get(e.as(mode, ghUser(), rbac), "/api/v1/orgs/-/libyears?details=true"))
		if !sameLib(s.LibYearsWithStatus, lib(2, map[string]float64{"npm": 2}, 2, 2)) || len(*s.Details) != 1 {
			t.Fatalf("%s RBAC %+v", mode, s)
		}
		none := rbacFake(func(auth.Requirement) bool { return false })
		z := want200[libYearsT](t, get(e.as(mode, ghUser(), none), "/api/v1/orgs/-/libyears?details=true"))
		if !sameLib(z.LibYearsWithStatus, lib(0, nil, 0, 0)) || z.Details == nil || len(*z.Details) != 0 {
			t.Fatalf("%s no organization %+v", mode, z)
		}
		key := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "alpha"}), nil)
		if k := want200[libYearsT](t, get(key, "/api/v1/orgs/-/libyears")); k.LibYears.Total != 1 {
			t.Fatalf("%s key %+v", mode, k)
		}
		wantError(t, get(e.as(mode, keyOf(), nil), "/api/v1/orgs/-/libyears"), 403, "")
	}
	for mode, status := range map[string]int{"strict": 503, "ee": 500} {
		wantError(t, get(e.as(mode, ghUser(), rbacDown), "/api/v1/orgs/-/libyears"), status, "rbac-unavailable")
	}
}

// parseT parses an API timestamp.
func parseT(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v.UTC()
}

// Spec 7.6 "LibYears" (U-28) and "Limits of the report data", Spec 7.2
// (500 only for an internal fault), M3 round 4 R4-FP-02: aggregates whose
// sum is not finite (stored before the ingest bound of Spec 7.6) give the
// system value 0 with a warning, not a 500 for every caller; the entries
// of details keep their values.
func TestSystemLibYearsOverflow(t *testing.T) {
	e := newEnv(t)
	huge := `{"libYears":{"total":1e308,"managers":{"npm":1e308}},"dependencyStatus":{"outdated":0,"total":0}}`
	e.aggregate(t, e.org(t, "alpha"), `{}`, `{}`, `{}`, huge, time.Now())
	e.aggregate(t, e.org(t, "beta"), `{}`, `{}`, `{}`, huge, time.Now())
	for mode, h := range e.handlers() {
		s := want200[libYearsT](t, get(h, "/api/v1/orgs/-/libyears?details=true"))
		if !sameLib(s.LibYearsWithStatus, lib(0, nil, 0, 0)) || s.Details == nil || len(*s.Details) != 2 ||
			(*s.Details)[0].LibYears.Total != 1e308 {
			t.Fatalf("%s system %+v", mode, s)
		}
	}
}
