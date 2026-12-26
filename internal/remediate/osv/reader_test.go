package osv_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coderpunch/plumbline/internal/remediate/osv"
	"github.com/coderpunch/plumbline/internal/remediate/osvtest"
)

func zipOf(t *testing.T, entries map[string][]byte, order ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, n := range order {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: n, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(entries[n])
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func emptyDir(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Errorf("spool directory not empty after the read: %v (Spec 4.11.3: the task removes the file on each path)", ents)
	}
}

// TestReadFixture: Spec 4.11.3 "Data source": the export is read one record
// at a time; a record that does not parse is skipped and counted; the
// fields of the record are decoded.
func TestReadFixture(t *testing.T) {
	dir := t.TempDir()
	z := osvtest.Load("npm").Zip()
	var ids []string
	var withdrawn int
	st, err := osv.Read(context.Background(), bytes.NewReader(z), int64(len(z)), osv.ReadOptions{Dir: dir}, func(r *osv.Record) error {
		ids = append(ids, r.ID)
		if r.Withdrawn {
			withdrawn++
		}
		if len(r.Affected) != 1 || r.Affected[0].Ecosystem != "npm" || r.Affected[0].Name == "" {
			t.Errorf("record %s affected = %+v", r.ID, r.Affected)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.Entries != 8 || st.Records != 7 || st.Broken != 1 || st.Oversize != 0 || len(ids) != 7 || withdrawn != 1 {
		t.Errorf("stats %+v, ids %v, withdrawn %d", st, ids, withdrawn)
	}
	emptyDir(t, dir)
}

// TestReadCaps: Spec 4.11.3 caps (release constants, ADR-039; M5 Q-72,
// Q-73, C-2): a non-zip file fails (ErrNotZip); the archive cap on
// Content-Length before the copy and again during the copy; an entry above
// the entry cap is skipped and counted; beyond min(4 x archive, 4 GiB)
// decompressed the read fails. The temp file is removed on each path.
func TestReadCaps(t *testing.T) {
	small := zipOf(t, map[string][]byte{"a.json": []byte(`{"id":"A","modified":"2026-12-01T00:00:00Z"}`)}, "a.json")
	big := bytes.Repeat([]byte(" "), 3000)
	oversize := zipOf(t, map[string][]byte{
		"a.json": []byte(`{"id":"A","modified":"2026-12-01T00:00:00Z"}`),
		"b.json": append([]byte(`{"id":"B","modified":"2026-12-01T00:00:00Z","x":"`), append(big, '"', '}')...),
	}, "a.json", "b.json")
	zeros := map[string][]byte{}
	var order []string
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		zeros[n] = make([]byte, 1<<20) // compresses to about 1 KiB each
		order = append(order, n)
	}
	bomb := zipOf(t, zeros, order...)
	cases := []struct {
		name     string
		body     []byte
		length   int64
		o        osv.ReadOptions
		err      error
		oversize int
		records  int
	}{
		{"not zip", []byte("<html>not a zip</html>"), -1, osv.ReadOptions{}, osv.ErrNotZip, 0, 0},
		{"empty body", nil, 0, osv.ReadOptions{}, osv.ErrNotZip, 0, 0},
		{"Content-Length above the cap", small, 1 << 40, osv.ReadOptions{}, osv.ErrTooLarge, 0, 0},
		{"copy above the cap, no length", small, -1, osv.ReadOptions{MaxArchiveBytes: int64(len(small)) - 1}, osv.ErrTooLarge, 0, 0},
		{"copy at the cap", small, -1, osv.ReadOptions{MaxArchiveBytes: int64(len(small))}, nil, 0, 1},
		{"entry above the entry cap", oversize, int64(len(oversize)), osv.ReadOptions{MaxEntryBytes: 1000}, nil, 1, 1},
		{"total above 4 x archive", bomb, int64(len(bomb)), osv.ReadOptions{MaxEntryBytes: 2 << 20}, osv.ErrTotalTooLarge, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			c.o.Dir = dir
			var n int
			st, err := osv.Read(context.Background(), bytes.NewReader(c.body), c.length, c.o, func(*osv.Record) error { n++; return nil })
			if !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if c.err == nil && (st.Oversize != c.oversize || n != c.records) {
				t.Errorf("stats %+v, records %d", st, n)
			}
			emptyDir(t, dir)
		})
	}
}

// TestReadStops: an error of the callback and an ended context stop the
// read; the temp file is removed; a missing spool directory fails.
func TestReadStops(t *testing.T) {
	dir := t.TempDir()
	z := osvtest.Load("npm").Zip()
	stop := errors.New("stop")
	if _, err := osv.Read(context.Background(), bytes.NewReader(z), -1, osv.ReadOptions{Dir: dir}, func(*osv.Record) error { return stop }); !errors.Is(err, stop) {
		t.Errorf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := osv.Read(ctx, bytes.NewReader(z), -1, osv.ReadOptions{Dir: dir}, func(*osv.Record) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	emptyDir(t, dir)
	if _, err := osv.Read(context.Background(), strings.NewReader(""), -1, osv.ReadOptions{Dir: dir + "/missing"}, nil); err == nil {
		t.Error("a missing spool directory must fail")
	}
	if _, err := osv.Read(context.Background(), errReader{}, -1, osv.ReadOptions{Dir: dir}, nil); err == nil {
		t.Error("a body read error must fail")
	}
	emptyDir(t, dir)
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// TestParseRecord: Spec 4.11.3: the record decode is not strict, reads
// only the listed fields, and skips (ErrBrokenRecord) what it cannot use.
func TestParseRecord(t *testing.T) {
	ok := []string{
		`{"id":"A","modified":"2026-12-01T00:00:00Z","unknown":{"x":1}}`,
		`{"id":"A","modified":"2026-12-01T00:00:00.123456Z","affected":[{"package":"x"}]}`,
		`{"id":"A","modified":"2026-12-01T01:00:00+01:00","severity":{"not":"a list"},"database_specific":"x"}`,
		`{"id":"A","modified":"2026-12-01T00:00:00Z","withdrawn":null}`,
		`{"id":"A","modified":"2026-12-01T00:00:00Z","withdrawn":""}`,
	}
	for _, s := range ok {
		r, err := osv.ParseRecord([]byte(s))
		if err != nil {
			t.Errorf("ParseRecord(%s): %v", s, err)
			continue
		}
		if r.Withdrawn {
			t.Errorf("%s: withdrawn", s)
		}
	}
	broken := []string{
		``, `[]`, `"x"`, `{"modified":"2026-12-01T00:00:00Z"}`, `{"id":"","modified":"2026-12-01T00:00:00Z"}`,
		`{"id":1,"modified":"2026-12-01T00:00:00Z"}`, `{"id":"A"}`, `{"id":"A","modified":"yesterday"}`,
		`{"id":"A","modified":"2026-12-01T00:00:00Z","affected":{}}`, `{"id":"A","modified":"2026-12-01T00:00:00Z","affected":[1]}`,
		`{"id":"` + strings.Repeat("x", 257) + `","modified":"2026-12-01T00:00:00Z"}`,
	}
	for _, s := range broken {
		if _, err := osv.ParseRecord([]byte(s)); !errors.Is(err, osv.ErrBrokenRecord) {
			t.Errorf("ParseRecord(%.60s) = %v, want ErrBrokenRecord", s, err)
		}
	}
	r, _ := osv.ParseRecord([]byte(`{"id":"A","modified":"2026-12-01T00:00:00Z","withdrawn":"2026-12-02T00:00:00Z"}`))
	if !r.Withdrawn {
		t.Error("withdrawn not read")
	}
}

// TestCapConstants pins the release constants of Spec 4.11.3 "Data source"
// (ADR-039; M5 Q-72, Q-73, C-2): the archive has at most
// remediateArchiveMaxBytes (512 MiB), an entry at most 4 MiB decompressed,
// all entries together at most min(4 x archive size, 4 GiB), and the
// central directory at most remediateArchiveMaxEntries (2,000,000)
// records. A smaller cap would skip real records (the largest npm entry
// had 1,148,610 bytes) or fail growing exports.
func TestCapConstants(t *testing.T) {
	if osv.MaxArchiveBytes != 512<<20 || osv.MaxEntryBytes != 4<<20 || osv.MaxTotalBytes != 4<<30 || osv.MaxEntries != 2_000_000 {
		t.Errorf("caps archive %d entry %d total %d entries %d", osv.MaxArchiveBytes, osv.MaxEntryBytes, osv.MaxTotalBytes, osv.MaxEntries)
	}
}

// hexJSON returns a record of exactly size bytes whose padding is random
// hex from a fixed seed: it deflates to about half its size, so 4 x the
// archive size stays above the decompressed total.
func hexJSON(t *testing.T, id string, size int) []byte {
	t.Helper()
	head := []byte(`{"id":"` + id + `","modified":"2026-12-01T00:00:00Z","x":"`)
	pad := size - len(head) - 2
	if pad < 0 {
		t.Fatalf("size %d too small", size)
	}
	r := rand.New(rand.NewChaCha8([32]byte{7}))
	const digits = "0123456789abcdef"
	b := make([]byte, 0, size)
	b = append(b, head...)
	for range pad {
		b = append(b, digits[r.IntN(16)])
	}
	b = append(b, '"', '}')
	return b
}

// TestReadDefaultCaps: Spec 4.11.3 caps with the default options (no test
// override): an entry of the size of the largest real npm record
// (1,148,610 bytes) and an entry of exactly 4 MiB are read; an entry of
// 4 MiB + 1 byte is skipped and counted, without an error; a Content-Length
// of exactly 512 MiB passes the check before the copy, one byte more fails.
func TestReadDefaultCaps(t *testing.T) {
	npm := hexJSON(t, "NPM", 1_148_610)
	atCap := hexJSON(t, "AT", int(osv.MaxEntryBytes))
	above := append(bytes.Repeat([]byte(" "), int(osv.MaxEntryBytes)-len(`{"id":"B","modified":"2026-12-01T00:00:00Z"}`)+1),
		[]byte(`{"id":"B","modified":"2026-12-01T00:00:00Z"}`)...)
	if int64(len(above)) != osv.MaxEntryBytes+1 || int64(len(atCap)) != osv.MaxEntryBytes {
		t.Fatalf("fixture sizes %d %d", len(above), len(atCap))
	}
	cases := []struct {
		name              string
		z                 []byte
		length            int64
		records, oversize int
		err               error
	}{
		{"largest npm record", zipOf(t, map[string][]byte{"a": npm}, "a"), -1, 1, 0, nil},
		{"entry at 4 MiB", zipOf(t, map[string][]byte{"a": atCap}, "a"), -1, 1, 0, nil},
		{"entry above 4 MiB", zipOf(t, map[string][]byte{"a": npm, "b": above}, "a", "b"), -1, 1, 1, nil},
		{"Content-Length at 512 MiB", zipOf(t, map[string][]byte{"a": npm}, "a"), 512 << 20, 1, 0, nil},
		{"Content-Length above 512 MiB", zipOf(t, map[string][]byte{"a": npm}, "a"), 512<<20 + 1, 0, 0, osv.ErrTooLarge},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			var n int
			st, err := osv.Read(context.Background(), bytes.NewReader(c.z), c.length, osv.ReadOptions{Dir: dir}, func(*osv.Record) error { n++; return nil })
			if !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if c.err == nil && (n != c.records || st.Records != c.records || st.Oversize != c.oversize || st.Broken != 0) {
				t.Errorf("stats %+v, records %d; want records %d oversize %d", st, n, c.records, c.oversize)
			}
			emptyDir(t, dir)
		})
	}
}

// TestReadLyingHeader: Spec 4.11.3 entry cap: the header size is not
// trusted. An entry whose header claims 10 bytes but that inflates to
// 5 MiB is not read beyond the claim: the zip reader fails it (ErrFormat),
// and the scan skips it as a broken entry.
func TestReadLyingHeader(t *testing.T) {
	var data bytes.Buffer
	fw, _ := flate.NewWriter(&data, flate.BestCompression)
	_, _ = fw.Write(make([]byte, 5<<20))
	_ = fw.Close()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.CreateRaw(&zip.FileHeader{Name: "lie.json", Method: zip.Deflate, CompressedSize64: uint64(data.Len()), UncompressedSize64: 10})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(data.Bytes())
	_ = zw.Close()
	dir := t.TempDir()
	st, err := osv.Read(context.Background(), bytes.NewReader(buf.Bytes()), -1, osv.ReadOptions{Dir: dir}, func(*osv.Record) error { return nil })
	if err != nil || st.Broken != 1 || st.Records != 0 {
		t.Errorf("stats %+v, err %v; want one broken entry", st, err)
	}
	emptyDir(t, dir)
}

// ratioZip returns an archive of a stored (incompressible) padding entry
// and a deflated entry of zero bytes, whose decompressed total is about
// 4 x the archive size plus delta.
func ratioZip(t *testing.T, delta int) (z []byte, total int) {
	t.Helper()
	pad := make([]byte, 256<<10)
	r := rand.New(rand.NewChaCha8([32]byte{9}))
	for i := range pad {
		pad[i] = byte(r.Uint32())
	}
	build := func(zeros int) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.CreateHeader(&zip.FileHeader{Name: "pad", Method: zip.Store})
		_, _ = w.Write(pad)
		w, _ = zw.CreateHeader(&zip.FileHeader{Name: "zeros", Method: zip.Deflate})
		_, _ = w.Write(make([]byte, zeros))
		_ = zw.Close()
		return buf.Bytes()
	}
	zeros := 3 * len(pad)
	for range 20 {
		z = build(zeros)
		total = len(pad) + zeros
		want := 4*len(z) + delta
		if total == want {
			return z, total
		}
		zeros += want - total
	}
	t.Fatalf("no archive with total = 4 x size %+d", delta)
	return nil, 0
}

// TestReadTotalCapBoundary: Spec 4.11.3: all entries together have at most
// min(4 x archive size, 4 GiB) decompressed. An archive that decompresses
// to 4 x its size minus 64 bytes is read; one that decompresses to 4 x its
// size plus 64 bytes fails with ErrTotalTooLarge.
func TestReadTotalCapBoundary(t *testing.T) {
	for _, c := range []struct {
		delta int
		err   error
	}{{-64, nil}, {0, nil}, {64, osv.ErrTotalTooLarge}} {
		z, total := ratioZip(t, c.delta)
		dir := t.TempDir()
		st, err := osv.Read(context.Background(), bytes.NewReader(z), int64(len(z)), osv.ReadOptions{Dir: dir}, func(*osv.Record) error { return nil })
		if !errors.Is(err, c.err) {
			t.Errorf("total %d, archive %d (4x %d): err = %v, want %v", total, len(z), 4*len(z), err, c.err)
		}
		if c.err == nil && st.Broken != 2 {
			t.Errorf("stats %+v: both entries must be read (they are not records)", st)
		}
		emptyDir(t, dir)
	}
}

// minimalDirectory returns a crafted archive with one local header and n
// central-directory records of 46 bytes (no name) that all point to it, and
// an end record whose record count is n modulo 65536. The zip reader of
// the standard library compares only these 16 bits and reads records up
// to the first bad header, so the count of the end record bounds no
// records.
func minimalDirectory(n int) []byte {
	var b bytes.Buffer
	le := binary.LittleEndian
	local := make([]byte, 30)
	le.PutUint32(local, 0x04034b50)
	le.PutUint16(local[4:], 20)
	b.Write(local)
	dirOff := b.Len()
	rec := make([]byte, 46)
	le.PutUint32(rec, 0x02014b50)
	le.PutUint16(rec[4:], 20)
	le.PutUint16(rec[6:], 20)
	for range n {
		b.Write(rec)
	}
	end := make([]byte, 22)
	le.PutUint32(end, 0x06054b50)
	le.PutUint16(end[8:], uint16(n))
	le.PutUint16(end[10:], uint16(n))
	le.PutUint32(end[12:], uint32(46*n))
	le.PutUint32(end[16:], uint32(dirOff))
	b.Write(end)
	return b.Bytes()
}

// TestReadEntryCount: Spec 4.11.3 "Data source" (OSV data is untrusted
// input, ADR-013): the central directory has at most
// remediateArchiveMaxEntries records; beyond, the read fails with
// ErrTooManyEntries before it opens an entry. The count holds one record in
// memory, so a crafted directory far above the cap costs no memory for its
// records (Spec 10.2.3).
func TestReadEntryCount(t *testing.T) {
	entries := map[string][]byte{}
	var order []string
	for _, n := range []string{"a", "b", "c", "d"} {
		entries[n] = []byte(`{"id":"` + n + `","modified":"2026-12-01T00:00:00Z"}`)
		order = append(order, n)
	}
	four := zipOf(t, entries, order...)
	for _, c := range []struct {
		name string
		max  int64
		err  error
	}{{"at the cap", 4, nil}, {"above the cap", 3, osv.ErrTooManyEntries}} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := osv.Read(context.Background(), bytes.NewReader(four), -1, osv.ReadOptions{Dir: dir, MaxEntries: c.max}, func(*osv.Record) error { return nil })
			if !errors.Is(err, c.err) || (c.err == nil && st.Records != 4) {
				t.Errorf("err = %v (want %v), stats %+v", err, c.err, st)
			}
			emptyDir(t, dir)
		})
	}

	t.Run("crafted directory", func(t *testing.T) {
		const n = 200_000 // about 37 MB of heap if the reader built them all
		z := minimalDirectory(n)
		dir := t.TempDir()
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		_, err := osv.Read(context.Background(), bytes.NewReader(z), int64(len(z)), osv.ReadOptions{Dir: dir, MaxEntries: 1000}, func(*osv.Record) error { return nil })
		runtime.ReadMemStats(&after)
		if !errors.Is(err, osv.ErrTooManyEntries) || !strings.Contains(err.Error(), "200000 records") {
			t.Errorf("err = %v, want ErrTooManyEntries with the count of the records", err)
		}
		if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 12<<20 {
			t.Errorf("the read allocated %d bytes for a directory of %d records above the cap: the reader built the files", alloc, n)
		}
		emptyDir(t, dir)
	})
}

