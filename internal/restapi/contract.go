package restapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coderpunch/plumbline/internal/apierr"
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

// decodeOrgRepo decodes each escaped segment one time and applies rule 5.
func decodeOrgRepo(escaped []string) (string, error) {
	if len(escaped) < 2 {
		return "", invalidOrgRepo()
	}
	out := make([]string, len(escaped))
	for i, s := range escaped {
		d, err := url.PathUnescape(s)
		if err != nil || d == "" || d == "-" {
			return "", invalidOrgRepo()
		}
		out[i] = d
	}
	return strings.Join(out, "/"), nil
}

// CheckOrgRepo applies rule 5 of Spec 7.2 to a decoded orgRepo value, for
// example the field repository of AddJobRequest.
//
// Design choice: Spec 7.2 states rule 5 for the path parameter; the body
// field names the same thing, so it gets the same check and code.
func CheckOrgRepo(orgRepo string) error {
	segs := strings.Split(orgRepo, "/")
	if len(segs) < 2 {
		return invalidOrgRepo()
	}
	for _, s := range segs {
		if s == "" || s == "-" {
			return invalidOrgRepo()
		}
	}
	return nil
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
