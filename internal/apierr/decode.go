package apierr

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
)

// DefaultBodyLimit is the body limit of the EE API and the extension API on
// port 8080: 1 MiB (initial, Spec 7.1 "HTTP server limits").
const DefaultBodyLimit = 1 << 20

// DecodeStrict reads one JSON value from r into v (Spec 7.2): an unknown
// field, a second JSON value after the first, or a body that is not JSON
// gives invalid-body. A body above limit bytes gives body-too-large (Spec
// 7.1). limit 0 means DefaultBodyLimit. An empty body gives invalid-body.
func DecodeStrict(r io.Reader, v any, limit int64) error {
	if limit <= 0 {
		limit = DefaultBodyLimit
	}
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return &Error{Code: CodeInvalidBody, Message: "the request body could not be read", Err: err}
	}
	if int64(len(body)) > limit {
		return Newf(CodeBodyTooLarge, "the request body is above the limit of %d bytes", limit)
	}
	return DecodeStrictBytes(body, v)
}

// DecodeStrictBytes is DecodeStrict for a body in memory, without a limit.
//
// A target that is a struct or a map needs a JSON object (Spec 7.5 "Upload
// rules": "A body that is not a JobStats object gets 400 invalid-body";
// Spec 7.3.4: the body is empty, {} or EnqueueJobOptions), so null is
// refused. The keys of an object are compared with the json names of the
// struct fields case-sensitively, as JSON Schema does (Spec 7.2 "Extension
// fields": a schema with additionalProperties false refuses unknown
// fields); encoding/json alone matches them without case.
func DecodeStrictBytes(body []byte, v any) error {
	value := bytes.TrimSpace(body)
	if len(value) == 0 {
		return New(CodeInvalidBody, "the request body is empty")
	}
	t := reflect.TypeOf(v)
	if t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t != nil && (t.Kind() == reflect.Struct || t.Kind() == reflect.Map) && value[0] != '{' {
		return New(CodeInvalidBody, "invalid JSON body: the body must be a JSON object")
	}
	d := json.NewDecoder(bytes.NewReader(value))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return New(CodeInvalidBody, "invalid JSON body: "+jsonProblem(err))
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return New(CodeInvalidBody, "invalid JSON body: data after the JSON value")
	}
	if t == nil {
		return nil
	}
	return checkKeys(value, t)
}

var (
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
	// fieldCache holds the exact json names of each struct type.
	fieldCache sync.Map // reflect.Type -> map[string]reflect.Type
)

// checkKeys walks a value that encoding/json has decoded without error
// into a value of type t. It refuses an object key that is not the exact
// json name of a field, and null where t is a struct (Go would give the
// zero value, JSON Schema needs an object). A type with its own decoder is
// not checked.
func checkKeys(raw json.RawMessage, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		if string(raw) == "null" {
			return nil
		}
		t = t.Elem()
	}
	if t.Implements(jsonUnmarshaler) || reflect.PointerTo(t).Implements(jsonUnmarshaler) ||
		t.Implements(textUnmarshaler) || reflect.PointerTo(t).Implements(textUnmarshaler) {
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		var obj map[string]json.RawMessage
		if string(raw) == "null" || json.Unmarshal(raw, &obj) != nil {
			return New(CodeInvalidBody, "invalid JSON body: value must be a JSON object")
		}
		fields := structFields(t)
		for k, val := range obj {
			ft, ok := fields[k]
			if !ok {
				return New(CodeInvalidBody, fmt.Sprintf("invalid JSON body: json: unknown field %q", k))
			}
			if err := checkKeys(val, ft); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil {
			return nil // null, or a []byte as a base64 string
		}
		for _, it := range items {
			if err := checkKeys(it, t.Elem()); err != nil {
				return err
			}
		}
	case reflect.Map:
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil {
			return nil // null
		}
		for _, val := range obj {
			if err := checkKeys(val, t.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}

// structFields returns the json names of the fields of struct type t that
// encoding/json decodes, with their types: the name of the tag, else the
// Go name; a tag "-" and an unexported field are left out; the fields of
// an embedded struct without a tag name are promoted.
//
// Design choice: a field of t hides a promoted field of the same name; of
// two promoted fields with the same name the first is kept (encoding/json
// drops both at the same depth). The four request types have no such
// conflict.
func structFields(t reflect.Type) map[string]reflect.Type {
	if m, ok := fieldCache.Load(t); ok {
		return m.(map[string]reflect.Type)
	}
	m := map[string]reflect.Type{}
	var embedded []reflect.Type
	for i := range t.NumField() {
		sf := t.Field(i)
		tag := sf.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if sf.Anonymous && name == "" {
			et := sf.Type
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				embedded = append(embedded, et)
				continue
			}
		}
		if !sf.IsExported() {
			continue
		}
		if name == "" {
			name = sf.Name
		}
		m[name] = sf.Type
	}
	for _, et := range embedded {
		for k, ft := range structFields(et) {
			if _, ok := m[k]; !ok {
				m[k] = ft
			}
		}
	}
	fieldCache.Store(t, m)
	return m
}

// jsonProblem is a short text of a decode error for the client. The text of
// encoding/json names only positions, fields and types of the body, never a
// value of the server.
func jsonProblem(err error) string {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syn):
		return fmt.Sprintf("syntax error at byte %d", syn.Offset)
	case errors.As(err, &typ):
		if typ.Field != "" {
			return fmt.Sprintf("field %s must be %s", typ.Field, typ.Type)
		}
		return fmt.Sprintf("value must be %s", typ.Type)
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected end of the body"
	default:
		// json: unknown field "x"
		return err.Error()
	}
}
