package apierr

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCodeStatus checks the status column of the table of Spec 7.2 for each
// code, including the job API codes (413, 415, 422) and rbac-unavailable in
// both modes (ADR-034).
func TestCodeStatus(t *testing.T) {
	want := map[Code]int{
		CodeAPIDisabled: 404, CodeBodyTooLarge: 400, CodeInvalidBody: 400, CodeInvalidLimit: 400,
		CodeInvalidCursor: 400, CodeInvalidParameter: 400, CodeInvalidOrgRepo: 400,
		CodeRepoNotInstalled: 404, CodeInstallationSuspended: 404, CodeOrgNotFound: 404,
		CodeRBACUnavailable: 503, CodeQueueNotFound: 404, CodeReservedQueueName: 400,
		CodeQueueExists: 409, CodeQueueLocked: 409, CodeQueueAssigned: 409, CodeQueueInUse: 409,
		CodeDeclaredInConfig: 409, CodeExecPoolQueue: 409, CodeRepoCacheNotFound: 404,
		CodeDomainNotFound: 404, CodeDepotDisabled: 404, CodeAttemptNotActive: 409, CodeJobCancelled: 409,
		CodeUploadInProgress: 409, CodeContentSHA256Mismatch: 422, CodeUploadTooLarge: 413,
		CodeUnsupportedEncoding: 415, CodeAPIKeyNotFound: 404, CodeDepotPartial: 502,
		CodeJobNotFound: 404, CodeLogNotFound: 404, CodeLogExpired: 404,
		CodeLatestNeedsRepository: 400, CodeJobFinished: 409, CodeTooManyStreams: 503, CodeInternal: 500,
	}
	if len(want) != len(Codes) {
		t.Fatalf("table has %d codes, Codes has %d", len(want), len(Codes))
	}
	for _, c := range Codes {
		if got := c.Status(ModeStrict); got != want[c] {
			t.Errorf("%s: strict status %d, want %d", c, got, want[c])
		}
		if !c.Valid() {
			t.Errorf("%s not valid", c)
		}
	}
	if got := CodeRBACUnavailable.Status(ModeEE); got != 500 {
		t.Errorf("rbac-unavailable in ee mode: %d, want 500", got)
	}
	if Code("nope").Valid() || Code("nope").Status(ModeStrict) != 500 {
		t.Error("unknown code")
	}
}

// TestWriteReason checks the reason rule of Spec 7.2: a 409 has the machine
// code in strict mode and "Conflict" in ee mode; other statuses have the
// HTTP reason phrase in both modes. The url field has the scheme, the host
// and the escaped path, without the query.
func TestWriteReason(t *testing.T) {
	cases := []struct {
		name   string
		mode   Mode
		code   Code
		status int
		reason string
	}{
		{"409 strict", ModeStrict, CodeDeclaredInConfig, 409, "declared-in-config"},
		{"409 ee", ModeEE, CodeDeclaredInConfig, 409, "Conflict"},
		{"404 strict", ModeStrict, CodeRepoNotInstalled, 404, "Not Found"},
		{"404 ee", ModeEE, CodeRepoNotInstalled, 404, "Not Found"},
		{"413", ModeStrict, CodeUploadTooLarge, 413, "Request Entity Too Large"},
		{"415", ModeStrict, CodeUnsupportedEncoding, 415, "Unsupported Media Type"},
		{"422", ModeStrict, CodeContentSHA256Mismatch, 422, "Unprocessable Entity"},
		{"503 rbac strict", ModeStrict, CodeRBACUnavailable, 503, "Service Unavailable"},
		{"500 rbac ee", ModeEE, CodeRBACUnavailable, 500, "Internal Server Error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "https://plumbline.lan.example/system/v1/jobs/a%2Fb?x=1", nil)
			r.TLS = &tls.ConnectionState{}
			w := httptest.NewRecorder()
			Write(w, r, c.mode, &Error{Code: c.code, Message: "m", RetryAfter: 7})
			if w.Code != c.status {
				t.Fatalf("status %d, want %d", w.Code, c.status)
			}
			if ct := w.Header().Get("Content-Type"); ct != ContentTypeJSON {
				t.Errorf("Content-Type %q", ct)
			}
			if w.Header().Get("Retry-After") != "7" {
				t.Errorf("Retry-After %q", w.Header().Get("Retry-After"))
			}
			var body map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["reason"] != c.reason || body["plumblineCode"] != string(c.code) || body["message"] != "m" {
				t.Errorf("body %v", body)
			}
			if body["url"] != "https://plumbline.lan.example/system/v1/jobs/a%2Fb" {
				t.Errorf("url %v", body["url"])
			}
		})
	}
}

