package restapi

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// auditItemBody decodes one audit item with the timestamps as strings.
type auditItemBody struct {
	ID        string         `json:"id"`
	At        string         `json:"at"`
	Actor     string         `json:"actor"`
	ActorKind string         `json:"actorKind"`
	Action    string         `json:"action"`
	Target    *string        `json:"target"`
	Result    string         `json:"result"`
	Details   map[string]any `json:"details"`
}

// seedAudit writes six audit rows, one minute apart from 10:00, oldest
// first, and returns their ids.
func seedAudit(t *testing.T, e *env) []int64 {
	t.Helper()
	e.Exec(t, `INSERT INTO plumbline.audit_log (at, actor, actor_kind, action, target, result, details) VALUES
  ('2026-12-05T10:00:00Z', 'server-secret', 'server-secret', 'queue.create', 'queue:batch', 'ok', '{"description": "Batch"}'),
  ('2026-12-05T10:01:00Z', 'api-key:3f9c0a7e5d1b2c48', 'api-key', 'queue.update', 'queue:batch', 'failed', '{"code": "queue-not-found"}'),
  ('2026-12-05T10:02:00.5Z', 'server-secret', 'server-secret', 'sync.request', NULL, 'ok', '{}'),
  ('2026-12-05T10:03:00Z', 'unknown', 'api-key', 'api-key.check-failed', 'api-key:unknown', 'denied', '{"cause": "unknown"}'),
  ('2026-12-05T10:04:00Z', 'github:42', 'github', 'queue.create', NULL, 'denied', '{}'),
  ('2026-12-05T10:05:00Z', 'server-secret', 'server-secret', 'queue.create', 'queue:other', 'ok', '{"locked": true}')`)
	rows := g5Audits(t, e, "")
	ids := make([]int64, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids
}

func auditPage(t *testing.T, e *env, query string) ([]auditItemBody, string, string) {
	t.Helper()
	w := do(e.strict, "GET", "/plumbline/v1/audit"+query, "", authBearer)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("%s: %d %s", query, w.Code, w.Body.String())
	}
	checkContract(t, opListAudit, w)
	return decode[[]auditItemBody](t, w), w.Header().Get(HeaderNextCursor), w.Header().Get("Link")
}

func idsOf(items []auditItemBody) string {
	var s []string
	for _, it := range items {
		s = append(s, it.ID)
	}
	return strings.Join(s, ",")
}

func idList(ids ...int64) string {
	var s []string
	for _, id := range ids {
		s = append(s, strconv.FormatInt(id, 10))
	}
	return strings.Join(s, ",")
}

