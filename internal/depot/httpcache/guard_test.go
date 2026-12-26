package httpcache

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/config"
)

// TestRefusedAddr is Spec 6.6 "Upstream address guard": the internal ranges
// and the cloud metadata addresses of Renovate spec Section 5.8 are
// refused, also in IPv4-mapped IPv6 form; public addresses pass.
func TestRefusedAddr(t *testing.T) {
	for s, refused := range map[string]bool{
		"0.1.2.3": true, "10.1.2.3": true, "172.16.0.1": true, "172.31.255.255": true, "192.168.1.1": true,
		"100.64.0.1": true, "100.100.100.200": true, "127.0.0.1": true, "169.254.169.254": true,
		"169.254.170.2": true, "169.254.170.23": true, "224.0.0.1": true, "239.255.255.255": true,
		"::": true, "::1": true, "fc00::1": true, "fd00:ec2::254": true, "fe80::1": true,
		"::ffff:10.0.0.1": true, "::ffff:127.0.0.1": true,
		// An IPv6 zone does not hide the range (a zoned /etc/hosts entry).
		"fe80::1%eth0": true, "::1%lo": true, "fd00:ec2::254%1": true,
		"8.8.8.8": false, "140.82.112.3": false, "172.32.0.1": false, "100.128.0.1": false,
		"2606:50c0:8000::153": false,
	} {
		if got := RefusedAddr(netip.MustParseAddr(s)); got != refused {
			t.Errorf("%s: refused %v, want %v", s, got, refused)
		}
	}
}

// TestGuardControlZone is Spec 6.6 "Upstream address guard": the dial step
// refuses an internal address also with an IPv6 zone, which a /etc/hosts
// answer keeps (the dialer gives Control the address with its %zone).
func TestGuardControlZone(t *testing.T) {
	for addr, refused := range map[string]bool{
		"[fe80::1%eth0]:443": true, "[::1%lo]:443": true, "[fd00:ec2::254%1]:443": true,
		"[fe80::1]:443": true, "140.82.112.3:443": false, "[2606:50c0:8000::153]:443": false,
	} {
		err := guardControlWith(RefusedAddr)("tcp6", addr, nil)
		if got := errors.Is(err, ErrAddressRefused); got != refused {
			t.Errorf("%s: refused %v (%v), want %v", addr, got, err, refused)
		}
	}
}

// TestGuardedDialer is Spec 6.6: the default dialer refuses an internal or
// metadata address in the dial step, after the DNS answer, and the metadata
// host names before the lookup. The test uses the default dialer (Spec 6.6:
// the tests of the default guarded dialer use the default dialer).
func TestGuardedDialer(t *testing.T) {
	dial := GuardedDialer(2*time.Second, nil)
	for _, addr := range []string{"127.0.0.1:443", "[::1]:443", "10.0.0.1:443", "169.254.169.254:80",
		"localhost:443", "metadata.google.internal:80", "METADATA.packet.net:80"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		c, err := dial(ctx, "tcp", addr)
		cancel()
		if c != nil {
			_ = c.Close()
		}
		if !errors.Is(err, ErrAddressRefused) {
			t.Errorf("%s: %v, want the address refusal", addr, err)
		}
		if errorCode(err) != CodeUpstreamAddressRefused {
			t.Errorf("%s: code %s", addr, errorCode(err))
		}
	}
}

