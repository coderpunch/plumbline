package restapi

// The rate-limit operations of M3 (Spec 7.3.5, owner G3).

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// RateLimit is the OA schema RateLimit (OA:L3013-L3028).
type RateLimit struct {
	Limit     int64 `json:"limit"`
	Remaining int64 `json:"remaining"`
	Reset     int64 `json:"reset"`
	Used      int64 `json:"used"`
}

// GitHubRateLimitSnapshot is the OA schema GitHubRateLimitSnapshot
// (OA:L3029-L3045): resources has core and the other resources.
type GitHubRateLimitSnapshot struct {
	Resources map[string]RateLimit `json:"resources"`
	Rate      RateLimit            `json:"rate"`
}

// OrgRateLimitSnapshot is the OA schema OrgRateLimitSnapshot
// (OA:L3046-L3058).
type OrgRateLimitSnapshot struct {
	Snapshot  GitHubRateLimitSnapshot `json:"snapshot"`
	UpdatedAt Time                    `json:"updatedAt"`
	IsStale   bool                    `json:"isStale"`
}

// OrgRateLimitSnapshotItem is the OA schema OrgRateLimitSnapshotItem
// (OA:L3059-L3067).
type OrgRateLimitSnapshotItem struct {
	OrgRateLimitSnapshot
	Org string `json:"org"`
}

// coreUsageSQL is the core usage of Spec 7.3.5 as a numeric value of the
// stored snapshot s: used × 100 / limit of resources.core, 0 if limit is
// 0. Design choice: a value that is not a JSON number counts as 0, so the
// query never fails on a stored body; the nested CASE casts only numbers.
const coreUsageSQL = `CASE WHEN jsonb_typeof(s.snapshot #> '{resources,core,limit}') = 'number'
            AND jsonb_typeof(s.snapshot #> '{resources,core,used}') = 'number'
       THEN CASE WHEN (s.snapshot #>> '{resources,core,limit}')::numeric = 0 THEN 0::numeric
                 ELSE (s.snapshot #>> '{resources,core,used}')::numeric * 100
                      / (s.snapshot #>> '{resources,core,limit}')::numeric END
       ELSE 0::numeric END`

// rateLimitsSQL is the page of getOrgRateLimitSnapshots (Spec 7.2 and
// Spec 7.3.5): the organizations of the state filter (inserted with the
// keyset and the order by the caller) with a snapshot of their current
// installation (an organization without one is omitted), with q,
// usagePercentage ($2: usage at or above) and stale ($3: updated_at before
// $4 = now − staleAfter).
const rateLimitsSQL = `SELECT x.id, x.name, x.name_lower, x.snapshot, x.updated_at, x.usage::text
  FROM (SELECT o.id, o.name, o.name_lower, s.snapshot, s.updated_at, ` + coreUsageSQL + ` AS usage
          FROM plumbline.org o
          JOIN plumbline.rate_limit_snapshot s ON s.org_id = o.id AND s.installation_id = o.installation_id
         WHERE %s
           AND ($1::text IS NULL OR o.name_lower LIKE '%%' || lower($1) || '%%' ESCAPE '\')) x
 WHERE ($2::numeric IS NULL OR x.usage >= $2)
   AND ($3::boolean IS NULL OR (x.updated_at < $4::timestamptz) = $3)
   AND %s
 ORDER BY %s
 LIMIT $7`

// The keyset and the order of the two sorts (Spec 7.2 table): (name_lower,
// id), or (usage descending, name_lower, id) with sort=usage; $5 and $6
// are name_lower and id, $8 is the usage as numeric text (only with
// sort=usage).
const (
	rateKeyName   = `($5::text IS NULL OR (x.name_lower, x.id) > ($5, $6::bigint))`
	rateOrderName = `x.name_lower, x.id`
	rateKeyUsage  = `($5::text IS NULL OR x.usage < $8::text::numeric
        OR (x.usage = $8::text::numeric AND (x.name_lower, x.id) > ($5, $6::bigint)))`
	rateOrderUsage = `x.usage DESC, x.name_lower, x.id`
)

// rateRow is one row of getOrgRateLimitSnapshots.
type rateRow struct {
	ID        int64
	Name      string
	NameLower string
	Raw       []byte
	UpdatedAt time.Time
	Usage     string // canonical numeric text (Spec 7.2)
}

// rateKey is the keyset of a page; Usage is "" for the sort by name.
type rateKey struct {
	nameKey
	Usage string
}

