// Package openapi is the OpenAPI 3.1 reader and the schema validator of the
// conformance tests (Spec 7.11 method, steps 1, 3, 4 and 7; Spec 13.2 CT-04,
// CT-05, CT-08).
//
// Design choice (Spec 7.11 "M0 selects the library for step 4"): go.mod has
// no OpenAPI 3.1 validator, so this package validates the JSON Schema
// subset that the OA file of third_party/mend uses: $ref (also with sibling
// keywords, as 3.1 allows), type (a name or a list with "null"), enum,
// const, properties, required, additionalProperties, minProperties,
// maxProperties, items, minItems,
// maxItems, minimum, maximum, minLength, maxLength, pattern, the formats
// date-time and uuid, allOf, oneOf, anyOf and not. A schema keyword outside
// the subset is a problem, so a new OA version cannot pass by a keyword that
// the validator does not know (Spec 7.2 "Versions": a new OA version needs a
// new conformance run).
package openapi

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"sigs.k8s.io/yaml"
)

// Doc is one loaded OpenAPI file.
type Doc struct {
	root map[string]any
}

// Load reads an OpenAPI file (YAML or JSON). Numbers keep their text
// (json.Number).
func Load(path string) (*Doc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	js, err := yaml.YAMLToJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("openapi: %s: %w", path, err)
	}
	v, err := DecodeJSON(js)
	if err != nil {
		return nil, fmt.Errorf("openapi: %s: %w", path, err)
	}
	root, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("openapi: %s: the document is not an object", path)
	}
	if s, _ := root["openapi"].(string); !strings.HasPrefix(s, "3.1.") {
		return nil, fmt.Errorf("openapi: %s: version %q, want 3.1.x", path, s)
	}
	return &Doc{root: root}, nil
}

// DecodeJSON decodes one JSON value with json.Number for the numbers. Data
// after the value is an error.
func DecodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("data after the JSON value")
	}
	return v, nil
}

// VerifySource checks the SHA-256 of each file that the file SOURCE of dir
// lists (Spec 7.11 step 1, ADR-028). A line of SOURCE with a checksum has
// the form "<64 hex digits>  <file>  <source path>".
func VerifySource(dir string) error {
	f, err := os.Open(filepath.Join(dir, "SOURCE"))
	if err != nil {
		return err
	}
	defer f.Close()
	sumRe := regexp.MustCompile(`^([0-9a-f]{64})\s+(\S+)`)
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m := sumRe.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, m[2]))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		if got := hex.EncodeToString(sum[:]); got != m[1] {
			return fmt.Errorf("openapi: %s has SHA-256 %s, SOURCE says %s", m[2], got, m[1])
		}
		n++
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if n == 0 {
		return errors.New("openapi: SOURCE lists no checksum")
	}
	return nil
}

// Operation is one operation of the paths object.
type Operation struct {
	ID     string
	Method string // upper case
	Path   string // the path template, for example /system/v1/jobs/logs/{jobId}
	doc    *Doc
	node   map[string]any
	params []any // the parameters of the path item
}

var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// Operations returns all operations of the document.
func (d *Doc) Operations() []*Operation {
	paths, _ := d.root["paths"].(map[string]any)
	var out []*Operation
	for _, p := range sortedKeys(paths) {
		item, _ := paths[p].(map[string]any)
		shared, _ := item["parameters"].([]any)
		for _, m := range methods {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			id, _ := op["operationId"].(string)
			out = append(out, &Operation{ID: id, Method: strings.ToUpper(m), Path: p, doc: d, node: op, params: shared})
		}
	}
	return out
}

// Operation returns the operation with the operationId.
func (d *Doc) Operation(id string) (*Operation, error) {
	for _, op := range d.Operations() {
		if op.ID == id {
			return op, nil
		}
	}
	return nil, fmt.Errorf("openapi: no operation %q", id)
}

// Parameter is one parameter of an operation.
type Parameter struct {
	Name     string
	In       string // path, query, header, cookie
	Required bool
	Schema   any
}

// Parameters returns the parameters of the operation and of its path item,
// with the references resolved.
func (o *Operation) Parameters() []Parameter {
	list := slices.Clone(o.params)
	if own, ok := o.node["parameters"].([]any); ok {
		list = append(list, own...)
	}
	var out []Parameter
	for _, p := range list {
		m, _ := o.doc.deref(p).(map[string]any)
		name, _ := m["name"].(string)
		in, _ := m["in"].(string)
		req, _ := m["required"].(bool)
		out = append(out, Parameter{Name: name, In: in, Required: req, Schema: m["schema"]})
	}
	return out
}

