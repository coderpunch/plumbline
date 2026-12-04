package store_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coderpunch/plumbline/internal/store"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T, name string) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// leaf is a server certificate of the CA for 127.0.0.1.
func (ca testCA) leaf(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "plumbline-pg-rw"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// fakeTLSServer answers the SSLRequest of the PostgreSQL protocol with 'S'
// and runs the TLS handshake with cert. It sends the handshake result of
// each connection to the channel and then closes the connection.
func fakeTLSServer(t *testing.T, cert tls.Certificate) (addr string, handshakes <-chan error) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	ch := make(chan error, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				for {
					var req [8]byte
					if _, err := io.ReadFull(c, req[:]); err != nil {
						return
					}
					switch binary.BigEndian.Uint32(req[4:]) {
					case 80877104: // GSSENCRequest
						_, _ = c.Write([]byte{'N'})
						continue
					case 80877103: // SSLRequest
						_, _ = c.Write([]byte{'S'})
					default:
						return
					}
					break
				}
				ch <- tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}}).Handshake()
			}()
		}
	}()
	return ln.Addr().String(), ch
}

// TestPoolReadsNewCAFile: Spec 11.8.5 rule 3, "The Go roles read a
// certificate file again when it changes. They need no restart", and the CA
// change steps 3 and 4: the file gets the old and the new CA, then the
// server gets a leaf of the new CA. A new pool connection must trust the new
// CA without a restart, with sslmode verify-full and verify-ca (Spec 3.1.1
// PGSSLMODE). A file that cannot be read keeps the last good CA set.
func TestPoolReadsNewCAFile(t *testing.T) {
	oldCA, newCA := newTestCA(t, "plumbline-ca old"), newTestCA(t, "plumbline-ca new")
	for _, mode := range []string{"verify-full", "verify-ca"} {
		t.Run(mode, func(t *testing.T) {
			addr, handshakes := fakeTLSServer(t, newCA.leaf(t))
			host, port, _ := net.SplitHostPort(addr)
			caFile := filepath.Join(t.TempDir(), "ca.crt")
			write := func(data []byte) {
				t.Helper()
				if err := os.WriteFile(caFile, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(oldCA.pem)
			cfg, err := store.PoolConfig(store.Options{MaxConns: 1, ConnString: "host=" + host + " port=" + port +
				" user=plumbline_api dbname=plumbline connect_timeout=5 sslmode=" + mode + " sslrootcert=" + caFile})
			if err != nil {
				t.Fatal(err)
			}
			pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			connect := func(wantOK bool, step string) {
				t.Helper()
				_ = pool.Ping(context.Background()) // the fake server ends each connection
				select {
				case err := <-handshakes:
					if (err == nil) != wantOK {
						t.Fatalf("%s: handshake error %v, want ok=%v", step, err, wantOK)
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("%s: no connection reached the server", step)
				}
			}
			connect(false, "old CA only")
			write(append(append([]byte{}, oldCA.pem...), newCA.pem...))
			connect(true, "old and new CA")
			write([]byte("not a certificate"))
			connect(true, "a broken file keeps the last good CA set")
		})
	}
}
