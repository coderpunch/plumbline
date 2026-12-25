// Package depothttprole runs the role depot-http (Spec 2.2, Spec 6.6,
// PLUMBLINE_ROLE=depot-http): the mirror on port 8443, the admin API on
// port 8445 and the metrics and probes on port 9090. The role has no
// database connection and no platform client (Spec 9.1, Spec 10.4.2).
package depothttprole

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/depot/httpcache"
	"github.com/coderpunch/plumbline/internal/depot/mcproxy"
	"github.com/coderpunch/plumbline/internal/metrics"
	"github.com/coderpunch/plumbline/internal/roles/rolebase"
	"github.com/coderpunch/plumbline/internal/server"
	"github.com/coderpunch/plumbline/internal/webhook"
)

// BodyStoreUnavailable is the 503 body of /readyz when the store directory
// is not writable (Spec 6.6, Spec 7.10).
const BodyStoreUnavailable = "store unavailable"

// Options are the code-only options of the role. The zero value is the
// production role.
type Options struct {
	// Upstream gives the test seams of the upstream client: Dial, Resolver
	// and RootCAs (Spec 6.6: only test code replaces the dialer, the root
	// CAs and the resolver; no configuration key and no build tag does
	// this). The timeouts and the TLS come from the configuration.
	Upstream httpcache.UpstreamOptions
	// MergeConfidence gives the test seams of the Mend client of the Merge
	// Confidence proxy: Dial, Resolver and RootCAs (Spec 6.6, Spec 6.12).
	// The other fields are not read: the timeouts and the TLS come from the
	// configuration.
	MergeConfidence mcproxy.TransportOptions
	// Load runs the index load of the start (Spec 6.6 "Storage and
	// eviction"): it calls load and returns its error. Nil calls load. Test
	// seam: a test holds the load to send calls during it.
	Load func(load func() error) error
}

// Run runs depot-http until ctx ends, then runs the stop order of the api
// role: readiness off, new connections for min(5 s, shutdownGrace/4), then
// the drain of the open requests until server.shutdownGrace (Spec 6.6,
// Spec 10.1.4).
func Run(ctx context.Context, d rolebase.Deps) error { return RunWith(ctx, d, Options{}) }

