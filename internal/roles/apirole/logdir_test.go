package apirole

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestCheckLogStoreDir: Spec 3.5 and Spec 9.2 logStore.filesystem.dir. With
// the type filesystem the directory must be writable at the start, or the
// start stops with a message that names the key: the chart cannot check a
// configuration that an environment value or config.existingConfigMap
// gives (Spec 9.1, Spec 12.2.6). The check leaves no file behind. The other
// types do not touch the directory.
func TestCheckLogStoreDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		ls   config.LogStore
		want string // "" is no error
	}{
		{"writable", config.LogStore{Type: "filesystem", Filesystem: config.LogStoreFilesystem{Dir: config.Path(dir)}}, ""},
		{"new subdirectory", config.LogStore{Type: "filesystem", Filesystem: config.LogStoreFilesystem{Dir: config.Path(filepath.Join(dir, "logs"))}}, ""},
		{"not a directory", config.LogStore{Type: "filesystem", Filesystem: config.LogStoreFilesystem{Dir: config.Path(filepath.Join(file, "logs"))}}, "logStore.filesystem.dir"},
		{"postgres", config.LogStore{Type: "postgres", Filesystem: config.LogStoreFilesystem{Dir: config.Path(filepath.Join(file, "logs"))}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := checkLogStoreDir(c.ls)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("checkLogStoreDir: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("checkLogStoreDir: %v, want an error that names %s", err, c.want)
			}
		})
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "a-file" && e.Name() != "logs" {
			t.Errorf("the check left %s behind", e.Name())
		}
	}
}
