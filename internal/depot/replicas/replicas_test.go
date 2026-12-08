package replicas

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/depotwire"
)

// testCA is a throwaway CA that issues the replica certificates.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "plumbline test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca *testCA) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

func (ca *testCA) leaf(t *testing.T, names ...string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: names,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// fleet is a set of in-process replicas behind the Dial seam: each Pod
// host maps to one TLS test server; a host without a server has no DNS
// record.
type fleet struct {
	set   Set
	mu    sync.Mutex
	addrs map[string]string // pod host -> listener address
}

func (f *fleet) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	target, ok := f.addrs[host]
	f.mu.Unlock()
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	var d net.Dialer
	return d.DialContext(ctx, network, target)
}

// serve starts a TLS server for the replica i with handler h and cert.
func (f *fleet) serve(t *testing.T, i int, cert tls.Certificate, h http.Handler) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	s.StartTLS()
	t.Cleanup(s.Close)
	f.mu.Lock()
	f.addrs[f.set.Replicas[i].Host] = s.Listener.Addr().String()
	f.mu.Unlock()
	return s
}

func (f *fleet) remove(i int) {
	f.mu.Lock()
	delete(f.addrs, f.set.Replicas[i].Host)
	f.mu.Unlock()
}

func newFleet(t *testing.T, n int) *fleet {
	t.Helper()
	cfg := config.Defaults()
	cfg.Depot.HTTP.Replicas = n
	set, err := Expected(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &fleet{set: set, addrs: map[string]string{}}
}

func staticCA(ca *testCA) CAFunc {
	return func() (*x509.CertPool, error) { return ca.pool(), nil }
}

// Spec 6.6 (the expected set, ADR-027), Spec 7.4: the Pods depot-http-0 to
// depot-http-(N-1) under depot.http.replicaService in the namespace of the
// adminUrl host; the admin port from adminUrl, the mirror port from url.
func TestExpected(t *testing.T) {
	for _, tc := range []struct {
		name               string
		admin, mirror      string
		replicas           int
		service            string
		wantHosts          []string
		wantAdmin, wantMir string
		wantErr            bool
	}{
		{name: "defaults", admin: "https://depot-http.plumbline.svc:8445", mirror: "https://depot-http.plumbline.svc:8443",
			replicas: 2, service: "depot-http-headless",
			wantHosts: []string{"depot-http-0.depot-http-headless.plumbline.svc", "depot-http-1.depot-http-headless.plumbline.svc"},
			wantAdmin: "8445", wantMir: "8443"},
		{name: "cluster.local and another namespace", admin: "https://depot-http.ci.svc.cluster.local:9445",
			mirror: "https://depot-http.ci.svc", replicas: 3, service: "depot-http-headless",
			wantHosts: []string{"depot-http-0.depot-http-headless.ci.svc", "depot-http-1.depot-http-headless.ci.svc",
				"depot-http-2.depot-http-headless.ci.svc"},
			wantAdmin: "9445", wantMir: "443"},
		{name: "one replica", admin: "https://depot-http.plumbline.svc:8445", mirror: "https://depot-http.plumbline.svc:8443",
			replicas: 1, service: "other-headless",
			wantHosts: []string{"depot-http-0.other-headless.plumbline.svc"}, wantAdmin: "8445", wantMir: "8443"},
		{name: "host without svc", admin: "https://depot-http.plumbline:8445", mirror: "https://depot-http.plumbline.svc:8443",
			replicas: 2, service: "depot-http-headless", wantErr: true},
		{name: "external host", admin: "https://depot.example.com:8445", mirror: "https://depot-http.plumbline.svc:8443",
			replicas: 2, service: "depot-http-headless", wantErr: true},
		{name: "no replicas", admin: "https://depot-http.plumbline.svc:8445", mirror: "https://depot-http.plumbline.svc:8443",
			replicas: 0, service: "depot-http-headless", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Depot.HTTP.AdminURL = config.URL(tc.admin)
			cfg.Depot.HTTP.URL = config.URL(tc.mirror)
			cfg.Depot.HTTP.Replicas = tc.replicas
			cfg.Depot.HTTP.ReplicaService = tc.service
			s, err := Expected(cfg)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("no error: %+v", s)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var hosts []string
			for i, r := range s.Replicas {
				hosts = append(hosts, r.Host)
				if !strings.HasPrefix(r.Host, r.Name+".") || r.Name != "depot-http-"+string(rune('0'+i)) {
					t.Fatalf("replica %d: %+v", i, r)
				}
			}
			if !slices.Equal(hosts, tc.wantHosts) || s.AdminPort != tc.wantAdmin || s.MirrorPort != tc.wantMir {
				t.Fatalf("got %v %s %s", hosts, s.AdminPort, s.MirrorPort)
			}
		})
	}
}

