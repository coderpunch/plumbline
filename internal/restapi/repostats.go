package restapi

// The repository reads of M3 (Spec 7.3.5, owner G3) and the repository
// lookup of the repository reads (Spec 7.2).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/model"
)

// repoRow is the repository of a repository read.
type repoRow struct {
	ID           int64
	FullName     string
	Name         string
	Enabled      bool
	Status       model.RepoStatus
	QueueName    string // the effective queue (Spec 3.2 repo_effective_queue)
	InstalledAt  *time.Time
	RemovedAt    *time.Time
	CreatedAt    time.Time
	OrgSuspended bool
	OrgRemoved   bool
}

// repoReadSQL finds a repository by its full name, case-insensitively: the
// row with removed_at IS NULL first, then the newest id (Spec 7.2 rule 6).
// The reads serve a removed repository and a repository of a suspended
// installation (Spec 7.2).
const repoReadSQL = `SELECT r.id, r.full_name, r.name, r.enabled, r.status, eq.queue_name, r.installed_at,
       r.removed_at, r.created_at, o.suspended, o.removed_at IS NOT NULL
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
  JOIN plumbline.repo_effective_queue eq ON eq.repo_id = r.id
 WHERE r.full_name_lower = lower($1)
 ORDER BY (r.removed_at IS NOT NULL), r.id DESC
 LIMIT 1`

// lookupRepoRow returns the repository of the full name, or nil.
func lookupRepoRow(ctx context.Context, q querier, name string) (*repoRow, error) {
	if !isText(name) {
		return nil, nil // no row can have the name (M3 round 3 RPT-02)
	}
	var (
		r      repoRow
		status string
	)
	err := q.QueryRow(ctx, repoReadSQL, name).Scan(&r.ID, &r.FullName, &r.Name, &r.Enabled, &status, &r.QueueName,
		&r.InstalledAt, &r.RemovedAt, &r.CreatedAt, &r.OrgSuspended, &r.OrgRemoved)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.Status = model.RepoStatus(status)
	return &r, nil
}

// MessageRepoNotFound is the message of repo-not-installed on the reads.
const MessageRepoNotFound = "no repository has this name"

func errRepoNotFound() error { return apierr.New(apierr.CodeRepoNotInstalled, MessageRepoNotFound) }

// authorizeRepo runs the first steps of an operation on one repository
// (Spec 8.1 order of the checks): the orgRepo of the escaped path after
// prefix (400 invalid-org-repo, Spec 7.2 rule 5), then the scopes of the
// operation on the repository (403 or rbac-unavailable, Spec 8.4). It
// returns the decoded orgRepo.
func (h *Handler) authorizeRepo(c *call, prefix string) (string, error) {
	orgRepo, _, err := SplitOrgRepo(c.params[0], prefix)
	if err != nil {
		return "", err
	}
	return orgRepo, h.authorizeRepoName(c, orgRepo)
}

// authorizeRepoName checks the scopes of the operation of c on the
// repository orgRepo (Spec 8.4): the step of authorizeRepo after the path,
// and the first step of the service layer on one repository.
func (h *Handler) authorizeRepoName(c *call, orgRepo string) error {
	org, repo := splitOrgRepoName(orgRepo)
	return h.authorize(c, repoRequirement(c, org, repo))
}

// The values of RepositoryStats.state (OA RepositoryState, Spec 7.3.5).
const (
	RepoStateRemoved      = "removed"
	RepoStateOrgSuspended = "org-suspended"
	RepoStateInstalled    = "installed"
)

// RepositoryStats is the OA schema RepositoryStats (OA:L3249-L3284).
type RepositoryStats struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	FullName         string             `json:"fullName"`
	QueueName        string             `json:"queueName"`
	InstalledAt      *Time              `json:"installedAt,omitempty"`
	RemovedAt        *Time              `json:"removedAt,omitempty"`
	State            string             `json:"state"`
	Status           string             `json:"status"`
	PullRequestStats PullRequestSummary `json:"pullRequestStats"`
}

