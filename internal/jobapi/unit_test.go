package jobapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/klauspost/compress/gzip"
	"golang.org/x/sync/semaphore"

	"github.com/coderpunch/plumbline/internal/config"
	"github.com/coderpunch/plumbline/internal/logstore"
	"github.com/coderpunch/plumbline/internal/queue"
)

// TestReadBody checks the body read of an upload (Spec 7.5): the limit, an
// error of the client, and that the body is in memory one time only. A
// buffer that grows holds the bytes two times for some milliseconds, above
// the reservation.
func TestReadBody(t *testing.T) {
	const max = 4 << 20
	for _, c := range []struct {
		n   int
		err error
	}{{0, nil}, {1, nil}, {max - 1, nil}, {max, nil}, {max + 1, ErrTooLarge}, {max + 2, ErrTooLarge}} {
		want := noise(c.n)
		r := iotest.HalfReader(bytes.NewReader(want))
		if got, err := readBody(r, max); !errors.Is(err, c.err) || (err == nil && !bytes.Equal(got, want)) {
			t.Errorf("body of %d bytes: %d bytes, %v", c.n, len(got), err)
		}
	}
	gone := errors.New("the client left")
	if _, err := readBody(io.MultiReader(strings.NewReader("{"), iotest.ErrReader(gone)), max); !errors.Is(err, gone) {
		t.Errorf("a client that left: %v", err)
	}
	r := bytes.NewReader(noise(max))
	start := allocated()
	_, err := readBody(r, max)
	if n := allocated() - start; err != nil || n > max+max/8 {
		t.Errorf("a body of %d bytes takes %d bytes, %v", max, n, err)
	}
}

// allocated returns the bytes that the process allocated since its start.
func allocated() int64 {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.TotalAlloc)
}

// TestTokenHash checks the job API token of Spec 7.5: 256 random bits as
// base64url text; the stored hash is the SHA-256 of the bits; a text that
// is not a token has no hash.
func TestTokenHash(t *testing.T) {
	tok, hash, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 43 {
		t.Errorf("token length %d", len(tok))
	}
	got, ok := HashToken(tok)
	if !ok || got != hash {
		t.Error("HashToken does not give the hash of NewToken")
	}
	tok2, hash2, _ := NewToken()
	if tok2 == tok || hash2 == hash {
		t.Error("two tokens are equal")
	}
	for _, bad := range []string{"", "short", tok + "A", strings.Repeat("!", 43), tok[:42] + "="} {
		if _, ok := HashToken(bad); ok {
			t.Errorf("HashToken(%q) ok", bad)
		}
	}
}

// TestEncodingOK checks the Content-Encoding rule of Spec 7.5: absent,
// identity and gzip are accepted; others get 415.
func TestEncodingOK(t *testing.T) {
	for v, want := range map[string]bool{"": true, "identity": true, "gzip": true, "GZIP": true, " gzip ": true,
		"br": false, "deflate": false, "zstd": false, "gzip, identity": false} {
		if _, ok := encodingOK(v); ok != want {
			t.Errorf("encodingOK(%q) = %v", v, ok)
		}
	}
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

// TestUploadBody checks the decoded size limit of Spec 7.5, also as a guard
// against a compression bomb, the hash of the decoded bytes, and the order:
// the encoding check runs at the first read.
func TestUploadBody(t *testing.T) {
	data := []byte(strings.Repeat("a", 1000))
	cases := []struct {
		name string
		raw  []byte
		enc  string
		max  int64
		err  error
	}{
		{"identity", data, "", 1000, nil},
		{"gzip", gz(data), "gzip", 1000, nil},
		{"identity above", data, "identity", 999, ErrTooLarge},
		{"gzip bomb", gz(bytes.Repeat([]byte{0}, 10<<20)), "gzip", 1 << 20, ErrTooLarge},
		{"no limit", data, "", -1, nil},
		{"br", data, "br", 1000, ErrUnsupportedEncoding},
		{"bad gzip", []byte("not gzip at all"), "gzip", 1000, ErrInvalidBody},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := newUploadBody(bytes.NewReader(c.raw), c.enc, c.max)
			got, err := io.ReadAll(b)
			if !errors.Is(err, c.err) {
				t.Fatalf("err %v, want %v", err, c.err)
			}
			if c.err == nil {
				sum := sha256.Sum256(data)
				if !bytes.Equal(got, data) || hex.EncodeToString(b.sum.Sum(nil)) != hex.EncodeToString(sum[:]) || b.n != int64(len(data)) {
					t.Errorf("body %d bytes, n %d", len(got), b.n)
				}
			}
			if c.err == ErrTooLarge && b.n > c.max+1 {
				t.Errorf("read %d decoded bytes past the limit %d", b.n, c.max)
			}
		})
	}
}

