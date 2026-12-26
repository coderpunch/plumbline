package kafkacfg

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/coderpunch/plumbline/internal/config"
)

// serverCert returns a broker certificate of the CA of p for 127.0.0.1.
func (p *testPKI) serverCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "broker"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// caPool returns a pool with the CA of p.
func (p *testPKI) caPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(p.caCert)
	return pool
}

// broker is a TLS listener on 127.0.0.1, as the TLS layer of a Kafka
// broker. It completes the handshake of each connection and then writes one
// byte, so that a client also sees a refusal of its certificate with TLS
// 1.3 (the server checks the client certificate after the client finished
// its handshake). It records the TLS versions of the last ClientHello.
type broker struct {
	addr string
	cfg  atomic.Pointer[tls.Config]

	mu       sync.Mutex
	versions []uint16
}

func newBroker(t *testing.T, cfg *tls.Config) *broker {
	t.Helper()
	b := &broker{}
	b.cfg.Store(cfg)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b.addr = ln.Addr().String()
	srv := &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		b.mu.Lock()
		b.versions = slices.Clone(h.SupportedVersions)
		b.mu.Unlock()
		return b.cfg.Load(), nil
	}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				tc := tls.Server(c, srv)
				if tc.Handshake() == nil {
					_, _ = tc.Write([]byte{'k'})
				}
				_, _ = io.Copy(io.Discard, tc)
			}()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return b
}

// lowestVersion returns the lowest TLS version that the last ClientHello
// offered, 0 before a ClientHello.
func (b *broker) lowestVersion() uint16 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.versions) == 0 {
		return 0
	}
	return slices.Min(b.versions)
}

// connect dials addr with the dial function of the client cl (the option
// kgo.Dialer after NewClient: each broker connection of the kafka sink uses
// it) and reads the byte of the broker. isTLS is false when the dial made a
// connection without TLS.
func connect(t *testing.T, cl *kgo.Client, addr string) (isTLS bool, err error) {
	t.Helper()
	dial, ok := cl.OptValue(kgo.Dialer).(func(context.Context, string, string) (net.Conn, error))
	if !ok || dial == nil {
		t.Fatal("the client has no dial function")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dial(ctx, "tcp", addr)
	if err != nil {
		return false, err
	}
	defer c.Close()
	if _, ok := c.(*tls.Conn); !ok {
		return false, nil
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var b [1]byte
	_, err = io.ReadFull(c, b[:])
	return true, err
}

// connectOpts is connect with a new client of opts.
func connectOpts(t *testing.T, opts []kgo.Opt, addr string) (bool, error) {
	t.Helper()
	return connect(t, newClient(t, opts), addr)
}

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
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

// eventually waits up to 10 s for ok.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not reached in 10 s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// reloadWait is more than the reload check of the CA files of the client
// HTTPS options (1 s, internal/server).
const reloadWait = 1500 * time.Millisecond

// Spec 7.9 "Kafka option rules", Trust ("without ssl.ca.location, the TLS
// client trusts the system roots and the CAs of the client HTTPS options
// (Section 11.8), as each other outbound TLS client of the role.
// ssl.ca.location adds its CAs to that pool") and Spec 11.8.5 rule 3 ("The
// Go roles read a certificate file again when it changes. They need no
// restart."): when the ca file of the client HTTPS options changes to a
// bundle with a new CA, the next broker connection of the running client
// trusts a broker of the new CA, and still the old one; with
// ssl.ca.location its CA stays trusted after the change (M5 review m5s3
// kafka-tls-roots-reload).
func TestTrustReloadsClientHTTPSCA(t *testing.T) {
	for _, withLocation := range []bool{false, true} {
		t.Run(map[bool]string{false: "client HTTPS ca only", true: "with ssl.ca.location"}[withLocation], func(t *testing.T) {
			one, two, three := newPKI(t), newPKI(t), newPKI(t)
			caFile := filepath.Join(t.TempDir(), "ca.crt")
			if err := os.WriteFile(caFile, one.caPEM, 0o600); err != nil {
				t.Fatal(err)
			}
			g := map[string]string{"bootstrap.servers": "b:9093", "security.protocol": "ssl"}
			if withLocation {
				g["ssl.ca.location"] = three.caPath
			}
			opts, err := Build(kafkaCfg(g, nil), config.KafkaSecrets{}, Options{ClientHTTPS: &config.ClientHTTPSConfig{CA: []string{"file://" + caFile}}})
			if err != nil {
				t.Fatal(err)
			}
			b1 := newBroker(t, &tls.Config{Certificates: []tls.Certificate{one.serverCert(t)}})
			b2 := newBroker(t, &tls.Config{Certificates: []tls.Certificate{two.serverCert(t)}})
			b3 := newBroker(t, &tls.Config{Certificates: []tls.Certificate{three.serverCert(t)}})
			cl := newClient(t, opts) // one client for the whole test, as the sink keeps it
			if _, err := connect(t, cl, b1.addr); err != nil {
				t.Fatalf("a broker of the CA of the client HTTPS options: %v", err)
			}
			if _, err := connect(t, cl, b2.addr); err == nil {
				t.Fatal("a broker of an unknown CA passed: verification is off")
			}
			rewrite(t, caFile, append(slices.Clone(one.caPEM), two.caPEM...))
			eventually(t, "a broker of the new CA after the change of the ca file", func() bool {
				_, err := connect(t, cl, b2.addr)
				return err == nil
			})
			if _, err := connect(t, cl, b1.addr); err != nil {
				t.Errorf("a broker of the old CA of the bundle: %v", err)
			}
			_, err = connect(t, cl, b3.addr)
			if withLocation && err != nil {
				t.Errorf("a broker of the CA of ssl.ca.location after the change: %v", err)
			}
			if !withLocation && err == nil {
				t.Error("a broker of a third CA passed: verification is off")
			}
		})
	}
}

// Spec 7.9 "Kafka option rules", Location keys ("The role reads the files
// at the start; a new certificate needs a restart"): a changed
// ssl.ca.location file does not change the trust of the running client;
// only the ca files of the client HTTPS options reload (Spec 11.8.5 rule 3).
func TestCALocationReadAtStart(t *testing.T) {
	one, two := newPKI(t), newPKI(t)
	path := filepath.Join(t.TempDir(), "kafka-ca.pem")
	if err := os.WriteFile(path, one.caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	g := map[string]string{"bootstrap.servers": "b:9093", "security.protocol": "ssl", "ssl.ca.location": path}
	opts, err := Build(kafkaCfg(g, nil), config.KafkaSecrets{}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	cl := newClient(t, opts)
	b1 := newBroker(t, &tls.Config{Certificates: []tls.Certificate{one.serverCert(t)}})
	b2 := newBroker(t, &tls.Config{Certificates: []tls.Certificate{two.serverCert(t)}})
	rewrite(t, path, two.caPEM)
	time.Sleep(reloadWait)
	if _, err := connect(t, cl, b2.addr); err == nil {
		t.Error("a changed ssl.ca.location applied without a restart")
	}
	if _, err := connect(t, cl, b1.addr); err != nil {
		t.Errorf("the ssl.ca.location of the start: %v", err)
	}
}
