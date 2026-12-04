package oa

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

// errRecorder records the failures of check.
type errRecorder struct{ errs []string }

func (e *errRecorder) Helper() {}
func (e *errRecorder) Errorf(format string, args ...any) {
	e.errs = append(e.errs, fmt.Sprintf(format, args...))
}

const goodStatus = `{"bootTime":"2026-11-28T06:00:01.120Z","platform":"github","endpoint":"https://api.github.com/",
"app":{"repositoryCount":1,"organizationCount":1},
"scheduler":{"allJobs":{"cron":"30 0 1 * *","lastScheduling":null},"sync":{"cron":"0 */4 * * *","lastScheduling":null}},
"webhooks":{"lastValidWebhookReceived":null},"jobs":{"history":{"processed":0},"queue":{"size":0,"inProgress":[]}},
"renovateVersion":"45.3.2","license":{},"build":{"version":"x"}}`

// CT-08 harness self test (Spec 7.11 step 4 and step 7): check refuses
// each kind of mismatch and accepts the rows of the difference table, so a
// pass of TestCT08Conformance means what it says.
func TestHarnessFindsMismatches(t *testing.T) {
	h := newHarness(t, testVersion)
	tests := []struct {
		name, op, target string
		mode             Mode
		status           int
		headers          map[string]string
		body             string
		want             string // a part of the failure text; "" for no failure
	}{
		{name: "good status", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus},
		{name: "good status ee", op: "getStatus", target: "/system/v1/status", mode: ModeEE, status: 200, body: goodStatus,
			headers: map[string]string{"Renovate-EE-Version": testVersion}},
		{name: "no Plumbline-Version", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Plumbline-Version": ""}, want: "Plumbline-Version"},
		{name: "EE header in strict", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Renovate-EE-Version": testVersion}, want: "Renovate-EE-Version"},
		{name: "no EE header in ee", op: "getStatus", target: "/system/v1/status", mode: ModeEE, status: 200,
			body: goodStatus, want: "Renovate-EE-Version"},
		{name: "no Cache-Control", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Cache-Control": ""}, want: "Cache-Control"},
		{name: "undocumented status", op: "getStatus", target: "/system/v1/status", status: 500,
			body: `{"reason":"Internal Server Error","message":"internal error","url":"x"}`, want: "documents no 500"},
		{name: "unknown extension", op: "getStatus", target: "/system/v1/status", status: 200,
			body: strings.Replace(goodStatus, `"license":{}`, `"license":{},"plumblineX":1`, 1), want: "not an extension field"},
		{name: "schema", op: "getStatus", target: "/system/v1/status", status: 200,
			body: strings.Replace(goodStatus, `"endpoint":"https://api.github.com/",`, "", 1), want: "fails OA"},
		{name: "date-time", op: "getStatus", target: "/system/v1/status", status: 200,
			body: strings.Replace(goodStatus, `2026-11-28T06:00:01.120Z`, `yesterday`, 1), want: "date-time"},
		{name: "media type", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Content-Type": "text/plain; charset=utf-8"}, want: "Content-Type"},
		{name: "charset", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Content-Type": "application/json"}, want: "Spec 7.2"},
		{name: "401 with a body", op: "getStatus", target: "/system/v1/status", status: 401, body: `{}`, want: "no body"},
		{name: "Link without its row", op: "requestAppSync", target: "/system/v1/sync", status: 200,
			body: `{"message":"m"}`, headers: map[string]string{"Link": `</system/v1/sync?cursor=a>; rel="next"`, "x-next-cursor": "a"},
			want: "does not document"},
		{name: "Link of the extension row", op: "getTaskQueue", target: "/system/v1/tasks/queue", mode: ModeEE, status: 200,
			body: `[]`, headers: map[string]string{"Link": `</system/v1/tasks/queue?cursor=a>; rel="next"`, "x-next-cursor": "a",
				"Renovate-EE-Version": testVersion}},
		{name: "Link cursor", op: "getTaskQueue", target: "/system/v1/tasks/queue", status: 200, body: `[]`,
			headers: map[string]string{"Link": `</system/v1/tasks/queue?cursor=a>; rel="next"`, "x-next-cursor": "b"}, want: "cursor"},
		{name: "maxItems", op: "getTaskQueue", target: "/system/v1/tasks/queue", status: 200,
			body: "[" + strings.TrimSuffix(strings.Repeat(`{"id":"1","action":"a","priority":1,"reason":"r","type":"internal","addedAt":"2026-11-28T06:00:01.120Z","attempts":0},`, 101), ",") + "]",
			want: "at most 100"},
		{name: "reason phrase", op: "requestAppSync", target: "/system/v1/sync", status: 403,
			body: `{"reason":"Nope","message":"m","url":"u"}`, want: "reason phrase"},
		{name: "500 text", op: "requestAppSync", target: "/system/v1/sync", status: 500,
			body: `{"reason":"Internal Server Error","message":"dial tcp 127.0.0.1:5432","url":"u"}`, want: "internal error"},
		{name: "logs jobId", op: "downloadJobLogs", target: "/system/v1/jobs/logs/latest", status: 404,
			body: `{"message":"m","jobId":"latest","plumblineCode":"log-not-found"}`, want: "not a uuid"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.mode == "" {
				tc.mode = ModeStrict
			}
			op, err := h.doc.Operation(tc.op)
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(op.Method, tc.target, nil)
			w := httptest.NewRecorder()
			hd := w.Header()
			hd.Set("Plumbline-Version", testVersion)
			hd.Set("Plumbline-Request-Id", "0f8fad5b-d9cb-469f-a165-70867728950e")
			hd.Set("Cache-Control", "no-store")
			if tc.body != "" && tc.status != 401 {
				hd.Set("Content-Type", "application/json; charset=utf-8")
			}
			for k, v := range tc.headers {
				if v == "" {
					hd.Del(k)
				} else {
					hd.Set(k, v)
				}
			}
			w.WriteHeader(tc.status)
			_, _ = w.WriteString(tc.body)
			rec := &errRecorder{}
			h.check(rec, op, Request{Op: tc.op, Mode: tc.mode}, r, w)
			if tc.want == "" {
				if len(rec.errs) != 0 {
					t.Fatalf("failures %v", rec.errs)
				}
				return
			}
			for _, e := range rec.errs {
				if strings.Contains(e, tc.want) {
					return
				}
			}
			t.Fatalf("failures %v, want one with %q", rec.errs, tc.want)
		})
	}
}
