// Package harness is the conformance method of Spec 7.11 as a library: it
// calls one operation of an OpenAPI file against an http.Handler, checks the
// answer (status, headers and body) against the file and the table "Allowed
// differences" of Spec 7.11, and records the coverage of the documented
// status codes and of the authentication schemes. Tests CT-04 and CT-08
// (internal/conformance/oa) use it with the OA copy of third_party/mend
// (OAProfile); test CT-05 (internal/conformance/ext) uses it with the
// contract file api/plumbline-v1.yaml (ExtProfile).
//
// The package reads only the OpenAPI files and the error contract of
// internal/apierr. It never imports internal/restapi, so a harness result
// does not depend on the code under test (M3 plan Section 1.9).
package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/coderpunch/plumbline/internal/apierr"
	"github.com/coderpunch/plumbline/internal/conformance/openapi"
)

// Mode is a value of PLUMBLINE_API_COMPAT_MODE (Spec 7.2, ADR-011).
type Mode string

const (
	ModeStrict Mode = "strict"
	ModeEE     Mode = "ee"
)

// Modes are the two runs of Spec 7.11 step 5.
var Modes = []Mode{ModeStrict, ModeEE}

// The authentication schemes of Spec 7.2 "Authentication" (the short forms)
// as the labels of Request.Scheme and of the scheme coverage.
const (
	SchemeNone        = ""        // no Authorization header
	SchemeSecret      = "S"       // the server API secret with "Bearer "
	SchemeSecretPlain = "S-plain" // the server API secret without "Bearer "
	SchemeAllowlist   = "A"       // a platform token of an allowlist user
	SchemeBypass      = "B"       // a platform token of a bypass user
	SchemeRBAC        = "R"       // a platform token with platform scopes
	SchemeGrant       = "G"       // a Plumbline API key
	SchemeInvalid     = "invalid" // a credential that the chain refuses
)

// PlatformTokenSchemes are the callers with a platform token. Each needs the
// identity lookup, also on a System operation (Spec 7.11 "Allowed
// differences", Spec 8.4).
var PlatformTokenSchemes = []string{SchemeAllowlist, SchemeBypass, SchemeRBAC}

// RepoRoot returns the root of the repository: the nearest directory above
// the working directory of the test with a go.mod file.
func RepoRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("harness: no go.mod above the working directory")
		}
		dir = parent
	}
}

// MendDir is third_party/mend of the repository (Spec 7.3.1, ADR-028).
func MendDir(t testing.TB) string { return filepath.Join(RepoRoot(t), "third_party", "mend") }

// ContractFile is api/plumbline-v1.yaml of the repository (Spec 7.4).
func ContractFile(t testing.TB) string { return filepath.Join(RepoRoot(t), "api", "plumbline-v1.yaml") }

var (
	loadMu sync.Mutex
	loaded = map[string]*openapi.Doc{}
)

// Load reads an OpenAPI file one time for the test process.
func Load(t testing.TB, path string) *openapi.Doc {
	t.Helper()
	loadMu.Lock()
	defer loadMu.Unlock()
	if d, ok := loaded[path]; ok {
		return d
	}
	d, err := openapi.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded[path] = d
	return d
}

// DiffKind is the kind of one row of the table "Allowed differences" of
// Spec 7.11.
type DiffKind string

const (
	DiffUndocumentedStatus DiffKind = "undocumented-status" // a status code that the file does not document
	DiffConflictReason     DiffKind = "conflict-reason"     // the machine code in reason of a 409
	DiffExtensionQuery     DiffKind = "extension-query"     // extension query parameters
	DiffExtensionHeaders   DiffKind = "extension-headers"   // extension headers (Link, x-next-cursor)
	DiffStatusExtension    DiffKind = "status-extension"    // Status: license {} and build
)

// Difference is one row of the table "Allowed differences" of Spec 7.11. In
// ee mode only the rows with EE true ("Both") apply; in strict mode all rows
// apply.
type Difference struct {
	Ops     []string // the operations of the row; nil: each operation except Except
	Except  []string
	Kind    DiffKind
	Status  int      // DiffUndocumentedStatus and DiffConflictReason
	Codes   []string // DiffUndocumentedStatus: the plumblineCode the body must have; nil: any
	Query   []string // DiffExtensionQuery
	Schemes []string // the callers the row needs (Request.Scheme); nil for any caller
	EE      bool     // "Both"; false: strict only
	EEOnly  bool     // the row applies in ee mode only
	Only    string   // the condition of the row, for the failure text
}

func (d Difference) covers(op string) bool {
	if d.Ops == nil {
		return !slices.Contains(d.Except, op)
	}
	return slices.Contains(d.Ops, op)
}

