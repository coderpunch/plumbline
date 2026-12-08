package ingest

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// redacted is the replace text of the CLI (renovate/lib/util/sanitize.ts:L30-L45).
const redacted = "**redacted**"

// The patterns of the artifact error redaction of Spec 7.6 (EE-079).
// plumbline-api holds no tenant secret values, so it redacts by pattern
// only, as a second layer after the CLI and the wrapper.
var redactions = []struct {
	re   *regexp.Regexp
	repl string
}{
	// User information in a URL, for example https://user:secret@.
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@'"]+@`), "${1}" + redacted + "@"},
	// The value of an Authorization header.
	{regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?)[^"'\r\n]+`), "${1}" + redacted},
	// The value after _authToken=, password= or token=.
	{regexp.MustCompile(`(?i)(_authToken=|password=|token=)[^\s"'&;,]+`), "${1}" + redacted},
	// A string with a GitHub token prefix.
	{regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]+|github_pat_[A-Za-z0-9_]+)`), redacted},
}

// Redact replaces each match of the patterns of Spec 7.6 with **redacted**.
func Redact(s string) string {
	for _, r := range redactions {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	return s
}

// cutUserinfo is the user information of a URL that the cut of a string
// ended before its closing @: everything after :// to the end.
var cutUserinfo = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@'"]*$`)

// redactCut redacts a string of the decoder (Spec 7.6 step 2) and cuts it
// to MaxStringBytes again (Spec 7.6 "Artifact errors (EE-079)": redacted,
// at most 64 KiB). The decoder cuts each string at 64 KiB before the
// redaction, so a cut inside https://user:secret@ leaves a URL with no
// closing @ that the pattern of the user information does not match. A
// string that can be such a cut (at least MaxStringBytes-3 bytes: cut
// keeps whole UTF-8 sequences) also loses the text after the :// of a URL
// at its end.
//
// Design choice: a string of that length that the decoder did not cut is
// treated the same; it loses at most the host of a URL at its end.
//
// Design choice: U+0000 becomes U+FFFD, because PostgreSQL refuses U+0000
// in jsonb (Spec 7.6 "Ingest steps": a value that fails its check never
// stops the transaction; ST-14). The value is a redacted copy, not the CLI
// value, so the replacement changes no stored CLI value.
func redactCut(s string) string {
	maybeCut := len(s) >= MaxStringBytes-(utf8.UTFMax-1)
	s = strings.ReplaceAll(s, "\x00", "\uFFFD")
	s = Redact(s)
	if maybeCut {
		s = cutUserinfo.ReplaceAllString(s, "${1}"+redacted)
	}
	if len(s) > MaxStringBytes {
		// A copy of the exact size: the replacements can make the string
		// up to 3 times longer (U+0000 to U+FFFD), and cut gives a part
		// of it that keeps all of it in memory. The facts count only the
		// cut text (MaxArtifactErrorBytes).
		return strings.Clone(cut(s))
	}
	return s
}
