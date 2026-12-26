package osv_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/coderpunch/plumbline/internal/remediate/osv"
)

// record is the smallest record that ParseRecord accepts.
func record(id string) []byte {
	return []byte(`{"id":"` + id + `","modified":"2026-12-01T00:00:00Z"}`)
}

// named returns an archive with n records whose entry names have the length
// of the names of the export (MAL-2026-0123456.json, 21 bytes). Only the
// first entries are compressed: the compressor costs most of the time of a
// large archive. The header offsets count from the start of the file, also
// with a prefix (see namedBase).
func named(t testing.TB, n int, prefix, comment string) []byte {
	t.Helper()
	return namedBase(t, n, prefix, comment, true)
}

// namedBase is named; with absolute false, the header offsets of an
// archive with a prefix count from the end of the prefix (a base above 0,
// as a self-extracting archive).
func namedBase(t testing.TB, n int, prefix, comment string, absolute bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString(prefix)
	zw := zip.NewWriter(&buf)
	if prefix != "" && absolute {
		zw.SetOffset(int64(len(prefix)))
	}
	for i := range n {
		id := fmt.Sprintf("MAL-2026-%07d", i)
		method := zip.Store
		if i < 100 {
			method = zip.Deflate
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: id + ".json", Method: method})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(record(id))
	}
	_ = zw.SetComment(comment)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// readIDs returns the IDs of the records in the order of the calls.
func readIDs(t testing.TB, z []byte, o osv.ReadOptions) ([]string, osv.Stats, error) {
	t.Helper()
	o.Dir = t.TempDir()
	var ids []string
	st, err := osv.Read(context.Background(), bytes.NewReader(z), int64(len(z)), o, func(r *osv.Record) error {
		ids = append(ids, r.ID)
		return nil
	})
	return ids, st, err
}

// stdIDs reads the archive with archive/zip alone.
func stdIDs(t testing.TB, z []byte) []string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		r, err := osv.ParseRecord(b)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, r.ID)
	}
	return ids
}

