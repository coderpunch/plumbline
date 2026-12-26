package server

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// The header of an answer has a limit in every outbound client (Spec 7.1
// "Connection limits"): with HTTP/1.1, with HTTP/2, and also after a CA file
// changed and the client built a new transport.
func TestClientAnswerHeaderLimit(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, certPEM := writeCert(t, dir, "srv", "127.0.0.1", time.Now().Add(time.Hour))
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, h2 := range []bool{false, true} {
		ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := 48 << 10
			if r.URL.Path == "/large" {
				n = MaxResponseHeaderBytes + 8<<10
			}
			w.Header().Set("X-Fill", strings.Repeat("a", n))
			_, _ = io.WriteString(w, r.Proto)
		}))
		ts.EnableHTTP2 = h2
		ts.Config.ErrorLog = quietLog
		ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
		ts.StartTLS()
		defer ts.Close()

		caFile := filepath.Join(dir, "ca.crt")
		if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, ca := range []string{string(certPEM), "file://" + caFile} {
			c, err := HTTPClient(&config.ClientHTTPSConfig{CA: []string{ca}, ReplaceSystemCAs: true}, nil)
			if err != nil {
				t.Fatal(err)
			}
			check := func(when string) {
				t.Helper()
				resp, err := c.Get(ts.URL + "/fits")
				if err != nil {
					t.Fatalf("h2=%v %s: a header of 48 KiB: %v", h2, when, err)
				}
				proto, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if want := map[bool]string{false: "HTTP/1.1", true: "HTTP/2.0"}[h2]; string(proto) != want {
					t.Fatalf("h2=%v %s: the server saw %s", h2, when, proto)
				}
				if resp, err := c.Get(ts.URL + "/large"); err == nil {
					_ = resp.Body.Close()
					t.Errorf("h2=%v %s: an answer with a header above %d bytes passed", h2, when, MaxResponseHeaderBytes)
				}
			}
			check("at the start")
			if rt, ok := c.Transport.(*reloadTransport); ok {
				before := rt.transport()
				rewrite(t, caFile, append([]byte("# a new version of the file\n"), certPEM...))
				waitFor(t, func() bool { return rt.transport() != before })
				check("after the change of the CA file")
			}
		}
	}
}
