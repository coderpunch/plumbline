// Package apierr is the common error model of all HTTP APIs of
// plumbline-api (Spec 7.2, "Errors"): the ErrorResponse body, the table of
// the machine codes plumblineCode with their status, the LogsNotFound body,
// the strict JSON decode and the rule that a response never contains
// database, driver or Kubernetes error text.
package apierr

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
)

// Header names of Spec 7.2 "Headers".
const (
	HeaderRequestID = "Plumbline-Request-Id"
	HeaderVersion   = "Plumbline-Version"
)

// ContentTypeJSON is the Content-Type of JSON bodies (Spec 7.2 "Headers").
const ContentTypeJSON = "application/json; charset=utf-8"

// Mode is api.compatMode (Spec 7.2 "Compatibility modes", ADR-011).
type Mode string

const (
	ModeStrict Mode = "strict" // the default
	ModeEE     Mode = "ee"
)

// ErrorResponse is the error body of every API (OA:L2489-L2502) with the
// extension field plumblineCode (Spec 7.2 "Extension fields").
type ErrorResponse struct {
	Reason        string `json:"reason"`
	Message       string `json:"message"`
	URL           string `json:"url"`
	PlumblineCode Code   `json:"plumblineCode,omitempty"`
	// Replicas is the list of the replica results of a 502 depot-partial
	// answer of the extension API (Spec 7.2, Spec 7.4, ADR-027).
	Replicas any `json:"replicas,omitempty"`
}

// LogsNotFound is the 404 body of the log operations (OA:L2846-L2856,
// Spec 7.3.4) with the extension field plumblineCode.
type LogsNotFound struct {
	Message       string `json:"message"`
	JobID         string `json:"jobId"`
	LogLocation   string `json:"logLocation,omitempty"`
	PlumblineCode Code   `json:"plumblineCode,omitempty"`
}

// The messages of LogsNotFound (Spec 3.5.5, U-27).
const (
	MessageLogNotFound = "log not found"
	MessageLogExpired  = "log expired"
)

// MessageInternal is the message of every 500 answer (Spec 7.2).
const MessageInternal = "internal error"

// Error is an API refusal that a handler returns: a machine code and a
// message for the client. Err is the internal cause; it goes to the log of
// plumbline-api only, never into a response (Spec 7.2).
type Error struct {
	Code    Code
	Message string
	// RetryAfter is the value of the header Retry-After in seconds, or 0
	// for none (rbac-unavailable, Spec 7.2).
	RetryAfter int
	// Replicas is the list of the replica results of a 502 depot-partial
	// answer (Spec 7.4); Write puts it into ErrorResponse.Replicas. Nil for
	// every other answer. Design choice: M2 Q-75.
	Replicas any
	Err      error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

// New returns an Error with code and message.
func New(code Code, message string) *Error { return &Error{Code: code, Message: message} }

// Newf returns an Error with code and a formatted message.
func Newf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// RequestURL is the url field of an ErrorResponse: the scheme, the Host
// header and the escaped path, without the query string (Spec 7.2,
// design decision of the specification).
func RequestURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host + r.URL.EscapedPath()
}

// Reason is the reason field for a status in a mode (Spec 7.2): the HTTP
// reason phrase, except a 409 in strict mode, which has the machine code.
// The extension API and the job API are always strict.
func Reason(status int, code Code, mode Mode) string {
	if status == http.StatusConflict && mode != ModeEE && code != "" {
		return string(code)
	}
	return http.StatusText(status)
}

// Write writes an ErrorResponse for code with the status of the table of
// Spec 7.2 in mode. A code of rbac-unavailable needs RetryAfter; Write sets
// Retry-After from e. Write never writes e.Err.
func Write(w http.ResponseWriter, r *http.Request, mode Mode, e *Error) {
	status := e.Code.Status(mode)
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	WriteJSON(w, status, ErrorResponse{
		Reason:        Reason(status, e.Code, mode),
		Message:       e.Message,
		URL:           RequestURL(r),
		PlumblineCode: e.Code,
		Replicas:      e.Replicas,
	})
}

// WriteError writes err: an *Error (also wrapped) as its ErrorResponse;
// any other error as the 500 answer of Spec 7.2. It logs the internal cause
// with the request ID; the response carries only the fixed text.
func WriteError(w http.ResponseWriter, r *http.Request, mode Mode, log *slog.Logger, err error) {
	var e *Error
	if errors.As(err, &e) {
		if e.Err != nil && log != nil {
			log.Warn("request refused", "code", string(e.Code), "error", e.Err.Error(),
				"requestId", RequestID(w), "path", r.URL.EscapedPath())
		}
		Write(w, r, mode, e)
		return
	}
	WriteInternal(w, r, log, err)
}

// WriteInternal writes the 500 answer of Spec 7.2: message "internal error",
// plumblineCode internal. The full error goes to the log only, because
// driver errors can name hosts, users and databases
// (prototype:internal/httpserver/httpserver.go:L88-L89).
func WriteInternal(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	if log != nil {
		msg := "<nil>"
		if err != nil {
			msg = err.Error()
		}
		log.Error("internal error", "error", msg, "requestId", RequestID(w),
			"method", r.Method, "path", r.URL.EscapedPath())
	}
	Write(w, r, ModeStrict, New(CodeInternal, MessageInternal))
}

// WriteUnauthorized writes the 401 answer of Spec 7.2: no body
// (OA:L2175-L2176).
func WriteUnauthorized(w http.ResponseWriter) {
	w.WriteHeader(http.StatusUnauthorized)
}

// WriteLogsNotFound writes the 404 LogsNotFound body (Spec 7.3.4): code is
// log-not-found or log-expired; logLocation is "" when no log exists.
func WriteLogsNotFound(w http.ResponseWriter, code Code, jobID, logLocation string) {
	msg := MessageLogNotFound
	if code == CodeLogExpired {
		msg = MessageLogExpired
	}
	WriteJSON(w, http.StatusNotFound, LogsNotFound{
		Message: msg, JobID: jobID, LogLocation: logLocation, PlumblineCode: code,
	})
}

// WriteJSON writes v as a JSON body with status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		// The bodies of this package hold only strings; this cannot fail for them.
		status = http.StatusInternalServerError
		body = []byte(`{"reason":"Internal Server Error","message":"internal error","url":"","plumblineCode":"internal"}`)
	}
	h := w.Header()
	h.Set("Content-Type", ContentTypeJSON)
	h.Set("Content-Length", strconv.Itoa(len(body)+1))
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

// RequestID returns the request ID that the middleware set on the response
// (Spec 7.2 "Headers"), or "".
func RequestID(w http.ResponseWriter) string {
	return w.Header().Get(HeaderRequestID)
}