// TestRemoveSpool is Spec 10.2.3 / 4.11.3 (M5 Q-72: the file is removed on
// each path): the spool files that a killed container left in the emptyDir
// remediate-spool are removed; other files stay.
func TestRemoveSpool(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"osv-1.zip", "osv-2345.zip", "keep.txt", "osv-x.tar"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	n, err := osv.RemoveSpool(dir)
	if err != nil || n != 2 {
		t.Fatalf("removed %d, err %v; want 2", n, err)
	}
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "keep.txt,osv-x.tar" {
		t.Errorf("left %v", names)
	}
	if n, err := osv.RemoveSpool(filepath.Join(dir, "missing")); err != nil || n != 0 {
		t.Errorf("a missing directory: %d, %v", n, err)
	}
}

// TestParseRecordNUL is Spec 4.11.3 "Data source" ("It skips a record that
// it cannot parse and counts it"; ADR-013): an advisory ID with U+0000 is a
// broken record, because the text columns of PostgreSQL cannot hold it
// (the seen set and trigger_ref would fail the transaction of the last
// enqueue on each run).
func TestParseRecordNUL(t *testing.T) {
	for _, s := range []string{
		`{"id":"X\u0000Y","modified":"2026-12-01T00:00:00Z"}`,
		`{"id":"\u0000","modified":"2026-12-01T00:00:00Z"}`,
	} {
		if _, err := osv.ParseRecord([]byte(s)); !errors.Is(err, osv.ErrBrokenRecord) {
			t.Errorf("ParseRecord(%s) = %v, want ErrBrokenRecord", s, err)
		}
	}
}

// TestParseRecordModifiedPrecision is Spec 4.11.3 step 3 and 3.2.15 ("the
// overlap never enqueues twice"): the modified time is cut to microseconds,
// the precision of remediate_advisory_seen.modified (timestamptz), so the
// seen check matches the stored value.
func TestParseRecordModifiedPrecision(t *testing.T) {
	r, err := osv.ParseRecord([]byte(`{"id":"A","modified":"2026-12-20T01:00:00.123456789+01:00"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 20, 0, 0, 0, 123456000, time.UTC)
	if !r.Modified.Equal(want) || r.Modified.Location() != time.UTC {
		t.Errorf("modified %s, want %s", r.Modified, want)
	}
}