// RBACOperations are rows 19 to 35 of Spec 7.3.1: the operations with an
// RBAC scheme.
var RBACOperations = []string{"enqueueRepoJobPublic", "downloadJobLogsPublic", "getRepoJobs", "systemLibYears",
	"orgPackagesGraphql", "repoPackagesGraphql", "enqueueOrgPackageJobs", "orgLibYears", "getOrgRateLimitSnapshots",
	"getOrgRateLimitSnapshot", "repoLibYears", "getOrgs", "getOrgRepos", "getOrgStats", "getPullRequests",
	"getRepositoryStats", "getRepositoryDashboard"}

// SystemOperations are rows 2 to 18 of Spec 7.3.1.
var SystemOperations = []string{"requestAppSync", "purgeFailedJobs", "enqueueRepoJob", "systemPackagesGraphql",
	"enqueueSystemPackageJobs", "getStatus", "getTaskQueue", "getJobQueue", "downloadJobLogs", "listWorkerQueues",
	"createWorkerQueue", "updateWorkerQueue", "deleteWorkerQueue", "assignOrgQueue", "clearOrgQueue",
	"assignRepoQueue", "clearRepoQueue"}

// PackageOperations are the 5 package operations of M5 (rows 5, 6, 23, 24
// and 25 of Spec 7.3.1; Spec 7.11 step 3).
var PackageOperations = []string{"systemPackagesGraphql", "enqueueSystemPackageJobs", "orgPackagesGraphql",
	"repoPackagesGraphql", "enqueueOrgPackageJobs"}

// OADifferences is the table "Allowed differences" of Spec 7.11, row by
// row. OA documents a 409 for createWorkerQueue and deleteWorkerQueue only;
// the rows with the status 409 list the operations where OA has none.
var OADifferences = []Difference{
	{Ops: []string{"getPullRequests"}, Kind: DiffUndocumentedStatus, Status: 404,
		Codes: []string{string(apierr.CodeRepoNotInstalled)}, Only: "an unknown repository"},
	{Ops: []string{"getStatus"}, Kind: DiffUndocumentedStatus, Status: 500, Codes: []string{string(apierr.CodeInternal)},
		EE: true, Only: "the PostgreSQL read fails"},
	{Ops: []string{"systemPackagesGraphql", "orgPackagesGraphql", "repoPackagesGraphql"}, Kind: DiffUndocumentedStatus,
		Status: 400, Only: "a parse or validation error with application/json"},
	{Ops: []string{"updateWorkerQueue", "assignOrgQueue", "clearOrgQueue", "assignRepoQueue", "clearRepoQueue"},
		Kind: DiffUndocumentedStatus, Status: 409, Codes: []string{string(apierr.CodeDeclaredInConfig)}, EE: true,
		Only: "declared-in-config for a declared object"},
	{Ops: []string{"assignOrgQueue", "assignRepoQueue"}, Kind: DiffUndocumentedStatus, Status: 409,
		Codes: []string{string(apierr.CodeExecPoolQueue)}, EE: true,
		Only: "exec-pool-queue for a queue of a pool that allows commands (TM-23)"},
	{Ops: []string{"createWorkerQueue", "deleteWorkerQueue", "updateWorkerQueue", "assignOrgQueue", "clearOrgQueue",
		"assignRepoQueue", "clearRepoQueue"}, Kind: DiffConflictReason, Status: 409, Only: "the machine code in reason"},
	{Ops: []string{"getTaskQueue", "getJobQueue"}, Kind: DiffExtensionQuery, Query: []string{"cursor"}, EE: true},
	{Ops: []string{"downloadJobLogs"}, Kind: DiffExtensionQuery, Query: []string{"repository"}, EE: true},
	{Ops: []string{"getTaskQueue", "getJobQueue", "downloadJobLogs"}, Kind: DiffExtensionHeaders, EE: true},
	{Ops: []string{"getStatus"}, Kind: DiffStatusExtension, EE: true},
	{Ops: RBACOperations, Kind: DiffUndocumentedStatus, Status: 503, Codes: []string{string(apierr.CodeRBACUnavailable)},
		Only: "rbac-unavailable with Retry-After for a caller that needs the platform lookup"},
	{Ops: SystemOperations, Kind: DiffUndocumentedStatus, Status: 503, Codes: []string{string(apierr.CodeRBACUnavailable)},
		Schemes: PlatformTokenSchemes, Only: "rbac-unavailable with Retry-After for a caller with a platform token"},
	// The same row in ee mode: "the answer is 500" (Spec 7.11, Spec 7.2
	// rbac-unavailable). The row says that OA documents the 500; for an
	// operation where OA has none (getStatus, for example) these entries
	// apply the ee answer of the row (Spec 7.11 "Allowed differences",
	// ADR-037).
	{Ops: RBACOperations, Kind: DiffUndocumentedStatus, Status: 500, Codes: []string{string(apierr.CodeRBACUnavailable)},
		EEOnly: true, Only: "the ee answer 500 of rbac-unavailable"},
	{Ops: SystemOperations, Kind: DiffUndocumentedStatus, Status: 500, Codes: []string{string(apierr.CodeRBACUnavailable)},
		Schemes: PlatformTokenSchemes, EEOnly: true, Only: "the ee answer 500 of rbac-unavailable for a caller with a platform token"},
	{Except: []string{"getPrometheusMetrics"}, Kind: DiffUndocumentedStatus, Status: 404,
		Codes: []string{string(apierr.CodeAPIDisabled)}, EE: true, Only: "api-disabled when the switch of the operation is off"},
	{Kind: DiffUndocumentedStatus, Status: 400, Codes: []string{string(apierr.CodeBodyTooLarge)}, EE: true,
		Only: "body-too-large when the request body is above the limit of Spec 7.1"},
}

