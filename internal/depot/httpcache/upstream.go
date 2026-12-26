package httpcache

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Errors of the upstream client. Each maps to one code of Spec 6.6.
var (
	// ErrAddressRefused: the address guard refused the upstream address
	// (upstream-address-refused). The dial step of GuardedDialerWith
	// returns it for each list, also for the reduced guard of the Merge
	// Confidence upstream.
	ErrAddressRefused = errors.New("httpcache: the upstream address is internal or a metadata address")
	// errRedirectNotAllowed: a redirect to a host that the entry does not
	// allow, or not to https (redirect-not-allowed).
	errRedirectNotAllowed = errors.New("httpcache: redirect target not allowed")
	// errTooManyRedirects: more than depot.http.redirectMaxHops redirects.
	errTooManyRedirects = errors.New("httpcache: too many redirects")
	// errIdleTimeout: no body bytes for depot.http.upstreamIdleTimeout.
	errIdleTimeout = errors.New("httpcache: no body bytes within depot.http.upstreamIdleTimeout")
)

// refusedPrefixes are the internal ranges of Spec 6.6 "Upstream address
// guard" (the lists of Renovate spec Section 5.8). They cover the cloud
// metadata addresses of that section (metadataAddrs): 169.254.169.254,
// 169.254.170.2 and 169.254.170.23 in 169.254.0.0/16, 100.100.100.200 in
// 100.64.0.0/10 and fd00:ec2::254 in fc00::/7.
var refusedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("fe80::/10"),
}

// metadataNames are the cloud metadata host names of Renovate spec Section
// 5.8. The dial step of each guard refuses them before the DNS lookup.
var metadataNames = map[string]bool{"metadata.google.internal": true, "metadata.packet.net": true}

// metadataAddrs are the cloud metadata addresses of Renovate spec Section
// 5.8. Both guards refuse them (MetadataAddr).
var metadataAddrs = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"),
	netip.MustParseAddr("fd00:ec2::254"),
	netip.MustParseAddr("169.254.170.2"),
	netip.MustParseAddr("169.254.170.23"),
	netip.MustParseAddr("100.100.100.200"),
}

// MetadataAddr reports whether ip is a cloud metadata address of Renovate
// spec Section 5.8 (Spec 6.6 "Upstream address guard"). The mirror guard
// and the reduced guard of the Merge Confidence upstream both refuse it. An
// IPv4 address in IPv6 form counts as IPv4, and an IPv6 zone is dropped.
func MetadataAddr(ip netip.Addr) bool {
	return slices.Contains(metadataAddrs, ip.WithZone("").Unmap())
}

// RefusedAddr reports whether the guard refuses ip (Spec 6.6). An IPv4
// address in IPv6 form is checked as IPv4. The IPv6 zone is dropped first:
// netip.Prefix.Contains is false for each address with a zone, and a
// /etc/hosts answer keeps the zone (fe80::1%eth0 is in fe80::/10).
func RefusedAddr(ip netip.Addr) bool {
	ip = ip.WithZone("").Unmap()
	if !ip.IsValid() || MetadataAddr(ip) {
		return true
	}
	for _, p := range refusedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// guardControlWith returns the Control of the net.Dialer for the list
// refused: it runs in the dial step with the address that the DNS answer
// gave, so a DNS answer that changes between a check and the connection
// cannot pass (Spec 6.6).
func guardControlWith(refused func(netip.Addr) bool) func(network, address string, c syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return ErrAddressRefused
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || refused(ip) {
			return ErrAddressRefused
		}
		return nil
	}
}

