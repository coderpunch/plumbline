//go:build integration && linux

package depothttprole_test

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/coderpunch/plumbline/internal/depot/httpcache"
	"github.com/coderpunch/plumbline/internal/server"
)

// TestFullDiskStaysReady is Spec 6.9 (row "depot-http disk full or write
// error": serve without store (bypass), effect on jobs none, no alert), Spec
// 6.6 "Readiness" and Spec 10.1.4 ("the cache volume is mounted and
// writable"): when the cache volume is full, /readyz on port 8443 (the
// controller probe of the depot-http gate) and on port 9090 (kubelet) stays
// 200 and the mirror serves a miss without a store (review finding
// m2r5-failure-FP5-01). The cache volume is a small tmpfs; the test skips
// where it may not mount one.
func TestFullDiskStaysReady(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("mounting a tmpfs needs root")
	}
	vol := t.TempDir()
	if err := syscall.Mount("tmpfs", vol, "tmpfs", 0, "size=512k"); err != nil {
		t.Skipf("cannot mount a tmpfs: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Unmount(vol, syscall.MNT_DETACH) })

	body := strings.Repeat("b", 64<<10)
	ca := newTestCA(t)
	up := newUpstream(t, ca, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-xz")
		_, _ = io.WriteString(w, body)
	})
	r := startReplica(t, ca, up, func(env map[string]string) {
		env["PLUMBLINE_DEPOT_HTTP_CACHE_DIR"] = vol
	})
	r.waitReady(server.ListenerMirror, 200, "ready")

	// Fill the volume.
	f, err := os.Create(filepath.Join(vol, "filler"))
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	for {
		if _, err := f.Write(buf); err != nil {
			if !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("fill: %v", err)
			}
			break
		}
	}
	_ = f.Close()

	for _, l := range []string{server.ListenerMirror, server.ListenerMetrics} {
		if code, b := r.readyz(l); code != 200 {
			t.Errorf("%s /readyz on a full disk: %d %q, want 200", l, code, b)
		}
	}
	resp, got := r.get("/m/nodejs.org/dist/v20.1.0/node-v20.1.0.tar.xz")
	if resp.StatusCode != 200 || got != body || resp.Header.Get(httpcache.HeaderDepot) != httpcache.ResultBypass {
		t.Errorf("miss on a full disk: %d %d bytes %q, want 200 bypass", resp.StatusCode, len(got),
			resp.Header.Get(httpcache.HeaderDepot))
	}
}
