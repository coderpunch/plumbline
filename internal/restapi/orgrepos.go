package restapi

// The repository list of M3 (Spec 7.3.5, owner G3).

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// RepositoryInfo is the OA schema RepositoryInfo (OA:L3068-L3096). name is
// the repository name without the organization; queueName is the
// effective queue (Spec 7.3.5).
type RepositoryInfo struct {
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	FullName    string `json:"fullName"`
	QueueName   string `json:"queueName"`
	InstalledAt *Time  `json:"installedAt,omitempty"`
	RemovedAt   *Time  `json:"removedAt,omitempty"`
	Status      string `json:"status"`
}

// repoStatuses are the values of the filter status: the OA enum
// RepositoryStatus (OA:L3141-L3151).
var repoStatuses = []string{"activated", "disabled", "onboarded", "onboarding", "unknown", "failed",
	"resource-limit", "timeout"}

// orgRepoRow is one row of getOrgRepos.
type orgRepoRow struct {
	info      RepositoryInfo
	id        int64
	nameLower string // full_name_lower: the keyset
}

// orgReposSQL is the page of getOrgRepos (Spec 7.2 keyset (full_name_lower,
// id)): the repositories of one organization row with the state filter of
// Spec 7.3.5 (inserted by the caller), the status filter as a list of
// internal statuses, and q as a case-insensitive substring of the name
// without the organization.
const orgReposSQL = `SELECT r.id, r.name, r.enabled, r.full_name, eq.queue_name, r.installed_at, r.removed_at,
       r.status, r.full_name_lower
  FROM plumbline.repo r
  JOIN plumbline.repo_effective_queue eq ON eq.repo_id = r.id
 WHERE r.org_id = $1
   AND %s
   AND ($2::text[] IS NULL OR r.status = ANY ($2))
   AND ($3::text IS NULL OR lower(r.name) LIKE '%%' || lower($3) || '%%' ESCAPE '\')
   AND ($4::text IS NULL OR (r.full_name_lower, r.id) > ($4, $5::bigint))
 ORDER BY r.full_name_lower, r.id
 LIMIT $6`

