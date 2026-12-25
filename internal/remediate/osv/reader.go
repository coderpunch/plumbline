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
	// the central directory (npm had 234,863 on 2026-12-25). archive/zip
	// builds one file (about 185 bytes of heap) for each record before any
	// other cap applies, and an archive of 512 MiB holds about 11 million
	// minimal records. Beyond the limit, the read fails.
	MaxEntries int64 = 2_000_000
)

// Bounds of the central-directory read (see budgetReaderAt).
const (
	// minDirectoryRecord is the size of the smallest central-directory
	// record: 46 bytes without name, extra field and comment.
	minDirectoryRecord = 46
	// dirReadSlack covers the other reads of zip.NewReader: the search for
	// the end record (65 KiB), the zip64 records, one probe header (46 +
	// 3 x 65535 bytes) and one bufio buffer (4 KiB).
	dirReadSlack = 512 << 10
	// spoolPattern is the name pattern of the spool file of Read.
	spoolPattern = "osv-*.zip"
)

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

// Read copies the export body to a size-capped temp file in o.Dir, opens
// it with archive/zip and calls fn for each record, one entry at a time
// (Spec 4.11.3 "Data source"). contentLength is the Content-Length of the
// response, or -1 if unknown. The temp file is removed on each path. An
// error of fn stops the read and is returned.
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
	// The record count of the end record is no bound: archive/zip compares
	// only its low 16 bits and reads records up to the first bad header.
	// The read budget bounds the records that zip.NewReader can build to
	// about maxEntries; the count check then makes the cap exact.
	br := &budgetReaderAt{r: f, left: maxEntries*minDirectoryRecord + dirReadSlack}
	zr, err := zip.NewReader(br, n)
	if br.exceeded {
		return st, fmt.Errorf("%w: more than %d", ErrTooManyEntries, maxEntries)
	}
	if err != nil {
		return st, fmt.Errorf("%w: %v", ErrNotZip, err)
	}
	if int64(len(zr.File)) > maxEntries {
		return st, fmt.Errorf("%w: %d > %d", ErrTooManyEntries, len(zr.File), maxEntries)
	}
	br.left = -1 // the entry reads have their own caps
	totalCap := min(4*n, MaxTotalBytes)
	var total int64
	for _, zf := range zr.File {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		if strings.HasSuffix(zf.Name, "/") {
			continue // a directory entry
		}
		st.Entries++
		if zf.UncompressedSize64 > uint64(maxEntry) {
			st.Oversize++
			continue
		}
		b, read, err := readEntry(zf, maxEntry)
		total += read
		if total > totalCap {
			return st, fmt.Errorf("%w: more than %d bytes", ErrTotalTooLarge, totalCap)
		}
		switch {
		case errors.Is(err, errEntryTooLarge):
			st.Oversize++
			continue
		case err != nil:
			st.Broken++
			continue
		}
		rec, err := ParseRecord(b)
		if err != nil {
			st.Broken++
			continue
		}
		st.Records++
		if err := fn(rec); err != nil {
			return st, err
		}
	}
	return st, nil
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

// errReadBudget ends the central-directory read of zip.NewReader.
var errReadBudget = errors.New("osv: the central directory is above the entry count cap")

// budgetReaderAt limits the bytes that zip.NewReader reads. Each record
// has at least minDirectoryRecord bytes, so a budget of n records plus
// dirReadSlack bounds the records it builds. left < 0 is no limit.
type budgetReaderAt struct {
	r        io.ReaderAt
	left     int64
	exceeded bool
}

func (b *budgetReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if b.left >= 0 {
		if int64(len(p)) > b.left {
			b.exceeded = true
			return 0, errReadBudget
		}
		b.left -= int64(len(p))
	}
	return b.r.ReadAt(p, off)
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