func (k rateKey) cursor(byUsage bool) []string {
	if byUsage {
		return append([]string{k.Usage}, k.nameKey.cursor()...)
	}
	return k.nameKey.cursor()
}

// canonicalNumericRe is the text that PostgreSQL writes for x.usage::text
// (Q-48: the cursor holds the canonical numeric text of usage): an
// optional minus sign, digits without a leading zero, and an optional
// fraction. The SQL never gives NaN or Infinity (coreUsageSQL casts only
// JSON numbers). Any other value, such as the hexadecimal float 0x1p-2
// that strconv.ParseFloat takes and numeric refuses, is not a cursor of
// the server: 400 invalid-cursor (Spec 7.2), not a query error. The 1024
// byte bound of a cursor keeps the value within the numeric range.
var canonicalNumericRe = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)

// decodeRateKey reads the cursor of getOrgRateLimitSnapshots.
func decodeRateKey(raw, op, filter string, byUsage bool) (*rateKey, error) {
	want := 2
	if byUsage {
		want = 3
	}
	k, err := DecodeCursor(raw, op, filter, want)
	if err != nil {
		return nil, err
	}
	var out rateKey
	if byUsage {
		out.Usage, k = k[0], k[1:]
		if !canonicalNumericRe.MatchString(out.Usage) {
			return nil, apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
		}
	}
	id, err := strconv.ParseInt(k[1], 10, 64)
	if err != nil {
		return nil, apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
	}
	out.nameKey = nameKey{Name: k[0], ID: id}
	return &out, nil
}

// snapshot decodes a stored GET /rate_limit body (Spec 7.3.5). A body
// without resources.core, or with a value that is not an integer, gives
// the zero value of the schema and a warning in the log.
func (h *Handler) snapshot(c *call, raw []byte) GitHubRateLimitSnapshot {
	var s GitHubRateLimitSnapshot
	if !h.decodeStored(c, "rate_limit_snapshot.snapshot", raw, &s, func() bool {
		_, ok := s.Resources["core"]
		return ok
	}) {
		return GitHubRateLimitSnapshot{Resources: map[string]RateLimit{"core": {}}}
	}
	return s
}

// isStale is the rule of Spec 7.3.5 (U-51): updatedAt is older than
// rateLimits.github.staleAfter.
func (h *Handler) isStale(updatedAt time.Time) bool {
	return h.now().Sub(updatedAt) > h.cfg.RateLimits.GitHub.StaleAfter
}

// getOrgRateLimitSnapshots is GET /api/v1/orgs/-/rate-limit (EE-139,
// Spec 7.3.5): the stored snapshot of each organization with the filters
// state, q, usagePercentage and stale, by name, or with sort=usage by the
// highest core usage first, and the keyset of Spec 7.2. The list has only
// the organizations where the caller has org:read (Spec 8.4); a principal
// without any grant gets 403 (U-34).
func (h *Handler) getOrgRateLimitSnapshots(c *call) error {
	const op = "getOrgRateLimitSnapshots"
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
	usage, err := parseNumber(q, "usagePercentage", 0, 100)
	if err != nil {
		return err
	}
	stale, err := parseBool(q, "stale")
	if err != nil {
		return err
	}
	sort, err := parseEnum(q, "sort", []string{"usage"}, "")
	if err != nil {
		return err
	}
	byUsage := sort == "usage"
	// Spec 7.2: the filter string holds sort, state, q, usagePercentage
	// and stale, each in a canonical form.
	var usageText, staleText string
	if usage != nil {
		usageText = strconv.FormatFloat(*usage, 'g', -1, 64)
	}
	if stale != nil {
		staleText = strconv.FormatBool(*stale)
	}
	text, err := optionalText(q, "q")
	if err != nil {
		return err
	}
	filter := filterString("sort", sort, "state", state, "q", q.Get("q"), "usagePercentage", usageText,
		"stale", staleText)
	var cur *rateKey
	if q.Has("cursor") {
		if cur, err = decodeRateKey(q.Get("cursor"), op, filter, byUsage); err != nil {
			return err
		}
	}
	out, err := h.rateSnapshots(c, rateQuery{state: state, search: likePattern(text), usage: usage, stale: stale,
		byUsage: byUsage, cur: cur, limit: limit, op: op, filter: filter})
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, out)
	return nil
}

// rateQuery is the checked query of getOrgRateLimitSnapshots.
type rateQuery struct {
	state   string
	search  *string // the escaped LIKE operand of q
	usage   *float64
	stale   *bool
	byUsage bool
	cur     *rateKey
	limit   int
	op      string
	filter  string
}

