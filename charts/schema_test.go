// Package charts holds the tests of the Helm charts plumbline and
// plumbline-job-namespace (Spec 10.9). The charts themselves are not Go code.
package charts

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// update rewrites the property config of charts/plumbline/values.schema.json
// from the Go types of internal/config: go test ./charts -run TestValuesSchemaConfig -update
var update = flag.Bool("update", false, "rewrite the config property of values.schema.json")

const valuesSchemaFile = "plumbline/values.schema.json"

var (
	durationType = reflect.TypeFor[time.Duration]()
	renovateType = reflect.TypeFor[config.RenovateConfig]()
	quantityType = reflect.TypeFor[config.Quantity]()
	pathType     = reflect.TypeFor[config.Path]()
	urlType      = reflect.TypeFor[config.URL]()
)

// Patterns of the Spec 9.2 types. Design choice: the schema checks the form
// only; the binary runs the full checks of Spec 9.8 at start.
const (
	durationPattern = `^(0|([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+)$`
	quantityPattern = `^([0-9]+(\.[0-9]+)?|\.[0-9]+)([numkMGTPE]|Ki|Mi|Gi|Ti|Pi|Ei)?$`
	// zeroQuantityPattern is a quantity string of the value zero.
	zeroQuantityPattern = `^(0+(\.0+)?|\.0+)([numkMGTPE]|Ki|Mi|Gi|Ti|Pi|Ei)?$`
	pathPattern         = `^(/.*)?$`
	urlPattern          = `^(https?://.+)?$`
)

// configSchema returns the JSON Schema of the YAML file of Spec 9.2 from the
// struct tags of internal/config (the single source of the key rules). The
// chart values.schema.json carries it as the property config (Spec 9.8),
// with the two chart keys existingConfigMap and checksum (ADR-027).
func configSchema() map[string]any {
	s := schemaOf(reflect.TypeFor[config.Config](), reflect.StructTag(""))
	props := s["properties"].(map[string]any)
	props["existingConfigMap"] = map[string]any{
		"type": "string", "default": "",
		"description": "Chart key: a ConfigMap with the key config.yaml. With a value, the chart renders no ConfigMap (Spec 10.9.4).",
	}
	props["checksum"] = map[string]any{
		"type": "string", "default": "", "pattern": "^([0-9a-f]{64})?$",
		"description": "Chart key: SHA-256 of the configuration file for checksum/config; required with existingConfigMap (Spec 10.9.4).",
	}
	s["default"] = map[string]any{}
	s["description"] = "The YAML file of Spec 9.2 (generated from internal/config by charts/schema_test.go)"
	return s
}

func schemaOf(t reflect.Type, tag reflect.StructTag) map[string]any {
	switch t {
	case durationType:
		return map[string]any{"anyOf": []any{
			map[string]any{"type": "string", "pattern": durationPattern},
			map[string]any{"const": 0},
		}}
	case renovateType:
		return map[string]any{"type": "object"}
	case quantityType:
		// A quantity with the tag min:"1" (a size cap, Spec 9.2) refuses
		// zero, as the loader does: the number is above 0, and the string
		// may not spell zero ("0", "0Mi", "0.0").
		str := map[string]any{"type": "string", "pattern": quantityPattern}
		num := map[string]any{"type": "number", "minimum": 0}
		if tag.Get("min") != "" {
			// The loader rounds a quantity up to whole bytes before it
			// checks min:"1", so any value above 0 passes (0.5 is 1 byte).
			delete(num, "minimum")
			num["exclusiveMinimum"] = 0
			str["not"] = map[string]any{"pattern": zeroQuantityPattern}
		}
		return map[string]any{"anyOf": []any{str, num}}
	case pathType:
		return map[string]any{"type": "string", "pattern": pathPattern}
	case urlType:
		return map[string]any{"type": "string", "pattern": urlPattern}
	}
	optional := tag.Get("optional") == "true"
	switch t.Kind() {
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int:
		s := map[string]any{"type": "integer"}
		bounds(s, tag)
		return s
	case reflect.Float64:
		s := map[string]any{"type": "number"}
		bounds(s, tag)
		return s
	case reflect.String:
		s := map[string]any{"type": "string"}
		if e := tag.Get("enum"); e != "" {
			var vals []any
			if optional {
				vals = append(vals, "")
			}
			for _, v := range strings.Split(e, "|") {
				vals = append(vals, v)
			}
			s["enum"] = vals
		}
		if p := tag.Get("pattern"); p != "" {
			if optional {
				p = "^$|" + p
			}
			s["pattern"] = p
		}
		return s
	case reflect.Slice:
		// The enum of a list applies to each item (internal/config/types.go).
		return map[string]any{"type": "array", "items": schemaOf(t.Elem(), tag)}
	case reflect.Map:
		// The tags of a map apply to each value, as in the loader
		// (internal/config validateTags), for example the range of
		// limits.jobPriorities.
		return map[string]any{"type": "object", "additionalProperties": schemaOf(t.Elem(), tag)}
	case reflect.Pointer:
		return schemaOf(t.Elem(), tag)
	case reflect.Struct:
		props := map[string]any{}
		var required []any
		for i := range t.NumField() {
			f := t.Field(i)
			key, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if !f.IsExported() || key == "-" || key == "" {
				continue
			}
			props[key] = schemaOf(f.Type, f.Tag)
			if f.Tag.Get("required") == "true" {
				required = append(required, key)
			}
		}
		s := map[string]any{"type": "object", "additionalProperties": false, "properties": props}
		if len(required) > 0 {
			s["required"] = required
		}
		return s
	}
	panic("charts: no schema for " + t.String())
}