// OAExtensionFields are the extension fields of the table of Spec 7.2
// "Extension fields", by the OA schema that holds them. Spec 7.11 step 7:
// each other member that OA does not declare fails the test.
var OAExtensionFields = map[string][]string{
	"Status":          {"build"},
	"Job":             {"plumblineOutcome", "plumblinePool"},
	"FinishedJob":     {"plumblineOutcome"},
	"JobReport":       {"plumblineOutcome"},
	"ErrorResponse":   {"plumblineCode"},
	"LogsNotFound":    {"plumblineCode"},
	"DashboardUpdate": {"plumblineResult"},
}

// OAClosedSchemas set additionalProperties false: no extension field at all
// (Spec 7.2, OA:L2205-L2215, OA:L2243-L2262).
var OAClosedSchemas = []string{"EnqueuePackageJobsResponse", "GraphqlResponse"}

// Profile is the file and the rules of one conformance run.
type Profile struct {
	Name        string
	Doc         *openapi.Doc
	Version     string // the expected Plumbline-Version
	Differences []Difference
	// Extensions are the allowed members that the file does not declare, by
	// schema name. The own contract of the extension API has none: each
	// undeclared member fails (Spec 7.4).
	Extensions map[string][]string
	Closed     []string
	// AlwaysStrict: the API answers in strict mode in both compatibility
	// modes and never sends Renovate-EE-Version (Spec 7.2: the extension API).
	AlwaysStrict bool
}

// OAProfile is the run of CT-04 and CT-08: the OA copy, the table of Spec
// 7.11 and the extension fields of Spec 7.2.
func OAProfile(t testing.TB, version string) *Profile {
	t.Helper()
	return &Profile{Name: "OA", Doc: Load(t, filepath.Join(MendDir(t), "openapi-enterprise.yaml")), Version: version,
		Differences: OADifferences, Extensions: OAExtensionFields, Closed: OAClosedSchemas}
}

// ExtProfile is the run of CT-05: the contract file of Spec 7.4, without a
// difference row and without an extension field, always strict.
func ExtProfile(t testing.TB, version string) *Profile {
	t.Helper()
	return &Profile{Name: "plumbline-v1", Doc: Load(t, ContractFile(t)), Version: version, AlwaysStrict: true}
}

// effective is the mode of the answers: strict on an AlwaysStrict profile.
func (p *Profile) effective(m Mode) Mode {
	if p.AlwaysStrict {
		return ModeStrict
	}
	return m
}

// Allowed returns the rows of kind that apply to op in mode for the caller
// scheme.
func (p *Profile) Allowed(op string, mode Mode, kind DiffKind, scheme string) []Difference {
	mode = p.effective(mode)
	var out []Difference
	for _, d := range p.Differences {
		inMode := (mode == ModeStrict && !d.EEOnly) || (mode == ModeEE && (d.EE || d.EEOnly))
		if d.Kind == kind && d.covers(op) && inMode && (d.Schemes == nil || slices.Contains(d.Schemes, scheme)) {
			out = append(out, d)
		}
	}
	return out
}

// Request is one call of an operation.
type Request struct {
	Op     string
	Mode   Mode
	Path   map[string]string // path parameters; the value is put in as it is (orgRepo is not encoded, OA:L1854-L1868)
	Query  url.Values
	Body   string
	Header map[string]string // more request headers
	Auth   string            // the Authorization header; "" sends none
	Scheme string            // the scheme of Auth (Scheme*), for the rows and the scheme coverage
	Valid  bool              // the request is valid for the file: its parameters and body pass the schemas
	Expect int               // the status code that the case calls for
}

// Reporter is the part of testing.T that Check uses, so that the self test
// of the harness can record the failures.
type Reporter interface {
	Helper()
	Errorf(format string, args ...any)
}

