package harness

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// errRecorder records the failures of Check.
type errRecorder struct{ errs []string }

func (e *errRecorder) Helper() {}
func (e *errRecorder) Errorf(format string, args ...any) {
	e.errs = append(e.errs, fmt.Sprintf(format, args...))
}

const testVersion = "0.4.0-selftest"

const goodStatus = `{"bootTime":"2026-11-28T06:00:01.120Z","platform":"github","endpoint":"https://api.github.com/",
"app":{"repositoryCount":1,"organizationCount":1},
"scheduler":{"allJobs":{"cron":"30 0 1 * *","lastScheduling":null},"sync":{"cron":"0 */4 * * *","lastScheduling":null}},
"webhooks":{"lastValidWebhookReceived":null},"jobs":{"history":{"processed":0},"queue":{"size":0,"inProgress":[]}},
"renovateVersion":"45.3.2","license":{},"build":{"version":"x"}}`

const (
	internalBody = `{"reason":"Internal Server Error","message":"internal error","url":"u","plumblineCode":"internal"}`
	rbacStrict   = `{"reason":"Service Unavailable","message":"retry later","url":"u","plumblineCode":"rbac-unavailable"}`
	rbacEE       = `{"reason":"Internal Server Error","message":"internal error","url":"u","plumblineCode":"rbac-unavailable"}`
	disabledBody = `{"reason":"Not Found","message":"off","url":"u","plumblineCode":"api-disabled"}`
	tooLargeBody = `{"reason":"Bad Request","message":"big","url":"u","plumblineCode":"body-too-large"}`
	poolPending  = `{"name":"default","queues":["all"],"class":"m","image":"i","renovateVersion":null,"exec":false,
"caps":{"maxConcurrentJobs":1,"jobTimeoutMinutes":60},"depot":{"kv":"off","http":false,"state":false,"mergeConfidence":false},
"activeJobs":[],"configCheck":{"state":"pending","configChecksum":"","message":null,"finishedAt":null}}`
)

// gqlOK is a GraphqlResponse of a search (OA:L2243-L2262), gqlCT its
// media type (Spec 7.2 header table).
const gqlOK = `{"data":{"searchPackages":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}}`

var gqlCT = map[string]string{"Content-Type": "application/graphql-response+json; charset=utf-8"}

// Spec 7.7, M5 plan Section 2.12: the media types whose body the harness
// validates as JSON.
func TestIsJSONMediaType(t *testing.T) {
	for mt, want := range map[string]bool{"application/json": true, "application/graphql-response+json": true,
		"application/problem+json": true, "text/plain": false, "text/event-stream": false, "application/jsonx": false,
		"text/x+json": false} {
		if IsJSONMediaType(mt) != want {
			t.Errorf("%s: %v", mt, !want)
		}
	}
}

func conflict(reason, code string) string {
	return `{"reason":"` + reason + `","message":"m","url":"u","plumblineCode":"` + code + `"}`
}

// selfCase is one answer that Check must accept (want "") or refuse with a
// failure of the rule want.
type selfCase struct {
	name, op, target string
	ext              bool // the profile of CT-05
	mode             Mode
	scheme           string
	status           int
	headers          map[string]string
	body             string
	want             string
}

