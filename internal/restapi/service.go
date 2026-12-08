package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// Service is the service layer that the Web UI calls in process with the
// principal of the session (Spec 8.1: "The UI and the REST handlers call the
// same service layer with the principal", ADR-014, EE-179; Design choice:
// M4 Q-1). Each method runs the core of the REST operation that it names,
// with the authorization, the list filters and the audit rows of that
// operation (Spec 8.3: the System actions write the rows of the REST
// operation, with the actor and actor_kind of the session). The errors stay
// the REST errors: *apierr.Error, auth.ErrForbidden, auth.ErrUnauthenticated,
// *auth.UnavailableError, or another error for a fault (500).
//
// The UI ignores the API switches of Spec 7.1 (Spec 8.6; M4 Q-2), so no
// method checks them. The methods count nothing in
// plumbline_auth_requests_total (countCall).
type Service struct {
	h *Handler
}

// Page is one page of a list with the opaque cursor of Spec 7.2 ("" on the
// last page).
type Page[T any] struct {
	Items []T
	Next  string
}

// OrgListQuery is the query of the Organizations screen (Spec 8.6; M4 Q-3,
// Q-69): the installation state filter (default installed) and the page.
type OrgListQuery struct {
	State  string // a getOrgs state; "" is installed
	Cursor string
	Limit  int // ui.pageSize; 0 or less is the default of Spec 7.2
}

// UIOrg is one row of the Organizations screen: the organization and its
// status counts, nil when the caller holds no org:read or org:write on it
// (Spec 8.4 "List filters": the screen shows a dash).
type UIOrg struct {
	OrgMeta
	Statuses *RenovateRepositoryStatuses
}

// RepoListQuery is the query of the Repositories screen (Spec 8.6: filters
// by status and name).
type RepoListQuery struct {
	Status string // an EE RepositoryStatus; "" is every status
	Q      string // a case-insensitive part of the name; "" is no filter
	Cursor string
	Limit  int
}

// UIRepo is one row of the repository list: the repository and its last
// job, nil when it has none.
type UIRepo struct {
	RepositoryInfo
	LastJob *JobReport
}

// PullQuery is the query of the pull request list (Spec 7.3.5 getPullRequests
// with the pages of Spec 8.6).
type PullQuery struct {
	State  string // merged, closed, open or all; "" is all
	Cursor string
	Limit  int
}

// OrgHold is one organization that the rate governance holds (Spec 6.7
// "GitHub rate-limit snapshots and the dispatch hold": org.rate_hold_until;
// the Rate limits screen of Spec 8.6).
type OrgHold struct {
	Org   string
	Until time.Time
}

// QueueAssignment is one row of queue_assignment (Spec 3.2.5): the queue
// of an organization (Kind "org") or a repository (Kind "repo"); Target is
// the lower-case name; Declared marks an assignment of the configuration
// file (Spec 9.6). The Queues and pools screen lists them (Spec 8.6).
type QueueAssignment struct {
	Kind     string
	Target   string
	Queue    string
	Declared bool
}

// PoolImage is one pool of the About page (Spec 8.6): the configured image
// with its digest (the @sha256: part, CHK-08) and the CLI version of the
// image label, nil while the controller has not read it ("pending").
type PoolImage struct {
	Name            string
	Image           string
	Digest          string
	RenovateVersion *string
}

// EnqueueResult is the result of the Run job and Create/Rebase actions:
// the job and the enqueue result inserted, updated or unchanged (EE-045,
// Spec 8.6).
type EnqueueResult struct {
	JobID  uuid.UUID
	Change string
}

// CancelResult is the result of the cancel action (Spec 7.4 cancelJob).
type CancelResult struct {
	JobID uuid.UUID
	State string // CancelStateCancelled or CancelStateRequested
}

// QueueInput is the body of createWorkerQueue (Spec 7.3.3).
type QueueInput struct {
	Name        string
	Description string
}

// QueueUpdate is the body of updateWorkerQueue (Spec 7.3.3); nil keeps the
// field.
type QueueUpdate struct {
	Description *string
	Locked      *bool
}

// APIKeyInput is the body of createApiKey (Spec 7.4): name, scopes and
// expiresIn (a Go duration, "" for the default).
type APIKeyInput struct {
	Name      string
	Scopes    []string
	ExpiresIn string
}

// AuditQuery is the query of listAuditLog (Spec 7.4); "" and the zero time
// are no filter.
type AuditQuery struct {
	Actor, Action string
	From, To      time.Time
	Cursor        string
	Limit         int
}

// DepotPurgeInput is the body of purgeDepotHttp (Spec 7.4): url or host;
// "" is an absent key.
type DepotPurgeInput struct {
	URL  string
	Host string
}

// The cursor operations of the UI pages that have no REST cursor of the
// same rows (Spec 7.2: the cursor names its operation).
const (
	opUIOrgs  = "ui:orgs"
	opUIPulls = "ui:pulls"
)

// NewHandler returns the handler of port 8080 (New) as its type, for the
// role wiring that also needs its Service (M4 plan Section 2.8).
func NewHandler(o Options) *Handler {
	return newHandler(o)
}

