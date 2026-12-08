package server

import (
	"crypto/tls"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
		Cert: "file://" + srvCert, Key: "file://" + srvKey, CA: []string{"file://" + caFile}, RequestCert: true, RejectUnauthorized: true,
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
	c, err := HTTPClient(&config.ClientHTTPSConfig{CA: []string{"file://" + caFile}, ReplaceSystemCAs: true}, nil)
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

// caLogLine is the text of the log line of a failed CA reload.
const caLogLine = "keeps the last good CA pool"

// TestServerCAReloadErrorLogged: Spec 11.8.2 ("if the new file does not
// load, the listener keeps the last good certificate and logs the error")
// for the client CA (ca) of the HTTPS listener: a ca file that changes to
// content without a certificate keeps the old pool, so clients of the old
// CA still pass, and the role logs the error at level error once, with the
// file name and without the file data. A good file clears it: the next
// failure is logged again.
func TestServerCAReloadErrorLogged(t *testing.T) {
	dir := t.TempDir()
	srvCert, srvKey, _ := writeCert(t, dir, "srv", "api.test", time.Now().Add(time.Hour))
	c1Cert, c1Key, c1PEM := writeCert(t, dir, "c1", "client1", time.Now().Add(time.Hour))
	c2Cert, c2Key, c2PEM := writeCert(t, dir, "c2", "client2", time.Now().Add(time.Hour))
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, c1PEM, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := ServerHTTPS(&config.ServerHTTPSConfig{BaseConfig: &config.TLSServerOptions{
		Cert: "file://" + srvCert, Key: "file://" + srvKey, CA: []string{"file://" + caFile}, RequestCert: true, RejectUnauthorized: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	h.LogReloadErrors(slog.New(slog.NewJSONHandler(&logs, nil)))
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

	const broken = "-----BEGIN CERTIFICATE-----\nbroken\n-----END CERTIFICATE-----\n"
	rewrite(t, caFile, []byte(broken))
	waitFor(t, func() bool { _ = get(c1Cert, c1Key); return strings.Contains(logs.String(), caLogLine) })
	time.Sleep(reloadCheckEvery + 100*time.Millisecond)
	if err := get(c1Cert, c1Key); err != nil { // a second check of the same error
		t.Errorf("a client of the old CA after a failed reload: %v, want the last good pool", err)
	}
	checkCALog(t, logs.String(), caFile, 1)

	// A good file clears the error; the next failure is logged again.
	rewrite(t, caFile, c2PEM)
	waitFor(t, func() bool { return get(c2Cert, c2Key) == nil })
	rewrite(t, caFile, []byte(broken+"\n"))
	waitFor(t, func() bool { _ = get(c2Cert, c2Key); return strings.Count(logs.String(), caLogLine) == 2 })
	checkCALog(t, logs.String(), caFile, 2)
}

// TestClientCAReloadErrorLogged: Spec 11.8.2 and Spec 11.8.3 for the ca of
// the client HTTPS options: a ca file that no longer loads keeps the last
// good roots, and the role logs the error once, with the file name.
func TestClientCAReloadErrorLogged(t *testing.T) {
	dir := t.TempDir()
	sCert, sKey, sPEM := writeCert(t, dir, "s1", "127.0.0.1", time.Now().Add(time.Hour))
	cert, err := tls.LoadX509KeyPair(sCert, sKey)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ts.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		return &tls.Config{Certificates: []tls.Certificate{cert}}, nil
	}}
	ts.Config.SetKeepAlivesEnabled(false)
	ts.Config.ErrorLog = quietLog
	ts.StartTLS()
	t.Cleanup(ts.Close)
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, sPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	c, err := HTTPClient(&config.ClientHTTPSConfig{CA: []string{"file://" + caFile}, ReplaceSystemCAs: true},
		slog.New(slog.NewJSONHandler(&logs, nil)))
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
		t.Fatalf("the server of the CA: %v", err)
	}
	rewrite(t, caFile, []byte("not a certificate\n"))
	waitFor(t, func() bool { _ = get(); return strings.Contains(logs.String(), caLogLine) })
	time.Sleep(reloadCheckEvery + 100*time.Millisecond)
	if err := get(); err != nil {
		t.Errorf("after a failed reload: %v, want the last good roots", err)
	}
	checkCALog(t, logs.String(), caFile, 1)
}

// checkCALog checks n log lines of a failed CA reload at level error that
// name file and hold no file data.
func checkCALog(t *testing.T, logs, file string, n int) {
	t.Helper()
	if got := strings.Count(logs, caLogLine); got != n || !strings.Contains(logs, file) || !strings.Contains(logs, `"level":"ERROR"`) {
		t.Errorf("%d log lines, want %d at level error that name %s:\n%s", got, n, file, logs)
	}
	if strings.Contains(logs, "broken") || strings.Contains(logs, "not a certificate") {
		t.Error("the log holds the file data")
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
