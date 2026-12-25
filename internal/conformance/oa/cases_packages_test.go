package oa

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/conformance/ctenv"
	"github.com/coderpunch/plumbline/internal/conformance/gqlschema"
	"github.com/coderpunch/plumbline/internal/conformance/harness"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// The GraphQL documents of the package cases (Spec 7.7). Each body passes
// GraphqlRequest of OA.
const (
	gqlPackages     = `{"query":"{ searchPackages(first: 5) { nodes { datasource packageName registryUrl } pageInfo { hasNextPage endCursor } } }"}`
	gqlRepoUsages   = `{"query":"{ searchUsages(first: 5) { nodes { datasource packageName baseBranch packageFilePath } pageInfo { hasNextPage endCursor } } }"}`
	gqlParseError   = `{"query":"{ searchPackages(first: "}`
	gqlInvalidField = `{"query":"{ noSuchField }"}`
	gqlMutation     = `{"query":"mutation { searchPackages { nodes { packageName } } }"}`
	gqlBadVariables = `{"query":"query Q($n: Int) { searchPackages(first: $n) { nodes { packageName } } }","variables":{"n":"five"}}`
)

// gqlOps are the three GraphQL operations of OA (Spec 7.7).
var gqlOps = []string{"systemPackagesGraphql", "orgPackagesGraphql", "repoPackagesGraphql"}

// enqueueOps are the two operations of the package job trigger (Spec 7.7).
var enqueueOps = []string{"enqueueSystemPackageJobs", "enqueueOrgPackageJobs"}

// allOperations are the 35 operations of OA at M5 (Spec 13.2 CT-04).
func allOperations(t *testing.T, s *suite) []string {
	t.Helper()
	var out []string
	for _, op := range s.h.P.Doc.Operations() {
		out = append(out, op.ID)
	}
	return out
}

// packageSuccess is the success request of a package operation (Spec
// 7.7): a GraphQL query of the seeded index with the Accept of the
// GraphQL response media type, or the trigger of the seeded package.
func (s *suite) packageSuccess(t *testing.T, op string) (harness.Request, bool) {
	t.Helper()
	accept := map[string]string{"Accept": harness.MediaTypeGraphQLResponse}
	trigger := p("datasource", ctenv.PackageDatasource, "packageName", ctenv.PackageName)
	switch op {
	case "systemPackagesGraphql":
		return harness.Request{Op: op, Body: gqlPackages, Header: accept, Valid: true, Expect: 200}, true
	case "orgPackagesGraphql":
		return harness.Request{Op: op, Path: p("org", "coderpunch"), Body: gqlPackages, Header: accept, Valid: true, Expect: 200}, true
	case "repoPackagesGraphql":
		return harness.Request{Op: op, Path: p("orgRepo", s.e.Seed.Reported), Body: gqlRepoUsages, Header: accept, Valid: true, Expect: 200}, true
	case "enqueueSystemPackageJobs":
		return harness.Request{Op: op, Path: trigger, Valid: true, Expect: 202}, true
	case "enqueueOrgPackageJobs":
		trigger["org"] = "coderpunch"
		return harness.Request{Op: op, Path: trigger, Valid: true, Expect: 202}, true
	}
	return harness.Request{}, false
}

// withBody returns rq with another body and Accept.
func withBody(rq harness.Request, body, accept string) harness.Request {
	rq.Body = body
	rq.Header = map[string]string{}
	if accept != "" {
		rq.Header["Accept"] = accept
	}
	return rq
}

// gqlBody is the GraphqlResponse of an answer (Spec 7.7): the members
// present and the nodes of the first connection of data.
type gqlBody struct {
	members map[string]json.RawMessage
	nodes   int
}

func decodeGQL(t *testing.T, w *httptest.ResponseRecorder) gqlBody {
	t.Helper()
	var b gqlBody
	if err := json.Unmarshal(w.Body.Bytes(), &b.members); err != nil {
		t.Fatalf("GraphQL answer is not a JSON object: %v; body %s", err, harness.Truncate(w.Body.String()))
	}
	var data map[string]struct {
		Nodes []json.RawMessage `json:"nodes"`
	}
	if raw, ok := b.members["data"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &data); err == nil {
			for _, c := range data {
				b.nodes += len(c.Nodes)
			}
		}
	}
	return b
}