// TestWriteErrorHidesInternalText checks that a response never contains the
// text of an internal error (Spec 7.2): the client gets "internal error",
// the log gets the cause with the request ID.
func TestWriteErrorHidesInternalText(t *testing.T) {
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, nil))
	secret := `failed to connect to host=db.internal user=plumbline_api database=plumbline`
	for _, err := range []error{errors.New(secret), &Error{Code: CodeInvalidBody, Message: "bad", Err: errors.New(secret)}} {
		r := httptest.NewRequest("GET", "/x", nil)
		w := httptest.NewRecorder()
		w.Header().Set(HeaderRequestID, "req-1")
		WriteError(w, r, ModeStrict, log, err)
		if strings.Contains(w.Body.String(), "db.internal") || strings.Contains(w.Body.String(), "plumbline_api") {
			t.Errorf("response has internal text: %s", w.Body.String())
		}
	}
	if !strings.Contains(logBuf.String(), "db.internal") || !strings.Contains(logBuf.String(), "req-1") {
		t.Errorf("log misses the cause or the request ID: %s", logBuf.String())
	}
	r := httptest.NewRequest("GET", "/x", nil)
	w := httptest.NewRecorder()
	WriteError(w, r, ModeStrict, nil, errors.New(secret))
	var body ErrorResponse
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != 500 || body.Message != MessageInternal || body.PlumblineCode != CodeInternal ||
		body.Reason != "Internal Server Error" {
		t.Errorf("500 answer %d %+v", w.Code, body)
	}
}

// TestDecodeStrict checks the strict decode of Spec 7.2: unknown fields,
// trailing data, an empty body and a body that is not JSON give
// invalid-body; a body above the limit gives body-too-large (Spec 7.1).
func TestDecodeStrict(t *testing.T) {
	type req struct {
		Repository string `json:"repository"`
	}
	cases := []struct {
		name  string
		body  string
		limit int64
		code  Code
	}{
		{"ok", `{"repository":"a/b"}`, 0, ""},
		{"unknown field", `{"repository":"a/b","x":1}`, 0, CodeInvalidBody},
		{"trailing value", `{"repository":"a/b"} {}`, 0, CodeInvalidBody},
		{"empty", ``, 0, CodeInvalidBody},
		{"not json", `repository=a`, 0, CodeInvalidBody},
		{"wrong type", `{"repository":1}`, 0, CodeInvalidBody},
		{"too large", `{"repository":"a/b"}`, 5, CodeBodyTooLarge},
		// Spec 7.2 "Extension fields": the keys of a strict schema are
		// case-sensitive (JSON Schema); encoding/json alone is not.
		{"key differs in case", `{"Repository":"a/b"}`, 0, CodeInvalidBody},
		{"key in upper case", `{"REPOSITORY":"a/b"}`, 0, CodeInvalidBody},
		// Spec 7.5, Spec 7.3.4: a body that is not an object is refused.
		{"null", `null`, 0, CodeInvalidBody},
		{"null with space", ` null `, 0, CodeInvalidBody},
		{"array", `[]`, 0, CodeInvalidBody},
		{"string", `"a/b"`, 0, CodeInvalidBody},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var v req
			err := DecodeStrict(strings.NewReader(c.body), &v, c.limit)
			if c.code == "" {
				if err != nil || v.Repository != "a/b" {
					t.Fatalf("err %v, v %+v", err, v)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) || e.Code != c.code {
				t.Fatalf("err %v, want %s", err, c.code)
			}
		})
	}
}

