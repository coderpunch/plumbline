package restapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/coderpunch/plumbline/internal/apierr"
)

// The audit list of M3 (Spec 7.4 "Audit log").

// AuditItem is one audit item of Spec 7.4: one row of audit_log.
type AuditItem struct {
	ID        string          `json:"id"`
	At        Time            `json:"at"`
	Actor     string          `json:"actor"`
	ActorKind string          `json:"actorKind"`
	Action    string          `json:"action"`
	Target    *string         `json:"target"`
	Result    string          `json:"result"`
	Details   json.RawMessage `json:"details"`
}

// maxAuditFilterBytes is the longest actor or action value (Spec 7.4).
const maxAuditFilterBytes = 256

// auditListSQL is the keyset read of Spec 7.2 for the audit list: id,
// newest first. The primary key serves the keyset (Spec 7.4).
const auditListSQL = `SELECT id, at, actor, actor_kind, action, target, result, details
  FROM plumbline.audit_log
 WHERE ($1::text IS NULL OR actor = $1)
   AND ($2::text IS NULL OR action = $2)
   AND ($3::timestamptz IS NULL OR at >= $3)
   AND ($4::timestamptz IS NULL OR at < $4)
   AND ($5::bigint IS NULL OR id < $5)
 ORDER BY id DESC
 LIMIT $6`

// auditQuery is the query of a request after the checks of Spec 7.4.
type auditQuery struct {
	actor, action *string
	from, to      *time.Time
	limit         int
	after         *int64 // the keyset of the cursor
	filter        string // the canonical filter string of the cursor (Spec 7.2)
}

// parseAuditTime reads the timestamp query parameter key (Spec 7.4): nil
// without the parameter; each RFC 3339 form; any other value gets 400
// invalid-parameter.
//
// Design choice: RFC 3339 (section 5.6, NOTE) allows the separator and the
// zone letter in lower case, so they are upper-cased before the parse.
func parseAuditTime(q url.Values, key string) (*time.Time, error) {
	if !q.Has(key) {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, strings.ToUpper(q.Get(key)))
	if err != nil {
		return nil, apierr.Newf(apierr.CodeInvalidParameter, "%s must be an RFC 3339 timestamp", key)
	}
	return &t, nil
}

// parseAuditText reads the exact-match query parameter key (Spec 7.4): nil
// without the parameter; a value above 256 bytes gets 400 invalid-parameter.
//
// Design choice: a value that is not UTF-8, or that has NUL, also gets 400
// invalid-parameter: no text column can hold it, so no row matches it.
func parseAuditText(q url.Values, key string) (*string, error) {
	if !q.Has(key) {
		return nil, nil
	}
	v := q.Get(key)
	switch {
	case len(v) > maxAuditFilterBytes:
		return nil, apierr.Newf(apierr.CodeInvalidParameter, "%s must have at most %d bytes", key, maxAuditFilterBytes)
	case !isText(v):
		return nil, apierr.Newf(apierr.CodeInvalidParameter, "%s must be UTF-8 text without NUL", key)
	}
	return &v, nil
}

// parseAuditQuery applies the parameter rules of Spec 7.4 and Spec 7.2.
// The canonical filter string holds actor, action, from and to, each only
// when the request has it; from and to in the keyset form, so that two
// spellings of one time give one filter.
func parseAuditQuery(q url.Values) (auditQuery, error) {
	var a auditQuery
	var err error
	if a.limit, err = parseLimit(q, DefaultLimit); err != nil {
		return a, err
	}
	if a.actor, err = parseAuditText(q, "actor"); err != nil {
		return a, err
	}
	if a.action, err = parseAuditText(q, "action"); err != nil {
		return a, err
	}
	if a.from, err = parseAuditTime(q, "from"); err != nil {
		return a, err
	}
	if a.to, err = parseAuditTime(q, "to"); err != nil {
		return a, err
	}
	f := url.Values{}
	if a.actor != nil {
		f.Set("actor", *a.actor)
	}
	if a.action != nil {
		f.Set("action", *a.action)
	}
	if a.from != nil {
		f.Set("from", formatCursorTime(*a.from))
	}
	if a.to != nil {
		f.Set("to", formatCursorTime(*a.to))
	}
	a.filter = f.Encode()
	if q.Has("cursor") {
		k, err := DecodeCursor(q.Get("cursor"), opListAudit, a.filter, 1)
		if err != nil {
			return a, err
		}
		id, err := strconv.ParseInt(k[0], 10, 64)
		if err != nil || id < 1 {
			return a, apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
		}
		a.after = &id
	}
	return a, nil
}

// listAuditLog is GET /plumbline/v1/audit (Spec 7.4): 200 with the audit
// items of the page, newest first, with the limit and cursor rules and the
// headers Link and x-next-cursor of Spec 7.2. A from value after the to
// value gives an empty list (the SQL range is empty). A read writes no
// audit row (Spec 8.3).
func (h *Handler) listAuditLog(c *call) error {
	a, err := parseAuditQuery(c.r.URL.Query())
	if err != nil {
		return err
	}
	items, err := h.auditPage(c, a)
	if err != nil {
		return err
	}
	h.writeJSON(c, http.StatusOK, items)
	return nil
}

// auditPage reads one page of listAuditLog: the core of the REST operation
// and of the Audit screen of the UI (M4 Q-1). c.next gets the cursor of the
// next page.
func (h *Handler) auditPage(c *call, a auditQuery) ([]AuditItem, error) {
	ctx := c.ctx()
	items := []AuditItem{}
	err := h.readTx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, auditListSQL, a.actor, a.action, a.from, a.to, a.after, a.limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				id      int64
				at      time.Time
				it      AuditItem
				details []byte
			)
			if err := rows.Scan(&id, &at, &it.Actor, &it.ActorKind, &it.Action, &it.Target, &it.Result, &details); err != nil {
				return err
			}
			it.ID, it.At, it.Details = strconv.FormatInt(id, 10), Time(at), auditDetails(details)
			items = append(items, it)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return cutPage(c, opListAudit, a.filter, items, a.limit, func(it AuditItem) []string { return []string{it.ID} }), nil
}

// auditDetails is the field details of Spec 7.4: never null, {} if empty.
//
// Design choice: each writer stores a JSON object (Spec 8.3); a stored value
// that is not an object is answered as {}, so the field keeps its type.
func auditDetails(b []byte) json.RawMessage {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return json.RawMessage("{}")
	}
	return json.RawMessage(b)
}
