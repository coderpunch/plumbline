package restapi

import (
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// RPT-10 (R-04), EE-146, EE-152, Spec 7.3.5 getRepositoryStats and Spec 7.2:
// orgRepo is the rest of the path; state is removed, org-suspended or
// installed; status is the mapped status; pullRequestStats counts the
// pull_request rows at the request; limit is checked and has no other
// effect (U-46); a removed repository is served; an unknown repository
// gets 404 for the secret and 403 for a caller with one name.
func TestGetRepositoryStats(t *testing.T) {
	e := newEnv(t)
	_, repo := e.Repo(t, "coderpunch/h3xinfra")
	e.Exec(t, `UPDATE plumbline.repo SET status = 'kernel-out-of-memory', installed_at = now() WHERE id = $1`, repo)
	e.pull(t, repo, 1, "open", false)
	e.pull(t, repo, 2, "merged", false)
	e.pull(t, repo, 3, "closed", true)
	e.pull(t, repo, 4, "open", true)
	_, gone := e.Repo(t, "coderpunch/gone")
	e.Exec(t, `UPDATE plumbline.repo SET state = 'removed', removed_at = now() WHERE id = $1`, gone)
	susp, _ := e.Repo(t, "frozen/repo")
	e.Exec(t, `UPDATE plumbline.org SET suspended = true WHERE id = $1`, susp)
	sub := e.org(t, "group/sub")
	e.Exec(t, `INSERT INTO plumbline.repo (org_id, platform_key, full_name, name) VALUES ($1, 'deep', 'group/sub/deep', 'deep')`, sub)

	for mode, h := range e.handlers() {
		s := want200[repoStatsT](t, get(h, "/api/v1/repos/coderpunch/h3xinfra?limit=5"))
		want := repoStatsT{ID: strconv.FormatInt(repo, 10), Name: "h3xinfra", FullName: "coderpunch/h3xinfra",
			QueueName: "main", InstalledAt: s.InstalledAt, State: "installed", Status: "resource-limit",
			PullRequestStats: PullRequestSummary{Merged: 1, Open: 2, Ignored: 2, Total: 4}}
		if s != want || s.InstalledAt == nil {
			t.Fatalf("%s stats %+v, want %+v", mode, s, want)
		}
		if g := want200[repoStatsT](t, get(h, "/api/v1/repos/coderpunch/gone")); g.State != "removed" || g.RemovedAt == nil ||
			g.Status != "unknown" {
			t.Fatalf("%s gone %+v", mode, g)
		}
		if f := want200[repoStatsT](t, get(h, "/api/v1/repos/frozen/repo")); f.State != "org-suspended" {
			t.Fatalf("%s frozen %+v", mode, f)
		}
		for _, p := range []string{"/api/v1/repos/group/sub/deep", "/api/v1/repos/group%2Fsub/deep"} {
			if d := want200[repoStatsT](t, get(h, p)); d.FullName != "group/sub/deep" || d.Name != "deep" {
				t.Fatalf("%s %s: %+v", mode, p, d)
			}
		}
		wantError(t, get(h, "/api/v1/repos/coderpunch/h3xinfra?limit=0"), 400, "invalid-limit")
		wantError(t, get(h, "/api/v1/repos/coderpunch/none"), 404, "repo-not-installed")
		one := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "none"}), nil)
		wantError(t, get(one, "/api/v1/repos/coderpunch/none"), 403, "")
		wantError(t, get(one, "/api/v1/repos/coderpunch/h3xinfra"), 403, "")
		reader := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "h3xinfra"}), nil)
		want200[repoStatsT](t, get(reader, "/api/v1/repos/coderpunch/h3xinfra"))
	}
	for mode, status := range map[string]int{"strict": 503, "ee": 500} {
		wantError(t, get(e.as(mode, ghUser(), rbacDown), "/api/v1/repos/coderpunch/h3xinfra"), status, "rbac-unavailable")
	}
}

