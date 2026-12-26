package scan

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/pkgindex"
	"github.com/coderpunch/plumbline/internal/queue"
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

// stubQueue is an Enqueuer that New only stores.
type stubQueue struct{}

func (stubQueue) Enqueue(context.Context, pgx.Tx, queue.EnqueueRequest) (queue.EnqueueResult, error) {
	return queue.EnqueueResult{}, nil
}

// TestLockRuleValues is Spec 4.11.3 step 6: "Each repository is marked and
// enqueued in its own short transaction with `lock_timeout` 2 s; a lock
// timeout is retried with backoff, then the ecosystem fails". The release
// values are checked against the spec, and New must copy them into the
// handler: TestScanRowLock shortens the handler fields, so it cannot pin
// the production values.
func TestLockRuleValues(t *testing.T) {
	if LockTimeout != 2*time.Second {
		t.Errorf("LockTimeout = %s, want the 2 s of Spec 4.11.3 step 6", LockTimeout)
	}
	if LockAttempts < 2 {
		t.Errorf("LockAttempts = %d: a lock timeout must be retried, so at least 2 tries", LockAttempts)
	}
	if LockBackoff <= 0 {
		t.Errorf("LockBackoff = %s: the retry needs a backoff", LockBackoff)
	}
	h, err := New(Options{Pool: new(pgxpool.Pool), Queue: stubQueue{}, Config: config.Defaults(),
		Fetch: HTTPFetcher{}, Store: pkgindex.New()})
	if err != nil {
		t.Fatal(err)
	}
	if h.lockTimeout != 2*time.Second || h.lockAttempts != LockAttempts || h.lockBackoff != LockBackoff {
		t.Errorf("handler lock values %s, %d tries, backoff %s; want 2s, %d tries, backoff %s",
			h.lockTimeout, h.lockAttempts, h.lockBackoff, LockAttempts, LockBackoff)
	}
}
