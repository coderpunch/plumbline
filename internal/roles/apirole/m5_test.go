package apirole

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/remediate/osv"
)

// mirrorTestConfig is a configuration with depot-http on and the internal
// CA file caFile.
func mirrorTestConfig(caFile string) *config.Config {
	cfg := &config.Config{}
	cfg.Server.InternalCAFile = config.Path(caFile)
	cfg.Depot.HTTP.Enabled = true
	cfg.Depot.HTTP.UpstreamConnectTimeout = 10 * time.Second
	cfg.Depot.HTTP.UpstreamHeaderTimeout = 30 * time.Second
	return cfg
}

// tlsServer is a test TLS server with its own self-signed CA certificate
// for 127.0.0.1 (httptest servers share one certificate).
type tlsServer struct {
	*httptest.Server
	pem []byte
}

func newTLSServer(t *testing.T, h http.Handler) *tlsServer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "depot-http test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshakes are expected
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return &tlsServer{Server: srv, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// TestMirrorClientHeaderWaitCoversDepotStore: Spec 6.6 step 7 (ADR-030):
// depot-http writes a 200 to a temporary file and answers only after the
// full body is on disk, so on a miss or a changed revalidation the answer
// header of an OSV export (Spec 4.11.3 step 2) comes only after the whole
// download. The header wait of the mirror client covers the connect and
// header timeouts of depot-http plus remediateArchiveMaxBytes at a rate
// of 1 MiB/s (npm/all.zip had 225,880,772 bytes, Spec 10.2.3), and it
// stays bounded so that a hung depot-http fails the scan.
func TestMirrorClientHeaderWaitCoversDepotStore(t *testing.T) {
	cfg := mirrorTestConfig("/nonexistent/ca.crt")
	tr, ok := mirrorClient(cfg, nil, nil).Transport.(*caTransport)
	if !ok {
		t.Fatalf("transport %T, want *caTransport", mirrorClient(cfg, nil, nil).Transport)
	}
	got := tr.base.ResponseHeaderTimeout
	h := cfg.Depot.HTTP
	min := h.UpstreamConnectTimeout + h.UpstreamHeaderTimeout + time.Duration(osv.MaxArchiveBytes/(1<<20))*time.Second
	if got < min {
		t.Errorf("ResponseHeaderTimeout %v, want at least %v: depot-http stores the export before it answers (Spec 6.6)", got, min)
	}
	if got <= 0 || got > time.Hour {
		t.Errorf("ResponseHeaderTimeout %v, want a bound above 0 and at most 1 h", got)
	}
}

// TestMirrorClientWaitsForStoredAnswer: the stub mirror sends its header
// only after it has read the whole upstream body (Spec 6.6 step 7); the
// client waits and reads the body. It trusts only the internal CA file
// (Spec 6.6 rule I10, Spec 11.8.5 rule 6).
func TestMirrorClientWaitsForStoredAnswer(t *testing.T) {
	srv := newTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(1500 * time.Millisecond) // the store of the body
		_, _ = io.WriteString(w, "zip")
	}))
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, srv.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := mirrorTestConfig(ca)
	cfg.Depot.HTTP.UpstreamConnectTimeout = time.Millisecond
	cfg.Depot.HTTP.UpstreamHeaderTimeout = time.Millisecond
	resp, err := mirrorClient(cfg, nil, nil).Get(srv.URL + "/m/osv/npm/all.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK || string(b) != "zip" {
		t.Fatalf("status %d body %q, want 200 zip", resp.StatusCode, b)
	}
}

// TestMirrorClientCAFile: Spec 11.8.5 rules 3, 4 and 6 (M5 G9 item 1,
// replicas.FileCA): the client reads server.internalCaFile at each request,
// so a new CA needs no restart; the pool holds only this file; a missing
// file fails the request with an error that names the mirror client.
func TestMirrorClientCAFile(t *testing.T) {
	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }
	a := newTLSServer(t, http.HandlerFunc(ok))
	b := newTLSServer(t, http.HandlerFunc(ok))
	var mu sync.Mutex
	file := a.pem
	read := func(string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if file == nil {
			return nil, os.ErrNotExist
		}
		return file, nil
	}
	c := mirrorClient(mirrorTestConfig("/etc/plumbline/internal-ca/ca.crt"), read, nil)
	get := func(srv *tlsServer) error {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/m/osv/Go/all.zip", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}
	if err := get(a); err != nil {
		t.Fatalf("CA a, server a: %v", err)
	}
	if err := get(b); err == nil {
		t.Fatal("CA a, server b: no error; the pool must hold only the CA file")
	}
	mu.Lock()
	file = append(append([]byte{}, b.pem...), a.pem...) // rotation: two CAs (Spec 11.8.5 rule 3)
	mu.Unlock()
	for _, srv := range []*tlsServer{a, b} {
		if err := get(srv); err != nil {
			t.Fatalf("CA a and b: %v", err)
		}
	}
	mu.Lock()
	file = b.pem
	mu.Unlock()
	if err := get(a); err == nil {
		t.Fatal("CA b, server a: no error after the rotation")
	}
	mu.Lock()
	file = nil
	mu.Unlock()
	err := get(b)
	if err == nil || !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "mirror client") {
		t.Fatalf("missing CA file: %v, want an error that names the mirror client", err)
	}
}
