// Package dashboard builds the EE model RenovateDashboard (OA:L3523-L3531)
// from the checked data of one report (Spec 7.6 "Dashboard model",
// EE-154). It is pure: the ingest converts the decoded report into Input,
// and Build maps it with the tests of the CLI dashboard
// (renovate/lib/workers/repository/dependency-dashboard.ts:L509-L637).
package dashboard

import (
	"encoding/json"
	"strings"
)

// Str is an optional JSON string that can also be null: the zero value is
// absent (omitzero), Null is a JSON null.
type Str struct {
	Set  bool
	Null bool
	V    string
}

// S returns a present string.
func S(v string) Str { return Str{Set: true, V: v} }

// Null returns a present null.
func Null() Str { return Str{Set: true, Null: true} }

// IsZero reports an absent value (encoding/json omitzero).
func (s Str) IsZero() bool { return !s.Set }

// MarshalJSON implements json.Marshaler.
func (s Str) MarshalJSON() ([]byte, error) {
	if s.Null || !s.Set {
		return []byte("null"), nil
	}
	return json.Marshal(s.V)
}

// Input is the checked data of the report entry of the job repository.
type Input struct {
	Problems []Problem
	Branches []Branch
	// PackageFiles are the report packageFiles: one entry for each manager,
	// in document order.
	PackageFiles []ManagerFiles
	// BaseBranch is the base branch of the report (Spec 7.6 "Repository
	// report"); "" gives an empty deps map.
	BaseBranch string
	// Limit is the limit of the JSON text of the dashboard (MarshalLimit);
	// 0 is no limit. Build stops the texts of notes.repoProblems when their
	// bytes pass it: the JSON text is then above the limit too, and
	// MarshalLimit gives ok false.
	//
	// Design decision, ADR-037: each text copies the msg, depName and
	// packageFile of its problem, so without the stop the texts of a
	// hostile report take about as much memory as its problems.
	Limit int
}

// Problem is one report problem (a record of the CLI problem stream,
// renovate/lib/logger/bunyan.ts:L37-L42).
type Problem struct {
	Level          int64
	Msg            string
	DepName        string // "" if absent
	PackageFile    string // "" if absent
	Warnings       []string
	Files          []string
	ArtifactErrors bool // the record has a truthy artifactErrors
}

// Branch is one report branch (renovate/lib/workers/repository/finalize/repository-statistics.ts:L87-L150).
type Branch struct {
	BranchName  Str
	PrTitle     Str
	PrNo        int64 // 0 if absent, null or not a valid number
	Result      string
	PrBlockedBy string
	Upgrades    []Upgrade
}

// Upgrade is one upgrade of a report branch.
type Upgrade struct {
	DepName, PackageName, CurrentValue, CurrentDigest Str
	Update                                            Update
}

// Update is DashboardUpgradeUpdate before the updateType check.
type Update struct {
	NewValue, NewVersion, UpdateType Str
}

// ManagerFiles is the list of package files of one manager.
type ManagerFiles struct {
	Manager string
	Files   []PackageFile
}

// PackageFile is DashboardPackageFile.
type PackageFile struct {
	PackageFile string       `json:"packageFile"`
	Deps        []Dependency `json:"deps"`
}

// Dependency is DashboardDependency (OA:L3446-L3478). An absent field of
// the report is absent.
type Dependency struct {
	Datasource          Str           `json:"datasource,omitzero"`
	SourceURL           Str           `json:"sourceUrl,omitzero"`
	DepName             Str           `json:"depName,omitzero"`
	PackageName         Str           `json:"packageName,omitzero"`
	CurrentValue        Str           `json:"currentValue,omitzero"`
	CurrentDigest       Str           `json:"currentDigest,omitzero"`
	LockedVersion       Str           `json:"lockedVersion,omitzero"`
	SkipReason          Str           `json:"skipReason,omitzero"`
	DeprecationMessage  Str           `json:"deprecationMessage,omitzero"`
	IsAbandoned         *bool         `json:"isAbandoned,omitempty"`
	MostRecentTimestamp Str           `json:"mostRecentTimestamp,omitzero"`
	Updates             []UpgradeJSON `json:"updates,omitempty"`
}