// TestHashMatches checks the compare of Plumbline-Content-SHA256 (Spec 7.5).
func TestHashMatches(t *testing.T) {
	sum := sha256.Sum256([]byte("x"))
	h := hex.EncodeToString(sum[:])
	if !hashMatches(h, sum[:]) || !hashMatches(strings.ToUpper(h), sum[:]) || hashMatches("", sum[:]) ||
		hashMatches(h[:63]+"0", sum[:]) {
		t.Error("hashMatches")
	}
}

// TestAcceptsGzip checks when GET /job/v1/repo-cache answers with
// Content-Encoding: gzip (Spec 7.5).
func TestAcceptsGzip(t *testing.T) {
	cases := map[string]bool{"": false, "gzip": true, "deflate, gzip;q=0.5": true, "gzip;q=0": false,
		"*": true, "*;q=0": false, "identity": false, "br, *;q=0.1": true, "gzip;q=0, *": false}
	for v, want := range cases {
		var vals []string
		if v != "" {
			vals = []string{v}
		}
		if got := acceptsGzip(vals); got != want {
			t.Errorf("acceptsGzip(%q) = %v", v, got)
		}
	}
}

// TestDiskFilters checks the filter rule of Spec 5.3.5: a glob, or a
// regular expression for an entry that starts with ^.
func TestDiskFilters(t *testing.T) {
	f, err := compileFilters([]string{"/dev/**", "^overlay[0-9]$", "tmpfs?"})
	if err != nil {
		t.Fatal(err)
	}
	for src, want := range map[string]bool{"/dev/vda": true, "/dev/mapper/x": true, "/devx": false,
		"overlay1": true, "overlay": false, "tmpfs1": true, "tmpfs": false, "none": false} {
		if got := matchDisk(f, src); got != want {
			t.Errorf("match(%q) = %v", src, got)
		}
	}
	if _, err := compileFilters([]string{"^("}); err == nil {
		t.Error("bad regular expression accepted")
	}
	cls, _ := compileFilters([]string{"/dev/vd[ab]", "/dev/sd[!a]"})
	if !matchDisk(cls, "/dev/vdb") || matchDisk(cls, "/dev/vdc") || !matchDisk(cls, "/dev/sdb") || matchDisk(cls, "/dev/sda") {
		t.Error("glob classes")
	}
}

