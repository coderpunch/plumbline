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
	ctx := c.ctx()
	org, err := lookupOrg(ctx, h.pool, name)
	if err != nil {
		return err
	}
	anyName := holdsEveryName(c.p, routeScopes(c)) || c.p.System
	if org == nil {
		if !anyName {
			return errForbidden{}
		}
		h.writeJSON(c, http.StatusOK, []RepositoryInfo{})
		return nil
	}
	// org:write on the organization keeps every repository (Spec 8.4).
	all, err := h.visible(c, auth.Requirement{AnyOf: []auth.Scope{auth.ScopeOrgWrite}, Org: org.Name})
	if err != nil {
		return err
	}
	sql := fmt.Sprintf(orgReposSQL, repoStateWhere(state))
	rows, err := collectVisible(limit, func(last *orgRepoRow, n int) ([]orgRepoRow, error) {
		var lk *nameKey
		if last != nil {
			lk = &nameKey{last.nameLower, last.id}
		}
		k1, k2 := keyArgs(lk, cur)
		return h.queryOrgRepos(ctx, sql, org.ID, internal, likePattern(search), k1, k2, n)
	}, func(r orgRepoRow) (bool, error) {
		if all {
			return true, nil
		}
		return h.visible(c, auth.Requirement{AnyOf: routeScopes(c), Org: org.Name, Repo: r.info.Name})
	})
	if err != nil {
		return err
	}
	if len(rows) == 0 && !all && !anyName {
		ok, err := h.anyVisibleRepo(c, org)
		if err != nil {
			return err
		}
		if !ok {
			return errForbidden{}
		}
	}
	rows = cutPage(c, op, filter, rows, limit, func(r orgRepoRow) []string { return nameKey{r.nameLower, r.id}.cursor() })
	out := make([]RepositoryInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.info)
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// anyVisibleRepo reports whether the caller of getOrgRepos has a scope of
// the operation on one repository of org, in any state and without the
// filters of the request: the scope on the organization of Spec 8.4 "List
// filters" for a caller whose filtered list is empty (M3 round 3
// R3-AUTH-2). It stops at the first such repository.
func (h *Handler) anyVisibleRepo(c *call, org *orgRow) (bool, error) {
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
		return h.visible(c, auth.Requirement{AnyOf: routeScopes(c), Org: org.Name, Repo: r.info.Name})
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