// Service returns the service layer of h for the Web UI.
func (h *Handler) Service() *Service { return &Service{h: h} }

// routeOf returns the route of the operation op, or nil.
func routeOf(op string) *route {
	for _, rt := range routes {
		if rt.op == op {
			return rt
		}
	}
	return nil
}

// run runs fn as a call of the REST operation op (nil route for op ""):
// the principal p, the mode strict, and the budget of the platform lookups
// of Spec 8.4 "Caches": the budget of the UI request that ctx carries
// (WithLookupBudget, set once at the start of the request), so that all
// calls of one page share it, or AuthDeadline from now without one
// (LookupContext). The database calls keep ctx. A refused or failed call
// writes the audit row of the operation (auditFailure, Spec 8.3) and
// returns the error in the form of the service layer.
func (s *Service) run(ctx context.Context, p *auth.Principal, op string, fn func(c *call) error) error {
	if p == nil {
		return auth.ErrUnauthenticated
	}
	actx, cancel := LookupContext(ctx)
	defer cancel()
	c := &call{rt: routeOf(op), p: p, mode: apierr.ModeStrict, svc: true, sctx: ctx, actx: actx}
	err := fn(c)
	if err == nil {
		return nil
	}
	s.h.auditFailure(c, err)
	return serviceError(err)
}

// serviceError maps the internal answers of the handler to the errors of
// the service layer: 403 to auth.ErrForbidden, 401 to
// auth.ErrUnauthenticated, rbac-unavailable to *auth.UnavailableError (with
// the Retry-After of the platform). Any other error stays.
func serviceError(err error) error {
	switch e := err.(type) {
	case errForbidden:
		return auth.ErrForbidden
	case errUnauthenticated:
		return auth.ErrUnauthenticated
	case errUndecided:
		if e.ue != nil {
			return e.ue
		}
		return &auth.UnavailableError{}
	}
	return err
}

// system authorizes the System grant (Spec 8.4) after the caller set the
// audit target of the operation, so that a denied row has it (Spec 8.3).
func (h *Handler) system(c *call) error {
	return h.authorize(c, auth.Requirement{System: true})
}

// pageLimit is the page size of a UI list: ui.pageSize from the caller,
// DefaultLimit for 0 or less, at most MaxLimit (Spec 7.2, Spec 8.6).
func pageLimit(n int) int {
	switch {
	case n < 1:
		return DefaultLimit
	case n > MaxLimit:
		return MaxLimit
	}
	return n
}

// cursorValues is the query of a decoded cursor for the cursor readers of
// the REST operations: empty without a cursor.
func cursorValues(cursor string) url.Values {
	q := url.Values{}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return q
}

// checkOrgName applies the org rules of Spec 7.2 (rule 4: no empty segment
// and no segment "-") to a decoded organization name of the UI. A name that
// is not text gets the same 400 (decodeOrg).
func checkOrgName(org string) error {
	if !isText(org) {
		return invalidOrg()
	}
	for _, seg := range strings.Split(org, "/") {
		if seg == "" || seg == "-" {
			return invalidOrg()
		}
	}
	return nil
}

// checkOrgRepoName applies rule 5 of Spec 7.2 to a decoded orgRepo of the
// UI: two or more segments, none empty or "-" (decodeOrgRepo).
func checkOrgRepoName(orgRepo string) error {
	segs := strings.Split(orgRepo, "/")
	if len(segs) < 2 || !isText(orgRepo) || slices.ContainsFunc(segs, func(s string) bool { return s == "" || s == "-" }) {
		return invalidOrgRepo()
	}
	return nil
}

// repoRequirementOf is the requirement of anyOf on the repository orgRepo.
func repoRequirementOf(anyOf []auth.Scope, orgRepo string) auth.Requirement {
	org, repo := splitOrgRepoName(orgRepo)
	return auth.Requirement{AnyOf: anyOf, Org: org, Repo: repo}
}

// Authorize checks req for p with the Authorizer of the REST handlers
// (Spec 8.1, Spec 8.4): the UI uses it for the actions that it shows.
func (s *Service) Authorize(ctx context.Context, p *auth.Principal, req auth.Requirement) error {
	return s.run(ctx, p, "", func(c *call) error { return s.h.authorize(c, req) })
}

// uiOrgReadScopes are the scopes that show the status counts of an
// organization on the Organizations screen (Spec 8.4 "List filters") and
// that open its Repositories screen with an empty list (Spec 8.4 "UI
// lists").
var uiOrgReadScopes = []auth.Scope{auth.ScopeOrgRead, auth.ScopeOrgWrite}

// uiRepoReadScopes are the scopes of the repositories of the UI lists
// (Spec 8.4 "List filters": repo:read).
var uiRepoReadScopes = []auth.Scope{auth.ScopeRepoRead}