// Spec 7.4 "Depot administration": the client sends line 1 of
// depot.http.adminTokenFile and trusts the internal CA file only.
func TestConfigOptions(t *testing.T) {
	ca := newTestCA(t)
	read := func(p string) ([]byte, error) {
		if p != "/etc/plumbline/ca/ca.crt" {
			return nil, errors.New("no file")
		}
		return ca.pem, nil
	}
	cfg := config.Defaults()
	cfg.Secrets.DepotHTTPAdminToken = config.NewSecret("line-one-0123456789abcdef0123456789\nline-two-0123456789abcdef0123456789")
	o, err := ConfigOptions(cfg, read)
	if err != nil {
		t.Fatal(err)
	}
	if o.Token != "line-one-0123456789abcdef0123456789" || len(o.Set.Replicas) != 2 {
		t.Fatalf("%q %+v", o.Token, o.Set)
	}
	pool, err := o.RootCAs()
	if err != nil || pool == nil {
		t.Fatal(err)
	}
	// No token, or no CA file: the role cannot build the client.
	cfg.Secrets.DepotHTTPAdminToken = config.Secret{}
	if _, err := ConfigOptions(cfg, read); err == nil {
		t.Fatal("no error without a token")
	}
	cfg.Secrets.DepotHTTPAdminToken = config.NewSecret("x-0123456789abcdef0123456789abcdef")
	cfg.Server.InternalCAFile = "/missing"
	if _, err := ConfigOptions(cfg, read); err == nil {
		t.Fatal("no error without the CA file")
	}
}

const testToken = "admin-token-line-one-0123456789abcdef"

// adminHandler is an admin API of one replica: it checks the token, the
// method and the path, and answers stats or purge.
func adminHandler(t *testing.T, stats depotwire.Stats, deleted int64, gotPurge *atomic.Value) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == depotwire.PathStats:
			_ = json.NewEncoder(w).Encode(stats)
		case r.Method == http.MethodPost && r.URL.Path == depotwire.PathPurge:
			b, _ := io.ReadAll(r.Body)
			if gotPurge != nil {
				gotPurge.Store(string(b))
			}
			_ = json.NewEncoder(w).Encode(depotwire.PurgeResponse{Deleted: deleted})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func counts(e, b, h, m, x int64) depotwire.Counts {
	return depotwire.Counts{Entries: e, Bytes: b, Hit: h, Miss: m, Error: x}
}

// Spec 7.4: stats of two replicas; total.hosts sums each host, total.total
// sums the totals; replicas in the order of the Pod names; the token of
// line 1.
func TestStatsSum(t *testing.T) {
	ca := newTestCA(t)
	f := newFleet(t, 2)
	s0 := depotwire.Stats{Hosts: map[string]depotwire.Counts{"nodejs.org": counts(1, 10, 5, 1, 0)}, Total: counts(1, 10, 5, 1, 0)}
	s1 := depotwire.Stats{Hosts: map[string]depotwire.Counts{"nodejs.org": counts(2, 20, 1, 1, 1), "github.com": counts(3, 30, 0, 3, 0)},
		Total: counts(5, 50, 1, 4, 1)}
	for i, s := range []depotwire.Stats{s0, s1} {
		f.serve(t, i, ca.leaf(t, f.set.Replicas[i].Host), adminHandler(t, s, 0, nil))
	}
	c := NewClient(Options{Set: f.set, Token: testToken, RootCAs: staticCA(ca), Dial: f.dial})
	total, res, ok := c.Stats(context.Background())
	if !ok || len(res) != 2 || res[0].Replica != "depot-http-0" || res[1].Replica != "depot-http-1" ||
		res[0].Stats == nil || res[1].Stats == nil || res[0].Error != "" {
		t.Fatalf("%v %+v", ok, res)
	}
	if total.Total != counts(6, 60, 6, 5, 1) || total.Hosts["nodejs.org"] != counts(3, 30, 6, 2, 1) ||
		total.Hosts["github.com"] != counts(3, 30, 0, 3, 0) || len(total.Hosts) != 2 {
		t.Fatalf("total %+v", total)
	}
}

