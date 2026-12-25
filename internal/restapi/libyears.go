package restapi

// The LibYears operations of M3 (Spec 7.3.5, Spec 7.6 "LibYears", owner G3).

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// LibYears is the OA schema LibYears (OA:L2892-L2905).
type LibYears struct {
	Total    float64            `json:"total"`
	Managers map[string]float64 `json:"managers"`
}

// DependencyStatus is the OA schema DependencyStatus (OA:L2906-L2917).
type DependencyStatus struct {
	Outdated int64 `json:"outdated"`
	Total    int64 `json:"total"`
}

// LibYearsWithStatus is the OA schema LibYearsWithStatus (OA:L2918-L2927).
type LibYearsWithStatus struct {
	LibYears         LibYears         `json:"libYears"`
	DependencyStatus DependencyStatus `json:"dependencyStatus"`
}

// The values of LibYearsWithContext.type (OA LibYearsType).
const (
	LibYearsTypeRepo   = "repo"
	LibYearsTypeOrg    = "org"
	LibYearsTypeSystem = "system"
)

// LibYearsWithContext is the OA schema LibYearsWithContext
// (OA:L2934-L2975). details is absent without details=true (Spec 7.3.5).
type LibYearsWithContext struct {
	LibYearsWithStatus
	ID        string                 `json:"id"`
	Type      string                 `json:"type"`
	Suspended bool                   `json:"suspended"`
	Installed bool                   `json:"installed"`
	Name      string                 `json:"name"`
	UpdatedAt Time                   `json:"updatedAt"`
	Details   *[]LibYearsWithContext `json:"details,omitempty"`
}

// valid is the check of Spec 7.6 "LibYears" on a decoded value: the totals
// are finite numbers of 0 or more, the counts are 0 or more and outdated is
// not above total. A value that fails gets the zero value (Spec 7.3.5).
func (v *LibYearsWithStatus) valid() bool {
	ok := func(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 }
	if !ok(v.LibYears.Total) || v.DependencyStatus.Outdated < 0 || v.DependencyStatus.Total < 0 ||
		v.DependencyStatus.Outdated > v.DependencyStatus.Total {
		return false
	}
	for _, f := range v.LibYears.Managers {
		if !ok(f) {
			return false
		}
	}
	return true
}

// zeroLibYears is the value 0 of the schema: managers is {} (required).
func zeroLibYears() LibYearsWithStatus {
	return LibYearsWithStatus{LibYears: LibYears{Managers: map[string]float64{}}}
}

// decodeLibYears decodes a stored LibYears value. NULL and a value that
// fails the check give the value 0 (Spec 7.3.5; a warning for the second).
func (h *Handler) decodeLibYears(c *call, what string, raw []byte) LibYearsWithStatus {
	var v LibYearsWithStatus
	if !h.decodeStored(c, what, raw, &v, v.valid) {
		return zeroLibYears()
	}
	if v.LibYears.Managers == nil {
		v.LibYears.Managers = map[string]float64{}
	}
	return v
}

// sumLibYears is the system value of Spec 7.6 "LibYears" (U-28): the sum
// of the totals and the counts, and for each manager key the sum of the
// values of the key. The caller checks the sum with valid: a float64 sum
// can overflow to +Inf, which no JSON body can hold.
func sumLibYears(parts []LibYearsWithStatus) LibYearsWithStatus {
	s := zeroLibYears()
	for _, p := range parts {
		s.LibYears.Total += p.LibYears.Total
		for k, v := range p.LibYears.Managers {
			s.LibYears.Managers[k] += v
		}
		s.DependencyStatus.Outdated += p.DependencyStatus.Outdated
		s.DependencyStatus.Total += p.DependencyStatus.Total
	}
	return s
}

// sortDetails is the list details of Spec 7.3.5: the highest total first,
// cut at limit. Entries with the same total are in name order, then id
// order (Spec 7.3.5). Design choice: name order is the order of the lower
// case name, as the keyset name_lower of the other lists (Spec 7.2). The id
// of an entry is the decimal form of a positive bigint without leading
// zeros, so the shorter id is the smaller number, and ids of one length
// compare as text.
func sortDetails(list []LibYearsWithContext, limit int) []LibYearsWithContext {
	slices.SortStableFunc(list, func(a, b LibYearsWithContext) int {
		return cmp.Or(cmp.Compare(b.LibYears.Total, a.LibYears.Total),
			cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			cmp.Compare(len(a.ID), len(b.ID)), cmp.Compare(a.ID, b.ID))
	})
	if len(list) > limit {
		list = list[:limit]
	}
	return list
}

// orgEntry is the LibYearsWithContext of an organization (Spec 7.3.5): its
// org_aggregate value, or the value 0 with updatedAt
// coalesce(org.installed_at, org.created_at) without a row; installed is
// removed_at IS NULL and suspended is org.suspended.
func orgEntry(o orgRow, v LibYearsWithStatus, aggregateAt *time.Time) LibYearsWithContext {
	at := o.CreatedAt
	switch {
	case aggregateAt != nil:
		at = *aggregateAt
	case o.InstalledAt != nil:
		at = *o.InstalledAt
	}
	return LibYearsWithContext{LibYearsWithStatus: v, ID: strconv.FormatInt(o.ID, 10), Type: LibYearsTypeOrg,
		Suspended: o.Suspended, Installed: o.RemovedAt == nil, Name: o.Name, UpdatedAt: Time(at)}
}

