package uiauth

import (
	"strings"
)

// DefaultReturn is the return path when a value fails the rule (Spec 8.7
// "Return path").
const DefaultReturn = "/ui/"

// maxReturnLen is the length limit of a return path (Spec 8.7).
const maxReturnLen = 2048

// SafeReturn returns raw when it meets the return path rule of Spec 8.7,
// else "/ui/". The flows check the value at the start, before they seal
// it, and again at the callback (Spec 8.5).
//
// Rule (Spec 8.7 "Return path"): a path that starts with /ui/, with an
// optional query; no fragment, scheme, host or user; no backslash, control
// character or space; no //; no segment . or .. (also as %2e); no %2f and
// no %5c in any case; at most 2048 bytes.
//
// Design choice: a byte outside printable ASCII is refused too, so the
// Location header carries only ASCII (a browser sends a path percent
// encoded anyway).
func SafeReturn(raw string) string {
	if !validReturn(raw) {
		return DefaultReturn
	}
	return raw
}

func validReturn(raw string) bool {
	if len(raw) > maxReturnLen || !strings.HasPrefix(raw, DefaultReturn) {
		return false
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c <= ' ' || c >= 0x7f || c == '\\' || c == '#' {
			return false
		}
	}
	if strings.Contains(raw, "//") {
		return false
	}
	low := strings.ToLower(raw)
	if strings.Contains(low, "%2f") || strings.Contains(low, "%5c") {
		return false
	}
	p, _, _ := strings.Cut(raw, "?")
	for _, seg := range strings.Split(p, "/") {
		seg = strings.ReplaceAll(strings.ToLower(seg), "%2e", ".")
		if seg == "." || seg == ".." {
			return false
		}
	}
	return validEscapes(raw)
}

// validEscapes reports whether each % starts an escape of two hexadecimal
// digits (a value that url.Parse refuses is no path).
func validEscapes(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			continue
		}
		if i+2 >= len(s) || !isHex(s[i+1]) || !isHex(s[i+2]) {
			return false
		}
		i += 2
	}
	return true
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}
