package rolebase

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/server"
)

// testCert writes a self-signed certificate for 127.0.0.1 with the common
// name cn into dir/<name>.crt and dir/<name>.key.
func testCert(t *testing.T, dir, name, cn string, notAfter time.Time) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, DNSNames: []string{cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

// httpsProcess starts a process with the configuration cfg and the public
// listeners of ListenPublic over a handler with the probes. It returns the
// bound addresses by listener name.
//
// The role is depot-http, because it needs no database; ListenPublic and
// HTTPS are the same code for plumbline-webhook and plumbline-api.
func httpsProcess(t *testing.T, cfg *config.Config) (*Process, map[string]string, error) {
	t.Helper()
	cfg.Process.Role = config.RoleDepotHTTP
	var mu sync.Mutex
	addrs := map[string]string{}
	d := &Deps{
		Config: cfg, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Version: "1.0.0-test",
		Addr: func(string, int) string { return "127.0.0.1:0" },
		OnListen: func(name string, a net.Addr) {
			mu.Lock()
			defer mu.Unlock()
			addrs[name] = a.String()
		},
	}
	p, err := Start(d, config.RoleDepotHTTP, 1)
	if err != nil {
		return nil, nil, err
	}
	t.Cleanup(func() { p.Shutdown(); p.Close() })
	// Only the two roles with public listeners have limits for them (Spec 7.1).
	p.Role = config.RoleWebhook
	p.Group.LimitConns(p.Role, func(string, string) {})
	p.SetReadyCheck(func(context.Context) (int, string) { return http.StatusOK, "ready" })
	mux := http.NewServeMux()
	p.Probes.Register(mux, false)
	mux.HandleFunc("GET /hello", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") })
	if err := p.ListenPublic(mux, nil); err != nil {
		return p, addrs, err
	}
	if err := p.ListenMetrics(true); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	out := map[string]string{}
	for k, v := range addrs {
		out[k] = v
	}
	return p, out, nil
}

var insecureClient = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
	TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the tests read the served certificate
	DisableKeepAlives: true,
}}

func getBody(t *testing.T, url string) (int, string, *tls.ConnectionState) {
	t.Helper()
	resp, err := insecureClient.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.TLS
}

