package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// The decoder reads the YAML file as YAML 1.2 (Spec 9.8, "File format"):
//
//   - A bool key takes only the plain scalars true and false. yes, no, on,
//     off, y and n are not booleans. The library decodes the YAML 1.1 forms
//     into a bool field (go-yaml/yaml@v3.0.1:README.md:L20-L22), so this
//     decoder walks the node tree itself and checks the raw scalar.
//   - A duplicate key, an anchor, an alias or a merge key (<<) is an error.
//   - An unknown key is an error at every level (ADR-016). The free-form
//     values are the RenovateConfig objects and the maps of the schema.
//   - A null value is an error. (Design choice: Spec 9.2 has no null value;
//     an absent key gives the default.)
//
// Each problem names the key path, for example "pools[0].image".

type decoder struct {
	problems []Problem
	set      map[string]bool
}

func (d *decoder) fail(path string, n *yaml.Node, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if n != nil && n.Line > 0 {
		msg = fmt.Sprintf("%s (line %d)", msg, n.Line)
	}
	d.problems = append(d.problems, Problem{Path: path, Message: msg})
}

type defaulter interface{ setDefaults() }

var (
	durationType       = reflect.TypeOf(time.Duration(0))
	renovateConfigType = reflect.TypeOf(RenovateConfig(nil))
	quantityType       = reflect.TypeOf(Quantity(""))
)

// decodeFile decodes the document into cfg, which holds the defaults.
//
// The file holds one YAML document (Spec 9.8 File format: an unknown key
// stops the start at every level). yaml.Unmarshal reads only the first
// document and drops the others without a check, so the decoder reads the
// stream and refuses a second document. Design choice: an empty second
// document (a trailing "---") is refused too; the end marker "..." is
// allowed.
func (d *decoder) decodeFile(data []byte, cfg *Config) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		d.problems = append(d.problems, Problem{Message: "the file is not valid YAML: " + err.Error()})
		return
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		d.problems = append(d.problems, Problem{Message: "the file is empty"})
		return
	}
	// The first document is still checked, so the report has all its
	// problems too (Spec 9.8 Report).
	var next yaml.Node
	switch err := dec.Decode(&next); {
	case errors.Is(err, io.EOF):
	case err != nil:
		d.problems = append(d.problems, Problem{Message: "the file must hold one YAML document; the text after the first document is not valid YAML: " + err.Error()})
	default:
		d.problems = append(d.problems, Problem{Message: fmt.Sprintf("the file must hold one YAML document; a second document starts after line %d", lastLine(&doc))})
	}
	d.decode(doc.Content[0], reflect.ValueOf(cfg).Elem(), "")
}

// lastLine returns the largest line number in the node tree.
func lastLine(n *yaml.Node) int {
	line := n.Line
	for _, c := range n.Content {
		line = max(line, lastLine(c))
	}
	return line
}

