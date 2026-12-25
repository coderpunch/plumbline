package scan

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/pkgindex"
)

// TestExportURL is Spec 4.11.3 step 2: the export comes from the mirror
// path /m/ of depot-http, never from the OSV host direct.
func TestExportURL(t *testing.T) {
	cases := map[[2]string]string{
		{"https://depot-http:8443", "npm"}:       "https://depot-http:8443/m/osv-vulnerabilities.storage.googleapis.com/npm/all.zip",
		{"https://depot-http:8443/", "PyPI"}:     "https://depot-http:8443/m/osv-vulnerabilities.storage.googleapis.com/PyPI/all.zip",
		{"https://d.example:8443/", "crates.io"}: "https://d.example:8443/m/osv-vulnerabilities.storage.googleapis.com/crates.io/all.zip",
		{"https://d.example:8443", "Go"}:         "https://d.example:8443/m/osv-vulnerabilities.storage.googleapis.com/Go/all.zip",
		{"https://d.example:8443", "a b/c"}:      "https://d.example:8443/m/osv-vulnerabilities.storage.googleapis.com/a%20b%2Fc/all.zip",
	}
	for in, want := range cases {
		if got := ExportURL(in[0], in[1]); got != want {
			t.Errorf("ExportURL(%q, %q) = %s, want %s", in[0], in[1], got, want)
		}
	}
}

// TestHTTPFetcher: Spec 4.11.3: a 200 gives the body and its
// Content-Length; another status of depot-http fails the task (the runner
// retries, Spec 4.10.3).
func TestHTTPFetcher(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		if strings.Contains(r.URL.Path, "/PyPI/") {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "zipdata")
	}))
	defer srv.Close()
	f := HTTPFetcher{Client: srv.Client(), BaseURL: srv.URL}
	body, n, err := f.Fetch(context.Background(), "npm")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(body)
	_ = body.Close()
	if string(b) != "zipdata" || n != 7 {
		t.Errorf("body %q, length %d", b, n)
	}
	if _, _, err := f.Fetch(context.Background(), "PyPI"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("a 403 must fail with the status: %v", err)
	}
	if len(paths) != 2 || paths[0] != "/m/osv-vulnerabilities.storage.googleapis.com/npm/all.zip" {
		t.Errorf("paths %v", paths)
	}
	if _, _, err := (HTTPFetcher{Client: srv.Client(), BaseURL: "http://127.0.0.1:1"}).Fetch(context.Background(), "npm"); err == nil {
		t.Error("a connection error must fail")
	}
}

// TestCut: Spec 4.11.3 "Fields of the enqueue": trigger_ref is cut to the
// limit, at a rune boundary.
func TestCut(t *testing.T) {
	if cut("GHSA-1", 256) != "GHSA-1" || cut("abcdef", 3) != "abc" || cut("aé", 2) != "a" {
		t.Error("cut")
	}
}

// TestNewNeedsDependencies: the handler refuses a missing dependency.
func TestNewNeedsDependencies(t *testing.T) {
	if _, err := New(Options{Config: config.Defaults(), Store: pkgindex.New()}); err == nil {
		t.Error("New without a pool must fail")
	}
}
