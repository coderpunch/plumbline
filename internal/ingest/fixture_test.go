package ingest

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/andybalholm/brotli"
)

// generatedDir holds the generated fixtures of Spec 13.1.3 ("Recorded
// reports and repository caches"): a dry run writes no repository cache, so
// until the owner records a normal run, the repository cache fixture is a
// generated file in the envelope of the pinned CLI, with a file SOURCE that
// tells how it was made (design decision, ADR-037).
const generatedDir = "../conformance/cli/testdata/45.3.2/generated"

// fixtureRepo is the repository name of the CT-07 recordings.
const fixtureRepo = "coderpunch/plumbline-sandbox-ct07"

var updateFixtures = flag.Bool("update-fixtures", false, "write the generated fixtures of Spec 13.1.3 again")

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(generatedDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// generateCache builds the CLI envelope of the local repository cache
// (renovate/lib/util/cache/repository/impl/base.ts:L80-L101) from a payload
// JSON file: the payload is JSON.stringify of the data (compact, in the
// order of the file), Brotli (renovate/lib/util/compress.ts:L8-L32, text
// mode, quality 8), then Base64; hash is the SHA-256 of the payload JSON.
func generateCache(t *testing.T, payloadFile []byte) []byte {
	t.Helper()
	var compact bytes.Buffer
	if err := json.Compact(&compact, payloadFile); err != nil {
		t.Fatal(err)
	}
	var z bytes.Buffer
	w := brotli.NewWriterOptions(&z, brotli.WriterOptions{Quality: 8})
	if _, err := w.Write(compact.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(compact.Bytes())
	env := struct {
		Revision    int    `json:"revision"`
		Repository  string `json:"repository"`
		Fingerprint string `json:"fingerprint"`
		Payload     string `json:"payload"`
		Hash        string `json:"hash"`
	}{13, fixtureRepo, "generated", base64.StdEncoding.EncodeToString(z.Bytes()), hex.EncodeToString(sum[:])}
	out, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

var sourceSumRe = regexp.MustCompile(`(?m)^([0-9a-f]{64})  (\S+)$`)

// TestGeneratedFixtures is the generator test of Spec 13.1.3: repo-cache.json
// is the envelope that generateCache makes from repo-cache-payload.json, and
// SOURCE holds the SHA-256 of each generated file. Run it with
// -update-fixtures to write repo-cache.json again after a change of the
// payload, then put the new sums into SOURCE.
func TestGeneratedFixtures(t *testing.T) {
	want := generateCache(t, readFixture(t, "repo-cache-payload.json"))
	path := filepath.Join(generatedDir, "repo-cache.json")
	if *updateFixtures {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := readFixture(t, "repo-cache.json"); !bytes.Equal(got, want) {
		t.Fatalf("repo-cache.json is not the envelope of repo-cache-payload.json; run go test -run TestGeneratedFixtures -update-fixtures")
	}
	sums := sourceSumRe.FindAllStringSubmatch(string(readFixture(t, "SOURCE")), -1)
	seen := map[string]bool{}
	for _, m := range sums {
		sum := sha256.Sum256(readFixture(t, m[2]))
		if hex.EncodeToString(sum[:]) != m[1] {
			t.Errorf("SOURCE: the SHA-256 of %s differs", m[2])
		}
		seen[m[2]] = true
	}
	for _, f := range []string{"report.json", "log.ndjson", "repo-cache-payload.json", "repo-cache.json"} {
		if !seen[f] {
			t.Errorf("SOURCE has no SHA-256 of %s", f)
		}
	}
	// The generated envelope passes the decode of Spec 7.6 step 1.
	if _, err := DecodeEnvelope(want, fixtureRepo); err != nil {
		t.Errorf("the generated cache does not decode: %v", err)
	}
}
