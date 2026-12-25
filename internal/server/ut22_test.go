package server

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// serveHTTPS starts a test server with the TLS of ServerHTTPS(c).
func serveHTTPS(t *testing.T, c *config.ServerHTTPSConfig) (*httptest.Server, *HTTPS) {
	t.Helper()
	h, err := ServerHTTPS(c)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	ts.TLS = h.Config
	ts.Config.ErrorLog = quietLog
	ts.StartTLS()
	t.Cleanup(ts.Close)
	return ts, h
}

// handshake dials ts and reads once, so that a refused client certificate
// shows; it returns the negotiated version.
func handshake(ts *httptest.Server, cfg *tls.Config) (uint16, error) {
	cfg.InsecureSkipVerify = true //nolint:gosec // the tests check the server side
	if cfg.ServerName == "" {
		cfg.ServerName = "base.test"
	}
	conn, err := tls.Dial("tcp", ts.Listener.Addr().String(), cfg)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, err := conn.Read(make([]byte, 1)); err != nil && !isTimeout(err) {
		return 0, err
	}
	return conn.ConnectionState().Version, nil
}

// TestUT22Handshake is UT-22 (Spec 13.2) for the server options of Spec
// 11.8.2 at the handshake: the version bounds and the default minimum
// TLSv1.2; requestCert alone takes a client without a certificate and
// verifies a given one (critic C-4); requestCert with rejectUnauthorized
// needs a certificate of the CA; rejectUnauthorized alone has no effect; a
// ca array trusts each of its CAs; a client of a foreign CA is refused.
func TestUT22Handshake(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, _ := writeCert(t, dir, "base", "base.test", time.Now().Add(time.Hour))
	ca1Cert, ca1Key, ca1PEM := writeCert(t, dir, "ca1", "client-1", time.Now().Add(time.Hour))
	ca2Cert, ca2Key, ca2PEM := writeCert(t, dir, "ca2", "client-2", time.Now().Add(time.Hour))
	foreignCert, foreignKey, _ := writeCert(t, dir, "foreign", "foreign", time.Now().Add(time.Hour))
	pair := func(c, k string) tls.Certificate {
		p, err := tls.LoadX509KeyPair(c, k)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	client1, client2, foreign := pair(ca1Cert, ca1Key), pair(ca2Cert, ca2Key), pair(foreignCert, foreignKey)
	base := func(o config.TLSServerOptions) *config.ServerHTTPSConfig {
		o.Cert, o.Key = "file://"+certFile, "file://"+keyFile
		return &config.ServerHTTPSConfig{BaseConfig: &o}
	}

	t.Run("versions", func(t *testing.T) {
		for _, c := range []struct {
			name            string
			o               config.TLSServerOptions
			clientMin, cMax uint16
			want            uint16 // 0: refused
		}{
			{"default min refuses 1.1", config.TLSServerOptions{}, tls.VersionTLS10, tls.VersionTLS11, 0},
			{"default min takes 1.2", config.TLSServerOptions{}, tls.VersionTLS12, tls.VersionTLS12, tls.VersionTLS12},
			{"default max is 1.3", config.TLSServerOptions{}, tls.VersionTLS12, tls.VersionTLS13, tls.VersionTLS13},
			{"min 1.3 refuses 1.2", config.TLSServerOptions{MinVersion: "TLSv1.3"}, tls.VersionTLS12, tls.VersionTLS12, 0},
			{"max 1.2", config.TLSServerOptions{MaxVersion: "TLSv1.2"}, tls.VersionTLS12, tls.VersionTLS13, tls.VersionTLS12},
			{"max 1.2 refuses 1.3 only", config.TLSServerOptions{MaxVersion: "TLSv1.2"}, tls.VersionTLS13, tls.VersionTLS13, 0},
		} {
			ts, _ := serveHTTPS(t, base(c.o))
			v, err := handshake(ts, &tls.Config{MinVersion: c.clientMin, MaxVersion: c.cMax}) //nolint:gosec // old versions on purpose
			switch {
			case c.want == 0 && err == nil:
				t.Errorf("%s: version %x passed", c.name, v)
			case c.want != 0 && (err != nil || v != c.want):
				t.Errorf("%s: version %x, error %v; want %x", c.name, v, err, c.want)
			}
		}
	})

	t.Run("client certificates", func(t *testing.T) {
		for _, c := range []struct {
			name    string
			o       config.TLSServerOptions
			certs   []tls.Certificate
			refused bool
		}{
			{"requestCert alone, no certificate", config.TLSServerOptions{CA: []string{string(ca1PEM)}, RequestCert: true}, nil, false},
			{"requestCert alone, certificate of the CA", config.TLSServerOptions{CA: []string{string(ca1PEM)}, RequestCert: true}, []tls.Certificate{client1}, false},
			{"requestCert alone, foreign certificate", config.TLSServerOptions{CA: []string{string(ca1PEM)}, RequestCert: true}, []tls.Certificate{foreign}, true},
			{"both, no certificate", config.TLSServerOptions{CA: []string{string(ca1PEM)}, RequestCert: true, RejectUnauthorized: true}, nil, true},
			{"both, certificate of the CA", config.TLSServerOptions{CA: []string{string(ca1PEM)}, RequestCert: true, RejectUnauthorized: true}, []tls.Certificate{client1}, false},
			{"both, foreign certificate", config.TLSServerOptions{CA: []string{string(ca1PEM)}, RequestCert: true, RejectUnauthorized: true}, []tls.Certificate{foreign}, true},
			{"ca array, first CA", config.TLSServerOptions{CA: []string{string(ca1PEM), string(ca2PEM)}, RequestCert: true, RejectUnauthorized: true}, []tls.Certificate{client1}, false},
			{"ca array, second CA", config.TLSServerOptions{CA: []string{string(ca1PEM), "file://" + ca2Cert}, RequestCert: true, RejectUnauthorized: true}, []tls.Certificate{client2}, false},
			{"rejectUnauthorized alone has no effect", config.TLSServerOptions{CA: []string{string(ca1PEM)}, RejectUnauthorized: true}, nil, false},
			{"no requestCert, certificate not asked", config.TLSServerOptions{}, []tls.Certificate{foreign}, false},
		} {
			ts, _ := serveHTTPS(t, base(c.o))
			cfg := &tls.Config{}
			if len(c.certs) > 0 {
				// Always send the certificate: a Go client leaves out a
				// certificate that no requested CA issued.
				cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &c.certs[0], nil }
			}
			_, err := handshake(ts, cfg)
			if c.refused != (err != nil) {
				t.Errorf("%s: error %v, refused %v", c.name, err, c.refused)
			}
		}
	})
}

