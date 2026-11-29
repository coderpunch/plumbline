package ingest

import "regexp"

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
