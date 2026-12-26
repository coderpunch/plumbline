package ingest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/klauspost/compress/zstd"
)

// CachePayloadMaxBytes is the limit of the decoded JSON of the repository
// cache payload: 256 MiB (initial, Spec 7.6 step 1).
const CachePayloadMaxBytes = 256 << 20

// cacheEnvelopeMaxBytes bounds the zstd decode of a stored copy: the
// envelope holds the payload as Base64 of the Brotli data, so it is never
// larger than the decoded JSON in practice.
//
// Design choice: the bound of the envelope is the payload limit; the job API
// already refuses an upload above limits.uploads.cacheMaxBytes (Spec 7.5).
const cacheEnvelopeMaxBytes = CachePayloadMaxBytes

// cacheSQL reads the copy that this job uploaded, else the newest stored
// generation (Spec 7.6 "Inputs": the wrapper does not upload an unchanged
// file, Spec 6.2). It gives one row for each part of $3 bytes: the position
// of the part, the size of the copy, and the part.
//
// Spec 7.6 step 2. Design decision, ADR-040: the driver reads each row into
// one buffer, and the connection keeps the buffer of its last row, also
// when it is idle in the pool. With the copy in one row (up to 32 MiB), the
// ingest held it two times, and each connection could keep one.
const cacheSQL = `
SELECT n, octet_length(c.data), substring(c.data FROM n FOR $3)
  FROM (SELECT data FROM plumbline.repo_cache
         WHERE repo_id = $1
         ORDER BY (job_id = $2) DESC, generation DESC
         LIMIT 1) c,
       generate_series(1, octet_length(c.data), $3::integer) n`

// cachePartBytes is the size of the parts of cacheSQL.
const cachePartBytes = 1 << 20

