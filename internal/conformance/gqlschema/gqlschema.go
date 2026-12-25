// Package gqlschema compares the schema that a GraphQL endpoint of
// plumbline-api serves through introspection with an SDL file of
// third_party/mend/ (Spec 7.7 "Schema summary": Plumbline serves the two
// MIT SDL files without change; Spec 7.11 step 3 and CT-06, Spec 13.2).
// CT-04 and CT-06 use it (Design choice: M5 Q-33).
//
// Both sides become one normal form: the root types, and for each type its
// kind, description, fields (description, arguments, type reference with
// nullability and lists, deprecation), input fields, interfaces, enum
// values and possible types; for each argument and input field its
// description, type reference and default value. The built-in scalars,
// the built-in directives and the __ types of the GraphQL specification are
// left out on both sides. The order of fields does not count.
//
// It is a test helper: only tests import it.
package gqlschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
)

// IntrospectionQuery is the standard introspection query of the GraphQL
// tools (graphql-js getIntrospectionQuery with its default options). It
// nests 14 levels, so it also proves the introspection depth bound of Spec
// 7.7 "Depth limit".
const IntrospectionQuery = `query IntrospectionQuery {
  __schema {
    queryType { name }
    mutationType { name }
    subscriptionType { name }
    types { ...FullType }
    directives {
      name
      description
      locations
      args { ...InputValue }
    }
  }
}

fragment FullType on __Type {
  kind
  name
  description
  fields(includeDeprecated: true) {
    name
    description
    args { ...InputValue }
    type { ...TypeRef }
    isDeprecated
    deprecationReason
  }
  inputFields { ...InputValue }
  interfaces { ...TypeRef }
  enumValues(includeDeprecated: true) {
    name
    description
    isDeprecated
    deprecationReason
  }
  possibleTypes { ...TypeRef }
}

fragment InputValue on __InputValue {
  name
  description
  type { ...TypeRef }
  defaultValue
}

fragment TypeRef on __Type {
  kind
  name
  ofType {
    kind
    name
    ofType {
      kind
      name
      ofType {
        kind
        name
        ofType {
          kind
          name
          ofType {
            kind
            name
            ofType {
              kind
              name
              ofType {
                kind
                name
                ofType {
                  kind
                  name
                }
              }
            }
          }
        }
      }
    }
  }
}
`

// Schema is the normal form of a schema.
type Schema struct {
	QueryType, MutationType, SubscriptionType string
	Types                                     map[string]Type
	Directives                                map[string]Directive
}

// Type is one named type.
type Type struct {
	Kind, Description string
	Fields            map[string]Field
	InputFields       map[string]Input
	Interfaces        []string // sorted
	EnumValues        map[string]EnumValue
	PossibleTypes     []string // sorted
}

// Field is one field of an object or interface type.
type Field struct {
	Description       string
	Args              map[string]Input
	Type              string // the SDL form, for example [Usage!]!
	Deprecated        bool
	DeprecationReason string
}

// Input is one argument or input field. Default is the GraphQL literal of
// the default value, or "" for none.
type Input struct {
	Description, Type, Default string
}

// EnumValue is one value of an enum type.
type EnumValue struct {
	Description       string
	Deprecated        bool
	DeprecationReason string
}

// Directive is one directive that is not built in.
type Directive struct {
	Description string
	Locations   []string // sorted
	Args        map[string]Input
}

// builtinScalars and builtinDirectives are left out (GraphQL specification
// sections 3.5 and 3.13).
var (
	builtinScalars    = []string{"Boolean", "Float", "ID", "Int", "String"}
	builtinDirectives = []string{"defer", "deprecated", "include", "oneOf", "skip", "specifiedBy"}
)

func skipType(name string) bool {
	return strings.HasPrefix(name, "__") || slices.Contains(builtinScalars, name)
}

// LoadSDL reads an SDL file (for example third_party/mend/packages.graphql).
func LoadSDL(path string) (*Schema, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return FromSDL(filepath.Base(path), string(b))
}

