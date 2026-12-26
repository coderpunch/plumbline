// Package kvtest starts a throwaway depot-kv for the integration tests of
// the depot (IT-12, ST-11, IT-13, IT-14): the pinned Valkey image in Docker
// with the TLS-only configuration and the ACL file of Spec 6.2, a throwaway
// CA and a random admin password (design choice: M2 Q-16).
//
// The tests that use it are tests of the level pg (Spec 13.2: IT-12 and
// ST-11 have the Env pg): they run only with the build tag integration
// (Spec 13.1.5); without the tag they skip. Without Docker, local runs skip
// the test and CI runs (CI set) fail, as for the database tests
// (internal/dbtest). PLUMBLINE_TEST_VALKEY_IMAGE replaces the image.
package kvtest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Image is the pinned Valkey image of the depot-kv tests. It equals the
// VALKEY_IMAGE line of images/test/dt01_tls.sh (test TestImageMatchesDT01).
const Image = "docker.io/valkey/valkey:9.0.8@sha256:80def298b278d20a574e6b68d34e244c785f4600c7902fccd5f22c55743d5420"

// EnvImage replaces Image (Spec 13.1.2).
const EnvImage = "PLUMBLINE_TEST_VALKEY_IMAGE"

// AdminUser is the admin user of Spec 6.2 (depot.kv.adminUser default).
const AdminUser = "plumbline-admin"

// AdminACL is the admin line of Spec 6.2 after the password hash: exactly
// the commands of the admin connection.
const AdminACL = "~plb:* resetchannels -@all +acl|setuser +acl|deluser +acl|users +info +ping +client|setinfo +scan +unlink +eval"

// MemoryDirectives are the lines of Spec 6.2 that bound the memory, without
// maxmemory. charts/depot_test.go compares them with the chart.
var MemoryDirectives = []string{
	"maxmemory-policy allkeys-lru",
	"maxmemory-eviction-tenacity 40",
	"maxmemory-clients 128mb",
	"maxclients 500",
	"proto-max-bulk-len 16mb",
	"acllog-max-len 0",
	`rename-command HELLO ""`,
	"activedefrag yes",
	"active-defrag-ignore-bytes 50mb",
	"active-defrag-threshold-lower 5",
	"active-defrag-threshold-upper 25",
	"active-defrag-cycle-min 5",
	"active-defrag-cycle-max 75",
}

// AllocatorEnv is the environment of the container (Spec 6.2): the allocator
// of Valkey gives freed memory back to the kernel at once.
const AllocatorEnv = "JE_MALLOC_CONF=dirty_decay_ms:0"

// Sysctls are the largest socket buffers of the Pod (Spec 6.2).
var Sysctls = []string{
	"net.ipv4.tcp_rmem=4096 65536 131072",
	"net.ipv4.tcp_wmem=4096 16384 131072",
}

// The values of the chart for maxmemory and the memory limit of the
// container (Spec 6.2). StartFullSize uses them.
const (
	MaxMemory   = "1gb"
	MemoryLimit = "2048Mi"
)

// Server is one throwaway depot-kv.
type Server struct {
	// Address is 127.0.0.1:<port>; the port stays the same after Restart.
	Address string
	// Direct is the address of the container itself (StartFullSize). The proxy
	// of Docker behind Address takes the data of a client that does not read,
	// and it slows a fast client down.
	Direct string
	// CA is the PEM text of the throwaway CA; RootCAs holds it.
	CA      []byte
	RootCAs *x509.CertPool
	// AdminPassword is the random password of AdminUser.
	AdminPassword string

	container string
	ready     int // count of "Ready to accept connections" lines seen
}

// level is the decision of Start: skip or fail without the tag or Docker.
func level(getenv func(string) string, docker func() error) (skip, fail string) {
	if !integration {
		return "depot-kv test of the level pg; run it with go test -tags integration (Spec 13.1.5)", ""
	}
	if err := docker(); err != nil {
		if getenv("CI") != "" {
			return "", "Docker is not available; the depot-kv tests must run in CI: " + err.Error()
		}
		return "Docker is not available; skipping the depot-kv integration test", ""
	}
	return "", ""
}