// loadCache runs step 1 of Spec 7.6 for the repository cache: zstd of the
// stored copy, the CLI envelope (its repository must be the job
// repository), Base64, then Brotli with the limit of 256 MiB
// (renovate/lib/util/compress.ts:L8-L32), then the strict decoder of step 2.
// Each failure of the input is a warning, not a task error: the ingest then
// continues without the cache (nil). A database error is returned.
func (g *Ingester) loadCache(ctx context.Context, in Input, log *slog.Logger) (*Cache, error) {
	var stored []byte
	rows, _ := g.o.DB.Query(ctx, cacheSQL, in.RepoID, in.JobID, cachePartBytes)
	var n, size int
	var part pgtype.DriverBytes // the buffer of the driver, no copy
	if _, err := pgx.ForEachRow(rows, []any{&n, &size, &part}, func() error {
		if stored == nil {
			stored = make([]byte, size)
		}
		copy(stored[n-1:], part)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading the repository cache: %w", err)
	}
	if stored == nil {
		return nil, nil
	}
	c, err := DecodeCache(stored, in.FullName)
	if err != nil {
		log.Warn("ingest: the repository cache is not used", "error", err.Error())
		return nil, nil
	}
	return c, nil
}

// DecodeCache decodes a stored repository cache copy (zstd of the CLI
// envelope) of the repository fullName into the values that the ingest reads.
//
// Design decision, ADR-037 (Spec 7.6 step 2: the decode holds at most 2
// copies of the size of the envelope at one time): a first pass counts the
// bytes of the envelope without a copy, and the second pass decodes it into
// a buffer of that size. Thus the decode holds only the stored copy and the
// envelope, and no buffer that grows; the stored copy of the job API is one
// zstd frame with a window of at most 8 MiB.
func DecodeCache(stored []byte, fullName string) (*Cache, error) {
	counter, err := zstd.NewReader(bytes.NewReader(stored), zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(cacheEnvelopeMaxBytes))
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(io.Discard, io.LimitReader(counter, cacheEnvelopeMaxBytes+1))
	counter.Close()
	if err != nil {
		return nil, fmt.Errorf("the stored copy does not decode: %w", err)
	}
	if n > cacheEnvelopeMaxBytes {
		return nil, errors.New("the envelope is above the limit")
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(cacheEnvelopeMaxBytes))
	if err != nil {
		return nil, err
	}
	envelope, err := dec.DecodeAll(stored, make([]byte, 0, n))
	dec.Close()
	if err != nil {
		return nil, fmt.Errorf("the stored copy does not decode: %w", err)
	}
	return DecodeEnvelope(envelope, fullName)
}

// DecodeEnvelope decodes the CLI envelope of the repository fullName into
// the values that the ingest reads (Spec 7.6 step 1 and step 2). The payload
// goes as a stream through Base64, Brotli and the strict decoder, so the
// decode never holds the decoded JSON (up to 256 MiB) in memory. The
// Base64 text is read from the envelope with its JSON escapes undone as a
// stream too (jsonStringReader), so the decode makes no copy of it.
func DecodeEnvelope(envelope []byte, fullName string) (*Cache, error) {
	repo, payload, err := envelopeFields(envelope)
	if err != nil {
		return nil, fmt.Errorf("the envelope is not a JSON object: %w", err)
	}
	if !repoMatches(repo, fullName) {
		return nil, errors.New("the repository of the cache is not the job repository")
	}
	if len(payload) == 0 {
		return nil, errors.New("the envelope has no payload")
	}
	b64 := &errReader{r: base64.NewDecoder(base64.StdEncoding, &jsonStringReader{s: payload})}
	br := &errReader{r: brotli.NewReader(b64)}
	c, err := decodeCachePayload(br, CachePayloadMaxBytes)
	switch {
	case errors.Is(err, errCacheTooLarge):
		return nil, err
	case b64.err != nil:
		return nil, errors.New("the payload is not Base64")
	case br.err != nil:
		return nil, errors.New("the payload is not Brotli data")
	case err != nil:
		return nil, fmt.Errorf("the payload does not decode: %w", err)
	}
	return c, nil
}

// envelopeFields reads the members repository and payload of the CLI
// envelope (renovate/lib/util/cache/repository/impl/base.ts:L80-L101) as
// encoding/json reads them into a struct with two *string fields: the
// envelope must be valid JSON, a key matches its field without regard to
// case, the last member of a field wins, null gives no value, and another
// type than a string is an error. repo and payload are the texts of the
// JSON strings in envelope, between the quotes and with their escapes, so
// no value is copied; nil means no value.
func envelopeFields(envelope []byte) (repo, payload []byte, err error) {
	// json.Valid makes no copy. A decode into an empty struct does: it
	// writes 3 bytes for each byte of a key that is not UTF-8, so a key of
	// 32 MiB took 277 MiB (Spec 7.6 step 2, ADR-040).
	if !json.Valid(envelope) {
		return nil, nil, errSyntax
	}
	i := skipSpace(envelope, 0)
	switch envelope[i] {
	case '{':
	case 'n':
		return nil, nil, nil // null
	default:
		return nil, nil, errors.New("it has another type")
	}
	i = skipSpace(envelope, i+1)
	for envelope[i] != '}' {
		keyEnd := skipValue(envelope, i)
		key := envelope[i:keyEnd]
		i = skipSpace(envelope, keyEnd)
		i = skipSpace(envelope, i+1) // the colon
		end := skipValue(envelope, i)
		value := envelope[i:end]
		if field := envelopeField(key); field != "" {
			var text []byte
			switch value[0] {
			case 'n':
			case '"':
				text = value[1 : len(value)-1]
			default:
				return nil, nil, fmt.Errorf("%s is not a string", field)
			}
			if field == "repository" {
				repo = text
			} else {
				payload = text
			}
		}
		i = skipSpace(envelope, end)
		if envelope[i] == ',' {
			i = skipSpace(envelope, i+1)
		}
	}
	return repo, payload, nil
}

// envelopeField gives the field of cacheEnvelope that the JSON string key
// (with its quotes) names, or "". A longer key cannot name a field: each
// of the 10 characters of "repository" takes at most 6 bytes as an escape.
func envelopeField(key []byte) string {
	if len(key) > 2+6*len("repository") {
		return ""
	}
	var k string
	if err := json.Unmarshal(key, &k); err != nil {
		return ""
	}
	for _, f := range []string{"repository", "payload"} {
		if strings.EqualFold(k, f) {
			return f
		}
	}
	return ""
}

// repoMatches reports whether the JSON string text repo names the
// repository fullName without regard to case. A text of more than 12
// bytes for each byte of fullName cannot match (a character takes at most
// 2 escapes of 6 bytes), so a long text is not decoded.
func repoMatches(repo []byte, fullName string) bool {
	if repo == nil || len(repo) > 12*len(fullName) {
		return false
	}
	var s string
	q := make([]byte, 0, len(repo)+2)
	q = append(append(append(q, '"'), repo...), '"')
	return json.Unmarshal(q, &s) == nil && strings.EqualFold(s, fullName)
}

// skipSpace gives the index of the first byte at or after i that is not
// JSON white space.
func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// skipValue gives the index after the JSON value that starts at i of the
// valid JSON text b.
func skipValue(b []byte, i int) int {
	switch b[i] {
	case '"':
		for j := i + 1; ; j++ {
			switch b[j] {
			case '\\':
				j++
			case '"':
				return j + 1
			}
		}
	case '{', '[':
		depth := 0
		for j := i; ; {
			switch b[j] {
			case '"':
				j = skipValue(b, j)
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return j + 1
				}
			}
			j++
		}
	}
	for i < len(b) && !strings.ContainsRune(",}] \t\n\r", rune(b[i])) {
		i++
	}
	return i
}

