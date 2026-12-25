package oidcdisc

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	gooidc "github.com/coreos/go-oidc/v3/oidc"

	fakeoidc "github.com/coderpunch/plumbline/internal/testfake/oidc"
)

// clock is a settable time for the backoff and the refetch interval.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newDisc(p *fakeoidc.Provider, c *clock) *Discovery {
	return New(Options{Issuer: p.Issuer(), HTTPClient: p.Client(), Now: c.Now})
}

func count(p *fakeoidc.Provider, path string) int {
	n := 0
	for _, r := range p.Requests() {
		if r.Path == path {
			n++
		}
	}
	return n
}

var cfg = gooidc.Config{ClientID: "plumbline", SupportedSigningAlgs: []string{"RS256", "RS384", "ES256"}}

// Spec 8.5 "Plumbline runs the discovery at the first need ... and tries
// again with a backoff after a failure"; a discovery fault is a
// *FaultError, never an invalid token (M4 critic C-11).
func TestLazyDiscoveryAndBackoff(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{})
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	d := newDisc(p, c)
	if len(p.Requests()) != 0 {
		t.Fatal("New made a call")
	}
	if _, ok := d.EndSessionOrigin(); ok {
		t.Fatal("an end-session origin before the discovery")
	}
	p.FailNext(fakeoidc.EndpointDiscovery, 503, 503)
	ctx := context.Background()
	_, err := d.Metadata(ctx)
	var fe *FaultError
	if !errors.As(err, &fe) || !IsFault(err) {
		t.Fatalf("first failure: %v", err)
	}
	// Within the backoff of 1 s: no call.
	if _, err := d.Metadata(ctx); !IsFault(err) || count(p, fakeoidc.EndpointDiscovery) != 1 {
		t.Fatalf("within the backoff: %v, %d calls", err, count(p, fakeoidc.EndpointDiscovery))
	}
	c.Add(time.Second)
	if _, err := d.Metadata(ctx); !IsFault(err) || count(p, fakeoidc.EndpointDiscovery) != 2 {
		t.Fatalf("second failure: %v", err)
	}
	// The backoff doubles to 2 s.
	c.Add(time.Second)
	if _, err := d.Metadata(ctx); !IsFault(err) || count(p, fakeoidc.EndpointDiscovery) != 2 {
		t.Fatal("a call within the doubled backoff")
	}
	c.Add(time.Second)
	m, err := d.Metadata(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m.EndSession != p.Issuer()+fakeoidc.EndpointLogout || len(m.Algs) != 3 || m.Endpoint.TokenURL != p.Issuer()+fakeoidc.EndpointToken {
		t.Fatalf("metadata %+v", m)
	}
	if o, ok := d.EndSessionOrigin(); !ok || o != p.Server.URL {
		t.Fatalf("origin %q %v", o, ok)
	}
	if _, err := d.Metadata(ctx); err != nil || count(p, fakeoidc.EndpointDiscovery) != 3 {
		t.Fatal("the metadata is not cached")
	}
}

func TestBackoffValues(t *testing.T) {
	for n, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 7: time.Minute, 50: time.Minute} {
		if got := backoff(n); got != want {
			t.Errorf("backoff(%d) = %v, want %v", n, got, want)
		}
	}
}

// Spec 8.5: no algorithm list in the discovery document means RS256 (the
// verifier default); only asymmetric algorithms are kept.
func TestAlgsFromDiscovery(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{OmitAlgs: true, NoEndSession: true})
	d := newDisc(p, &clock{t: time.Now()})
	m, err := d.Metadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.Algs != nil || m.EndSession != "" {
		t.Fatalf("metadata %+v", m)
	}
	if _, ok := d.EndSessionOrigin(); ok {
		t.Fatal("an origin without end_session_endpoint")
	}
}

