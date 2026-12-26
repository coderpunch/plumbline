package mcproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/coderpunch/plumbline/internal/depot/httpcache"
)

// ErrAddressRefused is the error of a refusal of the reduced address guard
// (upstream-address-refused, Spec 6.6 "Upstream address guard"). The guard
// uses the dial step of the mirror guard, and so its error.
var ErrAddressRefused = httpcache.ErrAddressRefused

// refusedPrefixes are the ranges of the reduced guard of the Merge
// Confidence upstream (Spec 6.6 "Upstream address guard", M5 Q-88): loopback,
// unspecified, link-local and multicast. The private ranges 10/8,
// 172.16/12, 192.168/16, 100.64/10 and fc00::/7 stay allowed, because the
// administrator fixes the one upstream host and test ET-14 points it at a
// stub server in the cluster.
var refusedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("ff00::/8"),
}

// RefusedAddr reports whether the reduced guard refuses ip (Spec 6.6): an
// address of refusedPrefixes or a cloud metadata address of Renovate spec
// Section 5.8 (httpcache.MetadataAddr, the list of the mirror guard; two of
// them, 100.100.100.200 and fd00:ec2::254, lie in allowed ranges). An IPv4
// address in IPv6 form is checked as IPv4; the IPv6 zone is dropped first
// (netip.Prefix.Contains is false for an address with a zone).
//
// Design choice: IPv6 multicast (ff00::/8) is refused with the IPv4
// multicast range of Spec 6.6; no upstream answers on a multicast address.
func RefusedAddr(ip netip.Addr) bool {
	ip = ip.WithZone("").Unmap()
	if !ip.IsValid() || httpcache.MetadataAddr(ip) {
		return true
	}
	for _, p := range refusedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// TransportOptions configure the client of the Mend upstream.
type TransportOptions struct {
	// ConnectTimeout bounds the TCP connection and the TLS handshake.
	ConnectTimeout time.Duration
	// TLS is the client TLS of Spec 11.8 (system roots plus the CAs of the
	// key ca); nil gives the system roots. Verification is always on.
	TLS *tls.Config
	// Wrap, when set, gets the transport and returns the round tripper of
	// the client: server.ReloadingTransport, which reads a changed ca file
	// again (Spec 11.8.5 rule 3). It replaces TLS.
	Wrap func(*http.Transport) http.RoundTripper

	// Test only (Spec 6.6: only test code replaces the dialer, the root CAs
	// and the resolver; no configuration key and no build tag does this).
	Dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	Resolver *net.Resolver
	RootCAs  *x509.CertPool
}

// MaxHeaderBytes is the largest header block of a Mend answer that the
// client reads, over HTTP/1.1 and HTTP/2; a larger one fails the request
// with 502 upstream-error. It bounds the Content-Type and the Retry-After
// that the proxy keeps for the waiters of a call and in the store.
//
// Spec 6.12 "Status pass-through": 64 KiB (initial), as the replica client
// (internal/depot/replicas).
const MaxHeaderBytes = 64 << 10

// NewTransport returns the round tripper of the Mend upstream (Spec 6.12
// "Authentication swap"): no proxy variables (HTTP_PROXY, HTTPS_PROXY and
// NO_PROXY do not apply), the reduced address guard in the dial step of
// the mirror guard (httpcache.GuardedDialerWith with RefusedAddr; M5 Q-88:
// the guard step of httpcache with a second address list), no
// automatic compression, so no Accept-Encoding header goes to Mend, and at
// most MaxHeaderBytes of response headers.
func NewTransport(o TransportOptions) http.RoundTripper {
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.TLS != nil {
		tc = o.TLS.Clone()
	}
	if o.RootCAs != nil {
		tc.RootCAs = o.RootCAs
	}
	dial := o.Dial
	if dial == nil {
		dial = httpcache.GuardedDialerWith(o.ConnectTimeout, o.Resolver, RefusedAddr)
	}
	t := &http.Transport{
		Proxy:                  nil,
		DialContext:            dial,
		TLSClientConfig:        tc,
		TLSHandshakeTimeout:    o.ConnectTimeout,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
		MaxIdleConnsPerHost:    8,
		IdleConnTimeout:        90 * time.Second,
		MaxResponseHeaderBytes: MaxHeaderBytes,
	}
	if o.Wrap != nil {
		return o.Wrap(t)
	}
	return t
}
