//go:build cluster

package cluster

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Environment variables of ET-08 (Spec 13.2, FR-RPT-007).
const (
	envET08Repos     = "H3X_ET08_REPOS"         // comma-separated sandbox repositories with the Dependency Dashboard on
	envET08Title     = "H3X_ET08_TITLE"         // the dashboard title (default "Dependency Dashboard")
	envET08CLISource = "H3X_ET08_CLI_DASHBOARD" // dependency-dashboard.js (or .ts) of the pinned CLI, for TestET08HeadingTable
)

// et08Lists are the 11 lists of BranchUpdates (OA:L3359-L3405) in the order
// of the table of Spec 7.6 "Dashboard model".
var et08Lists = []string{
	"pendingApproval", "awaitingSchedule", "rateLimited", "errored", "prCreationApprovalRequired",
	"editedOrBlocked", "pendingStatusChecks", "pendingBranchAutomerge", "otherBranches", "open",
	"ignoredOrBlocked",
}

// et08Headings is the heading table of ET-08 (Spec 7.6: "The test ET-08
// holds a table of these headings from the source of the pinned CLI"): the
// title of each getBranchesListMd call of
// renovate/lib/workers/repository/dependency-dashboard.ts:L509-L637 of CLI
// 45.3.2, and the BranchUpdates list of the 7.6 table. The CLI writes each
// list as "## <title>" (L310). TestET08HeadingTable checks this table against
// the CLI source at each CLI update (Spec 7.6, CT-07).
var et08Headings = map[string]string{
	"Pending Approval":              "pendingApproval",            // L513
	"Group Size Not Met":            "pendingApproval",            // L523
	"Awaiting Schedule":             "awaitingSchedule",           // L530
	"Rate-Limited":                  "rateLimited",                // L544
	"Errored":                       "errored",                    // L554
	"PR Creation Approval Required": "prCreationApprovalRequired", // L561
	"PR Edited (Blocked)":           "editedOrBlocked",            // L567
	"Pending Status Checks":         "pendingStatusChecks",        // L574
	"Pending Branch Automerge":      "pendingBranchAutomerge",     // L581
	"Other Branches":                "otherBranches",              // L614
	"Open":                          "open",                       // L621
	"PR Closed (Blocked)":           "ignoredOrBlocked",           // L631
}

// et08OtherHeadings are the "## " sections of the issue that hold no branch
// list (dependency-dashboard.ts:L345, L474-L478, L484, L745, L801;
// package-files.ts "Detected Dependencies"). An issue section with a heading
// in neither table that has branch items fails the test: a CLI update added
// a list that the table does not know.
var et08OtherHeadings = map[string]bool{
	"Repository Problems":               true,
	"Config Migration Needed":           true,
	"Config Migration Needed (Blocked)": true,
	"Deprecations / Replacements":       true,
	"Abandoned Dependencies":            true,
	"Vulnerabilities":                   true,
	"Detected Dependencies":             true,
}

// et08Item is one branch of a list: the branch name and the text of the CLI
// list item after its checkbox (title, pull request link, packages).
type et08Item struct {
	Branch string
	Text   string
}

// et08Board maps each list of et08Lists to its items.
type et08Board map[string][]et08Item

// et08ItemLine is a list item of the CLI (getListItem, L239-L258): the
// checkbox " - [ ] " or " - [x] " (getCheckbox, L78-L80), the comment
// "<!-- <type>-branch=<branchName> -->" (getMarkdownComment, L66-L68), then
// the text. A Git branch name has no space.
var et08ItemLine = regexp.MustCompile(`^ - \[[ x]\] <!-- [A-Za-z]+-branch=(\S+) -->(.*)$`)