// prCountsSQL counts the pull_request rows of one repository at the
// request (Spec 7.6 "Pull requests": open, merged, closed, ignored, total).
const prCountsSQL = `SELECT count(*) FILTER (WHERE state = 'open'), count(*) FILTER (WHERE state = 'merged'),
       count(*) FILTER (WHERE state = 'closed'), count(*) FILTER (WHERE ignored), count(*)
  FROM plumbline.pull_request WHERE repo_id = $1`

// prCounts are the counters of Spec 7.6 "Pull requests" of one repository.
type prCounts struct{ Open, Merged, Closed, Ignored, Total int64 }

func readPRCounts(ctx context.Context, q querier, repoID int64) (prCounts, error) {
	var n prCounts
	err := q.QueryRow(ctx, prCountsSQL, repoID).Scan(&n.Open, &n.Merged, &n.Closed, &n.Ignored, &n.Total)
	return n, err
}

// repoState is RepositoryStats.state (Spec 7.3.5): removed if removed_at
// has a value, org-suspended if the organization is suspended, else
// installed.
func repoState(r *repoRow) string {
	switch {
	case r.RemovedAt != nil:
		return RepoStateRemoved
	case r.OrgSuspended:
		return RepoStateOrgSuspended
	}
	return RepoStateInstalled
}

