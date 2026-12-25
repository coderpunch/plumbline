package mcproxy

import (
	"strings"
)

// The values of the label path of plumbline_mc_proxy_requests_total
// (Spec 10.4, Spec 6.12 "Metrics").
const (
	PathAvailability = "availability"
	PathJSON         = "json"
	PathRefused      = "refused"
)

// MaxSegmentBytes is the longest path segment in escaped bytes (Spec 6.12
// "Paths": at most 512 bytes, initial).
const MaxSegmentBytes = 512

// The two upstream path forms below the base (Spec 6.12 "Paths").
const (
	availabilityPath = "api/mc/availability"
	jsonPrefix       = "api/mc/json/"
)

// target is a request of a job that the proxy forwards.
type target struct {
	kind string // PathAvailability or PathJSON
	rest string // the escaped path below /mc/, byte for byte
}

// parseTarget checks the raw request target of a job (Spec 6.12 "Paths"
// and the refusal rules, M5 Q-92). It returns false for each path that
// gets 404: a request target not in origin form, a query string (also an
// empty one), the exact path /mc, an empty segment (also a final "/"), a
// segment above MaxSegmentBytes escaped bytes, a dot segment after the
// decode of the escapes of unreserved characters (compared without case),
// a segment with a raw control character, a backslash or its escape %5c,
// a path that is neither of the two forms, and a datasource that is not in
// depot.mergeConfidence.datasources (exact, case-sensitive compare on the
// escaped bytes).
func parseTarget(requestURI string, datasources map[string]bool) (target, bool) {
	if !strings.HasPrefix(requestURI, "/") || strings.ContainsRune(requestURI, '?') {
		return target{}, false
	}
	rest, ok := strings.CutPrefix(requestURI, "/mc/")
	if !ok {
		return target{}, false
	}
	segs := strings.Split(rest, "/")
	for _, s := range segs {
		if !validSegment(s) {
			return target{}, false
		}
	}
	switch {
	case rest == availabilityPath:
		return target{kind: PathAvailability, rest: rest}, true
	case strings.HasPrefix(rest, jsonPrefix):
		// api, mc, json and exactly 4 segments: <ds>/<pkg>/<from>/<to>.
		if len(segs) != 7 || !datasources[segs[3]] {
			return target{}, false
		}
		return target{kind: PathJSON, rest: rest}, true
	}
	return target{}, false
}

// validSegment applies the segment rules of Spec 6.12.
func validSegment(s string) bool {
	if s == "" || len(s) > MaxSegmentBytes {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == 0x7f || c == '\\' {
			return false
		}
	}
	if strings.Contains(strings.ToLower(s), "%5c") {
		return false
	}
	d := decodeUnreserved(s)
	return d != "." && d != ".."
}

// decodeUnreserved decodes the escapes of the unreserved characters of
// RFC 3986 (ALPHA, DIGIT, "-", ".", "_", "~"), which a server may treat as
// the plain characters, and keeps every other byte. It is used only for
// the dot-segment check; the proxy forwards the escaped bytes.
func decodeUnreserved(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if c, ok := unhex2(s[i+1], s[i+2]); ok && unreserved(c) {
				b.WriteByte(c)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func unreserved(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

func unhex2(a, b byte) (byte, bool) {
	x, ok1 := unhex(a)
	y, ok2 := unhex(b)
	return x<<4 | y, ok1 && ok2
}

func unhex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