// repoLibRow is a repository with its report columns.
type repoLibRow struct {
	ID          int64
	FullName    string
	InstalledAt *time.Time
	RemovedAt   *time.Time
	CreatedAt   time.Time
	Suspended   bool       // org.suspended
	ReportAt    *time.Time // repo_report.updated_at; nil without a report
	Raw         []byte     // repo_report.libyears
}

// repoEntry is the LibYearsWithContext of a repository (Spec 7.3.5): the
// CLI value of its report, or the value 0 with updatedAt
// coalesce(repo.installed_at, repo.created_at) without a report.
// Design choice: a report with a NULL libyears (Spec 7.6: a value that
// failed the ingest check) has the value 0 and the time of the report.
func repoEntry(r repoLibRow, v LibYearsWithStatus) LibYearsWithContext {
	at := r.CreatedAt
	switch {
	case r.ReportAt != nil:
		at = *r.ReportAt
	case r.InstalledAt != nil:
		at = *r.InstalledAt
	}
	return LibYearsWithContext{LibYearsWithStatus: v, ID: strconv.FormatInt(r.ID, 10), Type: LibYearsTypeRepo,
		Suspended: r.Suspended, Installed: r.RemovedAt == nil, Name: r.FullName, UpdatedAt: Time(at)}
}

// orgLibSelect selects the orgRow columns and the libyears and
// updated_at columns of the org_aggregate row (NULL without a row).
var orgLibSelect = strings.Replace(orgSelect, "\n  FROM plumbline.org o", ", ag.libyears, ag.updated_at\n  FROM plumbline.org o", 1) + `
  LEFT JOIN plumbline.org_aggregate ag ON ag.org_id = o.id`

const orgLibYearsSQL = `SELECT libyears, updated_at FROM plumbline.org_aggregate WHERE org_id = $1`

// repoLibYearsSelect selects the repoLibRow columns.
const repoLibYearsSelect = `SELECT r.id, r.full_name, r.installed_at, r.removed_at, r.created_at, o.suspended,
       rr.updated_at, rr.libyears
  FROM plumbline.repo r
  JOIN plumbline.org o ON o.id = r.org_id
  LEFT JOIN plumbline.repo_report rr ON rr.repo_id = r.id`