// TestUT22CertificateDoesNotLoad: Spec 11.8.2: "A certificate or key that
// does not load stops the start, and the error names the file. ... if the new
// file does not load, the listener keeps the last good certificate and logs
// the error."
func TestUT22CertificateDoesNotLoad(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile, _ := writeCert(t, dir, "base", "base.test", time.Now().Add(time.Hour))
	otherCert, _, _ := writeCert(t, dir, "other", "other.test", time.Now().Add(time.Hour))
	missing := filepath.Join(dir, "missing.crt")
	for _, c := range []struct {
		name string
		cfg  *config.ServerHTTPSConfig
		want string
	}{
		{"missing cert", &config.ServerHTTPSConfig{BaseConfig: &config.TLSServerOptions{Cert: "file://" + missing, Key: "file://" + keyFile}}, missing},
		{"key of another certificate", &config.ServerHTTPSConfig{SNIConfig: map[string]config.TLSServerOptions{"a.test": {Cert: "file://" + otherCert, Key: "file://" + keyFile}}}, otherCert},
		{"missing ca", &config.ServerHTTPSConfig{BaseConfig: &config.TLSServerOptions{Cert: "file://" + certFile, Key: "file://" + keyFile, CA: []string{"file://" + missing}}}, missing},
	} {
		_, err := ServerHTTPS(c.cfg)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want the file %s", c.name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "PRIVATE KEY") {
			t.Errorf("%s: the error holds key data", c.name)
		}
	}

	// A failed reload keeps the last good certificate and logs the error once.
	live := filepath.Join(dir, "live.crt")
	data, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, data, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := ServerHTTPS(&config.ServerHTTPSConfig{BaseConfig: &config.TLSServerOptions{Cert: "file://" + live, Key: "file://" + keyFile}})
	if err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	h.Sources[0].LogReloadErrors(slog.New(slog.NewJSONHandler(&logs, nil)))
	good, err := h.Sources[0].Certificate(nil)
	if err != nil {
		t.Fatal(err)
	}
	rewrite(t, live, []byte("-----BEGIN CERTIFICATE-----\nbroken\n-----END CERTIFICATE-----\n"))
	waitFor(t, func() bool { return h.Sources[0].Err() != nil || strings.Contains(logs.String(), "last good") })
	time.Sleep(reloadCheckEvery + 100*time.Millisecond)
	_ = h.Sources[0].Err() // a second check of the same error
	got, err := h.Sources[0].Certificate(nil)
	if err != nil || got != good {
		t.Errorf("after a failed reload: %v %v, want the last good certificate", got, err)
	}
	if n := strings.Count(logs.String(), "keeps the last good certificate"); n != 1 || !strings.Contains(logs.String(), live) {
		t.Errorf("%d log lines, want 1 that names %s:\n%s", n, live, logs.String())
	}
	if strings.Contains(logs.String(), "broken") {
		t.Error("the log holds the file data")
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestUT22FileStampInode: Spec 11.8.2: "A role finds a change by the
// modification time, the size and the inode of the file, because a
// Kubernetes Secret changes by a symbolic link swap." A swap of the link to
// a new file with the same size and the same modification time is a change.
func TestUT22FileStampInode(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	link := filepath.Join(dir, "tls.crt")
	when := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, f := range []string{a, b} {
		if err := os.WriteFile(f, []byte(strings.Repeat(filepath.Base(f), 10)), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f, when, when); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	v := pemValue{file: link}
	s1, err := v.stamp()
	if err != nil {
		t.Fatal(err)
	}
	if s1.inode == 0 {
		t.Skip("no inode numbers on this system")
	}
	tmp := link + ".tmp"
	if err := os.Symlink(b, tmp); err != nil {
		t.Fatal(err)
	}
	mustRename(t, tmp, link)
	s2, err := v.stamp()
	if err != nil {
		t.Fatal(err)
	}
	if s1.mod != s2.mod || s1.size != s2.size {
		t.Fatalf("the files differ in time or size: %+v %+v", s1, s2)
	}
	if s1 == s2 {
		t.Error("the link swap is not a change")
	}
}

// TestUT22EndpointOrder: Spec 10.4.2: "https is the first certificate of the
// HTTPS listener, and https-<n> the next ones ...: first the certificate of
// baseConfig, then the certificates of SNIConfig in the byte order of the
// server names." Sources has that order, whatever the map order is.
func TestUT22EndpointOrder(t *testing.T) {
	dir := t.TempDir()
	opts := func(dns string) config.TLSServerOptions {
		c, k, _ := writeCert(t, dir, dns, dns, time.Now().Add(time.Hour))
		return config.TLSServerOptions{Cert: "file://" + c, Key: "file://" + k}
	}
	base := opts("base.test")
	sni := map[string]config.TLSServerOptions{}
	for _, n := range []string{"b.test", "a.test", "C.test", "c.test"} {
		sni[n] = opts(strings.ToLower(n) + "-" + n)
	}
	want := []string{"base.test", "c.test-C.test", "a.test-a.test", "b.test-b.test", "c.test-c.test"}
	for range 5 { // a map has a random order: build it several times
		h, err := ServerHTTPS(&config.ServerHTTPSConfig{BaseConfig: &base, SNIConfig: sni})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range h.Sources {
			c, err := s.Certificate(nil)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, c.Leaf.Subject.CommonName)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("sources %v, want %v", got, want)
		}
	}
}

// TestUT22ClientMTLS: Spec 11.8.3: cert and key give the client certificate
// of mutual TLS through HTTPClient; the client certificate is read again
// when its file changes (Spec 11.8.5 rule 3); a client certificate that does
// not load stops the start and the error names the file.
func TestUT22ClientMTLS(t *testing.T) {
	dir := t.TempDir()
	srvCert, srvKey, srvPEM := writeCert(t, dir, "srv", "127.0.0.1", time.Now().Add(time.Hour))
	c1Cert, c1Key, c1PEM := writeCert(t, dir, "c1", "client-1", time.Now().Add(time.Hour))
	c2Cert, c2Key, c2PEM := writeCert(t, dir, "c2", "client-2", time.Now().Add(2*time.Hour))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(c1PEM)
	pool.AppendCertsFromPEM(c2PEM)
	sc, err := tls.LoadX509KeyPair(srvCert, srvKey)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan string, 16)
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen <- r.TLS.PeerCertificates[0].Subject.CommonName
	}))
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{sc}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	ts.Config.SetKeepAlivesEnabled(false)
	ts.Config.ErrorLog = quietLog
	ts.StartTLS()
	t.Cleanup(ts.Close)

	certFile, keyFile := filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key")
	for from, to := range map[string]string{c1Cert: certFile, c1Key: keyFile} {
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.ClientHTTPSConfig{CA: []string{string(srvPEM)}, ReplaceSystemCAs: true, Cert: "file://" + certFile, Key: "file://" + keyFile}
	c, err := HTTPClient(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	get := func() (string, error) {
		resp, err := c.Get(ts.URL)
		if err != nil {
			return "", err
		}
		_ = resp.Body.Close()
		return <-seen, nil
	}
	if cn, err := get(); err != nil || cn != "client-1" {
		t.Fatalf("mTLS: %q %v", cn, err)
	}
	noCert, err := HTTPClient(&config.ClientHTTPSConfig{CA: []string{string(srvPEM)}, ReplaceSystemCAs: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := noCert.Get(ts.URL); err == nil {
		_ = resp.Body.Close()
		t.Error("a client without a certificate passed")
	}
	k2, err := os.ReadFile(c2Key)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := os.ReadFile(c2Cert)
	if err != nil {
		t.Fatal(err)
	}
	rewrite(t, keyFile, k2)
	rewrite(t, certFile, c2)
	waitFor(t, func() bool { cn, err := get(); return err == nil && cn == "client-2" })

	src, err := ClientCertSource(cfg)
	if err != nil || src == nil || src.NotAfter().IsZero() {
		t.Errorf("ClientCertSource: %v %v", src, err)
	}
	if src, err := ClientCertSource(&config.ClientHTTPSConfig{}); src != nil || err != nil {
		t.Errorf("without cert: %v %v", src, err)
	}
	missing := filepath.Join(dir, "missing.crt")
	if _, err := HTTPClient(&config.ClientHTTPSConfig{Cert: "file://" + missing, Key: "file://" + keyFile}, nil); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("missing client certificate: %v", err)
	}
}

// ut22ChildEnv marks the child process of TestUT22ClientSystemRoots.
const ut22ChildEnv = "UT22_SYSTEM_ROOTS_DIR"

// TestUT22ClientSystemRoots: Spec 11.8.3 (FR-OPS-015): "Plumbline adds these
// CAs to the system roots"; replaceSystemCAs: true keeps only ca. The system
// roots are read once for each process, so the test runs in a child process
// whose SSL_CERT_FILE holds a "system" CA.
func TestUT22ClientSystemRoots(t *testing.T) {
	if dir := os.Getenv(ut22ChildEnv); dir != "" {
		ut22SystemRootsChild(t, dir)
		return
	}
	dir := t.TempDir()
	_, _, sysPEM := writeCert(t, dir, "system", "127.0.0.1", time.Now().Add(time.Hour))
	_, _, _ = writeCert(t, dir, "extra", "127.0.0.1", time.Now().Add(time.Hour))
	if err := os.WriteFile(filepath.Join(dir, "bundle.pem"), sysPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestUT22ClientSystemRoots$", "-test.v")
	cmd.Env = append(os.Environ(), ut22ChildEnv+"="+dir, "SSL_CERT_FILE="+filepath.Join(dir, "bundle.pem"), "SSL_CERT_DIR="+dir+"/none")
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("--- PASS: TestUT22ClientSystemRoots")) {
		t.Fatalf("child: %v\n%s", err, out)
	}
}

func ut22SystemRootsChild(t *testing.T, dir string) {
	server := func(name string) *httptest.Server {
		c, err := tls.LoadX509KeyPair(filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key"))
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		ts.TLS = &tls.Config{Certificates: []tls.Certificate{c}}
		ts.Config.ErrorLog = quietLog
		ts.StartTLS()
		t.Cleanup(ts.Close)
		return ts
	}
	sys, extra := server("system"), server("extra")
	extraCA := "file://" + filepath.Join(dir, "extra.crt")
	get := func(c *http.Client, ts *httptest.Server) error {
		resp, err := c.Get(ts.URL)
		if err != nil {
			return err
		}
		return errors.Join(resp.Body.Close())
	}
	for _, c := range []struct {
		name       string
		cfg        *config.ClientHTTPSConfig
		sys, extra bool
	}{
		{"no options", nil, true, false},
		{"ca added", &config.ClientHTTPSConfig{CA: []string{extraCA}}, true, true},
		{"replaceSystemCAs", &config.ClientHTTPSConfig{CA: []string{extraCA}, ReplaceSystemCAs: true}, false, true},
	} {
		client, err := HTTPClient(c.cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := get(client, sys); (err == nil) != c.sys {
			t.Errorf("%s: system CA server: %v, want ok=%v", c.name, err, c.sys)
		}
		if err := get(client, extra); (err == nil) != c.extra {
			t.Errorf("%s: ca server: %v, want ok=%v", c.name, err, c.extra)
		}
	}
}
