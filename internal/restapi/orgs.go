package restapi

// The organization reads of M3 (Spec 7.3.5, owner G3) and the helpers of
// the reporting reads: the list rule of Spec 8.4 (U-34), the keyset pages
// of Spec 7.2 and the typed decode of the stored JSON values (Spec 7.3.5).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// OrgMeta is the OA schema OrgMeta (OA:L2976-L3012). queueName is the
// organization assignment, or main (Spec 7.3.5). A NULL column is absent.
type OrgMeta struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Enabled        bool   `json:"enabled"`
	Suspended      bool   `json:"suspended"`
	QueueName      string `json:"queueName"`
	InstalledAt    *Time  `json:"installedAt,omitempty"`
	InstallationID *int64 `json:"installationId,omitempty"`
	RemovedAt      *Time  `json:"removedAt,omitempty"`
}

// orgRow is one org row of the reporting reads.
type orgRow struct {
	ID          int64
	Name        string
	NameLower   string
	Enabled     bool
	Suspended   bool
	QueueName   string
	InstalledAt *time.Time
	InstallID   *int64
	RemovedAt   *time.Time
	CreatedAt   time.Time
}

// meta is the OrgMeta of the row.
func (o orgRow) meta() OrgMeta {
	return OrgMeta{ID: strconv.FormatInt(o.ID, 10), Name: o.Name, Enabled: o.Enabled, Suspended: o.Suspended,
		QueueName: o.QueueName, InstalledAt: timePtr(o.InstalledAt), InstallationID: o.InstallID,
		RemovedAt: timePtr(o.RemovedAt)}
}

// orgSelect selects the orgRow columns. queueName follows the query of
// Spec 7.2 "Pagination".
const orgSelect = `SELECT o.id, o.name, o.name_lower, o.enabled, o.suspended, coalesce(qa.queue_name, 'main'),
       o.installed_at, o.installation_id, o.removed_at, o.created_at
  FROM plumbline.org o
  LEFT JOIN plumbline.queue_assignment qa ON qa.scope = 'org' AND qa.target = o.name_lower`

// orgLookupSQL finds an organization by its name, case-insensitively: the
// row with removed_at IS NULL first, then the newest id (Spec 7.2 rule 6).
const orgLookupSQL = orgSelect + `
 WHERE o.name_lower = lower($1)
 ORDER BY (o.removed_at IS NOT NULL), o.id DESC
 LIMIT 1`