// mediaType returns the media type of the Content-Type of w.
func mediaType(w *httptest.ResponseRecorder) string {
	mt, _, _ := mime.ParseMediaType(w.Header().Get("Content-Type"))
	return mt
}

// packageCases: CT-04 for the 5 package operations of M5 (PKG-11,
// M5API-06, M5T-03; Spec 7.7, Spec 7.11 steps 3 to 7).
func (s *suite) packageCases(t *testing.T) {
	t.Run("routes", s.packageRouteCases)
	for _, op := range gqlOps {
		t.Run(op, func(t *testing.T) { s.graphqlCases(t, op) })
	}
	for _, op := range enqueueOps {
		t.Run(op, func(t *testing.T) { s.enqueueCases(t, op) })
	}
	t.Run("introspection", s.introspectionCases)
}

// packageRouteCases: another method gets 405 with Allow: POST before the
// switch check (Design choice: M5 Q-25); with the switches off each
// operation answers 404 api-disabled (Spec 7.1).
func (s *suite) packageRouteCases(t *testing.T) {
	for _, id := range harness.PackageOperations {
		rq, _ := s.packageSuccess(t, id)
		op, err := s.h.P.Doc.Operation(id)
		if err != nil {
			t.Fatal(err)
		}
		target := s.h.Target(t, op, rq)
		for _, h := range []http.Handler{s.hs.OK, s.hs.Off, s.hs.MasterOff} {
			r := httptest.NewRequest(http.MethodGet, target, nil)
			r.Header.Set("Authorization", s.e.Creds.Secret)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
				t.Errorf("GET %s: %d Allow %q; want 405 with Allow: POST (Design choice: M5 Q-25)", target, w.Code, w.Header().Get("Allow"))
			}
		}
	}
}