// parseDashboardIssue reads the lists of a Dependency Dashboard issue body.
// Subsections "### <category>", "### Others" and "### All" belong to the list
// of their "## " heading: ET-08 flattens the categories (Spec 7.6: the report
// has no dependencyDashboardCategory). Checkboxes without "-branch=" (the
// bulk boxes, L349-L336) are not items. It returns an error for a section
// with branch items whose heading is in no table.
func parseDashboardIssue(body string) (et08Board, error) {
	board := et08Board{}
	var list, heading string
	var errs []string
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if h, ok := strings.CutPrefix(line, "## "); ok {
			heading = strings.TrimSpace(h)
			list = et08Headings[heading]
			continue
		}
		m := et08ItemLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		switch {
		case list != "":
			board[list] = append(board[list], et08Item{Branch: m[1], Text: m[2]})
		case et08OtherHeadings[heading]:
		default:
			errs = append(errs, fmt.Sprintf("section %q has the branch item %s and is not in the ET-08 heading table: check the table against the CLI source (Spec 7.6)", heading, m[1]))
		}
	}
	if len(errs) > 0 {
		return board, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return board, nil
}

// et08Update is the part of DashboardUpdate (OA, Spec 7.6) that ET-08 reads.
type et08Update struct {
	BranchName string `json:"branchName"`
	PrTitle    string `json:"prTitle"`
	PrNo       *int64 `json:"prNo"`
	Upgrades   []struct {
		DepName *string `json:"depName"`
	} `json:"upgrades"`
}

