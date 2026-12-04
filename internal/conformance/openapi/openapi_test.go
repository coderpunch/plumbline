package openapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testDoc is a small OpenAPI 3.1 document with one schema for each keyword
// of the subset.
const testDoc = `openapi: 3.1.0
info: {title: t, version: "1"}
paths:
  /things/{id}:
    parameters:
      - {name: id, in: path, required: true, schema: {type: string}}
    post:
      operationId: postThing
      requestBody:
        $ref: '#/components/requestBodies/NewThing'
      responses:
        '201': {description: created}
    get:
      operationId: getThing
      parameters:
        - $ref: '#/components/parameters/Cursor'
      responses:
        '200':
          description: ok
          headers:
            x-next-cursor: {schema: {type: string}}
          content:
            application/json:
              schema: {$ref: '#/components/schemas/Thing'}
        '401':
          $ref: '#/components/responses/Unauthorized'
        default:
          description: other
components:
  parameters:
    Cursor: {name: cursor, in: query, schema: {type: string}}
  requestBodies:
    NewThing:
      content:
        application/json:
          schema: {$ref: '#/components/schemas/Thing'}
  responses:
    Unauthorized: {description: no body}
  schemas:
    Id: {type: string, format: uuid}
    When: {type: [string, 'null'], format: date-time}
    Base:
      type: object
      properties:
        id: {$ref: '#/components/schemas/Id'}
      required: [id]
    Thing:
      allOf:
        - $ref: '#/components/schemas/Base'
        - type: object
          properties:
            count: {type: integer, minimum: 1, maximum: 10}
            kind: {type: string, enum: [a, b]}
            name: {type: string, minLength: 2, maxLength: 4, pattern: '^[a-z]+$'}
            when: {$ref: '#/components/schemas/When', description: sibling of $ref}
            tags: {type: array, items: {type: string}, minItems: 1, maxItems: 2}
            fixed: {const: x}
            choice:
              oneOf:
                - {type: integer}
                - {type: string}
            any:
              anyOf:
                - {type: boolean}
                - {type: string}
            notNull:
              not: {type: 'null'}
            closed:
              type: object
              additionalProperties: false
              properties:
                a: {type: string}
            open:
              type: object
              additionalProperties: {type: integer}
              minProperties: 1
              maxProperties: 2
`

