package hook

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/queue"
)

var bot = Bot{Login: "my-renovate[bot]", ID: 4242}

var pushConfig = Config{Push: PushTrigger{Mode: PushTriggerConfig}}

func prPayload(action, sender string, merged bool) *Payload {
	var p Payload
	p.Action = action
	p.Sender.Login = sender
	p.Repository.FullName = "acme/app"
	p.Repository.DefaultBranch = "main"
	p.Installation.ID = 101
	p.PullRequest = &struct {
		Merged bool `json:"merged"`
	}{Merged: merged}
	return &p
}

func TestPullRequestSynchronizeFromHuman(t *testing.T) {
	jobs := MapToJobs("pull_request", prPayload("synchronize", "human", false), bot, pushConfig)
	if len(jobs) != 1 {
		t.Fatalf("got %d jobs", len(jobs))
	}
	j := jobs[0]
	if j.Key != "repo:acme/app" || j.Kind != "repo" || j.Repo != "acme/app" || j.InstallationID != 101 || j.Reason != "pull_request:synchronize" {
		t.Errorf("unexpected job: %+v", j)
	}
}

func TestBotPullRequestEventsIgnored(t *testing.T) {
	for _, action := range []string{"synchronize", "edited", "reopened"} {
		if jobs := MapToJobs("pull_request", prPayload(action, bot.Login, false), bot, pushConfig); len(jobs) != 0 {
			t.Errorf("action %s from bot should be ignored", action)
		}
	}
}

// The bot is matched primarily by its immutable user id: after an App rename
// the login no longer matches, but the id still does.
func TestBotMatchedByIDAfterRename(t *testing.T) {
	p := prPayload("synchronize", "old-name[bot]", false)
	p.Sender.ID = bot.ID
	if jobs := MapToJobs("pull_request", p, bot, pushConfig); len(jobs) != 0 {
		t.Error("renamed bot (matching id) should still be ignored")
	}
}

// A different bot user sharing no id must not be swallowed, and an unknown
// bot id (0) must never match sender id 0 (senders without an id field).
func TestOtherSendersNotMatched(t *testing.T) {
	other := prPayload("synchronize", "dependabot[bot]", false)
	other.Sender.ID = 49699333
	if jobs := MapToJobs("pull_request", other, bot, pushConfig); len(jobs) != 1 {
		t.Error("a different bot's events should trigger")
	}
	idLess := prPayload("synchronize", "human", false) // Sender.ID stays 0
	if jobs := MapToJobs("pull_request", idLess, Bot{Login: "my-renovate[bot]"}, pushConfig); len(jobs) != 1 {
		t.Error("unknown bot id (0) must not match id-less senders")
	}
}

func TestBotAutomergeStillTriggers(t *testing.T) {
	if jobs := MapToJobs("pull_request", prPayload("closed", bot.Login, true), bot, pushConfig); len(jobs) != 1 {
		t.Error("bot merged close should trigger")
	}
}

func TestIrrelevantPRActionsIgnored(t *testing.T) {
	if jobs := MapToJobs("pull_request", prPayload("labeled", "human", false), bot, pushConfig); len(jobs) != 0 {
		t.Error("labeled should be ignored")
	}
}

func TestIssuesEditedTriggers(t *testing.T) {
	p := prPayload("edited", "human", false)
	p.PullRequest = nil
	if jobs := MapToJobs("issues", p, bot, pushConfig); len(jobs) != 1 {
		t.Error("issues edited should trigger")
	}
}

func TestPushFiltering(t *testing.T) {
	push := func(ref string, files []string) *Payload {
		p := prPayload("", bot.Login, false)
		p.Ref = ref
		p.Commits = []commit{{Modified: files}}
		return p
	}
	if jobs := MapToJobs("push", push("refs/heads/main", []string{"renovate.json"}), bot, pushConfig); len(jobs) != 1 {
		t.Error("config push should trigger")
	}
	if jobs := MapToJobs("push", push("refs/heads/main", []string{"src/index.ts"}), bot, pushConfig); len(jobs) != 0 {
		t.Error("code push should not trigger")
	}
	if jobs := MapToJobs("push", push("refs/heads/main", []string{"src/index.ts"}), bot, Config{Push: PushTrigger{Mode: PushTriggerAny}}); len(jobs) != 1 {
		t.Error("triggerOnAnyPush should trigger on code push")
	}
	if jobs := MapToJobs("push", push("refs/heads/renovate/foo", []string{"renovate.json"}), bot, pushConfig); len(jobs) != 0 {
		t.Error("non-default branch push should not trigger without branch prefixes")
	}
}

