package dashboard

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func names(list []DashboardUpdate) []string {
	out := []string{}
	for _, u := range list {
		out = append(out, u.BranchName.V)
	}
	return out
}

// TestBuildLists is UT-13 (the dashboard map of the 11 lists, Spec 7.6
// "Dashboard model"): each test of the table of Spec 7.6 on its own, as in
// the CLI; automerged goes into no list; minimum-group-size-not-met goes into
// pendingApproval; a branch with prBlockedBy BranchAutomerge goes into
// pendingBranchAutomerge and also into the list of its result.
func TestBuildLists(t *testing.T) {
	br := func(name, result, blocked string, pr int64) Branch {
		return Branch{BranchName: S(name), PrTitle: S("t " + name), Result: result, PrBlockedBy: blocked, PrNo: pr}
	}
	in := Input{Branches: []Branch{
		br("approval", "needs-approval", "", 0),
		br("group", "minimum-group-size-not-met", "", 0),
		br("schedule", "not-scheduled", "", 0),
		br("branch-limit", "branch-limit-reached", "", 0),
		br("pr-limit", "pr-limit-reached", "", 0),
		br("run-limit", "commit-per-run-limit-reached", "", 0),
		br("hourly-limit", "commit-hourly-limit-reached", "", 0),
		br("error", "error", "", 0),
		br("pr-approval", "needs-pr-approval", "", 0),
		br("edited", "pr-edited", "", 7),
		br("pending", "pending", "", 8),
		br("pending-automerge", "pending", "BranchAutomerge", 0),
		br("automerge", "done", "BranchAutomerge", 0),
		br("other-no-pr", "done", "", 0),
		br("other-blocked", "done", "AwaitingTests", 9),
		br("open", "done", "", 10),
		br("existed", "already-existed", "", 11),
		br("automerged", "automerged", "", 12),
	}}
	d, warnings := Build(in)
	if len(warnings) != 0 {
		t.Errorf("warnings %v", warnings)
	}
	u := d.Updates
	for _, c := range []struct {
		list []DashboardUpdate
		want []string
	}{
		{u.PendingApproval, []string{"approval", "group"}},
		{u.AwaitingSchedule, []string{"schedule"}},
		{u.RateLimited, []string{"branch-limit", "pr-limit", "run-limit", "hourly-limit"}},
		{u.Errored, []string{"error"}},
		{u.PrCreationApprovalRequired, []string{"pr-approval"}},
		{u.EditedOrBlocked, []string{"edited"}},
		{u.PendingStatusChecks, []string{"pending", "pending-automerge"}},
		{u.PendingBranchAutomerge, []string{"pending-automerge", "automerge"}},
		{u.OtherBranches, []string{"other-no-pr", "other-blocked"}},
		{u.Open, []string{"open"}},
		{u.IgnoredOrBlocked, []string{"existed"}},
	} {
		if got := names(c.list); !reflect.DeepEqual(got, c.want) {
			t.Errorf("list %v, want %v", got, c.want)
		}
	}
	// The JSON has the 11 lists, prNo null without a pull request, the
	// extension field plumblineResult and no dependencyDashboardCategory.
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Updates map[string][]map[string]any `json:"updates"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw.Updates) != 11 {
		t.Errorf("%d lists", len(raw.Updates))
	}
	first := raw.Updates["pendingApproval"][0]
	if v, ok := first["prNo"]; !ok || v != nil || first["plumblineResult"] != "needs-approval" {
		t.Errorf("update %v", first)
	}
	if _, ok := first["dependencyDashboardCategory"]; ok {
		t.Error("dependencyDashboardCategory is present")
	}
	if raw.Updates["open"][0]["prNo"] != float64(10) {
		t.Errorf("open %v", raw.Updates["open"][0])
	}
}

// TestBuildUpgrades: UT-13 (Spec 7.6 "Dashboard model"): each upgrade maps to
// DashboardBranchUpgrade with one entry in updates; a field that the report
// does not have is absent, so lockedVersion and skipReason are absent; an
// updateType outside the OA enum is absent with a warning; currentValue
// null stays null.
func TestBuildUpgrades(t *testing.T) {
	d, warnings := Build(Input{Branches: []Branch{{BranchName: S("b"), Result: "done", PrNo: 1, Upgrades: []Upgrade{
		{DepName: S("a"), PackageName: S("a"), CurrentValue: Null(), CurrentDigest: S("sha256:1"),
			Update: Update{NewValue: S("2"), NewVersion: S("2.0.0"), UpdateType: S("weird")}},
		{DepName: S("c"), Update: Update{UpdateType: S("pinDigest")}},
	}}}})
	if len(warnings) != 1 {
		t.Errorf("warnings %v", warnings)
	}
	b, _ := json.Marshal(d.Updates.Open[0].Upgrades)
	want := `[{"depName":"a","packageName":"a","currentValue":null,"currentDigest":"sha256:1","updates":[{"newValue":"2","newVersion":"2.0.0"}]},` +
		`{"depName":"c","updates":[{"updateType":"pinDigest"}]}]`
	if string(b) != want {
		t.Errorf("upgrades\n got %s\nwant %s", b, want)
	}
}

// TestNotes: UT-13 (Spec 7.6 "Dashboard model" notes): repoProblems in the
// CLI format, without artifactErrors problems and below warn, as a set;
// warningMessages and warningAffectedFiles are the unions of the warn
// problems.
func TestNotes(t *testing.T) {
	d, _ := Build(Input{Problems: []Problem{
		{Level: 40, Msg: "Package lookup failures", Warnings: []string{"w1"}, Files: []string{"package.json"}},
		{Level: 40, Msg: "Package lookup failures", Warnings: []string{"w1", "w2"}, Files: []string{"package.json", "Dockerfile"}},
		{Level: 50, Msg: "Lookup error", DepName: "left-pad", PackageFile: "package.json", Warnings: []string{"not-warn"}},
		{Level: 60, Msg: "Fatal", DepName: "x"},
		{Level: 40, Msg: "File only", PackageFile: "Dockerfile"},
		{Level: 40, Msg: "artifactErrors", ArtifactErrors: true},
		{Level: 30, Msg: "info"},
	}})
	want := Notes{
		RepoProblems: []string{"⚠️ WARN: Package lookup failures", "❌ ERROR: Lookup error (left-pad in package.json)",
			"❌ FATAL: Fatal (x)", "⚠️ WARN: File only (Dockerfile)"},
		WarningMessages:      []string{"w1", "w2"},
		WarningAffectedFiles: []string{"package.json", "Dockerfile"},
	}
	if !reflect.DeepEqual(d.Notes, want) {
		t.Errorf("notes\n got %#v\nwant %#v", d.Notes, want)
	}
	// Empty input: empty arrays, not null.
	e, _ := Build(Input{})
	b, _ := json.Marshal(e)
	if strings.Contains(string(b), "null") {
		t.Errorf("empty dashboard %s", b)
	}
}

// TestDeps: UT-13 (Spec 7.6 "Dashboard model" deps): deps[<base
// branch>][<manager>] lists the package files of the manager with
// DashboardDependency entries; without a base branch, deps is empty.
func TestDeps(t *testing.T) {
	abandoned := true
	in := Input{BaseBranch: "main", PackageFiles: []ManagerFiles{
		{Manager: "npm", Files: []PackageFile{{PackageFile: "package.json", Deps: []Dependency{{DepName: S("lodash"),
			SourceURL: Null(), IsAbandoned: &abandoned, Updates: []UpgradeJSON{{UpdateType: S("nope"), NewValue: S("2")}}}}}}},
		{Manager: "dockerfile", Files: []PackageFile{{PackageFile: "Dockerfile"}}},
	}}
	d, warnings := Build(in)
	if len(warnings) != 1 {
		t.Errorf("warnings %v", warnings)
	}
	b, _ := json.Marshal(d.Deps)
	want := `{"main":{"dockerfile":[{"packageFile":"Dockerfile","deps":[]}],"npm":[{"packageFile":"package.json","deps":[{"sourceUrl":null,"depName":"lodash","isAbandoned":true,"updates":[{"newValue":"2"}]}]}]}}`
	if string(b) != want {
		t.Errorf("deps\n got %s\nwant %s", b, want)
	}
	in.BaseBranch = ""
	if d, _ := Build(in); len(d.Deps) != 0 {
		t.Errorf("deps without a base branch %v", d.Deps)
	}
}

// TestDepsEmptyManager: UT-13 (Spec 7.6 "Dashboard model" deps; OA
// ManagerPackageFiles -> PackageFileArray is an array, never null): a
// manager without a valid package file (an empty list in the report, or
// entries that all fail their check) maps to an empty list.
func TestDepsEmptyManager(t *testing.T) {
	for _, c := range []struct {
		name string
		in   []ManagerFiles
		want string
	}{
		{"empty list", []ManagerFiles{{Manager: "npm"}}, `{"main":{"npm":[]}}`},
		{"empty slice", []ManagerFiles{{Manager: "npm", Files: []PackageFile{}}}, `{"main":{"npm":[]}}`},
		{"empty and filled", []ManagerFiles{{Manager: "npm"}, {Manager: "dockerfile", Files: []PackageFile{{PackageFile: "Dockerfile"}}}},
			`{"main":{"dockerfile":[{"packageFile":"Dockerfile","deps":[]}],"npm":[]}}`},
		{"twice, then filled", []ManagerFiles{{Manager: "npm"}, {Manager: "npm", Files: []PackageFile{{PackageFile: "package.json"}}}},
			`{"main":{"npm":[{"packageFile":"package.json","deps":[]}]}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, _ := Build(Input{BaseBranch: "main", PackageFiles: c.in})
			b, _ := json.Marshal(d.Deps)
			if string(b) != c.want {
				t.Errorf("deps\n got %s\nwant %s", b, c.want)
			}
		})
	}
}
