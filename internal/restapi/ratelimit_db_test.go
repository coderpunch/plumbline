package restapi

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// snap writes the rate_limit_snapshot of an organization for its current
// installation (other: another installation).
func (e *env) snap(t *testing.T, orgID int64, body string, age time.Duration, other bool) {
	t.Helper()
	e.Exec(t, `INSERT INTO plumbline.rate_limit_snapshot (org_id, installation_id, snapshot, updated_at)
VALUES ($1, (SELECT installation_id FROM plumbline.org WHERE id = $1) + CASE WHEN $2 THEN 1000 ELSE 0 END, $3,
        now() - make_interval(secs => $4))`, orgID, other, body, age.Seconds())
}

// core is a GET /rate_limit body with the core values used of limit.
func core(used, limit int) string {
	return `{"resources":{"core":{"limit":` + strconv.Itoa(limit) + `,"remaining":` + strconv.Itoa(limit-used) + `,"reset":1764000000,"used":` +
		strconv.Itoa(used) + `},"graphql":{"limit":5000,"remaining":4999,"reset":1764000000,"used":1}},` +
		`"rate":{"limit":` + strconv.Itoa(limit) + `,"remaining":` + strconv.Itoa(limit-used) + `,"reset":1764000000,"used":` + strconv.Itoa(used) + `}}`
}

func rateOrgs(items []rateT) []string {
	out := []string{}
	for _, r := range items {
		out = append(out, r.Org)
	}
	return out
}

// R-07, EE-139, EE-140, EE-155, Spec 7.3.5 rate-limit operations and Spec
// 7.2: the stored snapshot of the current installation (another
// installation counts as none, M3 Q-47); the core usage used × 100 /
// limit (0 for limit 0) as a numeric value; the filters state, q,
// usagePercentage (at or above) and stale; sort=usage, highest first, then
// name; the keyset pages and the filter string of the cursor (Q-48);
// isStale from rateLimits.github.staleAfter (U-51); a stored body of a bad
// shape gives the zero value; 204 without a snapshot; the 404 and 403
// rules (Spec 7.2 org rule 5).
func TestRateLimitSnapshots(t *testing.T) {
	e := newEnv(t)
	alpha := e.org(t, "alpha")
	e.snap(t, alpha, core(50, 100), 0, false)
	bravo := e.org(t, "bravo")
	e.snap(t, bravo, core(4500, 5000), 20*time.Minute, false)
	charlie := e.org(t, "charlie")
	e.snap(t, charlie, core(1, 3), 0, false)
	delta := e.org(t, "delta")
	e.snap(t, delta, core(0, 0), 0, false)
	e.snap(t, e.org(t, "echo"), core(99, 100), 0, true)
	e.org(t, "foxtrot")
	golf := e.org(t, "golf")
	e.snap(t, golf, `{"resources":{"core":{"limit":"many","used":1}},"rate":{}}`, 0, false)
	hotel := e.org(t, "hotel")
	e.snap(t, hotel, core(10, 100), 0, false)
	e.Exec(t, `UPDATE plumbline.org SET removed_at = now() WHERE id = $1`, hotel)

	base := "/api/v1/orgs/-/rate-limit"
	for mode, h := range e.handlers() {
		cases := []struct {
			query string
			want  []string
		}{
			{"", []string{"alpha", "bravo", "charlie", "delta", "golf"}},
			{"?sort=usage", []string{"bravo", "alpha", "charlie", "delta", "golf"}},
			{"?usagePercentage=50", []string{"alpha", "bravo"}},
			{"?usagePercentage=50&sort=usage", []string{"bravo", "alpha"}},
			{"?usagePercentage=33.4", []string{"alpha", "bravo"}},
			{"?usagePercentage=33.3", []string{"alpha", "bravo", "charlie"}},
			{"?usagePercentage=0", []string{"alpha", "bravo", "charlie", "delta", "golf"}},
			{"?usagePercentage=100", []string{}},
			{"?stale=true", []string{"bravo"}},
			{"?stale=false", []string{"alpha", "charlie", "delta", "golf"}},
			{"?q=AL", []string{"alpha"}},
			{"?state=all", []string{"alpha", "bravo", "charlie", "delta", "golf", "hotel"}},
			{"?state=uninstalled", []string{"hotel"}},
		}
		for _, tc := range cases {
			got := rateOrgs(want200[[]rateT](t, get(h, base+tc.query)))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("%s %q: %v, want %v", mode, tc.query, got, tc.want)
			}
		}
		items := want200[[]rateT](t, get(h, base))
		a, g := items[0], items[4]
		if a.Org != "alpha" || a.IsStale || a.Snapshot.Resources["core"] != (RateLimit{Limit: 100, Remaining: 50, Reset: 1764000000, Used: 50}) ||
			a.Snapshot.Resources["graphql"].Used != 1 || a.Snapshot.Rate.Limit != 100 || a.UpdatedAt == "" {
			t.Fatalf("%s alpha %+v", mode, a)
		}
		if g.Org != "golf" || len(g.Snapshot.Resources) != 1 || g.Snapshot.Resources["core"] != (RateLimit{}) || g.Snapshot.Rate != (RateLimit{}) {
			t.Fatalf("%s golf %+v", mode, g)
		}
		if !items[1].IsStale {
			t.Fatalf("%s bravo not stale", mode)
		}
		// The pages of both sorts.
		for query, want := range map[string][]string{
			"?limit=2":            {"alpha", "bravo", "charlie", "delta", "golf"},
			"?limit=2&sort=usage": {"bravo", "alpha", "charlie", "delta", "golf"},
			"?limit=1&sort=usage&usagePercentage=0.5": {"bravo", "alpha", "charlie"},
		} {
			var paged []string
			for _, p := range pages[rateT](t, h, base+query) {
				paged = append(paged, rateOrgs(p)...)
			}
			if !slices.Equal(paged, want) {
				t.Fatalf("%s %s pages %v, want %v", mode, query, paged, want)
			}
		}
		cur := get(h, base+"?limit=1&sort=usage").Header().Get(HeaderNextCursor)
		wantError(t, get(h, base+"?limit=1&cursor="+cur), 400, "invalid-cursor")
		wantError(t, get(h, base+"?limit=1&sort=usage&stale=false&cursor="+cur), 400, "invalid-cursor")
		// Spec 7.2 Pagination: a cursor whose usage value is not the
		// canonical numeric text of Q-48 gets 400 invalid-cursor, also a form
		// that strconv.ParseFloat takes and PostgreSQL numeric refuses (M3
		// review finding G3-R1-02). The cursor is unsigned, so a client can
		// change k[0] of a real cursor and keep f.
		raw, err := base64.RawURLEncoding.DecodeString(cur)
		if err != nil {
			t.Fatal(err)
		}
		var body cursorBody
		if err := json.Unmarshal(raw, &body); err != nil || len(body.K) != 3 {
			t.Fatalf("cursor %s: %v", raw, err)
		}
		for _, usage := range []string{"0x1p-2", "0x1.8p1", "1e2", "NaN", "Inf", "+1", " 1", "1.", ".5", "1_0", ""} {
			body.K[0] = usage
			b, _ := json.Marshal(body)
			wantError(t, get(h, base+"?limit=1&sort=usage&cursor="+base64.RawURLEncoding.EncodeToString(b)),
				400, "invalid-cursor")
		}
		for _, q := range []string{"usagePercentage=101", "usagePercentage=-1", "usagePercentage=x", "sort=name",
			"stale=maybe", "state=gone"} {
			wantError(t, get(h, base+"?"+q), 400, "invalid-parameter")
		}

		// getOrgRateLimitSnapshot.
		one := want200[rateT](t, get(h, "/api/v1/orgs/alpha/-/rate-limit"))
		if one.IsStale || one.Snapshot.Resources["core"].Used != 50 || one.Org != "" {
			t.Fatalf("%s alpha %+v", mode, one)
		}
		if b := want200[rateT](t, get(h, "/api/v1/orgs/bravo/-/rate-limit")); !b.IsStale {
			t.Fatalf("%s bravo %+v", mode, b)
		}
		for _, name := range []string{"echo", "foxtrot"} {
			if w := get(h, "/api/v1/orgs/"+name+"/-/rate-limit"); w.Code != 204 || w.Body.Len() != 0 {
				t.Fatalf("%s %s: %d %q", mode, name, w.Code, w.Body.String())
			}
		}
		wantError(t, get(h, "/api/v1/orgs/nobody/-/rate-limit"), 404, "org-not-found")
		oneName := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgRead, Org: "nobody"}), nil)
		wantError(t, get(oneName, "/api/v1/orgs/nobody/-/rate-limit"), 403, "")
		wantError(t, get(oneName, "/api/v1/orgs/alpha/-/rate-limit"), 403, "")
		reader := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgRead, Org: "alpha"}), nil)
		want200[rateT](t, get(reader, "/api/v1/orgs/alpha/-/rate-limit"))
	}
	// U-51: isStale follows rateLimits.github.staleAfter.
	hour := func(c *config.Config) { c.RateLimits.GitHub.StaleAfter = time.Hour }
	h := e.as("strict", nil, nil, hour)
	if got := rateOrgs(want200[[]rateT](t, get(h, base+"?stale=true"))); len(got) != 0 {
		t.Fatalf("staleAfter 1h: stale %v", got)
	}
	if b := want200[rateT](t, get(h, "/api/v1/orgs/bravo/-/rate-limit")); b.IsStale {
		t.Fatal("staleAfter 1h: bravo is stale")
	}
}