func TestIssueCommentIgnored(t *testing.T) {
	if jobs := MapToJobs("issue_comment", prPayload("created", "human", false), bot, pushConfig); len(jobs) != 0 {
		t.Error("issue_comment should be ignored")
	}
}

func TestInstallationCreated(t *testing.T) {
	p := &Payload{Action: "created"}
	p.Installation.ID = 202
	jobs := MapToJobs("installation", p, bot, pushConfig)
	if len(jobs) != 1 || jobs[0].Key != "installation:202" || jobs[0].Kind != "installation" {
		t.Errorf("unexpected jobs: %+v", jobs)
	}
}

func TestInstallationRepositoriesAdded(t *testing.T) {
	body := []byte(`{
		"action": "added",
		"installation": {"id": 202},
		"sender": {"login": "human"},
		"repositories_added": [{"full_name": "acme/one"}, {"full_name": "acme/two"}]
	}`)
	p, err := Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	jobs := MapToJobs("installation_repositories", p, bot, pushConfig)
	if len(jobs) != 2 || jobs[0].Repo != "acme/one" || jobs[1].Repo != "acme/two" {
		t.Errorf("unexpected jobs: %+v", jobs)
	}
}

func TestUnknownEventsIgnored(t *testing.T) {
	if jobs := MapToJobs("star", &Payload{Action: "created"}, bot, pushConfig); len(jobs) != 0 {
		t.Error("unknown event should be ignored")
	}
}

func TestSuspiciousRepoNamesRejected(t *testing.T) {
	for _, name := range []string{"../installation", "a/..", "..../x", "owner/name/extra", "owner"} {
		p := prPayload("synchronize", "human", false)
		p.Repository.FullName = name
		if jobs := MapToJobs("pull_request", p, bot, pushConfig); len(jobs) != 0 {
			t.Errorf("repo name %q should be rejected", name)
		}
	}
	// sanity: dots inside names are fine
	p := prPayload("synchronize", "human", false)
	p.Repository.FullName = "owner.name/repo.js"
	if jobs := MapToJobs("pull_request", p, bot, pushConfig); len(jobs) != 1 {
		t.Error("legitimate dotted repo name rejected")
	}
}

func TestPayloadParse(t *testing.T) {
	if _, err := Parse([]byte(`not json`)); err == nil {
		t.Error("expected parse error")
	}
	p, err := Parse([]byte(`{"action":"edited","repository":{"full_name":"a/b","default_branch":"main"}}`))
	if err != nil || p.Repository.FullName != "a/b" {
		t.Errorf("parse failed: %v %+v", err, p)
	}
	var _ = json.RawMessage{} // keep encoding/json import meaningful if asserts change
}

// package-files mode (the default): renovate config OR known package files
// trigger, at any directory depth; unrelated files do not.
func TestPushTriggerModes(t *testing.T) {
	push := func(files ...string) *Payload {
		p := prPayload("", "human", false)
		p.Ref = "refs/heads/main"
		p.Commits = []commit{{Modified: files}}
		return p
	}
	pkgMode := PushTrigger{Mode: PushTriggerPackageFiles}

	cases := []struct {
		name    string
		trigger PushTrigger
		files   []string
		want    bool
	}{
		{"config file in package-files mode", pkgMode, []string{"renovate.json"}, true},
		{"root package.json", pkgMode, []string{"package.json"}, true},
		{"nested lockfile (monorepo)", pkgMode, []string{"services/api/pnpm-lock.yaml"}, true},
		{"go.mod at depth", pkgMode, []string{"tools/gen/go.mod"}, true},
		{"basename glob (csproj)", pkgMode, []string{"src/App/App.csproj"}, true},
		{"path glob (workflows)", pkgMode, []string{".github/workflows/ci.yml"}, true},
		{"path glob does not cross dirs", pkgMode, []string{".github/workflows/nested/ci.yml"}, false},
		{"requirements glob", pkgMode, []string{"requirements-dev.txt"}, true},
		{"dockerfile variants", pkgMode, []string{"images/Dockerfile.builder"}, true},
		{"unrelated source file", pkgMode, []string{"src/main.ts", "README.md"}, false},
		{"package file in config mode", PushTrigger{Mode: PushTriggerConfig}, []string{"package.json"}, false},
		{"any mode needs no files", PushTrigger{Mode: PushTriggerAny}, nil, true},
		{"extra pattern in config mode", PushTrigger{Mode: PushTriggerConfig, ExtraPatterns: []string{"VERSIONS/*.lock"}},
			[]string{"VERSIONS/tools.lock"}, true},
		{"extra pattern in package-files mode", PushTrigger{Mode: PushTriggerPackageFiles, ExtraPatterns: []string{"*.custom"}},
			[]string{"deps/pinned.custom"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			jobs := MapToJobs("push", push(tc.files...), bot, Config{Push: tc.trigger})
			if got := len(jobs) == 1; got != tc.want {
				t.Errorf("triggered = %v, want %v (files %v)", got, tc.want, tc.files)
			}
		})
	}
}

