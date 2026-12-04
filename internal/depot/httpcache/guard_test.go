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
		err := guardControl("tcp6", addr, nil)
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