// getOrgRepos is GET /api/v1/orgs/{org}/-/repos (EE-143, Spec 7.3.5): the
// RepositoryInfo of the repositories of the organization by full name, A
// to Z, with the filters state, status and q and the keyset of Spec 7.2.
//
// Spec 8.4 "List filters": with org:write on the organization the list has
// every repository; else only the repositories where the caller has
// repo:read. A principal without any grant gets 403 (U-34). An
// organization without a row gives 200 with [] to a caller with a scope on
// every name or with system (Spec 7.2 org rule 5: no 404 in OA), else 403.
//
// The operation names one organization, so a caller without a scope on it
// gets 403 also when the organization has a row (Spec 8.4 "List filters":
// "This is also true for a name that does not exist"; M3 round 3
// R3-AUTH-2). Design choice: a caller has a scope on the organization when
// it holds a scope of the operation on every name, has system (Spec 8.4:
// the empty list of a caller with system), has org:write on the
// organization, or has repo:read on one of its repositories in any state.
// Such a caller gets 200 with the filtered list, which can be [] after the
// filters state, status and q.
func (h *Handler) getOrgRepos(c *call) error {
	const op = "getOrgRepos"
	name, err := SplitOrg(c.params[0], orgsPrefix, false)
	if err != nil {
		return err
	}
	if err := h.listAccess(c); err != nil {
		return err
	}
	q := c.r.URL.Query()
	limit, err := parseLimit(q, DefaultLimit)
	if err != nil {
		return err
	}
	state, err := parseEnum(q, "state", repoStates, "installed")
	if err != nil {
		return err
	}
	status, err := parseEnum(q, "status", repoStatuses, "")
	if err != nil {
		return err
	}
	var internal []string
	if status != "" {
		list, _ := model.RepoStatusesForEE(status)
		for _, s := range list {
			internal = append(internal, string(s))
		}
	}
	search, err := optionalText(q, "q")
	if err != nil {
		return err
	}
	filter := filterString("state", state, "status", status, "q", q.Get("q"))
	cur, err := decodeNameKey(q, op, filter)
	if err != nil {
		return err
	}
	rows, err := h.orgRepoRows(c, name, orgRepoQuery{state: state, statuses: internal, search: likePattern(search),
		cur: cur, limit: limit, op: op, filter: filter})
	if err != nil {
		return err
	}
	out := make([]RepositoryInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.info)
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// orgRepoQuery is the checked query of a repository list of one
// organization: the state filter, the internal statuses (nil: all), the
// escaped LIKE operand of q, the cursor, the page size, and the operation
// and the filter string of the cursor (Spec 7.2).
type orgRepoQuery struct {
	state    string
	statuses []string
	search   *string
	cur      *nameKey
	limit    int
	op       string
	filter   string
	// orgScopes are scopes on the organization that give an empty list
	// instead of 403 when the caller sees no repository: none for
	// getOrgRepos, org:read or org:write for the Repositories screen of
	// the UI (Spec 8.4 "UI lists": organizations where the caller has any
	// scope; M4 Q-3).
	orgScopes []auth.Scope
}

// orgRepoRows is the core of getOrgRepos and of the Repositories screen of
// the UI (Spec 8.4 "List filters", Spec 8.6; M4 Q-1): the page of the
// repositories of the organization name that the caller may see, after
// listAccess. It applies the rules of getOrgRepos: 403 for a caller without
// a scope on the organization (a scope of the operation on one of its
// repositories, or one of q.orgScopes on it), an empty page for an
// organization without a row and a caller with a scope on every name or
// with system. c.next gets the cursor of the next page.
func (h *Handler) orgRepoRows(c *call, name string, q orgRepoQuery) ([]orgRepoRow, error) {
	ctx := c.ctx()
	org, err := lookupOrg(ctx, h.pool, name)
	if err != nil {
		return nil, err
	}
	anyName := holdsEveryName(c.p, routeScopes(c)) || c.p.System
	if org == nil {
		if !anyName {
			return nil, errForbidden{}
		}
		return nil, nil
	}
	// org:write on the organization keeps every repository (Spec 8.4).
	all, err := h.visible(c, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeOrgWrite}, Org: org.Name})
	if err != nil {
		return nil, err
	}
	sql := fmt.Sprintf(orgReposSQL, repoStateWhere(q.state))
	rows, err := collectVisible(q.limit, func(last *orgRepoRow, n int) ([]orgRepoRow, error) {
		var lk *nameKey
		if last != nil {
			lk = &nameKey{last.nameLower, last.id}
		}
		k1, k2 := keyArgs(lk, q.cur)
		return h.queryOrgRepos(ctx, sql, org.ID, q.statuses, q.search, k1, k2, n)
	}, func(r orgRepoRow) (bool, error) {
		if all {
			return true, nil
		}
		return h.visible(c, auth.Requirement{AnyOf: routeScopes(c), Org: org.Name, Repo: r.info.Name})
	})
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 && !all && !anyName {
		ok := false
		if len(q.orgScopes) > 0 {
			if ok, err = h.visible(c, auth.Requirement{AnyOf: q.orgScopes, Org: org.Name}); err != nil {
				return nil, err
			}
		}
		if !ok {
			if ok, err = h.anyVisibleRepo(c, org, routeScopes(c)); err != nil {
				return nil, err
			}
		}
		if !ok {
			return nil, errForbidden{}
		}
	}
	return cutPage(c, q.op, q.filter, rows, q.limit, func(r orgRepoRow) []string {
		return nameKey{r.nameLower, r.id}.cursor()
	}), nil
}

// anyVisibleRepo reports whether the caller of getOrgRepos has a scope of
// the operation on one repository of org, in any state and without the
// filters of the request: the scope on the organization of Spec 8.4 "List
// filters" for a caller whose filtered list is empty (M3 round 3
// R3-AUTH-2). It stops at the first such repository.
//
// anyOf are the scopes of the check: the scopes of the operation for
// getOrgRepos, repo:read for the Organizations screen of the UI (Spec 8.4
// "UI lists").
func (h *Handler) anyVisibleRepo(c *call, org *orgRow, anyOf []auth.Scope) (bool, error) {
	sql := fmt.Sprintf(orgReposSQL, repoStateWhere("all"))
	ctx := c.ctx()
	found, err := collectVisible(0, func(last *orgRepoRow, n int) ([]orgRepoRow, error) {
		var lk *nameKey
		if last != nil {
			lk = &nameKey{last.nameLower, last.id}
		}
		k1, k2 := keyArgs(lk, nil)
		return h.queryOrgRepos(ctx, sql, org.ID, nil, nil, k1, k2, n)
	}, func(r orgRepoRow) (bool, error) {
		return h.visible(c, auth.Requirement{AnyOf: anyOf, Org: org.Name, Repo: r.info.Name})
	})
	return len(found) > 0, err
}

func (h *Handler) queryOrgRepos(ctx context.Context, sql string, args ...any) ([]orgRepoRow, error) {
	rows, err := h.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []orgRepoRow
	for rows.Next() {
		var (
			r                  orgRepoRow
			installed, removed *time.Time
			status             string
		)
		if err := rows.Scan(&r.id, &r.info.Name, &r.info.Enabled, &r.info.FullName, &r.info.QueueName, &installed,
			&removed, &status, &r.nameLower); err != nil {
			return nil, err
		}
		r.info.InstalledAt, r.info.RemovedAt = timePtr(installed), timePtr(removed)
		r.info.Status = string(model.RepoStatus(status).EEStatus())
		out = append(out, r)
	}
	return out, rows.Err()
}
