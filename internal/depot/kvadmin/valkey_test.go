package kvadmin_test

// The tests of this file need a Valkey server: kvtest.Start skips them
// without the build tag integration (Spec 13.1.5) and, locally, without
// Docker.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/valkey-io/valkey-go"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/kvadmin"
	"github.com/coderpunch/plumbline/internal/depot/kvtest"
	"github.com/coderpunch/plumbline/internal/jobconfig"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/model"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

func adminClient(t *testing.T, s *kvtest.Server) *kvadmin.Client {
	t.Helper()
	c := kvadmin.New(kvadmin.Options{Address: s.Address, User: kvtest.AdminUser, Password: s.AdminPassword, RootCAs: s.Pool})
	t.Cleanup(c.Close)
	return c
}

// jobClient connects as a job user the way the Renovate client does: RESP 2,
// AUTH <user> <password>, then CLIENT SETINFO, whose refusal both clients
// ignore (Spec 6.3).
func jobClient(s *kvtest.Server, user, password string) (valkey.Client, error) {
	host, _, _ := net.SplitHostPort(s.Address)
	return valkey.NewClient(valkey.ClientOption{
		InitAddress: []string{s.Address}, Username: user, Password: password,
		TLSConfig:         &tls.Config{RootCAs: s.RootCAs, ServerName: host, MinVersion: tls.VersionTLS12},
		ForceSingleClient: true, DisableCache: true, AlwaysRESP2: true, DisableRetry: true,
	})
}

func mustJobClient(t *testing.T, s *kvtest.Server, user, password string) valkey.Client {
	t.Helper()
	c, err := jobClient(s, user, password)
	if err != nil {
		t.Fatalf("connecting as %s: %v", user, err)
	}
	t.Cleanup(c.Close)
	return c
}

func isNoPerm(err error) bool {
	ve, ok := valkey.IsValkeyErr(err)
	return ok && strings.HasPrefix(ve.Error(), "NOPERM")
}

func setUser(t *testing.T, c *kvadmin.Client, id uuid.UUID, domain, access, password string) {
	t.Helper()
	rules, err := kvadmin.UserRules(domain, access, config.DefaultJobCommands(), kvadmin.PasswordHash(password))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetUser(context.Background(), kvadmin.UserName(id), rules); err != nil {
		t.Fatal(err)
	}
}

func newPassword(t *testing.T) string {
	t.Helper()
	pw, err := jobconfig.NewKVPassword()
	if err != nil {
		t.Fatal(err)
	}
	return pw
}

// IT-12 (C-6, M2 Q-9): the controller client works with exactly the admin
// ACL line of Spec 6.2 and the valkey-go options of kvadmin: INFO, ACL
// SETUSER, ACL USERS, ACL DELUSER (a missing user is no error), and EVAL with
// SCAN and UNLINK. It reads the expiry of the server certificate.
func TestIT12AdminConnection(t *testing.T) {
	s := kvtest.Start(t)
	c := adminClient(t, s)
	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil {
		t.Fatalf("INFO with the admin ACL line: %v", err)
	}
	if info.RunID == "" || info.MaxMemory != 64<<20 {
		t.Errorf("INFO = %+v", info)
	}
	if na, ok := c.PeerNotAfter(); !ok || na.Before(time.Now()) {
		t.Errorf("PeerNotAfter = %v, %v", na, ok)
	}
	id := uuid.New()
	setUser(t, c, id, "t1", jobconfig.KVReadWrite, newPassword(t))
	users, err := c.Users(ctx)
	if err != nil || !slices.Contains(users, kvadmin.UserName(id)) || !slices.Contains(users, kvtest.AdminUser) {
		t.Fatalf("ACL USERS = %v, %v", users, err)
	}
	seedKeys(t, s, c, "t1", 1)
	if next, names, err := c.NamesPage(ctx, 0, "plb:t1:*", 1000); err != nil || next != 0 || len(names) != 1 ||
		names[0].Start != "plb:t1:datasource-npm:cache-provider-k00000" {
		t.Errorf("EVAL with SCAN: %d, %+v, %v", next, names, err)
	}
	if next, n, err := c.PurgePage(ctx, 0, "plb:t1:*", 1000); err != nil || next != 0 || n != 1 {
		t.Errorf("EVAL with SCAN and UNLINK: %d, %d, %v", next, n, err)
	}
	if err := c.DelUser(ctx, kvadmin.UserName(id)); err != nil {
		t.Fatal(err)
	}
	if err := c.DelUser(ctx, kvadmin.UserName(id)); err != nil {
		t.Errorf("ACL DELUSER of a missing user: %v", err)
	}
}