// TestReadParts: Spec 4.11.3 "Data source": the scan gives the directory to
// the zip reader of the standard library in parts. The records and their
// order are those of that reader for the whole archive: with a number of
// entries at the edges of a part, with a zip64 end record (65535 entries or
// more, as the npm export), with bytes before the archive (header offsets
// from the start of the file, or from the end of the bytes: a base above
// 0) and with a comment.
func TestReadParts(t *testing.T) {
	const part = 8192
	for _, c := range []struct {
		n               int
		prefix, comment string
		relative        bool
	}{
		{0, "", "", false}, {1, "", "", false}, {part - 1, "", "", false}, {part, "", "", false}, {part + 1, "", "", false},
		{part + 5, "", "a comment", false}, {part + 1, "bytes before the archive", "", false},
		{part + 1, "bytes before the archive", "", true}, {65536 + 3, "", "", false},
	} {
		t.Run(fmt.Sprintf("%d entries, prefix %d, comment %d, relative %v", c.n, len(c.prefix), len(c.comment), c.relative), func(t *testing.T) {
			t.Parallel()
			z := namedBase(t, c.n, c.prefix, c.comment, !c.relative)
			got, st, err := readIDs(t, z, osv.ReadOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if want := stdIDs(t, z); !slices.Equal(got, want) || st.Records != c.n || st.Entries != c.n || st.Broken+st.Oversize != 0 {
				t.Errorf("%d records, want %d in the order of the directory; stats %+v", len(got), len(want), st)
			}
		})
	}
}

// TestReadPartBytes: a part ends before the record that goes above its
// size: records with a comment of 65535 bytes (16 of them fill 1 MiB) are
// read in their order.
func TestReadPartBytes(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	comment := strings.Repeat("c", 65535)
	const n = 40
	for i := range n {
		id := fmt.Sprintf("GHSA-%04d", i)
		w, err := zw.CreateHeader(&zip.FileHeader{Name: id + ".json", Method: zip.Deflate, Comment: comment})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(record(id))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	got, st, err := readIDs(t, buf.Bytes(), osv.ReadOptions{})
	if err != nil || !slices.Equal(got, stdIDs(t, buf.Bytes())) || st.Records != n {
		t.Errorf("err %v, %d records, stats %+v", err, len(got), st)
	}
}

// TestReadEntryCountExact: Spec 4.11.3 "Data source": the central
// directory has at most remediateArchiveMaxEntries records, for each length
// of their names (review finding osv-dir-count): with names of the length
// of the export (21 bytes), an archive with exactly the cap is read, and
// one record more fails with ErrTooManyEntries, its count in the message
// and no entry read before. The cap of 50,000 is far above the slack of a
// byte budget of 46 bytes for each record.
func TestReadEntryCountExact(t *testing.T) {
	const limit = 50_000
	for _, c := range []struct {
		n    int
		want error
	}{{limit, nil}, {limit + 1, osv.ErrTooManyEntries}} {
		z := named(t, c.n, "", "")
		ids, st, err := readIDs(t, z, osv.ReadOptions{MaxEntries: limit})
		if !errors.Is(err, c.want) {
			t.Fatalf("%d entries: err = %v, want %v", c.n, err, c.want)
		}
		if c.want == nil && (st.Records != c.n || !slices.Equal(ids, stdIDs(t, z))) {
			t.Errorf("%d entries: %d records, stats %+v; want all records in the order of the directory", c.n, len(ids), st)
		}
		if c.want != nil && (len(ids) != 0 || st.Entries != 0 || !strings.Contains(err.Error(), strconv.Itoa(c.n))) {
			t.Errorf("%d entries: %d entries were read before the count; err %q must name the count", c.n, st.Entries, err)
		}
	}
}

// genArchive is an io.Reader of a crafted export: one stored local entry
// with a minimal record, then n central-directory records that all point
// to it, each with its own name of the length of the names of the export
// (MAL-2026-0123456.json, 21 bytes), then the end records of the format (a
// zip64 end record from 65535 records on, as the zip writer of Go writes
// it). It makes the bytes on the fly, so the heap of a test holds no
// archive for any n.
type genArchive struct {
	n, next    int // records, next record to write
	body, name []byte
	crc        uint32
	stage      int // 0 local entry, 1 records, 2 end records, 3 done
	off        int // bytes made so far
	dirStart   int
	mem, buf   []byte
}

func newGenArchive(n int) *genArchive {
	g := &genArchive{n: n, body: record("MAL-2026-0000000"), name: []byte("MAL-2026-0000000.json")}
	g.crc = crc32.ChecksumIEEE(g.body)
	return g
}

func (g *genArchive) Read(p []byte) (int, error) {
	for len(g.buf) == 0 {
		if !g.fill() {
			return 0, io.EOF
		}
	}
	k := copy(p, g.buf)
	g.buf = g.buf[k:]
	return k, nil
}

// fill makes the next bytes; false at the end.
func (g *genArchive) fill() bool {
	le := binary.LittleEndian
	b := g.mem[:0]
	switch g.stage {
	case 0:
		b = le.AppendUint32(b, 0x04034b50)
		b = le.AppendUint16(b, 20) // version
		b = le.AppendUint16(b, 0)  // flags
		b = le.AppendUint16(b, 0)  // stored
		b = le.AppendUint32(b, 0)  // time and date
		b = le.AppendUint32(b, g.crc)
		b = le.AppendUint32(b, uint32(len(g.body)))
		b = le.AppendUint32(b, uint32(len(g.body)))
		b = le.AppendUint16(b, uint16(len(g.name)))
		b = le.AppendUint16(b, 0)
		b = append(b, g.name...)
		b = append(b, g.body...)
		g.dirStart = len(b)
		g.stage = 1
	case 1:
		for k := 0; k < 1024 && g.next < g.n; k++ {
			b = le.AppendUint32(b, 0x02014b50)
			b = le.AppendUint16(b, 20) // version made by
			b = le.AppendUint16(b, 20) // version needed
			b = le.AppendUint16(b, 0)  // flags
			b = le.AppendUint16(b, 0)  // stored
			b = le.AppendUint32(b, 0)  // time and date
			b = le.AppendUint32(b, g.crc)
			b = le.AppendUint32(b, uint32(len(g.body)))
			b = le.AppendUint32(b, uint32(len(g.body)))
			b = le.AppendUint16(b, uint16(len(g.name)))
			b = le.AppendUint16(b, 0) // extra
			b = le.AppendUint16(b, 0) // comment
			b = le.AppendUint16(b, 0) // disk
			b = le.AppendUint16(b, 0) // internal attributes
			b = le.AppendUint32(b, 0) // external attributes
			b = le.AppendUint32(b, 0) // the local entry
			b = append(b, "MAL-2026-"...)
			for d := 1_000_000; d > 0; d /= 10 {
				b = append(b, byte('0'+g.next/d%10))
			}
			b = append(b, ".json"...)
			g.next++
		}
		if g.next == g.n {
			g.stage = 2
		}
	case 2:
		dirEnd := g.off
		dirSize := dirEnd - g.dirStart
		records, size, at := uint16(g.n), uint32(dirSize), uint32(g.dirStart)
		if g.n >= 0xffff {
			b = le.AppendUint32(b, 0x06064b50)
			b = le.AppendUint64(b, 44)
			b = le.AppendUint16(b, 45)
			b = le.AppendUint16(b, 45)
			b = le.AppendUint32(b, 0)
			b = le.AppendUint32(b, 0)
			b = le.AppendUint64(b, uint64(g.n))
			b = le.AppendUint64(b, uint64(g.n))
			b = le.AppendUint64(b, uint64(dirSize))
			b = le.AppendUint64(b, uint64(g.dirStart))
			b = le.AppendUint32(b, 0x07064b50)
			b = le.AppendUint32(b, 0)
			b = le.AppendUint64(b, uint64(dirEnd))
			b = le.AppendUint32(b, 1)
			records, size, at = 0xffff, 0xffffffff, 0xffffffff
		}
		b = le.AppendUint32(b, 0x06054b50)
		b = le.AppendUint32(b, 0) // disks
		b = le.AppendUint16(b, records)
		b = le.AppendUint16(b, records)
		b = le.AppendUint32(b, size)
		b = le.AppendUint32(b, at)
		b = le.AppendUint16(b, 0)
		g.stage = 3
	default:
		return false
	}
	g.mem, g.buf = b, b
	g.off += len(b)
	return true
}

// TestReadReleaseCap: Spec 4.11.3 "Data source" with the release constant
// remediateArchiveMaxEntries (2,000,000), Spec 10.2.3 (the memory of the
// api replica) and the review findings osv-dir-count and osv-dir-heap. An
// export with exactly 2,000,000 records whose names have the length of the
// names of the export passes the count (a byte budget of 46 bytes for each
// record refused it), and the live heap stays at 1 to 8 MiB above the base
// while its first parts are read (archive/zip alone holds about 460 MiB for
// these records before the first entry). The read stops after the third
// part: each part is read in the same way, and TestReadDirectoryMemory
// reads 300,000 records to the end. 2,000,001 records fail with
// ErrTooManyEntries and the count before the first entry is read.
func TestReadReleaseCap(t *testing.T) {
	t.Run("at the cap", func(t *testing.T) {
		const stopAfter = 3*8192 + 1 // the first record of the fourth part
		dir := t.TempDir()
		var base, m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&base)
		var peak uint64
		probes := 0
		ctx := &probeContext{Context: context.Background(), probe: func() {
			// Read checks the context before each entry; a probe in each
			// part measures the heap with the entries of that part.
			if probes++; probes%4099 == 0 {
				runtime.GC()
				runtime.ReadMemStats(&m)
				peak = max(peak, m.HeapAlloc-min(m.HeapAlloc, base.HeapAlloc))
			}
		}}
		errStop := errors.New("stop")
		records := 0
		st, err := osv.Read(ctx, newGenArchive(int(osv.MaxEntries)), -1, osv.ReadOptions{Dir: dir}, func(*osv.Record) error {
			if records++; records == stopAfter {
				return errStop
			}
			return nil
		})
		if !errors.Is(err, errStop) || st.Entries != stopAfter || st.Records != stopAfter {
			t.Fatalf("err %v, stats %+v; want the records of the first parts", err, st)
		}
		if peak < 1<<20 || peak > 8<<20 {
			t.Errorf("live heap %d bytes above the base, want 1 to 8 MiB", peak)
		}
		t.Logf("live heap at the peak: %d KiB for %d records", peak>>10, osv.MaxEntries)
		emptyDir(t, dir)
	})
	t.Run("above the cap", func(t *testing.T) {
		n := int(osv.MaxEntries) + 1
		dir := t.TempDir()
		called := false
		st, err := osv.Read(context.Background(), newGenArchive(n), -1, osv.ReadOptions{Dir: dir}, func(*osv.Record) error { called = true; return nil })
		if !errors.Is(err, osv.ErrTooManyEntries) || !strings.Contains(err.Error(), "2000001") {
			t.Errorf("err = %v, want ErrTooManyEntries with the count 2000001", err)
		}
		if called || st.Entries != 0 {
			t.Errorf("stats %+v: no entry may be read before the count", st)
		}
		emptyDir(t, dir)
	})
}

// TestReadDirectoryMemory: Spec 10.2.3: the memory of the scan does not
// grow with the number of the directory records. The live heap of a read
// of 300,000 minimal records stays below 8 MiB (archive/zip alone holds
// about 53 MiB).
func TestReadDirectoryMemory(t *testing.T) {
	const n = 300_000
	z := minimalDirectory(n)
	var base, m runtime.MemStats
	runtime.GC()
	runtime.GC() // the pools of the earlier tests need two
	runtime.ReadMemStats(&base)
	var peak uint64
	calls := 0
	dir := t.TempDir()
	ctx := &probeContext{Context: context.Background(), probe: func() {
		// Read checks the context before each entry.
		if calls++; calls%99_991 == 0 {
			runtime.GC()
			runtime.ReadMemStats(&m)
			peak = max(peak, m.HeapAlloc-min(m.HeapAlloc, base.HeapAlloc))
		}
	}}
	st, err := osv.Read(ctx, bytes.NewReader(z), int64(len(z)), osv.ReadOptions{Dir: dir}, func(*osv.Record) error { return nil })
	if err != nil || st.Entries != n {
		t.Fatalf("err %v, stats %+v", err, st)
	}
	runtime.KeepAlive(z) // the base holds the archive too
	// A part of 8192 records alone holds more than 1 MiB: a lower number
	// would mean that the probe measured nothing.
	if peak < 1<<20 || peak > 8<<20 {
		t.Errorf("live heap %d bytes above the base, want 1 to 8 MiB", peak)
	}
	t.Logf("live heap at the peak: %d KiB for %d records", peak>>10, n)
}

type probeContext struct {
	context.Context
	probe func()
}

func (c *probeContext) Err() error { c.probe(); return c.Context.Err() }

// TestReadEndRecordLikeStdlib: Spec 4.11.3 "Data source" ("A file that is
// not a zip archive fails the task"): the scan finds the end record and
// checks the record count as the zip reader of the standard library does
// for the whole archive, so the parts change no verdict. Each archive is
// read, or fails with ErrNotZip, as archive/zip.NewReader decides: bytes
// after the end record in the last 65 KiB, a comment of 65535 bytes, a
// last end signature whose comment does not fit, and an end record that
// counts one record more than the directory has. Design choice: header
// offsets that count from before the start of the file (a negative base)
// fail, although archive/zip opens such an archive.
func TestReadEndRecordLikeStdlib(t *testing.T) {
	three := named(t, 3, "", "")
	le := binary.LittleEndian
	withEnd := func(z []byte, f func(end []byte)) []byte {
		z = slices.Clone(z)
		f(z[len(z)-22:])
		return z
	}
	fakeEnd := make([]byte, 22)
	le.PutUint32(fakeEnd, 0x06054b50)
	le.PutUint16(fakeEnd[20:], 0xffff) // a comment that does not fit
	for _, c := range []struct {
		name string
		z    []byte
	}{
		{"as written", three},
		{"100 bytes after the end record", append(slices.Clone(three), make([]byte, 100)...)},
		{"1100 bytes after the end record", append(slices.Clone(three), make([]byte, 1100)...)},
		{"a comment of 65535 bytes", named(t, 3, "", strings.Repeat("c", 65535))},
		{"a last end signature whose comment does not fit", append(slices.Clone(three), fakeEnd...)},
		{"the end record counts one record more", withEnd(three, func(e []byte) {
			le.PutUint16(e[8:], 4)
			le.PutUint16(e[10:], 4)
		})},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, stdErr := zip.NewReader(bytes.NewReader(c.z), int64(len(c.z)))
			ids, _, err := readIDs(t, c.z, osv.ReadOptions{})
			switch {
			case stdErr == nil && err != nil:
				t.Errorf("err = %v; archive/zip reads the archive", err)
			case stdErr == nil && !slices.Equal(ids, stdIDs(t, c.z)):
				t.Errorf("records %v, want those of archive/zip", ids)
			case stdErr != nil && !errors.Is(err, osv.ErrNotZip):
				t.Errorf("err = %v, want ErrNotZip; archive/zip: %v", err, stdErr)
			}
		})
	}
	t.Run("negative base", func(t *testing.T) {
		z := withEnd(three, func(e []byte) { le.PutUint32(e[16:], le.Uint32(e[16:])+10) })
		if _, err := zip.NewReader(bytes.NewReader(z), int64(len(z))); err != nil {
			t.Fatalf("archive/zip: %v; the case needs an archive that it opens", err)
		}
		if _, _, err := readIDs(t, z, osv.ReadOptions{}); !errors.Is(err, osv.ErrNotZip) {
			t.Errorf("err = %v, want ErrNotZip", err)
		}
	})
}

