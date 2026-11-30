package github

import (
	"slices"
	"strings"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/platform"
)

// Mapper is the GitHub EventMapper of plumbline-api, task inbox-map
// (Spec 4.5.2). Map is a pure function: no I/O and no clock. It ports
// MapToJobs of prototype:internal/hook/hook.go:L304-L461 with the changes of
// Spec 4.5.9: the results are EE reasons (Spec 4.6), lifecycle events go
// through App Sync, and the bot guard of Spec 4.5.6 applies.
type Mapper struct{}

var _ platform.EventMapper = Mapper{}

// Rules of the map: the value of Action.Rule. A rule of a row of the table of
// Spec 4.5.4 names its row; the comment gives the row number.
const (
	// Rules of Spec 4.5.7 and Spec 4.5.2 step 2, before the table.
	RuleNoTenant        = model.InboxErrorNoTenant // ADR-026
	RuleInvalidRepoName = "invalid-repo-name"      // Spec 4.5.2 step 2
	RuleUnknownRepo     = "unknown-repo"           // repository not in the database
	RuleOrgSuspended    = "org-suspended"          // U-11
	RuleRepoNotEnabled  = "repo-not-enabled"       // U-42
	RuleDisabledMinimal = "disabled-minimal"       // EE-041
	RuleNoInstallation  = "no-installation"        // a lifecycle event without installation.id
	RuleBotSender       = "bot-sender"             // bot loop guard, Spec 4.5.6

	RulePing                       = "ping"                         // 1
	RuleInstallationCreated        = "installation-created"         // 2
	RuleInstallationDeleted        = "installation-deleted"         // 3
	RuleInstallationSuspend        = "installation-suspend"         // 4
	RuleInstallationUnsuspend      = "installation-unsuspend"       // 5
	RuleInstallationNewPermissions = "installation-new-permissions" // 6
	RuleInstallationOther          = "installation-other"           // installation, other actions (no row)
	RuleInstallationReposAdded     = "installation-repos-added"     // 7
	RuleInstallationReposRemoved   = "installation-repos-removed"   // 8
	RuleInstallationReposOther     = "installation-repos-other"     // installation_repositories, other actions (no row)
	RuleRepositoryCreated          = "repository-created"           // 9
	RuleRepositoryRenamed          = "repository-renamed"           // 10
	RuleRepositoryUnarchived       = "repository-unarchived"        // 11
	RuleRepositoryArchived         = "repository-archived"          // 12
	RuleRepositoryDeleted          = "repository-deleted"           // 13
	RuleRepositoryDefaultBranch    = "repository-default-branch"    // 14
	RuleRepositoryOther            = "repository-other"             // 15
	RulePushTagOrDelete            = "push-tag-or-delete"           // 16
	RulePushConfig                 = "push-config"                  // 17
	RulePushPackageFiles           = "push-package-files"           // 18
	RulePushFailOpen               = "push-fail-open"               // 19
	RulePushAny                    = "push-any"                     // 20, mode any
	RulePushOtherPaths             = "push-other-paths"             // 20
	RulePushOnboarding             = "push-onboarding"              // 21
	RulePushBotBranch              = "push-bot-branch"              // 22
	RulePushOtherBranch            = "push-other-branch"            // 23
	RulePRManualMerge              = "pr-manual-merge"              // 24
	RulePRAutomerge                = "pr-automerge"                 // 25
	RulePRManualClose              = "pr-manual-close"              // 26
	RulePRBotClose                 = "pr-bot-close"                 // 27
	RulePROnboardingEdit           = "pr-onboarding-edit"           // 28
	RulePRCheckbox                 = "pr-checkbox"                  // 29
	RulePRClosedRename             = "pr-closed-rename"             // 30
	RulePREdit                     = "pr-edit"                      // 31
	RulePRUpdate                   = "pr-update"                    // 32
	RulePRRebaseLabel              = "pr-rebase-label"              // 33
	RulePRNotBot                   = "pr-not-bot"                   // 34
	RulePROther                    = "pr-other"                     // 35
	RuleIssueDashboard             = "issue-dashboard"              // 36
	RuleIssueOther                 = "issue-other"                  // 37
	RuleCheckSuiteAutomerge        = "check-suite-automerge"        // 38
	RuleCheckSuiteOther            = "check-suite-other"            // 39
	RuleCheckRun                   = "check-run"                    // 40
	RuleStatusAutomerge            = "status-automerge"             // 41
	RuleStatusOther                = "status-other"                 // 42
	RuleSecurityAdvisory           = "security-advisory"            // 43
	RuleSecurityAdvisoryOff        = "security-advisory-off"        // 43 with the remediate scheduler off
	RuleOtherEvent                 = "other-event"                  // 44
)