// Spec 8.5: "It gets the JWKS again when a token has an unknown key ID, at
// most one time each 10 s ... In that interval, a token with an unknown key
// ID fails."
func TestRefetchLimit(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{})
	c := &clock{t: time.Now()}
	d := newDisc(p, c)
	ctx := context.Background()
	mint := func(o fakeoidc.MintOptions) string {
		raw, err := p.Mint(fakeoidc.Claims{"sub": "s"}, o)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if _, err := d.Verify(ctx, mint(fakeoidc.MintOptions{}), cfg); err != nil {
		t.Fatal(err)
	}
	if n := p.JWKSFetches(); n != 1 {
		t.Fatalf("fetches %d", n)
	}
	// A wrong signature with a known kid: invalid, no fetch.
	if _, err := d.Verify(ctx, mint(fakeoidc.MintOptions{WrongKey: true}), cfg); err == nil || IsFault(err) {
		t.Fatalf("wrong key: %v", err)
	}
	// Unknown kids within 10 s of the first fetch: invalid, no fetch.
	for range 20 {
		if _, err := d.Verify(ctx, mint(fakeoidc.MintOptions{Kid: "attacker"}), cfg); err == nil || IsFault(err) {
			t.Fatalf("unknown kid: %v", err)
		}
	}
	if n := p.JWKSFetches(); n != 1 {
		t.Fatalf("fetches after unknown kids %d", n)
	}
	// After the rotation, the new kid fails until 10 s passed ...
	if _, err := p.RotateKey("RS256"); err != nil {
		t.Fatal(err)
	}
	rotated := mint(fakeoidc.MintOptions{})
	c.Add(9 * time.Second)
	if _, err := d.Verify(ctx, rotated, cfg); err == nil || IsFault(err) {
		t.Fatalf("rotated within the interval: %v", err)
	}
	// ... then one fetch gets the new key.
	c.Add(time.Second)
	if _, err := d.Verify(ctx, rotated, cfg); err != nil {
		t.Fatalf("rotated after the interval: %v", err)
	}
	if n := p.JWKSFetches(); n != 2 {
		t.Fatalf("fetches after the rotation %d", n)
	}
	// Many parallel callers with an unknown kid after the interval: one
	// fetch.
	c.Add(time.Minute)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { _, _ = d.Verify(ctx, mint(fakeoidc.MintOptions{Kid: "other"}), cfg) })
	}
	wg.Wait()
	if n := p.JWKSFetches(); n != 3 {
		t.Fatalf("fetches after parallel unknown kids %d", n)
	}
}

// M4 critic C-11: a key fetch failure is a fault, not an invalid token.
func TestJWKSFaults(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{})
	c := &clock{t: time.Now()}
	d := newDisc(p, c)
	ctx := context.Background()
	raw, _ := p.Mint(fakeoidc.Claims{"sub": "s"}, fakeoidc.MintOptions{})
	p.FailNext(fakeoidc.EndpointJWKS, http.StatusBadGateway)
	if _, err := d.Verify(ctx, raw, cfg); !IsFault(err) {
		t.Fatalf("first JWKS fetch failed: %v", err)
	}
	// Within the backoff: a fault without a fetch.
	if _, err := d.Verify(ctx, raw, cfg); !IsFault(err) || p.JWKSFetches() != 1 {
		t.Fatalf("within the backoff: %v %d", err, p.JWKSFetches())
	}
	c.Add(time.Second)
	if _, err := d.Verify(ctx, raw, cfg); err != nil {
		t.Fatal(err)
	}
	// A cached key set and a failed refetch for an unknown kid: a fault.
	c.Add(time.Minute)
	p.FailNext(fakeoidc.EndpointJWKS, http.StatusServiceUnavailable)
	other, _ := p.Mint(fakeoidc.Claims{"sub": "s"}, fakeoidc.MintOptions{Kid: "new"})
	if _, err := d.Verify(ctx, other, cfg); !IsFault(err) {
		t.Fatalf("failed refetch: %v", err)
	}
	// Spec 8.1 (a JWKS that Plumbline cannot get is a fault, never 401):
	// in the refetch interval after the failed fetch, the same kid stays a
	// fault, and no fetch runs.
	c.Add(9 * time.Second)
	if _, err := d.Verify(ctx, other, cfg); !IsFault(err) || p.JWKSFetches() != 3 {
		t.Fatalf("within the interval after a failed refetch: %v %d", err, p.JWKSFetches())
	}
	// After the interval a new fetch runs; it works, and the kid is
	// unknown: not valid, not a fault.
	c.Add(time.Second)
	if _, err := d.Verify(ctx, other, cfg); err == nil || IsFault(err) || p.JWKSFetches() != 4 {
		t.Fatalf("after the interval: %v %d", err, p.JWKSFetches())
	}
	// In the interval after a fetch that worked, an unknown kid is not
	// valid (Spec 8.5) and not a fault.
	if _, err := d.Verify(ctx, other, cfg); err == nil || IsFault(err) || p.JWKSFetches() != 4 {
		t.Fatalf("within the interval after a working refetch: %v %d", err, p.JWKSFetches())
	}
	// The cached keys still verify.
	if _, err := d.Verify(ctx, raw, cfg); err != nil {
		t.Fatal(err)
	}
	// A discovery fault in Verify.
	q := fakeoidc.Start(t, fakeoidc.Config{})
	q.FailNext(fakeoidc.EndpointDiscovery, 500)
	if _, err := newDisc(q, c).Verify(ctx, raw, cfg); !IsFault(err) {
		t.Fatalf("discovery fault: %v", err)
	}
}

