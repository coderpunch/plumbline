package server

import (
	"crypto/tls"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestServerCAReload: Spec 11.8.5 rule 3: the Go roles read a certificate
// file again when it changes, without a restart. The client CA (ca) of the
// HTTPS listener with requestCert and rejectUnauthorized is a TLS file too:
// after a CA change, a client of the new CA passes and a client of the old
// CA is refused.
func TestServerCAReload(t *testing.T) {
	dir := t.TempDir()
	srvCert, srvKey, _ := writeCert(t, dir, "srv", "api.test", time.Now().Add(time.Hour))
	c1Cert, c1Key, c1PEM := writeCert(t, dir, "c1", "client1", time.Now().Add(time.Hour))
	c2Cert, c2Key, c2PEM := writeCert(t, dir, "c2", "client2", time.Now().Add(time.Hour))
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, c1PEM, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := ServerHTTPS(&config.ServerHTTPSConfig{BaseConfig: &config.TLSServerOptions{
		Cert: "file://" + srvCert, Key: "file://" + srvKey, CA: "file://" + caFile, RequestCert: true, RejectUnauthorized: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ts.TLS = h.Config
	ts.Config.ErrorLog = quietLog
	ts.StartTLS()
	t.Cleanup(ts.Close)

	get := func(certFile, keyFile string) error {
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			t.Fatal(err)
		}
		c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, Certificates: []tls.Certificate{cert}, //nolint:gosec // the test checks the server side
		}}}
		defer c.CloseIdleConnections()
		resp, err := c.Get(ts.URL)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		return nil
	}
	if err := get(c1Cert, c1Key); err != nil {
		t.Fatalf("a client of the first CA: %v", err)
	}
	if err := get(c2Cert, c2Key); err == nil {
		t.Fatal("a client of another CA passed")
	}
	rewrite(t, caFile, c2PEM)
	waitFor(t, func() bool { return get(c2Cert, c2Key) == nil })
	if err := get(c1Cert, c1Key); err == nil {
		t.Error("a client of the old CA passed after the CA change")
	}
}

// TestClientCAReload: Spec 11.8.5 rule 3 for the outbound ca of
// ClientHttpsOptions (Spec 11.8.3): after a change of the ca file, the
// client trusts the new roots without a restart, and verification stays on
// (EE-235).
func TestClientCAReload(t *testing.T) {
	dir := t.TempDir()
	s1Cert, s1Key, s1PEM := writeCert(t, dir, "s1", "127.0.0.1", time.Now().Add(time.Hour))
	s2Cert, s2Key, s2PEM := writeCert(t, dir, "s2", "127.0.0.1", time.Now().Add(time.Hour))
	load := func(c, k string) *tls.Certificate {
		cert, err := tls.LoadX509KeyPair(c, k)
		if err != nil {
			t.Fatal(err)
		}
		return &cert
	}
	var served atomic.Pointer[tls.Certificate]
	served.Store(load(s1Cert, s1Key))
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	// GetConfigForClient, because httptest adds its own certificate for
	// clients without SNI.
	ts.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		return &tls.Config{Certificates: []tls.Certificate{*served.Load()}}, nil
	}}
	ts.Config.SetKeepAlivesEnabled(false) // a new handshake for each request
	ts.Config.ErrorLog = quietLog
	ts.StartTLS()
	t.Cleanup(ts.Close)

	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, s1PEM, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := HTTPClient(&config.ClientHTTPSConfig{CA: "file://" + caFile, ReplaceSystemCAs: true})
	if err != nil {
		t.Fatal(err)
	}
	get := func() error {
		resp, err := c.Get(ts.URL)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		return nil
	}
	if err := get(); err != nil {
		t.Fatalf("the server of the first CA: %v", err)
	}
	served.Store(load(s2Cert, s2Key))
	if err := get(); err == nil {
		t.Fatal("a server of an unknown CA passed: verification is off")
	}
	rewrite(t, caFile, s2PEM)
	waitFor(t, func() bool { return get() == nil })
	served.Store(load(s1Cert, s1Key))
	if err := get(); err == nil {
		t.Error("a server of the old CA passed after the CA change")
	}
	if rt, ok := c.Transport.(*reloadTransport); !ok || rt.transport().TLSClientConfig.InsecureSkipVerify {
		t.Error("verification is off")
	}
}

// quietLog drops the handshake errors that the tests cause on purpose.
var quietLog = log.New(io.Discard, "", 0)

// rewrite replaces the file the way a Secret volume does (a rename), with a
// new modification time.
func rewrite(t *testing.T, path string, data []byte) {
	t.Helper()
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(tmp, later, later); err != nil {
		t.Fatal(err)
	}
	mustRename(t, tmp, path)
}
