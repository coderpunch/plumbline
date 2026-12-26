package server

import (
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestClientRoots: Spec 11.8.3 and Spec 11.8.5 rule 3 for an outbound TLS
// client that is not an http.Client (the kafka sink, Spec 7.9 "Kafka option
// rules", Trust): without a ca value the roots are nil (the system roots); a
// ca file that changes gives a new pool with the new CA, without a restart;
// a file that no longer loads keeps the last good pool and logs the error
// once, with the file name (Spec 11.8.2). M5 review m5s3
// kafka-tls-roots-reload.
func TestClientRoots(t *testing.T) {
	for _, c := range []*config.ClientHTTPSConfig{nil, {}} {
		roots, err := ClientRoots(c, nil)
		if err != nil || roots() != nil {
			t.Errorf("no ca value: roots %v, error %v; want nil (the system roots)", roots(), err)
		}
	}
	if _, err := ClientRoots(&config.ClientHTTPSConfig{CA: []string{"not a PEM value"}}, nil); err == nil || !strings.HasPrefix(err.Error(), "ca: ") {
		t.Errorf("a bad ca value: error %v, want one that names ca", err)
	}

	dir := t.TempDir()
	_, _, s1PEM := writeCert(t, dir, "s1", "127.0.0.1", time.Now().Add(time.Hour))
	_, _, s2PEM := writeCert(t, dir, "s2", "127.0.0.1", time.Now().Add(time.Hour))
	caFile := filepath.Join(dir, "ca.crt")
	if err := os.WriteFile(caFile, s1PEM, 0o600); err != nil {
		t.Fatal(err)
	}
	var logs lockedBuffer
	roots, err := ClientRoots(&config.ClientHTTPSConfig{CA: []string{"file://" + caFile}, ReplaceSystemCAs: true},
		slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	verifies := func(pool *x509.CertPool, certPEM []byte) bool {
		b, _ := pem.Decode(certPEM)
		cert, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		_, err = cert.Verify(x509.VerifyOptions{Roots: pool})
		return err == nil
	}
	first := roots()
	if !verifies(first, s1PEM) || verifies(first, s2PEM) {
		t.Fatal("the first pool must hold the first CA only")
	}
	rewrite(t, caFile, s2PEM)
	waitFor(t, func() bool { return verifies(roots(), s2PEM) })
	good := roots()
	if good == first || verifies(good, s1PEM) {
		t.Error("the change of the ca file must give a new pool without the old CA")
	}
	rewrite(t, caFile, []byte("not a certificate\n"))
	waitFor(t, func() bool { _ = roots(); return strings.Contains(logs.String(), caLogLine) })
	time.Sleep(reloadCheckEvery + 100*time.Millisecond)
	if roots() != good {
		t.Error("a ca file that does not load changed the pool, want the last good pool")
	}
	checkCALog(t, logs.String(), caFile, 1)
}