// OrgsForUI is the Organizations screen (Spec 8.4 "List filters": the
// organizations where p has any scope, for each grant source; Spec 8.6:
// state installed by default, a filter for the other states of getOrgs).
// A caller has a scope on an organization when it has org:read or org:write
// on it, or repo:read on one of its repositories in any state (the rule of
// getOrgRepos). The status counts are set only with org:read or org:write
// on the organization. The filter runs before the page cut (Spec 8.4). A
// principal without any grant gets 403 (U-34).
func (s *Service) OrgsForUI(ctx context.Context, p *auth.Principal, q OrgListQuery) (Page[UIOrg], error) {
	var out Page[UIOrg]
	err := s.run(ctx, p, "getOrgs", func(c *call) error {
		h := s.h
		if err := h.listAccess(c); err != nil {
			return err
		}
		state := q.State
		if state == "" {
			state = "installed"
		}
		if !slices.Contains(orgStates, state) {
			return apierr.Newf(apierr.CodeInvalidParameter, "state must be one of %s", strings.Join(orgStates, ", "))
		}
		limit := pageLimit(q.Limit)
		filter := filterString("state", state)
		cur, err := decodeNameKey(cursorValues(q.Cursor), opUIOrgs, filter)
		if err != nil {
			return err
		}
		sql := orgSelect + `
 WHERE ` + orgStateWhere(state) + `
   AND ($1::text IS NULL OR (o.name_lower, o.id) > ($1, $2::bigint))
 ORDER BY o.name_lower, o.id
 LIMIT $3`
		readable := map[int64]bool{}
		rows, err := collectVisible(limit, func(last *orgRow, n int) ([]orgRow, error) {
			var lk *nameKey
			if last != nil {
				lk = &nameKey{last.NameLower, last.ID}
			}
			k1, k2 := keyArgs(lk, cur)
			return queryOrgs(ctx, h, sql, k1, k2, n)
		}, func(o orgRow) (bool, error) {
			ok, err := h.visible(c, auth.Requirement{AnyOf: uiOrgReadScopes, Org: o.Name})
			if err != nil || ok {
				readable[o.ID] = ok
				return ok, err
			}
			return h.anyVisibleRepo(c, &o, uiRepoReadScopes)
		})
		if err != nil {
			return err
		}
		rows = cutPage(c, opUIOrgs, filter, rows, limit, func(o orgRow) []string { return nameKey{o.NameLower, o.ID}.cursor() })
		counts, err := h.orgStatusCounts(c, rows, readable)
		if err != nil {
			return err
		}
		out.Items = make([]UIOrg, 0, len(rows))
		for _, o := range rows {
			out.Items = append(out.Items, UIOrg{OrgMeta: o.meta(), Statuses: counts[o.ID]})
		}
		out.Next = c.next
		return nil
	})
	return out, err
}