// The rules of Check (Spec 7.11 steps 4 and 7, Spec 7.2). Each failure text
// starts with the rule ID, so that the self test can name the rule.
const (
	RuleStatus       = "[R1 status]"         // the status is documented, or a row allows it (with its machine code)
	RuleVersion      = "[R2 version]"        // Plumbline-Version
	RuleRequestID    = "[R3 request-id]"     // Plumbline-Request-Id is a UUID
	RuleCacheControl = "[R4 cache-control]"  // no-store on /api, /system, /plumbline
	RuleEEHeader     = "[R5 ee-header]"      // Renovate-EE-Version only in ee mode on /api and /system
	RuleHeaders      = "[R6 headers]"        // Link, x-next-cursor, Location documented or allowed; a documented Location present
	RuleLink         = "[R7 link]"           // the Link form and its cursor
	RuleContentType  = "[R8 content-type]"   // the media type and the charset
	RuleBody         = "[R9 body]"           // the body against the schema; no body where none is documented
	RuleExtension    = "[R10 extension]"     // extension members only from the list
	RuleErrorBody    = "[R11 error-body]"    // reason, the 409 reason, the 500 message
	RuleRetryAfter   = "[R12 retry-after]"   // Retry-After with rbac-unavailable and on each 503
	RuleRequest      = "[R0 request]"        // the case itself: parameters and body
	RuleCoverage     = "[R13 coverage]"      // each documented status in both modes
	RuleSchemes      = "[R14 scheme-matrix]" // each scheme of Spec 7.11 step 3 got a success answer
)

// Harness runs the requests of one profile and records the coverage.
type Harness struct {
	P *Profile

	mu      sync.Mutex
	covered map[string]map[Mode]map[int]bool
	schemes map[string]map[Mode]map[string]bool
}

// New returns a harness for the profile.
func New(p *Profile) *Harness {
	return &Harness{P: p, covered: map[string]map[Mode]map[int]bool{}, schemes: map[string]map[Mode]map[string]bool{}}
}

var paramRe = regexp.MustCompile(`\{([A-Za-z]+)\}`)

// Target builds the request target from the path template of the file and
// checks the parameters against the file and the extension rows.
func (h *Harness) Target(t testing.TB, op *openapi.Operation, rq Request) string {
	t.Helper()
	params := map[string]openapi.Parameter{}
	for _, p := range op.Parameters() {
		params[p.In+":"+p.Name] = p
	}
	path := paramRe.ReplaceAllStringFunc(op.Path, func(m string) string {
		name := m[1 : len(m)-1]
		v, ok := rq.Path[name]
		if !ok {
			t.Fatalf("%s %s: no value for the path parameter %s", RuleRequest, rq.Op, name)
		}
		if p, ok := params["path:"+name]; ok && rq.Valid {
			if r := h.P.Doc.Validate(p.Schema, v); !r.OK() {
				t.Fatalf("%s %s: the case is marked valid, but the path parameter %s=%q fails the file: %v",
					RuleRequest, rq.Op, name, v, r.Problems)
			}
		}
		return v
	})
	for name, vs := range rq.Query {
		if p, ok := params["query:"+name]; ok {
			if rq.Valid {
				for _, v := range vs {
					if r := h.P.Doc.Validate(p.Schema, queryValue(p.Schema, v)); !r.OK() {
						t.Fatalf("%s %s: the case is marked valid, but the query parameter %s=%q fails the file: %v",
							RuleRequest, rq.Op, name, v, r.Problems)
					}
				}
			}
			continue
		}
		ext := false
		for _, d := range h.P.Allowed(rq.Op, rq.Mode, DiffExtensionQuery, rq.Scheme) {
			ext = ext || slices.Contains(d.Query, name)
		}
		if !ext {
			t.Fatalf("%s %s: the query parameter %q is neither in the file nor an extension of Spec 7.11", RuleRequest, rq.Op, name)
		}
	}
	if len(rq.Query) > 0 {
		path += "?" + rq.Query.Encode()
	}
	return path
}

// queryValue converts a query text to the JSON type of a scalar schema, so
// that the validator can check it (integer, number and boolean schemas).
func queryValue(schema any, v string) any {
	s, _ := schema.(map[string]any)
	switch s["type"] {
	case "integer", "number":
		if _, err := strconv.ParseFloat(v, 64); err == nil {
			return json.Number(v)
		}
	case "boolean":
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	case "array":
		return []any{v}
	}
	return v
}

