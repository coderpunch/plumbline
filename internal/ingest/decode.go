package ingest

import (
	"encoding/json"
	"errors"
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