// Spec 7.4 "Audit log": 200 with the audit items, newest first (id), with
// every field of the table: id as a decimal string, at in the form of Spec
// 7.2, target null without a single object, details never null. A read
// writes no audit row (Spec 8.3); without rows the answer is [].
func TestAuditListFields(t *testing.T) {
	e := newEnv(t)
	if items, next, _ := auditPage(t, e, ""); len(items) != 0 || next != "" {
		t.Fatalf("empty table: %+v %q", items, next)
	}
	ids := seedAudit(t, e)
	w := do(e.ee, "GET", "/plumbline/v1/audit", "", authBearer)
	if w.Code != 200 || w.Header().Get(HeaderEEVersion) != "" {
		t.Fatalf("ee mode: %d, Renovate-EE-Version %q (the extension API is always strict)", w.Code, w.Header().Get(HeaderEEVersion))
	}
	var raw []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 6 || len(raw[0]) != 8 {
		t.Fatalf("items %v", raw)
	}
	items, next, link := auditPage(t, e, "")
	if next != "" || link != "" {
		t.Fatalf("one page has no next page: %q %q", next, link)
	}
	if idsOf(items) != idList(ids[5], ids[4], ids[3], ids[2], ids[1], ids[0]) {
		t.Fatalf("order %s", idsOf(items))
	}
	s := items[3]
	if s.At != "2026-12-05T10:02:00.500Z" || s.Actor != "server-secret" || s.ActorKind != "server-secret" ||
		s.Action != "sync.request" || s.Target != nil || s.Result != "ok" || s.Details == nil || len(s.Details) != 0 {
		t.Fatalf("item %+v", s)
	}
	f := items[4]
	if strOf(f.Target) != "queue:batch" || f.Result != "failed" || f.Details["code"] != "queue-not-found" || f.ActorKind != "api-key" {
		t.Fatalf("item %+v", f)
	}
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log`); n != 6 {
		t.Fatalf("a read wrote audit rows: %d", n)
	}
}

// Spec 7.4 "Audit log" filters: actor and action match exactly; from keeps
// the items at or after the value, to the items before it; from and to
// accept each RFC 3339 form; a from value after the to value gives an empty
// list.
func TestAuditListFilters(t *testing.T) {
	e := newEnv(t)
	ids := seedAudit(t, e)
	for _, tc := range []struct{ name, query, want string }{
		{"actor", "?actor=server-secret", idList(ids[5], ids[2], ids[0])},
		{"actor exact", "?actor=server", ""},
		{"empty actor", "?actor=", ""},
		{"action", "?action=queue.create", idList(ids[5], ids[4], ids[0])},
		{"actor and action", "?actor=server-secret&action=queue.create", idList(ids[5], ids[0])},
		{"from is inclusive", "?from=2026-12-05T10:03:00Z", idList(ids[5], ids[4], ids[3])},
		{"to is exclusive", "?to=2026-12-05T10:03:00Z", idList(ids[2], ids[1], ids[0])},
		{"from and to", "?from=2026-12-05T10:01:00Z&to=2026-12-05T10:03:00Z", idList(ids[2], ids[1])},
		{"offset form", "?from=" + url.QueryEscape("2026-12-05T11:04:00+01:00"), idList(ids[5], ids[4])},
		{"fraction", "?to=2026-12-05T10:02:00.4Z", idList(ids[1], ids[0])},
		{"lower case", "?from=2026-12-05t10:05:00z", idList(ids[5])},
		{"from after to", "?from=2026-12-05T10:04:00Z&to=2026-12-05T10:01:00Z", ""},
	} {
		items, next, _ := auditPage(t, e, tc.query)
		if idsOf(items) != tc.want || next != "" {
			t.Errorf("%s: %s, want %s (next %q)", tc.name, idsOf(items), tc.want, next)
		}
	}
}

// Spec 7.4 and Spec 7.2: a from or to value that is not a timestamp and an
// actor or action value above 256 bytes get 400 invalid-parameter; a bad
// limit gets 400 invalid-limit with "Invalid limit".
func TestAuditListBadParameters(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct{ query, code string }{
		{"?from=yesterday", "invalid-parameter"},
		{"?to=2026-12-05", "invalid-parameter"},
		{"?from=", "invalid-parameter"},
		{"?to=2026-12-05T10:00:00", "invalid-parameter"},
		{"?actor=" + strings.Repeat("a", 257), "invalid-parameter"},
		{"?action=" + strings.Repeat("a", 257), "invalid-parameter"},
		{"?actor=a%00b", "invalid-parameter"},
		{"?action=%ff", "invalid-parameter"},
		{"?limit=0", "invalid-limit"},
		{"?limit=x", "invalid-limit"},
	} {
		w := do(e.strict, "GET", "/plumbline/v1/audit"+tc.query, "", authBearer)
		b := wantError(t, w, 400, tc.code)
		checkContract(t, opListAudit, w)
		if tc.code == "invalid-limit" && b.Message != MessageInvalidLimit {
			t.Errorf("%s: message %q", tc.query, b.Message)
		}
	}
	// 256 bytes are valid.
	if items, _, _ := auditPage(t, e, "?actor="+strings.Repeat("a", 256)); len(items) != 0 {
		t.Fatalf("items %+v", items)
	}
}

// Spec 7.2 "Pagination" for the audit list (keyset id, newest first): a
// page of limit items has Link (the request with only cursor changed) and
// x-next-cursor; the last page has neither; the cursor is bound to the
// operation and to the filters (another filter, a cursor of another
// operation, a cursor that does not decode or a cursor above 1024 bytes
// get 400 invalid-cursor with "Invalid cursor"). Two spellings of one time
// are one filter.
func TestAuditListPages(t *testing.T) {
	e := newEnv(t)
	ids := seedAudit(t, e)
	items, next, link := auditPage(t, e, "?limit=4&from=2026-12-05T10:00:00Z")
	if idsOf(items) != idList(ids[5], ids[4], ids[3], ids[2]) || next == "" {
		t.Fatalf("page 1: %s %q", idsOf(items), next)
	}
	wantLink := "</plumbline/v1/audit?cursor=" + next + "&from=2026-12-05T10%3A00%3A00Z&limit=4>; rel=\"next\""
	if link != wantLink {
		t.Fatalf("Link %q, want %q", link, wantLink)
	}
	items, next2, link2 := auditPage(t, e, "?limit=4&from=2026-12-05T10:00:00Z&cursor="+next)
	if idsOf(items) != idList(ids[1], ids[0]) || next2 != "" || link2 != "" {
		t.Fatalf("page 2: %s %q %q", idsOf(items), next2, link2)
	}
	// Another spelling of the same from keeps the cursor valid.
	if items, _, _ := auditPage(t, e, "?limit=4&from="+url.QueryEscape("2026-12-05T11:00:00+01:00")+"&cursor="+next); idsOf(items) != idList(ids[1], ids[0]) {
		t.Fatalf("page 2 with another spelling: %s", idsOf(items))
	}
	// An exact page boundary: the last full page has a cursor, the next is empty.
	items, next3, _ := auditPage(t, e, "?limit=3&action=queue.create")
	if len(items) != 3 || next3 != "" {
		t.Fatalf("exact page: %s %q", idsOf(items), next3)
	}
	for _, q := range []string{
		"?limit=4&cursor=" + next,                           // the filter changed
		"?limit=4&from=2026-12-05T10:01:00Z&cursor=" + next, // another from
		"?cursor=" + EncodeCursor("getOrgs", "from=2026-12-05T10%3A00%3A00Z", []string{"5"}),
		"?cursor=" + EncodeCursor(opListAudit, "", []string{"x"}),
		"?cursor=" + EncodeCursor(opListAudit, "", []string{"1", "2"}),
		"?cursor=!!",
		"?cursor=",
		"?cursor=" + strings.Repeat("a", 1025),
	} {
		b := wantError(t, do(e.strict, "GET", "/plumbline/v1/audit"+q, "", authBearer), 400, "invalid-cursor")
		if b.Message != MessageInvalidCursor {
			t.Errorf("%s: message %q", q, b.Message)
		}
	}
}

// Spec 7.4 and Spec 8.4: the audit list needs system; a caller without it
// gets 403 and the read writes no audit row.
func TestAuditListNeedsSystem(t *testing.T) {
	e := newEnv(t)
	h := g5Handler(e, "strict", nil, keyPrincipal(t, "3f9c0a7e5d1b2c48", "org:write@*"))
	wantError(t, do(h, "GET", "/plumbline/v1/audit", "", "Bearer x"), 403, "")
	if n := e.Int(t, `SELECT count(*) FROM plumbline.audit_log`); n != 0 {
		t.Fatalf("%d audit rows", n)
	}
	h = g5Handler(e, "strict", nil, keyPrincipal(t, "3f9c0a7e5d1b2c48", "system"))
	if w := do(h, "GET", "/plumbline/v1/audit", "", "Bearer x"); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
