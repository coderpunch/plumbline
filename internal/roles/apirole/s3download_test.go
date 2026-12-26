package apirole

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// TestS3DownloadMemory checks Spec 3.5.5: with an S3 endpoint that speaks
// HTTP/2, plumbline-api receives only a small part of a log before the
// client of the download reads it, so an open download holds less than
// 4 MiB. The test uses the transport that the role builds.
func TestS3DownloadMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	var sent atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("the request uses %s", r.Proto)
		}
		w.Header().Set("ETag", `"0"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", "67108864")
		buf := make([]byte, 16<<10)
		for sent.Load() < 64<<20 {
			n, err := w.Write(buf)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()

	cfg := config.Defaults()
	cfg.LogStore.S3 = config.LogStoreS3{URL: "s3://logs/debug", Endpoint: config.URL(srv.URL), ForcePathStyle: true}
	cfg.Secrets.S3AccessKeyID, cfg.Secrets.S3SecretAccessKey = config.NewSecret("id"), config.NewSecret("secret")
	cfg.Process.ClientHTTPS = &config.ClientHTTPSConfig{CA: []string{
		string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))}}
	pool, err := pgxpool.New(t.Context(), "postgres://plumbline@127.0.0.1:1/plumbline?connect_timeout=1&sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	api, err := BuildAPI(APIOptions{Config: cfg, Pool: pool})
	if err != nil {
		t.Fatal(err)
	}

	base := logstoretest.LiveHeap()
	body, err := api.Stores.S3().Open(context.Background(), 0,
		"coderpunch/plumbline/20261128_103001_0193f0f0-1111-7222-8333-444455556666.log")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if _, err := io.ReadFull(body, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	// The server sends until the window of the stream is full.
	for last := int64(-1); last != sent.Load(); time.Sleep(200 * time.Millisecond) {
		last = sent.Load()
	}
	held := logstoretest.LiveHeap() - base
	t.Logf("the server sent %d KiB, an open download holds %d KiB (with the server of the test)", sent.Load()>>10, held>>10)
	if sent.Load() > 2<<20 || held > 4<<20 {
		t.Errorf("a client that does not read lets the server send %d bytes and holds %d bytes", sent.Load(), held)
	}
	if n, err := io.Copy(io.Discard, body); err != nil || n != 64<<20-1 {
		t.Errorf("the rest: %d bytes, %v", n, err)
	}
}