// UpgradeJSON is DashboardUpgradeUpdate.
type UpgradeJSON struct {
	NewValue   Str `json:"newValue,omitzero"`
	NewVersion Str `json:"newVersion,omitzero"`
	UpdateType Str `json:"updateType,omitzero"`
}

// Dashboard is RenovateDashboard.
type Dashboard struct {
	Notes   Notes                               `json:"notes"`
	Deps    map[string]map[string][]PackageFile `json:"deps"`
	Updates Updates                             `json:"updates"`
	// over is true when Build stopped the notes at Input.Limit.
	over bool
}

// Notes is the EE Notes object.
type Notes struct {
	RepoProblems         []string `json:"repoProblems"`
	WarningMessages      []string `json:"warningMessages"`
	WarningAffectedFiles []string `json:"warningAffectedFiles"`
}

// Updates is BranchUpdates (OA:L3359-L3405): the 11 lists.
type Updates struct {
	PendingApproval            []DashboardUpdate `json:"pendingApproval"`
	AwaitingSchedule           []DashboardUpdate `json:"awaitingSchedule"`
	Errored                    []DashboardUpdate `json:"errored"`
	PrCreationApprovalRequired []DashboardUpdate `json:"prCreationApprovalRequired"`
	EditedOrBlocked            []DashboardUpdate `json:"editedOrBlocked"`
	PendingStatusChecks        []DashboardUpdate `json:"pendingStatusChecks"`
	IgnoredOrBlocked           []DashboardUpdate `json:"ignoredOrBlocked"`
	RateLimited                []DashboardUpdate `json:"rateLimited"`
	PendingBranchAutomerge     []DashboardUpdate `json:"pendingBranchAutomerge"`
	OtherBranches              []DashboardUpdate `json:"otherBranches"`
	Open                       []DashboardUpdate `json:"open"`
}

// DashboardUpdate is the EE DashboardUpdate with the extension field
// plumblineResult (Spec 7.2 "Extension fields"). The report branches have
// no dependencyDashboardCategory, so the field is absent (Spec 7.6).
type DashboardUpdate struct {
	BranchName      Str             `json:"branchName,omitzero"`
	PrTitle         Str             `json:"prTitle,omitzero"`
	PrNo            *int64          `json:"prNo"`
	PlumblineResult Str             `json:"plumblineResult,omitzero"`
	Upgrades        []BranchUpgrade `json:"upgrades"`
}

// BranchUpgrade is DashboardBranchUpgrade. lockedVersion and skipReason are
// never in the report, so they are always absent (Spec 7.6).
type BranchUpgrade struct {
	DepName       Str           `json:"depName,omitzero"`
	PackageName   Str           `json:"packageName,omitzero"`
	CurrentValue  Str           `json:"currentValue,omitzero"`
	CurrentDigest Str           `json:"currentDigest,omitzero"`
	Updates       []UpgradeJSON `json:"updates"`
}

// UpdateTypes are the values of the OA enum RenovateUpdateType. CT-07 lists
// them at each CLI pin (Spec 7.6).
var UpdateTypes = map[string]bool{
	"major": true, "minor": true, "patch": true, "pin": true, "digest": true, "pinDigest": true,
	"lockFileMaintenance": true, "lockfileUpdate": true, "rollback": true, "bump": true, "replacement": true,
}

// OtherResults is the CLI list of other results of the pinned CLI 45.3.2
// (dependency-dashboard.ts:L591-L605): a branch with one of these results
// goes into neither otherBranches nor open.
//
// Design choice: a pinned constant of the CLI pin; CT-07 and ET-08 check it
// at each CLI update (Spec 7.6, M3 plan RPT-04).
var OtherResults = map[string]bool{
	"pending": true, "needs-approval": true, "needs-pr-approval": true, "not-scheduled": true,
	"pr-limit-reached": true, "commit-per-run-limit-reached": true, "commit-hourly-limit-reached": true,
	"branch-limit-reached": true, "already-existed": true, "error": true, "automerged": true,
	"pr-edited": true, "minimum-group-size-not-met": true,
}

// Bunyan levels of the CLI log (renovate/lib/logger/bunyan.ts:L37-L42).
const (
	LevelWarn  = 40
	LevelError = 50
	LevelFatal = 60
)