// TestDecodeStrictNested checks the case-sensitive keys of Spec 7.2 in a
// nested object, a pointer to an object, a slice of objects, a field
// without a tag, an embedded struct and a field with the tag "-".
func TestDecodeStrictNested(t *testing.T) {
	type disk struct {
		Source string `json:"source"`
	}
	type Base struct {
		Kind string `json:"kind"`
	}
	type body struct {
		Base
		Plain  string
		Disks  []disk `json:"disks"`
		One    *disk  `json:"one,omitempty"`
		Hidden string `json:"-"`
	}
	for _, c := range []struct {
		body string
		ok   bool
	}{
		{`{"kind":"a","Plain":"p","disks":[{"source":"/dev/vda"}],"one":{"source":"x"}}`, true},
		{`{"disks":null,"one":null}`, true},
		{`{"Kind":"a"}`, false},
		{`{"plain":"p"}`, false},
		{`{"disks":[{"Source":"/dev/vda"}]}`, false},
		{`{"disks":[null]}`, false},
		{`{"disks":[{"source":"a"},{"SOURCE":"b"}]}`, false},
		{`{"one":{"Source":"x"}}`, false},
		{`{"Hidden":"h"}`, false},
		{`{"-":"h"}`, false},
		{`{"Base":{"kind":"a"}}`, false},
	} {
		var v body
		err := DecodeStrictBytes([]byte(c.body), &v)
		var e *Error
		if c.ok != (err == nil) || (err != nil && (!errors.As(err, &e) || e.Code != CodeInvalidBody)) {
			t.Errorf("%s: err %v", c.body, err)
		}
	}
}

// TestWriteLogsNotFound checks the LogsNotFound body of Spec 7.3.4.
func TestWriteLogsNotFound(t *testing.T) {
	w := httptest.NewRecorder()
	WriteLogsNotFound(w, CodeLogExpired, "fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb", "coderpunch/h3xinfra/x.log")
	want := `{"message":"log expired","jobId":"fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb","logLocation":"coderpunch/h3xinfra/x.log","plumblineCode":"log-expired"}` + "\n"
	if w.Code != 404 || w.Body.String() != want {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	WriteLogsNotFound(w, CodeLogNotFound, "j", "")
	if !strings.Contains(w.Body.String(), `"message":"log not found"`) || strings.Contains(w.Body.String(), "logLocation") {
		t.Errorf("%s", w.Body.String())
	}
}

// TestWriteUnauthorized checks that a 401 has no body (Spec 7.2, OA:L2175-L2176).
func TestWriteUnauthorized(t *testing.T) {
	w := httptest.NewRecorder()
	WriteUnauthorized(w)
	if w.Code != http.StatusUnauthorized || w.Body.Len() != 0 {
		t.Errorf("%d %q", w.Code, w.Body.String())
	}
}

// TestWriteReplicas: the 502 depot-partial body of Spec 7.4 is the
// ErrorResponse and the list replicas; Write takes the list from
// Error.Replicas (M2 Q-75). Every other answer has no replicas member.
func TestWriteReplicas(t *testing.T) {
	type replica struct {
		Replica string `json:"replica"`
		Error   string `json:"error,omitempty"`
	}
	r := httptest.NewRequest(http.MethodPost, "https://api.example/plumbline/v1/depot/purge", nil)
	w := httptest.NewRecorder()
	Write(w, r, ModeStrict, &Error{Code: CodeDepotPartial, Message: "1 of 2 depot-http replicas did not answer",
		Replicas: []replica{{Replica: "depot-http-0"}, {Replica: "depot-http-1", Error: "timeout"}}})
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", w.Code)
	}
	want := `{"reason":"Bad Gateway","message":"1 of 2 depot-http replicas did not answer","url":"https://api.example/plumbline/v1/depot/purge","plumblineCode":"depot-partial","replicas":[{"replica":"depot-http-0"},{"replica":"depot-http-1","error":"timeout"}]}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
	w = httptest.NewRecorder()
	Write(w, r, ModeStrict, New(CodeDepotDisabled, "depot-http is off"))
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "replicas") {
		t.Errorf("depot-disabled: status %d body %s", w.Code, w.Body.String())
	}
}