// Harness self test (Spec 7.11 steps 4 and 7): Check refuses each kind of
// mismatch, one case for each rule R1 to R12, and accepts the rows of the
// table "Allowed differences", so that a pass of CT-04, CT-05 and CT-08
// means what it says.
func TestHarnessFindsMismatches(t *testing.T) {
	oa := New(OAProfile(t, testVersion))
	ext := New(ExtProfile(t, testVersion))
	ee := map[string]string{"Renovate-EE-Version": testVersion}
	tests := []selfCase{
		{name: "good status", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus},
		{name: "good status ee", op: "getStatus", target: "/system/v1/status", mode: ModeEE, status: 200, body: goodStatus, headers: ee},
		// R1: undocumented statuses and the rows of Spec 7.11.
		{name: "R1 undocumented status", op: "requestAppSync", target: "/system/v1/sync", status: 409,
			body: conflict("Conflict", "queue-exists"), want: RuleStatus},
		{name: "R1 getStatus 500 row", op: "getStatus", target: "/system/v1/status", status: 500, body: internalBody},
		{name: "R1 getStatus 500 row ee", op: "getStatus", target: "/system/v1/status", mode: ModeEE, status: 500,
			body: internalBody, headers: ee},
		{name: "R1 rbac 503 row", op: "getOrgs", target: "/api/v1/orgs", scheme: SchemeRBAC, status: 503, body: rbacStrict,
			headers: map[string]string{"Retry-After": "60"}},
		{name: "R1 rbac 503 not in ee", op: "getOrgs", target: "/api/v1/orgs", mode: ModeEE, scheme: SchemeRBAC, status: 503,
			body: rbacStrict, headers: map[string]string{"Retry-After": "60", "Renovate-EE-Version": testVersion}, want: RuleStatus},
		{name: "R1 rbac 500 in ee", op: "getOrgs", target: "/api/v1/orgs", mode: ModeEE, scheme: SchemeRBAC, status: 500,
			body: rbacEE, headers: map[string]string{"Retry-After": "60", "Renovate-EE-Version": testVersion}},
		{name: "R1 503 with another code", op: "getOrgs", target: "/api/v1/orgs", scheme: SchemeRBAC, status: 503,
			body: conflict("Service Unavailable", "internal"), headers: map[string]string{"Retry-After": "60"}, want: RuleStatus},
		{name: "R1 system 503 for the allowlist", op: "getStatus", target: "/system/v1/status", scheme: SchemeAllowlist,
			status: 503, body: rbacStrict, headers: map[string]string{"Retry-After": "5"}},
		{name: "R1 system 503 for a platform token outside the allowlist", op: "getStatus", target: "/system/v1/status",
			scheme: SchemeRBAC, status: 503, body: rbacStrict, headers: map[string]string{"Retry-After": "60"}},
		{name: "R1 system 503 for a bypass user", op: "getStatus", target: "/system/v1/status", scheme: SchemeBypass,
			status: 503, body: rbacStrict, headers: map[string]string{"Retry-After": "60"}},
		{name: "R1 system 500 in ee for a platform token outside the allowlist", op: "getStatus", target: "/system/v1/status",
			mode: ModeEE, scheme: SchemeRBAC, status: 500, body: rbacEE,
			headers: map[string]string{"Retry-After": "60", "Renovate-EE-Version": testVersion}},
		{name: "R1 system 503 for another caller", op: "getStatus", target: "/system/v1/status", scheme: SchemeSecret,
			status: 503, body: rbacStrict, headers: map[string]string{"Retry-After": "5"}, want: RuleStatus},
		{name: "R1 api-disabled row", op: "getStatus", target: "/system/v1/status", mode: ModeEE, status: 404,
			body: disabledBody, headers: ee},
		{name: "R1 404 without api-disabled", op: "getStatus", target: "/system/v1/status", status: 404,
			body: conflict("Not Found", "org-not-found"), want: RuleStatus},
		{name: "R1 body-too-large row", op: "getStatus", target: "/system/v1/status", status: 400, body: tooLargeBody},
		{name: "R11 not on a success with reason", op: "getJobDetail", ext: true, target: "/plumbline/v1/jobs/x", status: 404,
			body: `{"reason":"hourly","message":"m","url":"u","plumblineCode":"job-not-found"}`, want: RuleErrorBody},
		{name: "R1 system 500 in ee for the allowlist", op: "getStatus", target: "/system/v1/status", mode: ModeEE,
			scheme: SchemeAllowlist, status: 500, body: rbacEE, headers: map[string]string{"Retry-After": "5", "Renovate-EE-Version": testVersion}},
		{name: "R1 rbac 500 row not in strict", op: "getStatus", target: "/system/v1/status", scheme: SchemeAllowlist,
			status: 500, body: rbacEE, headers: map[string]string{"Retry-After": "5"}, want: RuleStatus},
		{name: "R1 system 500 in ee for another caller", op: "getStatus", target: "/system/v1/status", mode: ModeEE,
			scheme: SchemeSecret, status: 500, body: rbacEE, headers: map[string]string{"Retry-After": "5", "Renovate-EE-Version": testVersion},
			want: RuleStatus},
		{name: "R1 api-disabled on a documented 404", op: "downloadJobLogs", target: "/system/v1/jobs/logs/x", status: 404,
			body: disabledBody},
		{name: "R9 api-disabled body not an ErrorResponse", op: "downloadJobLogs", target: "/system/v1/jobs/logs/x", status: 404,
			body: `{"message":"off","plumblineCode":"api-disabled"}`, want: RuleBody},
		{name: "R8 api-disabled body not JSON", op: "downloadJobLogs", target: "/system/v1/jobs/logs/x", status: 404,
			headers: map[string]string{"Content-Type": "text/plain; charset=utf-8"}, body: disabledBody, want: RuleContentType},
		{name: "R2 undocumented status without Plumbline-Version", op: "getStatus", target: "/system/v1/status", status: 400,
			body: tooLargeBody, headers: map[string]string{"Plumbline-Version": ""}, want: RuleVersion},
		{name: "R1 declared-in-config row", op: "updateWorkerQueue", target: "/system/v1/queues/q", mode: ModeEE,
			status: 409, body: conflict("Conflict", "declared-in-config"), headers: ee},
		{name: "R1 409 row with another code", op: "updateWorkerQueue", target: "/system/v1/queues/q", status: 409,
			body: conflict("queue-locked", "queue-locked"), want: RuleStatus},
		{name: "R1 getPullRequests 404 strict", op: "getPullRequests", target: "/api/v1/repos/a/b/-/pulls", status: 404,
			body: conflict("Not Found", "repo-not-installed")},
		{name: "R1 getPullRequests 404 ee", op: "getPullRequests", target: "/api/v1/repos/a/b/-/pulls", mode: ModeEE,
			status: 404, body: conflict("Not Found", "repo-not-installed"), headers: ee, want: RuleStatus},
		// R2 to R5: the headers of Spec 7.2.
		{name: "R2 no Plumbline-Version", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Plumbline-Version": ""}, want: RuleVersion},
		{name: "R3 request id", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Plumbline-Request-Id": "abc"}, want: RuleRequestID},
		{name: "R4 no Cache-Control", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Cache-Control": ""}, want: RuleCacheControl},
		{name: "R5 EE header in strict", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: ee, want: RuleEEHeader},
		{name: "R5 no EE header in ee", op: "getStatus", target: "/system/v1/status", mode: ModeEE, status: 200,
			body: goodStatus, want: RuleEEHeader},
		{name: "R5 EE header on the extension API", op: "listPools", target: "/plumbline/v1/pools", ext: true, mode: ModeEE,
			status: 200, body: "[" + poolPending + "]", headers: ee, want: RuleEEHeader},
		{name: "R5 extension API in ee mode", op: "listPools", target: "/plumbline/v1/pools", ext: true, mode: ModeEE,
			status: 200, body: "[" + poolPending + "]"},
		// R6, R7: Link, x-next-cursor, Location.
		{name: "R6 Link without its row", op: "requestAppSync", target: "/system/v1/sync", status: 200,
			body: `{"message":"m"}`, headers: map[string]string{"Link": `</system/v1/sync?cursor=a>; rel="next"`, "x-next-cursor": "a"},
			want: RuleHeaders},
		{name: "R6 Link of the extension row", op: "getTaskQueue", target: "/system/v1/tasks/queue", mode: ModeEE, status: 200,
			body: `[]`, headers: map[string]string{"Link": `</system/v1/tasks/queue?cursor=a>; rel="next"`, "x-next-cursor": "a",
				"Renovate-EE-Version": testVersion}},
		{name: "R6 Location missing", op: "createWorkerQueue", target: "/system/v1/queues", status: 201, want: RuleHeaders},
		{name: "R6 Location present", op: "createWorkerQueue", target: "/system/v1/queues", status: 201,
			headers: map[string]string{"Location": "/system/v1/queues?name=q"}},
		{name: "R7 Link cursor", op: "getTaskQueue", target: "/system/v1/tasks/queue", status: 200, body: `[]`,
			headers: map[string]string{"Link": `</system/v1/tasks/queue?cursor=a>; rel="next"`, "x-next-cursor": "b"}, want: RuleLink},
		{name: "R7 Link query", op: "getOrgs", target: "/api/v1/orgs?limit=1&state=all", status: 200, body: `[]`,
			headers: map[string]string{"Link": `</api/v1/orgs?limit=1&cursor=a>; rel="next"`, "x-next-cursor": "a"}, want: RuleLink},
		{name: "R7 Link absolute", op: "getOrgs", target: "/api/v1/orgs", status: 200, body: `[]`,
			headers: map[string]string{"Link": `<https://x/api/v1/orgs?cursor=a>; rel="next"`, "x-next-cursor": "a"}, want: RuleLink},
		{name: "R7 cursor without Link", op: "getOrgs", target: "/api/v1/orgs", status: 200, body: `[]`,
			headers: map[string]string{"x-next-cursor": "a"}, want: RuleLink},
		// R8 to R10: the body.
		{name: "R8 media type", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Content-Type": "text/plain; charset=utf-8"}, want: RuleContentType},
		{name: "R8 charset", op: "getStatus", target: "/system/v1/status", status: 200, body: goodStatus,
			headers: map[string]string{"Content-Type": "application/json"}, want: RuleContentType},
		{name: "R9 schema", op: "getStatus", target: "/system/v1/status", status: 200,
			body: strings.Replace(goodStatus, `"endpoint":"https://api.github.com/",`, "", 1), want: RuleBody},
		{name: "R9 date-time", op: "getStatus", target: "/system/v1/status", status: 200,
			body: strings.Replace(goodStatus, `2026-11-28T06:00:01.120Z`, `yesterday`, 1), want: RuleBody},
		{name: "R9 401 with a body", op: "getStatus", target: "/system/v1/status", status: 401, body: `{}`, want: RuleBody},
		{name: "R9 maxItems", op: "getTaskQueue", target: "/system/v1/tasks/queue", status: 200,
			body: "[" + strings.TrimSuffix(strings.Repeat(`{"id":"1","action":"a","priority":1,"reason":"r","type":"internal","addedAt":"2026-11-28T06:00:01.120Z","attempts":0},`, 101), ",") + "]",
			want: RuleBody},
		{name: "R9 logs jobId", op: "downloadJobLogs", target: "/system/v1/jobs/logs/latest", status: 404,
			body: `{"message":"m","jobId":"latest","plumblineCode":"log-not-found"}`, want: RuleBody},
		{name: "R9 contract null rule", op: "listPools", target: "/plumbline/v1/pools", ext: true, status: 200,
			body: "[" + strings.Replace(poolPending, `"configChecksum":""`, `"configChecksum":null`, 1) + "]", want: RuleBody},
		{name: "R10 unknown extension", op: "getStatus", target: "/system/v1/status", status: 200,
			body: strings.Replace(goodStatus, `"license":{}`, `"license":{},"plumblineX":1`, 1), want: RuleExtension},
		{name: "R10 undeclared member of the contract", op: "listPools", target: "/plumbline/v1/pools", ext: true,
			status: 200, body: "[" + strings.Replace(poolPending, `"exec":false`, `"exec":false,"plumblineX":1`, 1) + "]",
			want: RuleExtension},
		// R11: the error body.
		{name: "R11 reason phrase", op: "requestAppSync", target: "/system/v1/sync", status: 403,
			body: `{"reason":"Nope","message":"m","url":"u"}`, want: RuleErrorBody},
		{name: "R11 500 text", op: "requestAppSync", target: "/system/v1/sync", status: 500,
			body: `{"reason":"Internal Server Error","message":"dial tcp 127.0.0.1:5432","url":"u"}`, want: RuleErrorBody},
		{name: "R11 409 strict machine code", op: "createWorkerQueue", target: "/system/v1/queues", status: 409,
			body: conflict("queue-exists", "queue-exists")},
		{name: "R11 409 strict phrase", op: "createWorkerQueue", target: "/system/v1/queues", status: 409,
			body: conflict("Conflict", "queue-exists"), want: RuleErrorBody},
		{name: "R11 409 ee phrase", op: "createWorkerQueue", target: "/system/v1/queues", mode: ModeEE, status: 409,
			body: conflict("Conflict", "queue-exists"), headers: ee},
		{name: "R11 409 ee machine code", op: "createWorkerQueue", target: "/system/v1/queues", mode: ModeEE, status: 409,
			body: conflict("queue-exists", "queue-exists"), headers: ee, want: RuleErrorBody},
		{name: "R11 extension 409 is strict in ee", op: "cancelJob", target: "/plumbline/v1/jobs/x/cancel", ext: true,
			mode: ModeEE, status: 409, body: conflict("Conflict", "job-finished"), want: RuleErrorBody},
		// R8 to R10 for the GraphQL media type application/graphql-response+json
		// (Spec 7.7; Design choice: M5 Q-30; M5 plan Section 2.12): the
		// body is validated as JSON against GraphqlResponse.
		{name: "R8 graphql media type", op: "systemPackagesGraphql", target: "/system/v1beta1/packages/graphql", status: 200,
			body: gqlOK, headers: gqlCT},
		{name: "R8 graphql legacy json", op: "systemPackagesGraphql", target: "/system/v1beta1/packages/graphql", status: 200,
			body: gqlOK},
		{name: "R8 graphql charset", op: "systemPackagesGraphql", target: "/system/v1beta1/packages/graphql", status: 200,
			body: gqlOK, headers: map[string]string{"Content-Type": "application/graphql-response+json"}, want: RuleContentType},
		{name: "R9 graphql schema", op: "systemPackagesGraphql", target: "/system/v1beta1/packages/graphql", status: 200,
			body: `{"errors":[]}`, headers: gqlCT, want: RuleBody},
		{name: "R9 graphql not JSON", op: "systemPackagesGraphql", target: "/system/v1beta1/packages/graphql", status: 200,
			body: `{"data":`, headers: gqlCT, want: RuleBody},
		{name: "R10 graphql member outside the closed schema", op: "systemPackagesGraphql",
			target: "/system/v1beta1/packages/graphql", status: 200, body: `{"data":{},"plumblineCode":"x"}`, headers: gqlCT,
			want: RuleBody},
		{name: "R8 graphql 400", op: "orgPackagesGraphql", target: "/api/v1beta1/orgs/a/-/packages/graphql", status: 400,
			body: `{"errors":[{"message":"m","extensions":{"code":"BAD_REQUEST"}}]}`, headers: gqlCT},
		// R12: Retry-After.
		{name: "R12 503 without Retry-After", op: "getOrgs", target: "/api/v1/orgs", scheme: SchemeRBAC, status: 503,
			body: rbacStrict, want: RuleRetryAfter},
		{name: "R12 ee 500 without Retry-After", op: "getOrgs", target: "/api/v1/orgs", mode: ModeEE, scheme: SchemeRBAC,
			status: 500, body: rbacEE, headers: ee, want: RuleRetryAfter},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.mode == "" {
				tc.mode = ModeStrict
			}
			h := oa
			if tc.ext {
				h = ext
			}
			op, err := h.P.Doc.Operation(tc.op)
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
			h.Check(rec, op, Request{Op: tc.op, Mode: tc.mode, Scheme: tc.scheme}, r, w)
			if tc.want == "" {
				if len(rec.errs) != 0 {
					t.Fatalf("failures %v", rec.errs)
				}
				return
			}
			for _, e := range rec.errs {
				if strings.HasPrefix(e, tc.want) {
					return
				}
			}
			t.Fatalf("failures %v, want one of rule %s", rec.errs, tc.want)
		})
	}
}

// Harness self test (Spec 7.11 steps 3 and 5): the coverage check names
// each documented status that a mode did not call, and the scheme check
// each scheme without a success answer.
func TestHarnessCoverage(t *testing.T) {
	h := New(OAProfile(t, testVersion))
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Plumbline-Version", testVersion)
		w.Header().Set("Plumbline-Request-Id", "0f8fad5b-d9cb-469f-a165-70867728950e")
		w.Header().Set("Cache-Control", "no-store")
		if r.Header.Get("X-Mode") == "ee" {
			w.Header().Set("Renovate-EE-Version", testVersion)
		}
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{"message":"sync task successfully enqueued"}`))
	})
	for _, m := range Modes {
		hd := map[string]string{"X-Mode": string(m)}
		h.Do(t, ok, Request{Op: "requestAppSync", Mode: m, Header: hd, Auth: "x", Scheme: SchemeSecret, Valid: true, Expect: 200})
		h.Do(t, ok, Request{Op: "requestAppSync", Mode: m, Header: hd, Expect: 401})
	}
	rec := &errRecorder{}
	h.CheckCoverage(rec, []string{"requestAppSync", "noSuchOperation"})
	want := []string{"documented status 403 was not called in mode strict", "documented status 500 was not called in mode ee",
		"no operation noSuchOperation"}
	for _, w := range want {
		if !strings.Contains(strings.Join(rec.errs, "\n"), w) {
			t.Errorf("coverage failures %v, want one with %q", rec.errs, w)
		}
	}
	if strings.Contains(strings.Join(rec.errs, "\n"), "status 200 was not called") {
		t.Errorf("coverage failures %v name a status that was called", rec.errs)
	}
	rec = &errRecorder{}
	h.CheckSchemes(rec, []string{"requestAppSync"}, []string{SchemeSecret, SchemeAllowlist})
	if len(rec.errs) != 2 || !strings.Contains(rec.errs[0], "scheme A") {
		t.Errorf("scheme failures %v, want scheme A in both modes", rec.errs)
	}
}

// Spec 7.11 step 1: Target refuses a case that is marked valid but whose
// parameters fail the file, and a query parameter outside the file and the
// extension rows.
func TestHarnessRefusesBadCases(t *testing.T) {
	h := New(OAProfile(t, testVersion))
	op, err := h.P.Doc.Operation("getOrgs")
	if err != nil {
		t.Fatal(err)
	}
	ft := &fatalRecorder{T: t}
	func() {
		defer func() { _ = recover() }()
		h.Target(ft, op, Request{Op: "getOrgs", Mode: ModeStrict, Query: map[string][]string{"x": {"1"}}})
	}()
	if !strings.Contains(ft.msg, "neither in the file") {
		t.Errorf("unknown query parameter: %q", ft.msg)
	}
	ft = &fatalRecorder{T: t}
	func() {
		defer func() { _ = recover() }()
		h.Target(ft, op, Request{Op: "getOrgs", Mode: ModeStrict, Valid: true, Query: map[string][]string{"limit": {"0"}}})
	}()
	if !strings.Contains(ft.msg, "marked valid") {
		t.Errorf("invalid limit marked valid: %q", ft.msg)
	}
	if got := h.Target(t, op, Request{Op: "getOrgs", Mode: ModeStrict, Valid: true,
		Query: map[string][]string{"limit": {"5"}}}); got != "/api/v1/orgs?limit=5" {
		t.Errorf("target %q", got)
	}
}

// fatalRecorder records the first Fatalf and stops the call with a panic.
type fatalRecorder struct {
	*testing.T
	msg string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
	panic(f.msg)
}

// Spec 7.4 (M4 Q-41): the rules of the events of a live log stream.
func TestCheckEvents(t *testing.T) {
	const end = "event: end\ndata: {\"jobId\":\"fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb\",\"status\":\"success\"}\n\n"
	for _, tc := range []struct {
		name, body string
		problems   int
	}{
		{"empty", "", 0},
		{"example", "id: 17:4\nevent: log\ndata: {\"level\":30}\n\n" + end, 0},
		{"keep-alive and split data", ": keep-alive\n\nid: 0:0\nevent: log\ndata: {\"a\":\ndata: 1}\n\n", 0},
		{"bad id", "id: 17\nevent: log\ndata: {}\n\n", 1},
		{"ids not in order", "id: 1:2\nevent: log\ndata: {}\n\nid: 1:2\nevent: log\ndata: {}\n\n", 1},
		{"data not an object", "id: 0:0\nevent: log\ndata: 42\n\n", 1},
		{"retry field", "retry: 10\nid: 0:0\nevent: log\ndata: {}\n\n", 1},
		{"event after end", end + "id: 0:0\nevent: log\ndata: {}\n\n", 1},
		{"end with id", "id: 0:0\n" + end, 1},
		{"end without status", "event: end\ndata: {\"jobId\":\"fd6e1e01-9b8c-4cf2-826e-7cd91e33c2eb\"}\n\n", 1},
		{"other event", "event: other\ndata: {}\n\n", 1},
		{"cut", "id: 0:0\nevent: log\ndata: {}\n", 1},
	} {
		if got := CheckEvents(tc.body); len(got) != tc.problems {
			t.Errorf("%s: problems %v, want %d", tc.name, got, tc.problems)
		}
	}
}
