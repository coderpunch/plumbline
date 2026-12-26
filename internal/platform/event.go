package platform

import "time"

// The Go types of the map (Spec 4.5.3), verbatim.

// RepoView is the read-only data of one repository for the map.
// The report columns are those of the last report (Section 3.2).
type RepoView struct {
	Known             bool
	Enabled           bool     // repo.enabled
	OrgSuspended      bool     // org.suspended
	Status            string   // repo.status; "new" if no job finished (U-07)
	BaseBranches      []string // repo.effective_base_branches
	BranchPrefix      string   // repo.effective_branch_prefix; "" if not known
	AutomergeBranches []string // repo_report.automerge_branches
	PackageFiles      []string // repo.package_files
	ConfigFileName    string   // repo.config_file_name
	DashboardIssue    int      // repo.dashboard_issue; 0 if not known
	OnboardingBranch  string   // admin onboardingBranch; default "renovate/configure"
	RebaseLabel       string   // admin rebaseLabel; default "rebase"
}

type MapConfig struct {
	BaseBranches          []string // "master", "main", "develop" + webhook.baseBranches
	BranchPrefixes        []string // "renovate/" + webhook.branchPrefixes
	ConfigFileNames       []string
	PushTrigger           string // "config", "package-files" (default), "any"
	PushExtraPatterns     []string
	CheckTrigger          string // "renovate-branches" (default), "off"
	DisabledReposHandling string // "minimal" (default), "full"
	RemediateEnabled      bool
	TenantOrgs            []string // all tenants[].orgs values (Section 4.5.7, rule no-tenant)
}

// Values of the MapConfig mode fields (Spec 4.5.4 settings table, Spec 4.5.9).
const (
	PushTriggerConfig       = "config"
	PushTriggerPackageFiles = "package-files" // default
	PushTriggerAny          = "any"

	CheckTriggerRenovateBranches = "renovate-branches" // default
	CheckTriggerOff              = "off"

	DisabledReposMinimal = "minimal" // default (EE-041)
	DisabledReposFull    = "full"
)

// Defaults of the map data (Spec 4.5.3 terms; renovate/lib/config/options/index.ts).
const (
	DefaultOnboardingBranch = "renovate/configure"
	DefaultRebaseLabel      = "rebase"
	DefaultBranchPrefix     = "renovate/"
)

// AnyPath is the entry of RepoView.PackageFiles that stands for each path
// (Spec 4.5.3 list C). Design decision, ADR-040: the ingest stores it for a
// report with more package files than it keeps (Spec 7.6 "Ingest steps"), so
// that each push starts a run. An older list would hide the pushes to the
// new package files.
const AnyPath = "*"

// DefaultBaseBranches are the fixed members of the base-branch set (Spec 4.5.3 list A, EE-039).
var DefaultBaseBranches = []string{"master", "main", "develop"}

type ActionKind int

const (
	ActionEnqueue       ActionKind = iota + 1 // enqueue RepoID with Reason
	ActionSync                                // app-sync task for Installation
	ActionRemediateScan                       // remediate-scan task (Section 4.11)
	ActionIgnore                              // no work; Rule names the reason
)

// String returns a short name of the kind for logs and test failures.
func (k ActionKind) String() string {
	switch k {
	case ActionEnqueue:
		return "enqueue"
	case ActionSync:
		return "sync"
	case ActionRemediateScan:
		return "remediate-scan"
	case ActionIgnore:
		return "ignore"
	}
	return "unknown"
}

type Action struct {
	Kind         ActionKind
	RepoID       int64  // platform repository ID
	Reason       string // EE JobReason
	Installation int64
	Rule         string // row of the event map, for example "push-config"
}

// Event holds the fields of one delivery that Map reads.
type Event struct {
	Name           string // X-GitHub-Event
	Action         string
	DeliveryID     string
	InstallationID int64
	Account        string // installation.account.login, else repository.owner.login; "" if absent
	Sender         Actor
	Repo           *RepoRef          // nil for installation, installation_repositories, ping, security_advisory
	Push           *PushEvent        // push
	PullRequest    *PullRequestEvent // pull_request
	Issue          *IssueEvent       // issues
	CheckSuite     *CheckSuiteEvent  // check_suite
	Status         *StatusEvent      // status
	RepoChange     *RepoChangeEvent  // repository
}

type Actor struct {
	Login string
	ID    int64 // 0 if the payload has no ID
}

type RepoRef struct {
	PlatformID    int64 // repository.id
	FullName      string
	DefaultBranch string
}

type PushEvent struct {
	Ref     string // "refs/heads/<branch>" or a tag ref
	After   string // SHA of the head commit after the push (suspect push rule, Section 4.5.2)
	Deleted bool
	Commits []Commit // at most 2048 in one payload
	// FilesDropped is true if the file lists are above a limit. Commits is
	// then one commit without file lists.
	FilesDropped bool
}

type Commit struct {
	Added, Modified, Removed []string
	HasFileLists             bool // the payload has added, modified or removed
}

type PullRequestEvent struct {
	Number       int
	Author       Actor  // pull_request.user
	HeadRef      string // pull_request.head.ref
	State        string // "open" or "closed"
	Merged       bool
	MergeCommit  string // pull_request.merge_commit_sha; "" if not merged
	Body         string
	BodyFrom     *string   // changes.body.from; nil if the body did not change
	TitleChanged bool      // changes.title is present
	Label        string    // label.name of a labeled action
	Title        string    // pull_request.title
	URL          string    // pull_request.html_url
	CreatedAt    time.Time // pull_request.created_at
	UpdatedAt    time.Time // pull_request.updated_at; orders two deliveries (Design choice: M3 Q-63)
	// MergedAt is pull_request.merged_at, the mergedAt of the event
	// pr.merged (Spec 7.9 row layout; Design choice: M5 Q-44); nil if not
	// merged. The GitHub mapper (group G5) sets it.
	MergedAt *time.Time
}

type IssueEvent struct {
	Number   int
	Author   Actor
	Body     string
	BodyFrom *string // changes.body.from
}

type CheckSuiteEvent struct{ HeadBranch, Conclusion string }

type StatusEvent struct {
	State    string
	Branches []string // branches[].name, at most 10
}

type RepoChangeEvent struct{ DefaultBranchChanged bool }