// Spec 8.4 "List filters" and U-34 on getOrgRateLimitSnapshots: only the
// organizations with org:read, filtered before the page cut; no grant
// gives 403; a platform that does not answer gives rbac-unavailable.
func TestRateLimitSnapshotsFilter(t *testing.T) {
	e := newEnv(t)
	for _, n := range []string{"alpha", "bravo", "charlie", "delta"} {
		e.snap(t, e.org(t, n), core(1, 10), 0, false)
	}
	base := "/api/v1/orgs/-/rate-limit"
	for _, mode := range []string{"strict", "ee"} {
		rbac := rbacFake(func(req auth.Requirement) bool {
			return slices.Contains(req.AnyOf, auth.ScopeOrgRead) && (req.Org == "bravo" || req.Org == "delta")
		})
		p := pages[rateT](t, e.as(mode, ghUser(), rbac), base+"?limit=1")
		if len(p) != 2 || p[0][0].Org != "bravo" || p[1][0].Org != "delta" {
			t.Fatalf("%s RBAC pages %v", mode, p)
		}
		writer := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeOrgWrite, Org: "charlie"}), nil)
		if got := rateOrgs(want200[[]rateT](t, get(writer, base))); !slices.Equal(got, []string{"charlie"}) {
			t.Fatalf("%s org:write includes org:read: %v", mode, got)
		}
		wantError(t, get(e.as(mode, keyOf(), nil), base), 403, "")
	}
	for mode, status := range map[string]int{"strict": 503, "ee": 500} {
		wantError(t, get(e.as(mode, ghUser(), rbacDown), base), status, "rbac-unavailable")
		wantError(t, get(e.as(mode, ghUser(), rbacDown), "/api/v1/orgs/alpha/-/rate-limit"), status, "rbac-unavailable")
	}
}