// levelNames and levelEmoji give the CLI text of a repository problem
// (renovate/lib/workers/repository/common.ts:L25-L70).
//
// Design choice: the emoji of a level of error and above is the CLI
// :x: (U+274C); the warn emoji is the :warning: of the OA example
// (OA:L3290-L3303). ET-08 compares the texts with a dashboard issue of the
// pinned CLI.
var (
	levelNames = map[int64]string{LevelWarn: "WARN", LevelError: "ERROR", LevelFatal: "FATAL"}
	levelEmoji = map[int64]string{LevelWarn: "⚠️", LevelError: "❌", LevelFatal: "❌"}
)

// RepoProblem is the CLI text of one repository problem:
// "<emoji> <LEVEL>: <msg>" and, in brackets, depName, packageFile or both
// as the problem gives them ("(<depName> in <packageFile>)"). ok is false
// for a level below warn (the CLI problem stream keeps warn and higher).
func RepoProblem(p Problem) (string, bool) {
	name, ok := levelNames[p.Level]
	if !ok {
		return "", false
	}
	var b strings.Builder
	b.WriteString(levelEmoji[p.Level] + " " + name + ": " + p.Msg)
	switch {
	case p.DepName != "" && p.PackageFile != "":
		b.WriteString(" (" + p.DepName + " in " + p.PackageFile + ")")
	case p.DepName != "":
		b.WriteString(" (" + p.DepName + ")")
	case p.PackageFile != "":
		b.WriteString(" (" + p.PackageFile + ")")
	}
	return b.String(), true
}

// Build maps the report data into RenovateDashboard (Spec 7.6 "Dashboard
// model"). warnings are the texts for the log of the ingest (an updateType
// outside the OA enum).
func Build(in Input) (d Dashboard, warnings []string) {
	d.Notes, d.over = notes(in.Problems, in.Limit)
	d.Deps = map[string]map[string][]PackageFile{}
	if in.BaseBranch != "" && len(in.PackageFiles) > 0 {
		m := map[string][]PackageFile{}
		for _, mf := range in.PackageFiles {
			files := append([]PackageFile{}, mf.Files...)
			for i := range files {
				for j := range files[i].Deps {
					files[i].Deps[j].Updates = checkUpdates(files[i].Deps[j].Updates, &warnings)
				}
				if files[i].Deps == nil {
					files[i].Deps = []Dependency{}
				}
			}
			// A manager without a valid package file maps to an empty list,
			// never to null (OA PackageFileArray is an array).
			if m[mf.Manager] == nil {
				m[mf.Manager] = []PackageFile{}
			}
			m[mf.Manager] = append(m[mf.Manager], files...)
		}
		d.Deps[in.BaseBranch] = m
	}

	// Each list gets its final capacity at once: a first pass counts the
	// branches of each list (append of a large slice grows it by a
	// quarter, which allocates about 5 times the list).
	var counts [numLists]int
	var buf [4]int
	for _, br := range in.Branches {
		for _, i := range listsOf(br, buf[:0]) {
			counts[i]++
		}
	}
	u := &d.Updates
	ls := u.lists()
	for i, l := range ls {
		*l = make([]DashboardUpdate, 0, counts[i])
	}
	for _, br := range in.Branches {
		du := update(br, &warnings)
		for _, i := range listsOf(br, buf[:0]) {
			*ls[i] = append(*ls[i], du)
		}
	}
	return d, warnings
}

// The indices of the 11 lists of Updates (Updates.lists).
const (
	listPendingApproval = iota
	listAwaitingSchedule
	listErrored
	listPrCreationApprovalRequired
	listEditedOrBlocked
	listPendingStatusChecks
	listIgnoredOrBlocked
	listRateLimited
	listPendingBranchAutomerge
	listOtherBranches
	listOpen
	numLists
)

// lists returns the 11 lists of u in the order of the list indices.
func (u *Updates) lists() [numLists]*[]DashboardUpdate {
	return [numLists]*[]DashboardUpdate{&u.PendingApproval, &u.AwaitingSchedule, &u.Errored,
		&u.PrCreationApprovalRequired, &u.EditedOrBlocked, &u.PendingStatusChecks, &u.IgnoredOrBlocked,
		&u.RateLimited, &u.PendingBranchAutomerge, &u.OtherBranches, &u.Open}
}