// FromSDL is the normal form of the SDL text src.
func FromSDL(name, src string) (*Schema, error) {
	s, err := gqlparser.LoadSchema(&ast.Source{Name: name, Input: src})
	if err != nil {
		return nil, fmt.Errorf("gqlschema: load %s: %w", name, err)
	}
	out := &Schema{Types: map[string]Type{}, Directives: map[string]Directive{}}
	if s.Query != nil {
		out.QueryType = s.Query.Name
	}
	if s.Mutation != nil {
		out.MutationType = s.Mutation.Name
	}
	if s.Subscription != nil {
		out.SubscriptionType = s.Subscription.Name
	}
	for name, d := range s.Types {
		if skipType(name) {
			continue
		}
		t := Type{Kind: string(d.Kind), Description: d.Description}
		switch d.Kind {
		case ast.Object, ast.Interface:
			t.Fields = map[string]Field{}
			for _, f := range d.Fields {
				if strings.HasPrefix(f.Name, "__") {
					continue
				}
				dep, reason := sdlDeprecation(f.Directives)
				t.Fields[f.Name] = Field{Description: f.Description, Args: sdlArgs(f.Arguments), Type: f.Type.String(),
					Deprecated: dep, DeprecationReason: reason}
			}
			t.Interfaces = sorted(d.Interfaces)
			if d.Kind == ast.Interface {
				for _, p := range s.GetPossibleTypes(d) {
					t.PossibleTypes = append(t.PossibleTypes, p.Name)
				}
				sort.Strings(t.PossibleTypes)
			}
		case ast.Union:
			t.PossibleTypes = sorted(d.Types)
		case ast.Enum:
			t.EnumValues = map[string]EnumValue{}
			for _, v := range d.EnumValues {
				dep, reason := sdlDeprecation(v.Directives)
				t.EnumValues[v.Name] = EnumValue{Description: v.Description, Deprecated: dep, DeprecationReason: reason}
			}
		case ast.InputObject:
			t.InputFields = map[string]Input{}
			for _, f := range d.Fields {
				t.InputFields[f.Name] = Input{Description: f.Description, Type: f.Type.String(), Default: literal(f.DefaultValue)}
			}
		}
		out.Types[name] = t
	}
	for name, d := range s.Directives {
		if slices.Contains(builtinDirectives, name) {
			continue
		}
		locs := make([]string, 0, len(d.Locations))
		for _, l := range d.Locations {
			locs = append(locs, string(l))
		}
		sort.Strings(locs)
		out.Directives[name] = Directive{Description: d.Description, Locations: locs, Args: sdlArgs(d.Arguments)}
	}
	return out, nil
}

func sdlArgs(args ast.ArgumentDefinitionList) map[string]Input {
	m := map[string]Input{}
	for _, a := range args {
		m[a.Name] = Input{Description: a.Description, Type: a.Type.String(), Default: literal(a.DefaultValue)}
	}
	return m
}

func literal(v *ast.Value) string {
	if v == nil {
		return ""
	}
	return v.String()
}

// sdlDeprecation reads @deprecated with the default reason of the GraphQL
// specification ("No longer supported").
func sdlDeprecation(ds ast.DirectiveList) (bool, string) {
	d := ds.ForName("deprecated")
	if d == nil {
		return false, ""
	}
	reason := "No longer supported"
	if a := d.Arguments.ForName("reason"); a != nil && a.Value != nil {
		reason = a.Value.Raw
	}
	return true, reason
}

func sorted(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	sort.Strings(out)
	return out
}

// The JSON of an introspection result.
type (
	iSchema struct {
		QueryType        *iName       `json:"queryType"`
		MutationType     *iName       `json:"mutationType"`
		SubscriptionType *iName       `json:"subscriptionType"`
		Types            []iType      `json:"types"`
		Directives       []iDirective `json:"directives"`
	}
	iName    struct{ Name string }
	iTypeRef struct {
		Kind   string    `json:"kind"`
		Name   *string   `json:"name"`
		OfType *iTypeRef `json:"ofType"`
	}
	iType struct {
		Kind          string       `json:"kind"`
		Name          string       `json:"name"`
		Description   *string      `json:"description"`
		Fields        []iField     `json:"fields"`
		InputFields   []iInput     `json:"inputFields"`
		Interfaces    []iTypeRef   `json:"interfaces"`
		EnumValues    []iEnumValue `json:"enumValues"`
		PossibleTypes []iTypeRef   `json:"possibleTypes"`
	}
	iField struct {
		Name              string   `json:"name"`
		Description       *string  `json:"description"`
		Args              []iInput `json:"args"`
		Type              iTypeRef `json:"type"`
		IsDeprecated      bool     `json:"isDeprecated"`
		DeprecationReason *string  `json:"deprecationReason"`
	}
	iInput struct {
		Name         string   `json:"name"`
		Description  *string  `json:"description"`
		Type         iTypeRef `json:"type"`
		DefaultValue *string  `json:"defaultValue"`
	}
	iEnumValue struct {
		Name              string  `json:"name"`
		Description       *string `json:"description"`
		IsDeprecated      bool    `json:"isDeprecated"`
		DeprecationReason *string `json:"deprecationReason"`
	}
	iDirective struct {
		Name        string   `json:"name"`
		Description *string  `json:"description"`
		Locations   []string `json:"locations"`
		Args        []iInput `json:"args"`
	}
)

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// ref is the SDL form of a type reference.
func (r iTypeRef) ref() (string, error) {
	switch r.Kind {
	case "NON_NULL", "LIST":
		if r.OfType == nil {
			return "", fmt.Errorf("%s without ofType", r.Kind)
		}
		inner, err := r.OfType.ref()
		if err != nil {
			return "", err
		}
		if r.Kind == "LIST" {
			return "[" + inner + "]", nil
		}
		return inner + "!", nil
	default:
		if r.Name == nil || *r.Name == "" {
			return "", fmt.Errorf("type reference of kind %s without name", r.Kind)
		}
		return *r.Name, nil
	}
}