// TestReadRefusedPart: Spec 4.11.3 ("A file that is not a zip archive
// fails the task"): a record that archive/zip refuses (a compressed size of
// 0xffffffff without a zip64 field) in the second part fails the read with
// ErrNotZip, as archive/zip refuses the whole archive, after the records of
// the first part (Read: the caller keeps nothing of a failed read).
func TestReadRefusedPart(t *testing.T) {
	z := named(t, 8193, "", "")
	name := []byte("MAL-2026-0008192.json")
	at := bytes.LastIndex(z, name) - 46 // the directory record of the last entry
	if at < 0 || binary.LittleEndian.Uint32(z[at:]) != 0x02014b50 {
		t.Fatalf("no directory record for %s", name)
	}
	binary.LittleEndian.PutUint32(z[at+20:], 0xffffffff)
	if _, err := zip.NewReader(bytes.NewReader(z), int64(len(z))); err == nil {
		t.Fatal("archive/zip reads the archive; the case needs a record that it refuses")
	}
	ids, _, err := readIDs(t, z, osv.ReadOptions{})
	if !errors.Is(err, osv.ErrNotZip) || len(ids) > 8192 {
		t.Errorf("err = %v after %d records, want ErrNotZip and no record of the refused part", err, len(ids))
	}
}

// TestReadBadDirectory: Spec 4.11.3: a file that is no zip archive fails the
// task. A crafted or cut directory gives ErrNotZip or records of the
// archive, never a panic, for each changed byte of the directory and of the
// end records.
func TestReadBadDirectory(t *testing.T) {
	z := named(t, 3, "", "")
	le := binary.LittleEndian
	dirOff := int(le.Uint32(z[len(z)-6:]))
	r := rand.New(rand.NewPCG(1, 2))
	for i := dirOff; i < len(z); i++ {
		for _, v := range []byte{0, 0xff, byte(r.Uint32())} {
			bad := slices.Clone(z)
			bad[i] = v
			_, _, err := readIDs(t, bad, osv.ReadOptions{})
			if err != nil && !errors.Is(err, osv.ErrNotZip) && !errors.Is(err, osv.ErrTotalTooLarge) {
				t.Errorf("byte %d = %#x: err = %v", i, v, err)
			}
		}
	}
	for n := range len(z) {
		if _, _, err := readIDs(t, z[:n], osv.ReadOptions{}); !errors.Is(err, osv.ErrNotZip) {
			t.Fatalf("the first %d of %d bytes: err = %v, want ErrNotZip", n, len(z), err)
		}
	}
}
