package lifecycle

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// TestPodLogsWindow (Spec 5.11.1 "Memory"): the API server sends at most the
// window of a log stream while the capture does not read. The window is that
// of the log client alone: another client of the same configuration keeps
// the window of net/http.
func TestPodLogsWindow(t *testing.T) {
	var sent atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("the log client uses %s, want HTTP/2", r.Proto)
		}
		block := make([]byte, 16<<10)
		for r.Context().Err() == nil && sent.Load() < 8<<20 {
			if _, err := w.Write(block); err != nil {
				return
			}
			sent.Add(int64(len(block)))
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	// As rest.InClusterConfig: the CA comes from a file, which client-go reads again.
	rc := &rest.Config{Host: srv.URL, TLSClientConfig: rest.TLSClientConfig{CAFile: ca}}
	unread := func(logs LogSource) int64 {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sent.Store(0)
		body, err := logs.Follow(ctx, "plumbline-jobs", "plumbline-job-a", time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = body.Close() }()
		for last := int64(-1); last != sent.Load(); time.Sleep(300 * time.Millisecond) {
			last = sent.Load()
		}
		return sent.Load()
	}

	logs, err := NewPodLogs(rc)
	if err != nil {
		t.Fatal(err)
	}
	if n := unread(logs); n < 128<<10 || n > 384<<10 {
		t.Errorf("the server sent %d bytes that nobody reads, want about 256 KiB", n)
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	if n := unread(PodLogs{Client: client}); n < 2<<20 {
		t.Errorf("the server sent %d bytes to the other client; want the window of net/http", n)
	}
}