// isKafkaMapPath reports whether path is an entry of one of the two Kafka
// maps of Spec 7.9 (events.kafka.producerGlobalConfig, topicConfig).
func isKafkaMapPath(path string) bool {
	return strings.HasPrefix(path, kafkaGlobalPath+".") || strings.HasPrefix(path, kafkaTopicPath+".")
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

// common checks every node: no anchor, no alias, no null, no custom tag.
func (d *decoder) common(n *yaml.Node, path string) bool {
	if n.Kind == yaml.AliasNode {
		d.fail(path, n, "aliases are not allowed")
		return false
	}
	if n.Anchor != "" {
		d.fail(path, n, "anchors are not allowed")
		return false
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		d.fail(path, n, "has no value (null); remove the key or give a value")
		return false
	}
	if n.Tag != "" && !strings.HasPrefix(n.Tag, "!!") {
		d.fail(path, n, "the tag %s is not allowed", n.Tag)
		return false
	}
	return true
}

func (d *decoder) decode(n *yaml.Node, v reflect.Value, path string) {
	if !d.common(n, path) {
		return
	}
	switch v.Type() {
	case durationType:
		d.decodeDuration(n, v, path)
		return
	case renovateConfigType:
		if n.Kind != yaml.MappingNode {
			d.fail(path, n, "must be a mapping (Renovate configuration object)")
			return
		}
		obj, _ := d.decodeAny(n, path).(map[string]any)
		v.Set(reflect.ValueOf(RenovateConfig(obj)))
		return
	case quantityType:
		if n.Kind != yaml.ScalarNode || (n.Tag != "!!str" && n.Tag != "!!int" && n.Tag != "!!float") {
			d.fail(path, n, "must be a Kubernetes quantity, for example 4Gi")
			return
		}
		q, err := parseQuantity(n.Value)
		if err != nil {
			d.fail(path, n, "%v", err)
			return
		}
		v.SetString(string(q))
		return
	}
	switch v.Kind() {
	case reflect.Bool:
		if n.Kind != yaml.ScalarNode || n.Style != 0 || (n.Value != "true" && n.Value != "false") {
			d.fail(path, n, "must be true or false, got %q (YAML 1.2: yes, no, on and off are not booleans)", n.Value)
			return
		}
		v.SetBool(n.Value == "true")
	case reflect.Int:
		if n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
			d.fail(path, n, "must be an integer, got %q", n.Value)
			return
		}
		i, err := parseStrictInt(n.Value)
		if err != nil {
			d.fail(path, n, "%v", err)
			return
		}
		v.SetInt(int64(i))
	case reflect.Float64:
		if n.Kind != yaml.ScalarNode || (n.Tag != "!!int" && n.Tag != "!!float") {
			d.fail(path, n, "must be a number, got %q", n.Value)
			return
		}
		f, err := strconv.ParseFloat(n.Value, 64)
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			d.fail(path, n, "must be a decimal number, got %q", n.Value)
			return
		}
		v.SetFloat(f)
	case reflect.String:
		if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
			if isKafkaMapPath(path) {
				// Spec 9.8 CHK-15: a line about a value of the two Kafka
				// maps names the key, never the value (it can be a secret).
				d.fail(path, n, "must be a string; quote the value")
				return
			}
			d.fail(path, n, "must be a string, got %q; quote the value", n.Value)
			return
		}
		v.SetString(n.Value)
	case reflect.Slice:
		d.decodeSlice(n, v, path)
	case reflect.Map:
		d.decodeMap(n, v, path)
	case reflect.Struct:
		d.decodeStruct(n, v, path)
	case reflect.Pointer:
		elem := reflect.New(v.Type().Elem())
		if df, ok := elem.Interface().(defaulter); ok {
			df.setDefaults()
		}
		d.decode(n, elem.Elem(), path)
		v.Set(elem)
	default:
		// The schema has no other kinds; a test walks the whole tree.
		d.fail(path, n, "internal error: no decoder for %s", v.Type())
	}
}

func (d *decoder) decodeDuration(n *yaml.Node, v reflect.Value, path string) {
	if n.Kind != yaml.ScalarNode || (n.Tag != "!!str" && !(n.Tag == "!!int" && n.Value == "0")) {
		d.fail(path, n, "must be a duration such as 90s, 10m or 12h, got %q", n.Value)
		return
	}
	dur, err := parseDuration(n.Value)
	if err != nil {
		d.fail(path, n, "%v", err)
		return
	}
	v.SetInt(int64(dur))
}

func parseDuration(s string) (time.Duration, error) {
	dur, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("must be a duration such as 90s, 10m or 12h, got %q", s)
	}
	if dur < 0 {
		return 0, fmt.Errorf("must not be negative, got %q", s)
	}
	return dur, nil
}

// pairs returns the key/value pairs of a mapping node, with the duplicate
// key and merge key checks.
func (d *decoder) pairs(n *yaml.Node, path string) [][2]*yaml.Node {
	if n.Kind != yaml.MappingNode {
		d.fail(path, n, "must be a mapping")
		return nil
	}
	seen := map[string]bool{}
	var out [][2]*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, val := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode || k.Anchor != "" || k.Kind == yaml.AliasNode {
			d.fail(path, k, "a key must be a plain string")
			continue
		}
		if k.Tag == "!!merge" || k.Value == "<<" {
			d.fail(path, k, "merge keys (<<) are not allowed")
			continue
		}
		if k.Tag != "!!str" {
			d.fail(joinPath(path, k.Value), k, "a key must be a string; quote %q", k.Value)
			continue
		}
		if seen[k.Value] {
			d.fail(joinPath(path, k.Value), k, "duplicate key")
			continue
		}
		seen[k.Value] = true
		out = append(out, [2]*yaml.Node{k, val})
	}
	return out
}

func (d *decoder) decodeSlice(n *yaml.Node, v reflect.Value, path string) {
	if n.Kind != yaml.SequenceNode {
		d.fail(path, n, "must be a list")
		return
	}
	out := reflect.MakeSlice(v.Type(), 0, len(n.Content))
	for i, item := range n.Content {
		elem := reflect.New(v.Type().Elem())
		if df, ok := elem.Interface().(defaulter); ok {
			df.setDefaults()
		}
		d.decode(item, elem.Elem(), fmt.Sprintf("%s[%d]", path, i))
		out = reflect.Append(out, elem.Elem())
	}
	v.Set(out)
}