// IT-12 (Spec 6.3): a read-and-write job user reads and writes the keys of
// its prefix only; a read-only user only reads (NOPERM on SET and DEL, test
// V3 behaviour); a second ACL SETUSER of the same user makes the old password
// fail (resetpass, M2 Q-1); a deleted user cannot connect.
func TestIT12JobUsers(t *testing.T) {
	s := kvtest.Start(t)
	admin := adminClient(t, s)
	ctx := context.Background()

	rw, rwPW := uuid.New(), newPassword(t)
	setUser(t, admin, rw, "t1", jobconfig.KVReadWrite, rwPW)
	c := mustJobClient(t, s, kvadmin.UserName(rw), rwPW)
	if err := c.Do(ctx, c.B().Set().Key("plb:t1:datasource-npm-x").Value("v").ExSeconds(60).Build()).Error(); err != nil {
		t.Fatalf("SET of the own prefix: %v", err)
	}
	if v, err := c.Do(ctx, c.B().Get().Key("plb:t1:datasource-npm-x").Build()).ToString(); err != nil || v != "v" {
		t.Errorf("GET = %q, %v", v, err)
	}
	if err := c.Do(ctx, c.B().Ping().Build()).Error(); err != nil {
		t.Errorf("PING: %v", err)
	}
	if err := c.Do(ctx, c.B().Keys().Pattern("*").Build()).Error(); !isNoPerm(err) {
		t.Errorf("KEYS: %v, want NOPERM", err)
	}
	if err := c.Do(ctx, c.B().Get().Key("plb:t1x:a").Build()).Error(); !isNoPerm(err) {
		t.Errorf("GET of plb:t1x: %v, want NOPERM", err)
	}

	ro, roPW := uuid.New(), newPassword(t)
	setUser(t, admin, ro, "t1", jobconfig.KVReadOnly, roPW)
	r := mustJobClient(t, s, kvadmin.UserName(ro), roPW)
	if v, err := r.Do(ctx, r.B().Get().Key("plb:t1:datasource-npm-x").Build()).ToString(); err != nil || v != "v" {
		t.Errorf("read-only GET = %q, %v", v, err)
	}
	if err := r.Do(ctx, r.B().Set().Key("plb:t1:datasource-npm-y").Value("v").ExSeconds(60).Build()).Error(); !isNoPerm(err) {
		t.Errorf("read-only SET: %v, want NOPERM", err)
	}
	if err := r.Do(ctx, r.B().Del().Key("plb:t1:datasource-npm-x").Build()).Error(); !isNoPerm(err) {
		t.Errorf("read-only DEL: %v, want NOPERM", err)
	}

	// Spec 6.3: after a second ACL SETUSER the old password does not work.
	newPW := newPassword(t)
	setUser(t, admin, rw, "t1", jobconfig.KVReadWrite, newPW)
	if c2, err := jobClient(s, kvadmin.UserName(rw), rwPW); err == nil {
		c2.Close()
		t.Error("the old password works after the second ACL SETUSER")
	}
	mustJobClient(t, s, kvadmin.UserName(rw), newPW)

	if err := admin.DelUser(ctx, kvadmin.UserName(ro)); err != nil {
		t.Fatal(err)
	}
	if c3, err := jobClient(s, kvadmin.UserName(ro), roPW); err == nil {
		c3.Close()
		t.Error("a deleted user can connect")
	}
}