// Do sends rq to handler, checks the status the case calls for and applies
// Check to the answer.
func (h *Harness) Do(t testing.TB, handler http.Handler, rq Request) *httptest.ResponseRecorder {
	t.Helper()
	op, err := h.P.Doc.Operation(rq.Op)
	if err != nil {
		t.Fatal(err)
	}
	if rq.Valid && rq.Body != "" {
		if s, ok := op.RequestSchema("application/json"); ok {
			if r := h.P.Doc.ValidateJSON(s, []byte(rq.Body)); !r.OK() {
				t.Fatalf("%s %s: the case is marked valid, but its body fails the file: %v", RuleRequest, rq.Op, r.Problems)
			}
		}
	}
	var body io.Reader
	if rq.Body != "" {
		body = strings.NewReader(rq.Body)
	}
	r := httptest.NewRequest(op.Method, h.Target(t, op, rq), body)
	r.Host = "plumbline.lan.example"
	if rq.Body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range rq.Header {
		r.Header.Set(k, v)
	}
	if rq.Auth != "" {
		r.Header.Set("Authorization", rq.Auth)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != rq.Expect {
		t.Fatalf("%s (%s, %s): status %d, the case calls for %d; body %s", rq.Op, rq.Mode, schemeName(rq.Scheme),
			w.Code, rq.Expect, Truncate(w.Body.String()))
	}
	h.Check(t, op, rq, r, w)
	h.record(rq, w.Code)
	return w
}

func schemeName(s string) string {
	if s == "" {
		return "no credential"
	}
	return "scheme " + s
}

func (h *Harness) record(rq Request, code int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.covered[rq.Op] == nil {
		h.covered[rq.Op] = map[Mode]map[int]bool{}
		h.schemes[rq.Op] = map[Mode]map[string]bool{}
	}
	if h.covered[rq.Op][rq.Mode] == nil {
		h.covered[rq.Op][rq.Mode] = map[int]bool{}
		h.schemes[rq.Op][rq.Mode] = map[string]bool{}
	}
	h.covered[rq.Op][rq.Mode][code] = true
	if code >= 200 && code < 300 && rq.Scheme != "" {
		h.schemes[rq.Op][rq.Mode][rq.Scheme] = true
	}
}

// errorBody is the part of ErrorResponse and LogsNotFound that the rules read.
type errorBody struct {
	Reason        string `json:"reason"`
	Message       string `json:"message"`
	PlumblineCode string `json:"plumblineCode"`
}

func decodeError(w *httptest.ResponseRecorder) (errorBody, bool) {
	var e errorBody
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		return e, false
	}
	if json.Unmarshal(w.Body.Bytes(), &e) != nil {
		return e, false
	}
	return e, e.Reason != "" || e.PlumblineCode != ""
}

