//go:build cluster

package cluster

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/jobpod"
)

// botState is what the Plumbline bot can have written to a repository
// (Spec 13.2.4 SP-17: branches, pull requests, issues and statuses).
type botState struct {
	defaultBranch string
	branches      map[string]string   // each branch name: its head SHA
	botBranches   map[string]bool     // a bot branch prefix (Spec 4.5) or the head of a bot pull request
	items         map[int]botItem     // the pull requests and issues that the bot created, by number
	statuses      map[string]int      // the head SHA of each bot branch and of the default branch: commit statuses of the bot
	checks        map[string][]string // the same SHAs: one fingerprint for each check run of the bot
}

// botItem is one pull request or issue of the bot. updated_at changes with
// each edit, comment, label or push (GitHub REST API).
type botItem struct {
	pr        bool
	state     string
	updatedAt string
	comments  int
}

// githubPages calls a GitHub list endpoint page by page (100 items) and
// gives each page to each.
func githubPages(t *testing.T, token, path string, each func(body []byte) int) {
	t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; page <= 20; page++ {
		p := path + sep + "per_page=100&page=" + strconv.Itoa(page)
		status, body := githubAPI(t, token, http.MethodGet, p, nil)
		if status != http.StatusOK {
			t.Fatalf("GitHub %s: %d %.300s", p, status, body)
		}
		if each(body) < 100 {
			return
		}
	}
	t.Fatalf("GitHub %s: more than 2000 items", path)
}

// decodeList decodes one page of a GitHub list into v and returns its length.
func decodeList[T any](t *testing.T, body []byte, v *[]T) int {
	t.Helper()
	var page []T
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("GitHub list: %v", err)
	}
	*v = append(*v, page...)
	return len(page)
}

// readBotState reads what the bot wrote to repo (GitHub REST API, all
// pages). prefixes are the bot branch prefixes of the deployed
// configuration (webhook.EffectiveBranchPrefixes, Spec 4.5).
//
// Design choice: SP-17 compares two snapshots (botChanges), so a bot object
// of an earlier run counts only if the dry run changed it.
func readBotState(t *testing.T, token, repo, bot string, prefixes []string) botState {
	t.Helper()
	s := botState{
		branches: map[string]string{}, botBranches: map[string]bool{}, items: map[int]botItem{},
		statuses: map[string]int{}, checks: map[string][]string{},
	}
	var r struct {
		DefaultBranch string `json:"default_branch"`
	}
	status, body := githubAPI(t, token, http.MethodGet, "/repos/"+repo, nil)
	if status != http.StatusOK || json.Unmarshal(body, &r) != nil || r.DefaultBranch == "" {
		t.Fatalf("GitHub /repos/%s: %d %.300s", repo, status, body)
	}
	s.defaultBranch = r.DefaultBranch

	var branches []struct {
		Name   string `json:"name"`
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	githubPages(t, token, "/repos/"+repo+"/branches", func(b []byte) int { return decodeList(t, b, &branches) })
	for _, b := range branches {
		s.branches[b.Name] = b.Commit.SHA
		for _, p := range prefixes {
			if strings.HasPrefix(b.Name, p) {
				s.botBranches[b.Name] = true
			}
		}
	}

	var prs []struct {
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Head struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	githubPages(t, token, "/repos/"+repo+"/pulls?state=all", func(b []byte) int { return decodeList(t, b, &prs) })
	for _, p := range prs {
		if p.User.Login == bot {
			if _, ok := s.branches[p.Head.Ref]; ok {
				s.botBranches[p.Head.Ref] = true
			}
		}
	}

	// The issues endpoint lists the pull requests too (field pull_request).
	var items []struct {
		Number      int              `json:"number"`
		State       string           `json:"state"`
		UpdatedAt   string           `json:"updated_at"`
		Comments    int              `json:"comments"`
		PullRequest *json.RawMessage `json:"pull_request"`
	}
	githubPages(t, token, "/repos/"+repo+"/issues?state=all&creator="+url.QueryEscape(bot),
		func(b []byte) int { return decodeList(t, b, &items) })
	for _, i := range items {
		s.items[i.Number] = botItem{pr: i.PullRequest != nil, state: i.State, updatedAt: i.UpdatedAt, comments: i.Comments}
	}

	heads := []string{s.branches[s.defaultBranch]}
	for b := range s.botBranches {
		heads = append(heads, s.branches[b])
	}
	slug := strings.TrimSuffix(bot, "[bot]")
	for _, sha := range heads {
		if _, done := s.statuses[sha]; done || sha == "" {
			continue
		}
		var statuses []struct {
			Creator struct {
				Login string `json:"login"`
			} `json:"creator"`
		}
		githubPages(t, token, "/repos/"+repo+"/commits/"+sha+"/statuses", func(b []byte) int { return decodeList(t, b, &statuses) })
		s.statuses[sha] = 0
		for _, st := range statuses {
			if st.Creator.Login == bot {
				s.statuses[sha]++
			}
		}
		s.checks[sha] = nil
		githubPages(t, token, "/repos/"+repo+"/commits/"+sha+"/check-runs", func(b []byte) int {
			var page struct {
				CheckRuns []struct {
					ID          int64  `json:"id"`
					Status      string `json:"status"`
					Conclusion  string `json:"conclusion"`
					CompletedAt string `json:"completed_at"`
					App         struct {
						Slug string `json:"slug"`
					} `json:"app"`
				} `json:"check_runs"`
			}
			if err := json.Unmarshal(b, &page); err != nil {
				t.Fatalf("GitHub check runs of %s: %v", sha, err)
			}
			for _, c := range page.CheckRuns {
				if c.App.Slug == slug {
					s.checks[sha] = append(s.checks[sha], fmt.Sprintf("%d %s %s %s", c.ID, c.Status, c.Conclusion, c.CompletedAt))
				}
			}
			return len(page.CheckRuns)
		})
	}
	return s
}

// botChanges returns each write of the bot between two snapshots (SP-17,
// Spec 13.2.4): a new branch; a bot branch or the default branch that moved
// or went away; a new pull request or issue of the bot, or one whose state,
// comments or updated_at changed; a new commit status of the bot on a head
// of the second snapshot; a new or changed check run of the bot on such a
// head.
func botChanges(before, after botState) []string {
	var out []string
	for _, b := range sortedKeys(after.branches) {
		if _, ok := before.branches[b]; !ok {
			out = append(out, fmt.Sprintf("the branch %s is new", b))
		}
	}
	for _, b := range sortedKeys(before.branches) {
		if b != before.defaultBranch && !before.botBranches[b] && !after.botBranches[b] {
			continue
		}
		switch sha, ok := after.branches[b]; {
		case !ok:
			out = append(out, fmt.Sprintf("the branch %s went away", b))
		case sha != before.branches[b]:
			out = append(out, fmt.Sprintf("the branch %s moved from %s to %s", b, before.branches[b], sha))
		}
	}
	for _, n := range sortedInts(after.items) {
		kind := "issue"
		if after.items[n].pr {
			kind = "pull request"
		}
		old, ok := before.items[n]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("the %s #%d is new", kind, n))
		case old != after.items[n]:
			out = append(out, fmt.Sprintf("the %s #%d changed: state %s to %s, comments %d to %d, updated_at %s to %s",
				kind, n, old.state, after.items[n].state, old.comments, after.items[n].comments, old.updatedAt, after.items[n].updatedAt))
		}
	}
	for _, sha := range sortedKeys(after.statuses) {
		if d := after.statuses[sha] - before.statuses[sha]; d > 0 {
			out = append(out, fmt.Sprintf("%d new commit statuses of the bot on %s", d, sha))
		}
	}
	for _, sha := range sortedKeys(after.checks) {
		for _, c := range after.checks[sha] {
			if !slices.Contains(before.checks[sha], c) {
				out = append(out, fmt.Sprintf("a new or changed check run of the bot on %s: %s", sha, c))
			}
		}
	}
	return out
}