// Statuses returns the documented status codes of the operation, as text
// ("200", "default").
func (o *Operation) Statuses() []string {
	r, _ := o.node["responses"].(map[string]any)
	return sortedKeys(r)
}

// RequestSchema returns the schema of the request body for a media type.
func (o *Operation) RequestSchema(mediaType string) (any, bool) {
	rb, _ := o.doc.deref(o.node["requestBody"]).(map[string]any)
	content, _ := rb["content"].(map[string]any)
	mt, ok := content[mediaType].(map[string]any)
	if !ok {
		return nil, false
	}
	s, ok := mt["schema"]
	return s, ok
}

// Response is one documented response.
type Response struct {
	Status  string
	content map[string]any
	headers map[string]any
	doc     *Doc
}

// Response returns the response of the status code: the exact code, else
// the range ("2XX"), else "default".
func (o *Operation) Response(status int) (*Response, bool) {
	r, _ := o.node["responses"].(map[string]any)
	code := strconv.Itoa(status)
	for _, k := range []string{code, code[:1] + "XX", "default"} {
		if v, ok := r[k]; ok {
			m, _ := o.doc.deref(v).(map[string]any)
			content, _ := m["content"].(map[string]any)
			headers, _ := m["headers"].(map[string]any)
			return &Response{Status: k, content: content, headers: headers, doc: o.doc}, true
		}
	}
	return nil, false
}

// MediaTypes returns the media types of the response content; none for a
// response without a body.
func (r *Response) MediaTypes() []string { return sortedKeys(r.content) }

// Schema returns the schema of a media type.
func (r *Response) Schema(mediaType string) (any, bool) {
	mt, ok := r.content[mediaType].(map[string]any)
	if !ok {
		return nil, false
	}
	s, ok := mt["schema"]
	return s, ok
}

// Headers returns the names of the documented headers.
func (r *Response) Headers() []string { return sortedKeys(r.headers) }

// Node returns the value at a local reference, for example
// "#/components/schemas/Status/properties/license".
func (d *Doc) Node(ref string) (any, error) { return d.resolve(ref) }

// SchemaRef returns the schema {"$ref": "#/components/schemas/<name>"}.
func SchemaRef(name string) any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

// deref follows the $ref of a parameter, response or header object.
func (d *Doc) deref(v any) any {
	for range 16 {
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return v
		}
		t, err := d.resolve(ref)
		if err != nil {
			return nil
		}
		v = t
	}
	return nil
}

// resolve returns the target of a local reference "#/a/b".
func (d *Doc) resolve(ref string) (any, error) {
	p, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, fmt.Errorf("openapi: reference %q is not local", ref)
	}
	var cur any = d.root
	for _, seg := range strings.Split(p, "/") {
		seg = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("openapi: reference %q does not resolve", ref)
		}
		if cur, ok = m[seg]; !ok {
			return nil, fmt.Errorf("openapi: reference %q does not resolve", ref)
		}
	}
	return cur, nil
}

// Problem is one validation error.
type Problem struct {
	Path    string // JSON path of the value, "$" for the root
	Message string
}

func (p Problem) String() string { return p.Path + ": " + p.Message }

// Extension is one object member that no schema of the value declares,
// while the schemas allow other members (no additionalProperties: false).
// Spec 7.11 step 7 checks these against the extension fields of Spec 7.2.
type Extension struct {
	Path   string // JSON path of the object
	Schema string // the nearest named component schema, or ""
	Field  string
}

// Result is the result of one validation.
type Result struct {
	Problems   []Problem
	Extensions []Extension
}

// OK reports a valid value.
func (r Result) OK() bool { return len(r.Problems) == 0 }

// Validate checks the value v (as DecodeJSON gives it) against schema.
func (d *Doc) Validate(schema, v any) Result {
	var r Result
	d.validate(schema, v, "$", "", true, &r)
	return r
}

// ValidateJSON decodes data and validates it.
func (d *Doc) ValidateJSON(schema any, data []byte) Result {
	v, err := DecodeJSON(data)
	if err != nil {
		return Result{Problems: []Problem{{Path: "$", Message: "not JSON: " + err.Error()}}}
	}
	return d.Validate(schema, v)
}