// bounds copies the tags min and max of an int or a number.
func bounds(s map[string]any, tag reflect.StructTag) {
	for tagName, key := range map[string]string{"min": "minimum", "max": "maximum"} {
		if v := tag.Get(tagName); v != "" {
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				panic("charts: bad bound " + v)
			}
			s[key] = f
		}
	}
}

// normalize gives a value the form that encoding/json decodes, so a Go value
// and a decoded file compare with reflect.DeepEqual.
func normalize(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestValuesSchemaConfig checks that the property config of the chart
// values.schema.json is the schema of the YAML file of Spec 9.2, as the Go
// types of internal/config give it (Spec 9.8: "A CI test makes sure that the
// two copies are equal"), with the chart keys existingConfigMap and checksum.
func TestValuesSchemaConfig(t *testing.T) {
	raw, err := os.ReadFile(valuesSchemaFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", valuesSchemaFile, err)
	}
	props := doc["properties"].(map[string]any)
	want := normalize(t, configSchema())
	if *update {
		props["config"] = want
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(valuesSchemaFile, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !reflect.DeepEqual(props["config"], want) {
		got, _ := json.MarshalIndent(props["config"], "", "  ")
		exp, _ := json.MarshalIndent(want, "", "  ")
		t.Fatalf("the property config of %s differs from internal/config; run go test ./charts -run TestValuesSchemaConfig -update\n--- got (first 2000 bytes)\n%.2000s\n--- want (first 2000 bytes)\n%.2000s", valuesSchemaFile, got, exp)
	}
}

// TestValuesSchemaClosed checks Spec 9.8 and EE-243: each object of the chart
// values has additionalProperties false, except the free-form maps.
func TestValuesSchemaClosed(t *testing.T) {
	raw, err := os.ReadFile(valuesSchemaFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	// Free-form objects of Spec 10.9.4 and Spec 9.2: Kubernetes objects that
	// the chart passes through, and the Renovate configuration objects.
	free := map[string]bool{
		"global": true, "affinity": true, "parentRefs[]": true,
	}
	var walk func(path string, s map[string]any)
	walk = func(path string, s map[string]any) {
		if strings.HasPrefix(path, "config") {
			return // TestValuesSchemaConfig covers the file schema
		}
		if s["type"] == "object" {
			_, closed := s["additionalProperties"]
			name := path[strings.LastIndex(path, ".")+1:]
			if !closed && !free[name] {
				t.Errorf("%s: object without additionalProperties", path)
			}
		}
		if p, ok := s["properties"].(map[string]any); ok {
			for k, v := range p {
				walk(strings.TrimPrefix(path+"."+k, "."), v.(map[string]any))
			}
		}
		if it, ok := s["items"].(map[string]any); ok {
			walk(path+"[]", it)
		}
	}
	walk("", doc)
}

// configSchemaFile is the one JSON Schema of the YAML file in the
// repository (Spec 9.8 "Schema").
const configSchemaFile = "../config.schema.json"

// fileSchema returns config.schema.json: the schema of the YAML file of Spec
// 9.2 from the Go types of internal/config, without the two chart keys.
func fileSchema(t *testing.T) map[string]any {
	t.Helper()
	s := normalize(t, configSchema()).(map[string]any)
	props := s["properties"].(map[string]any)
	delete(props, "existingConfigMap")
	delete(props, "checksum")
	s["$schema"] = "http://json-schema.org/draft-07/schema#" // as values.schema.json
	s["$id"] = "https://github.com/coderpunch/plumbline/config.schema.json"
	s["description"] = "The YAML file of Spec 9.2 (generated from internal/config by charts/schema_test.go)"
	return s
}

// TestConfigSchemaFile checks Spec 9.8 "Schema": the repository has one JSON
// Schema of the file, config.schema.json, made from the Go types that the
// binary checks at start (the single source of the key rules), and the
// property config of the chart values.schema.json is a copy of it with the
// chart keys existingConfigMap and checksum. go test ./charts -run
// TestConfigSchemaFile -update rewrites the file.
func TestConfigSchemaFile(t *testing.T) {
	want := fileSchema(t)
	if *update {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(want); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(configSchemaFile, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(configSchemaFile)
	if err != nil {
		t.Fatalf("%v; run go test ./charts -run TestConfigSchemaFile -update", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: %v", configSchemaFile, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s differs from internal/config; run go test ./charts -run TestConfigSchemaFile -update", configSchemaFile)
	}

	// The chart copy: config.schema.json plus the two chart keys.
	vraw, err := os.ReadFile(valuesSchemaFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(vraw, &doc); err != nil {
		t.Fatal(err)
	}
	copyOf := normalize(t, doc["properties"].(map[string]any)["config"]).(map[string]any)
	cprops := copyOf["properties"].(map[string]any)
	for _, k := range []string{"existingConfigMap", "checksum"} {
		if _, ok := cprops[k]; !ok {
			t.Errorf("the chart copy has no chart key %s", k)
		}
		delete(cprops, k)
	}
	for _, k := range []string{"$schema", "$id", "description", "default"} {
		delete(copyOf, k)
		delete(got, k)
	}
	if !reflect.DeepEqual(copyOf, got) {
		t.Error("the property config of values.schema.json is not a copy of config.schema.json (Spec 9.8)")
	}
}
