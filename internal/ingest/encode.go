package ingest

import (
	"encoding/json"
	"fmt"
	"math"
	"unicode/utf8"
)

// Marshal encodes a value of Decode as JSON: an Object keeps the order of
// its members, a json.Number keeps its literal. The ingest stores the
// report values that pass their checks without change of value (Spec 7.6
// "LibYears": the repository value is the CLI value without change).
//
// A string has no HTML escapes (as JSON.stringify of the CLI). The values
// go into jsonb, which does not keep escapes.
func Marshal(v any) ([]byte, error) {
	b, _, err := MarshalLimit(v, math.MaxInt)
	return b, err
}

// MarshalLimit encodes v as Marshal does, but stops at limit bytes: ok is
// false, and b is nil, when the JSON text is above limit. The ingest
// stores problems and libYearsWithStatus with the limit MaxStoredJSONBytes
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