// listsOf appends the indices of the lists of a branch to out: the tests
// of the table of Spec 7.6; each list tests on its own, as the CLI does.
func listsOf(br Branch, out []int) []int {
	res, blocked := br.Result, br.PrBlockedBy
	if res == "needs-approval" || res == "minimum-group-size-not-met" {
		out = append(out, listPendingApproval)
	}
	if res == "not-scheduled" {
		out = append(out, listAwaitingSchedule)
	}
	switch res {
	case "branch-limit-reached", "pr-limit-reached", "commit-per-run-limit-reached", "commit-hourly-limit-reached":
		out = append(out, listRateLimited)
	case "error":
		out = append(out, listErrored)
	case "needs-pr-approval":
		out = append(out, listPrCreationApprovalRequired)
	case "pr-edited":
		out = append(out, listEditedOrBlocked)
	case "pending":
		out = append(out, listPendingStatusChecks)
	case "already-existed":
		out = append(out, listIgnoredOrBlocked)
	}
	if blocked == "BranchAutomerge" {
		out = append(out, listPendingBranchAutomerge)
	}
	if !OtherResults[res] && blocked != "BranchAutomerge" {
		switch {
		case blocked != "" || br.PrNo == 0:
			out = append(out, listOtherBranches)
		default:
			out = append(out, listOpen)
		}
	}
	return out
}

// notes builds the EE Notes of the report problems (Spec 7.6). With a
// limit above 0, it stops when the texts of the repository problems have
// more than limit bytes (over).
func notes(problems []Problem, limit int) (n Notes, over bool) {
	n = Notes{RepoProblems: []string{}, WarningMessages: []string{}, WarningAffectedFiles: []string{}}
	seen := map[string]bool{}
	seenMsg := map[string]bool{}
	seenFile := map[string]bool{}
	size := 0
	for _, p := range problems {
		if !p.ArtifactErrors {
			// The CLI removes duplicate texts as a set.
			if text, ok := RepoProblem(p); ok && !seen[text] {
				// Each kept text takes at least its bytes in the JSON text.
				if size += len(text); limit > 0 && size > limit {
					return Notes{}, true
				}
				seen[text] = true
				n.RepoProblems = append(n.RepoProblems, text)
			}
		}
		if p.Level != LevelWarn {
			continue
		}
		for _, w := range p.Warnings {
			if !seenMsg[w] {
				seenMsg[w] = true
				n.WarningMessages = append(n.WarningMessages, w)
			}
		}
		for _, f := range p.Files {
			if !seenFile[f] {
				seenFile[f] = true
				n.WarningAffectedFiles = append(n.WarningAffectedFiles, f)
			}
		}
	}
	return n, false
}

// update maps a report branch into DashboardUpdate (Spec 7.6).
func update(br Branch, warnings *[]string) DashboardUpdate {
	du := DashboardUpdate{BranchName: br.BranchName, PrTitle: br.PrTitle, Upgrades: make([]BranchUpgrade, 0, len(br.Upgrades))}
	if br.PrNo != 0 {
		n := br.PrNo
		du.PrNo = &n
	}
	if br.Result != "" {
		du.PlumblineResult = S(br.Result)
	}
	for _, up := range br.Upgrades {
		du.Upgrades = append(du.Upgrades, BranchUpgrade{
			DepName: up.DepName, PackageName: up.PackageName, CurrentValue: up.CurrentValue,
			CurrentDigest: up.CurrentDigest,
			Updates: checkUpdates([]UpgradeJSON{{NewValue: up.Update.NewValue, NewVersion: up.Update.NewVersion,
				UpdateType: up.Update.UpdateType}}, warnings),
		})
	}
	return du
}

// checkUpdates removes an updateType that is not a value of the OA enum
// RenovateUpdateType, with a warning (Spec 7.6).
func checkUpdates(list []UpgradeJSON, warnings *[]string) []UpgradeJSON {
	for i := range list {
		t := list[i].UpdateType
		if t.Set && (t.Null || !UpdateTypes[t.V]) {
			*warnings = append(*warnings, "an updateType is not a value of RenovateUpdateType; left out")
			list[i].UpdateType = Str{}
		}
	}
	return list
}
