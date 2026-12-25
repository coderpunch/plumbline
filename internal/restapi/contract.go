package restapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/restapi/auth"
)

// TimeFormat is the wire form of every timestamp (Spec 7.2 "Timestamps and
// identifiers", EE-107): RFC 3339 in UTC with the suffix Z and milliseconds.
const TimeFormat = "2006-01-02T15:04:05.000Z"

// Time is a timestamp of a response body. A nil *Time is JSON null, or an
// absent field with omitempty.
type Time time.Time

// MarshalJSON implements json.Marshaler with TimeFormat.
func (t Time) MarshalJSON() ([]byte, error) {
	return []byte(`"` + FormatTime(time.Time(t)) + `"`), nil
}

// FormatTime formats t in TimeFormat (Spec 7.2).
func FormatTime(t time.Time) string { return t.UTC().Format(TimeFormat) }

// timePtr converts a nullable column to a nullable wire timestamp.
func timePtr(t *time.Time) *Time {
	if t == nil {
		return nil
	}
	v := Time(*t)
	return &v
}

// SplitOrgRepo splits an escaped request path after prefix (Spec 7.2 "Paths
// and the orgRepo parameter", EE-108). prefix is, for example,
// "/api/v1/repos/" or "/api/v1beta1/repos/". It returns the decoded orgRepo
// and the decoded segments after "/-/".
//
// The rules: the text between prefix and the first "/-/" is orgRepo (rule
// 2); without "/-/", orgRepo is the rest of the path (rule 3). Each segment
// is decoded one time (rule 1). orgRepo must have two or more segments, and
// no segment may be empty or "-" (rule 5); else the error is a 400
// invalid-org-repo. A path without prefix is an invalid-org-repo too.
func SplitOrgRepo(escapedPath, prefix string) (orgRepo string, rest []string, err error) {
	if !strings.HasPrefix(escapedPath, prefix) {
		return "", nil, invalidOrgRepo()
	}
	tail := escapedPath[len(prefix):]
	head, after, found := strings.Cut(tail, "/-/")
	if found {
		for _, s := range strings.Split(after, "/") {
			d, err := url.PathUnescape(s)
			if err != nil {
				return "", nil, apierr.New(apierr.CodeInvalidParameter, "a path segment is not a valid escaped segment")
			}
			rest = append(rest, d)
		}
	}
	orgRepo, err = decodeOrgRepo(strings.Split(head, "/"))
	if err != nil {
		return "", nil, err
	}
	return orgRepo, rest, nil
}

// isText reports whether a value from the client is UTF-8 text without
// U+0000. PostgreSQL refuses any other value in a text parameter (SQLSTATE
// 22021), and no text column holds it, so no row can match it (M3 round 3
// RPT-02, SEC-02; the rule of the audit filters, Spec 7.4).
func isText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

// decodeOrgRepo decodes each escaped segment one time and applies rule 5.
//
// Design choice: a decoded segment that is not text (isText) also gets 400
// invalid-org-repo: no name has it, and the value must not reach the
// database (Spec 7.2 "Errors": 500 is only for an internal fault).
func decodeOrgRepo(escaped []string) (string, error) {
	if len(escaped) < 2 {
		return "", invalidOrgRepo()
	}
	out := make([]string, len(escaped))
	for i, s := range escaped {
		d, err := url.PathUnescape(s)
		if err != nil || d == "" || d == "-" || !isText(d) {
			return "", invalidOrgRepo()
		}
		out[i] = d
	}
	return strings.Join(out, "/"), nil
}

func invalidOrgRepo() *apierr.Error {
	return apierr.New(apierr.CodeInvalidOrgRepo, "orgRepo must have two or more segments, and no segment may be empty or -")
}

// Cursor limits and format (Spec 7.2 "Pagination").
const (
	cursorVersion  = 1
	maxCursorBytes = 1024
	// MessageInvalidCursor is the message of each refused cursor (Spec 7.2).
	MessageInvalidCursor = "Invalid cursor"
	// HeaderNextCursor is the extension header of the next page (Spec 7.2).
	HeaderNextCursor = "x-next-cursor"
)

