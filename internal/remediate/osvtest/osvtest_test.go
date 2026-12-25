package osvtest

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"testing"
	"time"
)

// TestFixture: Spec 13.1.3 "OSV fixture": each ecosystem directory zips to
// an export with one record per entry; SetModified moves the records.
func TestFixture(t *testing.T) {
	if got := Ecosystems(); len(got) != 3 || got[0] != "PyPI" || got[1] != "crates.io" || got[2] != "npm" {
		t.Fatalf("Ecosystems = %v", got)
	}
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	e := Load("npm").SetModified(at, "GHSA-crit-v4-FIXTURE").Remove("OSV-2020-old-FIXTURE")
	z := e.Zip()
	zr, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != 7 {
		t.Errorf("entries %d, want 7", len(zr.File))
	}
	var r map[string]any
	_ = json.Unmarshal(e.Entries["GHSA-crit-v4-FIXTURE.json"], &r)
	if r["modified"] != "2030-01-02T03:04:05Z" {
		t.Errorf("modified = %v", r["modified"])
	}
	n := New().AddRecord(map[string]any{"id": "X-1", "modified": "2030-01-01T00:00:00Z"})
	if len(n.Names) != 1 || n.Names[0] != "X-1.json" {
		t.Errorf("AddRecord: %v", n.Names)
	}
}
