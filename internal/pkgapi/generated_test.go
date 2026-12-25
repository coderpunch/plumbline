package pkgapi

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Spec 11.10.3 (M5 Q-2): each generated .go file starts with the source
// notice that names its file of third_party/mend/, the commit, the Mend
// copyright line, MIT and THIRD_PARTY_NOTICES.md; the generator line follows
// the block, so Go still recognises the file as generated.
func TestGeneratedFilesKeepSourceNotice(t *testing.T) {
	generated := regexp.MustCompile(`(?m)^// Code generated .* DO NOT EDIT\.$`)
	for dir, sdl := range map[string]string{"packagesgql": "packages.graphql", "repositorygql": "repository-packages.graphql"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no generated file (%v)", dir, err)
		}
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			src := string(b)
			head, rest, ok := strings.Cut(src, "// End of the source notice.\n\n")
			if !ok || !strings.HasPrefix(src, "// Source notice (Spec 11.10.3)") {
				t.Errorf("%s: does not start with the source notice", f)
				continue
			}
			for _, want := range []string{"third_party/mend/" + sdl + ",", "e0b0aba1cf7c", "Copyright 2020 Mend Ltd", "MIT", "THIRD_PARTY_NOTICES.md"} {
				if !strings.Contains(head, want) {
					t.Errorf("%s: notice lacks %q", f, want)
				}
			}
			if !strings.HasPrefix(rest, "// Code generated ") || !generated.MatchString(rest[:strings.Index(rest, "\npackage ")]) {
				t.Errorf("%s: the generator line does not follow the notice", f)
			}
			if strings.Count(src, "// Source notice (Spec 11.10.3)") != 1 {
				t.Errorf("%s: more than one notice", f)
			}
		}
	}
}
