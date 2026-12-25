// Package osvtest builds the OSV export fixture of Spec 13.1.3: a small zip
// in the format of <ECOSYSTEM>/all.zip (one OSV JSON record per entry),
// generated from the JSON sources in testdata (see testdata/SOURCE). The
// scan tests of internal/remediate and IT-24 use it.
package osvtest

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"
)

//go:embed testdata
var sources embed.FS

// Export is the content of one ecosystem export: entry name -> bytes, in
// the order of Names.
type Export struct {
	Names   []string
	Entries map[string][]byte
}

// New returns an empty export; tests add records with AddRecord.
func New() *Export { return &Export{Entries: map[string][]byte{}} }

// Load returns the fixture of an OSV ecosystem directory of testdata (npm,
// PyPI, crates.io). It panics for a missing directory: a test bug.
func Load(ecosystem string) *Export {
	dir := path.Join("testdata", ecosystem)
	ents, err := fs.ReadDir(sources, dir)
	if err != nil {
		panic(fmt.Sprintf("osvtest: no fixture for ecosystem %q: %v", ecosystem, err))
	}
	e := New()
	for _, de := range ents {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
			continue
		}
		b, err := sources.ReadFile(path.Join(dir, de.Name()))
		if err != nil {
			panic(err)
		}
		e.Add(de.Name(), b)
	}
	return e
}

// Ecosystems returns the ecosystem directories of the fixture.
func Ecosystems() []string {
	ents, _ := fs.ReadDir(sources, "testdata")
	var out []string
	for _, de := range ents {
		if de.IsDir() {
			out = append(out, de.Name())
		}
	}
	slices.Sort(out)
	return out
}

// Add adds or replaces one entry.
func (e *Export) Add(name string, b []byte) *Export {
	if _, ok := e.Entries[name]; !ok {
		e.Names = append(e.Names, name)
	}
	e.Entries[name] = b
	return e
}

// AddRecord adds an entry <id>.json with the record r (marshalled).
func (e *Export) AddRecord(r map[string]any) *Export {
	b, err := json.Marshal(r)
	if err != nil {
		panic(err)
	}
	return e.Add(fmt.Sprint(r["id"])+".json", b)
}

// Remove drops the entry of an advisory ID (file <id>.json).
func (e *Export) Remove(id string) *Export {
	name := id + ".json"
	delete(e.Entries, name)
	e.Names = slices.DeleteFunc(e.Names, func(n string) bool { return n == name })
	return e
}

// SetModified sets the modified time of the records whose ID is in ids
// (all JSON records if ids is empty). A record that is not JSON stays as it
// is. Tests move the fixture after the watermark of a first scan with it.
func (e *Export) SetModified(t time.Time, ids ...string) *Export {
	for _, name := range e.Names {
		var r map[string]any
		if json.Unmarshal(e.Entries[name], &r) != nil {
			continue
		}
		if len(ids) > 0 && !slices.Contains(ids, fmt.Sprint(r["id"])) {
			continue
		}
		r["modified"] = t.UTC().Format(time.RFC3339Nano)
		b, _ := json.Marshal(r)
		e.Entries[name] = b
	}
	return e
}

// Zip returns the export archive: one entry per record, deflated, in the
// order of Names.
func (e *Export) Zip() []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range e.Names {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate})
		if err != nil {
			panic(err)
		}
		if _, err := w.Write(e.Entries[name]); err != nil {
			panic(err)
		}
	}
	if err := zw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
