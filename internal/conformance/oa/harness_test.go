// Package oa is test CT-08 (Spec 13.2): the OpenAPI conformance method of
// Spec 7.11 for the System operations of M1 and the operation
// enqueueRepoJobPublic, which M1 serves for the server API secret (Spec
// 7.3.1 row 19). It calls the real handler of internal/restapi on a seeded
// scratch database, one time for each documented status code, in the modes
// strict and ee, and checks the status, the headers and the body against
// the OA copy in third_party/mend with the validator of
// internal/conformance/openapi.
package oa

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/coderpunch/plumbline/internal/conformance/openapi"
)

// mendDir is third_party/mend of the repository (Spec 7.3.1, ADR-028).
var mendDir = filepath.Join("..", "..", "..", "third_party", "mend")

var (
	docOnce sync.Once
	doc     *openapi.Doc
	docErr  error
)

// loadOA loads the OA copy one time for the package.
func loadOA(t *testing.T) *openapi.Doc {
	t.Helper()
	docOnce.Do(func() { doc, docErr = openapi.Load(filepath.Join(mendDir, "openapi-enterprise.yaml")) })
	if docErr != nil {
		t.Fatal(docErr)
	}
	return doc
}

// Mode is a value of PLUMBLINE_API_COMPAT_MODE (Spec 7.2, ADR-011).
type Mode string

const (
	ModeStrict Mode = "strict"
	ModeEE     Mode = "ee"
)

// Modes are the two runs of Spec 7.11 step 5.
var Modes = []Mode{ModeStrict, ModeEE}

// Kinds of the allowed differences of the table of Spec 7.11.
type diffKind string

const (
	diffUndocumentedStatus diffKind = "undocumented-status" // a status code that OA does not document
	diffConflictReason     diffKind = "conflict-reason"     // the machine code in reason of a 409
	diffExtensionQuery     diffKind = "extension-query"     // extension query parameters
	diffExtensionHeaders   diffKind = "extension-headers"   // extension headers (Link, x-next-cursor)
	diffStatusExtension    diffKind = "status-extension"    // Status: license {} and build
)

// difference is one row of the table "Allowed differences" of Spec 7.11.
// In ee mode only the rows with ee true apply; in strict mode all rows
// apply.
type difference struct {
	ops    []string
	kind   diffKind
	status int      // for diffUndocumentedStatus and diffConflictReason
	query  []string // for diffExtensionQuery
	ee     bool     // "Both"; false: strict only
	only   string   // the condition of the row, for the failure text
}

// differences is the table of Spec 7.11, row by row. The 409 rows of the
// queue operations of M3 are rows of the table, but OA documents a 409 for
// createWorkerQueue and deleteWorkerQueue only; the rows with the status
// 409 list the operations where OA has none.
var differences = []difference{
	{ops: []string{"getPullRequests"}, kind: diffUndocumentedStatus, status: 404,
		only: "an unknown repository"},
	{ops: []string{"systemPackagesGraphql", "orgPackagesGraphql", "repoPackagesGraphql"}, kind: diffUndocumentedStatus,
		status: 400, only: "a parse or validation error with application/json"},
	{ops: []string{"updateWorkerQueue", "assignOrgQueue", "clearOrgQueue", "assignRepoQueue", "clearRepoQueue"},
		kind: diffUndocumentedStatus, status: 409, ee: true, only: "declared-in-config for a declared object"},
	{ops: []string{"assignOrgQueue", "assignRepoQueue"}, kind: diffUndocumentedStatus, status: 409, ee: true,
		only: "exec-pool-queue for a queue of a pool that allows commands (TM-23)"},
	{ops: []string{"createWorkerQueue", "deleteWorkerQueue", "updateWorkerQueue", "assignOrgQueue", "clearOrgQueue",
		"assignRepoQueue", "clearRepoQueue"}, kind: diffConflictReason, status: 409, only: "the machine code in reason"},
	{ops: []string{"getTaskQueue", "getJobQueue"}, kind: diffExtensionQuery, query: []string{"cursor"}, ee: true},
	{ops: []string{"downloadJobLogs"}, kind: diffExtensionQuery, query: []string{"repository"}, ee: true},
	{ops: []string{"getTaskQueue", "getJobQueue", "downloadJobLogs"}, kind: diffExtensionHeaders, ee: true},
	{ops: []string{"getStatus"}, kind: diffStatusExtension, ee: true},
	{ops: rbacOperations, kind: diffUndocumentedStatus, status: 503,
		only: "rbac-unavailable with Retry-After for a caller that needs the platform lookup"},
}