// RunWith is Run with code-only options.
func RunWith(ctx context.Context, d rolebase.Deps, o Options) error {
	p, err := rolebase.Start(&d, config.RoleDepotHTTP, 0)
	if err != nil {
		return err
	}
	// The stop order: the listeners (readiness off, drain, close), then the
	// background loops.
	defer p.Close()
	defer p.Shutdown()
	cfg := d.Config
	h := cfg.Depot.HTTP
	log := d.Log.With("component", "depot-http")

	m, err := metrics.NewDepotHTTP(d.Registry)
	if err != nil {
		return err
	}
	m.CacheLimitBytes.Set(float64(h.CacheMaxBytes.Bytes()))
	allow, err := httpcache.NewAllowlist(h.Hosts, h.DefaultBudget)
	if err != nil {
		return err
	}
	store, err := httpcache.OpenStore(string(h.CacheDir), h.CacheMaxBytes.Bytes(), log)
	if err != nil {
		return err
	}
	store.OnEvict = func(n int) { m.Evictions.Add(float64(n)) }
	store.OnBytes = func(total int64) { m.CacheBytes.Set(float64(total)) }

	// One certificate for both listeners (Spec 6.6: the names of the
	// Service and the Pod names of the headless Service). A renewal needs
	// no restart (Spec 11.8.5 rule 3). The expiry metric has the endpoints
	// mirror and admin (Spec 10.4.2).
	cert := server.NewCertFiles(string(h.TLSCertFile), string(h.TLSKeyFile))
	p.WatchCert(server.ListenerMirror, cert)
	p.WatchCert(server.ListenerAdmin, cert)

	// Spec 6.6: the client HTTPS options of Spec 11.8 (the system CA store
	// plus the CAs of the key ca); verification is always on. A changed ca
	// file needs no restart (Spec 11.8.5 rule 3), as for the outbound
	// clients of the other roles (server.HTTPClient).
	uo := httpcache.UpstreamOptions{
		ConnectTimeout: h.UpstreamConnectTimeout, HeaderTimeout: h.UpstreamHeaderTimeout,
		IdleTimeout: h.UpstreamIdleTimeout,
		Dial:        o.Upstream.Dial, Resolver: o.Upstream.Resolver, RootCAs: o.Upstream.RootCAs,
	}
	if o.Upstream.RootCAs != nil {
		// Test seam: fixed roots replace the roots of the options.
		if uo.TLS, err = server.ClientTLS(cfg.Process.ClientHTTPS); err != nil {
			return fmt.Errorf("the client HTTPS options: %w", err)
		}
	} else if uo.Wrap, err = server.ReloadingTransport(cfg.Process.ClientHTTPS, d.Log); err != nil {
		return fmt.Errorf("the client HTTPS options: %w", err)
	}
	up := httpcache.NewUpstream(uo)

	// /readyz on ports 8443 and 9090 (Spec 6.6, Spec 7.10): the store
	// directory is writable, the index is loaded, the certificate is loaded
	// and the process does not stop (Probes turns readiness off at the
	// stop). Upstream state does not change readiness (Spec 10.1.4). A full
	// disk keeps readiness: the mirror serves without a store (Spec 6.9,
	// DiskStore.Writable).
	var started atomic.Bool
	p.SetReadyCheck(func(context.Context) (int, string) {
		switch {
		case !started.Load():
			return http.StatusServiceUnavailable, webhook.BodyNotReady
		case store.Writable() != nil:
			return http.StatusServiceUnavailable, BodyStoreUnavailable
		case !store.Loaded(), cert.Err() != nil:
			return http.StatusServiceUnavailable, webhook.BodyNotReady
		}
		return http.StatusOK, webhook.BodyReady
	})

	mc, err := mergeConfidence(cfg, d, o.MergeConfidence, m, log)
	if err != nil {
		return err
	}
	mirror, err := httpcache.NewHandler(httpcache.Options{
		Allowlist: allow, Store: store, DefaultBudget: h.DefaultBudget, Upstream: up, Metrics: m,
		MaxObjectBytes: h.MaxObjectBytes.Bytes(), MaxQueueWait: h.MaxQueueWait, RedirectMaxHops: h.RedirectMaxHops,
		Version: d.Version, Ready: p.Probes.Check, Log: log, MergeConfidence: mc,
	})
	if err != nil {
		return err
	}
	admin, err := httpcache.NewAdmin(httpcache.AdminOptions{
		Handler: mirror, Tokens: cfg.Secrets.DepotHTTPAdminToken.Lines(), Metrics: m, Log: log,
		// Spec 6.6: no purge and no stats before the index load (503
		// not-ready, review finding m2r4-http-DH-R4-01).
		Ready: store.Loaded,
	})
	if err != nil {
		return err
	}

	// The listeners start before the index load, so /livez answers during
	// it (Spec 10.1.4); the admin API answers 503 not-ready until the load
	// ends (AdminOptions.Ready). Spec 7.1: no ReadTimeout and no WriteTimeout; the
	// write deadline moves forward at each write. Each listener gets its own
	// tls.Config: net/http changes the config of the server it serves.
	tc := func() *tls.Config { return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: cert.Certificate} }
	if err := p.Listen(server.ListenerMirror, h.MirrorPort, httpcache.PerWriteDeadline(httpcache.WriteDeadline, mirror), nil, tc()); err != nil {
		return err
	}
	if err := p.Listen(server.ListenerAdmin, h.AdminPort, httpcache.PerWriteDeadline(httpcache.WriteDeadline, admin), nil, tc()); err != nil {
		return err
	}
	if err := p.ListenMetrics(true); err != nil {
		return err
	}

	loadErr := make(chan error, 1)
	p.Go(func(context.Context) {
		start := time.Now()
		load := store.Load
		if o.Load != nil {
			load = func() error { return o.Load(store.Load) }
		}
		if err := load(); err != nil {
			loadErr <- err
			return
		}
		use, total := store.Usage()
		log.Info("depot-http store index loaded", "hosts", len(use), "bytes", total, "duration_ms", time.Since(start).Milliseconds())
	})
	p.Go(func(ctx context.Context) { sweep(ctx, store) })
	started.Store(true)
	if err := cert.Err(); err != nil {
		log.Warn("the TLS certificate of depot-http is not loaded; not ready until it loads", "error", err.Error())
	}
	log.Info("depot-http started", "hosts", allow.Hosts())
	select {
	case <-ctx.Done():
		return nil
	case err := <-loadErr:
		return rolebase.StartErr(ctx, err)
	case err := <-p.Group.Err():
		return err
	}
}

