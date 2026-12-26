package github

// The 23 tests of prototype:internal/hook/hook_test.go, ported to the
// Plumbline map (UT-04, Spec 4.5.9 "Tests": port all cases, change the
// expected reasons to the EE reasons). Each test names the change.

import (
	"errors"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

var testBot = platform.Bot{Login: "my-renovate[bot]", UserID: 4242}

// knownView is an enabled repository with a finished job.
func knownView() platform.RepoView {
	return platform.RepoView{Known: true, Enabled: true, Status: string(model.RepoStatusActivated)}
}

func cfgWith(push string) platform.MapConfig {
	return platform.MapConfig{PushTrigger: push, TenantOrgs: []string{"acme"}}
}

var pushConfig = cfgWith(platform.PushTriggerConfig)

// prEvent is a pull request of the bot on a bot branch (a bot pull request,
// Spec 4.5.3), sent by sender.
func prEvent(action, sender string, merged bool) platform.Event {
	state := "open"
	if action == "closed" {
		state = "closed"
	}
	return platform.Event{
		Name: EventPullRequest, Action: action, DeliveryID: "d-1", InstallationID: 101, Account: "acme",
		Sender: platform.Actor{Login: sender},
		Repo:   &platform.RepoRef{PlatformID: 5001, FullName: "acme/app", DefaultBranch: "main"},
		PullRequest: &platform.PullRequestEvent{
			Number: 7, Author: platform.Actor{Login: testBot.Login, ID: testBot.UserID},
			HeadRef: "renovate/lodash-4.x", State: state, Merged: merged,
		},
	}
}

func pushEvent(ref, sender string, files ...string) platform.Event {
	return platform.Event{
		Name: EventPush, InstallationID: 101, Account: "acme", Sender: platform.Actor{Login: sender},
		Repo: &platform.RepoRef{PlatformID: 5001, FullName: "acme/app", DefaultBranch: "main"},
		Push: &platform.PushEvent{Ref: ref, After: "abc", Commits: []platform.Commit{{Modified: files, HasFileLists: true}}},
	}
}

// jobs returns the enqueue actions.
func jobs(acts []platform.Action) []platform.Action {
	var out []platform.Action
	for _, a := range acts {
		if a.Kind == platform.ActionEnqueue {
			out = append(out, a)
		}
	}
	return out
}

func syncs(acts []platform.Action) []platform.Action {
	var out []platform.Action
	for _, a := range acts {
		if a.Kind == platform.ActionSync {
			out = append(out, a)
		}
	}
	return out
}

func mapEvent(e platform.Event, view platform.RepoView, bot platform.Bot, cfg platform.MapConfig) []platform.Action {
	return Mapper{}.Map(e, view, bot, cfg)
}

// Change: reason pr-update (row 32), the key is the platform repository ID.
func TestPullRequestSynchronizeFromHuman(t *testing.T) {
	got := jobs(mapEvent(prEvent("synchronize", "human", false), knownView(), testBot, pushConfig))
	if len(got) != 1 {
		t.Fatalf("got %d jobs", len(got))
	}
	j := got[0]
	if j.RepoID != 5001 || j.Installation != 101 || j.Reason != string(model.ReasonPRUpdate) || j.Rule != RulePRUpdate {
		t.Errorf("unexpected job: %+v", j)
	}
}

// Spec 4.5.6: the bot edits its own pull requests in each run.
func TestBotPullRequestEventsIgnored(t *testing.T) {
	for _, action := range []string{"synchronize", "edited", "reopened"} {
		if got := jobs(mapEvent(prEvent(action, testBot.Login, false), knownView(), testBot, pushConfig)); len(got) != 0 {
			t.Errorf("action %s from bot should be ignored", action)
		}
	}
}

// Spec 4.5.3 term Bot: the user ID matches after an App rename.
func TestBotMatchedByIDAfterRename(t *testing.T) {
	e := prEvent("synchronize", "old-name[bot]", false)
	e.Sender.ID = testBot.UserID
	if got := jobs(mapEvent(e, knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("renamed bot (matching id) should still be ignored")
	}
}

// A different bot is not the bot, and a bot ID 0 never matches a sender
// without an ID.
func TestOtherSendersNotMatched(t *testing.T) {
	other := prEvent("synchronize", "dependabot[bot]", false)
	other.Sender.ID = 49699333
	if got := jobs(mapEvent(other, knownView(), testBot, pushConfig)); len(got) != 1 {
		t.Error("a different bot's events should trigger")
	}
	idLess := prEvent("synchronize", "human", false) // Sender.ID stays 0
	if got := jobs(mapEvent(idLess, knownView(), platform.Bot{Login: "my-renovate[bot]"}, pushConfig)); len(got) != 1 {
		t.Error("unknown bot id (0) must not match id-less senders")
	}
}

// Change: reason automerge (row 25).
func TestBotAutomergeStillTriggers(t *testing.T) {
	got := jobs(mapEvent(prEvent("closed", testBot.Login, true), knownView(), testBot, pushConfig))
	if len(got) != 1 || got[0].Reason != string(model.ReasonAutomerge) {
		t.Errorf("bot merged close should trigger automerge: %+v", got)
	}
}

// Change: labeled is row 33. Only the rebase label gives rebase-request.
func TestIrrelevantPRActionsIgnored(t *testing.T) {
	e := prEvent("labeled", "human", false)
	e.PullRequest.Label = "dependencies"
	if got := jobs(mapEvent(e, knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("labeled with another label should be ignored")
	}
	e.PullRequest.Label = "rebase"
	if got := jobs(mapEvent(e, knownView(), testBot, pushConfig)); len(got) != 1 || got[0].Reason != string(model.ReasonRebaseRequest) {
		t.Errorf("rebase label: %+v", got)
	}
	if got := jobs(mapEvent(prEvent("assigned", "human", false), knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("assigned should be ignored")
	}
}

// Change (row 36, 37): only an edit of the dashboard with a checkbox change
// gives dependency-dashboard; an edit of another issue gives no job.
func TestIssuesEditedTriggers(t *testing.T) {
	from := " - [ ] <!-- approve-branch=renovate/lodash-4.x -->"
	e := platform.Event{
		Name: EventIssues, Action: "edited", InstallationID: 101, Account: "acme",
		Sender: platform.Actor{Login: "human"},
		Repo:   &platform.RepoRef{PlatformID: 5001, FullName: "acme/app", DefaultBranch: "main"},
		Issue: &platform.IssueEvent{Number: 3, Author: platform.Actor{Login: testBot.Login, ID: testBot.UserID},
			Body: " - [x] <!-- approve-branch=renovate/lodash-4.x -->", BodyFrom: &from},
	}
	view := knownView()
	view.DashboardIssue = 3
	got := jobs(mapEvent(e, view, testBot, pushConfig))
	if len(got) != 1 || got[0].Reason != string(model.ReasonDependencyDashboard) {
		t.Errorf("dashboard checkbox: %+v", got)
	}
	plain := e
	plain.Issue = &platform.IssueEvent{Number: 9, Author: platform.Actor{Login: "human"}, Body: "text", BodyFrom: &from}
	if got := jobs(mapEvent(plain, view, testBot, pushConfig)); len(got) != 0 {
		t.Error("an edit of another issue must not trigger")
	}
}

// Rows 17, 20 and 23; change: a bot branch needs no configured prefix,
// "renovate/" is always a prefix (EE-040). The push of the bot to its branch
// is ignored (Spec 4.5.6).
func TestPushFiltering(t *testing.T) {
	if got := jobs(mapEvent(pushEvent("refs/heads/main", testBot.Login, "renovate.json"), knownView(), testBot, pushConfig)); len(got) != 1 ||
		got[0].Reason != string(model.ReasonRenovateConfigCommit) {
		t.Errorf("config push should trigger renovate-config-commit: %+v", got)
	}
	if got := jobs(mapEvent(pushEvent("refs/heads/main", testBot.Login, "src/index.ts"), knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("code push should not trigger")
	}
	if got := jobs(mapEvent(pushEvent("refs/heads/main", testBot.Login, "src/index.ts"), knownView(), testBot, cfgWith(platform.PushTriggerAny))); len(got) != 1 ||
		got[0].Reason != string(model.ReasonMainCommit) {
		t.Errorf("mode any should trigger main-commit: %+v", got)
	}
	if got := jobs(mapEvent(pushEvent("refs/heads/renovate/foo", testBot.Login, "renovate.json"), knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("a bot push to a bot branch must not trigger")
	}
}

// Row 44.
func TestIssueCommentIgnored(t *testing.T) {
	e := prEvent("created", "human", false)
	e.Name, e.PullRequest = "issue_comment", nil
	acts := mapEvent(e, knownView(), testBot, pushConfig)
	if len(jobs(acts)) != 0 || len(syncs(acts)) != 0 || acts[0].Rule != RuleOtherEvent {
		t.Errorf("issue_comment should be ignored: %+v", acts)
	}
}

// Change (row 2): app-sync for the installation, not one run over it.
func TestInstallationCreated(t *testing.T) {
	e := platform.Event{Name: EventInstallation, Action: "created", InstallationID: 202, Account: "acme"}
	acts := mapEvent(e, platform.RepoView{}, testBot, pushConfig)
	if len(acts) != 1 || acts[0].Kind != platform.ActionSync || acts[0].Installation != 202 || acts[0].Rule != RuleInstallationCreated {
		t.Errorf("unexpected actions: %+v", acts)
	}
}

// Change (row 7): app-sync; App Sync enqueues each new repository with
// repositories-added (Spec 4.2.4).
func TestInstallationRepositoriesAdded(t *testing.T) {
	body := []byte(`{
		"action": "added",
		"installation": {"id": 202, "account": {"login": "acme"}},
		"sender": {"login": "human"},
		"repositories_added": [{"full_name": "acme/one"}, {"full_name": "acme/two"}]
	}`)
	e, err := Mapper{}.Parse(platform.Delivery{ID: "d", Event: EventInstallationRepositories}, body)
	if err != nil {
		t.Fatal(err)
	}
	acts := mapEvent(e, platform.RepoView{}, testBot, pushConfig)
	if len(acts) != 1 || acts[0].Kind != platform.ActionSync || acts[0].Installation != 202 {
		t.Errorf("unexpected actions: %+v", acts)
	}
}

func TestUnknownEventsIgnored(t *testing.T) {
	acts := mapEvent(platform.Event{Name: "star", Action: "created"}, platform.RepoView{}, testBot, pushConfig)
	if len(acts) != 1 || acts[0].Kind != platform.ActionIgnore || acts[0].Rule != RuleOtherEvent {
		t.Errorf("unknown event should be ignored: %+v", acts)
	}
}

// Spec 4.5.2 step 2: a bad name gives an ActionIgnore.
func TestSuspiciousRepoNamesRejected(t *testing.T) {
	for _, name := range []string{"../installation", "a/..", "..../x", "owner/name/extra", "owner"} {
		e := prEvent("synchronize", "human", false)
		e.Repo.FullName = name
		acts := mapEvent(e, knownView(), testBot, pushConfig)
		if len(acts) != 1 || acts[0].Rule != RuleInvalidRepoName {
			t.Errorf("repo name %q should be rejected: %+v", name, acts)
		}
	}
	e := prEvent("synchronize", "human", false)
	e.Repo.FullName = "owner.name/repo.js"
	if got := jobs(mapEvent(e, knownView(), testBot, pushConfig)); len(got) != 1 {
		t.Error("legitimate dotted repo name rejected")
	}
}

// Change: a body that is not a JSON object gives ErrInvalidJSON (ADR-029).
func TestPayloadParse(t *testing.T) {
	for _, body := range []string{`not json`, `[1,2]`, `"text"`, ``, `{"a":`} {
		if _, err := (Mapper{}).Parse(platform.Delivery{Event: "push"}, []byte(body)); !errors.Is(err, ErrInvalidJSON) {
			t.Errorf("%q: err = %v, want ErrInvalidJSON", body, err)
		}
	}
	// A JSON object with a wrong field type is another parse error: its row
	// gets the result failed (Spec 4.5.2).
	if _, err := (Mapper{}).Parse(platform.Delivery{Event: "push"}, []byte(`{"action": 5}`)); err == nil || errors.Is(err, ErrInvalidJSON) {
		t.Errorf("wrong type: err = %v", err)
	}
	e, err := Mapper{}.Parse(platform.Delivery{ID: "d-9", Event: "repository"},
		[]byte(`{"action":"edited","repository":{"id":9,"full_name":"a/b","default_branch":"main","owner":{"login":"a"}}}`))
	if err != nil || e.Repo == nil || e.Repo.FullName != "a/b" || e.Action != "edited" || e.Account != "a" || e.DeliveryID != "d-9" {
		t.Errorf("parse failed: %v %+v", err, e)
	}
}

// Rows 17, 18 and 20 with the pattern rules of Spec 4.5.3 list C.
// Change: the extra patterns are part of list C, so the mode config ignores
// them (row 18 needs pushTrigger not config).
func TestPushTriggerModes(t *testing.T) {
	cases := []struct {
		name  string
		cfg   platform.MapConfig
		files []string
		want  model.Reason // "" for no job
	}{
		{"config file in package-files mode", cfgWith(platform.PushTriggerPackageFiles), []string{"renovate.json"}, model.ReasonRenovateConfigCommit},
		{"root package.json is a config file", cfgWith(platform.PushTriggerPackageFiles), []string{"package.json"}, model.ReasonRenovateConfigCommit},
		{"nested package.json", cfgWith(platform.PushTriggerPackageFiles), []string{"web/package.json"}, model.ReasonMainCommit},
		{"nested lockfile (monorepo)", cfgWith(platform.PushTriggerPackageFiles), []string{"services/api/pnpm-lock.yaml"}, model.ReasonMainCommit},
		{"go.mod at depth", cfgWith(platform.PushTriggerPackageFiles), []string{"tools/gen/go.mod"}, model.ReasonMainCommit},
		{"basename glob (csproj)", cfgWith(platform.PushTriggerPackageFiles), []string{"src/App/App.csproj"}, model.ReasonMainCommit},
		{"path glob (workflows)", cfgWith(platform.PushTriggerPackageFiles), []string{".github/workflows/ci.yml"}, model.ReasonMainCommit},
		{"path glob does not cross dirs", cfgWith(platform.PushTriggerPackageFiles), []string{".github/workflows/nested/ci.yml"}, ""},
		{"requirements glob", cfgWith(platform.PushTriggerPackageFiles), []string{"requirements-dev.txt"}, model.ReasonMainCommit},
		{"dockerfile variants", cfgWith(platform.PushTriggerPackageFiles), []string{"images/Dockerfile.builder"}, model.ReasonMainCommit},
		{"unrelated source file", cfgWith(platform.PushTriggerPackageFiles), []string{"src/main.ts", "README.md"}, ""},
		{"package file in config mode", pushConfig, []string{"go.mod"}, ""},
		{"any mode needs no files", cfgWith(platform.PushTriggerAny), nil, model.ReasonMainCommit},
		{"extra pattern in config mode", func() platform.MapConfig {
			c := pushConfig
			c.PushExtraPatterns = []string{"VERSIONS/*.lock"}
			return c
		}(), []string{"VERSIONS/tools.lock"}, ""},
		{"extra pattern in package-files mode", func() platform.MapConfig {
			c := cfgWith(platform.PushTriggerPackageFiles)
			c.PushExtraPatterns = []string{"*.custom"}
			return c
		}(), []string{"deps/pinned.custom"}, model.ReasonMainCommit},
		{"default mode is package-files", cfgWith(""), []string{"go.sum"}, model.ReasonMainCommit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := jobs(mapEvent(pushEvent("refs/heads/main", "human", tc.files...), knownView(), testBot, tc.cfg))
			if tc.want == "" {
				if len(got) != 0 {
					t.Errorf("triggered %+v (files %v)", got, tc.files)
				}
				return
			}
			if len(got) != 1 || got[0].Reason != string(tc.want) {
				t.Errorf("got %+v, want %s (files %v)", got, tc.want, tc.files)
			}
		})
	}
}

// Change (Spec 4.5.9 RepoKey): the queue key is the platform repository ID,
// so names that differ in case give the same RepoID.
func TestRepoKeyCaseInsensitive(t *testing.T) {
	a := prEvent("synchronize", "human", false)
	a.Repo.FullName = "Acme/App"
	b := prEvent("synchronize", "human", false)
	ja, jb := jobs(mapEvent(a, knownView(), testBot, pushConfig)), jobs(mapEvent(b, knownView(), testBot, pushConfig))
	if len(ja) != 1 || len(jb) != 1 || ja[0].RepoID != jb[0].RepoID || ja[0].RepoID != 5001 {
		t.Fatalf("jobs = %+v / %+v, want the same platform ID", ja, jb)
	}
}

// Change (Spec 4.5.9): the priority is the priority of the reason
// (Spec 4.6), not one interactive class.
func TestWebhookJobsAreInteractive(t *testing.T) {
	got := jobs(mapEvent(prEvent("synchronize", "human", false), knownView(), testBot, pushConfig))
	if len(got) != 1 || model.Reason(got[0].Reason).BasePriority() != 90 {
		t.Fatalf("jobs = %+v, want pr-update with priority 90", got)
	}
	got = jobs(mapEvent(prEvent("closed", testBot.Login, true), knownView(), testBot, pushConfig))
	if len(got) != 1 || model.Reason(got[0].Reason).BasePriority() != 30 {
		t.Fatalf("jobs = %+v, want automerge with priority 30", got)
	}
}

// Row 19: a payload at the commit cap can be cut, so the file filter
// fails open (main-commit).
func TestTruncatedPushFailsOpen(t *testing.T) {
	e := pushEvent("refs/heads/main", "human")
	e.Push.Commits = make([]platform.Commit, 2048)
	for i := range e.Push.Commits {
		e.Push.Commits[i].HasFileLists = true
	}
	cfg := cfgWith(platform.PushTriggerPackageFiles)
	if got := jobs(mapEvent(e, knownView(), testBot, cfg)); len(got) != 1 || got[0].Rule != RulePushFailOpen {
		t.Errorf("possibly-truncated push payload must fail open: %+v", got)
	}
	e.Push.Commits = e.Push.Commits[:2047]
	if got := jobs(mapEvent(e, knownView(), testBot, cfg)); len(got) != 0 {
		t.Error("below the cap, unmatched commits must not trigger")
	}
}

// Rows 16, 21, 22 and 23 and the bot guard of Spec 4.5.6. Change: reason
// pr-update for a bot branch, onboarding-update for the onboarding branch.
func TestRenovateBranchPush(t *testing.T) {
	got := jobs(mapEvent(pushEvent("refs/heads/renovate/npm-lodash", "human"), knownView(), testBot, pushConfig))
	if len(got) != 1 || got[0].Reason != string(model.ReasonPRUpdate) {
		t.Fatalf("human push to renovate branch: jobs = %+v", got)
	}
	got = jobs(mapEvent(pushEvent("refs/heads/renovate/configure", "human"), knownView(), testBot, pushConfig))
	if len(got) != 1 || got[0].Reason != string(model.ReasonOnboardingUpdate) {
		t.Fatalf("human push to the onboarding branch: jobs = %+v", got)
	}
	if got := jobs(mapEvent(pushEvent("refs/heads/renovate/npm-lodash", testBot.Login), knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("bot push to its own branch must not trigger")
	}
	if got := jobs(mapEvent(pushEvent("refs/heads/feature/x", "human"), knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("non-renovate branch must not trigger")
	}
	if got := jobs(mapEvent(pushEvent("refs/tags/v1.0.0", "human"), knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("tag push must not trigger")
	}
	deleted := pushEvent("refs/heads/renovate/npm-lodash", "human")
	deleted.Push.Deleted = true
	if got := jobs(mapEvent(deleted, knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("branch deletion must not trigger")
	}
	// Spec 4.5.6: an unknown bot identity fails closed.
	if got := jobs(mapEvent(pushEvent("refs/heads/renovate/npm-lodash", "human"), knownView(), platform.Bot{}, pushConfig)); len(got) != 0 {
		t.Error("renovate-branch push with unresolved bot identity must not trigger")
	}
	// A default branch with the prefix stays under the push filter.
	odd := pushEvent("refs/heads/renovate/main", "human")
	odd.Repo.DefaultBranch = "renovate/main"
	if got := jobs(mapEvent(odd, knownView(), testBot, pushConfig)); len(got) != 0 {
		t.Error("default branch must use push filtering even with a renovate prefix")
	}
}

// Rows 38 and 39. Change (ADR-021): only a branch of
// repo_report.automerge_branches gives automerge; the bot filter does not apply.
func TestCheckSuiteTrigger(t *testing.T) {
	cfg := cfgWith(platform.PushTriggerPackageFiles)
	view := knownView()
	view.AutomergeBranches = []string{"renovate/npm-lodash"}
	suite := func(action, conclusion, branch string) platform.Event {
		e, err := Mapper{}.Parse(platform.Delivery{ID: "d", Event: EventCheckSuite}, []byte(`{
			"action": "`+action+`",
			"check_suite": {"head_branch": "`+branch+`", "conclusion": "`+conclusion+`"},
			"sender": {"login": "`+testBot.Login+`", "id": 4242},
			"repository": {"id": 5001, "full_name": "acme/app", "default_branch": "main", "owner": {"login": "acme"}},
			"installation": {"id": 101}
		}`))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	got := jobs(mapEvent(suite("completed", "success", "renovate/npm-lodash"), view, testBot, cfg))
	if len(got) != 1 || got[0].Reason != string(model.ReasonAutomerge) || got[0].RepoID != 5001 {
		t.Fatalf("successful suite on an automerge branch: jobs = %+v", got)
	}
	for _, conclusion := range []string{"neutral", "skipped"} {
		if got := jobs(mapEvent(suite("completed", conclusion, "renovate/npm-lodash"), view, testBot, cfg)); len(got) != 1 {
			t.Errorf("%s suite: jobs = %+v", conclusion, got)
		}
	}
	for _, conclusion := range []string{"failure", "cancelled", "timed_out", "action_required", "stale"} {
		if got := jobs(mapEvent(suite("completed", conclusion, "renovate/npm-lodash"), view, testBot, cfg)); len(got) != 0 {
			t.Errorf("%s suite must not trigger", conclusion)
		}
	}
	if got := jobs(mapEvent(suite("completed", "success", "renovate/other"), view, testBot, cfg)); len(got) != 0 {
		t.Error("suite on a prefix branch without automerge in the report must not trigger")
	}
	if got := jobs(mapEvent(suite("requested", "", "renovate/npm-lodash"), view, testBot, cfg)); len(got) != 0 {
		t.Error("requested suite must not trigger")
	}
	off := cfg
	off.CheckTrigger = platform.CheckTriggerOff
	if got := jobs(mapEvent(suite("completed", "success", "renovate/npm-lodash"), view, testBot, off)); len(got) != 0 {
		t.Error("checkTrigger off must disable suite triggers")
	}
	noSuite := prEvent("completed", "human", false)
	noSuite.Name, noSuite.PullRequest = EventCheckSuite, nil
	if got := jobs(mapEvent(noSuite, view, testBot, cfg)); len(got) != 0 {
		t.Error("payload without check_suite must not trigger")
	}
}

// Rows 41 and 42 with the report filter of ADR-021.
func TestStatusTrigger(t *testing.T) {
	cfg := cfgWith(platform.PushTriggerPackageFiles)
	view := knownView()
	view.AutomergeBranches = []string{"renovate/npm-lodash"}
	status := func(state string, branches ...string) platform.Event {
		names := make([]string, len(branches))
		for i, b := range branches {
			names[i] = `{"name": "` + b + `"}`
		}
		e, err := Mapper{}.Parse(platform.Delivery{ID: "d", Event: EventStatus}, []byte(`{
			"state": "`+state+`",
			"branches": [`+strings.Join(names, ",")+`],
			"repository": {"id": 5001, "full_name": "acme/app", "default_branch": "main", "owner": {"login": "acme"}},
			"installation": {"id": 101}
		}`))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	got := jobs(mapEvent(status("success", "main", "renovate/npm-lodash"), view, testBot, cfg))
	if len(got) != 1 || got[0].Reason != string(model.ReasonAutomerge) {
		t.Fatalf("successful status on an automerge branch: jobs = %+v", got)
	}
	for _, state := range []string{"pending", "failure", "error"} {
		if got := jobs(mapEvent(status(state, "renovate/npm-lodash"), view, testBot, cfg)); len(got) != 0 {
			t.Errorf("%s status must not trigger", state)
		}
	}
	if got := jobs(mapEvent(status("success", "main", "renovate/x"), view, testBot, cfg)); len(got) != 0 {
		t.Error("status on branches without automerge must not trigger")
	}
	off := cfg
	off.CheckTrigger = platform.CheckTriggerOff
	if got := jobs(mapEvent(status("success", "renovate/npm-lodash"), view, testBot, off)); len(got) != 0 {
		t.Error("checkTrigger off must disable status triggers")
	}
}

// Rows 9 to 15. Change: each lifecycle action gives app-sync (Spec 4.2.1);
// archived and deleted are new rows; edited with a default branch change
// also gives main-commit.
func TestRepositoryEvents(t *testing.T) {
	repoEvent := func(action, extra string) platform.Event {
		if extra != "" {
			extra = "," + extra
		}
		e, err := Mapper{}.Parse(platform.Delivery{ID: "d", Event: EventRepository}, []byte(`{
			"action": "`+action+`",
			"sender": {"login": "human"},
			"repository": {"id": 5001, "full_name": "acme/app", "default_branch": "main", "owner": {"login": "acme"}},
			"installation": {"id": 101}`+extra+`
		}`))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	for _, action := range []string{"renamed", "transferred", "created", "unarchived", "archived", "deleted"} {
		acts := mapEvent(repoEvent(action, ""), knownView(), testBot, pushConfig)
		if s := syncs(acts); len(s) != 1 || s[0].Installation != 101 || len(jobs(acts)) != 0 {
			t.Errorf("repository %s: actions = %+v", action, acts)
		}
	}
	for _, action := range []string{"privatized", "publicized", "edited"} {
		if acts := mapEvent(repoEvent(action, ""), knownView(), testBot, pushConfig); len(jobs(acts)) != 0 || len(syncs(acts)) != 0 {
			t.Errorf("repository %s must not trigger", action)
		}
	}
	acts := mapEvent(repoEvent("edited", `"changes": {"default_branch": {"from": "master"}}`), knownView(), testBot, pushConfig)
	if len(syncs(acts)) != 1 || len(jobs(acts)) != 1 || jobs(acts)[0].Reason != string(model.ReasonMainCommit) {
		t.Errorf("default-branch change: actions = %+v", acts)
	}
	acts = mapEvent(repoEvent("edited", `"changes": {"description": {"from": "old"}}`), knownView(), testBot, pushConfig)
	if len(jobs(acts)) != 0 || len(syncs(acts)) != 0 {
		t.Error("description edit must not trigger")
	}
}

// Change (Spec 4.5.3 list C): the built-in patterns are the table of the
// spec. The prototype also matched lower-case dockerfile and containerfile
// names; the spec table has only the forms below (a difference for an ADR,
// ADR-028). The report paths (repo.package_files) cover the other names.
func TestPackageFilePatternsRenovateParity(t *testing.T) {
	cfg := cfgWith(platform.PushTriggerPackageFiles)
	for _, f := range []string{
		"Dockerfile", "images/Containerfile", "build/app.Dockerfile",
		"services/api/gradle/libs.versions.toml", "gradle/wrapper/gradle-wrapper.properties",
	} {
		if got := jobs(mapEvent(pushEvent("refs/heads/main", "human", f), knownView(), testBot, cfg)); len(got) != 1 {
			t.Errorf("%s: renovate manages this file, push must trigger", f)
		}
	}
	for _, f := range []string{"dockerfile", "images/containerfile.builder"} {
		if got := jobs(mapEvent(pushEvent("refs/heads/main", "human", f), knownView(), testBot, cfg)); len(got) != 0 {
			t.Errorf("%s: not in the table of Spec 4.5.3", f)
		}
		view := knownView()
		view.PackageFiles = []string{f}
		if got := jobs(mapEvent(pushEvent("refs/heads/main", "human", f), view, testBot, cfg)); len(got) != 1 {
			t.Errorf("%s: a path of the last report must trigger", f)
		}
	}
}