// UpstreamOptions configure the upstream client of Spec 6.6.
type UpstreamOptions struct {
	// ConnectTimeout bounds the TCP connection and the TLS handshake
	// (depot.http.upstreamConnectTimeout).
	ConnectTimeout time.Duration
	// HeaderTimeout bounds the time from the request to the response
	// headers (depot.http.upstreamHeaderTimeout).
	HeaderTimeout time.Duration
	// IdleTimeout is the longest time without body bytes during a download
	// and the idle time of a kept connection (depot.http.upstreamIdleTimeout;
	// Spec 6.6, ADR-036).
	IdleTimeout time.Duration
	// TLS is the client TLS of Spec 11.8 (server.ClientTLS of the key ca):
	// the system CA store plus the added CAs. Verification is always on.
	// nil gives the system roots.
	TLS *tls.Config
	// Wrap, when set, gets the transport of the client and returns the round
	// tripper that the client uses: server.ReloadingTransport, which sets
	// the TLS of the client HTTPS options and reads a changed ca file again
	// (Spec 11.8.5 rule 3). It replaces TLS.
	Wrap func(*http.Transport) http.RoundTripper

	// Test only (Spec 6.6: only test code replaces the dialer, the root CAs
	// and the resolver of the upstream client; no configuration key and no
	// build tag does this). Dial replaces the guarded dialer; Resolver is the
	// resolver of the guarded dialer; RootCAs replaces the roots of TLS.
	Dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	Resolver *net.Resolver
	RootCAs  *x509.CertPool
}

// Upstream is the client of the upstream requests of depot-http.
type Upstream struct {
	client *http.Client
	base   *http.Transport
	idle   time.Duration
}

// NewUpstream returns the upstream client. It ignores HTTP_PROXY,
// HTTPS_PROXY and NO_PROXY and always dials the upstream direct through the
// address guard (Spec 6.6, ADR-036). It follows no redirect by itself: the
// handler checks each hop against the allowlist.
func NewUpstream(o UpstreamOptions) *Upstream {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.TLS != nil {
		tc = o.TLS.Clone()
	}
	if o.RootCAs != nil {
		tc.RootCAs = o.RootCAs
	}
	dial := o.Dial
	if dial == nil {
		dial = GuardedDialer(o.ConnectTimeout, o.Resolver)
	}
	t := &http.Transport{
		Proxy:                 nil, // Spec 6.6: the proxy variables do not apply
		DialContext:           dial,
		TLSClientConfig:       tc,
		TLSHandshakeTimeout:   o.ConnectTimeout,
		ResponseHeaderTimeout: o.HeaderTimeout,
		IdleConnTimeout:       o.IdleTimeout,
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   16,
	}
	var rt http.RoundTripper = t
	if o.Wrap != nil {
		rt = o.Wrap(t)
	}
	return &Upstream{
		client: &http.Client{
			Transport:     rt,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		base: t,
		idle: o.IdleTimeout,
	}
}

// Transport returns the base transport of the client, before Wrap (tests
// check its proxy).
func (u *Upstream) Transport() *http.Transport { return u.base }

// GuardedDialer is the default dialer of the upstream client: the dial
// step of GuardedDialerWith with the list of the mirror guard (RefusedAddr).
func GuardedDialer(timeout time.Duration, resolver *net.Resolver) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return GuardedDialerWith(timeout, resolver, RefusedAddr)
}

// GuardedDialerWith is the dial step of the address guard of Spec 6.6 with
// the list refused: a net.Dialer with timeout and the list in its Control
// step. It refuses the metadata host names and a refused address literal
// before the lookup. A refusal is ErrAddressRefused. The reduced guard of
// the Merge Confidence upstream uses this step with its own list (Spec 6.6:
// "The same dial step applies it"; M5 Q-88), so the two guards differ only
// in the list.
func GuardedDialerWith(timeout time.Duration, resolver *net.Resolver, refused func(netip.Addr) bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout, Resolver: resolver, Control: guardControlWith(refused)}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || metadataNames[strings.ToLower(strings.TrimSuffix(host, "."))] {
			return nil, ErrAddressRefused
		}
		// An address literal needs no DNS answer: refuse it at once. A name
		// goes through the Control step with each address of its answer.
		if ip, err := netip.ParseAddr(host); err == nil && refused(ip) {
			return nil, ErrAddressRefused
		}
		return d.DialContext(ctx, network, addr)
	}
}

