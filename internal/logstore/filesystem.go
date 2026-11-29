package logstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Filesystem is the store filesystem of Spec 3.5.2 (EE-098): a plain text
// file at the key of Spec 3.5.3 under the directory.
type Filesystem struct {
	dir string
}

var _ Store = (*Filesystem)(nil)

// NewFilesystem returns the store under dir; "" means DefaultFilesystemDir.
func NewFilesystem(dir string) *Filesystem {
	if dir == "" {
		dir = DefaultFilesystemDir
	}
	return &Filesystem{dir: filepath.Clean(dir)}
}

// Type implements Store.
func (f *Filesystem) Type() string { return TypeFilesystem }

// Location implements Store: <dir>/<key> (Spec 3.5.3).
func (f *Filesystem) Location(key string) string {
	return filepath.Join(f.dir, filepath.FromSlash(key))
}

// KeyOf returns the key of a location of this store. A location outside the
// directory is an error, so a delete never leaves the directory.
func (f *Filesystem) KeyOf(location string) (string, error) {
	rel, ok := strings.CutPrefix(filepath.Clean(location), f.dir+string(filepath.Separator))
	if !ok {
		return "", fmt.Errorf("%w: location %q is not under %q", ErrInvalidKey, location, f.dir)
	}
	key := filepath.ToSlash(rel)
	return key, CheckKey(key)
}

// Put implements Store with the write rule of Spec 3.5.4: write to
// <key>.tmp-<random>, fsync, then rename to the key. Directories get mode
// 0750, files 0640.
//
// Design choice: data-safety rule 6 of Spec 3.8.4 (never overwrite a key)
// holds between jobs and attempts, because the key has the job ID and the
// claim time. A second upload of the same attempt replaces the first one
// (Spec 7.5), so the rename replaces the file of that attempt atomically.
func (f *Filesystem) Put(_ context.Context, _ int64, key string, r io.Reader, max int64) (PutResult, error) {
	if err := CheckKey(key); err != nil {
		return PutResult{}, err
	}
	path := f.Location(key)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return PutResult{}, err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return PutResult{}, err
	}
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if err := tmp.Chmod(0o640); err != nil {
		return PutResult{}, err
	}
	n, truncated, sum, err := copyLimited(tmp, r, max)
	if err != nil {
		return PutResult{}, err
	}
	if err := tmp.Sync(); err != nil {
		return PutResult{}, err
	}
	if err := tmp.Close(); err != nil {
		return PutResult{}, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return PutResult{}, err
	}
	done = true
	// The rename is durable after the fsync of the directory.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return PutResult{RawBytes: n, StoredBytes: n, SHA256: sum, Truncated: truncated}, nil
}

// Open implements Store.
func (f *Filesystem) Open(_ context.Context, _ int64, key string) (io.ReadCloser, error) {
	if err := CheckKey(key); err != nil {
		return nil, err
	}
	file, err := os.Open(f.Location(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return file, err
}

// Delete implements Store.
func (f *Filesystem) Delete(_ context.Context, _ int64, key string) error {
	if err := CheckKey(key); err != nil {
		return err
	}
	err := os.Remove(f.Location(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
