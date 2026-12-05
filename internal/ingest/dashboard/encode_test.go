package dashboard

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestMarshalLimit checks that MarshalLimit gives the bytes of json.Marshal
// (Spec 7.6 "Dashboard model") and stops at the limit of 4 MiB as JSON:
// a text of limit bytes passes, one byte more fails.
func TestMarshalLimit(t *testing.T) {
	tr := true
	pf := []PackageFile{
		{PackageFile: "package.json", Deps: []Dependency{
			{},
			{DepName: S("a<b>&"), SourceURL: Null(), IsAbandoned: &tr},
			{DepName: S("u"), Updates: []UpgradeJSON{{NewValue: S("2"), UpdateType: S("major")}, {}}},
			{Updates: []UpgradeJSON{{}}},
		}},
		{PackageFile: "b/package.json "},
	}
	built, _ := Build(Input{
		Problems: []Problem{{Level: LevelWarn, Msg: "m <x>", Warnings: []string{"w1", "w2"}, Files: []string{"f"}}},
		Branches: []Branch{
			{BranchName: S("b1"), Result: "needs-approval", PrBlockedBy: "BranchAutomerge",
				Upgrades: []Upgrade{{DepName: S("d"), Update: Update{NewValue: S("1"), UpdateType: S("bad")}}}},
			{BranchName: S("b2"), PrTitle: S("t"), PrNo: 4, Result: "done"},
		},
		PackageFiles: []ManagerFiles{{Manager: "npm", Files: pf}, {Manager: "docker"}, {Manager: "a\"b"}},
		BaseBranch:   "main",
	})
	for name, d := range map[string]Dashboard{
		"built": built,
		"zero":  {},
		"nil lists": {Deps: map[string]map[string][]PackageFile{"x": nil, "y": {"m": nil}},
			Updates: Updates{Open: []DashboardUpdate{{}, {Upgrades: []BranchUpgrade{{}}}}}},
	} {
		want, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		got, ok, err := MarshalLimit(d, len(want))
		if err != nil || !ok || string(got) != string(want) {
			t.Errorf("%s: MarshalLimit = %s, %v, %v; want %s", name, got, ok, err, want)
		}
		if got, ok, err := MarshalLimit(d, len(want)-1); err != nil || ok || got != nil {
			t.Errorf("%s: one byte below the text: %d bytes, %v, %v", name, len(got), ok, err)
		}
	}

	// A dashboard whose escapes make the text six times larger than its
	// strings stops at the limit.
	deps := make([]Dependency, 64)
	for i := range deps {
		deps[i] = Dependency{DepName: S(strings.Repeat("<", 64<<10))}
	}
	big := Dashboard{Deps: map[string]map[string][]PackageFile{"main": {"npm": {{PackageFile: "p", Deps: deps}}}}}
	if b, ok, err := MarshalLimit(big, 4<<20); err != nil || ok || b != nil {
		t.Errorf("a dashboard above 4 MiB: %d bytes, %v, %v", len(b), ok, err)
	}
}

// TestNotesLimit checks the stop of the notes at Input.Limit (Spec 7.6 step
// 2): Build stops the texts of notes.repoProblems when their bytes pass the
// limit, and MarshalLimit then gives ok false. A duplicate text counts once,
// as the CLI keeps it once; without a limit, Build keeps all texts.
func TestNotesLimit(t *testing.T) {
	const limit = 1 << 20
	long := strings.Repeat("m", 64<<10)
	var distinct, same []Problem
	for i := range 32 {
		distinct = append(distinct, Problem{Level: LevelWarn, Msg: long, DepName: strings.Repeat("d", i+1)})
		same = append(same, Problem{Level: LevelWarn, Msg: long, DepName: "d"})
	}
	d, _ := Build(Input{Problems: distinct, Limit: limit})
	if len(d.Notes.RepoProblems) != 0 {
		t.Errorf("%d texts kept above the limit", len(d.Notes.RepoProblems))
	}
	if b, ok, err := MarshalLimit(d, limit); err != nil || ok || b != nil {
		t.Errorf("notes above the limit: %d bytes, %v, %v", len(b), ok, err)
	}
	if d, _ := Build(Input{Problems: distinct}); len(d.Notes.RepoProblems) != len(distinct) {
		t.Errorf("without a limit: %d texts", len(d.Notes.RepoProblems))
	}
	d, _ = Build(Input{Problems: same, Limit: limit})
	if len(d.Notes.RepoProblems) != 1 {
		t.Errorf("duplicate texts: %d texts", len(d.Notes.RepoProblems))
	}
	want, _ := json.Marshal(d)
	if got, ok, err := MarshalLimit(d, limit); err != nil || !ok || string(got) != string(want) {
		t.Errorf("duplicate texts below the limit: %d bytes, %v, %v", len(got), ok, err)
	}
}