// upstreamRequest is one upstream request of a mirror request.
type upstreamRequest struct {
	method   string
	url      string // https://<host>/<path>?<query>, byte for byte
	accept   string
	etag     string // If-None-Match
	modified string // If-Modified-Since
	// validatorURL is the stored final URL of the entry without its query
	// (DiskStore.FinalURL). Only the hop whose URL without its query is
	// validatorURL carries etag and modified (Spec 6.6 "Redirects": the
	// stored validators go to the last request of the chain).
	validatorURL string
	ua           string
	entry        *HostEntry
	// follow is true for a class that depot-http stores: it follows up to
	// maxHops redirects to allowed targets. A pass request returns the
	// redirect to the client (Spec 6.6 "Redirects").
	follow  bool
	maxHops int
	// observe is called after each hop with the status code ("" for a
	// transport error) and the time. Design choice: the time ends at the
	// headers of the answer (upstream_duration_seconds, Spec 10.4.6
	// "Upstream request time"), as promhttp.InstrumentRoundTripperDuration
	// does; the body transfer shows in the in-flight gauge.
	observe func(code string, d time.Duration)
	// inflight is called with +1 before each hop and with -1 when the hop
	// ends: at a transport error, or when its body is closed (Spec 10.4.6
	// "Upstream requests in flight").
	inflight func(delta float64)
}

// do sends the request and follows the redirects. The body of the answer
// ends with errIdleTimeout when no byte comes for the idle time.
//
// Spec 6.6 "Redirects": the last request is known only after its answer, so
// the stored validators go to the hop whose URL without its query is the
// stored final URL of the entry (r.validatorURL). A first hop
// of an entry stored without a redirect is that hop; a redirecting hop
// never gets the validators of another host. A 304 to a hop without the
// validators is an upstream error (step 8), never a revalidation.
func (u *Upstream) do(ctx context.Context, r upstreamRequest) (*http.Response, error) {
	target := r.url
	revalidation := r.etag != "" || r.modified != ""
	for hop := 0; ; hop++ {
		validators := revalidation && r.validatorURL != "" && withoutQuery(target) == r.validatorURL
		resp, err := u.once(ctx, r, target, validators)
		if err != nil {
			return nil, err
		}
		if revalidation && !validators && resp.StatusCode == http.StatusNotModified {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("%w: 304 to a request without validators from %s", errUpstream, hostOnly(resp.Request.URL))
		}
		if !r.follow || !isRedirect(resp.StatusCode) {
			return resp, nil
		}
		loc := resp.Header.Get("Location")
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if loc == "" {
			return nil, fmt.Errorf("%w: a redirect without Location", errUpstream)
		}
		if hop+1 > r.maxHops {
			return nil, errTooManyRedirects
		}
		base, _ := url.Parse(target)
		next, err := base.Parse(loc)
		if err != nil || !r.entry.RedirectAllowed(next) {
			return nil, redirectError{host: hostOnly(next)}
		}
		next.Fragment = ""
		target = next.String()
	}
}

// errUpstream is the base of the errors that give upstream-error.
var errUpstream = errors.New("httpcache: upstream error")

// redirectError is errRedirectNotAllowed with the target host for the log
// (never the path or the query: a signed redirect URL carries a token).
type redirectError struct{ host string }

func (e redirectError) Error() string { return errRedirectNotAllowed.Error() + ": " + e.host }
func (e redirectError) Unwrap() error { return errRedirectNotAllowed }