func inputs(in []iInput) (map[string]Input, error) {
	m := map[string]Input{}
	for _, a := range in {
		t, err := a.Type.ref()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Name, err)
		}
		m[a.Name] = Input{Description: str(a.Description), Type: t, Default: str(a.DefaultValue)}
	}
	return m, nil
}

func names(refs []iTypeRef) []string {
	var out []string
	for _, r := range refs {
		out = append(out, str(r.Name))
	}
	sort.Strings(out)
	return out
}

// FromIntrospection is the normal form of the member data of the response
// to IntrospectionQuery: {"__schema": {...}}.
func FromIntrospection(data []byte) (*Schema, error) {
	var d struct {
		Schema *iSchema `json:"__schema"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("gqlschema: introspection data: %w", err)
	}
	if d.Schema == nil {
		return nil, errors.New("gqlschema: introspection data without __schema")
	}
	out := &Schema{Types: map[string]Type{}, Directives: map[string]Directive{}}
	if d.Schema.QueryType != nil {
		out.QueryType = d.Schema.QueryType.Name
	}
	if d.Schema.MutationType != nil {
		out.MutationType = d.Schema.MutationType.Name
	}
	if d.Schema.SubscriptionType != nil {
		out.SubscriptionType = d.Schema.SubscriptionType.Name
	}
	for _, it := range d.Schema.Types {
		if skipType(it.Name) {
			continue
		}
		t := Type{Kind: it.Kind, Description: str(it.Description), Interfaces: names(it.Interfaces), PossibleTypes: names(it.PossibleTypes)}
		if it.Fields != nil {
			t.Fields = map[string]Field{}
			for _, f := range it.Fields {
				args, err := inputs(f.Args)
				if err != nil {
					return nil, fmt.Errorf("gqlschema: %s.%s: %w", it.Name, f.Name, err)
				}
				ft, err := f.Type.ref()
				if err != nil {
					return nil, fmt.Errorf("gqlschema: %s.%s: %w", it.Name, f.Name, err)
				}
				t.Fields[f.Name] = Field{Description: str(f.Description), Args: args, Type: ft,
					Deprecated: f.IsDeprecated, DeprecationReason: str(f.DeprecationReason)}
			}
		}
		if it.InputFields != nil {
			in, err := inputs(it.InputFields)
			if err != nil {
				return nil, fmt.Errorf("gqlschema: %s: %w", it.Name, err)
			}
			t.InputFields = in
		}
		if it.EnumValues != nil {
			t.EnumValues = map[string]EnumValue{}
			for _, v := range it.EnumValues {
				t.EnumValues[v.Name] = EnumValue{Description: str(v.Description), Deprecated: v.IsDeprecated, DeprecationReason: str(v.DeprecationReason)}
			}
		}
		out.Types[it.Name] = t
	}
	for _, id := range d.Schema.Directives {
		if slices.Contains(builtinDirectives, id.Name) {
			continue
		}
		args, err := inputs(id.Args)
		if err != nil {
			return nil, fmt.Errorf("gqlschema: @%s: %w", id.Name, err)
		}
		out.Directives[id.Name] = Directive{Description: str(id.Description), Locations: sorted(id.Locations), Args: args}
	}
	return out, nil
}

// RequestBody is the GraphqlRequest of IntrospectionQuery.
func RequestBody() []byte {
	b, _ := json.Marshal(map[string]string{"query": IntrospectionQuery})
	return b
}

// Introspect sends IntrospectionQuery to h with the request that
// newRequest builds around the body (the caller sets the method, the path
// and the credential) and returns the normal form of the answer. An answer
// other than 200 with data and without errors is an error.
func Introspect(h http.Handler, newRequest func(body io.Reader) *http.Request) (*Schema, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, newRequest(bytes.NewReader(RequestBody())))
	if w.Code != http.StatusOK {
		return nil, fmt.Errorf("gqlschema: introspection answered %d: %.300s", w.Code, w.Body.String())
	}
	var resp struct {
		Data   json.RawMessage   `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		return nil, fmt.Errorf("gqlschema: introspection answer: %w", err)
	}
	if len(resp.Errors) > 0 || len(resp.Data) == 0 {
		return nil, fmt.Errorf("gqlschema: introspection answer with errors or without data: %.300s", w.Body.String())
	}
	return FromIntrospection(resp.Data)
}