// rateSnapshots reads one page of getOrgRateLimitSnapshots after listAccess,
// with the organizations where the caller has org:read (Spec 8.4): the core
// of the REST operation and of the Rate limits screen of the UI (M4 Q-1).
// c.next gets the cursor of the next page.
func (h *Handler) rateSnapshots(c *call, q rateQuery) ([]OrgRateLimitSnapshotItem, error) {
	key, order := rateKeyName, rateOrderName
	if q.byUsage {
		key, order = rateKeyUsage, rateOrderUsage
	}
	sql := fmt.Sprintf(rateLimitsSQL, orgStateWhere(q.state), key, order)
	staleBefore := h.now().Add(-h.cfg.RateLimits.GitHub.StaleAfter)
	ctx := c.ctx()
	rows, err := collectVisible(q.limit, func(last *rateRow, n int) ([]rateRow, error) {
		k := q.cur
		if last != nil {
			k = &rateKey{nameKey: nameKey{last.NameLower, last.ID}, Usage: last.Usage}
		}
		var k1, k2, k3 any
		if k != nil {
			k1, k2, k3 = k.Name, k.ID, k.Usage
		}
		args := []any{q.search, q.usage, q.stale, staleBefore, k1, k2, n}
		if q.byUsage {
			args = append(args, k3)
		}
		return h.queryRates(ctx, sql, args...)
	}, func(r rateRow) (bool, error) {
		return h.visible(c, auth.Requirement{AnyOf: routeScopes(c), Org: r.Name})
	})
	if err != nil {
		return nil, err
	}
	rows = cutPage(c, q.op, q.filter, rows, q.limit, func(r rateRow) []string {
		return rateKey{nameKey: nameKey{r.NameLower, r.ID}, Usage: r.Usage}.cursor(q.byUsage)
	})
	out := make([]OrgRateLimitSnapshotItem, 0, len(rows))
	for _, r := range rows {
		out = append(out, OrgRateLimitSnapshotItem{Org: r.Name, OrgRateLimitSnapshot: OrgRateLimitSnapshot{
			Snapshot: h.snapshot(c, r.Raw), UpdatedAt: Time(r.UpdatedAt), IsStale: h.isStale(r.UpdatedAt),
		}})
	}
	return out, nil
}

func (h *Handler) queryRates(ctx context.Context, sql string, args ...any) ([]rateRow, error) {
	rows, err := h.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rateRow
	for rows.Next() {
		var r rateRow
		if err := rows.Scan(&r.ID, &r.Name, &r.NameLower, &r.Raw, &r.UpdatedAt, &r.Usage); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// rateLimitSQL reads the snapshot of the current installation of one
// organization row (Spec 7.3.5: a snapshot of another installation counts
// as no snapshot).
const rateLimitSQL = `SELECT s.snapshot, s.updated_at
  FROM plumbline.org o
  JOIN plumbline.rate_limit_snapshot s ON s.org_id = o.id AND s.installation_id = o.installation_id
 WHERE o.id = $1`

// getOrgRateLimitSnapshot is GET /api/v1/orgs/{org}/-/rate-limit (EE-140,
// Spec 7.3.5): the stored snapshot of the organization with isStale, or
// 204 without a snapshot. It needs org:read. A name without a row gives
// 404 org-not-found to a caller with a scope on every name, else 403
// (Spec 7.2 org rule 5).
func (h *Handler) getOrgRateLimitSnapshot(c *call) error {
	name, err := SplitOrg(c.params[0], orgsPrefix, false)
	if err != nil {
		return err
	}
	if err := h.authorize(c, orgRequirement(c, name)); err != nil {
		return err
	}
	ctx := c.ctx()
	var (
		org *orgRow
		raw []byte
		at  time.Time
	)
	found := false
	err = h.readTx(ctx, func(tx pgx.Tx) error {
		var err error
		if org, err = lookupOrg(ctx, tx, name); err != nil || org == nil {
			return err
		}
		err = tx.QueryRow(ctx, rateLimitSQL, org.ID).Scan(&raw, &at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		found = err == nil
		return err
	})
	if err != nil {
		return err
	}
	if org == nil {
		return notFoundOr(c, errOrgNotFound())
	}
	if !found {
		c.w.WriteHeader(http.StatusNoContent)
		return nil
	}
	h.writeJSON(c, http.StatusOK, OrgRateLimitSnapshot{Snapshot: h.snapshot(c, raw), UpdatedAt: Time(at),
		IsStale: h.isStale(at)})
	return nil
}