// decodeMap decodes a mapping into a map. A key that the default map has
// keeps its default value as the base, so a partial value of limits.classes
// changes only the keys it names.
func (d *decoder) decodeMap(n *yaml.Node, v reflect.Value, path string) {
	pairs := d.pairs(n, path)
	if n.Kind != yaml.MappingNode {
		return
	}
	out := reflect.MakeMapWithSize(v.Type(), len(pairs))
	if !v.IsNil() {
		iter := v.MapRange()
		for iter.Next() {
			out.SetMapIndex(iter.Key(), iter.Value())
		}
	}
	for _, p := range pairs {
		key := p[0].Value
		elem := reflect.New(v.Type().Elem()).Elem()
		if old := out.MapIndex(reflect.ValueOf(key)); old.IsValid() {
			elem.Set(old)
		} else if df, ok := elem.Addr().Interface().(defaulter); ok {
			df.setDefaults()
		}
		d.decode(p[1], elem, joinPath(path, key))
		out.SetMapIndex(reflect.ValueOf(key), elem)
	}
	v.Set(out)
}

func (d *decoder) decodeStruct(n *yaml.Node, v reflect.Value, path string) {
	pairs := d.pairs(n, path)
	if n.Kind != yaml.MappingNode {
		return
	}
	fields := yamlFields(v.Type())
	present := map[string]bool{}
	for _, p := range pairs {
		key := p[0].Value
		idx, ok := fields[key]
		if !ok {
			d.fail(joinPath(path, key), p[0], "unknown key")
			continue
		}
		present[key] = true
		fp := joinPath(path, key)
		d.set[fp] = true
		d.decode(p[1], v.Field(idx), fp)
	}
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Tag.Get("required") != "true" {
			continue
		}
		key := yamlKey(f)
		if !present[key] {
			d.fail(joinPath(path, key), n, "is required")
		}
	}
}

// decodeAny decodes the free-form value of a RenovateConfig: JSON-like data
// with string keys. The anchor, alias, duplicate and merge key rules apply.
// A null is allowed inside, because a Renovate option can take null.
func (d *decoder) decodeAny(n *yaml.Node, path string) any {
	if n.Kind == yaml.AliasNode {
		d.fail(path, n, "aliases are not allowed")
		return nil
	}
	if n.Anchor != "" {
		d.fail(path, n, "anchors are not allowed")
		return nil
	}
	if n.Tag != "" && !strings.HasPrefix(n.Tag, "!!") {
		d.fail(path, n, "the tag %s is not allowed", n.Tag)
		return nil
	}
	switch n.Kind {
	case yaml.MappingNode:
		out := map[string]any{}
		for _, p := range d.pairs(n, path) {
			out[p[0].Value] = d.decodeAny(p[1], joinPath(path, p[0].Value))
		}
		return out
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for i, item := range n.Content {
			out = append(out, d.decodeAny(item, fmt.Sprintf("%s[%d]", path, i)))
		}
		return out
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!null":
			return nil
		case "!!bool":
			if n.Value == "true" {
				return true
			}
			if n.Value == "false" {
				return false
			}
			d.fail(path, n, "must be true or false, got %q", n.Value)
			return nil
		case "!!int":
			i, err := strconv.ParseInt(n.Value, 10, 64)
			if err != nil {
				d.fail(path, n, "must be a decimal integer, got %q", n.Value)
				return nil
			}
			return i
		case "!!float":
			f, err := strconv.ParseFloat(n.Value, 64)
			if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
				d.fail(path, n, "must be a decimal number, got %q", n.Value)
				return nil
			}
			return f
		case "!!str", "!!timestamp":
			// JSON has no date type: a date-like plain scalar stays a string.
			return n.Value
		}
		d.fail(path, n, "the tag %s is not allowed", n.Tag)
		return nil
	}
	d.fail(path, n, "unsupported YAML node")
	return nil
}

// yamlFields maps the YAML keys of a struct type to field indexes.
func yamlFields(t reflect.Type) map[string]int {
	out := map[string]int{}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		key := yamlKey(f)
		if key == "" || key == "-" {
			continue
		}
		out[key] = i
	}
	return out
}

func yamlKey(f reflect.StructField) string {
	tag := f.Tag.Get("yaml")
	name, _, _ := strings.Cut(tag, ",")
	return name
}
