package ingest

import (
	"encoding/json"
	"fmt"
	"math"
	"unicode/utf8"
)

// Marshal encodes a value of Decode as JSON: an Object keeps the order of
// its members, a json.Number keeps its literal. The ingest stores the
// report problems that pass their check without change of value (Spec 7.6
// "Repository report").
//
// A string has no HTML escapes (as JSON.stringify of the CLI). The values
// go into jsonb, which does not keep escapes.
func Marshal(v any) ([]byte, error) {
	b, _, err := MarshalLimit(v, math.MaxInt)
	return b, err
}

// MarshalLimit encodes v as Marshal does, but stops at limit bytes: ok is
// false, and b is nil, when the JSON text is above limit. The ingest
// writes problems and libYearsWithStatus with the limit MaxStoredJSONBytes
// (Spec 7.6 "Ingest steps"), so that their JSON text never takes more
// memory than the limit, whatever the report holds.
//
// Design decision, ADR-037: the JSON text of a decoded value is not
// bounded by its text in the report. The decoder replaces each byte of
// invalid UTF-8 with U+FFFD, 3 bytes (as encoding/json does), and U+2028
// and U+2029 take 6 bytes for 3, so a report string can grow to 3 times
// its text. The decode limit of the entry counts the decoded bytes, but
// the JSON text is a copy outside it.
func MarshalLimit(v any, limit int) (b []byte, ok bool, err error) {
	w := &encBuf{limit: limit}
	if err := encodeValue(w, v); err != nil {
		return nil, false, err
	}
	if w.over {
		return nil, false, nil
	}
	return w.b, true, nil
}

// encBuf collects a JSON text up to limit bytes; over is true when a write
// did not fit, and the buffer then writes nothing more.
type encBuf struct {
	b     []byte
	limit int
	over  bool
}

func (w *encBuf) str(s string) {
	if w.over {
		return
	}
	if len(s) > w.limit-len(w.b) {
		w.over, w.b = true, nil
		return
	}
	w.b = append(w.b, s...)
}

func (w *encBuf) char(c byte) {
	if w.over {
		return
	}
	if len(w.b) >= w.limit {
		w.over, w.b = true, nil
		return
	}
	w.b = append(w.b, c)
}

// encodeString writes s as a JSON string as encoding/json does with
// SetEscapeHTML(false), without an allocation for each string.
func encodeString(b *encBuf, s string) {
	const hex = "0123456789abcdef"
	b.char('"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' {
				i++
				continue
			}
			b.str(s[start:i])
			switch c {
			case '"', '\\':
				b.char('\\')
				b.char(c)
			case '\b':
				b.str(`\b`)
			case '\f':
				b.str(`\f`)
			case '\n':
				b.str(`\n`)
			case '\r':
				b.str(`\r`)
			case '\t':
				b.str(`\t`)
			default:
				b.str(`\u00`)
				b.char(hex[c>>4])
				b.char(hex[c&0xf])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			b.str(s[start:i])
			b.str(`\ufffd`)
		case r == '\u2028' || r == '\u2029':
			b.str(s[start:i])
			b.str(`\u202`)
			b.char(hex[r&0xf])
		default:
			i += size
			continue
		}
		i += size
		start = i
	}
	b.str(s[start:])
	b.char('"')
}

func encodeValue(b *encBuf, v any) error {
	if b.over {
		return nil
	}
	switch t := v.(type) {
	case nil:
		b.str("null")
	case bool:
		if t {
			b.str("true")
		} else {
			b.str("false")
		}
	case json.Number:
		b.str(t.String())
	case string:
		encodeString(b, t)
	case Object:
		b.char('{')
		for i, m := range t {
			if b.over {
				return nil
			}
			if i > 0 {
				b.char(',')
			}
			encodeString(b, m.Key)
			b.char(':')
			if err := encodeValue(b, m.Value); err != nil {
				return err
			}
		}
		b.char('}')
	case []any:
		b.char('[')
		for i, e := range t {
			if b.over {
				return nil
			}
			if i > 0 {
				b.char(',')
			}
			if err := encodeValue(b, e); err != nil {
				return err
			}
		}
		b.char(']')
	default:
		return fmt.Errorf("ingest: cannot encode %T", v)
	}
	return nil
}

// jsonbTextSize is the number of bytes of the text that PostgreSQL gives
// back for the JSON text b after it stored it as jsonb. b comes from
// MarshalLimit or encoding/json and has no duplicated key. jsonb puts a
// space after each ":" and ",", writes each number with all its digits
// (numericText), and escapes only '"', '\\' and the characters below U+0020.
//
// Spec 7.6 "Ingest steps". Design decision, ADR-040: the readers of a
// stored value get this text, so the limit of 4 MiB counts it. A number of
// 8 bytes (1e131000) has 131001 bytes in it: before, 63 KB of problems gave
// 917 MB. A number that numeric cannot hold gives math.MaxInt64.
func jsonbTextSize(b []byte) int64 {
	var n int64
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == '"':
			n++
			for i++; b[i] != '"'; {
				switch {
				case b[i] != '\\':
					n++
					i++
				case b[i+1] != 'u':
					n += 2
					i += 2
				default:
					// A control character keeps its escape of 6 bytes; the
					// others (<, >, &, U+2028, U+2029, U+FFFD) lose it.
					if r := hex4(b[i+2:]); r < 0x20 {
						n += 6
					} else {
						n += int64(utf8.RuneLen(r))
					}
					i += 6
				}
			}
			n++
			i++
		case c == '-' || c >= '0' && c <= '9':
			end := skipValue(b, i)
			size, ok := numericText(b[i:end])
			if !ok {
				return math.MaxInt64
			}
			n += size
			i = end
		case c == ':' || c == ',':
			n += 2
			i++
		default:
			n++
			i++
		}
	}
	return n
}