// Spec 8.5: "with a background try at the start".
func TestWarm(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{})
	p.FailNext(fakeoidc.EndpointDiscovery, 503)
	d := New(Options{Issuer: p.Issuer(), HTTPClient: p.Client()})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.Warm(ctx)
	deadline := time.Now().Add(10 * time.Second)
	for p.JWKSFetches() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("Warm did not fetch the JWKS")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, ok := d.Cached(); !ok {
		t.Fatal("no metadata after Warm")
	}
}

// Spec 11.8.3 (TLS-4): the discovery and the key fetch use the HTTP client
// of the options, with its CA, never http.DefaultClient.
func TestClientHTTPS(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{TLS: true})
	raw, _ := p.Mint(fakeoidc.Claims{"sub": "s"}, fakeoidc.MintOptions{})
	c := &clock{t: time.Now()}
	if _, err := New(Options{Issuer: p.Issuer(), HTTPClient: http.DefaultClient, Now: c.Now}).Verify(context.Background(), raw, cfg); !IsFault(err) {
		t.Fatalf("the default client trusted the test CA: %v", err)
	}
	if _, err := newDisc(p, c).Verify(context.Background(), raw, cfg); err != nil {
		t.Fatalf("with the client of the options: %v", err)
	}
}

// gateTransport holds each request whose path is path until release is
// closed (an issuer that answers late), then sends it to base.
type gateTransport struct {
	base    http.RoundTripper
	path    string
	release chan struct{}
}

func (g gateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == g.path {
		select {
		case <-g.release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return g.base.RoundTrip(r)
}

func gatedDisc(t *testing.T, p *fakeoidc.Provider, path string) (*Discovery, func()) {
	t.Helper()
	release := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(open)
	hc := *p.Client()
	hc.Transport = gateTransport{base: p.Client().Transport, path: path, release: release}
	return New(Options{Issuer: p.Issuer(), HTTPClient: &hc}), open
}

// Spec 7.1 (a page has the write deadline of 30 s for the full response),
// Spec 8.1 (an issuer that Plumbline cannot reach is a fault: the 503
// page) and M4 round 5 (M4R5-SI-1, M4R5-SEC-1): a caller stops waiting
// for the discovery or the key fetch at the deadline of its own context
// and gets a *FaultError in time. The shared call keeps its own bound
// (fetchTimeout) and is not a failure of the issuer: its result serves the
// next caller, without a new call and without a backoff.
func TestCallerDeadline(t *testing.T) {
	p := fakeoidc.Start(t, fakeoidc.Config{})
	raw, _ := p.Mint(fakeoidc.Claims{"sub": "s"}, fakeoidc.MintOptions{})
	for _, path := range []string{fakeoidc.EndpointDiscovery, fakeoidc.EndpointJWKS} {
		t.Run(path, func(t *testing.T) {
			d, open := gatedDisc(t, p, path)
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			began := time.Now()
			_, err := d.Verify(ctx, raw, cfg)
			if !IsFault(err) {
				t.Fatalf("a caller whose deadline ended: %v", err)
			}
			if took := time.Since(began); took > 2*time.Second {
				t.Fatalf("the caller waited %v after its deadline", took)
			}
			before := count(p, path)
			open()
			// The detached call ends and its result is kept: the next caller
			// verifies without a backoff and without a second call.
			deadline := time.Now().Add(5 * time.Second)
			for {
				_, err = d.Verify(context.Background(), raw, cfg)
				if err == nil || time.Now().After(deadline) {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err != nil {
				t.Fatalf("after the issuer answered: %v", err)
			}
			// The held call reaches the issuer only at the release: one
			// call, none after it.
			if n := count(p, path); n != before+1 {
				t.Fatalf("calls of %s: %d after the release, %d before", path, n, before)
			}
		})
	}
}