// Diff returns one line for each difference between want (the SDL) and got
// (the introspection), field by field; nil means the same schema.
func Diff(want, got *Schema) []string {
	var d []string
	add := func(format string, args ...any) { d = append(d, fmt.Sprintf(format, args...)) }
	cmp := func(what, w, g string) {
		if w != g {
			add("%s: want %q, got %q", what, w, g)
		}
	}
	cmp("schema query type", want.QueryType, got.QueryType)
	cmp("schema mutation type", want.MutationType, got.MutationType)
	cmp("schema subscription type", want.SubscriptionType, got.SubscriptionType)
	for _, name := range keys(want.Types, got.Types) {
		wt, wok := want.Types[name]
		gt, gok := got.Types[name]
		if !wok || !gok {
			add("type %s: in SDL %t, served %t", name, wok, gok)
			continue
		}
		cmp("type "+name+" kind", wt.Kind, gt.Kind)
		cmp("type "+name+" description", wt.Description, gt.Description)
		cmp("type "+name+" interfaces", strings.Join(wt.Interfaces, ","), strings.Join(gt.Interfaces, ","))
		cmp("type "+name+" possible types", strings.Join(wt.PossibleTypes, ","), strings.Join(gt.PossibleTypes, ","))
		for _, fn := range keys(wt.Fields, gt.Fields) {
			wf, wok := wt.Fields[fn]
			gf, gok := gt.Fields[fn]
			p := name + "." + fn
			if !wok || !gok {
				add("field %s: in SDL %t, served %t", p, wok, gok)
				continue
			}
			cmp("field "+p+" type", wf.Type, gf.Type)
			cmp("field "+p+" description", wf.Description, gf.Description)
			cmp("field "+p+" deprecated", fmt.Sprint(wf.Deprecated), fmt.Sprint(gf.Deprecated))
			cmp("field "+p+" deprecation reason", wf.DeprecationReason, gf.DeprecationReason)
			d = append(d, diffInputs("argument "+p, wf.Args, gf.Args)...)
		}
		d = append(d, diffInputs("input field "+name, wt.InputFields, gt.InputFields)...)
		for _, vn := range keys(wt.EnumValues, gt.EnumValues) {
			wv, wok := wt.EnumValues[vn]
			gv, gok := gt.EnumValues[vn]
			p := name + "." + vn
			if !wok || !gok {
				add("enum value %s: in SDL %t, served %t", p, wok, gok)
				continue
			}
			cmp("enum value "+p+" description", wv.Description, gv.Description)
			cmp("enum value "+p+" deprecated", fmt.Sprint(wv.Deprecated), fmt.Sprint(gv.Deprecated))
			cmp("enum value "+p+" deprecation reason", wv.DeprecationReason, gv.DeprecationReason)
		}
	}
	for _, name := range keys(want.Directives, got.Directives) {
		wd, wok := want.Directives[name]
		gd, gok := got.Directives[name]
		if !wok || !gok {
			add("directive @%s: in SDL %t, served %t", name, wok, gok)
			continue
		}
		cmp("directive @"+name+" description", wd.Description, gd.Description)
		cmp("directive @"+name+" locations", strings.Join(wd.Locations, ","), strings.Join(gd.Locations, ","))
		d = append(d, diffInputs("argument @"+name, wd.Args, gd.Args)...)
	}
	return d
}

func diffInputs(prefix string, want, got map[string]Input) []string {
	var d []string
	for _, n := range keys(want, got) {
		w, wok := want[n]
		g, gok := got[n]
		p := prefix + "(" + n + ")"
		switch {
		case !wok || !gok:
			d = append(d, fmt.Sprintf("%s: in SDL %t, served %t", p, wok, gok))
		default:
			if w.Type != g.Type {
				d = append(d, fmt.Sprintf("%s type: want %q, got %q", p, w.Type, g.Type))
			}
			if w.Description != g.Description {
				d = append(d, fmt.Sprintf("%s description: want %q, got %q", p, w.Description, g.Description))
			}
			if w.Default != g.Default {
				d = append(d, fmt.Sprintf("%s default: want %q, got %q", p, w.Default, g.Default))
			}
		}
	}
	return d
}

// keys returns the sorted union of the keys of a and b.
func keys[V any](a, b map[string]V) []string {
	seen := map[string]bool{}
	for k := range a {
		seen[k] = true
	}
	for k := range b {
		seen[k] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