func queryRepoLibRows(ctx context.Context, q querier, sql string, args ...any) ([]repoLibRow, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []repoLibRow
	for rows.Next() {
		var r repoLibRow
		if err := rows.Scan(&r.ID, &r.FullName, &r.InstalledAt, &r.RemovedAt, &r.CreatedAt, &r.Suspended,
			&r.ReportAt, &r.Raw); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// detailsParams reads details and limit (Spec 7.3.5: limit cuts only the
// list details).
func detailsParams(c *call) (bool, int, error) {
	q := c.r.URL.Query()
	details, err := parseBool(q, "details")
	if err != nil {
		return false, 0, err
	}
	limit, err := parseLimit(q, DefaultLimit)
	if err != nil {
		return false, 0, err
	}
	return details != nil && *details, limit, nil
}

// orgAggregateLibYears reads the stored LibYears of an organization and
// the time of its aggregate (nil without a row).
func (h *Handler) orgAggregateLibYears(ctx context.Context, c *call, q querier, orgID int64) (LibYearsWithStatus, *time.Time, error) {
	var (
		raw []byte
		at  time.Time
	)
	err := q.QueryRow(ctx, orgLibYearsSQL, orgID).Scan(&raw, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return zeroLibYears(), nil, nil
	}
	if err != nil {
		return LibYearsWithStatus{}, nil, err
	}
	return h.decodeLibYears(c, "org_aggregate.libyears", raw), &at, nil
}

// systemLibYears is GET /api/v1/orgs/-/libyears (EE-134, Spec 7.3.5): the
// sums of the organizations of the state filter (installed, active or
// suspended) where the caller has org:write (U-53); with details=true the
// organizations, highest total first, cut at limit. Without any
// organization each value is 0; it is not a 404. A principal without any
// grant gets 403 (U-34).
func (h *Handler) systemLibYears(c *call) error {
	if err := h.listAccess(c); err != nil {
		return err
	}
	q := c.r.URL.Query()
	state, err := parseEnum(q, "state", installedOrgStates, "installed")
	if err != nil {
		return err
	}
	details, limit, err := detailsParams(c)
	if err != nil {
		return err
	}
	ctx := c.ctx()
	type orgLib struct {
		org orgRow
		raw []byte
		at  *time.Time
	}
	var all []orgLib
	err = h.readTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, orgLibSelect+`
 WHERE `+orgStateWhere(state)+`
 ORDER BY o.name_lower, o.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e orgLib
			if e.org, err = scanOrg(rows, &e.raw, &e.at); err != nil {
				return err
			}
			all = append(all, e)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	var (
		entries []LibYearsWithContext
		parts   []LibYearsWithStatus
		newest  time.Time
	)
	for _, e := range all {
		ok, err := h.visible(c, auth.Requirement{AnyOf: routeScopes(c), Org: e.org.Name})
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		v := h.decodeLibYears(c, "org_aggregate.libyears", e.raw)
		entry := orgEntry(e.org, v, e.at)
		entries = append(entries, entry)
		parts = append(parts, v)
		if t := time.Time(entry.UpdatedAt); t.After(newest) {
			newest = t
		}
	}
	// Spec 7.6: updatedAt is the newest updatedAt of the organizations.
	// Design choice: without any organization it is the time of the
	// request.
	if newest.IsZero() {
		newest = h.now()
	}
	sum := sumLibYears(parts)
	if !sum.valid() {
		// Spec 7.6 "LibYears" and "Limits of the report data", M3 round 4
		// R4-FP-02: a sum that is not finite (aggregates written before the
		// ingest bound of Spec 7.6) fails the check of the value. The answer
		// has the value 0 with a warning (Spec 7.3.5 "stored JSON"), not a
		// 500 for every caller.
		h.log.Warn("the sum of the organization LibYears is not a finite number; the answer has the zero value",
			"operation", c.op(), "requestId", c.requestID())
		sum = zeroLibYears()
	}
	out := LibYearsWithContext{LibYearsWithStatus: sum, ID: LibYearsTypeSystem,
		Type: LibYearsTypeSystem, Installed: true, Name: LibYearsTypeSystem, UpdatedAt: Time(newest)}
	if details {
		d := sortDetails(entries, limit)
		if d == nil {
			d = []LibYearsWithContext{}
		}
		out.Details = &d
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// orgLibYears is GET /api/v1/orgs/{org}/-/libyears (EE-138, Spec 7.3.5):
// the org_aggregate value of the organization; with details=true its
// installed repositories, highest total first, cut at limit. It needs
// org:write. A name without a row gives 404 org-not-found to a caller with
// a scope on every name, else 403 (Spec 7.2 org rule 5).
func (h *Handler) orgLibYears(c *call) error {
	name, err := SplitOrg(c.params[0], orgsPrefix, false)
	if err != nil {
		return err
	}
	if err := h.authorize(c, orgRequirement(c, name)); err != nil {
		return err
	}
	details, limit, err := detailsParams(c)
	if err != nil {
		return err
	}
	out, err := h.orgLibYearsOf(c, name, details, limit)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// orgLibYearsOf reads the LibYears of orgLibYears after the authorization:
// the core of the REST operation and of the LibYears screen of the UI (M4
// Q-1).
func (h *Handler) orgLibYearsOf(c *call, name string, details bool, limit int) (*LibYearsWithContext, error) {
	ctx := c.ctx()
	var (
		org   *orgRow
		v     LibYearsWithStatus
		at    *time.Time
		repos []repoLibRow
	)
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		if org, err = lookupOrg(ctx, tx, name); err != nil || org == nil {
			return err
		}
		if v, at, err = h.orgAggregateLibYears(ctx, c, tx, org.ID); err != nil || !details {
			return err
		}
		repos, err = queryRepoLibRows(ctx, tx, repoLibYearsSelect+`
 WHERE r.org_id = $1 AND r.removed_at IS NULL`, org.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if org == nil {
		return nil, notFoundOr(c, errOrgNotFound())
	}
	out := orgEntry(*org, v, at)
	if details {
		d := make([]LibYearsWithContext, 0, len(repos))
		for _, r := range repos {
			d = append(d, repoEntry(r, h.decodeLibYears(c, "repo_report.libyears", r.Raw)))
		}
		d = sortDetails(d, limit)
		out.Details = &d
	}
	return &out, nil
}

// repoLibYears is GET /api/v1/repos/{orgRepo}/-/libyears (EE-141, Spec
// 7.3.5): the CLI value of the last report of the repository. It needs
// repo:read or org:write. A name without a row gives 404 to a caller with
// a scope on every name, else 403.
func (h *Handler) repoLibYears(c *call) error {
	orgRepo, err := h.authorizeRepo(c, repoPrefix)
	if err != nil {
		return err
	}
	out, err := h.repoLibYearsOf(c, orgRepo)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// repoLibYearsOf reads the LibYears of repoLibYears after the
// authorization: the core of the REST operation and of the LibYears screen
// of the UI (M4 Q-1).
func (h *Handler) repoLibYearsOf(c *call, orgRepo string) (*LibYearsWithContext, error) {
	// Spec 7.2 rule 6: the row with removed_at IS NULL first, then the
	// newest id.
	rows, err := queryRepoLibRows(c.ctx(), h.pool, repoLibYearsSelect+`
 WHERE r.full_name_lower = lower($1)
 ORDER BY (r.removed_at IS NOT NULL), r.id DESC
 LIMIT 1`, orgRepo)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, notFoundOr(c, errRepoNotFound())
	}
	r := rows[0]
	out := repoEntry(r, h.decodeLibYears(c, "repo_report.libyears", r.Raw))
	return &out, nil
}