// Spec 7.4: the classification of the replica errors (timeout,
// unreachable for a refused connection, a DNS failure and a TLS failure,
// status-<code>, invalid-answer for a 200 that does not decode). The other
// replica keeps its answer.
func TestReplicaErrors(t *testing.T) {
	ca := newTestCA(t)
	other := newTestCA(t)
	good := depotwire.Stats{Hosts: map[string]depotwire.Counts{}, Total: counts(1, 1, 1, 0, 0)}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fleet, host string)
		token string
		want  string
	}{
		{"no DNS record", func(t *testing.T, f *fleet, host string) {}, testToken, depotwire.ErrUnreachable},
		{"refused connection", func(t *testing.T, f *fleet, host string) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := l.Addr().String()
			_ = l.Close()
			f.addrs[host] = addr
		}, testToken, depotwire.ErrUnreachable},
		{"unknown CA", func(t *testing.T, f *fleet, host string) {
			f.serve(t, 1, other.leaf(t, host), adminHandler(t, good, 0, nil))
		}, testToken, depotwire.ErrUnreachable},
		{"wrong server name", func(t *testing.T, f *fleet, host string) {
			f.serve(t, 1, ca.leaf(t, "depot-http.plumbline.svc"), adminHandler(t, good, 0, nil))
		}, testToken, depotwire.ErrUnreachable},
		{"timeout", func(t *testing.T, f *fleet, host string) {
			f.serve(t, 1, ca.leaf(t, host), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
			}))
		}, testToken, depotwire.ErrTimeout},
		{"401", func(t *testing.T, f *fleet, host string) {
			f.serve(t, 1, ca.leaf(t, host), adminHandler(t, good, 0, nil))
		}, "wrong-token", "status-401"},
		{"503", func(t *testing.T, f *fleet, host string) {
			f.serve(t, 1, ca.leaf(t, host), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
		}, testToken, "status-503"},
		{"invalid answer", func(t *testing.T, f *fleet, host string) {
			f.serve(t, 1, ca.leaf(t, host), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"hosts": 3}`))
			}))
		}, testToken, depotwire.ErrInvalidAnswer},
		{"answer without total", func(t *testing.T, f *fleet, host string) {
			f.serve(t, 1, ca.leaf(t, host), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"hosts": {}}`))
			}))
		}, testToken, depotwire.ErrInvalidAnswer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFleet(t, 2)
			// Replica 0 answers with the right token; replica 1 has the case.
			tok := tc.token
			f.serve(t, 0, ca.leaf(t, f.set.Replicas[0].Host), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("Authorization", "Bearer "+testToken)
				adminHandler(t, good, 0, nil).ServeHTTP(w, r)
			}))
			tc.setup(t, f, f.set.Replicas[1].Host)
			c := NewClient(Options{Set: f.set, Token: tok, RootCAs: staticCA(ca), Dial: f.dial, Timeout: 300 * time.Millisecond})
			total, res, ok := c.Stats(context.Background())
			if ok || res[0].Stats == nil || res[0].Error != "" || res[1].Stats != nil || res[1].Error != tc.want ||
				res[1].Replica != "depot-http-1" {
				t.Fatalf("%v %+v", ok, res)
			}
			if total.Total != good.Total {
				t.Fatalf("total %+v", total.Total)
			}
		})
	}
}

// Spec 7.4: no CA, no connection: each replica is unreachable.
func TestNoCA(t *testing.T) {
	f := newFleet(t, 2)
	c := NewClient(Options{Set: f.set, Token: testToken, RootCAs: func() (*x509.CertPool, error) {
		return nil, errors.New("no file")
	}, Dial: f.dial})
	_, res, ok := c.Stats(context.Background())
	if ok || res[0].Error != depotwire.ErrUnreachable || res[1].Error != depotwire.ErrUnreachable {
		t.Fatalf("%+v", res)
	}
}

// Spec 6.6, Spec 7.4: a purge goes to each replica with the same body;
// deleted is the sum of the replicas that answered.
func TestPurge(t *testing.T) {
	ca := newTestCA(t)
	f := newFleet(t, 3)
	var got [3]atomic.Value
	for i, n := range []int64{3, 4} {
		f.serve(t, i, ca.leaf(t, f.set.Replicas[i].Host), adminHandler(t, depotwire.Stats{}, n, &got[i]))
	}
	c := NewClient(Options{Set: f.set, Token: testToken, RootCAs: staticCA(ca), Dial: f.dial})
	n, res, ok := c.Purge(context.Background(), depotwire.PurgeRequest{URL: "https://nodejs.org/dist/index.json"})
	if ok || n != 7 || *res[0].Deleted != 3 || *res[1].Deleted != 4 || res[2].Deleted != nil ||
		res[2].Error != depotwire.ErrUnreachable || res[2].Replica != "depot-http-2" {
		t.Fatalf("%v %d %+v", ok, n, res)
	}
	for i := range 2 {
		if got[i].Load() != `{"url":"https://nodejs.org/dist/index.json"}` {
			t.Fatalf("replica %d body %v", i, got[i].Load())
		}
	}
	f.serve(t, 2, ca.leaf(t, f.set.Replicas[2].Host), adminHandler(t, depotwire.Stats{}, 0, &got[2]))
	n, res, ok = c.Purge(context.Background(), depotwire.PurgeRequest{Host: "nodejs.org"})
	if !ok || n != 7 || *res[2].Deleted != 0 || got[2].Load() != `{"host":"nodejs.org"}` {
		t.Fatalf("%v %d %+v %v", ok, n, res, got[2].Load())
	}
}