// rbacOperations are rows 19 to 35 of Spec 7.3.1: the operations with an
// RBAC scheme.
var rbacOperations = []string{"enqueueRepoJobPublic", "downloadJobLogsPublic", "getRepoJobs", "systemLibYears",
	"orgPackagesGraphql", "repoPackagesGraphql", "enqueueOrgPackageJobs", "orgLibYears", "getOrgRateLimitSnapshots",
	"getOrgRateLimitSnapshot", "repoLibYears", "getOrgs", "getOrgRepos", "getOrgStats", "getPullRequests",
	"getRepositoryStats", "getRepositoryDashboard"}

// allowed returns the rows of kind that apply to op in mode.
func allowed(op string, mode Mode, kind diffKind) []difference {
	var out []difference
	for _, d := range differences {
		if d.kind == kind && slices.Contains(d.ops, op) && (mode == ModeStrict || d.ee) {
			out = append(out, d)
		}
	}
	return out
}

// extensionFields are the extension fields of the table of Spec 7.2
// "Extension fields", by the OA schema that holds them. Spec 7.11 step 7:
// each other member that OA does not declare fails the test.
var extensionFields = map[string][]string{
	"Status":          {"build"},
	"Job":             {"plumblineOutcome", "plumblinePool"},
	"FinishedJob":     {"plumblineOutcome"},
	"JobReport":       {"plumblineOutcome"},
	"ErrorResponse":   {"plumblineCode"},
	"LogsNotFound":    {"plumblineCode"},
	"DashboardUpdate": {"plumblineResult"},
}

// closedSchemas set additionalProperties false: no extension field at all
// (Spec 7.2, OA:L2205-L2215, OA:L2243-L2262).
var closedSchemas = []string{"EnqueuePackageJobsResponse", "GraphqlResponse"}

// Request is one call of an operation.
type Request struct {
	Op     string
	Mode   Mode
	Path   map[string]string // path parameters; the value is put in as it is (orgRepo is not encoded, OA:L1854-L1868)
	Query  url.Values
	Body   string
	Auth   string // the Authorization header; "" sends none
	Valid  bool   // the request is valid for OA: its parameters and body pass the OA schemas
	Expect int    // the status code that the case calls for
}

// harness runs the requests of CT-08 and records the coverage of the
// documented status codes.
type harness struct {
	doc     *openapi.Doc
	version string

	mu      sync.Mutex
	covered map[string]map[Mode]map[int]bool
}

func newHarness(t *testing.T, version string) *harness {
	return &harness{doc: loadOA(t), version: version, covered: map[string]map[Mode]map[int]bool{}}
}

var paramRe = regexp.MustCompile(`\{([A-Za-z]+)\}`)

// target builds the request target from the OA path template and checks
// the query parameters against OA and the extension rows of Spec 7.11.
func (h *harness) target(t *testing.T, op *openapi.Operation, rq Request) string {
	t.Helper()
	params := map[string]openapi.Parameter{}
	for _, p := range op.Parameters() {
		params[p.In+":"+p.Name] = p
	}
	path := paramRe.ReplaceAllStringFunc(op.Path, func(m string) string {
		name := m[1 : len(m)-1]
		v, ok := rq.Path[name]
		if !ok {
			t.Fatalf("%s: no value for the path parameter %s", rq.Op, name)
		}
		if p, ok := params["path:"+name]; ok && rq.Valid {
			if r := h.doc.Validate(p.Schema, v); !r.OK() {
				t.Fatalf("%s: the case is marked valid, but the path parameter %s=%q fails OA: %v", rq.Op, name, v, r.Problems)
			}
		}
		return v
	})
	for name := range rq.Query {
		if _, ok := params["query:"+name]; ok {
			continue
		}
		ext := false
		for _, d := range allowed(rq.Op, rq.Mode, diffExtensionQuery) {
			ext = ext || slices.Contains(d.query, name)
		}
		if !ext {
			t.Fatalf("%s: the query parameter %q is neither in OA nor an extension of Spec 7.11", rq.Op, name)
		}
	}
	if len(rq.Query) > 0 {
		path += "?" + rq.Query.Encode()
	}
	return path
}

