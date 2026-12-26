package jobapi

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// checkCacheFile is check 6: the body is not empty and it is the CLI cache
// format {revision, repository, fingerprint, payload, hash}
// (renovate/lib/util/cache/repository/impl/base.ts:L80-L101): a JSON
// object, revision an integer, payload a non-empty string, fingerprint and
// hash strings, and repository the repository of the job (Spec 6.2). As in
// encoding/json, the last member of a name counts.
//
// The job chooses the number of the members and the length of each key and
// value, so the check reads them in place: it makes no copy that grows with
// the file (Spec 7.5).
//
// Design choice: the repository compare ignores case, because GitHub
// compares names without case (Spec 7.2 rule 6).
func checkCacheFile(data []byte, fullName string) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return invalidBody{msg: "the repository cache is empty"}
	}
	i := skipSpace(data, 0)
	end := skipValue(data, i)
	if data[i] != '{' || !json.Valid(data[:end]) {
		return invalidBody{msg: "the repository cache is not a JSON object"}
	}
	if skipSpace(data, end) < len(data) {
		return invalidBody{msg: "the repository cache has data after the JSON object"}
	}
	var f cacheFields
	for i = skipSpace(data, i+1); data[i] != '}'; {
		keyEnd := skipValue(data, i)
		field := f.byKey(data[i:keyEnd])
		i = skipSpace(data, keyEnd)
		i = skipSpace(data, i+1) // after the colon
		valueEnd := skipValue(data, i)
		if field != nil {
			*field = data[i:valueEnd]
		}
		if i = skipSpace(data, valueEnd); data[i] == ',' {
			i = skipSpace(data, i+1)
		}
	}
	// A JSON integer, not a string with digits. An int64 has at most 20 bytes.
	if _, err := strconv.ParseInt(string(f.revision[:min(len(f.revision), 21)]), 10, 64); err != nil {
		return invalidBody{msg: "revision is not an integer"}
	}
	for _, s := range []struct {
		name  string
		value []byte
	}{{"repository", f.repository}, {"payload", f.payload}, {"fingerprint", f.fingerprint}, {"hash", f.hash}} {
		switch {
		case s.value == nil:
			return invalidBody{msg: s.name + " is absent"}
		case s.value[0] != '"':
			return invalidBody{msg: s.name + " is not a string"}
		// A character that folds to an ASCII character has at most 3 bytes.
		case s.name == "repository" && !strings.EqualFold(unquote(s.value, 3*len(fullName)), fullName):
			return invalidBody{msg: "repository is not the repository of the job"}
		case s.name == "payload" && len(s.value) == len(`""`):
			return invalidBody{msg: "payload is empty"}
		}
	}
	return nil
}

// cacheFields are the JSON texts of the members of a cache file; nil means
// that the member is absent.
type cacheFields struct {
	revision, repository, fingerprint, payload, hash []byte
}

// byKey returns the field that the JSON string key names, or nil. The case
// of a name is exact, as in the CLI.
func (f *cacheFields) byKey(key []byte) *[]byte {
	if bytes.IndexByte(key, '\\') >= 0 {
		key = []byte(`"` + unquote(key, len("fingerprint")) + `"`)
	}
	switch string(key) {
	case `"revision"`:
		return &f.revision
	case `"repository"`:
		return &f.repository
	case `"fingerprint"`:
		return &f.fingerprint
	case `"payload"`:
		return &f.payload
	case `"hash"`:
		return &f.hash
	}
	return nil
}

// unquote returns the string of a JSON string text, or "" when the string
// has more than n bytes: a byte of a string takes at most 6 bytes of its
// text, so a long text is not decoded.
func unquote(text []byte, n int) (s string) {
	if len(text) <= 6*n+len(`""`) {
		_ = json.Unmarshal(text, &s)
	}
	return s
}

// skipSpace returns the index of the first byte at or after i that is not
// JSON white space.
func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// skipValue returns the index after the JSON value at i, or len(b) when the
// value has no end. b can be any text.
func skipValue(b []byte, i int) int {
	for depth := 0; i < len(b); {
		switch b[i] {
		case '"':
			for i++; i < len(b) && b[i] != '"'; i++ {
				if b[i] == '\\' {
					i++
				}
			}
			i++
		case '{', '[':
			depth++
			i++
		case '}', ']':
			depth--
			i++
		default: // a number, true, false or null; in a list or an object also what is between two values
			for i++; i < len(b) && strings.IndexByte("{}[],:\" \t\r\n", b[i]) < 0; i++ {
			}
		}
		if depth <= 0 {
			return min(i, len(b))
		}
	}
	return len(b)
}
