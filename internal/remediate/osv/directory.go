package osv

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
)

// The central directory of the export (Spec 4.11.3 "Data source", Spec
// 10.2.3; ADR-039). archive/zip builds one zip.File for each directory
// record when it opens an archive (about 185 bytes of heap with an empty
// name, about 230 with a name of 21 bytes) and keeps it while the archive
// is open: 2,000,000 records would hold about 460 MiB. Read thus counts the
// records first, from the bytes of the directory, because the end record
// has only the low 16 bits of the count. Then it gives the directory to
// archive/zip in parts: each part is a small archive of its own, with the
// bytes of the export before its directory, at most partRecords records or
// partBytes bytes of records, and an end record. The live heap of a read
// is about 3 MiB for each number of records. archive/zip still reads the
// records, the local headers, the data and the checksums.
const (
	partRecords = 8192    // the most records of a part; below 65535, so a part needs no zip64 end record
	partBytes   = 1 << 20 // a part ends before the record that goes above this size, with at least one record
)

// The records of the zip format that archive/zip does not export.
const (
	recordSignature = 0x02014b50 // central-directory record
	recordLen       = 46         // without the name, the extra field and the comment
	endSignature    = 0x06054b50 // end record
	endLen          = 22
	end64Signature  = 0x06064b50 // zip64 end record
	end64Len        = 56
	loc64Signature  = 0x07064b50 // zip64 locator
	loc64Len        = 20
	// endSearch is the tail of the archive in which archive/zip looks for
	// the end record (65 KiB).
	endSearch = 65 << 10
)

// directory is the place of the central directory in an archive.
type directory struct {
	start, end int64  // the bytes of the records
	base       int64  // the header offset of a record counts from here
	records    uint64 // the count of the end record (or of the zip64 end record)
}

// findDirectory reads the end record and, if the archive has one, the
// zip64 end record (an archive with 65535 records or more has one; the npm
// export had 234,863 on 2026-12-25). It finds them as archive/zip does: the
// last end signature in the tail of the archive is the end record, its
// comment must fit in the archive, and a zip64 locator (disk 0 of 1 disk)
// right before it gives the zip64 end record when a field of the end record
// has its largest value. Design choice: a directory whose header offsets
// count from before the start of the file (a negative base) is refused;
// archive/zip reads it, but no writer makes one.
func findDirectory(r io.ReaderAt, size int64) (directory, error) {
	tail := make([]byte, min(size, endSearch))
	if _, err := r.ReadAt(tail, size-int64(len(tail))); err != nil && err != io.EOF {
		return directory{}, err
	}
	le := binary.LittleEndian
	p := len(tail) - endLen
	for p >= 0 && le.Uint32(tail[p:]) != endSignature {
		p--
	}
	if p < 0 || p+endLen+int(le.Uint16(tail[p+20:])) > len(tail) {
		return directory{}, fmt.Errorf("%w: no end record", ErrNotZip)
	}
	end := size - int64(len(tail)) + int64(p)
	records := uint64(le.Uint16(tail[p+10:]))
	dirSize, dirOff := uint64(le.Uint32(tail[p+12:])), uint64(le.Uint32(tail[p+16:]))
	if records == 0xffff || dirSize == 0xffff || dirOff == 0xffffffff {
		var loc [loc64Len]byte
		if end >= loc64Len {
			if _, err := r.ReadAt(loc[:], end-loc64Len); err != nil {
				return directory{}, err
			}
		}
		if le.Uint32(loc[:]) == loc64Signature && le.Uint32(loc[4:]) == 0 && le.Uint32(loc[16:]) == 1 {
			var e [end64Len]byte
			at := le.Uint64(loc[8:])
			if at > uint64(end-loc64Len) {
				return directory{}, fmt.Errorf("%w: bad zip64 locator", ErrNotZip)
			}
			if _, err := r.ReadAt(e[:], int64(at)); err != nil || le.Uint32(e[:]) != end64Signature {
				return directory{}, fmt.Errorf("%w: no zip64 end record", ErrNotZip)
			}
			end, records, dirSize, dirOff = int64(at), le.Uint64(e[32:]), le.Uint64(e[40:]), le.Uint64(e[48:])
		}
	}
	if dirSize > uint64(end) || dirOff > uint64(end)-dirSize {
		return directory{}, fmt.Errorf("%w: the directory is outside the archive", ErrNotZip)
	}
	return directory{start: end - int64(dirSize), end: end, base: end - int64(dirSize) - int64(dirOff), records: records}, nil
}