func dockerInfo() error {
	out, err := exec.Command("docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker info: %v: %s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Start starts a depot-kv with maxmemory 64mb and no limit of the container,
// and stops it when the test ends.
func Start(t testing.TB) *Server {
	t.Helper()
	return start(t, "64mb")
}

// StartFullSize starts a depot-kv with maxmemory and the memory limit of the
// chart. The kernel stops it when it needs more memory, as in the cluster.
func StartFullSize(t testing.TB) *Server {
	t.Helper()
	limit := strings.TrimSuffix(MemoryLimit, "i") // Docker writes MiB as M
	s := start(t, MaxMemory, "--memory", limit, "--memory-swap", limit)
	ip, err := exec.Command("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", s.container).Output()
	if err != nil {
		t.Fatalf("the address of %s: %v", s.container, err)
	}
	s.Direct = net.JoinHostPort(strings.TrimSpace(string(ip)), "6379")
	conn, err := net.DialTimeout("tcp", s.Direct, 2*time.Second)
	if err != nil { // Docker in a virtual machine
		t.Logf("the container has no direct connection: %v", err)
		s.Direct = s.Address
		return s
	}
	_ = conn.Close()
	return s
}

func start(t testing.TB, maxMemory string, limits ...string) *Server {
	t.Helper()
	skip, fail := level(os.Getenv, dockerInfo)
	if fail != "" {
		t.Fatal(fail)
	}
	if skip != "" {
		t.Skip(skip)
	}
	image := os.Getenv(EnvImage)
	if image == "" {
		image = Image
	}
	dir := t.TempDir()
	ca, err := writeTLS(dir)
	if err != nil {
		t.Fatal(err)
	}
	var pw [16]byte
	if _, err := rand.Read(pw[:]); err != nil {
		t.Fatal(err)
	}
	s := &Server{CA: ca, RootCAs: x509.NewCertPool(), AdminPassword: hex.EncodeToString(pw[:])}
	s.RootCAs.AppendCertsFromPEM(ca)
	sum := sha256.Sum256([]byte(s.AdminPassword))
	files := map[string]string{
		// Spec 6.2: the configuration file with aclfile and no user line.
		"valkey.conf": strings.Join([]string{
			"port 0", "tls-port 6379",
			"tls-cert-file /etc/valkey/tls.crt", "tls-key-file /etc/valkey/tls.key", "tls-ca-cert-file /etc/valkey/ca.crt",
			"tls-auth-clients no", `save ""`, "maxmemory " + maxMemory, strings.Join(MemoryDirectives, "\n"),
			"aclfile /etc/valkey/users.acl", "",
		}, "\n"),
		// Spec 6.2: the two user lines in the ACL file.
		"users.acl": "user default off\nuser " + AdminUser + " on #" + hex.EncodeToString(sum[:]) + " " + AdminACL + "\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The server runs as the user valkey (uid 999), not as the test user.
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	s.Address = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	s.container = fmt.Sprintf("plumbline-kvtest-%d-%s", os.Getpid(), hex.EncodeToString(pw[:4]))
	args := []string{"run", "-d", "--name", s.container, "-p", s.Address + ":6379", "-v", dir + ":/etc/valkey:ro", "-e", AllocatorEnv}
	for _, v := range Sysctls {
		args = append(args, "--sysctl", v)
	}
	args = append(append(args, limits...), image, "valkey-server", "/etc/valkey/valkey.conf")
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("starting %s: %v: %s", image, err, bytes.TrimSpace(out))
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", s.container).Run() })
	s.waitReady(t)
	return s
}

// PeakMemory is the highest memory of the container since its start in bytes,
// from its cgroup (version 2, or version 1).
func (s *Server) PeakMemory(t testing.TB) int64 {
	t.Helper()
	out, err := exec.Command("docker", "exec", s.container, "sh", "-c",
		"cat /sys/fs/cgroup/memory.peak || cat /sys/fs/cgroup/memory/memory.max_usage_in_bytes").Output()
	if err != nil {
		t.Fatalf("reading the peak memory of depot-kv: %v", err)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Pool returns RootCAs; it is a kvadmin.CAFunc (kvadmin.Options.RootCAs).
func (s *Server) Pool() (*x509.CertPool, error) { return s.RootCAs, nil }

// Restart restarts the container: Valkey gets a new run_id and loses every
// key and every ACL change (no persistence, Spec 6.2, Spec 6.9). The admin
// user of the ACL file stays.
func (s *Server) Restart(t testing.TB) {
	t.Helper()
	if out, err := exec.Command("docker", "restart", "-t", "1", s.container).CombinedOutput(); err != nil {
		t.Fatalf("restarting depot-kv: %v: %s", err, bytes.TrimSpace(out))
	}
	s.waitReady(t)
}

// Stop stops the container (a depot-kv that is down); Start it again with
// Restart.
func (s *Server) Stop(t testing.TB) {
	t.Helper()
	if out, err := exec.Command("docker", "stop", "-t", "1", s.container).CombinedOutput(); err != nil {
		t.Fatalf("stopping depot-kv: %v: %s", err, bytes.TrimSpace(out))
	}
}

func (s *Server) waitReady(t testing.TB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for {
		out, _ := exec.CommandContext(ctx, "docker", "logs", s.container).CombinedOutput()
		if n := strings.Count(string(out), "Ready to accept connections"); n > s.ready {
			s.ready = n
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("depot-kv did not start:\n%s", out)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// writeTLS writes ca.crt, tls.crt and tls.key of a throwaway CA into dir.
// The server certificate names 127.0.0.1, localhost and depot-kv. The keys
// live only in the temporary directory of the test.
func writeTLS(dir string) ([]byte, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "plumbline kvtest CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "depot-kv"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{"localhost", "depot-kv"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &key.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	for name, b := range map[string][]byte{
		"ca.crt":  caPEM,
		"tls.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		"tls.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			return nil, err
		}
	}
	return caPEM, nil
}