// Spec 7.4: the replicas are called in parallel: two slow replicas take
// about one call time, not two.
func TestParallel(t *testing.T) {
	ca := newTestCA(t)
	f := newFleet(t, 2)
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond)
		adminHandler(t, depotwire.Stats{Hosts: map[string]depotwire.Counts{}}, 0, nil).ServeHTTP(w, r)
	})
	for i := range 2 {
		f.serve(t, i, ca.leaf(t, f.set.Replicas[i].Host), slow)
	}
	c := NewClient(Options{Set: f.set, Token: testToken, RootCAs: staticCA(ca), Dial: f.dial})
	start := time.Now()
	if _, _, ok := c.Stats(context.Background()); !ok {
		t.Fatal("not ok")
	}
	if d := time.Since(start); d > 750*time.Millisecond {
		t.Fatalf("took %s", d)
	}
}

// readyHandler answers /readyz with the status in st.
func readyHandler(st *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ProbePath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(int(st.Load()))
	})
}

// Spec 6.7 "Dispatch gates of the depot", gate depot-http: closed until the
// first round ends; closes only when each replica failed 3 checks in a row;
// opens when one replica passes one check; a replica without a DNS record
// fails the check (design choice M2 Q-21 for the first round).
func TestProberGate(t *testing.T) {
	ca := newTestCA(t)
	f := newFleet(t, 2)
	var st0, st1 atomic.Int32
	st0.Store(200)
	st1.Store(503)
	f.serve(t, 0, ca.leaf(t, f.set.Replicas[0].Host), readyHandler(&st0))
	f.serve(t, 1, ca.leaf(t, f.set.Replicas[1].Host), readyHandler(&st1))
	p := NewProber(ProberOptions{Set: f.set, RootCAs: staticCA(ca), Dial: f.dial})
	ctx := context.Background()
	if p.Ready() {
		t.Fatal("open before the first round")
	}
	p.Round(ctx)
	if !p.Ready() {
		t.Fatal("closed after a round with one pass")
	}
	// Replica 0 fails now; replica 1 already fails. Two rounds keep the gate
	// open (replica 0 has 1 and 2 failures), the third closes it.
	st0.Store(503)
	for i := range 3 {
		p.Round(ctx)
		if want := i < 2; p.Ready() != want {
			t.Fatalf("round %d: ready %v", i, p.Ready())
		}
	}
	// One pass of one replica opens the gate at once.
	st1.Store(200)
	p.Round(ctx)
	if !p.Ready() {
		t.Fatal("closed after one pass")
	}
	// A replica without a DNS record fails: remove replica 1, fail replica 0.
	f.remove(1)
	for range ProbeFailures {
		p.Round(ctx)
	}
	if p.Ready() {
		t.Fatal("open with replica 0 failing and replica 1 without a DNS record")
	}
}

// Spec 6.7: a term whose first round fails starts and stays closed; Run
// closes the gate at its start and at its end (a new term starts closed).
func TestProberRun(t *testing.T) {
	ca := newTestCA(t)
	f := newFleet(t, 1)
	var st atomic.Int32
	st.Store(503)
	f.serve(t, 0, ca.leaf(t, f.set.Replicas[0].Host), readyHandler(&st))
	p := NewProber(ProberOptions{Set: f.set, RootCAs: staticCA(ca), Dial: f.dial, Period: 20 * time.Millisecond})
	p.Round(context.Background())
	if p.Ready() {
		t.Fatal("open after a first round that failed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	time.Sleep(100 * time.Millisecond)
	if p.Ready() {
		t.Fatal("open while the replica fails")
	}
	st.Store(200)
	deadline := time.Now().Add(2 * time.Second)
	for !p.Ready() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !p.Ready() {
		t.Fatal("still closed after the replica passes")
	}
	cancel()
	<-done
	if p.Ready() {
		t.Fatal("open after the end of the term")
	}
}

// Spec 6.7: the probe uses the mirror port and the internal CA: a replica
// whose certificate the CA did not sign fails the check.
func TestProberTLS(t *testing.T) {
	ca := newTestCA(t)
	other := newTestCA(t)
	f := newFleet(t, 1)
	var st atomic.Int32
	st.Store(200)
	f.serve(t, 0, other.leaf(t, f.set.Replicas[0].Host), readyHandler(&st))
	p := NewProber(ProberOptions{Set: f.set, RootCAs: staticCA(ca), Dial: f.dial})
	p.Round(context.Background())
	if p.Ready() {
		t.Fatal("open with a certificate of another CA")
	}
	if f.set.MirrorPort != "8443" {
		t.Fatalf("mirror port %s", f.set.MirrorPort)
	}
}