// TestCheckCacheFile checks check 6 of the repository cache upload (Spec
// 7.5, Spec 6.2): the CLI cache format and the repository of the job.
func TestCheckCacheFile(t *testing.T) {
	good := `{"revision":13,"repository":"coderpunch/h3xinfra","fingerprint":"f","payload":"p","hash":"h"}`
	cases := []struct {
		name, body string
		ok         bool
	}{
		{"good", good, true},
		{"case of the name", strings.Replace(good, "coderpunch/h3xinfra", "CoderPunch/H3xinfra", 1), true},
		{"extra field", strings.Replace(good, `"hash":"h"`, `"hash":"h","x":1`, 1), true},
		{"empty", "", false},
		{"space", "  \n", false},
		{"not json", "revision=13", false},
		{"array", `[1]`, false},
		{"null", `null`, false},
		{"trailing", good + ` {}`, false},
		{"other repository", strings.Replace(good, "coderpunch/h3xinfra", "coderpunch/other", 1), false},
		{"revision string", strings.Replace(good, `13`, `"13"`, 1), false},
		{"revision float", strings.Replace(good, `13`, `13.5`, 1), false},
		{"revision absent", strings.Replace(good, `"revision":13,`, ``, 1), false},
		{"payload empty", strings.Replace(good, `"payload":"p"`, `"payload":""`, 1), false},
		{"payload number", strings.Replace(good, `"payload":"p"`, `"payload":1`, 1), false},
		{"payload null", strings.Replace(good, `"payload":"p"`, `"payload":null`, 1), false},
		{"fingerprint absent", strings.Replace(good, `"fingerprint":"f",`, ``, 1), false},
		{"hash absent", strings.Replace(good, `,"hash":"h"`, ``, 1), false},
	}
	for _, c := range cases {
		err := checkCacheFile([]byte(c.body), "coderpunch/h3xinfra")
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrInvalidBody)) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestCheckStats checks that a body with values outside their ranges is
// not a JobStats object (Spec 7.5 "Upload rules": 400 invalid-body).
func TestCheckStats(t *testing.T) {
	ok := JobStats{Disks: []DiskUse{{Source: "/dev/vda", Target: "/tmp", SizeBytes: 10, UsedBytes: 5, UsedPercent: 50}}}
	if err := checkStats(ok); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []DiskUse{{UsedPercent: 101}, {UsedPercent: -1}, {SizeBytes: -1}, {UsedBytes: -1},
		{Source: strings.Repeat("x", 5000)}} {
		if err := checkStats(JobStats{Disks: []DiskUse{bad}}); !errors.Is(err, ErrInvalidBody) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if err := checkStats(JobStats{Disks: make([]DiskUse, 17)}); !errors.Is(err, ErrInvalidBody) {
		t.Error("17 disks accepted")
	}
}

// TestDecodeStats checks the decode of the stats body (Spec 7.5 "Upload
// rules"): the rules of the strict decode also hold for the list of disks,
// the list ends at 16 disks, and the message of a refusal is short.
func TestDecodeStats(t *testing.T) {
	disks := func(n int) string {
		return `{"disks":[{"target":"/tmp"}` + strings.Repeat(`,{"usedPercent":7}`, n-1) + `]}`
	}
	for _, c := range []struct {
		name, body string
		disks      int    // of an accepted body
		msg        string // of a refused one
	}{
		{"no disks", `{"exitCode":3}`, 0, ""},
		{"null", `{"disks":null}`, 0, ""},
		{"empty", `{"disks": [ ] }`, 0, ""},
		{"16 disks", disks(16), 16, ""},
		{"17 disks", disks(17), 0, "more than 16 disks"},
		{"the last list counts", `{"disks":[{},{},{}],"disks":[{"target":"/x"}]}`, 1, ""},
		{"text", `{"disks":"[]"}`, 0, "disks must be a list"},
		{"object", `{"disks":{}}`, 0, "disks must be a list"},
		{"null element", `{"disks":[{},null]}`, 0, "disks[1]: "},
		{"list element", `{"disks":[[]]}`, 0, "disks[0]: "},
		{"wrong type", `{"disks":[{"usedPercent":"7"}]}`, 0, "field usedPercent must be int"},
		{"unknown name", `{"disks":[{"mount":"/"}]}`, 0, `unknown field "mount"`},
		{"other case", `{"disks":[{"Target":"/"}]}`, 0, `unknown field "Target"`},
		{"long name", `{"` + strings.Repeat("x", 60000) + `":1}`, 0, "unknown field"},
		{"long name of a disk", `{"disks":[{"` + strings.Repeat("\\u0001", 9000) + `":1}]}`, 0, "disks[0]: "},
	} {
		st, err := decodeStats([]byte(c.body))
		if c.msg == "" {
			if err != nil || len(st.Disks) != c.disks {
				t.Errorf("%s: %+v %v", c.name, st, err)
			}
			continue
		}
		var ib invalidBody
		if !errors.As(err, &ib) || !strings.Contains(ib.msg, c.msg) || len(ib.msg) > 256 {
			t.Errorf("%s: %.300v", c.name, err)
		}
	}
	st, err := decodeStats([]byte(`{"exitCode":143,"sigterm":true,"disks":[{"source":"/dev/vda","target":"/tmp","sizeBytes":10,"usedBytes":5,"usedPercent":50}]}`))
	if want := (JobStats{ExitCode: 143, Sigterm: true, Disks: []DiskUse{{"/dev/vda", "/tmp", 10, 5, 50}}}); err != nil || !reflect.DeepEqual(st, want) {
		t.Errorf("%+v %v", st, err)
	}
}

// TestMethodListExact checks Spec 7.5 "Endpoints": each upload path takes
// PUT, the repository cache also GET. Every other method, also one that is a
// part of an allowed name ("PU", "T", "GE", "E"), gets 405 with the Allow
// header before the service runs. The handler has no service: a call of the
// service would panic.
func TestMethodListExact(t *testing.T) {
	h := NewHandler(nil, "1.2.3", nil, nil)
	for _, c := range []struct{ method, path, allow string }{
		{"PU", PathStats, "PUT"},
		{"T", PathStats, "PUT"},
		{"UT", PathLog, "PUT"},
		{"P", PathReport, "PUT"},
		{"GE", PathRepoCache, "GET, PUT"},
		{"E", PathRepoCache, "GET, PUT"},
		{"T", PathRepoCache, "GET, PUT"},
		{"put", PathStats, "PUT"},
		{http.MethodGet, PathStats, "PUT"},
		{http.MethodPost, PathRepoCache, "GET, PUT"},
	} {
		r := httptest.NewRequest(http.MethodPut, c.path, strings.NewReader(`{}`))
		r.Method = c.method
		r.Header.Set("Authorization", "Bearer x")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != c.allow {
			t.Errorf("%s %s: %d Allow %q, want 405 Allow %q", c.method, c.path, w.Code, w.Header().Get("Allow"), c.allow)
		}
	}
}

// TestSpoolMemory checks the spool of a debug log upload (Spec 7.5): the
// round trip, the cut at max with the probe of one more byte, and that an
// incompressible body holds at most its compressed size plus one chunk of
// memory, the bound that reserveMemory (logMaxBytes) counts on.
func TestSpoolMemory(t *testing.T) {
	const max = 3*spoolChunk + 12345
	raw := make([]byte, max+10)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		body      []byte
		want      []byte
		truncated bool
	}{
		{"empty", nil, nil, false},
		{"small", []byte(`{"msg":"x"}` + "\n"), []byte(`{"msg":"x"}` + "\n"), false},
		{"at the limit", raw[:max], raw[:max], false},
		{"above the limit", raw, raw[:max], true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sp, err := spoolBody(bytes.NewReader(tc.body), max)
			if err != nil {
				t.Fatal(err)
			}
			if sp.truncated != tc.truncated {
				t.Errorf("truncated %v", sp.truncated)
			}
			var size, held int
			for _, c := range sp.data.c {
				size += len(c)
				held += cap(c)
			}
			if held > size+spoolChunk {
				t.Errorf("the spool holds %d bytes for %d bytes of data", held, size)
			}
			if size > len(tc.want)+len(tc.want)/100+1024 {
				t.Errorf("the spool of %d incompressible bytes has %d bytes", len(tc.want), size)
			}
			r, err := sp.reader()
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			_ = r.Close()
			if err != nil || !bytes.Equal(got, tc.want) {
				t.Errorf("read back %d bytes, %v; want %d bytes", len(got), err, len(tc.want))
			}
		})
	}
}

