package apirole

import (
	"crypto/tls"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore/logstoretest"
)

// TestS3DownloadMemory checks Spec 3.5.5: plumbline-api receives only a
// small part of a log before the client of the download reads it, so an open
// download holds less than 4 MiB. Over HTTP/1.1 these bytes are in the
// receive buffer of the connection. Without a fixed size this buffer grows
// while the client reads fast, so the client reads the first 32 MiB and then
// stops. The test uses the transport that the role builds.
func TestS3DownloadMemory(t *testing.T) {
	if !logstoretest.ExactHeap(t) {
		return
	}
	const size, read = 64 << 20, 32 << 20
	for _, c := range []struct {
		proto string
		waits int64 // the most bytes that wait for the client
	}{
		{"HTTP/2.0", 1<<20 + 64<<10},
		{"HTTP/1.1", 2<<20 + 256<<10}, // the kernel doubles the size of the buffer
	} {
		t.Run(c.proto, func(t *testing.T) {
			var sent atomic.Int64
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Proto != c.proto {
					t.Errorf("the request uses %s", r.Proto)
				}
				w.Header().Set("ETag", `"0"`)
				w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
				w.Header().Set("Content-Length", strconv.Itoa(size))
				buf := make([]byte, 16<<10)
				for sent.Load() < size {
					n, err := w.Write(buf)
					sent.Add(int64(n))
					if err != nil {
						return
					}
				}
			}))
			srv.EnableHTTP2 = c.proto == "HTTP/2.0"
			srv.Config.ConnState = func(conn net.Conn, s http.ConnState) {
				if s == http.StateNew { // almost no byte waits on the side of the server
					_ = conn.(*tls.Conn).NetConn().(*net.TCPConn).SetWriteBuffer(16 << 10)
				}
			}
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
			var conn net.Conn
			body, err := api.Stores.S3().Open(httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
				GotConn: func(i httptrace.GotConnInfo) { conn = i.Conn },
			}), 0, "coderpunch/plumbline/20261128_103001_0193f0f0-1111-7222-8333-444455556666.log")
			if err != nil {
				t.Fatal(err)
			}
			defer body.Close()
			if n, err := io.CopyN(io.Discard, body, read); err != nil {
				t.Fatal(n, err)
			}
			// The server sends until the window or the buffer is full.
			for last := int64(-1); last != sent.Load(); time.Sleep(200 * time.Millisecond) {
				last = sent.Load()
			}
			waits, held := sent.Load()-read, logstoretest.LiveHeap()-base
			t.Logf("%d KiB wait for the client, an open download holds %d KiB (with the server of the test)", waits>>10, held>>10)
			if waits > c.waits || held > 2<<20 {
				t.Errorf("%d bytes wait for a client that does not read, and the download holds %d bytes", waits, held)
			}
			checkS3Buffers(t, conn)
			if n, err := io.Copy(io.Discard, body); err != nil || n != size-read {
				t.Errorf("the rest: %d bytes, %v", n, err)
			}
		})
	}
}

// checkS3Buffers checks the socket buffers of an S3 connection: 1 MiB to
// receive (Spec 3.5.5) and 256 KiB to send (Spec 3.5.4). The kernel takes at
// most its own limit and gives the double value back (socket(7)).
func checkS3Buffers(t *testing.T, conn net.Conn) {
	t.Helper()
	raw, err := conn.(*tls.Conn).NetConn().(syscall.Conn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []struct {
		limit     string
		opt, want int
	}{
		{"/proc/sys/net/core/rmem_max", syscall.SO_RCVBUF, 1 << 20},
		{"/proc/sys/net/core/wmem_max", syscall.SO_SNDBUF, 256 << 10},
	} {
		text, err := os.ReadFile(b.limit)
		if err != nil {
			t.Fatal(err)
		}
		limit, err := strconv.Atoi(strings.TrimSpace(string(text)))
		if err != nil {
			t.Fatal(err)
		}
		want := 2 * min(b.want, limit)
		if err := raw.Control(func(fd uintptr) {
			if n, err := syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, b.opt); err != nil || n != want {
				t.Errorf("a buffer of an S3 connection has %d bytes (%v), want %d (%s: %d)", n, err, want, b.limit, limit)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
}
