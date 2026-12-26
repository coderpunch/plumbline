package logstore

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

const testJobID = "6f1c2e8a-6d3b-4c55-9a4e-1d2b3c4d5e6f"

// TestKeyLayout checks the key layout of Spec 3.5.3 (EE-097, U-27): the
// claim time in UTC and the job ID as the log context.
func TestKeyLayout(t *testing.T) {
	claimed := time.Date(2026, 11, 28, 11, 30, 0, 0, time.FixedZone("CET", 3600))
	got := Key("coderpunch/h3xinfra", claimed, testJobID)
	want := "coderpunch/h3xinfra/20261128_103000_" + testJobID + ".log"
	if got != want {
		t.Fatalf("Key = %q, want %q", got, want)
	}
	if err := CheckKey(got); err != nil {
		t.Fatal(err)
	}
	if r := ReportKey(got); r != "coderpunch/h3xinfra/20261128_103000_"+testJobID+".report.json" || CheckKey(r) != nil {
		t.Fatalf("ReportKey = %q", r)
	}
	nested := Key("group/sub/project", claimed, testJobID)
	if err := CheckKey(nested); err != nil {
		t.Errorf("nested GitLab group: %v", err)
	}
}

// TestCheckKeyRefuses checks that a key outside the layout of Spec 3.5.3
// is refused, so a key cannot leave the directory of the filesystem store.
func TestCheckKeyRefuses(t *testing.T) {
	file := "20261128_103000_" + testJobID + ".log"
	for _, k := range []string{
		"", file, "org/" + file, "../org/" + file, "org/../" + file, "org/./x/" + file, "/org/repo/" + file,
		"org/re po/" + file, "org/repo/20261128_103000_x.log", "org//repo/" + file, `org\repo/` + file,
	} {
		if err := CheckKey(k); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("CheckKey(%q) = %v", k, err)
		}
	}
}

// TestCopyLimited checks write rule 5 of Spec 3.5.4: a body above the cap
// keeps its first part and reports the cut; the hash is of the kept bytes.
func TestCopyLimited(t *testing.T) {
	cases := []struct {
		body      string
		max       int64
		keep      string
		truncated bool
	}{
		{"hello", 10, "hello", false},
		{"hello", 5, "hello", false},
		{"hello world", 5, "hello", true},
		{"", 5, "", false},
		{"x", 0, "", true},
	}
	for _, c := range cases {
		var dst bytes.Buffer
		n, truncated, sum, err := copyLimited(&dst, strings.NewReader(c.body), c.max)
		if err != nil || dst.String() != c.keep || n != int64(len(c.keep)) || truncated != c.truncated ||
			sum != sha256.Sum256([]byte(c.keep)) {
			t.Errorf("%q max %d: %q %d %v %v", c.body, c.max, dst.String(), n, truncated, err)
		}
	}
	// A body that breaks is an error, also exactly at the limit.
	for _, max := range []int64{4, 5, 10} {
		var dst bytes.Buffer
		r := io.MultiReader(strings.NewReader("hello"), iotest.ErrReader(io.ErrUnexpectedEOF))
		if _, truncated, _, err := copyLimited(&dst, r, max); truncated != (max < 5) || (err == nil) != truncated {
			t.Errorf("a body that breaks after 5 bytes, max %d: truncated %v, %v", max, truncated, err)
		}
	}
}

// TestNewStores checks the store types of Spec 3.5.2: postgres is the
// default; s3 needs logStore.s3.url; filesystem uses the directory.
func TestNewStores(t *testing.T) {
	s, err := NewStores(config.LogStore{}, nil)
	if err != nil || s.Current().Type() != TypePostgres {
		t.Fatalf("default: %v %v", s, err)
	}
	if _, err := NewStores(config.LogStore{Type: TypeS3}, nil); err == nil {
		t.Error("s3 without logStore.s3.url accepted")
	}
	if _, err := NewStores(config.LogStore{Type: "ftp"}, nil); err == nil {
		t.Error("unknown type accepted")
	}
	fs, err := NewStores(config.LogStore{Type: TypeFilesystem, Filesystem: config.LogStoreFilesystem{Dir: "/data/logs/"}}, nil)
	if err != nil || fs.Current().Type() != TypeFilesystem {
		t.Fatal(err)
	}
	key := Key("coderpunch/h3xinfra", time.Date(2026, 11, 28, 10, 30, 0, 0, time.UTC), testJobID)
	loc := fs.Current().Location(key)
	if loc != "/data/logs/coderpunch/h3xinfra/20261128_103000_"+testJobID+".log" {
		t.Errorf("location %q", loc)
	}
	// Spec 3.5.3 (C-12): the Reader gives the full address of the current
	// store for logLocation.
	if got := NewReader(nil, fs, 30).Location(key); got != loc {
		t.Errorf("Reader.Location %q, want %q", got, loc)
	}
	if got := NewReader(nil, s, 30).Location(key); got != key {
		t.Errorf("postgres Reader.Location %q, want the key", got)
	}
	if k, err := fs.KeyOf(TypeFilesystem, loc); err != nil || k != key {
		t.Errorf("KeyOf %q %v", k, err)
	}
	if _, err := fs.KeyOf(TypeFilesystem, "/etc/coderpunch/h3xinfra/20261128_103000_"+testJobID+".log"); err == nil {
		t.Error("KeyOf accepts a location outside the directory")
	}
	if _, err := fs.Get(TypeS3); err == nil {
		t.Error("Get s3 without an s3 store")
	}
	if def := NewFilesystem(""); def.Location("a/b/x") != DefaultFilesystemDir+"/a/b/x" {
		t.Errorf("default dir %q", def.Location("a/b/x"))
	}
}