// sortedInts returns the keys of m in order.
func sortedInts[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// TestSP17DryRunNoWrites runs one job of a pool with the pool key
// dryRun: full on a sandbox repository (SP-17, FR-QUEUE-014). The job
// config.json must have dryRun: full (Spec 5.4.1, the fixed key of the
// controller). The repository must show no branch, pull request, issue,
// commit status or check run of the bot (Spec 12.9.3): no new one, and no
// change of one that an earlier run wrote (botChanges). The sandbox
// repository needs an outdated dependency, so that a normal run would write.
// Its jobs must resolve to a queue that only a dryRun: full pool serves
// (README.md, preconditions of SP-17).
func TestSP17DryRunNoWrites(t *testing.T) {
	a, k := newAPI(t), newKube(t)
	v := need(t, envSP17Repo, envGitHubToken, envBotLogin)
	repo, token, bot := v[envSP17Repo], v[envGitHubToken], v[envBotLogin]
	_, cfg := k.deployedConfig(t, appsNS)

	prefixes := cfg.Webhook.EffectiveBranchPrefixes()
	before := readBotState(t, token, repo, bot, prefixes)
	id := a.enqueue(t, repo)
	a.cancelAtEnd(t, id)
	t.Logf("job %s of %s", id, repo)
	d := a.waitRunning(t, id, 15*time.Minute)

	// The pool of the job has the pool key dryRun: full (Spec 9.2).
	if d.Pool == nil {
		t.Fatalf("job %s has no pool in state running", id)
	}
	found := false
	for _, p := range cfg.Pools {
		if p.Name == *d.Pool {
			found = true
			if p.DryRun != "full" {
				t.Fatalf("job %s runs in pool %s without dryRun: full: fix the assignment of %s (README.md)", id, p.Name, repo)
			}
		}
	}
	if !found {
		t.Fatalf("job %s: pool %s is not in the deployed configuration", id, *d.Pool)
	}

	// config.json of the job Secret (Spec 5.2.4) has the fixed key dryRun: full.
	// The file holds the job token: the test reads only the key dryRun.
	var conf struct {
		DryRun *string `json:"dryRun"`
	}
	if err := json.Unmarshal(k.secretValue(t, jobNS, jobpod.JobName(id), "config.json"), &conf); err != nil {
		t.Fatalf("config.json of job %s is no JSON object", id)
	}
	if conf.DryRun == nil || *conf.DryRun != "full" {
		t.Errorf("config.json of job %s: dryRun %v, want \"full\" (Spec 5.4.1)", id, conf.DryRun)
	}

	d = a.waitFinished(t, id, 60*time.Minute)
	if d.outcome() != "success" {
		t.Errorf("job %s: outcome %q, want success", id, d.outcome())
	}
	dry := 0
	for _, l := range a.debugLog(t, id) {
		if s, _ := l["msg"].(string); strings.HasPrefix(s, "DRY-RUN:") {
			dry++
		}
	}
	if dry == 0 {
		t.Errorf("the debug log of job %s has no DRY-RUN line: the CLI did not run in dry-run mode", id)
	}

	after := readBotState(t, token, repo, bot, prefixes)
	for _, c := range botChanges(before, after) {
		t.Errorf("the dry run wrote to %s: %s", repo, c)
	}
	if !t.Failed() {
		t.Logf("SP-17 record: job %s, pool %s, %d DRY-RUN lines, no write of %s", id, *d.Pool, dry, bot)
	}
}
