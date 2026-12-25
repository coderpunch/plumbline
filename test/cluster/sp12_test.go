//go:build cluster

package cluster

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
)

// Environment variables of SP-12 (Spec 13.2).
const (
	envSP12Repo = "H3X_SP12_REPO" // a sandbox repository with two base branches (baseBranches), <owner>/<repo>
	// envSP12Base is the base branch that the owner expects the ingest to
	// take (the first base branch with package files); optional: without
	// it the test only records the branch.
	envSP12Base = "H3X_SP12_BASE_BRANCH"
)

// sp12Query reads the base branch and the index time of each usage of the
// repository endpoint (Spec 7.7, repository-packages.graphql).
const sp12Query = `query($after: String) { searchUsages(first: 1000, after: $after) {
  nodes { baseBranch packageFilePath indexedAt } pageInfo { hasNextPage endCursor } } }`

type sp12Usage struct {
	BaseBranch      string    `json:"baseBranch"`
	PackageFilePath string    `json:"packageFilePath"`
	IndexedAt       time.Time `json:"indexedAt"`
}

// sp12Usages reads all usages of the repository through
// repoPackagesGraphql.
func sp12Usages(t *testing.T, a api, repo string) []sp12Usage {
	t.Helper()
	var out []sp12Usage
	var after *string
	for page := 0; page < 100; page++ {
		status, body := a.call(t, http.MethodPost, "/api/v1beta1/repos/"+repo+"/-/packages/graphql",
			map[string]any{"query": sp12Query, "variables": map[string]any{"after": after}})
		if status != http.StatusOK {
			t.Fatalf("repoPackagesGraphql: %d %s", status, body)
		}
		var res struct {
			Data *struct {
				SearchUsages struct {
					Nodes    []sp12Usage `json:"nodes"`
					PageInfo struct {
						HasNextPage bool    `json:"hasNextPage"`
						EndCursor   *string `json:"endCursor"`
					} `json:"pageInfo"`
				} `json:"searchUsages"`
			} `json:"data"`
			Errors []json.RawMessage `json:"errors"`
		}
		if err := json.Unmarshal(body, &res); err != nil || res.Data == nil || len(res.Errors) > 0 {
			t.Fatalf("repoPackagesGraphql answer %s: %v", body, err)
		}
		out = append(out, res.Data.SearchUsages.Nodes...)
		if !res.Data.SearchUsages.PageInfo.HasNextPage {
			return out
		}
		after = res.Data.SearchUsages.PageInfo.EndCursor
	}
	t.Fatal("repoPackagesGraphql: more than 100 pages")
	return nil
}

// TestSP12 is SP-12 (Spec 13.2, FR-RPT-001): one job of a repository with
// two base branches; the package index of the ingest has the usages of one
// base branch only, the base branch of the report (Spec 7.6 "Repository
// report": the first key of the cache scan map with package files, else
// the report defaultBranch; Spec 7.7 "Index writes"). The test logs the
// branch for the SP-12 record of docs/milestones/M5.md. Preconditions:
// api.enableReporting and api.betaPackagesEnabled are true, and the pool of
// the repository has packageIndex: true.
func TestSP12(t *testing.T) {
	a := newAPI(t)
	repo := need(t, envSP12Repo)[envSP12Repo]
	want := strings.TrimSpace(getenvDefault(envSP12Base, ""))

	jobID := a.enqueue(t, repo)
	a.cancelAtEnd(t, jobID)
	d := a.waitFinished(t, jobID, 45*time.Minute)
	if d.outcome() != "success" || d.Result == nil || !d.Result.ReportPresent || d.CompletedAt == nil {
		t.Fatalf("job %s: outcome %q, result %+v; SP-12 needs a successful job with a report", jobID, d.outcome(), d.Result)
	}
	// The ingest task writes the index after the job end (Spec 7.6 step 8).
	var usages []sp12Usage
	if err := waitFor(10*time.Minute, 10*time.Second, func() (bool, error) {
		usages = sp12Usages(t, a, repo)
		if len(usages) == 0 {
			return false, nil
		}
		for _, u := range usages {
			if u.IndexedAt.Before(d.CompletedAt.Add(-time.Minute)) {
				return false, nil
			}
		}
		return true, nil
	}); err != nil {
		t.Fatalf("no package index of job %s for %s: %v (%d usages)", jobID, repo, err, len(usages))
	}
	branches := map[string]int{}
	for _, u := range usages {
		branches[u.BaseBranch]++
	}
	names := make([]string, 0, len(branches))
	for b := range branches {
		names = append(names, b)
	}
	sort.Strings(names)
	t.Logf("SP-12 record: repository %s, job %s, %d usages, base branches of the index %v", repo, jobID, len(usages), names)
	if len(names) != 1 {
		t.Fatalf("the index has the usages of %d base branches %v, want one (Spec 7.6)", len(names), names)
	}
	if want != "" && names[0] != want {
		t.Fatalf("base branch of the index %q, want %q (%s)", names[0], want, envSP12Base)
	}
}