// mapInput holds one call of Map with the effective lists of Spec 4.5.3.
type mapInput struct {
	e        platform.Event
	view     platform.RepoView
	bot      platform.Bot
	cfg      platform.MapConfig
	prefixes []string // branch prefixes: renovate/, webhook.branchPrefixes, the report prefix
}

// normalize fills the defaults of the mode fields and the fixed members of
// the lists (Spec 4.5.3, Spec 4.5.4 settings table). User values add to the
// defaults; they do not replace them (EE-039, EE-040).
func normalize(cfg platform.MapConfig) platform.MapConfig {
	if cfg.PushTrigger == "" {
		cfg.PushTrigger = platform.PushTriggerPackageFiles
	}
	if cfg.CheckTrigger == "" {
		cfg.CheckTrigger = platform.CheckTriggerRenovateBranches
	}
	if cfg.DisabledReposHandling == "" {
		cfg.DisabledReposHandling = platform.DisabledReposMinimal
	}
	cfg.BaseBranches = unionNonEmpty(platform.DefaultBaseBranches, cfg.BaseBranches)
	cfg.BranchPrefixes = unionNonEmpty([]string{platform.DefaultBranchPrefix}, cfg.BranchPrefixes)
	return cfg
}

// Map applies the rules of Spec 4.5.7 and then the first row of the table of
// Spec 4.5.4 that matches. It always returns at least one action: work, or
// one ActionIgnore whose Rule names the reason.
func (Mapper) Map(e platform.Event, view platform.RepoView, bot platform.Bot, cfg platform.MapConfig) []platform.Action {
	cfg = normalize(cfg)
	in := &mapInput{e: e, view: view, bot: bot, cfg: cfg,
		prefixes: unionNonEmpty(cfg.BranchPrefixes, []string{view.BranchPrefix})}

	// Spec 4.5.7 rule 1: an account in no tenants[].orgs list (ADR-026).
	if e.Account != "" && !containsFold(cfg.TenantOrgs, e.Account) {
		return in.ignore(RuleNoTenant)
	}
	// Spec 4.5.7 rule 2: an event without a repository goes to the table.
	if e.Repo == nil {
		acts, _ := in.table()
		return acts
	}
	// Spec 4.5.2 step 2: a bad name gives an ActionIgnore.
	if !ValidRepoName(e.Repo.FullName) {
		return in.ignore(RuleInvalidRepoName)
	}
	// Spec 4.5.7 rules 3 and 4.
	//
	// Design choice: RepoView has no field for a known installation. Map
	// returns the app-sync of rule 3 for each unknown repository with an
	// installation ID; the inbox worker runs it only if the installation is
	// in the database, else it ignores the delivery (rule 4, U-42).
	if !view.Known {
		if e.InstallationID == 0 {
			return in.ignore(RuleUnknownRepo)
		}
		return []platform.Action{{Kind: platform.ActionSync, Installation: e.InstallationID, RepoID: e.Repo.PlatformID, Rule: RuleUnknownRepo}}
	}
	acts, row := in.table()
	lifecycle := row >= 2 && row <= 15
	switch {
	case view.OrgSuspended: // Spec 4.5.7 rule 5 (U-11)
		if lifecycle {
			return in.syncOnly(acts, RuleOrgSuspended)
		}
		return in.ignore(RuleOrgSuspended)
	case !view.Enabled: // Spec 4.5.7 rule 6 (U-42)
		if lifecycle {
			return in.syncOnly(acts, RuleRepoNotEnabled)
		}
		return in.ignore(RuleRepoNotEnabled)
	case view.Status == string(model.RepoStatusDisabled) && cfg.DisabledReposHandling == platform.DisabledReposMinimal:
		// Spec 4.5.7 rule 7 (EE-041): rows 2 to 15, row 17 and the fail-open row 19.
		if lifecycle || row == 17 || row == 19 {
			return acts
		}
		// Spec 4.5.7 rule 7: each base-branch push without a complete file
		// list maps (fail open), also when row 18 matched before row 19.
		if row == 18 && incompleteFileLists(e.Push.Commits) {
			return in.enqueue(model.ReasonMainCommit, RulePushFailOpen)
		}
		return in.ignore(RuleDisabledMinimal)
	}
	return acts
}