// withoutQuery returns rawURL without its query and fragment: the form of
// the stored final URL. Design choice: the query of a signed redirect URL
// carries a token and changes at each redirect; the store keeps no query.
// A URL that does not parse gives "".
func withoutQuery(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

func hostOnly(u *url.URL) string {
	if u == nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func isRedirect(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// once sends one request of the chain. Upstream requests carry only Accept,
// User-Agent and, with validators true, the validators (Spec 6.6, rule I7).
func (u *Upstream) once(ctx context.Context, r upstreamRequest, target string, validators bool) (*http.Response, error) {
	rctx, cancel := context.WithCancelCause(ctx)
	req, err := http.NewRequestWithContext(rctx, r.method, target, nil)
	if err != nil {
		cancel(nil)
		return nil, fmt.Errorf("%w: %v", errUpstream, err)
	}
	req.Header = http.Header{}
	if r.accept != "" {
		req.Header.Set("Accept", r.accept)
	}
	req.Header.Set("User-Agent", r.ua)
	if validators && r.etag != "" {
		req.Header.Set("If-None-Match", r.etag)
	}
	if validators && r.modified != "" {
		req.Header.Set("If-Modified-Since", r.modified)
	}
	start := time.Now()
	// Spec 10.4.6 and Spec 6.10 ("Upstream time and load"): the request is
	// in flight until its body is closed, as long as it holds the slot of
	// the per-host concurrency budget (Spec 6.6), not only until its headers
	// (review finding m2r5-obs-OBS-R5-01).
	done := func() {}
	if r.inflight != nil {
		r.inflight(1)
		done = func() { r.inflight(-1) }
	}
	resp, err := u.client.Do(req)
	if err != nil {
		done()
		cancel(nil)
		// A request that ended because its client went away is no upstream
		// outcome: it does not count code error.
		if r.observe != nil && !(errors.Is(err, context.Canceled) && ctx.Err() != nil) {
			r.observe("", time.Since(start))
		}
		return nil, err
	}
	if r.observe != nil {
		r.observe(fmt.Sprint(resp.StatusCode), time.Since(start))
	}
	resp.Body = newIdleBody(resp.Body, u.idle, cancel, done)
	return resp, nil
}

// idleBody ends the body with errIdleTimeout when no byte comes for the
// idle time (Spec 6.6 depot.http.upstreamIdleTimeout). Its first Close
// calls done (the end of the in-flight request); a later Close does not.
type idleBody struct {
	rc     io.ReadCloser
	idle   time.Duration
	cancel context.CancelCauseFunc
	done   func()
	closed sync.Once

	mu    sync.Mutex
	timer *time.Timer
	fired bool
}

func newIdleBody(rc io.ReadCloser, idle time.Duration, cancel context.CancelCauseFunc, done func()) io.ReadCloser {
	b := &idleBody{rc: rc, idle: idle, cancel: cancel, done: done}
	if idle > 0 {
		b.timer = time.AfterFunc(idle, b.fire)
	}
	return b
}

func (b *idleBody) fire() {
	b.mu.Lock()
	b.fired = true
	b.mu.Unlock()
	b.cancel(errIdleTimeout)
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	if n > 0 && b.timer != nil {
		b.timer.Reset(b.idle)
	}
	if err != nil && err != io.EOF {
		b.mu.Lock()
		fired := b.fired
		b.mu.Unlock()
		if fired {
			return n, errIdleTimeout
		}
	}
	return n, err
}

func (b *idleBody) Close() error {
	if b.timer != nil {
		b.timer.Stop()
	}
	err := b.rc.Close()
	b.cancel(nil)
	b.closed.Do(b.done)
	return err
}

// errorCode maps an upstream error to its code of Spec 6.6.
func errorCode(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		// The context of the request ended: its client went away (the
		// single flight uses a context without the cancel of its client).
		// This is no upstream error (Spec 10.4.6).
		return codeClientGone
	case errors.Is(err, ErrAddressRefused):
		return CodeUpstreamAddressRefused
	case errors.Is(err, errRedirectNotAllowed):
		return CodeRedirectNotAllowed
	case errors.Is(err, errTooManyRedirects):
		return CodeTooManyRedirects
	case errors.Is(err, errIdleTimeout), errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return CodeUpstreamTimeout
	case errors.As(err, &ne) && ne.Timeout():
		return CodeUpstreamTimeout
	}
	return CodeUpstreamError
}