// graphqlCases: Spec 7.7 "GraphQL transport" for one endpoint: 200 with
// each Accept; a parse or validation error gets 400 with the GraphQL
// response media type in both modes, and with application/json 400 in
// strict mode and 200 with errors and without data in ee mode (Design
// choice: M5 Q-30); a mutation, bad variables and a body that is not a
// GraphqlRequest get 400; 401; 403; 500 for a database fault; an
// unknown organization gives S the empty answer (Spec 7.2 rule 5).
func (s *suite) graphqlCases(t *testing.T, op string) {
	sec, plain, bad, allow, bypass, reader, outsider, gsys, grbac, limited := s.creds()
	ok := s.hs.OK
	rq, _ := s.packageSuccess(t, op)
	system := slices.Contains(harness.SystemOperations, op)

	for _, accept := range []string{harness.MediaTypeGraphQLResponse, "application/json", ""} {
		w := s.do(t, ok, sec, withBody(rq, rq.Body, accept))
		if accept != "" && mediaType(w) != accept {
			t.Errorf("Accept %q: Content-Type %q (Spec 7.7)", accept, w.Header().Get("Content-Type"))
		}
		if b := decodeGQL(t, w); b.nodes == 0 || b.members["errors"] != nil {
			t.Errorf("Accept %q: %s; want the nodes of the seed without errors", accept, harness.Truncate(w.Body.String()))
		}
	}
	creds := []cred{sec, plain, bypass, reader, grbac}
	if system {
		creds = []cred{sec, plain, allow, gsys}
	}
	for _, c := range creds {
		s.do(t, ok, c, rq)
	}

	ee := s.mode == harness.ModeEE
	for _, doc := range []string{gqlParseError, gqlInvalidField} {
		w := s.do(t, ok, sec, withExpect(withBody(rq, doc, harness.MediaTypeGraphQLResponse), 400, true))
		if b := decodeGQL(t, w); b.members["errors"] == nil || b.members["data"] != nil {
			t.Errorf("%s with %s: %s; want errors and no data", doc, harness.MediaTypeGraphQLResponse, w.Body.String())
		}
		want := 400
		if ee {
			want = 200
		}
		w = s.do(t, ok, sec, withExpect(withBody(rq, doc, "application/json"), want, true))
		if b := decodeGQL(t, w); b.members["errors"] == nil || b.members["data"] != nil {
			t.Errorf("%s with application/json: %s; want errors and no data", doc, w.Body.String())
		}
	}
	for _, doc := range []string{gqlMutation, gqlBadVariables} {
		w := s.do(t, ok, sec, withExpect(withBody(rq, doc, harness.MediaTypeGraphQLResponse), 400, true))
		if b := decodeGQL(t, w); b.members["errors"] == nil || b.members["data"] != nil {
			t.Errorf("%s: %s; want errors and no data (no operation ran)", doc, w.Body.String())
		}
	}
	// BAD_REQUEST: a body that is not a GraphqlRequest (Spec 7.7).
	for _, body := range []string{`{"query":1}`, `{"query":"{ __typename }","bogus":true}`, `not json`} {
		w := s.do(t, ok, sec, withExpect(withBody(rq, body, harness.MediaTypeGraphQLResponse), 400, false))
		if !strings.Contains(w.Body.String(), "BAD_REQUEST") {
			t.Errorf("body %q: %s; want the code BAD_REQUEST", body, w.Body.String())
		}
	}

	s.do(t, ok, cred{}, withExpect(rq, 401, true))
	s.do(t, ok, bad, withExpect(rq, 401, true))
	forbidden := []cred{outsider, limited, gsys}
	if system {
		forbidden = []cred{reader, bypass, grbac}
	}
	for _, c := range forbidden {
		s.do(t, ok, c, withExpect(rq, 403, true))
	}
	s.do(t, s.hs.Broken, sec, withExpect(rq, 500, true))

	switch op {
	case "orgPackagesGraphql":
		// Spec 7.2 rule 5: S holds every name, so an organization without
		// a row gives the empty answer; R without a scope on it gets 403.
		unknown := rq
		unknown.Path = p("org", "nope-org")
		if b := decodeGQL(t, s.do(t, ok, sec, unknown)); b.nodes != 0 || b.members["errors"] != nil {
			t.Errorf("unknown organization for S: want empty nodes")
		}
		s.do(t, ok, reader, withExpect(unknown, 403, true))
		// A path that does not decode: 400 BAD_REQUEST in the GraphQL
		// response (Design choice: M5 Q-23).
		badPath := rq
		badPath.Path = p("org", "a%2F%2Fb")
		s.do(t, ok, sec, withExpect(badPath, 400, false))
	case "repoPackagesGraphql":
		unknown := rq
		unknown.Path = p("orgRepo", "coderpunch/no-such-repo")
		if b := decodeGQL(t, s.do(t, ok, sec, unknown)); b.nodes != 0 || b.members["errors"] != nil {
			t.Errorf("unknown repository for S: want empty nodes")
		}
		badPath := rq
		badPath.Path = p("orgRepo", "-/x")
		s.do(t, ok, sec, withExpect(badPath, 400, false))
	}
}