// RPT-10 (R-04), EE-145, EE-153, Spec 7.3.5 getPullRequests: prNumber,
// highest first; the first limit rows without a cursor; the state filter;
// an unknown repository gets 404 in strict mode and [] in ee mode (for the
// secret), and 403 for a caller with one name in both modes.
func TestGetPullRequests(t *testing.T) {
	e := newEnv(t)
	_, repo := e.Repo(t, "coderpunch/h3xinfra")
	for i, st := range []string{"open", "merged", "closed", "open", "merged"} {
		e.pull(t, repo, i+1, st, false)
	}
	e.Exec(t, `UPDATE plumbline.pull_request SET pr_created_at = now() WHERE number = 1`)
	nums := func(items []pullT) []int64 {
		out := []int64{}
		for _, p := range items {
			out = append(out, p.PRNumber)
		}
		return out
	}
	for mode, h := range e.handlers() {
		base := "/api/v1/repos/coderpunch/h3xinfra/-/pulls"
		cases := []struct {
			query string
			want  []int64
		}{
			{"", []int64{5, 4, 3, 2, 1}},
			{"?state=all", []int64{5, 4, 3, 2, 1}},
			{"?state=open", []int64{4, 1}},
			{"?state=merged", []int64{5, 2}},
			{"?state=closed", []int64{3}},
			{"?limit=2", []int64{5, 4}},
		}
		for _, tc := range cases {
			w := get(h, base+tc.query)
			got := want200[[]pullT](t, w)
			if g := nums(got); !slices.Equal(g, tc.want) {
				t.Fatalf("%s %q: %v, want %v", mode, tc.query, g, tc.want)
			}
			if w.Header().Get(HeaderNextCursor) != "" || w.Header().Get("Link") != "" {
				t.Fatalf("%s %q: a cursor", mode, tc.query)
			}
		}
		all := want200[[]pullT](t, get(h, base))
		first := all[len(all)-1]
		if first.RepoID != strconv.FormatInt(repo, 10) || first.PRCreatedAt == nil || first.BranchName != "renovate/x-1" ||
			first.State != "open" || first.Link != "https://github.com/pr/1" || first.PRTitle == "" {
			t.Fatalf("%s item %+v", mode, first)
		}
		if all[0].PRCreatedAt != nil {
			t.Fatalf("%s prCreatedAt of #5: %v", mode, *all[0].PRCreatedAt)
		}
		wantError(t, get(h, base+"?state=draft"), 400, "invalid-parameter")
		one := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "none"}), nil)
		wantError(t, get(one, "/api/v1/repos/coderpunch/none/-/pulls"), 403, "")
	}
	wantError(t, get(e.strict, "/api/v1/repos/coderpunch/none/-/pulls"), 404, "repo-not-installed")
	if got := want200[[]pullT](t, get(e.ee, "/api/v1/repos/coderpunch/none/-/pulls")); len(got) != 0 {
		t.Fatalf("ee unknown repository: %v", got)
	}
}

// RPT-10 (R-04), EE-147, EE-154, Spec 7.3.5 getRepositoryDashboard and Spec
// 7.3.5 "stored JSON": the stored dashboard after the typed decode (prNo
// null without a pull request, plumblineResult; a stored null of a field
// that OA marks nullable, sourceUrl and currentValue, stays null and an
// absent one stays absent, Spec 7.6 "Dashboard model", M3 review finding
// G3-R1-03); a repository without a
// report, a report without a dashboard and a dashboard of a bad shape (an
// updateType outside the OA enum, a wrong JSON type) give 200 {}; an
// unknown repository gets 404.
func TestGetRepositoryDashboard(t *testing.T) {
	e := newEnv(t)
	_, repo := e.Repo(t, "coderpunch/h3xinfra")
	dash := `{"notes":{"repoProblems":["WARN: x"]},"updates":{"open":[{"branchName":"renovate/a","prTitle":"Update a","prNo":12,` +
		`"plumblineResult":"done","upgrades":[{"depName":"a","updates":[{"newValue":"2.0.0","updateType":"major"}]},` +
		`{"depName":"d","currentValue":null,"currentDigest":"sha256:1"}]}],` +
		`"awaitingSchedule":[{"branchName":"renovate/b","prNo":null}]},` +
		`"deps":{"npm":{"package.json":[{"packageFile":"package.json","deps":[{"depName":"a","currentValue":"1.0.0",` +
		`"sourceUrl":"https://github.com/a/a"},{"depName":"d","currentValue":null,"sourceUrl":null}]}]}}}`
	e.report(t, repo, nil, &dash, nil, time.Now())
	e.Repo(t, "coderpunch/noreport")
	_, nodash := e.Repo(t, "coderpunch/nodash")
	e.report(t, nodash, ptr("done"), nil, nil, time.Now())
	_, badType := e.Repo(t, "coderpunch/badtype")
	e.report(t, badType, nil, ptr(`{"updates":{"open":[{"upgrades":[{"updates":[{"updateType":"huge"}]}]}]}}`), nil, time.Now())
	_, badJSON := e.Repo(t, "coderpunch/badjson")
	e.report(t, badJSON, nil, ptr(`{"notes":{"repoProblems":"one"}}`), nil, time.Now())

	for mode, h := range e.handlers() {
		w := get(h, "/api/v1/repos/coderpunch/h3xinfra/-/dashboard")
		var got, want any
		_ = json.Unmarshal([]byte(dash), &want)
		got = want200[any](t, w)
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		if string(gb) != string(wb) {
			t.Fatalf("%s dashboard\n got %s\nwant %s", mode, gb, wb)
		}
		for _, name := range []string{"noreport", "nodash", "badtype", "badjson"} {
			w := get(h, "/api/v1/repos/coderpunch/"+name+"/-/dashboard")
			if w.Code != 200 || w.Body.String() != "{}\n" {
				t.Fatalf("%s %s: %d %q", mode, name, w.Code, w.Body.String())
			}
		}
		wantError(t, get(h, "/api/v1/repos/coderpunch/none/-/dashboard"), 404, "repo-not-installed")
		one := e.as(mode, keyOf(auth.Grant{Scope: auth.ScopeRepoRead, Org: "coderpunch", Repo: "none"}), nil)
		wantError(t, get(one, "/api/v1/repos/coderpunch/none/-/dashboard"), 403, "")
	}
}
