package config

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
)

// renovateGlobalSchema is renovate-global-schema.json of the pinned CLI
// version (images/job/Dockerfile), copied as data from the CLI image
// (/usr/local/renovate/renovate-global-schema.json; Renovate generates it
// with renovate/tools/generate-schema.ts:L24-L27). Spec 9.5 check 1 and
// ADR-018: the server uses the published schema as data and never imports
// Renovate code. The CI test TestRenovateSchemaVersion keeps it at the
// version of the job image.
//
//go:embed renovate/renovate-global-schema.json
var renovateGlobalSchema []byte

// renovateSchema is the part of the schema that the structure check reads:
// for each option the JSON types and the enum of its definition.
type renovateSchema struct {
	version string
	options map[string]schemaOption
}

type schemaOption struct {
	types []string // JSON Schema types; empty: any type
	enum  []any    // empty: no enum
	root  bool     // "$ref": "#", the option holds a whole configuration (force)
}

type schemaDef struct {
	Type  any         `json:"type"`
	Enum  []any       `json:"enum"`
	Ref   string      `json:"$ref"`
	OneOf []schemaDef `json:"oneOf"`
	AnyOf []schemaDef `json:"anyOf"`
}

func (d schemaDef) typeList() []string {
	switch t := d.Type.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, v := range t {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	var out []string
	for _, alt := range append(slices.Clone(d.OneOf), d.AnyOf...) {
		ts := alt.typeList()
		if len(ts) == 0 {
			return nil // an alternative of any type: no type check
		}
		out = append(out, ts...)
	}
	return out
}

var (
	schemaOnce   sync.Once
	schemaParsed *renovateSchema
	schemaErr    error
)

func loadRenovateSchema() (*renovateSchema, error) {
	schemaOnce.Do(func() {
		var doc struct {
			Version     string               `json:"x-renovate-version"`
			Definitions map[string]schemaDef `json:"definitions"`
			Properties  map[string]schemaDef `json:"properties"`
		}
		if err := json.Unmarshal(renovateGlobalSchema, &doc); err != nil {
			schemaErr = fmt.Errorf("config: the embedded renovate-global-schema.json: %w", err)
			return
		}
		s := &renovateSchema{version: doc.Version, options: map[string]schemaOption{}}
		for name, p := range doc.Properties {
			d := p
			if ref, ok := strings.CutPrefix(p.Ref, "#/definitions/"); ok {
				d = doc.Definitions[ref]
			}
			s.options[name] = schemaOption{types: d.typeList(), enum: d.Enum, root: d.Ref == "#"}
		}
		schemaParsed = s
	})
	return schemaParsed, schemaErr
}

// RenovateSchemaVersion returns the CLI version of the embedded schema
// (x-renovate-version).
func RenovateSchemaVersion() string {
	s, err := loadRenovateSchema()
	if err != nil {
		return ""
	}
	return s.version
}

// RenovateStructure is check 1 of Spec 9.5 (the StructureChecker of the
// roles and of `plumbline config check`): each top-level option of a layer
// must be an option of renovate-global-schema.json of the pinned CLI, with a
// value of a type and, for an enum, a value that the schema allows. The
// options of a `force` object (whose schema is the whole configuration) get
// the same check.
//
// Design choice: the check covers the top-level keys and their types, not
// the nested objects (packageRules entries, hostRules entries): the
// configuration check job of Spec 5.16 runs renovate-config-validator on the
// merged layers and checks the rest (Spec 9.5 check 3). The schema has no
// additionalProperties: false at the root, but the CLI validator refuses an
// unknown option, so the check refuses it at start; "$schema" is allowed,
// as in a Renovate configuration file.
func RenovateStructure(_ Layer, _ string, rc RenovateConfig) []string {
	s, err := loadRenovateSchema()
	if err != nil {
		return []string{err.Error()}
	}
	return s.check("", rc)
}

func (s *renovateSchema) check(prefix string, obj map[string]any) []string {
	var out []string
	for _, k := range sortedKeys(obj) {
		if k == "$schema" {
			continue
		}
		name := prefix + k
		o, ok := s.options[k]
		if !ok {
			out = append(out, fmt.Sprintf("%s is not an option of renovate-global-schema.json of the CLI %s (Spec 9.5)", name, s.version))
			continue
		}
		v := obj[k]
		if len(o.types) > 0 && !slices.ContainsFunc(jsonTypes(v), func(t string) bool { return slices.Contains(o.types, t) }) {
			out = append(out, fmt.Sprintf("%s must be of the type %s, got %s (renovate-global-schema.json of the CLI %s)",
				name, strings.Join(o.types, " or "), jsonTypes(v)[0], s.version))
			continue
		}
		// A null value of a nullable option is not an enum value: the
		// generated schema lists the null type but not null in the enum
		// (dryRun, reportType), and the CLI accepts null.
		if len(o.enum) > 0 && v != nil && !slices.ContainsFunc(o.enum, func(e any) bool { return sameJSON(e, v) }) {
			out = append(out, fmt.Sprintf("%s has the value %v, which is not one of %v (renovate-global-schema.json of the CLI %s)",
				name, v, o.enum, s.version))
			continue
		}
		if sub, isObj := v.(map[string]any); isObj && o.root {
			out = append(out, s.check(name+".", sub)...)
		}
	}
	return out
}

// jsonTypes returns the JSON Schema types of a decoded value; an integral
// number is also a number.
func jsonTypes(v any) []string {
	switch x := v.(type) {
	case nil:
		return []string{"null"}
	case bool:
		return []string{"boolean"}
	case string:
		return []string{"string"}
	case int, int64, uint64:
		return []string{"integer", "number"}
	case float64:
		if x == math.Trunc(x) && !math.IsInf(x, 0) {
			return []string{"number", "integer"}
		}
		return []string{"number"}
	case []any:
		return []string{"array"}
	case map[string]any:
		return []string{"object"}
	}
	return []string{fmt.Sprintf("%T", v)}
}

// sameJSON compares an enum value of the schema (from encoding/json) with a
// decoded layer value.
func sameJSON(enum, v any) bool {
	a, errA := json.Marshal(enum)
	b, errB := json.Marshal(v)
	return errA == nil && errB == nil && string(a) == string(b)
}
