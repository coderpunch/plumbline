package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"
)

// Decoder limits of Spec 7.6 step 2 (initial).
const (
	MaxDepth       = 64
	MaxStringBytes = 64 << 10
)

// Object is a decoded JSON object with its members in document order.
type Object []Member

// Member is one member of an Object.
type Member struct {
	Key   string
	Value any
}

// Get returns the value of the first member with key.
func (o Object) Get(key string) (any, bool) {
	for _, m := range o {
		if m.Key == key {
			return m.Value, true
		}
	}
	return nil, false
}

// String returns the member key as a string, if it is one.
func (o Object) String(key string) (string, bool) {
	v, ok := o.Get(key)
	s, isStr := v.(string)
	return s, ok && isStr
}

// Object returns the member key as an object, if it is one.
func (o Object) Object(key string) (Object, bool) {
	v, _ := o.Get(key)
	obj, ok := v.(Object)
	return obj, ok
}

var errTooDeep = errors.New("ingest: JSON is deeper than the limit")

// Decode decodes one JSON value with the strict decoder of Spec 7.6 step 2:
// at most MaxDepth levels, unknown fields are kept (the caller ignores
// them), each string is cut at MaxStringBytes. Data after the value is an
// error. The values are Object, []any, string, json.Number, bool and nil.
func Decode(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	v, err := decodeValue(d, 0)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("ingest: data after the JSON value")
	}
	return v, nil
}

func decodeValue(d *json.Decoder, depth int) (any, error) {
	tok, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		if depth+1 > MaxDepth {
			return nil, errTooDeep
		}
		switch t {
		case '{':
			obj := Object{}
			for d.More() {
				kt, err := d.Token()
				if err != nil {
					return nil, err
				}
				key, ok := kt.(string)
				if !ok {
					return nil, fmt.Errorf("ingest: object key is %T", kt)
				}
				v, err := decodeValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				obj = append(obj, Member{Key: cut(key), Value: v})
			}
			if _, err := d.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for d.More() {
				v, err := decodeValue(d, depth+1)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			if _, err := d.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		default:
			return nil, fmt.Errorf("ingest: unexpected %v", t)
		}
	case string:
		return cut(t), nil
	default: // json.Number, bool, nil
		return t, nil
	}
}

// cut cuts s at MaxStringBytes on a UTF-8 boundary.
func cut(s string) string {
	if len(s) <= MaxStringBytes {
		return s
	}
	n := MaxStringBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// intIn returns v as an integer if it is a JSON integer from lo to hi.
func intIn(v any, lo, hi int64) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 64)
	if err != nil || i < lo || i > hi {
		return 0, false
	}
	return i, true
}
