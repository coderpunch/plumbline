package mcproxy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

// ErrAddressRefused: the reduced address guard refused the upstream address
// (upstream-address-refused, Spec 6.6 "Upstream address guard").
var ErrAddressRefused = errors.New("mcproxy: the Merge Confidence upstream address is a loopback, unspecified, link-local, multicast or metadata address")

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

// metadataAddrs are the cloud metadata addresses of Renovate spec Section
// 5.8 that lie outside refusedPrefixes: 100.100.100.200 in 100.64.0.0/10
// and fd00:ec2::254 in fc00::/7. The others (169.254.169.254,
// 169.254.170.2, 169.254.170.23) are link-local.
var metadataAddrs = []netip.Addr{
	netip.MustParseAddr("100.100.100.200"),
	netip.MustParseAddr("fd00:ec2::254"),
	netip.MustParseAddr("169.254.169.254"),
	netip.MustParseAddr("169.254.170.2"),
	netip.MustParseAddr("169.254.170.23"),
}

// metadataNames are the cloud metadata host names of Renovate spec Section
// 5.8. The guard refuses them before the DNS lookup.
var metadataNames = map[string]bool{"metadata.google.internal": true, "metadata.packet.net": true}

// RefusedAddr reports whether the reduced guard refuses ip (Spec 6.6). An
// IPv4 address in IPv6 form is checked as IPv4; the IPv6 zone is dropped
// first (netip.Prefix.Contains is false for an address with a zone).
//
// Design choice: IPv6 multicast (ff00::/8) is refused with the IPv4
// multicast range of Spec 6.6; no upstream answers on a multicast address.
func RefusedAddr(ip netip.Addr) bool {
	ip = ip.WithZone("").Unmap()
	if !ip.IsValid() {
		return true
	}
	for _, a := range metadataAddrs {
		if ip == a {
			return true
		}
	}
	for _, p := range refusedPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// guardControl is the Control of the net.Dialer: it runs in the dial step
// with the address of the DNS answer, so an answer that changes between a
// check and the connection cannot pass (Spec 6.6).
//
// Design choice: the guard of httpcache (upstream.go) has the full list of
// the mirror and is not configurable; this package keeps its own reduced
// list with the same dial-step structure (M5 Q-88: "Reuse httpcache's
// guardControl with a second address list").
func guardControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrAddressRefused
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || RefusedAddr(ip) {
		return ErrAddressRefused
	}
	return nil
}

// GuardedDialer is the default dialer of the Merge Confidence client: a
// net.Dialer with timeout and the reduced address guard in its Control
// step. It refuses the metadata host names and refused address literals
// before the lookup.
func GuardedDialer(timeout time.Duration, resolver *net.Resolver) func(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout, Resolver: resolver, Control: guardControl}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || metadataNames[strings.ToLower(strings.TrimSuffix(host, "."))] {
			return nil, ErrAddressRefused
		}
		if ip, err := netip.ParseAddr(host); err == nil && RefusedAddr(ip) {
			return nil, ErrAddressRefused
		}
		return d.DialContext(ctx, network, addr)
	}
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

// NewTransport returns the round tripper of the Mend upstream (Spec 6.12
// "Authentication swap"): no proxy variables (HTTP_PROXY, HTTPS_PROXY and
// NO_PROXY do not apply), the reduced address guard in the dial step, and
// no automatic compression, so no Accept-Encoding header goes to Mend.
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
		dial = GuardedDialer(o.ConnectTimeout, o.Resolver)
	}
	t := &http.Transport{
		Proxy:               nil,
		DialContext:         dial,
		TLSClientConfig:     tc,
		TLSHandshakeTimeout: o.ConnectTimeout,
		DisableCompression:  true,
		ForceAttemptHTTP2:   true,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	if o.Wrap != nil {
		return o.Wrap(t)
	}
	return t
}
