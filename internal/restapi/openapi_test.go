package restapi

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// openAPIDoc is the part of an OpenAPI 3.1 file that the tests read.
type openAPIDoc struct {
	OpenAPI    string                                 `json:"openapi"`
	Paths      map[string]map[string]openAPIOperation `json:"paths"`
	Components struct {
		Schemas map[string]struct {
			Required []string `json:"required"`
		} `json:"schemas"`
	} `json:"components"`
}

type openAPIOperation struct {
	OperationID string         `json:"operationId"`
	Responses   map[string]any `json:"responses"`
}

// contractFile is api/plumbline-v1.yaml of the repository (Spec 7.4).
var contractFile = filepath.Join("..", "..", "api", "plumbline-v1.yaml")

func loadOpenAPI(t *testing.T) openAPIDoc {
	t.Helper()
	b, err := os.ReadFile(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	// UnmarshalStrict refuses a duplicate key of the YAML file.
	var raw map[string]any
	if err := yaml.UnmarshalStrict(b, &raw); err != nil {
		t.Fatalf("api/plumbline-v1.yaml does not parse: %v", err)
	}
	var doc openAPIDoc
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

// Spec 7.4: GET /plumbline/v1/openapi.yaml serves the contract file
// api/plumbline-v1.yaml, byte for byte.
func TestOpenAPIServesContract(t *testing.T) {
	b, err := os.ReadFile(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, openAPIFile) || !bytes.Equal(b, OpenAPIFile()) {
		t.Fatal("the served OpenAPI file differs from api/plumbline-v1.yaml")
	}
}

// Spec 7.4, Spec 13.4.3: the file parses as OpenAPI 3.1, its paths and
// methods are the extension routes of the handler, and each operation has
// the operationId of the route.
func TestOpenAPIPathsMatchRoutes(t *testing.T) {
	doc := loadOpenAPI(t)
	if doc.OpenAPI != "3.1.0" {
		t.Fatalf("openapi %q", doc.OpenAPI)
	}
	var fromFile, fromRoutes []string
	for p, ops := range doc.Paths {
		for m, op := range ops {
			fromFile = append(fromFile, strings.ToUpper(m)+" "+p+" "+op.OperationID)
			if len(op.Responses) == 0 {
				t.Errorf("%s %s has no responses", m, p)
			}
		}
	}
	for _, rt := range routes {
		if strings.HasPrefix(rt.template, "/plumbline/") {
			fromRoutes = append(fromRoutes, rt.method+" "+rt.template+" "+rt.op)
		}
	}
	sort.Strings(fromFile)
	sort.Strings(fromRoutes)
	if !slices.Equal(fromFile, fromRoutes) {
		t.Fatalf("paths of the file %v, routes %v", fromFile, fromRoutes)
	}
}

// Spec 7.4: GET /plumbline/v1/openapi.yaml serves the file without
// authentication and without a switch.
func TestServeOpenAPI(t *testing.T) {
	cfg := testConfig("ee")
	cfg.API.Enabled = false
	h := noDBHandler(t, cfg)
	w := do(h, http.MethodGet, "/plumbline/v1/openapi.yaml", "", "")
	if w.Code != 200 || w.Header().Get("Content-Type") != ContentTypeOpenAPI || !bytes.Equal(w.Body.Bytes(), OpenAPIFile()) {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Content-Type"))
	}
}

// Spec 7.4 ("The tables of this section are the normative content of the
// file. Test CT-05 compares the file with the server"), Spec 7.1 and Spec
// 7.2 body-too-large: ServeHTTP applies the body limit to every route
// (limitBody, TestBodyLimitAllRoutes), so each operation of the contract
// file documents 400 with the response InvalidBody or BadRequest, whose
// description names body-too-large (M3 review finding F1).
func TestOpenAPIDocumentsBodyTooLarge(t *testing.T) {
	doc := loadOpenAPI(t)
	for p, ops := range doc.Paths {
		for m, op := range ops {
			r, ok := op.Responses["400"].(map[string]any)
			ref, _ := r["$ref"].(string)
			if !ok || (ref != "#/components/responses/InvalidBody" && ref != "#/components/responses/BadRequest") {
				t.Errorf("%s %s (%s): 400 is %v, want InvalidBody or BadRequest", m, p, op.OperationID, op.Responses["400"])
			}
		}
	}
	b, err := os.ReadFile(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Components struct {
			Responses map[string]struct {
				Description string `json:"description"`
			} `json:"responses"`
		} `json:"components"`
	}
	if err := yaml.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"InvalidBody", "BadRequest"} {
		if d := raw.Components.Responses[name].Description; !strings.Contains(d, "body-too-large") {
			t.Errorf("response %s: description %q does not name body-too-large", name, d)
		}
	}
}

// Spec 7.4 ("The tables of this section are the normative content of the
// file. Test CT-05 compares the file with the server"), Spec 7.2 (the
// extension API always answers 503 rbac-unavailable), M3 round 4
// R4-API-01: the identity lookup of a platform token runs in the
// authentication step of every operation with authentication, before the
// System refusal of critic addition C-6 (Spec 8.1 order), so each such
// operation of the file declares 503 RBACUnavailable; the server answers it
// on each one (TestExtensionIdentityUnavailable).
func TestOpenAPIDocumentsRBACUnavailable(t *testing.T) {
	doc := loadOpenAPI(t)
	for _, rt := range routes {
		if !strings.HasPrefix(rt.template, "/plumbline/") || rt.public {
			continue
		}
		op := doc.Paths[rt.template][strings.ToLower(rt.method)]
		r, _ := op.Responses["503"].(map[string]any)
		want := "#/components/responses/RBACUnavailable"
		if rt.op == opStreamJobLog {
			// Spec 7.4 (M4 Q-51): the stream also answers 503
			// too-many-streams; its response names both codes.
			want = "#/components/responses/StreamUnavailable"
		}
		if ref, _ := r["$ref"].(string); ref != want {
			t.Errorf("%s (%s): 503 is %v, want %s", rt.op, rt.template, op.Responses["503"], want)
		}
	}
	b, err := os.ReadFile(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Components struct {
			Responses map[string]struct {
				Description string         `json:"description"`
				Headers     map[string]any `json:"headers"`
			} `json:"responses"`
		} `json:"components"`
	}
	if err := yaml.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	su := raw.Components.Responses["StreamUnavailable"]
	if !strings.Contains(su.Description, "rbac-unavailable") || !strings.Contains(su.Description, "too-many-streams") ||
		su.Headers["Retry-After"] == nil {
		t.Errorf("StreamUnavailable = %+v", su)
	}
}

// Spec 7.2 rbac-unavailable ("The extension API always answers 503"),
// Spec 8.4, M3 round 4 R4-API-01: a platform token whose identity lookup
// gets no answer gets 503 rbac-unavailable with Retry-After on every
// operation of the extension API with authentication, the System rows
// included, in both modes.
func TestExtensionIdentityUnavailable(t *testing.T) {
	paths := map[string]string{"{jobId}": "0d9c6b8e-0000-4000-8000-000000000000", "{orgRepo}": "coderpunch/app",
		"{id}": "0123456789abcdef"}
	n := 0
	for _, rt := range routes {
		if !strings.HasPrefix(rt.template, "/plumbline/") || rt.public {
			continue
		}
		path := rt.template
		for k, v := range paths {
			path = strings.ReplaceAll(path, k, v)
		}
		for _, mode := range []string{"strict", "ee"} {
			o := testOptions(nil, testConfig(mode))
			o.Authenticator = fakeAuthn{}
			o.Authorizer = &fakeAuthz{}
			w := do(New(o), rt.method, path, "", "down")
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "30" {
				t.Fatalf("%s %s %s: %d Retry-After %q; body %s", mode, rt.method, path, w.Code,
					w.Header().Get("Retry-After"), w.Body.String())
			}
			if b := decode[errBody](t, w); b.PlumblineCode != "rbac-unavailable" || b.Message != MessageRBACUnavailable {
				t.Fatalf("%s %s: body %+v", mode, rt.op, b)
			}
		}
		n++
	}
	if n != 14 {
		t.Fatalf("%d extension operations with authentication, want 14 (Spec 7.4: 15 operations at M4)", n)
	}
}

// Spec 7.4 (M4 Q-41, Q-42, Q-44): the stream route matches
// /plumbline/v1/jobs/{jobId}/log/stream only, the job detail and the cancel
// keep their paths, and the contract file documents the header
// Last-Event-ID with the form <digits>:<digits> and text/event-stream.
func TestStreamJobLogRoute(t *testing.T) {
	for _, tc := range []struct {
		path, op string
	}{
		{"/plumbline/v1/jobs/abc/log/stream", opStreamJobLog},
		{"/plumbline/v1/jobs/abc/cancel", ""},
		{"/plumbline/v1/jobs/abc", opJobDetail},
		{"/plumbline/v1/jobs/abc/log", ""},
		{"/plumbline/v1/jobs//log/stream", ""},
		{"/plumbline/v1/jobs/abc/log/stream/x", ""},
		{"/plumbline/v1/jobs/abc/stream", ""},
	} {
		rt, params, _ := find(tc.path, http.MethodGet)
		got := ""
		if rt != nil {
			got = rt.op
		}
		if got != tc.op || (rt != nil && (len(params) != 1 || params[0] != "abc")) {
			t.Errorf("GET %s: route %q params %v, want %q", tc.path, got, params, tc.op)
		}
	}
	if rt, _, _ := find("/plumbline/v1/jobs/abc/cancel", http.MethodPost); rt == nil || rt.op != opCancelJob {
		t.Fatal("POST cancel lost its route")
	}
	rt, _, _ := find("/plumbline/v1/jobs/abc/log/stream", http.MethodHead)
	if rt == nil || rt.op != opStreamJobLog || !rt.stream || rt.system || !rt.ext || rt.gate != gateExtension {
		t.Fatalf("stream route = %+v", rt)
	}
	b, err := os.ReadFile(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"version: 1.3.0", "name: Last-Event-ID", "pattern: '^[0-9]+:[0-9]+$'", "text/event-stream:"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("api/plumbline-v1.yaml has no %q", want)
		}
	}
}

// M4 plan Section 2.9: without Options.LiveLog the stream route answers
// 500 internal (a wiring error) after the authentication.
func TestStreamJobLogWithoutLiveLog(t *testing.T) {
	o := testOptions(nil, testConfig("strict"))
	o.Authenticator = fakeAuthn{}
	o.Authorizer = &fakeAuthz{}
	h := New(o)
	const path = "/plumbline/v1/jobs/0d9c6b8e-0000-4000-8000-000000000000/log/stream"
	if w := do(h, http.MethodGet, path, "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no credential: %d", w.Code)
	}
	w := do(h, http.MethodGet, path, "", "key")
	if b := decode[errBody](t, w); w.Code != http.StatusInternalServerError || b.PlumblineCode != "internal" {
		t.Fatalf("without LiveLog: %d %+v", w.Code, b)
	}
}