// cursorBody is the JSON of a cursor (Spec 7.2): v the format version, op
// the operationId of the first page, k the keyset values of the last row of
// the page, f the first 16 hex digits of the SHA-256 of the canonical
// filter string.
type cursorBody struct {
	V  int      `json:"v"`
	Op string   `json:"op"`
	K  []string `json:"k"`
	F  string   `json:"f"`
}

// filterHash is the field f of a cursor (Spec 7.2).
func filterHash(filter string) string {
	sum := sha256.Sum256([]byte(filter))
	return hex.EncodeToString(sum[:])[:16]
}

// EncodeCursor returns the opaque cursor of the page after the row with the
// keyset values k, for the operation op and the canonical filter string
// filter (Spec 7.2): base64url without padding of the JSON.
func EncodeCursor(op, filter string, k []string) string {
	b, _ := json.Marshal(cursorBody{V: cursorVersion, Op: op, K: k, F: filterHash(filter)})
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeCursor returns the keyset values of a cursor of op with filter. A
// cursor that is longer than 1024 bytes, that does not decode, that has
// another version, another op, another f or not want keyset values gets
// 400 invalid-cursor with the message "Invalid cursor" (Spec 7.2).
func DecodeCursor(cursor, op, filter string, want int) ([]string, error) {
	bad := apierr.New(apierr.CodeInvalidCursor, MessageInvalidCursor)
	if cursor == "" || len(cursor) > maxCursorBytes {
		return nil, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return nil, bad
	}
	var c cursorBody
	if apierr.DecodeStrictBytes(raw, &c) != nil {
		return nil, bad
	}
	if c.V != cursorVersion || c.Op != op || c.F != filterHash(filter) || len(c.K) != want {
		return nil, bad
	}
	// The cursor is not signed: a keyset value with U+0000 does not decode
	// to a keyset of a row (M3 round 3 RPT-02, SEC-02).
	if slices.ContainsFunc(c.K, func(k string) bool { return !isText(k) }) {
		return nil, bad
	}
	return c.K, nil
}

// SetNextPage sets the two headers of a next page (Spec 7.2): Link with
// the relative URL of the request with only cursor changed, and
// x-next-cursor. The last page sets none of them.
func SetNextPage(h http.Header, r *http.Request, cursor string) {
	q := r.URL.Query()
	q.Set("cursor", cursor)
	h.Set("Link", "<"+r.URL.EscapedPath()+"?"+q.Encode()+`>; rel="next"`)
	h.Set(HeaderNextCursor, cursor)
}

// formatCursorTime is the keyset form of a timestamp: RFC 3339 with the
// microseconds of PostgreSQL, so that a page boundary is exact.
func formatCursorTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseCursorTime(s string) (time.Time, error) { return time.Parse(time.RFC3339Nano, s) }

// The limit rule of Spec 7.2 "Pagination" (EE-105).
const (
	// DefaultLimit is the default of limit; getRepoJobs has
	// DefaultLimitRepoJobs.
	DefaultLimit         = 100
	DefaultLimitRepoJobs = 20
	// MaxLimit is the largest limit; a larger value becomes MaxLimit.
	MaxLimit = 10000
	// MessageInvalidLimit is the message of each refused limit.
	MessageInvalidLimit = "Invalid limit"
)

// parseLimit reads the query parameter limit (Spec 7.2): an integer from 1
// to MaxLimit; a larger integer becomes MaxLimit; without the parameter the
// value is def. A value that is not an integer, or a value below 1, gets
// 400 invalid-limit with the message "Invalid limit".
func parseLimit(q url.Values, def int) (int, error) {
	if !q.Has("limit") {
		return def, nil
	}
	v := q.Get("limit")
	n, err := strconv.Atoi(v)
	switch {
	case errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(v, "-"):
		return MaxLimit, nil
	case err != nil || n < 1:
		return 0, apierr.New(apierr.CodeInvalidLimit, MessageInvalidLimit)
	case n > MaxLimit:
		return MaxLimit, nil
	}
	return n, nil
}

// parseEnum reads the query parameter key: one value of allowed, or def
// without the parameter. Any other value, the empty value included, gets
// 400 invalid-parameter (Spec 7.2).
func parseEnum(q url.Values, key string, allowed []string, def string) (string, error) {
	if !q.Has(key) {
		return def, nil
	}
	v := q.Get(key)
	if !slices.Contains(allowed, v) {
		return "", apierr.Newf(apierr.CodeInvalidParameter, "%s must be one of %s", key, strings.Join(allowed, ", "))
	}
	return v, nil
}

// parseBool reads the boolean query parameter key: nil without the
// parameter, else true or false. Any other value gets 400
// invalid-parameter (Spec 7.2).
func parseBool(q url.Values, key string) (*bool, error) {
	if !q.Has(key) {
		return nil, nil
	}
	var b bool
	switch q.Get(key) {
	case "true":
		b = true
	case "false":
	default:
		return nil, apierr.Newf(apierr.CodeInvalidParameter, "%s must be true or false", key)
	}
	return &b, nil
}

// parseNumber reads the number query parameter key: nil without the
// parameter, else a finite number from minV to maxV. Any other value gets
// 400 invalid-parameter (Spec 7.2), for example usagePercentage outside 0
// to 100 (Spec 7.3.5).
func parseNumber(q url.Values, key string, minV, maxV float64) (*float64, error) {
	if !q.Has(key) {
		return nil, nil
	}
	f, err := strconv.ParseFloat(q.Get(key), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < minV || f > maxV {
		return nil, apierr.Newf(apierr.CodeInvalidParameter, "%s must be a number from %g to %g", key, minV, maxV)
	}
	return &f, nil
}

// SplitOrg returns the decoded org of an escaped request path after prefix
// (Spec 7.2 org rules 1 to 4), for example prefix "/api/v1/orgs/". With
// rest, org is the rest of the path (getOrgStats); else org is the text
// between prefix and the first "/-/". Each escaped segment is decoded one
// time, so both the form with %2F and the literal form work. A segment of
// the decoded org that is empty or "-" gets 400 invalid-org-repo.
func SplitOrg(escapedPath, prefix string, rest bool) (string, error) {
	tail, ok := strings.CutPrefix(escapedPath, prefix)
	if !ok {
		return "", invalidOrg()
	}
	if !rest {
		head, _, found := strings.Cut(tail, "/-/")
		if !found {
			return "", invalidOrg()
		}
		tail = head
	}
	return decodeOrg(tail)
}

// SplitOrgQueue returns the decoded org of /system/v1/orgs/{org}/queue: the
// text between /orgs/ and the last segment queue (Spec 7.2 org table).
func SplitOrgQueue(escapedPath string) (string, error) {
	tail, ok := strings.CutPrefix(escapedPath, systemOrgsPrefix)
	if !ok {
		return "", invalidOrg()
	}
	head, ok := strings.CutSuffix(tail, queueSuffix)
	if !ok {
		return "", invalidOrg()
	}
	return decodeOrg(head)
}

// SplitOrgRepoQueue returns the organization and the repository name of
// /system/v1/repos/{orgRepo}/queue: orgRepo is the text before the last
// segment queue (Spec 7.2 rule 4), with rule 5. org is the decoded orgRepo
// without its last segment, and repo is the last segment, so that
// org + "/" + repo is the decoded orgRepo.
func SplitOrgRepoQueue(escapedPath string) (org, repo string, err error) {
	tail, ok := strings.CutPrefix(escapedPath, systemReposPrefix)
	if !ok {
		return "", "", invalidOrgRepo()
	}
	head, ok := strings.CutSuffix(tail, queueSuffix)
	if !ok {
		return "", "", invalidOrgRepo()
	}
	full, err := decodeOrgRepo(strings.Split(head, "/"))
	if err != nil {
		return "", "", err
	}
	i := strings.LastIndex(full, "/")
	if i <= 0 || i == len(full)-1 {
		return "", "", invalidOrgRepo()
	}
	org, repo = full[:i], full[i+1:]
	if slices.Contains(strings.Split(org, "/"), "") || slices.Contains(strings.Split(org, "/"), "-") || repo == "-" {
		return "", "", invalidOrgRepo()
	}
	return org, repo, nil
}

// decodeOrg decodes each escaped segment of an org one time and applies
// org rule 4 to the segments of the decoded value.
func decodeOrg(escaped string) (string, error) {
	parts := strings.Split(escaped, "/")
	for i, s := range parts {
		d, err := url.PathUnescape(s)
		if err != nil {
			return "", invalidOrg()
		}
		parts[i] = d
	}
	org := strings.Join(parts, "/")
	if !isText(org) {
		// Design choice: as decodeOrgRepo (M3 round 3 RPT-02, SEC-02).
		return "", invalidOrg()
	}
	for _, seg := range strings.Split(org, "/") {
		if seg == "" || seg == "-" {
			return "", invalidOrg()
		}
	}
	return org, nil
}

func invalidOrg() *apierr.Error {
	return apierr.New(apierr.CodeInvalidOrgRepo, "org must not have an empty segment or the segment -")
}

// The values of the state filters (Spec 7.3.5, OA OrgState,
// InstalledOrgState and OrgReposState).
var (
	orgStates          = []string{"installed", "active", "suspended", "uninstalled", "all"}
	installedOrgStates = []string{"installed", "active", "suspended"}
	repoStates         = []string{"installed", "uninstalled", "all"}
)

// orgStateWhere is the SQL condition of the organization state filter of
// Spec 7.3.5 on the alias o. Callers check state with parseEnum first; any
// other value gives false (no rows).
func orgStateWhere(state string) string {
	switch state {
	case "installed":
		return "o.removed_at IS NULL"
	case "active":
		return "o.removed_at IS NULL AND NOT o.suspended"
	case "suspended":
		return "o.removed_at IS NULL AND o.suspended"
	case "uninstalled":
		return "o.removed_at IS NOT NULL"
	case "all":
		return "true"
	}
	return "false"
}

// repoStateWhere is the SQL condition of the repository state filter of
// Spec 7.3.5 on the alias r. Any other value gives false (no rows).
func repoStateWhere(state string) string {
	switch state {
	case "installed":
		return "r.removed_at IS NULL"
	case "uninstalled":
		return "r.removed_at IS NOT NULL"
	case "all":
		return "true"
	}
	return "false"
}

// likeEscaper escapes the LIKE wildcards and the escape character \.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// escapeLike escapes %, _ and \ in q before the API builds a LIKE pattern
// with ESCAPE '\' (Spec 7.2 "Pagination").
func escapeLike(q string) string { return likeEscaper.Replace(q) }

// visible reports whether the principal of c meets req, for the row
// filters of the lists (U-34, Spec 8.4). A static grant that gives the
// scope (for example org:write on *) answers without the Authorizer. Else
// auth.ErrForbidden gives false (the caller skips the row);
// *auth.UnavailableError gives rbac-unavailable, and any other error fails
// the request (Design choice: M3 Q-4).
func (h *Handler) visible(c *call, req auth.Requirement) (bool, error) {
	if c.p == nil {
		return false, nil
	}
	if req.System {
		if c.p.System {
			return true, nil
		}
	} else {
		for _, s := range req.AnyOf {
			repo := req.Repo
			if s == auth.ScopeOrgRead || s == auth.ScopeOrgWrite {
				repo = ""
			}
			if auth.Holds(c.p, s, req.Org, repo) {
				return true, nil
			}
		}
	}
	err := c.lookupErr(h.authz.Check(c.authCtx(), c.p, req))
	if err == nil {
		return true, nil
	}
	if ue, ok := errors.AsType[*auth.UnavailableError](err); ok {
		return false, errUndecided{rbacUnavailable(c.mode, ue), ue}
	}
	if errors.Is(err, auth.ErrForbidden) {
		return false, nil
	}
	if errors.Is(err, auth.ErrUnauthenticated) {
		// Spec 8.1: a refused token fails the full request with 401.
		h.countCall(c, "invalid")
		return false, errUnauthenticated{}
	}
	return false, err
}