// TestLimitsConfigured: Spec 7.5 and Spec 5.2 say that the wrapper and the
// API apply the same caps; the job gets depot.state.maxBytes as
// PLUMBLINE_CACHE_MAX_BYTES and limits.uploads.logMaxBytes and
// reportMaxBytes as PLUMBLINE_LOG_MAX_BYTES and PLUMBLINE_REPORT_MAX_BYTES
// (Spec 5.3, Spec 9.2). So the service uses each configured cap as it is:
// a cap that is not positive is a start error, never a silent change to
// the initial value (M2 review round 5). The initial values of Spec 9.2
// give the constants of Spec 7.5.
func TestLimitsConfigured(t *testing.T) {
	// The dependencies are not used before the first call.
	pool := new(pgxpool.Pool)
	opts := func(l Limits) Options {
		return Options{Pool: pool, Artifacts: new(logstore.Artifacts), Tasks: queue.NewTasks(pool, nil), Limits: l}
	}
	ok := Limits{LogMaxBytes: 1, ReportMaxBytes: 1, CacheMaxBytes: 1}
	svc, err := NewService(opts(ok))
	if err != nil {
		t.Fatalf("NewService(caps of 1 byte): %v", err)
	}
	if l := svc.Limits(); l.LogMaxBytes != 1 || l.ReportMaxBytes != 1 || l.CacheMaxBytes != 1 {
		t.Errorf("Limits() = %+v, want the configured caps of 1 byte", l)
	}
	for _, c := range []struct {
		name string
		set  func(*Limits)
		key  string
	}{
		{"cache 0", func(l *Limits) { l.CacheMaxBytes = 0 }, "depot.state.maxBytes"},
		{"cache negative", func(l *Limits) { l.CacheMaxBytes = -1 }, "depot.state.maxBytes"},
		{"log 0", func(l *Limits) { l.LogMaxBytes = 0 }, "limits.uploads.logMaxBytes"},
		{"report 0", func(l *Limits) { l.ReportMaxBytes = 0 }, "limits.uploads.reportMaxBytes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := ok
			c.set(&l)
			svc, err := NewService(opts(l))
			if err == nil || svc != nil || !strings.Contains(err.Error(), c.key) {
				t.Errorf("NewService = %v, %v; want an error that names %s", svc, err, c.key)
			}
		})
	}
	want := Limits{LogMaxBytes: DefaultLogMaxBytes, ReportMaxBytes: DefaultReportMaxBytes, CacheMaxBytes: DefaultCacheMaxBytes}
	got := LimitsFrom(config.Defaults())
	if got.LogMaxBytes != want.LogMaxBytes || got.ReportMaxBytes != want.ReportMaxBytes || got.CacheMaxBytes != want.CacheMaxBytes {
		t.Errorf("LimitsFrom(defaults) = %+v, want the caps of %+v", got, want)
	}
}