// Check applies the rules R1 to R12 to one answer (Spec 7.11 steps 4 and 7,
// Spec 7.2).
func (h *Harness) Check(t Reporter, op *openapi.Operation, rq Request, r *http.Request, w *httptest.ResponseRecorder) {
	t.Helper()
	mode := h.P.effective(rq.Mode)
	name := rq.Op + " " + strconv.Itoa(w.Code) + " (" + string(rq.Mode) + ", " + schemeName(rq.Scheme) + ")"
	hd := w.Header()
	eb, isErr := decodeError(w)
	if w.Code < 400 {
		// A success body is no ErrorResponse, also when it has a member
		// reason (JobDetail.reason, Spec 7.4).
		eb, isErr = errorBody{}, false
	}

	// R12: Retry-After with rbac-unavailable and on each 503 (Spec 7.2).
	if (eb.PlumblineCode == string(apierr.CodeRBACUnavailable) || w.Code == http.StatusServiceUnavailable) &&
		!validRetryAfter(hd.Get("Retry-After")) {
		t.Errorf("%s %s: Retry-After %q; Spec 7.2 needs a number of seconds", RuleRetryAfter, name, hd.Get("Retry-After"))
	}

	// R1: a status that the file does not document needs a row of Spec
	// 7.11 with its machine code. A row with a machine code also applies
	// to a documented status (api-disabled on a documented 404, Spec 7.1):
	// its body is then the ErrorResponse of Spec 7.2, not the documented
	// schema.
	resp, ok := op.Response(w.Code)
	documentedStatus := ok && resp.Status != "default"
	row := h.codedRow(rq, w.Code, eb.PlumblineCode)
	if !documentedStatus && !row {
		t.Errorf("%s %s: the file documents no %d for the operation (documented: %v), and no row of Spec 7.11 allows it "+
			"(plumblineCode %q)", RuleStatus, name, w.Code, op.Statuses(), eb.PlumblineCode)
		return
	}

	// Spec 7.2 "Headers".
	if hd.Get(apierr.HeaderVersion) != h.P.Version {
		t.Errorf("%s %s: Plumbline-Version %q, want %q", RuleVersion, name, hd.Get(apierr.HeaderVersion), h.P.Version)
	}
	if !uuidRe.MatchString(hd.Get(apierr.HeaderRequestID)) {
		t.Errorf("%s %s: Plumbline-Request-Id %q is not a UUID", RuleRequestID, name, hd.Get(apierr.HeaderRequestID))
	}
	p := r.URL.Path
	rest := strings.HasPrefix(p, "/system/") || strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/plumbline/")
	if rest && hd.Get("Cache-Control") != "no-store" {
		t.Errorf("%s %s: Cache-Control %q, want no-store", RuleCacheControl, name, hd.Get("Cache-Control"))
	}
	eeScope := strings.HasPrefix(p, "/system/") || strings.HasPrefix(p, "/api/")
	wantEE := mode == ModeEE && eeScope
	if ee := hd.Get("Renovate-EE-Version"); wantEE != (ee != "") || (ee != "" && ee != h.P.Version) {
		t.Errorf("%s %s: Renovate-EE-Version %q in mode %s (Spec 7.2: only in ee mode on /api and /system, the Plumbline version)",
			RuleEEHeader, name, ee, rq.Mode)
	}
	documented := func(x string) bool {
		return documentedStatus && slices.ContainsFunc(resp.Headers(), func(d string) bool { return strings.EqualFold(d, x) })
	}
	for _, x := range []string{"Link", "x-next-cursor", "Location"} {
		if hd.Get(x) == "" || documented(x) {
			continue
		}
		if x == "Location" || len(h.P.Allowed(rq.Op, rq.Mode, DiffExtensionHeaders, rq.Scheme)) == 0 {
			t.Errorf("%s %s: header %s, which the file does not document for the answer and no row of Spec 7.11 allows",
				RuleHeaders, name, x)
		}
	}
	if documented("Location") && hd.Get("Location") == "" {
		t.Errorf("%s %s: the file documents Location for the answer; it has none", RuleHeaders, name)
	}
	if hd.Get("Link") != "" || hd.Get("x-next-cursor") != "" {
		checkLink(t, name, r, hd)
	}

	if row {
		h.checkRowBody(t, name, rq, w, eb)
		return
	}

	// The body against the documented media types and schemas.
	types := resp.MediaTypes()
	if len(types) == 0 {
		if w.Body.Len() != 0 {
			t.Errorf("%s %s: the file documents no body; the answer has %q", RuleBody, name, Truncate(w.Body.String()))
		}
		return
	}
	ct := hd.Get("Content-Type")
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil || !slices.Contains(types, mt) {
		t.Errorf("%s %s: Content-Type %q, the file documents %v", RuleContentType, name, ct, types)
		return
	}
	want := map[string]string{"application/json": "application/json; charset=utf-8", "text/plain": "text/plain; charset=utf-8",
		"text/event-stream": "text/event-stream",
		// Spec 7.2 header table, Spec 7.7 (Design choice: M5 Q-30).
		MediaTypeGraphQLResponse: MediaTypeGraphQLResponse + "; charset=utf-8"}[mt]
	if want != "" && ct != want && !strings.HasPrefix(ct, "text/plain; version=") {
		t.Errorf("%s %s: Content-Type %q, want %q (Spec 7.2)", RuleContentType, name, ct, want)
	}
	schema, _ := resp.Schema(mt)
	var res openapi.Result
	switch {
	case IsJSONMediaType(mt):
		res = h.P.Doc.ValidateJSON(schema, w.Body.Bytes())
	case schema != nil:
		res = h.P.Doc.Validate(schema, w.Body.String())
	}
	for _, pr := range res.Problems {
		t.Errorf("%s %s: the body fails the file at %s; body %s", RuleBody, name, pr, Truncate(w.Body.String()))
	}
	if mt == "text/event-stream" {
		// M4 Q-41: the schema of a stream is a string; the rules of the
		// events are those of Spec 7.4.
		for _, pr := range CheckEvents(w.Body.String()) {
			t.Errorf("%s %s: %s; body %s", RuleBody, name, pr, Truncate(w.Body.String()))
		}
	}
	for _, e := range res.Extensions {
		if slices.Contains(h.P.Closed, e.Schema) || !slices.Contains(h.P.Extensions[e.Schema], e.Field) {
			t.Errorf("%s %s: member %s.%s of %q is not an extension field of Spec 7.2", RuleExtension, name, e.Path, e.Field, e.Schema)
		}
		if e.Schema == "Status" && len(h.P.Allowed(rq.Op, rq.Mode, DiffStatusExtension, rq.Scheme)) == 0 {
			t.Errorf("%s %s: Status extension without its row of Spec 7.11", RuleExtension, name)
		}
	}
	if isErr {
		h.checkErrorBody(t, name, rq, mode, w.Code, eb)
	}
}

// MediaTypeGraphQLResponse is the GraphQL response media type of OA
// (OA:L2119-L2141, Spec 7.7).
const MediaTypeGraphQLResponse = "application/graphql-response+json"

// IsJSONMediaType reports whether the body of the media type mt is JSON:
// application/json and each structured syntax suffix +json (RFC 6839), for
// example application/graphql-response+json. The harness validates such a
// body as JSON against the schema of the file (M5 plan Section 2.12).
func IsJSONMediaType(mt string) bool {
	return mt == "application/json" || (strings.HasPrefix(mt, "application/") && strings.HasSuffix(mt, "+json"))
}