// walk calls fn with the bytes of each record of d in their order; rec is
// valid until the next call. The records must fill the directory exactly.
// Its memory is one record (at most about 192 KiB) and one buffer.
func (d directory) walk(r io.ReaderAt, fn func(rec []byte) error) error {
	br := bufio.NewReaderSize(io.NewSectionReader(r, d.start, d.end-d.start), 64<<10)
	rec := make([]byte, recordLen, 256)
	le := binary.LittleEndian
	for {
		rec = rec[:recordLen]
		if _, err := io.ReadFull(br, rec); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("%w: the directory ends inside a record: %v", ErrNotZip, err)
		}
		if le.Uint32(rec) != recordSignature {
			return fmt.Errorf("%w: bad directory record", ErrNotZip)
		}
		n := int(le.Uint16(rec[28:])) + int(le.Uint16(rec[30:])) + int(le.Uint16(rec[32:]))
		rec = append(rec, make([]byte, n)...)
		if _, err := io.ReadFull(br, rec[recordLen:]); err != nil {
			return fmt.Errorf("%w: the directory ends inside a record: %v", ErrNotZip, err)
		}
		if err := fn(rec); err != nil {
			return err
		}
	}
}

// count returns the number of the records of d: each record has 46 bytes
// and its name, extra field and comment.
func (d directory) count(r io.ReaderAt) (n int64, err error) {
	err = d.walk(r, func([]byte) error {
		n++
		return nil
	})
	return n, err
}

// The end record of a part holds the directory offset of the export in
// 32 bits; the archive cap keeps it below 4 GiB (this does not compile if
// the cap grows beyond).
const _ = uint32(MaxArchiveBytes)

// files calls fn for each entry of the archive in the order of the
// directory. Only the entries of one part are in memory at one time.
func (d directory) files(r io.ReaderAt, fn func(*zip.File) error) error {
	var part bytes.Buffer
	records := 0
	flush := func() error {
		if records == 0 {
			return nil
		}
		n := part.Len()
		// The end record of the part. Its directory offset is the one of
		// the export, so archive/zip counts the header offsets from the
		// same base. The offset is below 4 GiB (the archive cap), so a part
		// needs no zip64 end record.
		var e [endLen]byte
		le := binary.LittleEndian
		le.PutUint32(e[:], endSignature)
		le.PutUint16(e[8:], uint16(records))
		le.PutUint16(e[10:], uint16(records))
		le.PutUint32(e[12:], uint32(n))
		le.PutUint32(e[16:], uint32(d.start-d.base))
		part.Write(e[:])
		v := &partView{r: r, dir: d.start, tail: part.Bytes(), left: int64(n) + openSlack}
		zr, err := zip.NewReader(v, d.start+int64(part.Len()))
		if err != nil {
			return fmt.Errorf("%w: %v", ErrNotZip, err)
		}
		if len(zr.File) != records {
			return fmt.Errorf("%w: %d entries of %d records", ErrNotZip, len(zr.File), records)
		}
		v.left = -1 // the reads of the entries have their own caps
		for _, zf := range zr.File {
			if err := fn(zf); err != nil {
				return err
			}
		}
		part.Reset()
		records = 0
		return nil
	}
	err := d.walk(r, func(rec []byte) error {
		if records == partRecords || (records > 0 && part.Len()+len(rec) > partBytes) {
			if err := flush(); err != nil {
				return err
			}
		}
		records++
		part.Write(rec)
		return nil
	})
	if err != nil {
		return err
	}
	return flush()
}

// openSlack covers the reads of zip.NewReader besides the records of a
// part and its end record: the search for the end record (1 KiB), the
// zip64 records (76 bytes; a part of exactly 65535 bytes makes archive/zip
// look for them) and one probe header (46 + 3 x 65535 bytes) of a base
// above 0.
const openSlack = 512 << 10

// partView is the archive of one part: the bytes of the export before its
// directory, then the records of the part and an end record. left bounds
// the bytes that zip.NewReader reads, so that a crafted record cannot send
// it to another place with more records; left < 0 is no limit.
type partView struct {
	r    io.ReaderAt
	dir  int64
	tail []byte
	left int64
}

func (v *partView) ReadAt(p []byte, off int64) (int, error) {
	if v.left >= 0 {
		if int64(len(p)) > v.left {
			return 0, fmt.Errorf("%w: the directory of a part is above its size", ErrNotZip)
		}
		v.left -= int64(len(p))
	}
	n := 0
	if off < v.dir {
		m, err := v.r.ReadAt(p[:min(int64(len(p)), v.dir-off)], off)
		n = m
		if err != nil || n == len(p) {
			return n, err
		}
		off += int64(n)
	}
	m, err := bytes.NewReader(v.tail).ReadAt(p[n:], off-v.dir)
	return n + m, err
}
