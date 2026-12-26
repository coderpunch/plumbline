package github

import (
	"fmt"
	"slices"
	"testing"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// want is the short form of one expected action.
type want struct {
	kind   platform.ActionKind
	reason model.Reason
	rule   string
}

func (w want) String() string { return fmt.Sprintf("%s/%s/%s", w.kind, w.reason, w.rule) }

func summary(acts []platform.Action) []want {
	out := make([]want, 0, len(acts))
	for _, a := range acts {
		out = append(out, want{a.Kind, model.Reason(a.Reason), a.Rule})
	}
	return out
}

func enq(r model.Reason, rule string) []want { return []want{{platform.ActionEnqueue, r, rule}} }
func ign(rule string) []want                 { return []want{{platform.ActionIgnore, "", rule}} }
func syn(rule string) []want                 { return []want{{platform.ActionSync, "", rule}} }

var repo = &platform.RepoRef{PlatformID: 5001, FullName: "acme/app", DefaultBranch: "main"}

var (
	human = platform.Actor{Login: "human", ID: 1}
	botA  = platform.Actor{Login: testBot.Login, ID: testBot.UserID}
)

func ev(name, action string, mod func(*platform.Event)) platform.Event {
	e := platform.Event{Name: name, Action: action, DeliveryID: "d-1", InstallationID: 101, Account: "acme", Sender: human}
	if !noRepoEvents[name] {
		r := *repo
		e.Repo = &r
	}
	if mod != nil {
		mod(&e)
	}
	return e
}

func push(ref string, sender platform.Actor, commits ...platform.Commit) func(*platform.Event) {
	return func(e *platform.Event) {
		e.Sender = sender
		e.Push = &platform.PushEvent{Ref: ref, After: "abc", Commits: commits}
	}
}

func files(fs ...string) platform.Commit { return platform.Commit{Modified: fs, HasFileLists: true} }

// pr sets a pull request. author and head decide the bot pull request.
func pr(sender, author platform.Actor, head, state string, mod func(*platform.PullRequestEvent)) func(*platform.Event) {
	return func(e *platform.Event) {
		e.Sender = sender
		p := &platform.PullRequestEvent{Number: 7, Author: author, HeadRef: head, State: state}
		if mod != nil {
			mod(p)
		}
		e.PullRequest = p
	}
}

func strp(s string) *string { return &s }

// TestEventMapRows has at least one case for each row of the GitHub event map
// of Spec 4.5.4 (UT-04), with the reasons of Spec 4.6.
func TestEventMapRows(t *testing.T) {
	view := knownView()
	view.AutomergeBranches = []string{"renovate/lodash-4.x"}
	view.DashboardIssue = 3
	cfg := cfgWith(platform.PushTriggerPackageFiles)
	anyCfg := cfgWith(platform.PushTriggerAny)
	remediate := cfg
	remediate.RemediateEnabled = true
	checked := " - [x] <!-- rebase-check -->"
	unchecked := " - [ ] <!-- rebase-check -->"
	dashChecked := " - [x] <!-- approve-branch=renovate/lodash-4.x -->"
	dashUnchecked := " - [ ] <!-- approve-branch=renovate/lodash-4.x -->"
	botHead := "renovate/lodash-4.x"

	cases := []struct {
		row  string
		e    platform.Event
		bot  platform.Bot
		cfg  platform.MapConfig
		want []want
	}{
		{"1 ping", ev(EventPing, "", nil), testBot, cfg, ign(RulePing)},
		{"2 installation created", ev(EventInstallation, "created", nil), testBot, cfg, syn(RuleInstallationCreated)},
		{"3 installation deleted", ev(EventInstallation, "deleted", nil), testBot, cfg, syn(RuleInstallationDeleted)},
		{"4 installation suspend", ev(EventInstallation, "suspend", nil), testBot, cfg, syn(RuleInstallationSuspend)},
		{"5 installation unsuspend", ev(EventInstallation, "unsuspend", nil), testBot, cfg, syn(RuleInstallationUnsuspend)},
		{"6 installation new_permissions_accepted", ev(EventInstallation, "new_permissions_accepted", nil), testBot, cfg, syn(RuleInstallationNewPermissions)},
		{"7 installation_repositories added", ev(EventInstallationRepositories, "added", nil), testBot, cfg, syn(RuleInstallationReposAdded)},
		{"8 installation_repositories removed", ev(EventInstallationRepositories, "removed", nil), testBot, cfg, syn(RuleInstallationReposRemoved)},
		{"9 repository created", ev(EventRepository, "created", nil), testBot, cfg, syn(RuleRepositoryCreated)},
		{"10 repository renamed", ev(EventRepository, "renamed", nil), testBot, cfg, syn(RuleRepositoryRenamed)},
		{"10 repository transferred", ev(EventRepository, "transferred", nil), testBot, cfg, syn(RuleRepositoryRenamed)},
		{"11 repository unarchived", ev(EventRepository, "unarchived", nil), testBot, cfg, syn(RuleRepositoryUnarchived)},
		{"12 repository archived", ev(EventRepository, "archived", nil), testBot, cfg, syn(RuleRepositoryArchived)},
		{"13 repository deleted", ev(EventRepository, "deleted", nil), testBot, cfg, syn(RuleRepositoryDeleted)},
		{"14 repository edited default branch", ev(EventRepository, "edited", func(e *platform.Event) {
			e.RepoChange = &platform.RepoChangeEvent{DefaultBranchChanged: true}
		}), testBot, cfg, append(syn(RuleRepositoryDefaultBranch), enq(model.ReasonMainCommit, RuleRepositoryDefaultBranch)...)},
		{"15 repository edited other", ev(EventRepository, "edited", func(e *platform.Event) {
			e.RepoChange = &platform.RepoChangeEvent{}
		}), testBot, cfg, ign(RuleRepositoryOther)},
		{"15 repository privatized", ev(EventRepository, "privatized", nil), testBot, cfg, ign(RuleRepositoryOther)},
		{"16 push tag", ev(EventPush, "", push("refs/tags/v1", human, files("go.mod"))), testBot, cfg, ign(RulePushTagOrDelete)},
		{"16 push deleted", ev(EventPush, "", func(e *platform.Event) {
			push("refs/heads/main", human)(e)
			e.Push.Deleted = true
		}), testBot, cfg, ign(RulePushTagOrDelete)},
		{"17 push config file", ev(EventPush, "", push("refs/heads/main", human, files(".github/renovate.json5"))), testBot, cfg,
			enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"17 push config file by the bot (branch automerge)", ev(EventPush, "", push("refs/heads/main", botA, files("renovate.json"))), testBot, cfg,
			enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"18 push package file", ev(EventPush, "", push("refs/heads/main", human, files("go.mod"))), testBot, cfg,
			enq(model.ReasonMainCommit, RulePushPackageFiles)},
		{"18 push package file, mode config", ev(EventPush, "", push("refs/heads/main", human, files("go.mod"))), testBot, pushConfig,
			ign(RulePushOtherPaths)},
		{"19 push 2048 commits", ev(EventPush, "", func(e *platform.Event) {
			push("refs/heads/main", human)(e)
			e.Push.Commits = make([]platform.Commit, 2048)
		}), testBot, pushConfig, enq(model.ReasonMainCommit, RulePushFailOpen)},
		{"19 push commit without file lists", ev(EventPush, "", push("refs/heads/main", human, files("a.txt"), platform.Commit{})), testBot, cfg,
			enq(model.ReasonMainCommit, RulePushFailOpen)},
		{"20 push other paths", ev(EventPush, "", push("refs/heads/main", human, files("src/a.go"))), testBot, cfg, ign(RulePushOtherPaths)},
		{"20 push other paths, mode any", ev(EventPush, "", push("refs/heads/main", human, files("src/a.go"))), testBot, anyCfg,
			enq(model.ReasonMainCommit, RulePushAny)},
		{"21 push onboarding branch", ev(EventPush, "", push("refs/heads/renovate/configure", human, files("renovate.json"))), testBot, cfg,
			enq(model.ReasonOnboardingUpdate, RulePushOnboarding)},
		{"22 push bot branch", ev(EventPush, "", push("refs/heads/renovate/lodash-4.x", human, files("x"))), testBot, cfg,
			enq(model.ReasonPRUpdate, RulePushBotBranch)},
		{"23 push other branch", ev(EventPush, "", push("refs/heads/feature", human, files("go.mod"))), testBot, cfg, ign(RulePushOtherBranch)},
		{"23 push bot to bot branch", ev(EventPush, "", push("refs/heads/renovate/lodash-4.x", botA, files("x"))), testBot, cfg, ign(RulePushOtherBranch)},
		{"23 push bot branch, bot not known", ev(EventPush, "", push("refs/heads/renovate/lodash-4.x", human, files("x"))), platform.Bot{}, cfg,
			ign(RulePushOtherBranch)},
		{"24 pr closed merged by human", ev(EventPullRequest, "closed", pr(human, botA, botHead, "closed", func(p *platform.PullRequestEvent) { p.Merged = true })),
			testBot, cfg, enq(model.ReasonManualPRMerge, RulePRManualMerge)},
		{"25 pr closed merged by the bot", ev(EventPullRequest, "closed", pr(botA, human, "feature", "closed", func(p *platform.PullRequestEvent) { p.Merged = true })),
			testBot, cfg, enq(model.ReasonAutomerge, RulePRAutomerge)},
		{"26 pr closed not merged by human", ev(EventPullRequest, "closed", pr(human, botA, botHead, "closed", nil)),
			testBot, cfg, enq(model.ReasonManualPRClose, RulePRManualClose)},
		{"27 pr closed not merged by the bot", ev(EventPullRequest, "closed", pr(botA, botA, botHead, "closed", nil)),
			testBot, cfg, ign(RulePRBotClose)},
		{"28 pr edited onboarding", ev(EventPullRequest, "edited", pr(human, botA, "renovate/configure", "open", nil)),
			testBot, cfg, enq(model.ReasonOnboardingUpdate, RulePROnboardingEdit)},
		{"29 pr edited checkbox", ev(EventPullRequest, "edited", pr(human, botA, botHead, "open", func(p *platform.PullRequestEvent) {
			p.Body, p.BodyFrom = checked, strp(unchecked)
		})), testBot, cfg, enq(model.ReasonRebaseRequest, RulePRCheckbox)},
		{"30 pr edited title of a closed pr", ev(EventPullRequest, "edited", pr(human, botA, botHead, "closed", func(p *platform.PullRequestEvent) {
			p.TitleChanged = true
		})), testBot, cfg, enq(model.ReasonClosedPRRename, RulePRClosedRename)},
		{"31 pr edited other change", ev(EventPullRequest, "edited", pr(human, botA, botHead, "open", func(p *platform.PullRequestEvent) {
			p.Body, p.BodyFrom = unchecked, strp(checked) // a box unchecked is no checkbox change
		})), testBot, cfg, enq(model.ReasonPRUpdate, RulePREdit)},
		{"32 pr synchronize", ev(EventPullRequest, "synchronize", pr(human, human, botHead, "open", nil)), testBot, cfg,
			enq(model.ReasonPRUpdate, RulePRUpdate)},
		{"32 pr reopened", ev(EventPullRequest, "reopened", pr(human, botA, "x", "open", nil)), testBot, cfg,
			enq(model.ReasonPRUpdate, RulePRUpdate)},
		{"32 pr ready_for_review", ev(EventPullRequest, "ready_for_review", pr(human, botA, botHead, "open", nil)), testBot, cfg,
			enq(model.ReasonPRUpdate, RulePRUpdate)},
		{"33 pr labeled rebase", ev(EventPullRequest, "labeled", pr(human, botA, botHead, "open", func(p *platform.PullRequestEvent) { p.Label = "rebase" })),
			testBot, cfg, enq(model.ReasonRebaseRequest, RulePRRebaseLabel)},
		{"34 pr not a bot pr", ev(EventPullRequest, "synchronize", pr(human, human, "feature", "open", nil)), testBot, cfg, ign(RulePRNotBot)},
		{"34 pr closed merged, not a bot pr", ev(EventPullRequest, "closed", pr(human, human, "feature", "closed", func(p *platform.PullRequestEvent) { p.Merged = true })),
			testBot, cfg, ign(RulePRNotBot)},
		{"35 pr other action", ev(EventPullRequest, "assigned", pr(human, botA, botHead, "open", nil)), testBot, cfg, ign(RulePROther)},
		{"35 pr labeled other label", ev(EventPullRequest, "labeled", pr(human, botA, botHead, "open", func(p *platform.PullRequestEvent) { p.Label = "bug" })),
			testBot, cfg, ign(RulePROther)},
		{"36 issue dashboard checkbox", ev(EventIssues, "edited", func(e *platform.Event) {
			e.Issue = &platform.IssueEvent{Number: 3, Author: human, Body: dashChecked, BodyFrom: strp(dashUnchecked)}
		}), testBot, cfg, enq(model.ReasonDependencyDashboard, RuleIssueDashboard)},
		{"36 issue of the bot with a marker", ev(EventIssues, "edited", func(e *platform.Event) {
			e.Issue = &platform.IssueEvent{Number: 99, Author: botA, Body: dashChecked, BodyFrom: strp(dashUnchecked)}
		}), testBot, cfg, enq(model.ReasonDependencyDashboard, RuleIssueDashboard)},
		{"37 issue other issue", ev(EventIssues, "edited", func(e *platform.Event) {
			e.Issue = &platform.IssueEvent{Number: 99, Author: human, Body: dashChecked, BodyFrom: strp(dashUnchecked)}
		}), testBot, cfg, ign(RuleIssueOther)},
		{"37 issue dashboard edit by the bot", ev(EventIssues, "edited", func(e *platform.Event) {
			e.Sender = botA
			e.Issue = &platform.IssueEvent{Number: 3, Author: botA, Body: dashChecked, BodyFrom: strp(dashUnchecked)}
		}), testBot, cfg, ign(RuleIssueOther)},
		{"37 issue dashboard without checkbox change", ev(EventIssues, "edited", func(e *platform.Event) {
			e.Issue = &platform.IssueEvent{Number: 3, Author: human, Body: dashChecked, BodyFrom: strp(dashChecked)}
		}), testBot, cfg, ign(RuleIssueOther)},
		{"37 issue opened", ev(EventIssues, "opened", func(e *platform.Event) {
			e.Issue = &platform.IssueEvent{Number: 3, Author: human, Body: dashChecked}
		}), testBot, cfg, ign(RuleIssueOther)},
		{"38 check_suite passes on an automerge branch", ev(EventCheckSuite, "completed", func(e *platform.Event) {
			e.Sender = botA
			e.CheckSuite = &platform.CheckSuiteEvent{HeadBranch: "renovate/lodash-4.x", Conclusion: "success"}
		}), testBot, cfg, enq(model.ReasonAutomerge, RuleCheckSuiteAutomerge)},
		{"39 check_suite failure", ev(EventCheckSuite, "completed", func(e *platform.Event) {
			e.CheckSuite = &platform.CheckSuiteEvent{HeadBranch: "renovate/lodash-4.x", Conclusion: "failure"}
		}), testBot, cfg, ign(RuleCheckSuiteOther)},
		{"40 check_run", ev(EventCheckRun, "completed", nil), testBot, cfg, ign(RuleCheckRun)},
		{"41 status success on an automerge branch", ev(EventStatus, "", func(e *platform.Event) {
			e.Status = &platform.StatusEvent{State: "success", Branches: []string{"main", "renovate/lodash-4.x"}}
		}), testBot, cfg, enq(model.ReasonAutomerge, RuleStatusAutomerge)},
		{"42 status pending", ev(EventStatus, "", func(e *platform.Event) {
			e.Status = &platform.StatusEvent{State: "pending", Branches: []string{"renovate/lodash-4.x"}}
		}), testBot, cfg, ign(RuleStatusOther)},
		{"43 security_advisory, remediate on", ev(EventSecurityAdvisory, "published", func(e *platform.Event) { e.Account, e.InstallationID = "", 0 }),
			testBot, remediate, []want{{platform.ActionRemediateScan, "", RuleSecurityAdvisory}}},
		{"43 security_advisory, remediate off", ev(EventSecurityAdvisory, "published", func(e *platform.Event) { e.Account, e.InstallationID = "", 0 }),
			testBot, cfg, ign(RuleSecurityAdvisoryOff)},
		{"44 issue_comment", ev("issue_comment", "created", nil), testBot, cfg, ign(RuleOtherEvent)},
		{"44 star", ev("star", "created", nil), testBot, cfg, ign(RuleOtherEvent)},
	}
	for _, c := range cases {
		t.Run(c.row, func(t *testing.T) {
			got := summary(Mapper{}.Map(c.e, view, c.bot, c.cfg))
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// TestEventMapActionFields: the action carries the platform repository ID
// and the installation (Spec 4.5.3 Action).
func TestEventMapActionFields(t *testing.T) {
	acts := Mapper{}.Map(ev(EventPush, "", push("refs/heads/main", human, files("go.mod"))), knownView(), testBot, cfgWith(""))
	if len(acts) != 1 || acts[0].RepoID != 5001 || acts[0].Installation != 101 {
		t.Errorf("actions %+v", acts)
	}
	acts = Mapper{}.Map(ev(EventInstallation, "created", func(e *platform.Event) { e.InstallationID = 0 }), platform.RepoView{}, testBot, cfgWith(""))
	if len(acts) != 1 || acts[0].Rule != RuleNoInstallation {
		t.Errorf("installation without id: %+v", acts)
	}
}

// TestEventMapLists: lists A, B and C of Spec 4.5.3 take the report values,
// the admin values and the webhook settings; user values add to the defaults
// (EE-039, EE-040).
func TestEventMapLists(t *testing.T) {
	cfg := cfgWith(platform.PushTriggerConfig)
	cases := []struct {
		name string
		e    platform.Event
		view func(*platform.RepoView)
		cfg  func(*platform.MapConfig)
		want []want
	}{
		{"A: master is a base branch", ev(EventPush, "", push("refs/heads/master", human, files("renovate.json"))), nil, nil,
			enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"A: develop is a base branch", ev(EventPush, "", push("refs/heads/develop", human, files("renovate.json"))), nil, nil,
			enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"A: report base branch", ev(EventPush, "", push("refs/heads/release/1.x", human, files("renovate.json"))),
			func(v *platform.RepoView) { v.BaseBranches = []string{"release/1.x"} }, nil, enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"A: webhook.baseBranches", ev(EventPush, "", push("refs/heads/stable", human, files("renovate.json"))), nil,
			func(c *platform.MapConfig) { c.BaseBranches = []string{"stable"} }, enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"A: not a base branch", ev(EventPush, "", push("refs/heads/stable", human, files("renovate.json"))), nil, nil, ign(RulePushOtherBranch)},
		{"B: report configFileName", ev(EventPush, "", push("refs/heads/main", human, files("config/renovate.json"))),
			func(v *platform.RepoView) { v.ConfigFileName = "config/renovate.json" }, nil, enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"B: admin configFileNames", ev(EventPush, "", push("refs/heads/main", human, files("ci/renovate.json"))), nil,
			func(c *platform.MapConfig) { c.ConfigFileNames = []string{"ci/renovate.json"} }, enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"B: .renovaterc.jsonc", ev(EventPush, "", push("refs/heads/main", human, files(".renovaterc.jsonc"))), nil, nil,
			enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"B: a nested renovate.json is no configuration file", ev(EventPush, "", push("refs/heads/main", human, files("sub/renovate.json"))), nil, nil,
			ign(RulePushOtherPaths)},
		{"C: report package file", ev(EventPush, "", push("refs/heads/main", human, files("deps/custom.lst"))),
			func(v *platform.RepoView) { v.PackageFiles = []string{"deps/custom.lst"} },
			func(c *platform.MapConfig) { c.PushTrigger = platform.PushTriggerPackageFiles }, enq(model.ReasonMainCommit, RulePushPackageFiles)},
		{"C: the entry * of the report is each path", ev(EventPush, "", push("refs/heads/main", human, files("src/main.ts"))),
			func(v *platform.RepoView) { v.PackageFiles = []string{platform.AnyPath} },
			func(c *platform.MapConfig) { c.PushTrigger = platform.PushTriggerPackageFiles }, enq(model.ReasonMainCommit, RulePushPackageFiles)},
		{"C: the entry * in the mode config", ev(EventPush, "", push("refs/heads/main", human, files("src/main.ts"))),
			func(v *platform.RepoView) { v.PackageFiles = []string{platform.AnyPath} },
			func(c *platform.MapConfig) { c.PushTrigger = platform.PushTriggerConfig }, ign(RulePushOtherPaths)},
		{"prefix: webhook.branchPrefixes adds to renovate/", ev(EventPush, "", push("refs/heads/deps/x", human)), nil,
			func(c *platform.MapConfig) { c.BranchPrefixes = []string{"deps/"} }, enq(model.ReasonPRUpdate, RulePushBotBranch)},
		{"prefix: renovate/ stays with user prefixes", ev(EventPush, "", push("refs/heads/renovate/x", human)), nil,
			func(c *platform.MapConfig) { c.BranchPrefixes = []string{"deps/"} }, enq(model.ReasonPRUpdate, RulePushBotBranch)},
		{"prefix: report branch prefix", ev(EventPush, "", push("refs/heads/bot-x", human)),
			func(v *platform.RepoView) { v.BranchPrefix = "bot-" }, nil, enq(model.ReasonPRUpdate, RulePushBotBranch)},
		{"bot branch: automerge branch of the report", ev(EventPush, "", push("refs/heads/upgrade", human)),
			func(v *platform.RepoView) { v.AutomergeBranches = []string{"upgrade"} }, nil, enq(model.ReasonPRUpdate, RulePushBotBranch)},
		{"onboarding: admin onboardingBranch", ev(EventPush, "", push("refs/heads/bot/setup", human)),
			func(v *platform.RepoView) { v.OnboardingBranch = "bot/setup" }, nil, enq(model.ReasonOnboardingUpdate, RulePushOnboarding)},
		{"rebase label: admin rebaseLabel", ev(EventPullRequest, "labeled", pr(human, botA, "renovate/x", "open", func(p *platform.PullRequestEvent) { p.Label = "please-rebase" })),
			func(v *platform.RepoView) { v.RebaseLabel = "please-rebase" }, nil, enq(model.ReasonRebaseRequest, RulePRRebaseLabel)},
		{"rebase label: default label with another admin label", ev(EventPullRequest, "labeled", pr(human, botA, "renovate/x", "open", func(p *platform.PullRequestEvent) { p.Label = "rebase" })),
			func(v *platform.RepoView) { v.RebaseLabel = "please-rebase" }, nil, ign(RulePROther)},
		{"bot match: login without regard to case", ev(EventPush, "", push("refs/heads/renovate/x", platform.Actor{Login: "MY-RENOVATE[BOT]"})), nil, nil,
			ign(RulePushOtherBranch)},
		// Spec 4.5.3 term Bot: with a known bot user ID, the ID decides and
		// the login does not.
		{"bot match: bot login with another ID is not the bot", ev(EventPush, "", push("refs/heads/renovate/x", platform.Actor{Login: testBot.Login, ID: testBot.UserID + 1})), nil, nil,
			enq(model.ReasonPRUpdate, RulePushBotBranch)},
		{"bot match: bot ID with another login is the bot", ev(EventPush, "", push("refs/heads/renovate/x", platform.Actor{Login: "someone-else", ID: testBot.UserID})), nil, nil,
			ign(RulePushOtherBranch)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := knownView()
			if c.view != nil {
				c.view(&v)
			}
			mc := cfg
			if c.cfg != nil {
				c.cfg(&mc)
			}
			got := summary(Mapper{}.Map(c.e, v, testBot, mc))
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// TestEventMapPreRules: the rules of Spec 4.5.7 apply before the table, the
// first rule that matches decides (EE-041, EE-042, U-42, U-11, ADR-026).
func TestEventMapPreRules(t *testing.T) {
	cfg := cfgWith(platform.PushTriggerPackageFiles)
	full := cfg
	full.DisabledReposHandling = platform.DisabledReposFull
	disabled := func(v *platform.RepoView) { v.Status = string(model.RepoStatusDisabled) }
	cases := []struct {
		name string
		e    platform.Event
		view func(*platform.RepoView)
		cfg  platform.MapConfig
		want []want
	}{
		{"no tenant", ev(EventPush, "", func(e *platform.Event) {
			push("refs/heads/main", human, files("go.mod"))(e)
			e.Account = "stranger"
		}), nil, cfg, ign(RuleNoTenant)},
		{"no tenant for an installation event", ev(EventInstallation, "created", func(e *platform.Event) { e.Account = "stranger" }), nil, cfg, ign(RuleNoTenant)},
		{"tenant match without regard to case", ev(EventInstallation, "created", func(e *platform.Event) { e.Account = "ACME" }), nil, cfg, syn(RuleInstallationCreated)},
		{"unknown repository, known installation", ev(EventPush, "", push("refs/heads/main", human, files("go.mod"))),
			func(v *platform.RepoView) { *v = platform.RepoView{} }, cfg, syn(RuleUnknownRepo)},
		{"unknown repository without installation", ev(EventPush, "", func(e *platform.Event) {
			push("refs/heads/main", human, files("go.mod"))(e)
			e.InstallationID = 0
		}), func(v *platform.RepoView) { *v = platform.RepoView{} }, cfg, ign(RuleUnknownRepo)},
		{"organization suspended", ev(EventPush, "", push("refs/heads/main", human, files("go.mod"))),
			func(v *platform.RepoView) { v.OrgSuspended = true }, cfg, ign(RuleOrgSuspended)},
		{"organization suspended, lifecycle row maps", ev(EventRepository, "renamed", nil),
			func(v *platform.RepoView) { v.OrgSuspended = true }, cfg, syn(RuleRepositoryRenamed)},
		{"organization suspended, row 14 keeps only app-sync", ev(EventRepository, "edited", func(e *platform.Event) {
			e.RepoChange = &platform.RepoChangeEvent{DefaultBranchChanged: true}
		}), func(v *platform.RepoView) { v.OrgSuspended = true }, cfg, syn(RuleRepositoryDefaultBranch)},
		{"organization suspended, row 15", ev(EventRepository, "privatized", nil),
			func(v *platform.RepoView) { v.OrgSuspended = true }, cfg, ign(RuleOrgSuspended)},
		{"repository not enabled", ev(EventPullRequest, "synchronize", pr(human, botA, "renovate/x", "open", nil)),
			func(v *platform.RepoView) { v.Enabled = false }, cfg, ign(RuleRepoNotEnabled)},
		{"repository not enabled, unarchived maps", ev(EventRepository, "unarchived", nil),
			func(v *platform.RepoView) { v.Enabled = false }, cfg, syn(RuleRepositoryUnarchived)},
		{"disabled minimal: row 17 maps", ev(EventPush, "", push("refs/heads/main", human, files("renovate.json"))), disabled, cfg,
			enq(model.ReasonRenovateConfigCommit, RulePushConfig)},
		{"disabled minimal: row 18 ignored", ev(EventPush, "", push("refs/heads/main", human, files("go.mod"))), disabled, cfg,
			ign(RuleDisabledMinimal)},
		{"disabled minimal: fail open maps", ev(EventPush, "", push("refs/heads/main", human, platform.Commit{})), disabled, cfg,
			enq(model.ReasonMainCommit, RulePushFailOpen)},
		// Spec 4.5.7 rule 7: a base-branch push without a complete file list
		// maps (fail open), also when a listed commit touches a package file.
		{"disabled minimal: fail open with a package file maps", ev(EventPush, "", push("refs/heads/main", human, files("go.mod"), platform.Commit{})), disabled, cfg,
			enq(model.ReasonMainCommit, RulePushFailOpen)},
		{"disabled minimal: 2048 commits with a package file maps", ev(EventPush, "", push("refs/heads/main", human, slices.Repeat([]platform.Commit{files("go.mod")}, maxPushCommits)...)), disabled, cfg,
			enq(model.ReasonMainCommit, RulePushFailOpen)},
		{"disabled minimal: pr ignored", ev(EventPullRequest, "synchronize", pr(human, botA, "renovate/x", "open", nil)), disabled, cfg,
			ign(RuleDisabledMinimal)},
		{"disabled minimal: lifecycle row 14 maps", ev(EventRepository, "edited", func(e *platform.Event) {
			e.RepoChange = &platform.RepoChangeEvent{DefaultBranchChanged: true}
		}), disabled, cfg, append(syn(RuleRepositoryDefaultBranch), enq(model.ReasonMainCommit, RuleRepositoryDefaultBranch)...)},
		{"disabled minimal is the default", ev(EventPush, "", push("refs/heads/main", human, files("go.mod"))), disabled,
			func() platform.MapConfig { c := cfg; c.DisabledReposHandling = ""; return c }(), ign(RuleDisabledMinimal)},
		{"disabled full: table", ev(EventPush, "", push("refs/heads/main", human, files("go.mod"))), disabled, full,
			enq(model.ReasonMainCommit, RulePushPackageFiles)},
		{"bad name before unknown repository", ev(EventPush, "", func(e *platform.Event) {
			push("refs/heads/main", human, files("go.mod"))(e)
			e.Repo.FullName = "a/../b"
		}), func(v *platform.RepoView) { *v = platform.RepoView{} }, cfg, ign(RuleInvalidRepoName)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := knownView()
			if c.view != nil {
				c.view(&v)
			}
			got := summary(Mapper{}.Map(c.e, v, testBot, c.cfg))
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// TestEventMapReasonPriorities: each reason that the map gives is an EE
// JobReason with the priority of Spec 4.6.
func TestEventMapReasonPriorities(t *testing.T) {
	rows := map[model.Reason]int{
		model.ReasonRebaseRequest: 120, model.ReasonDependencyDashboard: 110, model.ReasonOnboardingUpdate: 100,
		model.ReasonPRUpdate: 90, model.ReasonClosedPRRename: 80, model.ReasonManualPRMerge: 70,
		model.ReasonMainCommit: 40, model.ReasonRenovateConfigCommit: 40, model.ReasonAutomerge: 30, model.ReasonManualPRClose: 20,
	}
	for r, p := range rows {
		if !r.Valid() || r.BasePriority() != p {
			t.Errorf("%s: valid %v, priority %d, want %d", r, r.Valid(), r.BasePriority(), p)
		}
	}
}