// mergeConfidence builds the Merge Confidence proxy of Spec 6.12 when
// depot.mergeConfidence.enabled is true; else it returns nil, and each
// /mc/ path gets the plain 404 (Spec 6.6). The key comes from
// Secrets.MergeConfidenceKey, which the configuration load read from
// PLUMBLINE_MC_KEY_FILE at start (CHK-16; no hot reload, ADR-016). The Mend
// client uses the client HTTPS options of Spec 11.8 (the system roots plus
// the CAs of the key ca, reloaded on change) and the reduced address guard
// of Spec 6.6, and ignores the proxy variables.
//
// Design choice: the connect and TLS handshake timeout of the Mend client is
// depot.http.upstreamConnectTimeout (Spec 6.12 gives none; the
// upstreamTimeout of the request bounds the whole call).
func mergeConfidence(cfg *config.Config, d rolebase.Deps, seams mcproxy.TransportOptions, m *metrics.DepotHTTP, log *slog.Logger) (http.Handler, error) {
	mc := cfg.Depot.MergeConfidence
	if !mc.Enabled {
		return nil, nil
	}
	up, err := url.Parse(string(mc.Upstream))
	if err != nil {
		return nil, fmt.Errorf("depot.mergeConfidence.upstream: %w", err)
	}
	to := mcproxy.TransportOptions{ConnectTimeout: cfg.Depot.HTTP.UpstreamConnectTimeout,
		Dial: seams.Dial, Resolver: seams.Resolver, RootCAs: seams.RootCAs}
	if seams.RootCAs != nil {
		// Test seam: fixed roots replace the roots of the options.
		if to.TLS, err = server.ClientTLS(cfg.Process.ClientHTTPS); err != nil {
			return nil, fmt.Errorf("the client HTTPS options: %w", err)
		}
	} else if to.Wrap, err = server.ReloadingTransport(cfg.Process.ClientHTTPS, d.Log); err != nil {
		return nil, fmt.Errorf("the client HTTPS options: %w", err)
	}
	p, err := mcproxy.New(mcproxy.Options{
		Upstream: up, Key: cfg.Secrets.MergeConfidenceKey, Datasources: mc.Datasources,
		UpstreamTimeout: mc.UpstreamTimeout, MaxQueueWait: mc.MaxQueueWait, ResponseCacheTTL: mc.ResponseCacheTTL,
		Budget: mc.Budget, Version: d.Version, Metrics: m, Log: log,
		Transport: mcproxy.NewTransport(to),
	})
	if err != nil {
		return nil, fmt.Errorf("the Merge Confidence proxy: %w", err)
	}
	// One start line with the upstream host only (never the key).
	log.Info("merge confidence proxy on", "upstream_host", up.Host, "datasources", mc.Datasources,
		"response_cache_ttl", mc.ResponseCacheTTL.String())
	return p, nil
}

// sweep deletes the entries after their stale-if-error time each
// httpcache.SweepEvery (Spec 6.6 "Storage and eviction").
func sweep(ctx context.Context, store *httpcache.DiskStore) {
	t := time.NewTicker(httpcache.SweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			store.Sweep(now)
		}
	}
}
