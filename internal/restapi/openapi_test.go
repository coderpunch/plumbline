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

// Spec 7.4: the embedded copy that GET /plumbline/v1/openapi.yaml serves is
// the contract file api/plumbline-v1.yaml, byte for byte.
func TestOpenAPICopyMatchesContract(t *testing.T) {
	b, err := os.ReadFile(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, openAPIFile) {
		t.Fatal("internal/restapi/plumbline-v1.yaml differs from api/plumbline-v1.yaml; copy the contract file")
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
