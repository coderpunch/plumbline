package jobconfig

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Canonical returns the canonical JSON of a JSON-like value (Spec 5.16.2,
// RFC 8785): no white space, object keys sorted, numbers in the ECMAScript
// form of RFC 8785 Section 3.2.2.3, and strings with only the escapes of
// RFC 8785 Section 3.2.2.2.
//
// Design choice (Spec 5.16.2): the keys sort in byte order of their UTF-8
// form. RFC 8785 sorts by UTF-16 code units; the two orders differ only for
// keys with characters above U+FFFF against characters from U+E000 to
// U+FFFF, which Renovate option names do not have.
//
// The value may hold map[string]any, []any, []string, string, bool, nil,
// json.Number and the Go integer and float types.
func Canonical(v any) ([]byte, error) {
	var b strings.Builder
	if err := writeCanonical(&b, v); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

func writeCanonical(b *strings.Builder, v any) error {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		return writeString(b, t)
	case int:
		return writeNumber(b, float64(t))
	case int32:
		return writeNumber(b, float64(t))
	case int64:
		return writeNumber(b, float64(t))
	case float64:
		return writeNumber(b, t)
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return fmt.Errorf("canonical JSON: number %q: %w", string(t), err)
		}
		return writeNumber(b, f)
	case []string:
		b.WriteByte('[')
		for i, s := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeString(b, s); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case []any:
		b.WriteByte('[')
		for i, x := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeCanonical(b, x); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeString(b, k); err != nil {
				return err
			}
			b.WriteByte(':')
			if err := writeCanonical(b, t[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("canonical JSON: unsupported type %T", v)
	}
	return nil
}

// writeString writes a JSON string (RFC 8785 Section 3.2.2.2): the
// characters " and \ and the control characters below U+0020 are escaped,
// with the short forms \b \t \n \f \r where they exist and \u00xx in lower
// case otherwise. Each other character is written as UTF-8.
func writeString(b *strings.Builder, s string) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("canonical JSON: a string is not valid UTF-8")
	}
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return nil
}

// writeNumber writes the ECMAScript Number.prototype.toString form of f
// (ECMA-262 Section 7.1.12.1; RFC 8785 Section 3.2.2.3).
func writeNumber(b *strings.Builder, f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return fmt.Errorf("canonical JSON: NaN and Infinity are not JSON numbers")
	}
	if f == 0 {
		b.WriteByte('0') // also -0
		return nil
	}
	if f < 0 {
		b.WriteByte('-')
		f = -f
	}
	// The shortest digits that round-trip: "d.ddde±x".
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mant, expPart, _ := strings.Cut(e, "e")
	digits := strings.Replace(mant, ".", "", 1)
	exp, err := strconv.Atoi(expPart)
	if err != nil {
		return fmt.Errorf("canonical JSON: number %v: %w", f, err)
	}
	k := len(digits)
	n := exp + 1 // the decimal point is after n digits
	switch {
	case k <= n && n <= 21:
		b.WriteString(digits)
		b.WriteString(strings.Repeat("0", n-k))
	case 0 < n && n <= 21:
		b.WriteString(digits[:n])
		b.WriteByte('.')
		b.WriteString(digits[n:])
	case -6 < n && n <= 0:
		b.WriteString("0.")
		b.WriteString(strings.Repeat("0", -n))
		b.WriteString(digits)
	default:
		b.WriteByte(digits[0])
		if k > 1 {
			b.WriteByte('.')
			b.WriteString(digits[1:])
		}
		b.WriteByte('e')
		if n-1 >= 0 {
			b.WriteByte('+')
		}
		b.WriteString(strconv.Itoa(n - 1))
	}
	return nil
}