// TestUT22PublicListeners is UT-22 (Spec 13.2) at the role level of Spec
// 11.8.1 and 11.8.2: with an HTTPS configuration, port 8080 and port 8443
// serve the same handler; server.httpDisabled turns port 8080 off (EE-207),
// the probes then answer over HTTPS and port 9090 stays plain HTTP. A
// renewed certificate file is served without a restart (Spec 11.8.5 rule 3).
func TestUT22PublicListeners(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := testCert(t, dir, "tls", "first", time.Now().Add(24*time.Hour))
	https := &config.ServerHTTPSConfig{BaseConfig: &config.TLSServerOptions{Cert: "file://" + certFile, Key: "file://" + keyFile}}

	t.Run("both listeners", func(t *testing.T) {
		cfg := config.Defaults()
		cfg.Process.ServerHTTPS = https
		_, addrs, err := httpsProcess(t, cfg)
		if err != nil {
			t.Fatal(err)
		}
		for _, url := range []string{"http://" + addrs[server.ListenerAPI] + "/hello", "https://" + addrs[server.ListenerHTTPS] + "/hello"} {
			if code, body, _ := getBody(t, url); code != 200 || body != "hello" {
				t.Errorf("%s: %d %q", url, code, body)
			}
		}
	})

	t.Run("httpDisabled", func(t *testing.T) {
		cfg := config.Defaults()
		cfg.Process.ServerHTTPS = https
		cfg.Server.HTTPDisabled = true
		_, addrs, err := httpsProcess(t, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if a, ok := addrs[server.ListenerAPI]; ok {
			t.Errorf("port 8080 listens on %s with server.httpDisabled", a)
		}
		for _, path := range []string{"/livez", "/readyz", "/hello"} {
			code, _, state := getBody(t, "https://"+addrs[server.ListenerHTTPS]+path)
			if code != 200 || state == nil {
				t.Errorf("%s over HTTPS: %d tls=%v", path, code, state != nil)
			}
		}
		if code, _, state := getBody(t, "http://"+addrs[server.ListenerMetrics]+"/metrics"); code != 200 || state != nil {
			t.Errorf("port 9090: %d tls=%v, want plain HTTP", code, state != nil)
		}
	})

	t.Run("certificate rewrite", func(t *testing.T) {
		live := t.TempDir()
		c1, k1 := testCert(t, live, "tls", "first", time.Now().Add(24*time.Hour))
		cfg := config.Defaults()
		cfg.Process.ServerHTTPS = &config.ServerHTTPSConfig{BaseConfig: &config.TLSServerOptions{Cert: "file://" + c1, Key: "file://" + k1}}
		_, addrs, err := httpsProcess(t, cfg)
		if err != nil {
			t.Fatal(err)
		}
		url := "https://" + addrs[server.ListenerHTTPS] + "/hello"
		if _, _, st := getBody(t, url); st.PeerCertificates[0].Subject.CommonName != "first" {
			t.Fatalf("served %s", st.PeerCertificates[0].Subject.CommonName)
		}
		// A Secret volume swaps the files; the new pair is in place before
		// the next check.
		next := t.TempDir()
		c2, k2 := testCert(t, next, "tls", "second", time.Now().Add(48*time.Hour))
		for from, to := range map[string]string{k2: k1, c2: c1} {
			if err := os.Rename(from, to); err != nil {
				t.Fatal(err)
			}
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			_, _, st := getBody(t, url)
			if st.PeerCertificates[0].Subject.CommonName == "second" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the renewed certificate is not served")
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
}

// TestUT22CertificateStartError: Spec 11.8.2: "A certificate or key that
// does not load stops the start, and the error names the file."
func TestUT22CertificateStartError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "tls.crt")
	cfg := config.Defaults()
	cfg.Process.ServerHTTPS = &config.ServerHTTPSConfig{BaseConfig: &config.TLSServerOptions{Cert: "file://" + missing, Key: "file://" + missing}}
	_, addrs, err := httpsProcess(t, cfg)
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("ListenPublic: %v, want an error that names %s", err, missing)
	}
	if len(addrs) != 0 {
		t.Errorf("listeners started: %v", addrs)
	}

	cfg = config.Defaults()
	cfg.Process.ClientHTTPS = &config.ClientHTTPSConfig{Cert: "file://" + missing, Key: "file://" + missing}
	cfg.Process.Role = config.RoleDepotHTTP
	d := &Deps{Config: cfg, Log: slog.New(slog.DiscardHandler), HTTPClient: http.DefaultClient}
	if _, err := Start(d, config.RoleDepotHTTP, 1); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("Start with a client certificate that does not load: %v", err)
	}
}

// TestUT22ExpiryEndpoints: Spec 10.4.2: the endpoint values of
// plumbline_tls_certificate_expiry_timestamp_seconds: https for the
// certificate of baseConfig, https-<n> for the SNIConfig certificates in the
// byte order of the names, and client for the client certificate of the
// client HTTPS options.
func TestUT22ExpiryEndpoints(t *testing.T) {
	dir := t.TempDir()
	expiry := map[string]time.Time{}
	opts := func(name string, days int) config.TLSServerOptions {
		at := time.Now().Add(time.Duration(days) * 24 * time.Hour).Truncate(time.Second)
		expiry[name] = at
		c, k := testCert(t, dir, name, name, at)
		return config.TLSServerOptions{Cert: "file://" + c, Key: "file://" + k}
	}
	base := opts("base", 10)
	cfg := config.Defaults()
	cfg.Process.ServerHTTPS = &config.ServerHTTPSConfig{BaseConfig: &base, SNIConfig: map[string]config.TLSServerOptions{
		"z.test": opts("z", 20), "a.test": opts("a", 30), "M.test": opts("m", 40),
	}}
	expiry["client"] = time.Now().Add(50 * 24 * time.Hour).Truncate(time.Second)
	cc, ck := testCert(t, dir, "client", "client", expiry["client"])
	cfg.Process.ClientHTTPS = &config.ClientHTTPSConfig{Cert: "file://" + cc, Key: "file://" + ck}
	p, _, err := httpsProcess(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	for endpoint, name := range map[string]string{"https": "base", "https-1": "m", "https-2": "a", "https-3": "z", EndpointClient: "client"} {
		got := testutil.ToFloat64(p.Common.TLSCertExpiry.WithLabelValues(endpoint))
		if want := float64(expiry[name].Unix()); got != want {
			t.Errorf("endpoint %s: %v, want %v (the certificate %s)", endpoint, got, want, name)
		}
	}
	if n := testutil.CollectAndCount(p.Common.TLSCertExpiry); n != 5 {
		t.Errorf("%d series, want 5", n)
	}
}