// codedRow reports whether a row of Spec 7.11 of the kind
// DiffUndocumentedStatus allows the status with the machine code: a row
// with its machine code, or, for a status that the file does not document,
// a row without one.
func (h *Harness) codedRow(rq Request, code int, pc string) bool {
	op, _ := h.P.Doc.Operation(rq.Op)
	documented := false
	if op != nil {
		r, ok := op.Response(code)
		documented = ok && r.Status != "default"
	}
	for _, d := range h.P.Allowed(rq.Op, rq.Mode, DiffUndocumentedStatus, rq.Scheme) {
		if d.Status != code {
			continue
		}
		if d.Codes != nil && pc != "" && slices.Contains(d.Codes, pc) {
			return true
		}
		if d.Codes == nil && !documented {
			return true
		}
	}
	return false
}

// checkRowBody checks the body of a status that a row allows: the
// ErrorResponse of Spec 7.2 with application/json (Spec 7.1 for
// api-disabled, Spec 7.2 "Errors").
func (h *Harness) checkRowBody(t Reporter, name string, rq Request, w *httptest.ResponseRecorder, eb errorBody) {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("%s %s: Content-Type %q, want \"application/json; charset=utf-8\" for the ErrorResponse (Spec 7.2)",
			RuleContentType, name, ct)
	}
	if _, err := h.P.Doc.Node("#/components/schemas/ErrorResponse"); err != nil {
		t.Errorf("%s %s: the file has no ErrorResponse schema for the allowed status", RuleBody, name)
	} else if r := h.P.Doc.ValidateJSON(openapi.SchemaRef("ErrorResponse"), w.Body.Bytes()); !r.OK() {
		t.Errorf("%s %s: the body of the allowed status fails ErrorResponse: %v", RuleBody, name, r.Problems)
	} else {
		for _, e := range r.Extensions {
			if !slices.Contains(h.P.Extensions[e.Schema], e.Field) {
				t.Errorf("%s %s: member %s.%s of %q is not an extension field of Spec 7.2", RuleExtension, name, e.Path, e.Field, e.Schema)
			}
		}
	}
	h.checkErrorBody(t, name, rq, h.P.effective(rq.Mode), w.Code, eb)
}

// checkErrorBody applies Spec 7.2 "Errors": reason is the HTTP reason
// phrase, except for a 409 (the machine code in strict mode, Conflict in ee
// mode); a 500 has the message "internal error", never database text.
func (h *Harness) checkErrorBody(t Reporter, name string, rq Request, mode Mode, code int, eb errorBody) {
	t.Helper()
	if eb.Reason == "" {
		return
	}
	switch {
	case code == http.StatusConflict && mode == ModeStrict:
		if eb.Reason != eb.PlumblineCode {
			t.Errorf("%s %s: a 409 in strict mode with reason %q; Spec 7.2 puts the machine code %q in reason",
				RuleErrorBody, name, eb.Reason, eb.PlumblineCode)
		} else if !h.P.AlwaysStrict && len(h.P.Allowed(rq.Op, rq.Mode, DiffConflictReason, rq.Scheme)) == 0 {
			t.Errorf("%s %s: the machine code in reason without its row of Spec 7.11", RuleErrorBody, name)
		}
	case eb.Reason != http.StatusText(code):
		t.Errorf("%s %s: reason %q, want the reason phrase %q (Spec 7.2)", RuleErrorBody, name, eb.Reason, http.StatusText(code))
	}
	if code == http.StatusInternalServerError && eb.Message != apierr.MessageInternal {
		t.Errorf("%s %s: a 500 with the message %q, want %q (Spec 7.2)", RuleErrorBody, name, eb.Message, apierr.MessageInternal)
	}
}

