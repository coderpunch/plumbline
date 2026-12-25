package pkgindex

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"testing"
)

// testObject is a decoded JSON object with its members in document order,
// as ingest.Object (the test cannot import the ingest, which imports this
// package).
type testObject []testMember

type testMember struct {
	key   string
	value any
}

// Get returns the value of the first member with key (ingest.Object.Get).
func (o testObject) Get(key string) (any, bool) {
	for _, m := range o {
		if m.key == key {
			return m.value, true
		}
	}
	return nil, false
}

// decodeTree decodes raw into the values of the ingest decoder: Object,
// []any, string, json.Number, bool and nil.
func decodeTree(t testing.TB, raw string) any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader([]byte(raw)))
	d.UseNumber()
	v, err := treeValue(d)
	if err != nil {
		t.Fatalf("decode %.100s: %v", raw, err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("decode %.100s: data after the value", raw)
	}
	return v
}

func treeValue(d *json.Decoder) (any, error) {
	tok, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		obj := testObject{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := treeValue(d)
			if err != nil {
				return nil, err
			}
			obj = append(obj, testMember{k.(string), v})
		}
		_, err := d.Token()
		return obj, err
	case json.Delim('['):
		l := []any{}
		for d.More() {
			v, err := treeValue(d)
			if err != nil {
				return nil, err
			}
			l = append(l, v)
		}
		_, err := d.Token()
		return l, err
	}
	return tok, nil
}

// packageFiles decodes the report packageFiles raw, a JSON object, into
// the input of the index writer.
func packageFiles(t testing.TB, raw string) []ManagerFiles {
	t.Helper()
	obj, ok := decodeTree(t, raw).(testObject)
	if !ok {
		t.Fatalf("packageFiles %.100s is not an object", raw)
	}
	out := make([]ManagerFiles, 0, len(obj))
	for _, m := range obj {
		out = append(out, ManagerFiles{Manager: m.key, Files: m.value})
	}
	return out
}

// mapRows maps files and collects the rows.
func mapRows(t testing.TB, files []ManagerFiles, branches map[string]BranchState, warn warnf) []usageRow {
	t.Helper()
	var rows []usageRow
	if err := mapPackageFiles(files, branches, warn, func(r usageRow) error {
		rows = append(rows, r)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}