// jsonStringReader reads the text of a valid JSON string (between the
// quotes) with its escapes undone, as encoding/json gives the string, but
// as a stream. A lone surrogate gives U+FFFD, as in encoding/json. A byte
// that is not valid UTF-8 stays as it is; the Base64 decoder refuses it, as
// it refuses the U+FFFD of encoding/json.
type jsonStringReader struct {
	s    []byte
	pend []byte // the rest of an escaped character that did not fit
	buf  [utf8.UTFMax]byte
}

func (r *jsonStringReader) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		if len(r.pend) > 0 {
			k := copy(p[n:], r.pend)
			n += k
			r.pend = r.pend[k:]
			continue
		}
		if len(r.s) == 0 {
			break
		}
		if r.s[0] != '\\' {
			run := bytes.IndexByte(r.s, '\\')
			if run < 0 {
				run = len(r.s)
			}
			k := copy(p[n:], r.s[:run])
			n += k
			r.s = r.s[k:]
			continue
		}
		r.pend = r.unescape()
	}
	if n == 0 && len(r.s) == 0 && len(r.pend) == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// unescape reads the escape at the start of r.s and gives its UTF-8 bytes.
func (r *jsonStringReader) unescape() []byte {
	c := r.s[1]
	r.s = r.s[2:]
	switch c {
	case 'b':
		c = '\b'
	case 'f':
		c = '\f'
	case 'n':
		c = '\n'
	case 'r':
		c = '\r'
	case 't':
		c = '\t'
	case 'u':
		ru := hex4(r.s)
		r.s = r.s[4:]
		if utf16.IsSurrogate(ru) {
			ru2 := unicode.ReplacementChar
			if len(r.s) >= 6 && r.s[0] == '\\' && r.s[1] == 'u' {
				ru2 = hex4(r.s[2:])
			}
			if dec := utf16.DecodeRune(ru, ru2); dec != unicode.ReplacementChar {
				r.s = r.s[6:]
				ru = dec
			} else {
				ru = unicode.ReplacementChar
			}
		}
		return utf8.AppendRune(r.buf[:0], ru)
	}
	r.buf[0] = c // '"', '\\' and '/'
	return r.buf[:1]
}

// hex4 reads the 4 hex digits of a \u escape of valid JSON.
func hex4(b []byte) rune {
	var v rune
	for _, c := range b[:4] {
		switch {
		case c >= '0' && c <= '9':
			c -= '0'
		case c >= 'a' && c <= 'f':
			c = c - 'a' + 10
		default:
			c = c - 'A' + 10
		}
		v = v<<4 | rune(c)
	}
	return v
}
