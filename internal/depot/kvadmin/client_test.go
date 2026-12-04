package kvadmin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T, name string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca *testCA) leaf(t *testing.T, notAfter time.Time) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "depot-kv"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: notAfter,
		DNSNames: []string{"localhost"}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// TestDialReadsCAFileAgain is Spec 11.8.5 rule 3 ("The Go roles read a
// certificate file again when it changes. They need no restart.") with the
// CA change steps 3 to 5 of Spec 11.8.5: depot-kv gets a leaf of the new CA
// while the controller runs. The same Client verifies each new connection
// against the CA file as it is at that dial.
func TestDialReadsCAFileAgain(t *testing.T) {
	oldCA, newCA := newTestCA(t, "old CA"), newTestCA(t, "new CA")
	notAfter := time.Now().Add(12 * time.Hour).Truncate(time.Second)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{newCA.leaf(t, notAfter)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.(*tls.Conn).Handshake()
			_ = c.Close()
		}
	}()

	file := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(file, oldCA.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	c := New(Options{Address: ln.Addr().String(), RootCAs: FileCA(file, nil)})
	d := &net.Dialer{Timeout: 5 * time.Second}
	ctx := context.Background()

	// Steps 3 to 5 not done yet: the file has only the old CA.
	if _, err := c.dialTLS(ctx, ln.Addr().String(), d, "localhost"); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("dial with only the old CA: %v, want a certificate error", err)
	}
	if _, ok := c.PeerNotAfter(); ok {
		t.Error("expiry recorded for a refused certificate")
	}

	// Step 3: the kubelet writes the old and the new CA into the file.
	if err := os.WriteFile(file, append(append([]byte{}, oldCA.pem...), newCA.pem...), 0o600); err != nil {
		t.Fatal(err)
	}
	conn, err := c.dialTLS(ctx, ln.Addr().String(), d, "localhost")
	if err != nil {
		t.Fatalf("dial after the CA file changed: %v", err)
	}
	_ = conn.Close()
	if got, ok := c.PeerNotAfter(); !ok || !got.Equal(notAfter) {
		t.Errorf("peer expiry %v %v, want %v", got, ok, notAfter)
	}

	// A wrong server name still fails (Spec 11.8.5 rule 6).
	if _, err := c.dialTLS(ctx, ln.Addr().String(), d, "depot-kv.other.svc"); err == nil {
		t.Error("a wrong server name was accepted")
	}
	// No CA: no connection.
	if _, err := New(Options{}).dialTLS(ctx, ln.Addr().String(), d, "localhost"); err == nil {
		t.Error("dial without a CA")
	}
}

// TestConfigOptionsCAFunc is Spec 11.8.5 rule 3: ConfigOptions refuses a CA
// file without a certificate at start, and its RootCAs read the file at each
// call.
func TestConfigOptionsCAFunc(t *testing.T) {
	ca := newTestCA(t, "CA")
	reads := 0
	content := ca.pem
	readFile := func(string) ([]byte, error) { reads++; return content, nil }
	cfg := &config.Config{}
	cfg.Server.InternalCAFile = "/etc/plumbline/ca/ca.crt"
	cfg.Depot.KV.Address = "depot-kv.plumbline.svc:6379"
	cfg.Secrets.ValkeyAdminPassword = config.NewSecret("pw")
	o, err := ConfigOptions(cfg, readFile)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := o.RootCAs(); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 3 {
		t.Errorf("reads %d, want 3 (start and each call)", reads)
	}
	content = []byte("not a certificate")
	if _, err := o.RootCAs(); err == nil {
		t.Error("a CA file without a certificate gave a pool")
	}
	if _, err := ConfigOptions(cfg, readFile); err == nil {
		t.Error("ConfigOptions accepted a CA file without a certificate")
	}
}