// modelBoard reads the lists of the API answer RenovateDashboard. An answer
// without updates (a repository without a report gives {}, Spec 7.3.5) has
// empty lists.
func modelBoard(body []byte) (et08Board, error) {
	var res struct {
		Updates map[string][]et08Update `json:"updates"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("RenovateDashboard: %w", err)
	}
	board := et08Board{}
	for name, ups := range res.Updates {
		for _, u := range ups {
			board[name] = append(board[name], et08Item{Branch: u.BranchName, Text: cliItemText(u)})
		}
	}
	return board, nil
}

// cliItemText renders a DashboardUpdate as the CLI renders the text of its
// list item (getListItem, L239-L258): "[<prTitle>](../pull/<prNo>)" with a
// pull request, else the title; then " (`a`, `b`)" when the upgrades have
// two or more distinct depName values, in their order. A missing depName is
// "undefined", as the template string of the CLI writes it.
func cliItemText(u et08Update) string {
	text := u.PrTitle
	if u.PrNo != nil && *u.PrNo != 0 {
		text = "[" + u.PrTitle + "](../pull/" + strconv.FormatInt(*u.PrNo, 10) + ")"
	}
	seen := map[string]bool{}
	var pkgs []string
	for _, up := range u.Upgrades {
		name := "undefined"
		if up.DepName != nil {
			name = *up.DepName
		}
		if p := "`" + name + "`"; !seen[p] {
			seen[p] = true
			pkgs = append(pkgs, p)
		}
	}
	if len(pkgs) < 2 {
		return text
	}
	return text + " (" + strings.Join(pkgs, ", ") + ")"
}

// compareBoards returns each difference of the 11 lists (ET-08: "The 11
// lists must be equal"): a branch in one list only, and a branch whose item
// text differs. Design choice: the order inside a list is not compared,
// because the 7.6 table gives only the membership of each list.
func compareBoards(issue, model et08Board) []string {
	var diffs []string
	for _, name := range et08Lists {
		got, want := byBranch(model[name]), byBranch(issue[name])
		for _, b := range sortedKeys(want) {
			m, ok := got[b]
			switch {
			case !ok:
				diffs = append(diffs, fmt.Sprintf("%s: branch %s is in the issue and not in the model", name, b))
			case m != want[b]:
				diffs = append(diffs, fmt.Sprintf("%s: branch %s: model item %q, issue item %q", name, b, m, want[b]))
			}
		}
		for _, b := range sortedKeys(got) {
			if _, ok := want[b]; !ok {
				diffs = append(diffs, fmt.Sprintf("%s: branch %s is in the model and not in the issue", name, b))
			}
		}
	}
	for name := range model {
		if !contains(et08Lists, name) {
			diffs = append(diffs, fmt.Sprintf("the model has the list %q, which is not one of the 11 lists", name))
		}
	}
	sort.Strings(diffs)
	return diffs
}

func byBranch(items []et08Item) map[string]string {
	out := map[string]string{}
	for _, it := range items {
		out[it.Branch] = it.Text
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// TestET08DashboardModel compares the dashboard model of each sandbox
// repository with its Dependency Dashboard issue (ET-08, FR-RPT-007, Spec
// 7.6 "Dashboard model"). For each repository of H3X_ET08_REPOS it runs one
// job (POST /system/v1/jobs/add), so the report and the issue come from the
// same run, and waits for the outcome success. Then it reads GET
// /api/v1/repos/{orgRepo}/-/dashboard and the open issue with the dashboard
// title, and the 11 lists must be equal: the same branches in each list and
// the same item text. The sandbox repositories have no branch whose
// remediation is not possible (Spec 7.6, ADR-037 limit). The tokens are never
// logged.
func TestET08DashboardModel(t *testing.T) {
	a := newAPI(t)
	v := need(t, envET08Repos, envGitHubToken)
	token := v[envGitHubToken]
	title := getenvDefault(envET08Title, "Dependency Dashboard")
	bot := getenvDefault(envBotLogin, "")
	for _, repo := range list(v[envET08Repos]) {
		t.Run(repo, func(t *testing.T) {
			end := a.runJob(t, repo, 60*time.Minute)
			if end.outcome() != "success" {
				t.Fatalf("job %s: outcome %q (flags %v), want success", end.JobID, end.outcome(), end.Flags)
			}
			status, body := a.call(t, http.MethodGet, "/api/v1/repos/"+repo+"/-/dashboard", nil)
			if status != http.StatusOK {
				t.Fatalf("dashboard of %s: %d %.300s", repo, status, body)
			}
			model, err := modelBoard(body)
			if err != nil {
				t.Fatal(err)
			}
			issue, err := parseDashboardIssue(dashboardIssueBody(t, token, repo, title, bot))
			if err != nil {
				t.Error(err)
			}
			for _, name := range et08Lists {
				t.Logf("%-28s issue %2d model %2d", name, len(issue[name]), len(model[name]))
			}
			for _, d := range compareBoards(issue, model) {
				t.Error(d)
			}
		})
	}
}

// dashboardIssueBody returns the body of the one open issue of repo with the
// dashboard title (and, with H3X_BOT_LOGIN, of the bot). The CLI finds its
// issue by the title (getDashboardTitle, L231-L233; default "Dependency Dashboard").
func dashboardIssueBody(t *testing.T, token, repo, title, bot string) string {
	t.Helper()
	status, body := githubAPI(t, token, http.MethodGet, "/repos/"+repo+"/issues?state=open&per_page=100", nil)
	if status != http.StatusOK {
		t.Fatalf("issues of %s: %d", repo, status)
	}
	var issues []struct {
		Number      int64           `json:"number"`
		Title       string          `json:"title"`
		Body        string          `json:"body"`
		PullRequest json.RawMessage `json:"pull_request"`
		User        struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	if err := json.Unmarshal(body, &issues); err != nil {
		t.Fatalf("issues of %s: %v", repo, err)
	}
	var found []int
	for i, is := range issues {
		if is.PullRequest == nil && is.Title == title && (bot == "" || is.User.Login == bot) {
			found = append(found, i)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s has %d open issues with the title %q, want 1: turn on the Dependency Dashboard and use a pool without dryRun (test/cluster/README.md)", repo, len(found), title)
	}
	is := issues[found[0]]
	t.Logf("%s: issue #%d", repo, is.Number)
	return is.Body
}

// et08TitleArg finds the title argument of each getBranchesListMd call: the
// string literal before the description, which starts with "The following"
// in each call (L509-L637). It reads the TypeScript source and the built
// JavaScript of the CLI image (dist/workers/repository/dependency-dashboard.js).
var et08TitleArg = regexp.MustCompile(`["']([^"'\n]+)["']\s*,\s*["']The following`)

// et08HeadingLiteral finds the fixed "## " headings of the source; the
// template "## ${title}" of getBranchesListMd has no literal title.
var et08HeadingLiteral = regexp.MustCompile("[\"'`]## ([^\"'`$\\\\\\n]+)")

// headingTableProblems checks the ET-08 heading tables against the source of
// dependency-dashboard of a CLI release: the list titles must be equal to
// the keys of et08Headings, and each other fixed heading must be in
// et08OtherHeadings.
func headingTableProblems(src string) []string {
	var problems []string
	titles := map[string]bool{}
	for _, m := range et08TitleArg.FindAllStringSubmatch(src, -1) {
		titles[m[1]] = true
	}
	for h := range titles {
		if _, ok := et08Headings[h]; !ok {
			problems = append(problems, fmt.Sprintf("the CLI has the list %q, which is not in the ET-08 heading table", h))
		}
	}
	for h := range et08Headings {
		if !titles[h] {
			problems = append(problems, fmt.Sprintf("the ET-08 heading table has %q, which the CLI does not write", h))
		}
	}
	for _, m := range et08HeadingLiteral.FindAllStringSubmatch(src, -1) {
		if h := strings.TrimSpace(m[1]); !et08OtherHeadings[h] && et08Headings[h] == "" {
			problems = append(problems, fmt.Sprintf("the CLI has the section %q, which no ET-08 table names", h))
		}
	}
	sort.Strings(problems)
	return problems
}

// TestET08HeadingTable checks the heading table of ET-08 against the
// dashboard source of the pinned CLI (Spec 7.6: "Each CLI update checks the
// table again"). H3X_ET08_CLI_DASHBOARD is the path of
// /usr/local/renovate/dist/workers/repository/dependency-dashboard.js of the
// job image (README.md), or of the TypeScript source. It needs no cluster.
func TestET08HeadingTable(t *testing.T) {
	path := need(t, envET08CLISource)[envET08CLISource]
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "getBranchesListMd") {
		t.Fatalf("%s has no getBranchesListMd: not the dashboard source of the CLI", path)
	}
	for _, p := range headingTableProblems(string(src)) {
		t.Error(p)
	}
}

// TestET08Rules checks the parse, render and compare rules of ET-08 on fixed
// data (Spec 7.6). It needs no cluster.
func TestET08Rules(t *testing.T) {
	issue := strings.Join([]string{
		"This issue lists Renovate updates and detected dependencies.",
		"",
		"## Repository Problems",
		"",
		" - WARN: Package lookup failures",
		"",
		"## Pending Approval",
		"",
		"The following branches are pending approval. To create them, click on a checkbox below.",
		"",
		" - [ ] <!-- approve-branch=renovate/a -->Update dependency a to v2",
		" - [ ] <!-- approve-branch=renovate/b -->Update b (`b1`, `b2`)",
		" - [ ] <!-- approve-all-pending-prs -->🔐 **Create all pending approval PRs at once** 🔐",
		"",
		"## Group Size Not Met",
		"",
		" - [ ] <!-- approveGroup-branch=renovate/g -->Update group g",
		"",
		"## Open",
		"",
		"The following updates have all been created.",
		"",
		"### Security",
		"",
		" - [x] <!-- rebase-branch=renovate/c -->[Update c [SECURITY]](../pull/12)",
		"",
		"### Others",
		"",
		" - [ ] <!-- rebase-branch=renovate/d -->[Update d](../pull/13)",
		"",
		"## Detected Dependencies",
		"",
		"<details><summary>npm</summary></details>",
	}, "\n")
	board, err := parseDashboardIssue(issue)
	if err != nil {
		t.Fatal(err)
	}
	want := et08Board{
		"pendingApproval": {
			{"renovate/a", "Update dependency a to v2"},
			{"renovate/b", "Update b (`b1`, `b2`)"},
			{"renovate/g", "Update group g"},
		},
		"open": {{"renovate/c", "[Update c [SECURITY]](../pull/12)"}, {"renovate/d", "[Update d](../pull/13)"}},
	}
	if d := compareBoards(board, want); len(d) > 0 {
		t.Errorf("parse: %v", d)
	}

	model := []byte(`{"updates": {
		"pendingApproval": [
			{"branchName": "renovate/a", "prTitle": "Update dependency a to v2", "prNo": null, "upgrades": [{"depName": "a"}]},
			{"branchName": "renovate/b", "prTitle": "Update b", "prNo": null, "upgrades": [{"depName": "b1"}, {"depName": "b2"}, {"depName": "b1"}]},
			{"branchName": "renovate/g", "prTitle": "Update group g", "prNo": null, "upgrades": []}],
		"open": [
			{"branchName": "renovate/c", "prTitle": "Update c [SECURITY]", "prNo": 12, "upgrades": [{"depName": "c"}]},
			{"branchName": "renovate/d", "prTitle": "Update d", "prNo": 13, "upgrades": [{"depName": "d"}]}],
		"errored": []}}`)
	mb, err := modelBoard(model)
	if err != nil {
		t.Fatal(err)
	}
	if d := compareBoards(board, mb); len(d) > 0 {
		t.Errorf("equal lists give differences: %v", d)
	}

	empty, err := modelBoard([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if d := compareBoards(board, empty); len(d) != 5 {
		t.Errorf("model {}: %d differences, want 5 (one for each issue branch): %v", len(d), d)
	}

	moved := et08Board{"pendingApproval": board["pendingApproval"], "otherBranches": board["open"]}
	d := compareBoards(board, moved)
	if len(d) != 4 || !strings.Contains(strings.Join(d, "\n"), "open: branch renovate/c is in the issue and not in the model") {
		t.Errorf("a branch in another list: %v, want 4 differences", d)
	}

	retitled := et08Board{"pendingApproval": board["pendingApproval"], "open": {{"renovate/c", "[Update c](../pull/12)"}, board["open"][1]}}
	if d := compareBoards(board, retitled); len(d) != 1 {
		t.Errorf("another item text: %v, want 1 difference", d)
	}

	if _, err := parseDashboardIssue("## Newly Added List\n\n - [ ] <!-- new-branch=renovate/x -->x\n"); err == nil {
		t.Error("a section with branch items and an unknown heading must fail")
	}
	if _, err := parseDashboardIssue("## Some Header Text\n\nfree text\n"); err != nil {
		t.Errorf("a section without branch items: %v", err)
	}

	src := strings.Join([]string{
		`issueBody += getBranchesListMd(branches, (branch) => branch.result === "needs-approval", "Pending Approval", "The following branches are pending approval.", "approve");`,
		`newIssueBody += '## Repository Problems\n\n';`,
		`let result = ` + "`## ${title}\\n\\n${description}\\n\\n`" + `;`,
	}, "\n")
	p := headingTableProblems(src)
	if len(p) != len(et08Headings)-1 {
		t.Errorf("source with one list: %d problems, want %d (each other heading of the table): %v", len(p), len(et08Headings)-1, p)
	}
	if p := headingTableProblems(src + "\n'New List',\n    'The following updates are new.'\n'## Brand New Section'"); !strings.Contains(strings.Join(p, "\n"), `"New List"`) || !strings.Contains(strings.Join(p, "\n"), `"Brand New Section"`) {
		t.Errorf("a new list and a new section must be problems: %v", p)
	}
}