// TestLogWriteBound checks the time limit of the store write of a debug log
// (Spec 10.1.2 "The s3 log store is down": log uploads get 5xx): the base
// plus the body at 1 MiB/s, below the upload deadline of 300 s (Spec 7.1)
// at the initial logMaxBytes.
func TestLogWriteBound(t *testing.T) {
	s := &Service{logWriteTimeout: DefaultLogWriteTimeout}
	for _, tc := range []struct {
		size int64
		want time.Duration
	}{
		{0, 30 * time.Second},
		{-1, 30 * time.Second},
		{1 << 20, 31 * time.Second},
		{DefaultLogMaxBytes, 158 * time.Second},
	} {
		if got := s.logWriteBound(tc.size); got != tc.want {
			t.Errorf("logWriteBound(%d) = %v, want %v", tc.size, got, tc.want)
		}
	}
	if s.logWriteBound(DefaultLogMaxBytes) >= UploadReadDeadline {
		t.Error("the bound of a full debug log is not below the upload deadline")
	}
}

// TestReservationShrink checks the upload memory budget (reserveMemory):
// shrink returns the part above n at once, never grows the reservation,
// and release returns the rest once.
func TestReservationShrink(t *testing.T) {
	s := &Service{uploadMem: semaphore.NewWeighted(100), uploadMemSize: 100}
	r, err := s.reserveMemory(context.Background(), 80)
	if err != nil {
		t.Fatal(err)
	}
	if s.uploadMem.TryAcquire(21) {
		t.Fatal("the budget above the reservation was free")
	}
	r.shrink(30)
	r.shrink(60) // no growth
	if !s.uploadMem.TryAcquire(70) {
		t.Fatal("shrink did not return the part above 30")
	}
	s.uploadMem.Release(70)
	r.release()
	r.release()
	if !s.uploadMem.TryAcquire(100) || s.uploadMem.TryAcquire(1) {
		t.Fatal("release did not return exactly the rest")
	}
}