// Queue keys are lowercased (GitHub resolves repo names case-insensitively)
// so differently-cased sources — webhook payloads, /trigger/repo operator
// input — coalesce to one job; the Repo field keeps the delivered casing for
// RENOVATE_REPOSITORIES.
func TestRepoKeyCaseInsensitive(t *testing.T) {
	p := prPayload("synchronize", "human", false)
	p.Repository.FullName = "Acme/App"
	jobs := MapToJobs("pull_request", p, bot, pushConfig)
	if len(jobs) != 1 || jobs[0].Key != "repo:acme/app" || jobs[0].Repo != "Acme/App" {
		t.Fatalf("jobs = %+v, want lowercased key and original Repo", jobs)
	}
	if RepoKey("Acme/App") != RepoKey("acme/app") {
		t.Error("RepoKey must be case-insensitive")
	}
}

// Webhook-origin jobs carry interactive priority so they overtake sweeps.
func TestWebhookJobsAreInteractive(t *testing.T) {
	jobs := MapToJobs("pull_request", prPayload("synchronize", "human", false), bot, pushConfig)
	if len(jobs) != 1 || jobs[0].Priority != queue.PriorityInteractive {
		t.Fatalf("jobs = %+v, want interactive priority", jobs)
	}
	inst := &Payload{Action: "created"}
	inst.Installation.ID = 7
	if jobs := MapToJobs("installation", inst, bot, pushConfig); len(jobs) != 1 || jobs[0].Priority != queue.PriorityInteractive {
		t.Fatalf("installation jobs = %+v, want interactive priority", jobs)
	}
}

// A payload at GitHub's commit cap may be truncated: file filtering fails
// open rather than silently missing a dependency change.
func TestTruncatedPushFailsOpen(t *testing.T) {
	p := prPayload("", "human", false)
	p.Ref = "refs/heads/main"
	p.Commits = make([]commit, 2048) // no matching files anywhere
	if jobs := MapToJobs("push", p, bot, Config{Push: PushTrigger{Mode: PushTriggerPackageFiles}}); len(jobs) != 1 {
		t.Error("possibly-truncated push payload must fail open")
	}
	p.Commits = make([]commit, 2047)
	if jobs := MapToJobs("push", p, bot, Config{Push: PushTrigger{Mode: PushTriggerPackageFiles}}); len(jobs) != 0 {
		t.Error("below the cap, unmatched commits must not trigger")
	}
}

