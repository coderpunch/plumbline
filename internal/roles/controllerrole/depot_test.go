package controllerrole

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/kvadmin"
	"github.com/coderpunch/plumbline/internal/leader"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/platform"
	"github.com/coderpunch/plumbline/internal/queue"
	"github.com/coderpunch/plumbline/internal/tasks"
)

// testCAPEM returns a self-signed CA certificate in PEM.
func testCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

type noActive struct{}

func (noActive) ListActive(context.Context) ([]queue.ActiveJob, error) { return nil, nil }

type noUsers struct{}

func (noUsers) JobUser(context.Context, queue.ActiveJob) (kvadmin.JobUser, bool, error) {
	return kvadmin.JobUser{}, false, nil
}

// depotController loads botYAML with the depot switches kv and http and
// returns a controller with metrics on reg and its depot parts.
func depotController(t *testing.T, kv, http bool) (*controller, *prometheus.Registry, depotParts) {
	t.Helper()
	c, _ := newBotController(t, &fakeDisc{}, platform.Bot{Login: "plumbline[bot]"})
	c.cfg.Depot.KV.Enabled, c.cfg.Depot.HTTP.Enabled = kv, http
	c.cfg.Server.InternalCAFile = "/tls/ca.crt"
	c.cfg.Secrets.ValkeyAdminPassword = config.NewSecret(strings.Repeat("v", 40))
	ca := testCAPEM(t)
	read := func(p string) ([]byte, error) {
		if p == "/tls/ca.crt" {
			return ca, nil
		}
		return nil, fmt.Errorf("%s: no such file", p)
	}
	reg := prometheus.NewPedanticRegistry()
	m, err := metrics.NewController(reg)
	if err != nil {
		t.Fatal(err)
	}
	c.m = m
	common, err := metrics.NewCommon(prometheus.NewRegistry(), metrics.Info{Role: "controller"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := newDepotParts(c.cfg, read, nil, noActive{}, noUsers{}, nil, c, common.TLSCertExpiry)
	if err != nil {
		t.Fatal(err)
	}
	c.depot = d
	return c, reg, d
}

// TestDepotPartsSwitches: Spec 10.4.5 and Spec 6.7 (KV-04 and DH-09 of the
// M2 plan). With depot.kv.enabled false the controller has no depot-kv
// connection and no plumbline_depot_kv_* series, the lifecycle gets no
// KVUsers (M1 behaviour) and the purge task fails at once (M2 Q-10). With
// depot.http.enabled false the gate depot-http stays open. With a switch on,
// the part exists: the depot-http gate starts closed until the first probe
// round of a term (Spec 6.7: fail closed).
func TestDepotPartsSwitches(t *testing.T) {
	for _, tc := range []struct{ kv, http bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		t.Run(fmt.Sprintf("kv=%v http=%v", tc.kv, tc.http), func(t *testing.T) {
			c, reg, d := depotController(t, tc.kv, tc.http)
			if (d.kv != nil) != tc.kv || (d.kvAdmin != nil) != tc.kv || (d.kvCert != nil) != tc.kv {
				t.Errorf("depot-kv parts: monitor %v admin %v cert series %v, want %v",
					d.kv != nil, d.kvAdmin != nil, d.kvCert != nil, tc.kv)
			}
			if got := d.kvUsers() != nil; got != tc.kv {
				t.Errorf("lifecycle KVUsers set: %v, want %v", got, tc.kv)
			}
			if got := d.purgeAdmin() != nil; got != tc.kv {
				t.Errorf("purge admin set: %v, want %v", got, tc.kv)
			}
			if (d.http != nil) != tc.http {
				t.Errorf("depot-http prober: %v, want %v", d.http != nil, tc.http)
			}
			g := d.gates()
			if g.HTTPReady() == tc.http {
				t.Errorf("HTTPReady before the first round: %v, want %v", g.HTTPReady(), !tc.http)
			}
			if g.KVDown() {
				t.Error("KVDown before the first INFO read (Spec 6.9: not down before 2 failed reads)")
			}
			names := map[string]bool{}
			for _, p := range d.termParts() {
				names[p.name] = true
			}
			if names["depot-kv"] != tc.kv || names["depot-http-probe"] != tc.http {
				t.Errorf("term parts %v, want depot-kv %v depot-http-probe %v", names, tc.kv, tc.http)
			}

			c.m.TakeLease(1, metrics.LeaderSets{})
			mfs, err := reg.Gather()
			if err != nil {
				t.Fatal(err)
			}
			kvSeries := false
			for _, mf := range mfs {
				if strings.HasPrefix(mf.GetName(), "plumbline_depot_kv_") {
					kvSeries = true
				}
			}
			if kvSeries != tc.kv {
				t.Errorf("plumbline_depot_kv_* series exported: %v, want %v (Spec 10.4.5)", kvSeries, tc.kv)
			}

			if !tc.kv {
				payload, _ := json.Marshal(tasks.DepotKVPurgePayload{Domain: "coderpunch"})
				err := c.purgeHandler().Handle(context.Background(), tasks.Run{Task: &queue.Task{Payload: payload}})
				if !errors.Is(err, kvadmin.ErrKVOff) {
					t.Errorf("purge with depot-kv off: %v, want ErrKVOff", err)
				}
			}
		})
	}
}

// TestDepotGatesCold: Spec 6.7 cold-L1 rule and Spec 6.9 through the
// dispatch.Depot of the controller: before the first INFO read of a term
// with coldStart.enabled every tenant with a known domain is cold; two
// failed reads make depot-kv down (tenant cap factor); one good read ends
// it.
func TestDepotGatesCold(t *testing.T) {
	c, _, _ := depotController(t, true, false)
	fake := kvadmin.NewFake()
	mon, err := kvadmin.NewMonitor(kvadmin.MonitorOptions{
		Admin: fake, Active: noActive{}, JobUsers: noUsers{}, KV: c.cfg.Depot.KV,
		Domains: map[string]struct{}{"coderpunch": {}}, Metrics: c.m, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	d := depotParts{kv: mon}
	g := d.gates()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	fake.SetDown(true)
	// The lease take and the end of the start-up tasks (Lead).
	d.resetTerm()
	if err := d.coldAfterStartup(func(context.Context, leader.Term) error { return nil })(ctx, leader.Term{}); err != nil {
		t.Fatal(err)
	}
	go func() { done <- mon.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for !g.Cold("coderpunch") {
		if time.Now().After(deadline) {
			t.Fatal("the tenant is not cold at the start of the term")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if g.Cold("other") {
		t.Error("a tenant without a known domain is cold")
	}
	mon.Tick(ctx)
	mon.Tick(ctx)
	if !g.KVDown() {
		t.Error("KVDown after failed INFO reads: false")
	}
	fake.SetDown(false)
	mon.Tick(ctx)
	if g.KVDown() {
		t.Error("KVDown after a good INFO read: true")
	}
	// The job created while cold warms the domain when it ends (Spec 6.7
	// step 4).
	job := uuid.New()
	if err := mon.Create(ctx, job, "coderpunch", "rw", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	mon.JobEnded(job, "coderpunch")
	if g.Cold("coderpunch") {
		t.Error("the tenant is still cold after its first job ended")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// kvCertSeries returns the value of
// plumbline_tls_certificate_expiry_timestamp_seconds{endpoint="depot-kv"}
// on reg, and whether the series exists.
func kvCertSeries(t *testing.T, reg *prometheus.Registry) (float64, bool) {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "plumbline_tls_certificate_expiry_timestamp_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "endpoint" && l.GetValue() == tlsEndpointDepotKV {
					return m.GetGauge().GetValue(), true
				}
			}
		}
	}
	return 0, false
}

// TestKVCertExpiryTerm: Spec 10.4.2 (plumbline_tls_certificate_expiry_
// timestamp_seconds{endpoint="depot-kv"} is the certificate that depot-kv
// sends, reported by the controller, M2 Q-8) and Spec 10.5
// (PlumblineTlsCertificateExpiring takes the min over the replicas). The
// series belongs to the leader term: it is set after a good INFO read of
// the term and removed at the end of the term, so a replica that lost the
// lease does not keep the expiry of an older certificate. A new term exports
// only the value of a handshake that a good read of that term proved.
func TestKVCertExpiryTerm(t *testing.T) {
	c, _, _ := depotController(t, true, false)
	reg := prometheus.NewRegistry()
	common, err := metrics.NewCommon(reg, metrics.Info{Role: "controller"})
	if err != nil {
		t.Fatal(err)
	}
	e1 := time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	e2 := e1.Add(60 * 24 * time.Hour)
	var handshake atomic.Int64 // Unix seconds of the last handshake; 0: none
	cert := &kvCertExpiry{gauge: common.TLSCertExpiry, notAfter: func() (time.Time, bool) {
		s := handshake.Load()
		return time.Unix(s, 0), s != 0
	}}
	fake := kvadmin.NewFake()
	mon, err := kvadmin.NewMonitor(kvadmin.MonitorOptions{
		Admin: certAdmin{Admin: fake, cert: cert}, Active: noActive{}, JobUsers: noUsers{}, KV: c.cfg.Depot.KV,
		Domains: map[string]struct{}{"coderpunch": {}}, Metrics: c.m, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	d := depotParts{kv: mon, kvCert: cert}
	var part termPart
	for _, p := range d.termParts() {
		if p.name == "depot-kv" {
			part = p
		}
	}
	if part.run == nil {
		t.Fatal("no depot-kv term part")
	}
	runTerm := func() (context.CancelFunc, <-chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- part.run(ctx) }()
		return cancel, done
	}
	wait := func(want float64) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if v, ok := kvCertSeries(t, reg); ok && v == want {
				return
			}
			if time.Now().After(deadline) {
				v, ok := kvCertSeries(t, reg)
				t.Fatalf("depot-kv certificate series %v (exists %v), want %v", v, ok, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	end := func(cancel context.CancelFunc, done <-chan error) {
		t.Helper()
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if v, ok := kvCertSeries(t, reg); ok {
			t.Fatalf("depot-kv certificate series %v after the end of the term, want none", v)
		}
	}

	// Term 1: the handshake saw E1; the first good INFO read exports it.
	handshake.Store(e1.Unix())
	cancel, done := runTerm()
	wait(float64(e1.Unix()))
	end(cancel, done)

	// Standby: cert-manager renews the certificate and depot-kv restarts.
	// The former leader sends no command, so no handshake happens, and it
	// exports no series (the value E1 of its last handshake is stale).
	if _, ok := kvCertSeries(t, reg); ok {
		t.Fatal("a standby exports the depot-kv certificate series")
	}

	// Term 2: depot-kv cannot be read yet. The last handshake still holds
	// E1, but no good read of this term proved it: no series.
	fake.SetDown(true)
	cancel, done = runTerm()
	ctx := context.Background()
	mon.Tick(ctx)
	if v, ok := kvCertSeries(t, reg); ok {
		t.Fatalf("depot-kv certificate series %v before a good INFO read of the term, want none", v)
	}
	// The reconnect of the term makes a new handshake with E2; the good
	// read exports it.
	handshake.Store(e2.Unix())
	fake.SetDown(false)
	mon.Tick(ctx)
	wait(float64(e2.Unix()))
	end(cancel, done)
}

// TestTermGovernorBetweenTerms: the dispatcher and the lifecycle controller
// keep the holder of the term governor; without a term every call does
// nothing and never blocks (Spec 6.9: a failed read never blocks dispatch).
func TestTermGovernorBetweenTerms(t *testing.T) {
	var g termGovernor
	ctx := context.Background()
	g.RefreshStale(ctx, []int64{1})
	if w := g.Waiting(); w != nil {
		t.Errorf("Waiting between terms = %v, want nil", w)
	}
	g.SecondaryHold(ctx, uuid.New(), 1, "rate-limit-exceeded")
	g.AfterJob(uuid.New(), 1, 2)
	g.BeforePod(ctx, uuid.New(), 1, 2)
	g.AfterPod(ctx, uuid.New(), 1, 2)
}

// TestColdMarkBeforeFirstPass: Spec 6.7 cold-L1 rule details ("With
// depot.kv.coldStart.enabled: true, all domains are cold from the start of a
// leader term until the first good INFO read"), step 3 ("For a cold domain,
// the dispatcher allows one active job") and step 4, M2 Q-4 (review finding
// m2r4-kv-KV-R4-1). The earlier term left every domain warm. The cold mark
// of the new term is set when the start-up tasks end, before any part of
// step F starts, so the first pass of the dispatcher sees the tenant cold
// whatever part of step F the scheduler runs first. The monitor that starts
// later in step F keeps the job of that pass as "that first job": its end
// makes the domain warm.
func TestColdMarkBeforeFirstPass(t *testing.T) {
	for _, coldStart := range []bool{true, false} {
		t.Run(fmt.Sprintf("coldStart=%v", coldStart), func(t *testing.T) {
			c, _, _ := depotController(t, true, false)
			kv := c.cfg.Depot.KV
			kv.ColdStart = config.ColdStart{Enabled: coldStart, MaxWait: 15 * time.Minute}
			fake := kvadmin.NewFake()
			mon, err := kvadmin.NewMonitor(kvadmin.MonitorOptions{
				Admin: fake, Active: noActive{}, JobUsers: noUsers{}, KV: kv,
				Domains: map[string]struct{}{"coderpunch": {}}, Metrics: c.m, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			})
			if err != nil {
				t.Fatal(err)
			}
			d := depotParts{kv: mon}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// The earlier term: its first job warms the domain.
			d.resetTerm()
			if err := d.coldAfterStartup(func(context.Context, leader.Term) error { return nil })(ctx, leader.Term{}); err != nil {
				t.Fatal(err)
			}
			first := uuid.New()
			if err := mon.Create(ctx, first, "coderpunch", "rw", strings.Repeat("a", 64)); err != nil {
				t.Fatal(err)
			}
			mon.JobEnded(first, "coderpunch")
			if d.gates().Cold("coderpunch") {
				t.Fatal("the domain is cold at the end of the earlier term")
			}

			// The next term, built as Lead builds it. The dispatcher part
			// runs its first pass before the depot-kv part starts.
			var monitor termPart
			for _, p := range d.termParts() {
				if p.name == "depot-kv" {
					monitor = p
				}
			}
			if monitor.run == nil {
				t.Fatal("no depot-kv term part")
			}
			job := uuid.New()
			seen := make(chan bool, 1)
			parts := []termPart{{"dispatcher", func(ctx context.Context) error {
				cold := d.gates().Cold("coderpunch")
				if cold {
					// The one job of the cold domain (step 3).
					if err := mon.Create(ctx, job, "coderpunch", "rw", strings.Repeat("b", 64)); err != nil {
						return err
					}
				}
				seen <- cold
				return monitor.run(ctx)
			}}}
			life := termPart{"lifecycle", func(ctx context.Context) error { <-ctx.Done(); return nil }}
			startup := d.coldAfterStartup(func(context.Context, leader.Term) error { return nil })
			d.resetTerm()
			done := make(chan error, 1)
			go func() {
				done <- leadTerm(ctx, leader.Term{}, slog.New(slog.NewTextHandler(io.Discard, nil)),
					backoff{min: time.Millisecond, max: time.Millisecond}, func(context.Context) error { return nil },
					life, startup, parts)
			}()
			var cold bool
			select {
			case cold = <-seen:
			case err := <-done:
				t.Fatalf("the term ended early: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("step F did not start")
			}
			if cold != coldStart {
				t.Fatalf("Cold at the first pass of the term = %v, want %v", cold, coldStart)
			}
			if coldStart {
				// The first good INFO read of the monitor keeps the mark and
				// the job of the first pass.
				deadline := time.Now().Add(5 * time.Second)
				for !slices.Contains(fake.Calls(), "ACL USERS") {
					if time.Now().After(deadline) {
						t.Fatal("no INFO read after the monitor started")
					}
					time.Sleep(5 * time.Millisecond)
				}
				if !d.gates().Cold("coderpunch") {
					t.Fatal("the domain is warm before its first job of the term ended")
				}
				mon.JobEnded(job, "coderpunch")
				if d.gates().Cold("coderpunch") {
					t.Error("the domain is still cold after the job of the first pass ended (Spec 6.7 step 4)")
				}
			}
			cancel()
			if err := <-done; err != nil {
				t.Errorf("leadTerm = %v, want nil at the end of the term", err)
			}
		})
	}
}