func load(t *testing.T) *Doc {
	t.Helper()
	p := filepath.Join(t.TempDir(), "doc.yaml")
	if err := os.WriteFile(p, []byte(testDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

const goodID = `"0f8fad5b-d9cb-469f-a165-70867728950e"`

// Spec 7.11 step 4: each keyword of the subset accepts a valid value and
// refuses a value that breaks it; the extension members are reported with
// their component schema.
func TestValidate(t *testing.T) {
	d := load(t)
	tests := []struct {
		name, body string
		problem    string // a part of the problem text; "" for a valid value
	}{
		{"minimal", `{"id":` + goodID + `}`, ""},
		{"full", `{"id":` + goodID + `,"count":3,"kind":"a","name":"abc","when":"2026-11-28T10:15:30.123Z",
"tags":["x"],"fixed":"x","choice":1,"any":true,"notNull":1,"closed":{"a":"s"},"open":{"z":1}}`, ""},
		{"null date", `{"id":` + goodID + `,"when":null}`, ""},
		{"required", `{}`, `required member "id"`},
		{"uuid", `{"id":"nope"}`, "not a uuid"},
		{"type", `{"id":` + goodID + `,"count":"3"}`, "type string, want integer"},
		{"integer", `{"id":` + goodID + `,"count":1.5}`, "want integer"},
		{"minimum", `{"id":` + goodID + `,"count":0}`, "outside the minimum"},
		{"maximum", `{"id":` + goodID + `,"count":11}`, "outside the maximum"},
		{"enum", `{"id":` + goodID + `,"kind":"c"}`, "not in the enum"},
		{"minLength", `{"id":` + goodID + `,"name":"a"}`, "at least 2"},
		{"maxLength", `{"id":` + goodID + `,"name":"abcde"}`, "at most 4"},
		{"pattern", `{"id":` + goodID + `,"name":"AB"}`, "does not match the pattern"},
		{"date-time", `{"id":` + goodID + `,"when":"2026-11-28 10:15"}`, "not an RFC 3339 date-time"},
		{"minItems", `{"id":` + goodID + `,"tags":[]}`, "at least 1"},
		{"maxItems", `{"id":` + goodID + `,"tags":["a","b","c"]}`, "at most 2"},
		{"items", `{"id":` + goodID + `,"tags":[1]}`, "type number, want string"},
		{"const", `{"id":` + goodID + `,"fixed":"y"}`, "want the const"},
		{"oneOf none", `{"id":` + goodID + `,"choice":true}`, "0 branches of oneOf"},
		{"anyOf", `{"id":` + goodID + `,"any":1}`, "no branch of anyOf"},
		{"not", `{"id":` + goodID + `,"notNull":null}`, "matches the schema of not"},
		{"additionalProperties false", `{"id":` + goodID + `,"closed":{"b":"s"}}`, `member "b" is not allowed`},
		{"additionalProperties schema", `{"id":` + goodID + `,"open":{"z":"s"}}`, "want integer"},
		{"minProperties", `{"id":` + goodID + `,"open":{}}`, "at least 1"},
		{"maxProperties", `{"id":` + goodID + `,"open":{"a":1,"b":2,"c":3}}`, "at most 2"},
		{"not JSON", `{"id":`, "not JSON"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := d.ValidateJSON(SchemaRef("Thing"), []byte(tc.body))
			if tc.problem == "" {
				if !r.OK() {
					t.Fatalf("problems %v", r.Problems)
				}
				return
			}
			for _, p := range r.Problems {
				if strings.Contains(p.Message, tc.problem) {
					return
				}
			}
			t.Fatalf("problems %v, want one with %q", r.Problems, tc.problem)
		})
	}
}

// Spec 7.11 step 7: a member that no schema declares is an extension of the
// nearest component schema; members of an open object are not.
func TestExtensions(t *testing.T) {
	d := load(t)
	r := d.ValidateJSON(SchemaRef("Thing"), []byte(`{"id":`+goodID+`,"plumblineX":1,"open":{"q":2},"closed":{"a":"s"}}`))
	if !r.OK() {
		t.Fatal(r.Problems)
	}
	if len(r.Extensions) != 1 || r.Extensions[0] != (Extension{Path: "$", Schema: "Thing", Field: "plumblineX"}) {
		t.Fatalf("extensions %+v", r.Extensions)
	}
}

// Spec 7.11 step 4: a keyword outside the subset is a problem, not a pass.
func TestUnknownKeyword(t *testing.T) {
	d := load(t)
	r := d.Validate(map[string]any{"type": "string", "contentEncoding": "base64"}, "x")
	if r.OK() || !strings.Contains(r.Problems[0].Message, "outside the subset") {
		t.Fatalf("problems %v", r.Problems)
	}
	if got := d.UnsupportedKeywords(); len(got) != 0 {
		t.Fatalf("the test document has unsupported keywords %v", got)
	}
}

// The reader: operations, parameters of the path item and the operation
// with $ref, responses by code and by default, headers and media types.
func TestOperations(t *testing.T) {
	d := load(t)
	op, err := d.Operation("getThing")
	if err != nil {
		t.Fatal(err)
	}
	if op.Method != "GET" || op.Path != "/things/{id}" {
		t.Fatalf("op %s %s", op.Method, op.Path)
	}
	var names []string
	for _, p := range op.Parameters() {
		names = append(names, p.In+":"+p.Name)
	}
	if strings.Join(names, ",") != "path:id,query:cursor" {
		t.Fatalf("parameters %v", names)
	}
	ok, _ := op.Response(200)
	if strings.Join(ok.MediaTypes(), ",") != "application/json" || strings.Join(ok.Headers(), ",") != "x-next-cursor" {
		t.Fatalf("200: %v %v", ok.MediaTypes(), ok.Headers())
	}
	if r, _ := op.Response(401); r.Status != "401" || len(r.MediaTypes()) != 0 {
		t.Fatalf("401: %+v", r)
	}
	if r, _ := op.Response(500); r.Status != "default" {
		t.Fatalf("500: %+v", r)
	}
	post, err := d.Operation("postThing")
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := post.RequestSchema("application/json"); !ok || !d.ValidateJSON(s, []byte(`{"id":`+goodID+`}`)).OK() {
		t.Fatalf("request schema %v %v", s, ok)
	}
	if _, ok := op.RequestSchema("application/json"); ok {
		t.Fatal("getThing has a request body")
	}
	if _, err := d.Operation("nothing"); err == nil {
		t.Fatal("unknown operation found")
	}
}