// enqueueCases: Spec 7.7 "Package job trigger": 202 with the number of
// matched repositories and one package-fanout task with the dedup key of
// the request ID; 400 invalid-parameter for an empty path segment and a
// value that is not text; 401; 403; 500; an unknown organization gives S
// 202 with 0 and no task (Spec 7.2 rule 5).
func (s *suite) enqueueCases(t *testing.T, op string) {
	sec, plain, bad, allow, bypass, reader, outsider, gsys, grbac, limited := s.creds()
	ok := s.hs.OK
	rq, _ := s.packageSuccess(t, op)
	system := op == "enqueueSystemPackageJobs"

	w := s.do(t, ok, sec, rq)
	var got map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 1 ||
		string(got["matchedRepositories"]) != itoa(len(s.e.Seed.PackageRepos)) {
		t.Errorf("202 body %s; want exactly {\"matchedRepositories\":%d} (closed schema, Spec 7.2)", w.Body.String(), len(s.e.Seed.PackageRepos))
	}
	key := tasks.PackageFanoutKey(w.Header().Get("Plumbline-Request-Id"))
	if n := s.e.Int(t, `SELECT count(*) FROM plumbline.task WHERE action = 'package-fanout' AND dedup_key = $1`, key); n != 1 {
		t.Errorf("package-fanout tasks with the key %s: %d, want 1 (Spec 7.7 step 4)", key, n)
	}
	// The trigger example of third_party/mend/package-api.md (PKG:L378-L409):
	// currentValue matches the declared value exactly and evaluates no
	// range, so the declared value of the seed matches each repository once
	// and the version inside the range matches none (Spec 7.7).
	for _, c := range []struct {
		value string
		want  int
	}{{"^4.17.20", len(s.e.Seed.PackageRepos)}, {"4.17.20", 0}} {
		ex := rq
		ex.Query = q("currentValue", c.value)
		if w := s.do(t, ok, sec, ex); strings.TrimSpace(w.Body.String()) != `{"matchedRepositories":`+itoa(c.want)+`}` {
			t.Errorf("currentValue %q: %s; want {\"matchedRepositories\":%d} (PKG:L378-L409)", c.value, w.Body.String(), c.want)
		}
	}
	creds := []cred{plain, bypass, reader, grbac}
	if system {
		creds = []cred{plain, allow, gsys}
	}
	for _, c := range creds {
		s.do(t, ok, c, rq)
	}

	empty := rq
	empty.Path = map[string]string{}
	for k, v := range rq.Path {
		empty.Path[k] = v
	}
	empty.Path["packageName"] = ""
	s.do(t, ok, sec, withExpect(empty, 400, false))
	nonText := rq
	nonText.Query = q("currentValue", "a\x00b")
	s.do(t, ok, sec, withExpect(nonText, 400, false))

	s.do(t, ok, cred{}, withExpect(rq, 401, true))
	s.do(t, ok, bad, withExpect(rq, 401, true))
	forbidden := []cred{outsider, limited, gsys}
	if system {
		forbidden = []cred{reader, bypass, grbac}
	}
	for _, c := range forbidden {
		s.do(t, ok, c, withExpect(rq, 403, true))
	}
	s.do(t, s.hs.Broken, sec, withExpect(rq, 500, true))

	if !system {
		unknown := rq
		unknown.Path = p("org", "nope-org", "datasource", ctenv.PackageDatasource, "packageName", ctenv.PackageName)
		w := s.do(t, ok, sec, unknown)
		if strings.TrimSpace(w.Body.String()) != `{"matchedRepositories":0}` {
			t.Errorf("unknown organization for S: %s; want {\"matchedRepositories\":0}", w.Body.String())
		}
		s.do(t, ok, reader, withExpect(unknown, 403, true))
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// introspectionCases: Spec 7.11 step 6 (M5 plan M5API-06): the schema that
// each GraphQL endpoint serves in the mode is the SDL of OA:
// packages.graphql for the system and organization endpoints,
// repository-packages.graphql for the repository endpoint.
func (s *suite) introspectionCases(t *testing.T) {
	for _, tc := range []struct {
		op, sdl string
	}{
		{"systemPackagesGraphql", "packages.graphql"},
		{"orgPackagesGraphql", "packages.graphql"},
		{"repoPackagesGraphql", "repository-packages.graphql"},
	} {
		want, err := gqlschema.LoadSDL(filepath.Join(harness.MendDir(t), tc.sdl))
		if err != nil {
			t.Fatal(err)
		}
		rq, _ := s.packageSuccess(t, tc.op)
		op, err := s.h.P.Doc.Operation(tc.op)
		if err != nil {
			t.Fatal(err)
		}
		target := s.h.Target(t, op, rq)
		got, err := gqlschema.Introspect(s.hs.OK, func(body io.Reader) *http.Request {
			r := httptest.NewRequest(http.MethodPost, target, body)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", harness.MediaTypeGraphQLResponse)
			r.Header.Set("Authorization", s.e.Creds.Secret)
			return r
		})
		if err != nil {
			t.Errorf("%s: %v", tc.op, err)
			continue
		}
		for _, d := range gqlschema.Diff(want, got) {
			t.Errorf("%s (%s): %s", tc.op, s.mode, d)
		}
	}
}
