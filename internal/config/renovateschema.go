package config

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
)

// renovateSchemaExtract is the extract of renovate-global-schema.json of the
// pinned CLI version (images/job/Dockerfile) that the structure check reads:
// for each top-level option its JSON types, its enum and the root flag of
// force. tools/renovate-schema generates it from the file
// /usr/local/renovate/renovate-global-schema.json of the pinned CLI image
// (Renovate generates that file with renovate/tools/generate-schema.ts:L24-L27),
// and CI generates it again and fails on a difference (D-11). Spec 9.5
// check 1 and ADR-018: the server uses the published schema as data and
// never imports Renovate code. The test TestRenovateSchemaVersion keeps it at
// the version and the digest of the job image.
//
//go:embed renovate/global-schema-extract.json
var renovateSchemaExtract []byte

// renovateSchema is the part of the schema that the structure check reads:
// for each option the JSON types and the enum of its definition.
type renovateSchema struct {
	version string
	source  string
	options map[string]schemaOption
}

type schemaOption struct {
	types []string // JSON Schema types; empty: any type
	enum  []any    // empty: no enum
	root  bool     // "$ref": "#", the option holds a whole configuration (force)
}

var (
	schemaOnce   sync.Once
	schemaParsed *renovateSchema
	schemaErr    error
)

func loadRenovateSchema() (*renovateSchema, error) {
	schemaOnce.Do(func() {
		var doc struct {
			Notice  string `json:"notice"`
			Source  string `json:"source"`
			Version string `json:"version"`
			Options map[string]struct {
				Types []string `json:"types"`
				Enum  []any    `json:"enum"`
				Root  bool     `json:"root"`
			} `json:"options"`
		}
		d := json.NewDecoder(bytes.NewReader(renovateSchemaExtract))
		d.DisallowUnknownFields()
		if err := d.Decode(&doc); err != nil {
			schemaErr = fmt.Errorf("config: the embedded global-schema-extract.json: %w", err)
			return
		}
		s := &renovateSchema{version: doc.Version, source: doc.Source, options: map[string]schemaOption{}}
		for name, o := range doc.Options {
			s.options[name] = schemaOption{types: o.Types, enum: o.Enum, root: o.Root}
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