// annotations are keywords without a validation effect.
var annotations = map[string]bool{
	"description": true, "example": true, "examples": true, "default": true, "title": true,
	"deprecated": true, "readOnly": true, "writeOnly": true, "$comment": true, "externalDocs": true,
}

// keywords are the validation keywords of the subset.
var keywords = map[string]bool{
	"$ref": true, "type": true, "enum": true, "const": true, "properties": true, "required": true,
	"additionalProperties": true, "items": true, "minItems": true, "maxItems": true, "minimum": true,
	"maximum": true, "minLength": true, "maxLength": true, "pattern": true, "format": true,
	"minProperties": true, "maxProperties": true,
	"allOf": true, "oneOf": true, "anyOf": true, "not": true,
}

var (
	uuidRe     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	dateTimeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[Tt]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})$`)
)

func (r *Result) add(path, format string, args ...any) {
	r.Problems = append(r.Problems, Problem{Path: path, Message: fmt.Sprintf(format, args...)})
}

// validate checks v against s. named is the nearest component schema
// name. top is true for a value that a property, an item or the root gives:
// the extension members are computed there, once for the value.
func (d *Doc) validate(s, v any, path, named string, top bool, r *Result) {
	switch sv := s.(type) {
	case bool:
		if !sv {
			r.add(path, "the schema false allows no value")
		}
		return
	case map[string]any:
		d.validateObject(sv, v, path, named, top, r)
	default:
		r.add(path, "the schema is not an object or a boolean")
	}
}

func (d *Doc) validateObject(s map[string]any, v any, path, named string, top bool, r *Result) {
	for _, k := range sortedKeys(s) {
		if !keywords[k] && !annotations[k] && !strings.HasPrefix(k, "x-") {
			r.add(path, "the schema keyword %q is outside the subset of the validator", k)
		}
	}
	if ref, ok := s["$ref"].(string); ok {
		t, err := d.resolve(ref)
		if err != nil {
			r.add(path, "%v", err)
			return
		}
		name := named
		if n, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok {
			name = n
		}
		d.validate(t, v, path, name, false, r)
	}
	if t, ok := s["type"]; ok {
		var names []string
		switch tv := t.(type) {
		case string:
			names = []string{tv}
		case []any:
			for _, x := range tv {
				n, _ := x.(string)
				names = append(names, n)
			}
		}
		if !slices.ContainsFunc(names, func(n string) bool { return hasType(v, n) }) {
			r.add(path, "type %s, want %s", typeName(v), strings.Join(names, " or "))
			return
		}
	}
	if e, ok := s["enum"].([]any); ok && !slices.ContainsFunc(e, func(x any) bool { return equal(x, v) }) {
		r.add(path, "value %s is not in the enum %s", show(v), show(e))
	}
	if c, ok := s["const"]; ok && !equal(c, v) {
		r.add(path, "value %s, want the const %s", show(v), show(c))
	}
	switch vv := v.(type) {
	case map[string]any:
		if n, ok := intKeyword(s, "minProperties"); ok && len(vv) < n {
			r.add(path, "%d members, want at least %d", len(vv), n)
		}
		if n, ok := intKeyword(s, "maxProperties"); ok && len(vv) > n {
			r.add(path, "%d members, want at most %d", len(vv), n)
		}
		d.checkMembers(s, vv, path, named, r)
	case []any:
		if n, ok := intKeyword(s, "minItems"); ok && len(vv) < n {
			r.add(path, "%d items, want at least %d", len(vv), n)
		}
		if n, ok := intKeyword(s, "maxItems"); ok && len(vv) > n {
			r.add(path, "%d items, want at most %d", len(vv), n)
		}
		if items, ok := s["items"]; ok {
			for i, x := range vv {
				d.validate(items, x, fmt.Sprintf("%s[%d]", path, i), named, true, r)
			}
		}
	case string:
		n := utf8.RuneCountInString(vv)
		if m, ok := intKeyword(s, "minLength"); ok && n < m {
			r.add(path, "length %d, want at least %d", n, m)
		}
		if m, ok := intKeyword(s, "maxLength"); ok && n > m {
			r.add(path, "length %d, want at most %d", n, m)
		}
		if p, ok := s["pattern"].(string); ok {
			re, err := regexp.Compile(p)
			if err != nil {
				r.add(path, "the pattern %q does not compile: %v", p, err)
			} else if !re.MatchString(vv) {
				r.add(path, "value %q does not match the pattern %q", vv, p)
			}
		}
		if f, ok := s["format"].(string); ok {
			checkFormat(f, vv, path, r)
		}
	case json.Number:
		checkNumber(s, vv, path, r)
	}
	if all, ok := s["allOf"].([]any); ok {
		for _, sub := range all {
			d.validate(sub, v, path, named, false, r)
		}
	}
	if one, ok := s["oneOf"].([]any); ok {
		if n := len(d.matching(one, v, path, named)); n != 1 {
			r.add(path, "%d branches of oneOf match, want 1", n)
		}
	}
	if anyOf, ok := s["anyOf"].([]any); ok && len(d.matching(anyOf, v, path, named)) == 0 {
		r.add(path, "no branch of anyOf matches")
	}
	if not, ok := s["not"]; ok && len(d.matching([]any{not}, v, path, named)) == 1 {
		r.add(path, "the value matches the schema of not")
	}
	if top {
		if obj, ok := v.(map[string]any); ok {
			known, open, name := d.known(s, obj, path, named)
			if !open {
				for _, k := range sortedKeys(obj) {
					if !known[k] {
						r.Extensions = append(r.Extensions, Extension{Path: path, Schema: name, Field: k})
					}
				}
			}
		}
	}
}

// matching returns the branches that v matches, each checked on its own.
func (d *Doc) matching(branches []any, v any, path, named string) []any {
	var out []any
	for _, b := range branches {
		var tmp Result
		d.validate(b, v, path, named, false, &tmp)
		if tmp.OK() {
			out = append(out, b)
		}
	}
	return out
}

// checkMembers applies properties, required and additionalProperties.
func (d *Doc) checkMembers(s map[string]any, obj map[string]any, path, named string, r *Result) {
	props, _ := s["properties"].(map[string]any)
	for _, k := range sortedKeys(props) {
		if x, ok := obj[k]; ok {
			d.validate(props[k], x, path+"."+k, named, true, r)
		}
	}
	if req, ok := s["required"].([]any); ok {
		for _, x := range req {
			k, _ := x.(string)
			if _, ok := obj[k]; !ok {
				r.add(path, "the required member %q is absent", k)
			}
		}
	}
	ap, ok := s["additionalProperties"]
	if !ok {
		return
	}
	for _, k := range sortedKeys(obj) {
		if _, declared := props[k]; declared {
			continue
		}
		if b, isBool := ap.(bool); isBool {
			if !b {
				r.add(path, "the member %q is not allowed (additionalProperties: false)", k)
			}
			continue
		}
		d.validate(ap, obj[k], path+"."+k, named, true, r)
	}
}

// known returns the members that the schemas of the value declare: the
// properties of s, of its reference, of its allOf members and of the oneOf
// and anyOf branches that the value matches. open is true if one of them
// allows other members by a schema or true. name is the nearest component
// schema name.
func (d *Doc) known(s any, obj map[string]any, path, named string) (map[string]bool, bool, string) {
	known := map[string]bool{}
	open := false
	name := named
	var walk func(s any, depth int)
	walk = func(s any, depth int) {
		m, ok := s.(map[string]any)
		if !ok || depth > 32 {
			if b, isBool := s.(bool); isBool && b {
				open = true
			}
			return
		}
		if ref, ok := m["$ref"].(string); ok {
			if n, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok && name == named {
				name = n
			}
			if t, err := d.resolve(ref); err == nil {
				walk(t, depth+1)
			}
		}
		if props, ok := m["properties"].(map[string]any); ok {
			for k := range props {
				known[k] = true
			}
		}
		if ap, ok := m["additionalProperties"]; ok {
			if b, isBool := ap.(bool); !isBool || b {
				open = true
			}
		}
		if all, ok := m["allOf"].([]any); ok {
			for _, sub := range all {
				walk(sub, depth+1)
			}
		}
		for _, kw := range []string{"oneOf", "anyOf"} {
			if br, ok := m[kw].([]any); ok {
				for _, sub := range d.matching(br, obj, path, named) {
					walk(sub, depth+1)
				}
			}
		}
	}
	walk(s, 0)
	return known, open, name
}

func checkFormat(f, v, path string, r *Result) {
	switch f {
	case "uuid":
		if !uuidRe.MatchString(v) {
			r.add(path, "value %q is not a uuid", v)
		}
	case "date-time":
		if !dateTimeRe.MatchString(v) {
			r.add(path, "value %q is not an RFC 3339 date-time", v)
			return
		}
		if _, err := time.Parse(time.RFC3339Nano, strings.ToUpper(v)); err != nil {
			r.add(path, "value %q is not an RFC 3339 date-time: %v", v, err)
		}
	default:
		r.add(path, "the format %q is outside the subset of the validator", f)
	}
}

func checkNumber(s map[string]any, n json.Number, path string, r *Result) {
	x, ok := new(big.Float).SetString(n.String())
	if !ok {
		r.add(path, "number %q does not parse", n)
		return
	}
	for _, kw := range []string{"minimum", "maximum"} {
		lim, ok := s[kw].(json.Number)
		if !ok {
			continue
		}
		l, ok := new(big.Float).SetString(lim.String())
		if !ok {
			continue
		}
		c := x.Cmp(l)
		if (kw == "minimum" && c < 0) || (kw == "maximum" && c > 0) {
			r.add(path, "value %s is outside the %s %s", n, kw, lim)
		}
	}
}

// hasType reports whether v has the JSON Schema type name.
func hasType(v any, name string) bool {
	switch name {
	case "null":
		return v == nil
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "number":
		_, ok := v.(json.Number)
		return ok
	case "integer":
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		x, ok := new(big.Float).SetString(n.String())
		return ok && x.IsInt()
	}
	return false
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case json.Number:
		return "number"
	}
	return fmt.Sprintf("%T", v)
}

// equal compares two JSON values; numbers by value.
func equal(a, b any) bool {
	if na, ok := a.(json.Number); ok {
		nb, ok := b.(json.Number)
		if !ok {
			return false
		}
		x, ok1 := new(big.Float).SetString(na.String())
		y, ok2 := new(big.Float).SetString(nb.String())
		return ok1 && ok2 && x.Cmp(y) == 0
	}
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ja, jb)
}

func show(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	if len(b) > 200 {
		return string(b[:200]) + "..."
	}
	return string(b)
}

func intKeyword(s map[string]any, k string) (int, bool) {
	n, ok := s[k].(json.Number)
	if !ok {
		return 0, false
	}
	i, err := strconv.Atoi(n.String())
	return i, err == nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// UnsupportedKeywords walks all component schemas and the schemas of the
// parameters and responses of each operation, and returns each keyword
// outside the subset, as "<location>: <keyword>". An empty result proves
// that the validator covers the file (Spec 7.11 step 4).
func (d *Doc) UnsupportedKeywords() []string {
	var out []string
	var walk func(s any, at string)
	walk = func(s any, at string) {
		m, ok := s.(map[string]any)
		if !ok {
			return
		}
		for _, k := range sortedKeys(m) {
			if !keywords[k] && !annotations[k] && !strings.HasPrefix(k, "x-") {
				out = append(out, at+": "+k)
			}
		}
		if props, ok := m["properties"].(map[string]any); ok {
			for _, k := range sortedKeys(props) {
				walk(props[k], at+".properties."+k)
			}
		}
		for _, kw := range []string{"items", "not", "additionalProperties"} {
			walk(m[kw], at+"."+kw)
		}
		for _, kw := range []string{"allOf", "oneOf", "anyOf"} {
			list, _ := m[kw].([]any)
			for i, sub := range list {
				walk(sub, fmt.Sprintf("%s.%s[%d]", at, kw, i))
			}
		}
	}
	comps, _ := d.root["components"].(map[string]any)
	schemas, _ := comps["schemas"].(map[string]any)
	for _, k := range sortedKeys(schemas) {
		walk(schemas[k], "#/components/schemas/"+k)
	}
	for _, op := range d.Operations() {
		for _, p := range op.Parameters() {
			walk(p.Schema, op.ID+" parameter "+p.Name)
		}
		for _, st := range op.Statuses() {
			code, err := strconv.Atoi(st)
			if err != nil {
				continue
			}
			resp, _ := op.Response(code)
			for _, mt := range resp.MediaTypes() {
				s, _ := resp.Schema(mt)
				walk(s, op.ID+" "+st+" "+mt)
			}
		}
	}
	return out
}
