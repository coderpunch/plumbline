package apierr

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
func DecodeStrictBytes(body []byte, v any) error {
	if len(bytes.TrimSpace(body)) == 0 {
		return New(CodeInvalidBody, "the request body is empty")
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return New(CodeInvalidBody, "invalid JSON body: "+jsonProblem(err))
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return New(CodeInvalidBody, "invalid JSON body: data after the JSON value")
	}
	return nil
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