// TestGuardedDialerWith is Spec 6.6 "Upstream address guard": the reduced
// guard of the Merge Confidence upstream uses the same dial step as the
// mirror guard with its own list of refused addresses. The step refuses
// the metadata host names of Renovate spec Section 5.8 and a refused
// address literal before the lookup, and each refused address of a DNS
// answer in the Control step; it applies the given list, not the list of
// the mirror, in both places.
func TestGuardedDialerWith(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	dial := func(refused func(netip.Addr) bool, addr string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		c, err := GuardedDialerWith(2*time.Second, nil, refused)(ctx, "tcp", addr)
		if c != nil {
			_ = c.Close()
		}
		return err
	}
	none := func(netip.Addr) bool { return false }
	all := func(netip.Addr) bool { return true }
	// A list without loopback: the literal and the name localhost (through
	// the Control step) reach the listener, which the mirror list refuses.
	for _, addr := range []string{"127.0.0.1:" + port, "localhost:" + port} {
		if err := dial(none, addr); err != nil {
			t.Errorf("%s with an empty list: %v", addr, err)
		}
		if err := dial(RefusedAddr, addr); !errors.Is(err, ErrAddressRefused) {
			t.Errorf("%s with the mirror list: %v", addr, err)
		}
	}
	// The metadata host names stay refused with each list.
	for _, addr := range []string{"metadata.google.internal:80", "METADATA.packet.net.:443", "bad"} {
		if err := dial(none, addr); !errors.Is(err, ErrAddressRefused) {
			t.Errorf("%s with an empty list: %v", addr, err)
		}
	}
	// The given list refuses a literal before the dial, and an address of
	// the DNS answer of a name in the Control step.
	for _, addr := range []string{"127.0.0.1:" + port, "localhost:" + port} {
		if err := dial(all, addr); !errors.Is(err, ErrAddressRefused) {
			t.Errorf("%s with a list that refuses all: %v", addr, err)
		}
	}
	only := func(ip netip.Addr) bool { return ip == netip.MustParseAddr("10.1.2.3") }
	if err := guardControlWith(only)("tcp", "10.1.2.3:443", nil); !errors.Is(err, ErrAddressRefused) {
		t.Errorf("Control with the given list: %v", err)
	}
	if err := guardControlWith(only)("tcp", "127.0.0.1:443", nil); err != nil {
		t.Errorf("Control applies another list: %v", err)
	}
}

// TestMetadataAddr is Spec 6.6 "Upstream address guard": the cloud
// metadata addresses of Renovate spec Section 5.8, which both guards
// refuse, also in IPv4-mapped form and with an IPv6 zone.
func TestMetadataAddr(t *testing.T) {
	for s, want := range map[string]bool{
		"169.254.169.254": true, "fd00:ec2::254": true, "169.254.170.2": true, "169.254.170.23": true,
		"100.100.100.200": true, "::ffff:169.254.169.254": true, "fd00:ec2::254%eth0": true,
		"169.254.169.253": false, "100.100.100.199": false, "fd00:ec2::253": false, "8.8.8.8": false,
	} {
		ip := netip.MustParseAddr(s)
		if got := MetadataAddr(ip); got != want {
			t.Errorf("%s: metadata %v, want %v", s, got, want)
		}
		if want && !RefusedAddr(ip) {
			t.Errorf("%s: the mirror guard allows a metadata address", s)
		}
	}
}

// TestST12Refusals is ST-12 (FR-DEPOT-007): a host outside the allowlist,
// an internal address and a redirect to a host outside the allowlist each
// get a refusal. The internal address goes through the default guarded
// dialer: the allowlist names localhost, which resolves to a loopback
// address.
func TestST12Refusals(t *testing.T) {
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/payload", http.StatusFound)
	}, func(o *Options, u *UpstreamOptions) {
		hosts := append(defaultHosts(), config.DepotHost{Host: "localhost", OtherPaths: "refuse",
			Rules: []config.DepotRule{{Path: "/**", Class: "index"}}})
		o.Allowlist, _ = NewAllowlist(hosts, o.DefaultBudget)
		// Keep the test dialer for the redirect case only.
		inner := u.Dial
		u.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if strings.HasPrefix(addr, "localhost:") {
				return GuardedDialer(2*time.Second, nil)(ctx, network, addr)
			}
			return inner(ctx, network, addr)
		}
	})
	for _, tc := range []struct {
		name, path string
		status     int
		code       string
	}{
		{"host outside the allowlist", "/m/internal.example/x", 403, CodeHostNotAllowed},
		{"internal address", "/m/localhost/metadata", 502, CodeUpstreamAddressRefused},
		{"redirect outside the allowlist", "/m/github.com/o/r/releases/download/v1/f.zip", 502, CodeRedirectNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := f.get(tc.path)
			b, _ := io.ReadAll(strings.NewReader(body))
			if resp.StatusCode != tc.status || string(b) != `{"error":"`+tc.code+`"}`+"\n" {
				t.Errorf("%d %q", resp.StatusCode, b)
			}
		})
	}
	if f.up.count.Load() != 1 {
		t.Errorf("upstream requests %d: only the redirect case reaches the test upstream", f.up.count.Load())
	}
}