// getRepositoryStats is GET /api/v1/repos/{orgRepo} (EE-146, EE-152, Spec
// 7.3.5). orgRepo is the rest of the path (Spec 7.2 rule 3). The API checks
// limit with the common rule; limit has no other effect (U-46).
func (h *Handler) getRepositoryStats(c *call) error {
	orgRepo, err := h.authorizeRepo(c, repoPrefix)
	if err != nil {
		return err
	}
	if _, err := parseLimit(c.r.URL.Query(), DefaultLimit); err != nil {
		return err
	}
	out, err := h.repoStats(c, orgRepo)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// repoStats reads the RepositoryStats of getRepositoryStats after the
// authorization (the core of the REST operation and of the UI; M4 Q-1).
func (h *Handler) repoStats(c *call, orgRepo string) (*RepositoryStats, error) {
	ctx := c.ctx()
	var (
		r *repoRow
		n prCounts
	)
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		if r, err = lookupRepoRow(ctx, tx, orgRepo); err != nil || r == nil {
			return err
		}
		n, err = readPRCounts(ctx, tx, r.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, notFoundOr(c, errRepoNotFound())
	}
	return &RepositoryStats{
		ID: strconv.FormatInt(r.ID, 10), Name: r.Name, FullName: r.FullName, QueueName: r.QueueName,
		InstalledAt: timePtr(r.InstalledAt), RemovedAt: timePtr(r.RemovedAt), State: repoState(r),
		Status:           string(r.Status.EEStatus()),
		PullRequestStats: PullRequestSummary{Merged: n.Merged, Open: n.Open, Ignored: n.Ignored, Total: n.Total},
	}, nil
}

// PullRequestStats is the OA schema PullRequestStats (OA:L3219-L3248),
// mapped from the pull_request columns (Spec 7.6 "Pull requests").
type PullRequestStats struct {
	RepoID      string `json:"repoId"`
	PRNumber    int64  `json:"prNumber"`
	PRTitle     string `json:"prTitle"`
	BranchName  string `json:"branchName"`
	PRCreatedAt *Time  `json:"prCreatedAt,omitempty"`
	CreatedInDB Time   `json:"createdInDb"`
	UpdatedInDB Time   `json:"updatedInDb"`
	State       string `json:"state"`
	Link        string `json:"link"`
}

// pullStates are the values of the filter state of getPullRequests (OA
// PullRequestStateExtended).
var pullStates = []string{"merged", "closed", "open", "all"}

// pullRequestsSQL reads the pull requests of one repository by number,
// highest first. $4 is the keyset of the pages of the UI (the number of the
// last row of the previous page); getPullRequests has no cursor and passes
// NULL.
const pullRequestsSQL = `SELECT number, title, branch, state, pr_created_at, created_in_db, updated_in_db, link
  FROM plumbline.pull_request
 WHERE repo_id = $1 AND ($2::text IS NULL OR state = $2) AND ($4::bigint IS NULL OR number < $4)
 ORDER BY number DESC
 LIMIT $3`

// getPullRequests is GET /api/v1/repos/{orgRepo}/-/pulls (EE-145, EE-153,
// Spec 7.3.5): the bot pull requests by prNumber, highest first; the first
// limit rows, without a cursor; state merged, closed, open or all (no
// filter). An unknown repository gets 404 in strict mode and [] in ee mode
// (Spec 7.2 "Compatibility modes"), for a caller with a scope on every
// name; any other caller gets 403.
func (h *Handler) getPullRequests(c *call) error {
	orgRepo, err := h.authorizeRepo(c, repoPrefix)
	if err != nil {
		return err
	}
	q := c.r.URL.Query()
	limit, err := parseLimit(q, DefaultLimit)
	if err != nil {
		return err
	}
	state, err := parseEnum(q, "state", pullStates, "all")
	if err != nil {
		return err
	}
	out, found, err := h.pullRequests(c, orgRepo, state, nil, limit)
	if err != nil {
		return err
	}
	if !found {
		if err := notFoundOr(c, errRepoNotFound()); c.mode != apierr.ModeEE || errors.Is(err, errForbidden{}) {
			return err
		}
		// ee mode: 200 with [] (OA:L1460, EE-145).
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// pullRequests reads up to limit pull requests of the repository orgRepo
// after the authorization, with the state filter (all: no filter) and the
// keyset before (nil: the first page): the core of getPullRequests and of
// the Pull requests screen of the UI (M4 Q-1, Q-62). found is false when no
// repository has the name.
func (h *Handler) pullRequests(c *call, orgRepo, state string, before *int64, limit int) ([]PullRequestStats, bool, error) {
	var stateArg *string
	if state != "all" {
		stateArg = &state
	}
	ctx := c.ctx()
	var (
		r   *repoRow
		out = []PullRequestStats{}
	)
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		if r, err = lookupRepoRow(ctx, tx, orgRepo); err != nil || r == nil {
			return err
		}
		rows, err := tx.Query(ctx, pullRequestsSQL, r.ID, stateArg, limit, before)
		if err != nil {
			return err
		}
		defer rows.Close()
		repoID := strconv.FormatInt(r.ID, 10)
		for rows.Next() {
			var (
				p                PullRequestStats
				created          *time.Time
				inDB, updatedInD time.Time
			)
			if err := rows.Scan(&p.PRNumber, &p.PRTitle, &p.BranchName, &p.State, &created, &inDB, &updatedInD,
				&p.Link); err != nil {
				return err
			}
			p.RepoID, p.PRCreatedAt, p.CreatedInDB, p.UpdatedInDB = repoID, timePtr(created), Time(inDB), Time(updatedInD)
			out = append(out, p)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, false, err
	}
	return out, r != nil, nil
}

// RenovateDashboard is the OA schema RenovateDashboard (OA:L3523-L3531).
// Every field is optional; an absent value stays absent.
type RenovateDashboard struct {
	Notes   *DashboardNotes                              `json:"notes,omitempty"`
	Deps    map[string]map[string][]DashboardPackageFile `json:"deps,omitempty"`
	Updates *BranchUpdates                               `json:"updates,omitempty"`
}

// DashboardNotes is the OA schema Notes (OA:L3285-L3350).
type DashboardNotes struct {
	RepoProblems         []string `json:"repoProblems,omitempty"`
	WarningMessages      []string `json:"warningMessages,omitempty"`
	WarningAffectedFiles []string `json:"warningAffectedFiles,omitempty"`
}

// BranchUpdates is the OA schema BranchUpdates (OA:L3359-L3405): the 11
// lists of Spec 7.6 "Dashboard model".
type BranchUpdates struct {
	PendingApproval            []DashboardUpdate `json:"pendingApproval,omitempty"`
	AwaitingSchedule           []DashboardUpdate `json:"awaitingSchedule,omitempty"`
	Errored                    []DashboardUpdate `json:"errored,omitempty"`
	PRCreationApprovalRequired []DashboardUpdate `json:"prCreationApprovalRequired,omitempty"`
	EditedOrBlocked            []DashboardUpdate `json:"editedOrBlocked,omitempty"`
	PendingStatusChecks        []DashboardUpdate `json:"pendingStatusChecks,omitempty"`
	IgnoredOrBlocked           []DashboardUpdate `json:"ignoredOrBlocked,omitempty"`
	RateLimited                []DashboardUpdate `json:"rateLimited,omitempty"`
	PendingBranchAutomerge     []DashboardUpdate `json:"pendingBranchAutomerge,omitempty"`
	OtherBranches              []DashboardUpdate `json:"otherBranches,omitempty"`
	Open                       []DashboardUpdate `json:"open,omitempty"`
}

// DashboardUpdate is the OA schema DashboardUpdate (OA:L3406-L3424) with
// the extension field plumblineResult (Spec 7.2). prNo is null without a
// pull request.
type DashboardUpdate struct {
	BranchName                  *string                  `json:"branchName,omitempty"`
	PRTitle                     *string                  `json:"prTitle,omitempty"`
	PRNo                        *int64                   `json:"prNo"`
	DependencyDashboardCategory *string                  `json:"dependencyDashboardCategory,omitempty"`
	Upgrades                    []DashboardBranchUpgrade `json:"upgrades,omitempty"`
	PlumblineResult             *string                  `json:"plumblineResult,omitempty"`
}

// NullableString is a field of type [string, 'null'] in OA that keeps the
// difference between a stored null and an absent field (Spec 7.6
// "Dashboard model": "A field that the report does not have is absent";
// the ingest stores null for such a field, ingest/dashboard.Null): absent
// stays absent (omitzero), null stays null, a string stays the string.
type NullableString struct {
	Set  bool // the field is present, as a string or as null
	Null bool
	V    string
}

// IsZero reports an absent field (encoding/json omitzero).
func (s NullableString) IsZero() bool { return !s.Set }

// MarshalJSON implements json.Marshaler.
func (s NullableString) MarshalJSON() ([]byte, error) {
	if s.Null || !s.Set {
		return []byte("null"), nil
	}
	return json.Marshal(s.V)
}

// UnmarshalJSON implements json.Unmarshaler: null or a string; any other
// JSON type is an error, as for *string.
func (s *NullableString) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*s = NullableString{Set: true, Null: true}
		return nil
	}
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*s = NullableString{Set: true, V: v}
	return nil
}

// DashboardBranchUpgrade is the OA schema DashboardBranchUpgrade
// (OA:L3425-L3445); currentValue is [string, 'null'].
type DashboardBranchUpgrade struct {
	DepName       *string                  `json:"depName,omitempty"`
	PackageName   *string                  `json:"packageName,omitempty"`
	CurrentValue  NullableString           `json:"currentValue,omitzero"`
	CurrentDigest *string                  `json:"currentDigest,omitempty"`
	LockedVersion *string                  `json:"lockedVersion,omitempty"`
	SkipReason    *string                  `json:"skipReason,omitempty"`
	Updates       []DashboardUpgradeUpdate `json:"updates,omitempty"`
}

// DashboardDependency is the OA schema DashboardDependency (OA:L3446-L3478);
// sourceUrl and currentValue are [string, 'null'].
type DashboardDependency struct {
	Datasource          *string                  `json:"datasource,omitempty"`
	SourceURL           NullableString           `json:"sourceUrl,omitzero"`
	DepName             *string                  `json:"depName,omitempty"`
	PackageName         *string                  `json:"packageName,omitempty"`
	CurrentValue        NullableString           `json:"currentValue,omitzero"`
	CurrentDigest       *string                  `json:"currentDigest,omitempty"`
	LockedVersion       *string                  `json:"lockedVersion,omitempty"`
	SkipReason          *string                  `json:"skipReason,omitempty"`
	DeprecationMessage  *string                  `json:"deprecationMessage,omitempty"`
	IsAbandoned         *bool                    `json:"isAbandoned,omitempty"`
	MostRecentTimestamp *string                  `json:"mostRecentTimestamp,omitempty"`
	Updates             []DashboardUpgradeUpdate `json:"updates,omitempty"`
}

// DashboardUpgradeUpdate is the OA schema DashboardUpgradeUpdate
// (OA:L3493-L3502).
type DashboardUpgradeUpdate struct {
	NewValue   *string `json:"newValue,omitempty"`
	NewVersion *string `json:"newVersion,omitempty"`
	UpdateType *string `json:"updateType,omitempty"`
}

// DashboardPackageFile is the OA schema DashboardPackageFile
// (OA:L3503-L3511).
type DashboardPackageFile struct {
	PackageFile *string               `json:"packageFile,omitempty"`
	Deps        []DashboardDependency `json:"deps,omitempty"`
}

// renovateUpdateTypes is the OA enum RenovateUpdateType (OA:L3479-L3492).
var renovateUpdateTypes = []string{"major", "minor", "patch", "pin", "digest", "pinDigest", "lockFileMaintenance",
	"lockfileUpdate", "rollback", "bump", "replacement"}

// valid reports whether each updateType of the dashboard is a value of the
// OA enum RenovateUpdateType: the one check of the shape that the JSON
// types do not make.
func (d *RenovateDashboard) valid() bool {
	ok := func(us []DashboardUpgradeUpdate) bool {
		for _, u := range us {
			if u.UpdateType != nil && !slices.Contains(renovateUpdateTypes, *u.UpdateType) {
				return false
			}
		}
		return true
	}
	if d.Updates != nil {
		for _, list := range [][]DashboardUpdate{d.Updates.PendingApproval, d.Updates.AwaitingSchedule,
			d.Updates.Errored, d.Updates.PRCreationApprovalRequired, d.Updates.EditedOrBlocked,
			d.Updates.PendingStatusChecks, d.Updates.IgnoredOrBlocked, d.Updates.RateLimited,
			d.Updates.PendingBranchAutomerge, d.Updates.OtherBranches, d.Updates.Open} {
			for _, u := range list {
				for _, g := range u.Upgrades {
					if !ok(g.Updates) {
						return false
					}
				}
			}
		}
	}
	for _, managers := range d.Deps {
		for _, files := range managers {
			for _, f := range files {
				for _, dep := range f.Deps {
					if !ok(dep.Updates) {
						return false
					}
				}
			}
		}
	}
	return true
}

// getRepositoryDashboard is GET /api/v1/repos/{orgRepo}/-/dashboard (EE-147,
// EE-154, Spec 7.3.5): RenovateDashboard from the last report of the
// repository. The API decodes the stored value into the typed schema; a
// repository without a report, and a stored dashboard that does not have
// the shape of the schema (with a warning in the log), get 200 with {}.
// An unknown repository gets 404 for a caller with a scope on every name,
// else 403.
func (h *Handler) getRepositoryDashboard(c *call) error {
	orgRepo, err := h.authorizeRepo(c, repoPrefix)
	if err != nil {
		return err
	}
	d, err := h.dashboard(c, orgRepo)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, d)
	return nil
}

// dashboard reads the RenovateDashboard of getRepositoryDashboard after the
// authorization (the core of the REST operation and of the Dependency
// Dashboard screen; M4 Q-1).
func (h *Handler) dashboard(c *call, orgRepo string) (*RenovateDashboard, error) {
	ctx := c.ctx()
	var (
		r   *repoRow
		raw []byte
	)
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		if r, err = lookupRepoRow(ctx, tx, orgRepo); err != nil || r == nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT dashboard FROM plumbline.repo_report WHERE repo_id = $1`, r.ID).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, notFoundOr(c, errRepoNotFound())
	}
	var d RenovateDashboard
	if !h.decodeStored(c, "repo_report.dashboard", raw, &d, d.valid) {
		d = RenovateDashboard{}
	}
	return &d, nil
}