// orgStatusCounts reads the status counts of the organizations of rows
// whose readable flag is set (Spec 7.3.5 renovateStatuses, from
// org_aggregate.status_counts); an organization without an aggregate row
// has the count 0 for each status.
func (h *Handler) orgStatusCounts(c *call, rows []orgRow, readable map[int64]bool) (map[int64]*RenovateRepositoryStatuses, error) {
	out := map[int64]*RenovateRepositoryStatuses{}
	var ids []int64
	for _, o := range rows {
		if readable[o.ID] {
			out[o.ID] = &RenovateRepositoryStatuses{}
			ids = append(ids, o.ID)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	ctx := c.ctx()
	res, err := h.pool.Query(ctx, `SELECT org_id, status_counts FROM plumbline.org_aggregate WHERE org_id = ANY ($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer res.Close()
	for res.Next() {
		var (
			id  int64
			raw []byte
		)
		if err := res.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var counts map[string]int64
		if h.decodeStored(c, "org_aggregate.status_counts", raw, &counts, nil) {
			v := fillStatuses(counts)
			out[id] = &v
		}
	}
	return out, res.Err()
}

// OrgRepos is the Repositories screen: the repositories of org that p may
// see, with the rules of getOrgRepos (Spec 8.4 "List filters": repo:read
// on the repository, or org:write on the organization), state installed,
// the filters status and q, and the last job of each repository (Spec
// 8.6). As the Organizations screen lists an organization for any scope on
// it (Spec 8.4 "UI lists", M4 Q-3), org:read or org:write on the
// organization gives an empty list instead of 403; a caller without a
// scope on the organization gets 403.
func (s *Service) OrgRepos(ctx context.Context, p *auth.Principal, org string, q RepoListQuery) (Page[UIRepo], error) {
	var out Page[UIRepo]
	err := s.run(ctx, p, "getOrgRepos", func(c *call) error {
		h := s.h
		if err := checkOrgName(org); err != nil {
			return err
		}
		if err := h.listAccess(c); err != nil {
			return err
		}
		if q.Status != "" && !slices.Contains(repoStatuses, q.Status) {
			return apierr.Newf(apierr.CodeInvalidParameter, "status must be one of %s", strings.Join(repoStatuses, ", "))
		}
		var internal []string
		if q.Status != "" {
			list, _ := model.RepoStatusesForEE(q.Status)
			for _, st := range list {
				internal = append(internal, string(st))
			}
		}
		var search *string
		if q.Q != "" {
			if !isText(q.Q) {
				return apierr.New(apierr.CodeInvalidParameter, "q must be UTF-8 text without NUL")
			}
			search = likePattern(&q.Q)
		}
		const op = "getOrgRepos"
		filter := filterString("state", "installed", "status", q.Status, "q", q.Q)
		cur, err := decodeNameKey(cursorValues(q.Cursor), op, filter)
		if err != nil {
			return err
		}
		rows, err := h.orgRepoRows(c, org, orgRepoQuery{state: "installed", statuses: internal, search: search,
			cur: cur, limit: pageLimit(q.Limit), op: op, filter: filter, orgScopes: uiOrgReadScopes})
		if err != nil {
			return err
		}
		out.Items = make([]UIRepo, 0, len(rows))
		err = h.readTx(ctx, func(tx pgx.Tx) error {
			for _, r := range rows {
				jobs, _, err := h.readRepoJobs(ctx, c, tx, r.id, nil, nil, 1)
				if err != nil {
					return err
				}
				item := UIRepo{RepositoryInfo: r.info}
				if len(jobs) > 0 {
					item.LastJob = &jobs[0]
				}
				out.Items = append(out.Items, item)
			}
			return nil
		})
		out.Next = c.next
		return err
	})
	return out, err
}

// OrgReport is the Organization report (getOrgStats: org:write, Spec 8.4
// "List filters", Spec 8.6).
func (s *Service) OrgReport(ctx context.Context, p *auth.Principal, org string) (*OrgReport, error) {
	var out *OrgReport
	err := s.run(ctx, p, "getOrgStats", func(c *call) error {
		if err := checkOrgName(org); err != nil {
			return err
		}
		if err := s.h.authorize(c, orgRequirement(c, org)); err != nil {
			return err
		}
		var err error
		out, err = s.h.orgReport(c, org)
		return err
	})
	return out, err
}

// repoRead runs fn as the operation op on the repository orgRepo after the
// orgRepo rule and the scopes of op on the repository (Spec 8.4).
func (s *Service) repoRead(ctx context.Context, p *auth.Principal, op, orgRepo string, fn func(c *call) error) error {
	return s.run(ctx, p, op, func(c *call) error {
		if err := checkOrgRepoName(orgRepo); err != nil {
			return err
		}
		if err := s.h.authorizeRepoName(c, orgRepo); err != nil {
			return err
		}
		return fn(c)
	})
}

// RepoStats is getRepositoryStats for the UI.
func (s *Service) RepoStats(ctx context.Context, p *auth.Principal, orgRepo string) (*RepositoryStats, error) {
	var out *RepositoryStats
	err := s.repoRead(ctx, p, "getRepositoryStats", orgRepo, func(c *call) error {
		var err error
		out, err = s.h.repoStats(c, orgRepo)
		return err
	})
	return out, err
}

// RepoJobs is getRepoJobs for the Jobs screen, with limit rows on each page
// (ui.pageSize, Spec 8.6) and the cursor of getRepoJobs.
func (s *Service) RepoJobs(ctx context.Context, p *auth.Principal, orgRepo, cursor string, limit int) (Page[JobReport], error) {
	var out Page[JobReport]
	err := s.repoRead(ctx, p, "getRepoJobs", orgRepo, func(c *call) error {
		var err error
		out.Items, err = s.h.repoJobs(c, orgRepo, cursor, cursor != "", pageLimit(limit))
		out.Next = c.next
		return err
	})
	return out, err
}

// JobDetailForRepo is the job detail of a job of orgRepo (getJobDetail): the
// caller needs repo:read or org:write on orgRepo; a job of another
// repository is job-not-found (EE-132).
func (s *Service) JobDetailForRepo(ctx context.Context, p *auth.Principal, orgRepo string, id uuid.UUID) (*JobDetail, error) {
	var out *JobDetail
	err := s.run(ctx, p, opJobDetail, func(c *call) error {
		if err := checkOrgRepoName(orgRepo); err != nil {
			return err
		}
		if err := s.h.authorize(c, repoRequirementOf(jobDetailScopes, orgRepo)); err != nil {
			return err
		}
		var err error
		out, err = s.h.jobDetail(c, id, orgRepo)
		return err
	})
	return out, err
}

// Dashboard is getRepositoryDashboard for the Dependency Dashboard screen.
func (s *Service) Dashboard(ctx context.Context, p *auth.Principal, orgRepo string) (*RenovateDashboard, error) {
	var out *RenovateDashboard
	err := s.repoRead(ctx, p, "getRepositoryDashboard", orgRepo, func(c *call) error {
		var err error
		out, err = s.h.dashboard(c, orgRepo)
		return err
	})
	return out, err
}

// PullRequests is getPullRequests for the Pull requests screen, with pages
// of limit rows and a cursor on the pull request number (Spec 8.6: each
// table with pages uses a cursor; M4 Q-62). An unknown repository is
// repo-not-installed for a caller with a scope on every name, else 403.
func (s *Service) PullRequests(ctx context.Context, p *auth.Principal, orgRepo string, q PullQuery) (Page[PullRequestStats], error) {
	var out Page[PullRequestStats]
	err := s.repoRead(ctx, p, "getPullRequests", orgRepo, func(c *call) error {
		state := q.State
		if state == "" {
			state = "all"
		}
		if !slices.Contains(pullStates, state) {
			return apierr.Newf(apierr.CodeInvalidParameter, "state must be one of %s", strings.Join(pullStates, ", "))
		}
		filter := filterString("state", state)
		var before *int64
		if q.Cursor != "" {
			k, err := DecodeCursor(q.Cursor, opUIPulls, filter, 1)
			if err != nil {
				return err
			}
			n, err := strconv.ParseInt(k[0], 10, 64)
			if err != nil {
				return apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
			}
			before = &n
		}
		limit := pageLimit(q.Limit)
		items, found, err := s.h.pullRequests(c, orgRepo, state, before, limit+1)
		if err != nil {
			return err
		}
		if !found {
			return notFoundOr(c, errRepoNotFound())
		}
		if len(items) > limit {
			items = items[:limit]
			out.Next = EncodeCursor(opUIPulls, filter, []string{strconv.FormatInt(items[limit-1].PRNumber, 10)})
		}
		out.Items = items
		return nil
	})
	return out, err
}

// RepoLibYears is repoLibYears for the LibYears screen.
func (s *Service) RepoLibYears(ctx context.Context, p *auth.Principal, orgRepo string) (*LibYearsWithStatus, error) {
	var out *LibYearsWithStatus
	err := s.repoRead(ctx, p, "repoLibYears", orgRepo, func(c *call) error {
		v, err := s.h.repoLibYearsOf(c, orgRepo)
		if err == nil {
			out = &v.LibYearsWithStatus
		}
		return err
	})
	return out, err
}

// OrgLibYears is orgLibYears (org:write) for the LibYears screen.
func (s *Service) OrgLibYears(ctx context.Context, p *auth.Principal, org string) (*LibYearsWithStatus, error) {
	var out *LibYearsWithStatus
	err := s.run(ctx, p, "orgLibYears", func(c *call) error {
		if err := checkOrgName(org); err != nil {
			return err
		}
		if err := s.h.authorize(c, orgRequirement(c, org)); err != nil {
			return err
		}
		v, err := s.h.orgLibYearsOf(c, org, false, 0)
		if err == nil {
			out = &v.LibYearsWithStatus
		}
		return err
	})
	return out, err
}

// RateSnapshots is getOrgRateLimitSnapshots for the Rate limits screen: the
// snapshots of the installed organizations where p has org:read (Spec 8.4),
// by name, limit rows on each page (ui.pageSize, Spec 8.6 rules) with the
// keyset cursor of Spec 7.2, bound to the operation and its filter as the
// cursor of the REST operation without query parameters.
func (s *Service) RateSnapshots(ctx context.Context, p *auth.Principal, cursor string, limit int) (Page[OrgRateLimitSnapshotItem], error) {
	var out Page[OrgRateLimitSnapshotItem]
	err := s.run(ctx, p, "getOrgRateLimitSnapshots", func(c *call) error {
		if err := s.h.listAccess(c); err != nil {
			return err
		}
		const op = "getOrgRateLimitSnapshots"
		filter := filterString("sort", "", "state", "installed", "q", "", "usagePercentage", "", "stale", "")
		var (
			cur *rateKey
			err error
		)
		if cursor != "" {
			if cur, err = decodeRateKey(cursor, op, filter, false); err != nil {
				return err
			}
		}
		out.Items, err = s.h.rateSnapshots(c, rateQuery{state: "installed", cur: cur, limit: pageLimit(limit), op: op,
			filter: filter})
		out.Next = c.next
		return err
	})
	return out, err
}

// orgHoldsSQL lists the installed organizations with a dispatch hold that
// has not ended (Spec 6.7: org.rate_hold_until; the claim query skips an
// organization while rate_hold_until > now()).
const orgHoldsSQL = `SELECT name, rate_hold_until FROM plumbline.org
 WHERE removed_at IS NULL AND rate_hold_until > now()
 ORDER BY name_lower, id`

// OrgHolds lists the held organizations (System; the Rate limits screen of
// Spec 8.6). It writes no audit row (a read). Design choice: the list has
// no pages (Spec 8.6 "ui.pageSize applies to each table with pages"): it
// is not a REST list with the cursor of Spec 7.2, and it holds only the
// installed organizations whose hold has not ended (Spec 6.7
// rate_hold_until > now()).
func (s *Service) OrgHolds(ctx context.Context, p *auth.Principal) ([]OrgHold, error) {
	out := []OrgHold{}
	err := s.run(ctx, p, "", func(c *call) error {
		if err := s.h.system(c); err != nil {
			return err
		}
		rows, err := s.h.pool.Query(ctx, orgHoldsSQL)
		if err != nil {
			return err
		}
		var o OrgHold
		_, err = pgx.ForEachRow(rows, []any{&o.Org, &o.Until}, func() error {
			out = append(out, o)
			return nil
		})
		return err
	})
	return out, err
}

const assignmentsSQL = `SELECT scope, target, queue_name, declared FROM plumbline.queue_assignment ORDER BY scope, target`

// ListAssignments lists every queue assignment (System; the "assignments"
// of the Queues and pools screen, Spec 8.6) in the order of kind and
// target. It writes no audit row (a read). Design choice: the list has no
// pages, as ListQueues: the REST API has no list of the assignments, and
// the number of rows is that of the explicit assignments (Spec 3.2.5).
func (s *Service) ListAssignments(ctx context.Context, p *auth.Principal) ([]QueueAssignment, error) {
	out := []QueueAssignment{}
	err := s.run(ctx, p, "", func(c *call) error {
		if err := s.h.system(c); err != nil {
			return err
		}
		rows, err := s.h.pool.Query(ctx, assignmentsSQL)
		if err != nil {
			return err
		}
		var a QueueAssignment
		_, err = pgx.ForEachRow(rows, []any{&a.Kind, &a.Target, &a.Queue, &a.Declared}, func() error {
			out = append(out, a)
			return nil
		})
		return err
	})
	return out, err
}

// PoolImages lists the pools of the About page and of the footer of the
// sign-in page (Spec 8.6) in the order of the configuration: the image, its
// digest (the part after @, CHK-08) and the CLI version of
// pool_state.renovate_version, nil while NULL ("pending"). It needs no
// principal: the sign-in page shows the CLI version of the default pool.
func (s *Service) PoolImages(ctx context.Context) ([]PoolImage, error) {
	h := s.h
	names := make([]string, 0, len(h.cfg.Pools))
	for _, p := range h.cfg.Pools {
		names = append(names, p.Name)
	}
	versions := map[string]*string{}
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var has bool
		if err := tx.QueryRow(ctx, poolStateExistsSQL).Scan(&has); err != nil || !has {
			return err
		}
		rows, err := tx.Query(ctx, poolStateSQL, names)
		if err != nil {
			return err
		}
		var (
			name, sum string
			version   *string
		)
		_, err = pgx.ForEachRow(rows, []any{&name, &sum, &version}, func() error {
			versions[name] = version
			return nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	out := make([]PoolImage, 0, len(h.cfg.Pools))
	for _, p := range h.cfg.Pools {
		_, digest, _ := strings.Cut(p.Image, "@")
		out = append(out, PoolImage{Name: p.Name, Image: p.Image, Digest: digest, RenovateVersion: versions[p.Name]})
	}
	return out, nil
}

// Enqueue is the Run job and Create/Rebase action (Spec 8.6, FR-UI-008):
// the enqueue of enqueueRepoJobPublic with repo:write or org:write on the
// repository, the bounds of checkedBranches of Spec 7.3.2, requested_by the
// subject of p, and the priority and the metric label of reason (web-ui for
// the UI). A scoped action writes no audit row (Spec 8.3). The UI checks
// ui.enableRunJob and the selection rules of Spec 8.6 before the call.
func (s *Service) Enqueue(ctx context.Context, p *auth.Principal, orgRepo string, branches []string, reason model.Reason) (EnqueueResult, error) {
	var out EnqueueResult
	if reason != model.ReasonWebUI && reason != model.ReasonAPIRequest {
		// Design choice: only the reasons of the API and UI paths (Spec 4.6,
		// U-02); any other value is a programming error (500).
		return out, fmt.Errorf("restapi: the enqueue reason %q is not web-ui or api-request", reason)
	}
	err := s.run(ctx, p, "enqueueRepoJobPublic", func(c *call) error {
		if err := checkOrgRepoName(orgRepo); err != nil {
			return err
		}
		if err := s.h.authorize(c, repoRequirementOf(enqueueRepoJobScopes, orgRepo)); err != nil {
			return err
		}
		res, err := s.h.enqueue(c, orgRepo, branches, false, enqueueRepoJobScopes, reason)
		out = EnqueueResult{JobID: res.JobID, Change: res.Change}
		return err
	})
	return out, err
}

// CancelJob is the cancel action of the Job log screen (cancelJob: repo:write
// or org:write); a job of another repository is job-not-found.
func (s *Service) CancelJob(ctx context.Context, p *auth.Principal, orgRepo string, id uuid.UUID) (CancelResult, error) {
	var out CancelResult
	err := s.run(ctx, p, opCancelJob, func(c *call) error {
		if err := checkOrgRepoName(orgRepo); err != nil {
			return err
		}
		if err := s.h.authorize(c, repoRequirementOf(cancelJobScopes, orgRepo)); err != nil {
			return err
		}
		res, err := s.h.cancel(c, id, orgRepo)
		if err == nil {
			out = CancelResult{JobID: id, State: res.State}
		}
		return err
	})
	return out, err
}

// OpenJobLog opens the log of record of a job of orgRepo (the download and
// the finished-log view of Spec 8.6): the rules of downloadJobLogsPublic
// (repo:read or org:write; EE-132). Its 404 answers are *apierr.Error with
// the codes of LogsNotFound: repo-not-installed, job-not-found (also for a
// job of another repository), log-not-found and log-expired (U-27). The
// caller closes the body.
func (s *Service) OpenJobLog(ctx context.Context, p *auth.Principal, orgRepo string, id uuid.UUID) (*logstore.JobLog, error) {
	var out *logstore.JobLog
	err := s.repoRead(ctx, p, "downloadJobLogsPublic", orgRepo, func(c *call) error {
		r, err := lookupRepoRow(ctx, s.h.pool, orgRepo)
		if err != nil {
			return err
		}
		if r == nil {
			return notFoundOr(c, errRepoNotFound())
		}
		out, err = s.h.openJobLog(c, id, false, r.ID)
		if miss, ok := errors.AsType[*logMiss](err); ok {
			return miss.apiError()
		}
		return err
	})
	return out, err
}

// queueOf reads the worker queue name after a change, for the answer of
// the service layer.
func (h *Handler) queueOf(c *call, name string) (*WorkerQueue, error) {
	list, err := h.listQueues(c, []string{name})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, apierr.New(apierr.CodeQueueNotFound, MessageQueueNotFound)
	}
	return &list[0], nil
}

// ListQueues is listWorkerQueues (System).
func (s *Service) ListQueues(ctx context.Context, p *auth.Principal) ([]WorkerQueue, error) {
	var out []WorkerQueue
	err := s.run(ctx, p, "listWorkerQueues", func(c *call) error {
		if err := s.h.system(c); err != nil {
			return err
		}
		var err error
		out, err = s.h.listQueues(c, nil)
		return err
	})
	return out, err
}

// CreateQueue is createWorkerQueue (System, audit queue.create): the rules
// of Spec 7.3.3, also declared-in-config for a queue of the configuration
// file. It returns the new queue.
func (s *Service) CreateQueue(ctx context.Context, p *auth.Principal, in QueueInput) (*WorkerQueue, error) {
	var out *WorkerQueue
	err := s.run(ctx, p, "createWorkerQueue", func(c *call) error {
		c.target = queueTarget(in.Name)
		if err := s.h.system(c); err != nil {
			return err
		}
		name, err := s.h.createQueue(c, CreateWorkerQueueRequest{Name: &in.Name, Description: &in.Description})
		if err != nil {
			return err
		}
		out, err = s.h.queueOf(c, name)
		return err
	})
	return out, err
}

// UpdateQueue is updateWorkerQueue (System, audit queue.update). It returns
// the queue after the change.
func (s *Service) UpdateQueue(ctx context.Context, p *auth.Principal, name string, in QueueUpdate) (*WorkerQueue, error) {
	var out *WorkerQueue
	err := s.run(ctx, p, "updateWorkerQueue", func(c *call) error {
		c.target = queueTarget(name)
		if err := s.h.system(c); err != nil {
			return err
		}
		if err := checkQueueName(c, name); err != nil {
			return err
		}
		if err := s.h.updateQueue(c, name, UpdateWorkerQueueRequest{Description: in.Description, Locked: in.Locked}); err != nil {
			return err
		}
		var err error
		out, err = s.h.queueOf(c, name)
		return err
	})
	return out, err
}

// DeleteQueue is deleteWorkerQueue (System, audit queue.delete).
func (s *Service) DeleteQueue(ctx context.Context, p *auth.Principal, name string) error {
	return s.run(ctx, p, "deleteWorkerQueue", func(c *call) error {
		c.target = queueTarget(name)
		if err := s.h.system(c); err != nil {
			return err
		}
		if err := checkQueueName(c, name); err != nil {
			return err
		}
		return s.h.deleteQueue(c, name)
	})
}

// AssignOrg is assignOrgQueue (System, audit assignment.set), with the
// check order of Spec 7.3.3: queue value, organization name, organization,
// queue, declared assignment, exec pool.
func (s *Service) AssignOrg(ctx context.Context, p *auth.Principal, org, queue string) error {
	return s.run(ctx, p, "assignOrgQueue", func(c *call) error {
		pathErr := checkOrgName(org)
		if pathErr == nil {
			c.target = orgTarget(s.h.storedOrgName(ctx, org), org)
		}
		if err := s.h.system(c); err != nil {
			return err
		}
		if err := checkAssignQueue(queue, false); err != nil {
			return err
		}
		c.details = map[string]any{"queue": queue}
		if pathErr != nil {
			return pathErr
		}
		return s.h.assignOrg(c, org, queue)
	})
}

// ClearOrg is clearOrgQueue (System, audit assignment.clear).
func (s *Service) ClearOrg(ctx context.Context, p *auth.Principal, org string) error {
	return s.run(ctx, p, "clearOrgQueue", func(c *call) error {
		pathErr := checkOrgName(org)
		if pathErr == nil {
			c.target = orgTarget(s.h.storedOrgName(ctx, org), org)
		}
		if err := s.h.system(c); err != nil {
			return err
		}
		if pathErr != nil {
			return pathErr
		}
		return s.h.clearOrg(c, org)
	})
}

// AssignRepo is assignRepoQueue (System, audit assignment.set): a named
// queue or main.
func (s *Service) AssignRepo(ctx context.Context, p *auth.Principal, orgRepo, queue string) error {
	return s.run(ctx, p, "assignRepoQueue", func(c *call) error {
		pathErr := checkOrgRepoName(orgRepo)
		if pathErr == nil {
			c.target = repoTarget(s.h.storedRepoName(ctx, orgRepo), orgRepo)
		}
		if err := s.h.system(c); err != nil {
			return err
		}
		if err := checkAssignQueue(queue, true); err != nil {
			return err
		}
		c.details = map[string]any{"queue": queue}
		if pathErr != nil {
			return pathErr
		}
		return s.h.assignRepo(c, orgRepo, queue)
	})
}

// ClearRepo is clearRepoQueue (System, audit assignment.clear).
func (s *Service) ClearRepo(ctx context.Context, p *auth.Principal, orgRepo string) error {
	return s.run(ctx, p, "clearRepoQueue", func(c *call) error {
		pathErr := checkOrgRepoName(orgRepo)
		if pathErr == nil {
			c.target = repoTarget(s.h.storedRepoName(ctx, orgRepo), orgRepo)
		}
		if err := s.h.system(c); err != nil {
			return err
		}
		if pathErr != nil {
			return pathErr
		}
		return s.h.clearRepo(c, orgRepo)
	})
}

// ListPools is listPools (System).
func (s *Service) ListPools(ctx context.Context, p *auth.Principal) ([]Pool, error) {
	var out []Pool
	err := s.run(ctx, p, opListPools, func(c *call) error {
		if err := s.h.system(c); err != nil {
			return err
		}
		var err error
		out, err = s.h.pools(c)
		return err
	})
	return out, err
}

// ListAPIKeys is listApiKeys (System).
func (s *Service) ListAPIKeys(ctx context.Context, p *auth.Principal) ([]APIKey, error) {
	var out []APIKey
	err := s.run(ctx, p, opListAPIKeys, func(c *call) error {
		if err := s.h.system(c); err != nil {
			return err
		}
		var err error
		out, err = s.h.apiKeys(c)
		return err
	})
	return out, err
}

// CreateAPIKey is createApiKey (System, audit api-key.create), with the
// checks of the request body of Spec 7.4 and the held scopes of Spec 8.3.
// The result holds the secret; the UI shows it one time (Spec 8.6).
func (s *Service) CreateAPIKey(ctx context.Context, p *auth.Principal, in APIKeyInput) (*APIKeyCreated, error) {
	var out *APIKeyCreated
	err := s.run(ctx, p, opCreateAPIKey, func(c *call) error {
		if err := s.h.system(c); err != nil {
			return err
		}
		scopes := in.Scopes
		if scopes == nil {
			scopes = []string{}
		}
		body := map[string]any{"name": in.Name, "scopes": scopes}
		if in.ExpiresIn != "" {
			body["expiresIn"] = in.ExpiresIn
		}
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		out, err = s.h.createKey(c, b)
		return err
	})
	return out, err
}

// RevokeAPIKey is revokeApiKey (System, audit api-key.revoke). It returns
// the revoked key.
func (s *Service) RevokeAPIKey(ctx context.Context, p *auth.Principal, id string) (*APIKey, error) {
	var out *APIKey
	err := s.run(ctx, p, opRevokeAPIKey, func(c *call) error {
		c.target = apiKeyTarget(id)
		if err := s.h.system(c); err != nil {
			return err
		}
		var err error
		out, err = s.h.revokeKey(c, id)
		return err
	})
	return out, err
}

// ListAudit is listAuditLog (System) with the parameter rules of Spec 7.4.
func (s *Service) ListAudit(ctx context.Context, p *auth.Principal, q AuditQuery) (Page[AuditItem], error) {
	var out Page[AuditItem]
	err := s.run(ctx, p, opListAudit, func(c *call) error {
		if err := s.h.system(c); err != nil {
			return err
		}
		v := cursorValues(q.Cursor)
		v.Set("limit", strconv.Itoa(pageLimit(q.Limit)))
		for key, val := range map[string]string{"actor": q.Actor, "action": q.Action} {
			if val != "" {
				v.Set(key, val)
			}
		}
		for key, t := range map[string]time.Time{"from": q.From, "to": q.To} {
			if !t.IsZero() {
				v.Set(key, formatCursorTime(t))
			}
		}
		a, err := parseAuditQuery(v)
		if err != nil {
			return err
		}
		out.Items, err = s.h.auditPage(c, a)
		out.Next = c.next
		return err
	})
	return out, err
}

// DepotStats is getDepotStats (System).
func (s *Service) DepotStats(ctx context.Context, p *auth.Principal) (*DepotStatsResponse, error) {
	var out *DepotStatsResponse
	err := s.run(ctx, p, opDepotStats, func(c *call) error {
		if err := s.h.system(c); err != nil {
			return err
		}
		var err error
		out, err = s.h.depotStats(c)
		return err
	})
	return out, err
}

// PurgeDepot is purgeDepotHttp (System, audit depot.purge), with the body
// checks of Spec 6.6: exactly one of url and host.
func (s *Service) PurgeDepot(ctx context.Context, p *auth.Principal, in DepotPurgeInput) (depotwire.PurgeResponse, error) {
	var out depotwire.PurgeResponse
	err := s.run(ctx, p, opDepotPurge, func(c *call) error {
		if err := s.h.system(c); err != nil {
			return err
		}
		if !s.h.cfg.Depot.HTTP.Enabled {
			return errDepotDisabled("depot.http.enabled")
		}
		body := map[string]string{}
		if in.URL != "" {
			body["url"] = in.URL
		}
		if in.Host != "" {
			body["host"] = in.Host
		}
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		out, err = s.h.purgeHTTP(c, b)
		return err
	})
	return out, err
}