// Do sends rq to handler and checks the answer (Spec 7.11 step 4).
func (h *harness) Do(t *testing.T, handler http.Handler, rq Request) *httptest.ResponseRecorder {
	t.Helper()
	op, err := h.doc.Operation(rq.Op)
	if err != nil {
		t.Fatal(err)
	}
	if rq.Valid && rq.Body != "" {
		if s, ok := requestSchema(op); ok {
			if r := h.doc.ValidateJSON(s, []byte(rq.Body)); !r.OK() {
				t.Fatalf("%s: the case is marked valid, but its body fails OA: %v", rq.Op, r.Problems)
			}
		}
	}
	var body io.Reader
	if rq.Body != "" {
		body = strings.NewReader(rq.Body)
	}
	r := httptest.NewRequest(op.Method, h.target(t, op, rq), body)
	r.Host = "plumbline.lan.example"
	if rq.Body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if rq.Auth != "" {
		r.Header.Set("Authorization", rq.Auth)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != rq.Expect {
		t.Fatalf("%s (%s): status %d, the case calls for %d; body %s", rq.Op, rq.Mode, w.Code, rq.Expect, w.Body.String())
	}
	h.check(t, op, rq, r, w)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.covered[rq.Op] == nil {
		h.covered[rq.Op] = map[Mode]map[int]bool{}
	}
	if h.covered[rq.Op][rq.Mode] == nil {
		h.covered[rq.Op][rq.Mode] = map[int]bool{}
	}
	h.covered[rq.Op][rq.Mode][w.Code] = true
	return w
}

// requestSchema returns the application/json schema of the request body.
func requestSchema(op *openapi.Operation) (any, bool) {
	return op.RequestSchema("application/json")
}

// reporter is the part of testing.T that check uses, so that the self test
// of the harness can record the failures.
type reporter interface {
	Helper()
	Errorf(format string, args ...any)
}

// check applies Spec 7.11 step 4 and step 7 to one answer.
func (h *harness) check(t reporter, op *openapi.Operation, rq Request, r *http.Request, w *httptest.ResponseRecorder) {
	t.Helper()
	name := rq.Op + " " + strconv.Itoa(w.Code) + " (" + string(rq.Mode) + ")"
	resp, ok := op.Response(w.Code)
	if !ok || resp.Status == "default" {
		if len(allowed(rq.Op, rq.Mode, diffUndocumentedStatus)) == 0 {
			t.Errorf("%s: OA documents no %d for the operation (documented: %v), and no row of Spec 7.11 allows it",
				name, w.Code, op.Statuses())
		}
		return
	}
	hd := w.Header()

	// Spec 7.2 "Headers".
	if hd.Get("Plumbline-Version") != h.version {
		t.Errorf("%s: Plumbline-Version %q, want %q", name, hd.Get("Plumbline-Version"), h.version)
	}
	if !uuidRe.MatchString(hd.Get("Plumbline-Request-Id")) {
		t.Errorf("%s: Plumbline-Request-Id %q is not a UUID", name, hd.Get("Plumbline-Request-Id"))
	}
	if p := r.URL.Path; (strings.HasPrefix(p, "/system/") || strings.HasPrefix(p, "/api/")) && hd.Get("Cache-Control") != "no-store" {
		t.Errorf("%s: Cache-Control %q, want no-store", name, hd.Get("Cache-Control"))
	}
	if ee := hd.Get("Renovate-EE-Version"); (rq.Mode == ModeEE) != (ee != "") || (ee != "" && ee != h.version) {
		t.Errorf("%s: Renovate-EE-Version %q in mode %s (Spec 7.2: only in ee mode, the Plumbline version)", name, ee, rq.Mode)
	}
	for _, x := range []string{"Link", "x-next-cursor", "Location"} {
		if hd.Get(x) == "" || slices.ContainsFunc(resp.Headers(), func(d string) bool { return strings.EqualFold(d, x) }) {
			continue
		}
		if x == "Location" || len(allowed(rq.Op, rq.Mode, diffExtensionHeaders)) == 0 {
			t.Errorf("%s: header %s, which OA does not document for the answer and no row of Spec 7.11 allows", name, x)
		}
	}
	if hd.Get("Link") != "" {
		checkLink(t, name, r, hd)
	}

	// The body against the documented media types and schemas.
	types := resp.MediaTypes()
	if len(types) == 0 {
		if w.Body.Len() != 0 {
			t.Errorf("%s: OA documents no body; the answer has %q", name, w.Body.String())
		}
		return
	}
	ct := hd.Get("Content-Type")
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil || !slices.Contains(types, mt) {
		t.Errorf("%s: Content-Type %q, OA documents %v", name, ct, types)
		return
	}
	if want := map[string]string{"application/json": "application/json; charset=utf-8", "text/plain": "text/plain; charset=utf-8"}[mt]; want != "" && ct != want && !strings.HasPrefix(ct, "text/plain; version=") {
		t.Errorf("%s: Content-Type %q, want %q (Spec 7.2)", name, ct, want)
	}
	schema, _ := resp.Schema(mt)
	var res openapi.Result
	if mt == "application/json" {
		res = h.doc.ValidateJSON(schema, w.Body.Bytes())
	} else {
		res = h.doc.Validate(schema, w.Body.String())
	}
	for _, p := range res.Problems {
		t.Errorf("%s: the body fails OA at %s; body %s", name, p, truncate(w.Body.String()))
	}
	if mt == "application/json" {
		checkErrorBody(t, name, w)
	}
	for _, e := range res.Extensions {
		if slices.Contains(closedSchemas, e.Schema) || !slices.Contains(extensionFields[e.Schema], e.Field) {
			t.Errorf("%s: member %s.%s of %q is not an extension field of Spec 7.2", name, e.Path, e.Field, e.Schema)
		}
		if e.Schema == "Status" && len(allowed(rq.Op, rq.Mode, diffStatusExtension)) == 0 {
			t.Errorf("%s: Status extension without its row of Spec 7.11", name)
		}
	}
}

// checkErrorBody applies Spec 7.2 "Errors" to an ErrorResponse: reason is
// the HTTP reason phrase (a 409 is outside the M1 operations), and a 500 has
// the message "internal error", never database text.
func checkErrorBody(t reporter, name string, w *httptest.ResponseRecorder) {
	t.Helper()
	var e struct {
		Reason, Message string
	}
	if json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Reason == "" {
		return
	}
	if w.Code != http.StatusConflict && e.Reason != http.StatusText(w.Code) {
		t.Errorf("%s: reason %q, want the reason phrase %q (Spec 7.2)", name, e.Reason, http.StatusText(w.Code))
	}
	if w.Code == http.StatusInternalServerError && e.Message != "internal error" {
		t.Errorf("%s: a 500 with the message %q, want \"internal error\" (Spec 7.2)", name, e.Message)
	}
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// checkLink applies Spec 7.2 "Pagination": a relative Link with rel="next"
// that keeps the query of the request and changes only cursor, and the same
// cursor in x-next-cursor.
func checkLink(t reporter, name string, r *http.Request, hd http.Header) {
	t.Helper()
	m := regexp.MustCompile(`^<([^>]+)>; rel="next"$`).FindStringSubmatch(hd.Get("Link"))
	if m == nil {
		t.Errorf("%s: Link %q is not one rel=\"next\" link", name, hd.Get("Link"))
		return
	}
	u, err := url.Parse(m[1])
	if err != nil || u.IsAbs() || u.Path != r.URL.Path {
		t.Errorf("%s: Link URL %q is not a relative link to %s", name, m[1], r.URL.Path)
		return
	}
	q := u.Query()
	if q.Get("cursor") == "" || q.Get("cursor") != hd.Get("x-next-cursor") {
		t.Errorf("%s: Link cursor %q, x-next-cursor %q", name, q.Get("cursor"), hd.Get("x-next-cursor"))
	}
	q.Del("cursor")
	orig := r.URL.Query()
	orig.Del("cursor")
	if q.Encode() != orig.Encode() {
		t.Errorf("%s: Link query %q does not keep the request query %q", name, q.Encode(), orig.Encode())
	}
}

func truncate(s string) string {
	if len(s) > 600 {
		return s[:600] + "..."
	}
	return s
}

// checkCoverage: each documented status code of each operation was called
// in both modes (Spec 7.11 step 3, step 5).
func (h *harness) checkCoverage(t *testing.T, ops []string) {
	t.Helper()
	for _, id := range ops {
		op, err := h.doc.Operation(id)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range op.Statuses() {
			code, err := strconv.Atoi(st)
			if err != nil {
				t.Errorf("%s: response %q is not a status code", id, st)
				continue
			}
			for _, m := range Modes {
				if !h.covered[id][m][code] {
					t.Errorf("%s: the documented status %d was not called in mode %s", id, code, m)
				}
			}
		}
	}
}