func validRetryAfter(v string) bool {
	n, err := strconv.Atoi(v)
	return err == nil && n > 0
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var linkRe = regexp.MustCompile(`^<([^>]+)>; rel="next"$`)

// checkLink applies Spec 7.2 "Pagination": a relative Link with rel="next"
// that keeps the query of the request and changes only cursor, and the same
// cursor in x-next-cursor.
func checkLink(t Reporter, name string, r *http.Request, hd http.Header) {
	t.Helper()
	m := linkRe.FindStringSubmatch(hd.Get("Link"))
	if m == nil {
		t.Errorf("%s %s: Link %q is not one rel=\"next\" link", RuleLink, name, hd.Get("Link"))
		return
	}
	u, err := url.Parse(m[1])
	if err != nil || u.IsAbs() || u.EscapedPath() != r.URL.EscapedPath() {
		t.Errorf("%s %s: Link URL %q is not a relative link to %s", RuleLink, name, m[1], r.URL.EscapedPath())
		return
	}
	q := u.Query()
	if q.Get("cursor") == "" || q.Get("cursor") != hd.Get("x-next-cursor") {
		t.Errorf("%s %s: Link cursor %q, x-next-cursor %q", RuleLink, name, q.Get("cursor"), hd.Get("x-next-cursor"))
	}
	q.Del("cursor")
	orig := r.URL.Query()
	orig.Del("cursor")
	if q.Encode() != orig.Encode() {
		t.Errorf("%s %s: Link query %q does not keep the request query %q", RuleLink, name, q.Encode(), orig.Encode())
	}
}

// Truncate shortens a body for a failure text.
func Truncate(s string) string {
	if len(s) > 600 {
		return s[:600] + "..."
	}
	return s
}

// ErrNoOperation is the answer of CheckCoverage for an unknown operation.
var ErrNoOperation = errors.New("harness: no operation")

// CheckCoverage: each documented status code of each operation was called
// in both modes (Spec 7.11 step 3, step 5).
func (h *Harness) CheckCoverage(t Reporter, ops []string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range ops {
		op, err := h.P.Doc.Operation(id)
		if err != nil {
			t.Errorf("%s %v %s", RuleCoverage, ErrNoOperation, id)
			continue
		}
		for _, st := range op.Statuses() {
			code, err := strconv.Atoi(st)
			if err != nil {
				t.Errorf("%s %s: response %q is not a status code", RuleCoverage, id, st)
				continue
			}
			for _, m := range Modes {
				if !h.covered[id][m][code] {
					t.Errorf("%s %s: the documented status %d was not called in mode %s", RuleCoverage, id, code, m)
				}
			}
		}
	}
}

// CheckSchemes: each operation got a success answer with each scheme, in
// both modes (Spec 7.11 step 3: S with and without Bearer, B, R and G for
// an operation with an RBAC scheme; S, A and G system for a System
// operation).
func (h *Harness) CheckSchemes(t Reporter, ops []string, schemes []string) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, id := range ops {
		for _, m := range Modes {
			for _, s := range schemes {
				if !h.schemes[id][m][s] {
					t.Errorf("%s %s: no success answer with the scheme %s in mode %s", RuleSchemes, id, s, m)
				}
			}
		}
	}
}

// eventIDRe is the form of a log event id (Spec 7.4).
var eventIDRe = regexp.MustCompile(`^([0-9]+):([0-9]+)$`)

// CheckEvents returns the problems of a live log stream (Spec 7.4): each
// event is log or end, or a comment; a log event has an id
// <chunk seq>:<line>, larger than the id before it, and one JSON object as
// data; the event end comes last, has no id and has the data
// {"jobId":<uuid>,"status":<string>}; no event has a retry field.
func CheckEvents(body string) []string {
	var problems []string
	if body != "" && !strings.HasSuffix(body, "\n\n") {
		problems = append(problems, "the stream does not end with an empty line")
	}
	var lastSeq, lastLine int64 = -1, -1
	ended := false
	for _, block := range strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		if block == "" {
			continue
		}
		var id, event string
		var data []string
		comment := true
		for _, line := range strings.Split(block, "\n") {
			if line == "" || strings.HasPrefix(line, ":") {
				continue
			}
			comment = false
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "id":
				id = value
			case "event":
				event = value
			case "data":
				data = append(data, value)
			default:
				problems = append(problems, fmt.Sprintf("field %q (Spec 7.4 has id, event and data)", field))
			}
		}
		if comment {
			continue
		}
		if ended {
			problems = append(problems, "an event after end")
		}
		payload := strings.Join(data, "\n")
		switch event {
		case "log":
			m := eventIDRe.FindStringSubmatch(id)
			if m == nil {
				problems = append(problems, fmt.Sprintf("log event id %q is not <chunk seq>:<line>", id))
				break
			}
			seq, _ := strconv.ParseInt(m[1], 10, 64)
			line, _ := strconv.ParseInt(m[2], 10, 64)
			if seq < lastSeq || (seq == lastSeq && line <= lastLine) {
				problems = append(problems, fmt.Sprintf("log event id %s does not come after %d:%d", id, lastSeq, lastLine))
			}
			lastSeq, lastLine = seq, line
			var obj map[string]any
			if json.Unmarshal([]byte(payload), &obj) != nil {
				problems = append(problems, fmt.Sprintf("log event %s: data is not one JSON object", id))
			}
		case "end":
			ended = true
			var end map[string]any
			if id != "" {
				problems = append(problems, "the event end has an id")
			}
			if json.Unmarshal([]byte(payload), &end) != nil || len(end) != 2 {
				problems = append(problems, fmt.Sprintf("end data %q is not {jobId, status}", payload))
				break
			}
			if j, _ := end["jobId"].(string); !uuidRe.MatchString(j) {
				problems = append(problems, fmt.Sprintf("end jobId %v is not a UUID", end["jobId"]))
			}
			if st, ok := end["status"].(string); !ok || st == "" {
				problems = append(problems, fmt.Sprintf("end status %v is not a string", end["status"]))
			}
		default:
			problems = append(problems, fmt.Sprintf("event %q (Spec 7.4 has log and end)", event))
		}
	}
	return problems
}
