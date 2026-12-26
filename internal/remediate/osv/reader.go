package osv

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Caps of the untrusted archive (Spec 4.11.3 "Data source": release
// constants, design decision ADR-039).
const (
	// MaxArchiveBytes is remediateArchiveMaxBytes: the size limit of one
	// export, checked on Content-Length before the copy and again during
	// the copy (Spec 10.2.3: the emptyDir remediate-spool has the same
	// sizeLimit).
	MaxArchiveBytes int64 = 512 << 20
	// MaxEntryBytes is the decompressed size limit of one entry; a larger
	// entry is skipped and counted.
	MaxEntryBytes int64 = 4 << 20
	// MaxTotalBytes is the upper bound of the decompressed size of all
	// entries; the bound of an archive is min(4 x archive size,
	// MaxTotalBytes). Beyond it, the read fails.
	MaxTotalBytes int64 = 4 << 30
	// MaxEntries is remediateArchiveMaxEntries: the limit of the records of
	// the central directory (npm had 234,863 on 2026-12-25). It bounds the
	// work of a read; an archive of 512 MiB holds about 11 million minimal
	// records. The memory does not grow with the records (directory.go).
	// Beyond the limit, the read fails before it reads an entry.
	MaxEntries int64 = 2_000_000
)

// spoolPattern is the name pattern of the spool file of Read.
const spoolPattern = "osv-*.zip"

// Errors of Read. Each one fails the task (Spec 4.10.3 retry).
var (
	// ErrNotZip: the file is not a zip archive (Spec 4.11.3).
	ErrNotZip = errors.New("osv: the export is not a zip archive")
	// ErrTooLarge: the archive is larger than the archive cap.
	ErrTooLarge = errors.New("osv: the export is larger than remediateArchiveMaxBytes")
	// ErrTotalTooLarge: the entries decompress to more than the total cap.
	ErrTotalTooLarge = errors.New("osv: the entries of the export decompress beyond the total cap")
	// ErrTooManyEntries: the central directory has more records than
	// MaxEntries.
	ErrTooManyEntries = errors.New("osv: the export has more entries than remediateArchiveMaxEntries")
)

// Stats are the counts of one read for the task log (Spec 4.11.3).
type Stats struct {
	Entries  int // entries that the reader opened
	Records  int // records that fn received
	Broken   int // entries that do not parse (ErrBrokenRecord) or do not decompress
	Oversize int // entries above MaxEntryBytes
}

// ReadOptions are the settings of Read.
type ReadOptions struct {
	// Dir is the spool directory: the emptyDir remediate-spool of the api
	// Pod (Spec 10.2.3), never /tmp. It must exist.
	Dir string
	// MaxArchiveBytes overrides the archive cap for tests; 0 is
	// MaxArchiveBytes.
	MaxArchiveBytes int64
	// MaxEntryBytes overrides the entry cap for tests; 0 is MaxEntryBytes.
	MaxEntryBytes int64
	// MaxEntries overrides the entry count cap for tests; 0 is MaxEntries.
	MaxEntries int64
}

// Read copies the export body to a size-capped temp file in o.Dir, counts
// the records of its central directory, reads the entries with archive/zip
// one part of the directory at a time (directory.go) and calls fn for each
// record, one entry at a time (Spec 4.11.3 "Data source"). contentLength
// is the Content-Length of the response, or -1 if unknown. The temp file
// is removed on each path. An error of fn stops the read and is returned.
// An error of the read can come after calls of fn (the total cap, or a
// part of the directory that archive/zip refuses); the caller keeps
// nothing of a failed read (the scan writes no state for it).
func Read(ctx context.Context, body io.Reader, contentLength int64, o ReadOptions, fn func(*Record) error) (Stats, error) {
	var st Stats
	maxArchive := o.MaxArchiveBytes
	if maxArchive <= 0 {
		maxArchive = MaxArchiveBytes
	}
	maxEntry := o.MaxEntryBytes
	if maxEntry <= 0 {
		maxEntry = MaxEntryBytes
	}
	if contentLength > maxArchive {
		return st, fmt.Errorf("%w: Content-Length %d > %d", ErrTooLarge, contentLength, maxArchive)
	}
	maxEntries := o.MaxEntries
	if maxEntries <= 0 {
		maxEntries = MaxEntries
	}
	f, err := os.CreateTemp(o.Dir, spoolPattern)
	if err != nil {
		return st, fmt.Errorf("osv: creating the spool file: %w", err)
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()
	n, err := io.Copy(f, io.LimitReader(ctxReader{ctx, body}, maxArchive+1))
	if err != nil {
		return st, fmt.Errorf("osv: reading the export: %w", err)
	}
	if n > maxArchive {
		return st, fmt.Errorf("%w: more than %d bytes", ErrTooLarge, maxArchive)
	}
	d, err := findDirectory(f, n)
	if err != nil {
		return st, err
	}
	// The count of the end record is no bound: it has only the low 16 bits
	// of the count, and a crafted archive can have more records. The count
	// of the records comes first, so an archive above the cap fails before
	// the first entry is read, with the count for the task log.
	records, err := d.count(f)
	if err != nil {
		return st, err
	}
	if records > maxEntries {
		return st, fmt.Errorf("%w: %d records, more than %d", ErrTooManyEntries, records, maxEntries)
	}
	// As archive/zip for the whole archive: the low 16 bits of the counts
	// must agree (each part gets an end record with its own count).
	if uint16(records) != uint16(d.records) {
		return st, fmt.Errorf("%w: the end record counts %d records, the directory has %d", ErrNotZip, d.records, records)
	}
	totalCap := min(4*n, MaxTotalBytes)
	var total int64
	err = d.files(f, func(zf *zip.File) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.HasSuffix(zf.Name, "/") {
			return nil // a directory entry
		}
		st.Entries++
		if zf.UncompressedSize64 > uint64(maxEntry) {
			st.Oversize++
			return nil
		}
		b, read, err := readEntry(zf, maxEntry)
		total += read
		if total > totalCap {
			return fmt.Errorf("%w: more than %d bytes", ErrTotalTooLarge, totalCap)
		}
		switch {
		case errors.Is(err, errEntryTooLarge):
			st.Oversize++
			return nil
		case err != nil:
			st.Broken++
			return nil
		}
		rec, err := ParseRecord(b)
		if err != nil {
			st.Broken++
			return nil
		}
		st.Records++
		return fn(rec)
	})
	return st, err
}

var errEntryTooLarge = errors.New("osv: entry above the entry cap")

// readEntry decompresses one entry with the entry cap. The header size is
// not trusted: the read stops after maxEntry+1 bytes. read is the count of
// decompressed bytes for the total cap.
func readEntry(zf *zip.File, maxEntry int64) ([]byte, int64, error) {
	rc, err := zf.Open()
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, maxEntry+1))
	read := int64(len(b))
	if err != nil {
		return nil, read, err
	}
	if read > maxEntry {
		return nil, read, errEntryTooLarge
	}
	return b, read, nil
}

// RemoveSpool removes the spool files of earlier reads from dir: files that
// a killed container left behind, because the emptyDir remediate-spool
// survives a container restart (Spec 10.2.3, M5 Q-72). The caller holds
// the scan lock (Spec 4.11.3 step 1, M5 Q-82), so no read of this Pod uses
// a file there. A missing directory has no file. n counts the removed files.
func RemoveSpool(dir string) (n int, err error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("osv: reading the spool directory: %w", err)
	}
	var errs []error
	for _, e := range ents {
		if ok, _ := filepath.Match(spoolPattern, e.Name()); !ok || e.IsDir() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// ctxReader stops a copy when the context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
