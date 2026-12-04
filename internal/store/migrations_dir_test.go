package store_test

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/store"
)

// TestMigrationsFromSpecDirectory: Spec 3.7.1, "Migrations are SQL files in
// internal/migrations/, embedded in the binary". The embedded set is exactly
// the *.sql files of that directory, byte for byte.
func TestMigrationsFromSpecDirectory(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "migrations", "*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no *.sql file in internal/migrations")
	}
	migs, err := store.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) != len(files) {
		t.Fatalf("%d embedded migrations, %d files in internal/migrations", len(migs), len(files))
	}
	for i, m := range migs {
		data, err := os.ReadFile(files[i])
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Base(files[i])
		if !strings.HasSuffix(base, "_"+m.Name+".sql") || m.Checksum != sha256.Sum256(data) {
			t.Errorf("embedded migration %d (%s) is not the file %s", m.Version, m.Name, base)
		}
	}
	if _, err := os.Stat("migrations"); !os.IsNotExist(err) {
		t.Errorf("internal/store/migrations still exists (%v); Spec 3.7.1 names internal/migrations", err)
	}
}