// syncOnly keeps the app-sync actions of a lifecycle row for a repository
// that gets no job.
//
// Design choice: Spec 4.5.7 maps rows 2 to 15 for a suspended organization
// and a repository that is not enabled. Only their App Sync part runs; the
// main-commit of row 14 is dropped, because such a repository gets no job.
func (in *mapInput) syncOnly(acts []platform.Action, rule string) []platform.Action {
	var out []platform.Action
	for _, a := range acts {
		if a.Kind == platform.ActionSync {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		return in.ignore(rule)
	}
	return out
}

func (in *mapInput) repoID() int64 {
	if in.e.Repo == nil {
		return 0
	}
	return in.e.Repo.PlatformID
}

func (in *mapInput) ignore(rule string) []platform.Action {
	return []platform.Action{{Kind: platform.ActionIgnore, RepoID: in.repoID(), Installation: in.e.InstallationID, Rule: rule}}
}

func (in *mapInput) enqueue(reason model.Reason, rule string) []platform.Action {
	return []platform.Action{{Kind: platform.ActionEnqueue, RepoID: in.repoID(), Reason: string(reason), Installation: in.e.InstallationID, Rule: rule}}
}

func (in *mapInput) sync(rule string) []platform.Action {
	if in.e.InstallationID == 0 {
		return in.ignore(RuleNoInstallation)
	}
	return []platform.Action{{Kind: platform.ActionSync, RepoID: in.repoID(), Installation: in.e.InstallationID, Rule: rule}}
}

// isBot matches an actor with the bot (Spec 4.5.3 term Bot;
// prototype:internal/hook/hook.go:L226-L240): with a known bot user ID the
// ID alone decides; without one, the login decides without regard to case.
// An unknown bot ID (0) never matches an actor without an ID.
//
// Design choice: an actor without an ID (0) in an event with a known bot
// ID falls back to the login, since there is no ID to compare.
func (in *mapInput) isBot(a platform.Actor) bool {
	if in.bot.UserID != 0 && a.ID != 0 {
		return a.ID == in.bot.UserID
	}
	return in.bot.Login != "" && a.Login != "" && strings.EqualFold(a.Login, in.bot.Login)
}

// botKnown reports whether the bot identity is known (Spec 4.5.6).
func (in *mapInput) botKnown() bool { return in.bot.UserID != 0 || in.bot.Login != "" }

// isBaseBranch is list A of Spec 4.5.3.
func (in *mapInput) isBaseBranch(b string) bool {
	if b == "" {
		return false
	}
	return (in.e.Repo != nil && b == in.e.Repo.DefaultBranch) ||
		slices.Contains(in.view.BaseBranches, b) || slices.Contains(in.cfg.BaseBranches, b)
}

// isBotBranch is the term "Bot branch" of Spec 4.5.3.
func (in *mapInput) isBotBranch(b string) bool {
	return hasAnyPrefix(b, in.prefixes) || (b != "" && slices.Contains(in.view.AutomergeBranches, b))
}

func (in *mapInput) onboardingBranch() string {
	if in.view.OnboardingBranch != "" {
		return in.view.OnboardingBranch
	}
	return platform.DefaultOnboardingBranch
}

func (in *mapInput) rebaseLabel() string {
	if in.view.RebaseLabel != "" {
		return in.view.RebaseLabel
	}
	return platform.DefaultRebaseLabel
}

// isConfigFile is list B of Spec 4.5.3: exact paths from the repository root.
func (in *mapInput) isConfigFile(f string) bool {
	return slices.Contains(ConfigFileNames, f) ||
		(in.view.ConfigFileName != "" && f == in.view.ConfigFileName) ||
		slices.Contains(in.cfg.ConfigFileNames, f)
}

// isPackageFile is list C of Spec 4.5.3.
func (in *mapInput) isPackageFile(f string) bool {
	return slices.Contains(in.view.PackageFiles, f) ||
		matchesAny(PackageFilePatterns, f) || matchesAny(in.cfg.PushExtraPatterns, f)
}

// table applies the rows of Spec 4.5.4 and returns the actions and the row
// number; 0 is a result outside the rows (the bot guard and the actions
// that the table does not list).
func (in *mapInput) table() ([]platform.Action, int) {
	switch in.e.Name {
	case EventPing:
		return in.ignore(RulePing), 1
	case EventInstallation:
		return in.installation()
	case EventInstallationRepositories:
		switch in.e.Action {
		case "added":
			return in.sync(RuleInstallationReposAdded), 7
		case "removed":
			return in.sync(RuleInstallationReposRemoved), 8
		}
		return in.ignore(RuleInstallationReposOther), 0
	case EventRepository:
		return in.repository()
	case EventPush:
		return in.push()
	case EventPullRequest:
		return in.pullRequest()
	case EventIssues:
		return in.issues()
	case EventCheckSuite:
		cs := in.e.CheckSuite
		if in.cfg.CheckTrigger == platform.CheckTriggerRenovateBranches && in.e.Action == "completed" && cs != nil &&
			passingConclusions[cs.Conclusion] && slices.Contains(in.view.AutomergeBranches, cs.HeadBranch) {
			return in.enqueue(model.ReasonAutomerge, RuleCheckSuiteAutomerge), 38
		}
		return in.ignore(RuleCheckSuiteOther), 39
	case EventCheckRun:
		return in.ignore(RuleCheckRun), 40
	case EventStatus:
		st := in.e.Status
		if in.cfg.CheckTrigger == platform.CheckTriggerRenovateBranches && st != nil && st.State == "success" {
			for _, b := range st.Branches {
				if slices.Contains(in.view.AutomergeBranches, b) {
					return in.enqueue(model.ReasonAutomerge, RuleStatusAutomerge), 41
				}
			}
		}
		return in.ignore(RuleStatusOther), 42
	case EventSecurityAdvisory:
		if in.cfg.RemediateEnabled {
			return []platform.Action{{Kind: platform.ActionRemediateScan, Installation: in.e.InstallationID, Rule: RuleSecurityAdvisory}}, 43
		}
		return in.ignore(RuleSecurityAdvisoryOff), 43
	}
	return in.ignore(RuleOtherEvent), 44
}

// installationRows are rows 2 to 6 of Spec 4.5.4.
var installationRows = map[string]struct {
	rule string
	row  int
}{
	"created":                  {RuleInstallationCreated, 2},
	"deleted":                  {RuleInstallationDeleted, 3},
	"suspend":                  {RuleInstallationSuspend, 4},
	"unsuspend":                {RuleInstallationUnsuspend, 5},
	"new_permissions_accepted": {RuleInstallationNewPermissions, 6},
}

func (in *mapInput) installation() ([]platform.Action, int) {
	r, ok := installationRows[in.e.Action]
	if !ok {
		return in.ignore(RuleInstallationOther), 0
	}
	return in.sync(r.rule), r.row
}

// repositoryRows are rows 9 to 13 of Spec 4.5.4.
var repositoryRows = map[string]struct {
	rule string
	row  int
}{
	"created":     {RuleRepositoryCreated, 9},
	"renamed":     {RuleRepositoryRenamed, 10},
	"transferred": {RuleRepositoryRenamed, 10},
	"unarchived":  {RuleRepositoryUnarchived, 11},
	"archived":    {RuleRepositoryArchived, 12},
	"deleted":     {RuleRepositoryDeleted, 13},
}

func (in *mapInput) repository() ([]platform.Action, int) {
	if r, ok := repositoryRows[in.e.Action]; ok {
		return in.sync(r.rule), r.row
	}
	if in.e.Action == "edited" && in.e.RepoChange != nil && in.e.RepoChange.DefaultBranchChanged {
		acts := in.sync(RuleRepositoryDefaultBranch)
		if acts[0].Kind == platform.ActionSync {
			acts = append(acts, in.enqueue(model.ReasonMainCommit, RuleRepositoryDefaultBranch)...)
		}
		return acts, 14
	}
	return in.ignore(RuleRepositoryOther), 15
}

// push applies rows 16 to 23 of Spec 4.5.4 (prototype:internal/hook/hook.go:L353-L379).
func (in *mapInput) push() ([]platform.Action, int) {
	p := in.e.Push
	if p == nil {
		return in.ignore(RulePushTagOrDelete), 16
	}
	branch, isBranch := strings.CutPrefix(p.Ref, "refs/heads/")
	if !isBranch || p.Deleted {
		return in.ignore(RulePushTagOrDelete), 16
	}
	if in.isBaseBranch(branch) {
		if touches(p.Commits, in.isConfigFile) {
			return in.enqueue(model.ReasonRenovateConfigCommit, RulePushConfig), 17
		}
		if in.cfg.PushTrigger != platform.PushTriggerConfig && touches(p.Commits, in.isPackageFile) {
			return in.enqueue(model.ReasonMainCommit, RulePushPackageFiles), 18
		}
		if incompleteFileLists(p.Commits) {
			return in.enqueue(model.ReasonMainCommit, RulePushFailOpen), 19
		}
		if in.cfg.PushTrigger == platform.PushTriggerAny {
			return in.enqueue(model.ReasonMainCommit, RulePushAny), 20
		}
		return in.ignore(RulePushOtherPaths), 20
	}
	// Spec 4.5.6: a bot push to a branch that is not a base branch, and each
	// push to a bot branch without a known bot identity, is ignored (fail closed).
	if in.botKnown() && !in.isBot(in.e.Sender) {
		if branch == in.onboardingBranch() {
			return in.enqueue(model.ReasonOnboardingUpdate, RulePushOnboarding), 21
		}
		if in.isBotBranch(branch) {
			return in.enqueue(model.ReasonPRUpdate, RulePushBotBranch), 22
		}
	}
	return in.ignore(RulePushOtherBranch), 23
}

// incompleteFileLists is the fail-open condition of row 19: 2048 commits or
// more, or a commit without file lists (Spec 4.5.4 note on row 19, ADR-021).
func incompleteFileLists(commits []platform.Commit) bool {
	if len(commits) >= maxPushCommits {
		return true
	}
	for _, c := range commits {
		if !c.HasFileLists {
			return true
		}
	}
	return false
}

func touches(commits []platform.Commit, pred func(string) bool) bool {
	for _, c := range commits {
		for _, files := range [][]string{c.Added, c.Modified, c.Removed} {
			if slices.ContainsFunc(files, pred) {
				return true
			}
		}
	}
	return false
}

// pullRequest applies rows 24 to 35 of Spec 4.5.4 and the bot guard of
// Spec 4.5.6: a pull request event of the bot is ignored, except a merged
// closed (row 25).
func (in *mapInput) pullRequest() ([]platform.Action, int) {
	pr := in.e.PullRequest
	if pr == nil {
		return in.ignore(RulePROther), 35
	}
	fromBot := in.isBot(in.e.Sender)
	botPR := in.isBot(pr.Author) || in.isBotBranch(pr.HeadRef)
	switch in.e.Action {
	case "closed":
		switch {
		case pr.Merged && fromBot:
			return in.enqueue(model.ReasonAutomerge, RulePRAutomerge), 25
		case fromBot:
			return in.ignore(RulePRBotClose), 27
		case !botPR:
			return in.ignore(RulePRNotBot), 34
		case pr.Merged:
			return in.enqueue(model.ReasonManualPRMerge, RulePRManualMerge), 24
		}
		return in.enqueue(model.ReasonManualPRClose, RulePRManualClose), 26
	case "edited":
		if fromBot {
			return in.ignore(RuleBotSender), 0
		}
		if pr.HeadRef != "" && pr.HeadRef == in.onboardingBranch() {
			return in.enqueue(model.ReasonOnboardingUpdate, RulePROnboardingEdit), 28
		}
		if !botPR {
			return in.ignore(RulePRNotBot), 34
		}
		open := pr.State == "open"
		switch {
		case open && checkboxChange(pr.Body, pr.BodyFrom, PRMarkers):
			return in.enqueue(model.ReasonRebaseRequest, RulePRCheckbox), 29
		case pr.State == "closed" && pr.TitleChanged:
			return in.enqueue(model.ReasonClosedPRRename, RulePRClosedRename), 30
		case open:
			return in.enqueue(model.ReasonPRUpdate, RulePREdit), 31
		}
		return in.ignore(RulePROther), 35
	case "synchronize", "reopened", "ready_for_review":
		if fromBot {
			return in.ignore(RuleBotSender), 0
		}
		if !botPR {
			return in.ignore(RulePRNotBot), 34
		}
		return in.enqueue(model.ReasonPRUpdate, RulePRUpdate), 32
	case "labeled":
		if fromBot {
			return in.ignore(RuleBotSender), 0
		}
		if !botPR {
			return in.ignore(RulePRNotBot), 34
		}
		if pr.Label == in.rebaseLabel() {
			return in.enqueue(model.ReasonRebaseRequest, RulePRRebaseLabel), 33
		}
		return in.ignore(RulePROther), 35
	}
	if !botPR {
		return in.ignore(RulePRNotBot), 34
	}
	return in.ignore(RulePROther), 35
}

// issues applies rows 36 and 37 of Spec 4.5.4. An issue event of the bot is
// ignored (Spec 4.5.6).
func (in *mapInput) issues() ([]platform.Action, int) {
	is := in.e.Issue
	if is == nil || in.e.Action != "edited" || in.isBot(in.e.Sender) {
		return in.ignore(RuleIssueOther), 37
	}
	dashboard := in.view.DashboardIssue != 0 && is.Number == in.view.DashboardIssue
	botIssue := in.isBot(is.Author) && hasMarker(is.Body, IssueMarkers)
	if (dashboard || botIssue) && checkboxChange(is.Body, is.BodyFrom, IssueMarkers) {
		return in.enqueue(model.ReasonDependencyDashboard, RuleIssueDashboard), 36
	}
	return in.ignore(RuleIssueOther), 37
}

func containsFold(list []string, v string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.EqualFold(s, v) })
}