// Mend CE parity: a human amending a Renovate-owned branch triggers a run;
// the bot's own branch pushes must not (every run rewrites its branches and
// would otherwise cause a follow-up run per run).
func TestRenovateBranchPush(t *testing.T) {
	cfg := Config{Push: PushTrigger{Mode: PushTriggerConfig}, BranchPrefixes: []string{"renovate/"}}
	push := func(ref, sender string) *Payload {
		p := prPayload("", sender, false)
		p.PullRequest = nil
		p.Ref = ref
		return p
	}

	jobs := MapToJobs("push", push("refs/heads/renovate/npm-lodash", "human"), bot, cfg)
	if len(jobs) != 1 || jobs[0].Reason != "push:renovate-branch" {
		t.Fatalf("human push to renovate branch: jobs = %+v", jobs)
	}
	if jobs := MapToJobs("push", push("refs/heads/renovate/npm-lodash", bot.Login), bot, cfg); len(jobs) != 0 {
		t.Error("bot push to its own branch must not trigger")
	}
	if jobs := MapToJobs("push", push("refs/heads/feature/x", "human"), bot, cfg); len(jobs) != 0 {
		t.Error("non-renovate branch must not trigger")
	}
	if jobs := MapToJobs("push", push("refs/tags/v1.0.0", "human"), bot, cfg); len(jobs) != 0 {
		t.Error("tag push must not trigger")
	}
	deleted := push("refs/heads/renovate/npm-lodash", "human")
	deleted.Deleted = true
	if jobs := MapToJobs("push", deleted, bot, cfg); len(jobs) != 0 {
		t.Error("branch deletion must not trigger")
	}
	// Unresolved bot identity fails closed: without it, the bot's own branch
	// pushes could not be told apart and would trigger a run per run.
	if jobs := MapToJobs("push", push("refs/heads/renovate/npm-lodash", "human"), Bot{}, cfg); len(jobs) != 0 {
		t.Error("renovate-branch push with unresolved bot identity must not trigger")
	}
	// A default branch that happens to carry the prefix stays under push
	// filtering (mode "config", no matching files here).
	odd := push("refs/heads/renovate/main", "human")
	odd.Repository.DefaultBranch = "renovate/main"
	if jobs := MapToJobs("push", odd, bot, cfg); len(jobs) != 0 {
		t.Error("default branch must use push filtering even with a renovate prefix")
	}
}