func scanOrg(row pgx.Row, extra ...any) (orgRow, error) {
	var o orgRow
	err := row.Scan(append([]any{&o.ID, &o.Name, &o.NameLower, &o.Enabled, &o.Suspended, &o.QueueName,
		&o.InstalledAt, &o.InstallID, &o.RemovedAt, &o.CreatedAt}, extra...)...)
	return o, err
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// lookupOrg returns the organization of the name, or nil.
func lookupOrg(ctx context.Context, q querier, name string) (*orgRow, error) {
	if !isText(name) {
		return nil, nil // no row can have the name (M3 round 3 RPT-02)
	}
	o, err := scanOrg(q.QueryRow(ctx, orgLookupSQL, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// routeScopes are the scopes of the operation of c (Spec 8.4 "Permission
// matrix"): one of them is sufficient (EE-171).
func routeScopes(c *call) []auth.Scope {
	n, _ := auth.Permission(c.rt.method, c.rt.template)
	return n.AnyOf
}

// orgRequirement and repoRequirement are the requirements of an operation
// on one organization or one repository.
func orgRequirement(c *call, org string) auth.Requirement {
	return auth.Requirement{AnyOf: routeScopes(c), Org: org}
}

func repoRequirement(c *call, org, repo string) auth.Requirement {
	return auth.Requirement{AnyOf: routeScopes(c), Org: org, Repo: repo}
}

// notFoundOr returns notFound for a caller that holds a scope of the
// operation on every name (the server API secret, a static grant on *),
// else 403: Spec 8.4 "List filters" and Spec 7.2 org rule 5. An RBAC
// caller or a static grant for one name never learns whether a name has a
// row.
func notFoundOr(c *call, notFound error) error {
	if holdsEveryName(c.p, routeScopes(c)) {
		return notFound
	}
	return errForbidden{}
}

// MessageOrgNotFound is the message of org-not-found (Spec 7.2).
const MessageOrgNotFound = "no organization has this name"

func errOrgNotFound() error { return apierr.New(apierr.CodeOrgNotFound, MessageOrgNotFound) }

// listAccess is the U-34 rule of Spec 8.4 for a list operation: a
// principal without a static grant, without system and without platform
// RBAC gets 403. Each other principal gets the filtered list, which can be
// empty.
//
// A UI session has platform RBAC with a GitHub token: the mode github or a
// GitHub account link (Spec 8.4 "Grants of each principal", row "UI user").
func (h *Handler) listAccess(c *call) error {
	if h.listAllowed(c.p) {
		h.countCall(c, "ok")
		return nil
	}
	h.countCall(c, "denied")
	return errForbidden{}
}

// listAllowed is the U-34 test of listAccess: a static grant, system, or
// platform RBAC.
func (h *Handler) listAllowed(p *auth.Principal) bool {
	if p.System || len(p.Grants) > 0 || (p.Kind == auth.KindPlatformToken && h.cfg.RBAC.Enabled) {
		return true
	}
	if p.Kind == auth.KindUISession {
		_, _, ok := auth.PlatformToken(p)
		return ok
	}
	return false
}

// minFetch is the smallest batch of a filtered page read: a caller with
// few visible rows needs fewer queries.
const minFetch = 100

// collectVisible reads the rows of a list in keyset order through fetch
// and keeps those that keep accepts, until it has limit + 1 rows or the
// rows end. Spec 8.4 "List filters": the filter runs before the page cut,
// so a page has up to limit accessible items. fetch gets the last row read
// (nil for the start of the page) and the batch size. A keep error fails
// the whole list (Spec 8.4: one lookup failure fails the list).
func collectVisible[T any](limit int, fetch func(last *T, n int) ([]T, error), keep func(T) (bool, error)) ([]T, error) {
	var (
		out  []T
		last *T
	)
	for {
		n := min(max(limit+1-len(out), minFetch), MaxLimit+1)
		batch, err := fetch(last, n)
		if err != nil {
			return nil, err
		}
		for i := range batch {
			ok, err := keep(batch[i])
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, batch[i])
				if len(out) > limit {
					return out, nil
				}
			}
		}
		if len(batch) < n {
			return out, nil
		}
		last = &batch[len(batch)-1]
	}
}

// cutPage cuts rows (up to limit + 1) to limit and sets the headers of the
// next page with the keyset of the last row of the page (Spec 7.2).
// A service call keeps the cursor in c.next (Page.Next).
func cutPage[T any](c *call, op, filter string, rows []T, limit int, key func(T) []string) []T {
	if len(rows) > limit {
		c.next = EncodeCursor(op, filter, key(rows[limit-1]))
		if c.w != nil {
			SetNextPage(c.w.Header(), c.r, c.next)
		}
		rows = rows[:limit]
	}
	return rows
}

// filterString is the canonical filter string of a cursor (Spec 7.2): the
// query parameters that change the rows, as name/value pairs, encoded
// sorted by name.
func filterString(pairs ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Set(pairs[i], pairs[i+1])
	}
	return v.Encode()
}

// optionalText returns the value of the text query parameter key, or nil
// without it. A value that is not UTF-8 text, or that has U+0000, gets 400
// invalid-parameter (Spec 7.2 "Errors"): PostgreSQL refuses it, and no
// name holds it (M3 round 3 RPT-02, SEC-02; the rule of the audit filters,
// Spec 7.4).
func optionalText(q url.Values, key string) (*string, error) {
	if !q.Has(key) {
		return nil, nil
	}
	v := q.Get(key)
	if !isText(v) {
		return nil, apierr.Newf(apierr.CodeInvalidParameter, "%s must be UTF-8 text without NUL", key)
	}
	return &v, nil
}

// likePattern is the escaped LIKE operand of the q filter, or nil.
func likePattern(q *string) *string {
	if q == nil {
		return nil
	}
	v := escapeLike(*q)
	return &v
}

// nameKey is the keyset (name_lower or full_name_lower, id) of the lists
// by name (Spec 7.2).
type nameKey struct {
	Name string
	ID   int64
}

func (k nameKey) cursor() []string { return []string{k.Name, strconv.FormatInt(k.ID, 10)} }

// decodeNameKey reads the cursor of a list by name.
func decodeNameKey(q url.Values, op, filter string) (*nameKey, error) {
	if !q.Has("cursor") {
		return nil, nil
	}
	k, err := DecodeCursor(q.Get("cursor"), op, filter, 2)
	if err != nil {
		return nil, err
	}
	id, err := strconv.ParseInt(k[1], 10, 64)
	if err != nil {
		return nil, apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
	}
	return &nameKey{Name: k[0], ID: id}, nil
}

// keyArgs are the two keyset arguments of a page query: the last row read,
// else the cursor of the request, else NULL.
func keyArgs(last, cur *nameKey) (any, any) {
	switch {
	case last != nil:
		return last.Name, last.ID
	case cur != nil:
		return cur.Name, cur.ID
	}
	return nil, nil
}

// decodeStored decodes a stored JSON value of a report or a snapshot into v
// (Spec 7.3.5): ok is false for a value that does not have the expected
// shape (the JSON types, and then check), and the handler writes a warning
// to its log; the caller then answers the zero value of the schema. A NULL
// value (nil raw) is no warning.
func (h *Handler) decodeStored(c *call, what string, raw []byte, v any, check func() bool) bool {
	if raw == nil {
		return false
	}
	if err := json.Unmarshal(raw, v); err != nil || (check != nil && !check()) {
		h.log.Warn("a stored value does not have the shape of its schema; the answer has the zero value",
			"value", what, "operation", c.op(), "requestId", c.requestID())
		return false
	}
	return true
}

// getOrgs is GET /api/v1/orgs (EE-142, Spec 7.3.5): OrgMeta by name, A to
// Z, with q (a case-insensitive substring of the name), the state filter
// and the keyset (name_lower, id) of Spec 7.2. The list has only the
// organizations where the caller has org:write (U-34).
func (h *Handler) getOrgs(c *call) error {
	const op = "getOrgs"
	if err := h.listAccess(c); err != nil {
		return err
	}
	q := c.r.URL.Query()
	limit, err := parseLimit(q, DefaultLimit)
	if err != nil {
		return err
	}
	state, err := parseEnum(q, "state", orgStates, "installed")
	if err != nil {
		return err
	}
	search, err := optionalText(q, "q")
	if err != nil {
		return err
	}
	filter := filterString("state", state, "q", q.Get("q"))
	cur, err := decodeNameKey(q, op, filter)
	if err != nil {
		return err
	}
	// Spec 7.2 "Pagination": the query of getOrgs with the state filter of
	// Spec 7.3.5.
	sql := orgSelect + `
 WHERE ($1::text IS NULL OR o.name_lower LIKE '%' || lower($1) || '%' ESCAPE '\')
   AND ` + orgStateWhere(state) + `
   AND ($2::text IS NULL OR (o.name_lower, o.id) > ($2, $3::bigint))
 ORDER BY o.name_lower, o.id
 LIMIT $4`
	ctx := c.ctx()
	rows, err := collectVisible(limit, func(last *orgRow, n int) ([]orgRow, error) {
		var lk *nameKey
		if last != nil {
			lk = &nameKey{last.NameLower, last.ID}
		}
		k1, k2 := keyArgs(lk, cur)
		return queryOrgs(ctx, h, sql, likePattern(search), k1, k2, n)
	}, func(o orgRow) (bool, error) {
		return h.visible(c, auth.Requirement{AnyOf: routeScopes(c), Org: o.Name})
	})
	if err != nil {
		return err
	}
	rows = cutPage(c, op, filter, rows, limit, func(o orgRow) []string { return nameKey{o.NameLower, o.ID}.cursor() })
	out := make([]OrgMeta, 0, len(rows))
	for _, o := range rows {
		out = append(out, o.meta())
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// queryOrgs runs a query of orgRow rows on the pool.
func queryOrgs(ctx context.Context, h *Handler, sql string, args ...any) ([]orgRow, error) {
	rows, err := h.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []orgRow
	for rows.Next() {
		o, err := scanOrg(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// OrgInstallationStatusCounts is the OA schema of OrgReport.repositories
// (OA:L3128-L3140).
type OrgInstallationStatusCounts struct {
	Installed   int64 `json:"installed"`
	Uninstalled int64 `json:"uninstalled"`
	Total       int64 `json:"total"`
}

// RenovateRepositoryStatuses is the OA schema RenovateRepositoryStatuses
// (OA:L3152-L3183): one count for each of the 8 RepositoryStatus values,
// and total.
type RenovateRepositoryStatuses struct {
	Activated     int64 `json:"activated"`
	Disabled      int64 `json:"disabled"`
	Onboarded     int64 `json:"onboarded"`
	Onboarding    int64 `json:"onboarding"`
	Unknown       int64 `json:"unknown"`
	Failed        int64 `json:"failed"`
	ResourceLimit int64 `json:"resource-limit"`
	Timeout       int64 `json:"timeout"`
	Total         int64 `json:"total"`
}

// PullRequestSummary is the OA schema PullRequestSummary (OA:L3184-L3199).
type PullRequestSummary struct {
	Merged  int64 `json:"merged"`
	Open    int64 `json:"open"`
	Ignored int64 `json:"ignored"`
	Total   int64 `json:"total"`
}

// OrgReport is the OA schema OrgReport (OA:L3200-L3212).
type OrgReport struct {
	OrgMeta
	Repositories     OrgInstallationStatusCounts `json:"repositories"`
	RenovateStatuses RenovateRepositoryStatuses  `json:"renovateStatuses"`
	PullRequests     PullRequestSummary          `json:"pullRequests"`
}

// fillStatuses is renovateStatuses of Spec 7.3.5 from the stored
// status_counts of org_aggregate: each of the 8 OA statuses, with the
// count 0 for a status without repositories (Spec 7.6: status_counts has
// only the statuses that occur), and total as their sum. A key of an
// internal status adds to its EE status (new to unknown,
// kernel-out-of-memory to resource-limit; Spec 7.3.5 "Status values");
// the key total and any other key are not counts of a status.
func fillStatuses(counts map[string]int64) RenovateRepositoryStatuses {
	var s RenovateRepositoryStatuses
	for k, n := range counts {
		st := model.RepoStatus(k)
		if !st.Valid() {
			continue
		}
		switch st.EEStatus() {
		case model.RepoStatusActivated:
			s.Activated += n
		case model.RepoStatusDisabled:
			s.Disabled += n
		case model.RepoStatusOnboarded:
			s.Onboarded += n
		case model.RepoStatusOnboarding:
			s.Onboarding += n
		case model.RepoStatusUnknown:
			s.Unknown += n
		case model.RepoStatusFailed:
			s.Failed += n
		case model.RepoStatusResourceLimit:
			s.ResourceLimit += n
		case model.RepoStatusTimeout:
			s.Timeout += n
		}
	}
	s.Total = s.Activated + s.Disabled + s.Onboarded + s.Onboarding + s.Unknown + s.Failed + s.ResourceLimit + s.Timeout
	return s
}

// nonNegative reports whether each count is 0 or more.
func nonNegative(n ...int64) bool {
	for _, v := range n {
		if v < 0 {
			return false
		}
	}
	return true
}

const orgAggregateSQL = `SELECT repo_counts, status_counts, pr_counts FROM plumbline.org_aggregate WHERE org_id = $1`

// getOrgStats is GET /api/v1/orgs/{org} (EE-144, EE-151, Spec 7.3.5):
// OrgMeta with repositories, renovateStatuses and pullRequests from the
// org_aggregate row of the organization; an organization without a row has
// the value 0 for each count (Spec 7.3.5 LibYears rules). It needs org:write
// on the organization. A name without a row gives 404 org-not-found to a
// caller with a scope on every name, else 403 (Spec 7.2 org rule 5).
func (h *Handler) getOrgStats(c *call) error {
	name, err := SplitOrg(c.params[0], orgsPrefix, true)
	if err != nil {
		return err
	}
	if err := h.authorize(c, orgRequirement(c, name)); err != nil {
		return err
	}
	out, err := h.orgReport(c, name)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// orgReport reads the OrgReport of getOrgStats after the authorization:
// the core of the REST operation and of the Organization report of the UI
// (Spec 8.6; M4 Q-1).
func (h *Handler) orgReport(c *call, name string) (*OrgReport, error) {
	ctx := c.ctx()
	var (
		org                    *orgRow
		repoRaw, stRaw, prsRaw []byte
	)
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		if org, err = lookupOrg(ctx, tx, name); err != nil || org == nil {
			return err
		}
		err = tx.QueryRow(ctx, orgAggregateSQL, org.ID).Scan(&repoRaw, &stRaw, &prsRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if org == nil {
		return nil, notFoundOr(c, errOrgNotFound())
	}
	out := OrgReport{OrgMeta: org.meta()}
	var repos OrgInstallationStatusCounts
	if h.decodeStored(c, "org_aggregate.repo_counts", repoRaw, &repos, func() bool {
		return nonNegative(repos.Installed, repos.Uninstalled, repos.Total)
	}) {
		out.Repositories = repos
	}
	var counts map[string]int64
	if h.decodeStored(c, "org_aggregate.status_counts", stRaw, &counts, nil) {
		out.RenovateStatuses = fillStatuses(counts)
	}
	var prs PullRequestSummary
	if h.decodeStored(c, "org_aggregate.pr_counts", prsRaw, &prs, func() bool {
		return nonNegative(prs.Merged, prs.Open, prs.Ignored, prs.Total)
	}) {
		out.PullRequests = prs
	}
	return &out, nil
}