// ST-11 (NFR-ISO-005, Spec 6.3 rule I1): a job user of tenant A gets NOPERM
// on a key of tenant B, read and write, and on a key of another credential
// set of tenant A.
func TestST11CrossTenant(t *testing.T) {
	s := kvtest.Start(t)
	admin := adminClient(t, s)
	ctx := context.Background()
	a, b := uuid.New(), uuid.New()
	aPW, bPW := newPassword(t), newPassword(t)
	setUser(t, admin, a, "tenant-a", jobconfig.KVReadWrite, aPW)
	setUser(t, admin, b, "tenant-b", jobconfig.KVReadWrite, bPW)
	cb := mustJobClient(t, s, kvadmin.UserName(b), bPW)
	if err := cb.Do(ctx, cb.B().Set().Key("plb:tenant-b:preset-x").Value("secret").ExSeconds(60).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	ca := mustJobClient(t, s, kvadmin.UserName(a), aPW)
	for _, cmd := range []valkey.Completed{
		ca.B().Get().Key("plb:tenant-b:preset-x").Build(),
		ca.B().Set().Key("plb:tenant-b:preset-x").Value("false").ExSeconds(60).Build(),
		ca.B().Del().Key("plb:tenant-b:preset-x").Build(),
		ca.B().Get().Key("plb:tenant-a.cs0123456789ab:preset-x").Build(),
	} {
		if err := ca.Do(ctx, cmd).Error(); !isNoPerm(err) {
			t.Errorf("%v: %v, want NOPERM", cmd.Commands(), err)
		}
	}
	if v, err := cb.Do(ctx, cb.B().Get().Key("plb:tenant-b:preset-x").Build()).ToString(); err != nil || v != "secret" {
		t.Errorf("the key of tenant B changed: %q %v", v, err)
	}
}

// seedKeys writes n keys of the prefix with a read-and-write user of the
// domain (the admin user has no SET).
func seedKeys(t *testing.T, s *kvtest.Server, admin *kvadmin.Client, domain string, n int) {
	t.Helper()
	id, pw := uuid.New(), newPassword(t)
	setUser(t, admin, id, domain, jobconfig.KVReadWrite, pw)
	c := mustJobClient(t, s, kvadmin.UserName(id), pw)
	cmds := make(valkey.Commands, 0, n)
	for i := range n {
		cmds = append(cmds, c.B().Set().Key(fmt.Sprintf("plb:%s:datasource-npm:cache-provider-k%05d", domain, i)).Value("v").ExSeconds(600).Build())
	}
	for _, r := range c.DoMulti(context.Background(), cmds...) {
		if err := r.Error(); err != nil {
			t.Fatal(err)
		}
	}
	if err := admin.DelUser(context.Background(), kvadmin.UserName(id)); err != nil {
		t.Fatal(err)
	}
}

func countKeys(t *testing.T, admin *kvadmin.Client, domain string) int64 {
	t.Helper()
	got, err := kvadmin.CountNamespaces(context.Background(), admin, domain)
	if err != nil {
		t.Fatal(err)
	}
	return got.Total
}

// IT-13 depot-kv part (Spec 6.5, Spec 7.4): the task depot-kv-purge deletes
// all keys of plb:<domainId>: page by page, and only those;
// plb:<domainId>.cs<hex>: and plb:<domainId>x: stay. The key count of Spec
// 6.10 step 9 reads the same keys by namespace.
func TestIT13KVPurge(t *testing.T) {
	s := kvtest.Start(t)
	admin := adminClient(t, s)
	seedKeys(t, s, admin, "a", 2500)
	seedKeys(t, s, admin, "a.cs0123456789ab", 5)
	seedKeys(t, s, admin, "ab", 5)
	kc, err := kvadmin.CountNamespaces(context.Background(), admin, "a")
	if err != nil || kc.Total != 2500 || kc.Namespaces["datasource-npm:cache-provider"] != 2500 {
		t.Fatalf("key count %+v, %v", kc, err)
	}
	// A page ends after 1000 names, and after 1000 steps without a name, so
	// that depot-kv answers its other clients.
	if next, names, err := admin.NamesPage(context.Background(), 0, "plb:a:*", 1000); err != nil || next == 0 || len(names) < 1000 || len(names) > 1100 {
		t.Errorf("a page of 1000 names: %d names, cursor %d, %v", len(names), next, err)
	}
	seedKeys(t, s, admin, "b", 20_000)
	if next, names, err := admin.NamesPage(context.Background(), 0, "plb:c:*", 1000); err != nil || next == 0 || len(names) != 0 {
		t.Errorf("a page of 1000 steps: %d names, cursor %d, %v", len(names), next, err)
	}
	var logs bytes.Buffer
	h := kvadmin.PurgeHandler(kvadmin.PurgeOptions{Admin: admin, Known: map[string]struct{}{"a": {}},
		Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	payload, _ := json.Marshal(tasks.DepotKVPurgePayload{Domain: "a"})
	if err := h.Handle(context.Background(), tasks.Run{Task: &queue.Task{Action: model.TaskDepotKVPurge, Payload: payload}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), `"deleted":2500`) {
		t.Errorf("log %s", logs.String())
	}
	for d, want := range map[string]int64{"a": 0, "a.cs0123456789ab": 5, "ab": 5, "b": 20_000} {
		if got := countKeys(t, admin, d); got != want {
			t.Errorf("keys of %s after the purge: %d, want %d", d, got, want)
		}
	}
}

// allocated returns the bytes that the process allocates while f runs.
func allocated(f func()) uint64 {
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	f()
	runtime.ReadMemStats(&m1)
	return m1.TotalAlloc - m0.TotalAlloc
}

// Spec 6.5, Spec 6.10 step 9 and Spec 6.2 with a real Valkey: a job stores 31
// keys with names of 1 MiB and 4 MiB. No name goes to the controller: the key
// count and the purge allocate less than 5 MiB, beside the list of the hashes.
// The purge deletes all keys, and depot-kv never holds copies of all names. A
// string above proto-max-bulk-len does not get into depot-kv.
func TestIT13KVPurgeLongNames(t *testing.T) {
	s := kvtest.Start(t)
	admin := adminClient(t, s)
	ctx := context.Background()
	id, pw := uuid.New(), newPassword(t)
	setUser(t, admin, id, "a", jobconfig.KVReadWrite, pw)
	c := mustJobClient(t, s, kvadmin.UserName(id), pw)
	for i := range 31 {
		size := 1 << 20
		if i == 0 {
			size = 4 << 20
		}
		if err := c.Do(ctx, c.B().Set().Key(fmt.Sprintf("plb:a:preset-%d%s", i, strings.Repeat("k", size))).Value("v").ExSeconds(600).Build()).Error(); err != nil {
			t.Fatal(err)
		}
	}
	const hashes = 2_000_000 * 8
	if n := allocated(func() {
		if kc, err := kvadmin.CountNamespaces(ctx, admin, "a"); err != nil || kc.Total != 31 || kc.Namespaces["preset"] != 31 {
			t.Errorf("key count %+v, %v, want 31 keys of preset", kc, err)
		}
	}); n > hashes+5<<20 {
		t.Errorf("the key count allocated %d bytes", n)
	}
	// A page also ends at 1 MiB of names.
	if next, names, err := admin.NamesPage(ctx, 0, "plb:a:*", 1000); err != nil || next == 0 || len(names) > 15 {
		t.Errorf("a page of 1 MiB of names: %d names, cursor %d, %v", len(names), next, err)
	}
	var logs bytes.Buffer
	h := kvadmin.PurgeHandler(kvadmin.PurgeOptions{Admin: admin, Known: map[string]struct{}{"a": {}}, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	if n := allocated(func() {
		if err := h.Handle(ctx, tasks.Run{Task: &queue.Task{Action: model.TaskDepotKVPurge, Payload: json.RawMessage(`{"domain":"a"}`)}}); err != nil {
			t.Errorf("purge of long names: %v", err)
		}
	}); n > 5<<20 {
		t.Errorf("the purge allocated %d bytes", n)
	}
	if !strings.Contains(logs.String(), `"deleted":31`) || countKeys(t, admin, "a") != 0 {
		t.Errorf("log %s, want 31 deleted keys and none left", logs.String())
	}
	raw := mustJobClient(t, s, kvtest.AdminUser, s.AdminPassword)
	info, err := raw.Do(ctx, raw.B().Info().Section("memory").Build()).ToString()
	if err != nil {
		t.Fatal(err)
	}
	_, peak, _ := strings.Cut(info, "used_memory_peak:")
	peak, _, _ = strings.Cut(peak, "\r\n")
	if n, err := strconv.Atoi(peak); err != nil || n > 64<<20 {
		t.Errorf("depot-kv used %q bytes at its peak (%v), want at most 64 MiB", peak, err)
	}
	// The largest value has 16 MiB. For one byte more, Valkey closes the
	// connection when it reads the length, before the value.
	set := func(size int) error {
		return c.Do(ctx, c.B().Set().Key("plb:a:x").Value(strings.Repeat("v", size)).ExSeconds(60).Build()).Error()
	}
	if err := set(16 << 20); err != nil {
		t.Errorf("SET of a value of 16 MiB: %v", err)
	}
	err = set(16<<20 + 1)
	if _, answer := valkey.IsValkeyErr(err); err == nil || answer && !strings.Contains(err.Error(), "bulk length") {
		t.Errorf("SET of a value above 16 MiB: %v, want a closed connection", err)
	}
}

type activeList []queue.ActiveJob

func (a activeList) ListActive(context.Context) ([]queue.ActiveJob, error) { return a, nil }

type secretUsers map[uuid.UUID]kvadmin.JobUser

func (s secretUsers) JobUser(_ context.Context, j queue.ActiveJob) (kvadmin.JobUser, bool, error) {
	u, ok := s[j.JobID]
	return u, ok, nil
}

// IT-12 and the IT-14 cold-L1 part (Spec 6.3, Spec 6.7, Spec 6.9): against
// a real Valkey, the Monitor makes a job user; after a restart (new run_id)
// it creates the user again with the password of the job Secret, so the job
// connects again, and the domain is cold; a stopped server is down after 2
// failed reads and up after one good read.
func TestMonitorValkeyRestart(t *testing.T) {
	s := kvtest.Start(t)
	admin := adminClient(t, s)
	reg := prometheus.NewRegistry()
	m, err := metrics.NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	m.TakeLease(1, metrics.LeaderSets{})
	id, pw := uuid.New(), newPassword(t)
	users := secretUsers{id: {DomainID: "coderpunch", Access: jobconfig.KVReadWrite, Password: pw}}
	kv := config.DepotKV{Enabled: true, JobCommands: config.DefaultJobCommands(), InfoInterval: time.Hour,
		ColdStart: config.ColdStart{Enabled: true, MaxWait: 15 * time.Minute}}
	mon, err := kvadmin.NewMonitor(kvadmin.MonitorOptions{
		Admin: admin, Active: activeList{{JobID: id, State: model.JobRunning}}, JobUsers: users, KV: kv,
		Domains: map[string]struct{}{"coderpunch": {}}, Metrics: m, CallTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	mon.Tick(ctx)
	if err := mon.Create(ctx, id, "coderpunch", jobconfig.KVReadWrite, pw); err != nil {
		t.Fatal(err)
	}
	mustJobClient(t, s, kvadmin.UserName(id), pw)

	if mon.Cold("coderpunch") {
		t.Error("cold before the restart")
	}
	s.Restart(t)
	// The first read after the restart can fail on the old connection
	// (EOF); one failed read is not down, and the next read sees the new
	// run_id.
	tickUntil(t, mon, func() bool { return mon.Cold("coderpunch") })
	mustJobClient(t, s, kvadmin.UserName(id), pw)
	if !mon.Cold("coderpunch") {
		t.Error("not cold after the restart")
	}

	s.Stop(t)
	mon.Tick(ctx)
	mon.Tick(ctx)
	if !mon.Down() {
		t.Error("not down after 2 failed reads of a stopped depot-kv")
	}
	s.Restart(t)
	tickUntil(t, mon, func() bool { return !mon.Down() })
	mustJobClient(t, s, kvadmin.UserName(id), pw)
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() == "plumbline_depot_kv_restarts_total" {
			if got := mf.GetMetric()[0].GetCounter().GetValue(); got != 2 {
				t.Errorf("restarts = %v, want 2", got)
			}
		}
	}
}

// tickUntil reads INFO until cond holds, at most 20 s.
func tickUntil(t *testing.T, mon *kvadmin.Monitor, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		mon.Tick(context.Background())
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the condition does not hold after 20 s of INFO reads")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// otherCAPEM returns the PEM of a CA that did not sign the leaf of depot-kv.
func otherCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// Spec 11.8.5 rule 3 and the CA change steps 3 to 5: the admin connection
// reads server.internalCaFile again for each connect and each reconnect of
// one Client. A depot-kv restarted with a leaf of a CA that the file did
// not hold at the start of the controller is reached without a controller
// restart once the file holds that CA.
func TestAdminConnectionCAFileChange(t *testing.T) {
	s := kvtest.Start(t)
	file := filepath.Join(t.TempDir(), "ca.crt")
	write := func(b ...[]byte) {
		t.Helper()
		if err := os.WriteFile(file, bytes.Join(b, nil), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	other := otherCAPEM(t)
	write(other)
	c := kvadmin.New(kvadmin.Options{Address: s.Address, User: kvtest.AdminUser, Password: s.AdminPassword,
		RootCAs: kvadmin.FileCA(file, nil)})
	t.Cleanup(c.Close)
	ctx := context.Background()
	if _, err := c.Info(ctx); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("INFO without the CA of depot-kv: %v, want a certificate error", err)
	}
	write(other, s.CA)
	if _, err := c.Info(ctx); err != nil {
		t.Fatalf("INFO after the CA file got the CA: %v", err)
	}

	// A reconnect of the same valkey-go client reads the file again.
	write(other)
	s.Restart(t)
	sawCertErr := false
	for i := 0; i < 20 && !sawCertErr; i++ {
		_, err := c.Info(ctx)
		if err == nil {
			t.Fatal("INFO succeeded with a CA file without the CA of depot-kv")
		}
		sawCertErr = strings.Contains(err.Error(), "certificate")
		time.Sleep(100 * time.Millisecond)
	}
	if !sawCertErr {
		t.Error("no certificate error on the reconnect")
	}
	write(other, s.CA)
	deadline := time.Now().Add(20 * time.Second)
	for {
		_, err := c.Info(ctx)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("INFO after the CA file changed back: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