// CI going green on a Renovate branch triggers a run (prompt automerge); the
// bot filter deliberately does not apply — the bot pushed those branches.
func TestCheckSuiteTrigger(t *testing.T) {
	cfg := Config{BranchPrefixes: []string{"renovate/"}, CheckTrigger: CheckTriggerRenovateBranches}
	suite := func(action, conclusion, branch string) *Payload {
		p, err := Parse([]byte(`{
			"action": "` + action + `",
			"check_suite": {"head_branch": "` + branch + `", "conclusion": "` + conclusion + `"},
			"sender": {"login": "` + bot.Login + `", "id": 4242},
			"repository": {"full_name": "acme/app", "default_branch": "main"},
			"installation": {"id": 101}
		}`))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	jobs := MapToJobs("check_suite", suite("completed", "success", "renovate/npm-lodash"), bot, cfg)
	if len(jobs) != 1 || jobs[0].Reason != "check_suite:success" || jobs[0].Key != "repo:acme/app" {
		t.Fatalf("successful suite on renovate branch: jobs = %+v", jobs)
	}
	// Branch protection counts neutral/skipped as passing, so they can make a
	// PR automerge-eligible and must trigger too.
	for _, conclusion := range []string{"neutral", "skipped"} {
		jobs := MapToJobs("check_suite", suite("completed", conclusion, "renovate/npm-lodash"), bot, cfg)
		if len(jobs) != 1 || jobs[0].Reason != "check_suite:"+conclusion {
			t.Errorf("%s suite: jobs = %+v", conclusion, jobs)
		}
	}
	for _, conclusion := range []string{"failure", "cancelled", "timed_out", "action_required", "stale"} {
		if jobs := MapToJobs("check_suite", suite("completed", conclusion, "renovate/npm-lodash"), bot, cfg); len(jobs) != 0 {
			t.Errorf("%s suite must not trigger", conclusion)
		}
	}
	if jobs := MapToJobs("check_suite", suite("completed", "success", "main"), bot, cfg); len(jobs) != 0 {
		t.Error("suite on a non-renovate branch must not trigger")
	}
	if jobs := MapToJobs("check_suite", suite("requested", "", "renovate/npm-lodash"), bot, cfg); len(jobs) != 0 {
		t.Error("requested suite must not trigger")
	}
	off := Config{BranchPrefixes: []string{"renovate/"}, CheckTrigger: CheckTriggerOff}
	if jobs := MapToJobs("check_suite", suite("completed", "success", "renovate/npm-lodash"), bot, off); len(jobs) != 0 {
		t.Error("CHECK_TRIGGER=off must disable suite triggers")
	}
	if jobs := MapToJobs("check_suite", prPayload("completed", "human", false), bot, cfg); len(jobs) != 0 {
		t.Error("payload without check_suite must not trigger")
	}
}

// Commit statuses (classic CI) are the check-suite equivalent: the payload
// lists the branches whose head is the commit.
func TestStatusTrigger(t *testing.T) {
	cfg := Config{BranchPrefixes: []string{"renovate/"}, CheckTrigger: CheckTriggerRenovateBranches}
	status := func(state string, branches ...string) *Payload {
		names := make([]string, len(branches))
		for i, b := range branches {
			names[i] = `{"name": "` + b + `"}`
		}
		p, err := Parse([]byte(`{
			"state": "` + state + `",
			"branches": [` + strings.Join(names, ",") + `],
			"repository": {"full_name": "acme/app", "default_branch": "main"},
			"installation": {"id": 101}
		}`))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	jobs := MapToJobs("status", status("success", "main", "renovate/npm-lodash"), bot, cfg)
	if len(jobs) != 1 || jobs[0].Reason != "status:success" {
		t.Fatalf("successful status on renovate branch: jobs = %+v", jobs)
	}
	if jobs := MapToJobs("status", status("pending", "renovate/npm-lodash"), bot, cfg); len(jobs) != 0 {
		t.Error("pending status must not trigger")
	}
	if jobs := MapToJobs("status", status("failure", "renovate/npm-lodash"), bot, cfg); len(jobs) != 0 {
		t.Error("failed status must not trigger")
	}
	if jobs := MapToJobs("status", status("success", "main"), bot, cfg); len(jobs) != 0 {
		t.Error("status on non-renovate branches must not trigger")
	}
	off := Config{BranchPrefixes: []string{"renovate/"}, CheckTrigger: CheckTriggerOff}
	if jobs := MapToJobs("status", status("success", "renovate/npm-lodash"), bot, off); len(jobs) != 0 {
		t.Error("CHECK_TRIGGER=off must disable status triggers")
	}
}

// Repository lifecycle: rename/transfer/create/unarchive trigger a run (a
// rename invalidates renovate's PR/branch links; created covers new repos of
// all-repos installations); archive/delete do nothing; edited triggers only
// for a default-branch change.
func TestRepositoryEvents(t *testing.T) {
	repoEvent := func(action, extra string) *Payload {
		if extra != "" {
			extra = "," + extra
		}
		p, err := Parse([]byte(`{
			"action": "` + action + `",
			"sender": {"login": "human"},
			"repository": {"full_name": "acme/app", "default_branch": "main"},
			"installation": {"id": 101}` + extra + `
		}`))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	for _, action := range []string{"renamed", "transferred", "created", "unarchived"} {
		jobs := MapToJobs("repository", repoEvent(action, ""), bot, pushConfig)
		if len(jobs) != 1 || jobs[0].Reason != "repository:"+action || jobs[0].Key != "repo:acme/app" {
			t.Errorf("repository %s: jobs = %+v", action, jobs)
		}
	}
	for _, action := range []string{"archived", "deleted", "privatized", "publicized", "edited"} {
		if jobs := MapToJobs("repository", repoEvent(action, ""), bot, pushConfig); len(jobs) != 0 {
			t.Errorf("repository %s must not trigger", action)
		}
	}
	jobs := MapToJobs("repository", repoEvent("edited", `"changes": {"default_branch": {"from": "master"}}`), bot, pushConfig)
	if len(jobs) != 1 || jobs[0].Reason != "repository:default-branch-changed" {
		t.Errorf("default-branch change: jobs = %+v", jobs)
	}
	jobs = MapToJobs("repository", repoEvent("edited", `"changes": {"description": {"from": "old"}}`), bot, pushConfig)
	if len(jobs) != 0 {
		t.Error("description edit must not trigger")
	}
}

// Renovate-manager parity: lowercase container files and nested gradle
// version catalogs are managed by renovate and must push-trigger too.
func TestPackageFilePatternsRenovateParity(t *testing.T) {
	pkgMode := Config{Push: PushTrigger{Mode: PushTriggerPackageFiles}}
	for _, f := range []string{
		"dockerfile", "images/containerfile.builder",
		"services/api/gradle/libs.versions.toml", "gradle/wrapper/gradle-wrapper.properties",
	} {
		p := prPayload("", "human", false)
		p.Ref = "refs/heads/main"
		p.Commits = []commit{{Modified: []string{f}}}
		if jobs := MapToJobs("push", p, bot, pkgMode); len(jobs) != 1 {
			t.Errorf("%s: renovate manages this file, push must trigger", f)
		}
	}
}
