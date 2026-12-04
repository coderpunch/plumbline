//go:build integration && linux

package httpcache

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// mountSmallTmpfs mounts a tmpfs of size bytes on a new directory and
// unmounts it at the end of the test. The test skips when the process may
// not mount (not root, or no CAP_SYS_ADMIN).
func mountSmallTmpfs(t *testing.T, size string) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("mounting a tmpfs needs root")
	}
	dir := t.TempDir()
	if err := syscall.Mount("tmpfs", dir, "tmpfs", 0, "size="+size); err != nil {
		t.Skipf("cannot mount a tmpfs: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Unmount(dir, syscall.MNT_DETACH) })
	return dir
}

// fillDisk writes a filler file until the file system is full.
func fillDisk(t *testing.T, dir string) {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, "filler"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 4096)
	for {
		if _, err := f.Write(buf); err != nil {
			if !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("fill: %v", err)
			}
			break
		}
	}
	// One more small write proves that no data block is free.
	if _, err := f.Write([]byte("x")); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("the disk is not full: %v", err)
	}
}

// TestFullDiskStoreStaysWritable is Spec 6.9 (row "depot-http disk full or
// write error": serve without store, effect on jobs none, no alert) with
// Spec 6.6 "Readiness" and Spec 10.1.4 ("the cache volume is mounted and
// writable"): a full disk does not make the store directory not writable,
// so readiness stays; a miss is served without a store (bypass). A read-only
// mount is not writable (review finding m2r5-failure-FP5-01).
func TestFullDiskStoreStaysWritable(t *testing.T) {
	dir := mountSmallTmpfs(t, "256k")
	body := strings.Repeat("b", 64<<10)
	var store *DiskStore
	f := newFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-xz")
		_, _ = io.WriteString(w, body)
	}, func(o *Options, _ *UpstreamOptions) {
		var err error
		if store, err = OpenStore(dir, 1<<30, nil); err != nil {
			t.Fatal(err)
		}
		if err := store.Load(); err != nil {
			t.Fatal(err)
		}
		o.Store = store
	})
	if err := store.Writable(); err != nil {
		t.Fatalf("writable before the fill: %v", err)
	}
	fillDisk(t, dir)
	if err := store.Writable(); err != nil {
		t.Errorf("a full disk made the store not writable: %v", err)
	}
	resp, got := f.get(nodeTar)
	expect(t, resp, 200, ResultBypass)
	if got != body {
		t.Errorf("bypass body: %d bytes", len(got))
	}

	// Read-only: not writable.
	if err := syscall.Mount("", dir, "", syscall.MS_REMOUNT|syscall.MS_RDONLY, ""); err != nil {
		t.Skipf("cannot remount read-only: %v", err)
	}
	if err := store.Writable(); !errors.Is(err, syscall.EROFS) {
		t.Errorf("a read-only store directory: %v, want EROFS", err)
	}
}
